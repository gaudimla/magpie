package gateway

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// Tool results identify a waiting Claude Code process by its call IDs, even
// when the next request asks for another model (for example Haiku via a
// compact rule while an Opus run waits). The waiting process must not answer
// for another model: the request gets a run of its own, told the conversation
// as it has it, and the waiting run stays open for its own model's results
// (#12114).
func TestClaudeToolResultsKeepTheRequestedModel(t *testing.T) {
	for _, ids := range []string{"exact", "remapped"} {
		t.Run(ids, func(t *testing.T) {
			s := New()
			b := s.subscription
			t.Cleanup(b.abortAll)

			dir := t.TempDir()
			const sid = "opus-session"
			if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(
				`{"uuid":"u1","sessionId":"`+sid+`","type":"user"}`+"\n"+
					`{"uuid":"a1","sessionId":"`+sid+`","type":"assistant"}`+"\n",
			), 0o600); err != nil {
				t.Fatal(err)
			}

			const owner = "claude\x00user@example.com"
			var mu sync.Mutex
			var started []*subscriptionRun
			var gotReqs []*Request
			var opusWaiter chan mcpToolResult
			opusDone := make(chan string, 1)

			start := func(_ context.Context, req *Request) (*subscriptionRun, <-chan Event, error) {
				mu.Lock()
				idx := len(started)
				runModel := req.Model
				run := &subscriptionRun{
					bridge:  b,
					token:   "run" + strconv.Itoa(idx),
					model:   runModel,
					pending: map[string]chan mcpToolResult{},
				}
				o := owner
				run.owner.Store(&o)
				started = append(started, run)
				copied := *req
				gotReqs = append(gotReqs, &copied)
				mu.Unlock()

				b.mu.Lock()
				b.runs[run.token] = run
				b.mu.Unlock()

				events := run.attach()
				if idx == 0 {
					w := make(chan mcpToolResult, 1)
					opusWaiter = w
					run.mu.Lock()
					run.pending["call-a"] = w
					run.sessionID = sid
					run.sessions = []string{dir}
					run.lines = map[string]callLine{
						"call-a": {uuid: "a1", seq: 1, told: historyKey(req.Messages)},
					}
					run.mu.Unlock()
					b.mu.Lock()
					b.calls["call-a"] = run
					b.mu.Unlock()

					run.emit(Event{Kind: KStart, MsgID: "m-opus-1", Model: runModel})
					run.emit(Event{Kind: KToolStart, ID: "call-a", Name: "read"})
					run.emit(Event{Kind: KToolArgs, Text: `{}`})
					run.emit(Event{Kind: KStop, Stop: "tool"})
					run.endSegment()
					go func() {
						res, ok := <-w
						if !ok {
							opusDone <- "(closed)"
							return
						}
						text, _ := res.Content[0]["text"].(string)
						opusDone <- text
						run.emit(Event{Kind: KStart, MsgID: "m-opus-2", Model: runModel})
						run.emit(Event{Kind: KText, Text: "opus:" + text})
						run.emit(Event{Kind: KStop, Stop: "stop"})
						run.endSegment()
					}()
				} else {
					run.emit(Event{Kind: KStart, MsgID: "m-new", Model: runModel})
					run.emit(Event{Kind: KText, Text: "new:" + runModel})
					run.emit(Event{Kind: KStop, Stop: "stop"})
					run.endSegment()
				}
				return run, events, nil
			}

			ask := func(model string, msgs ...string) (string, string) {
				t.Helper()
				body := `{"model":` + strconv.Quote(model) + `,"max_tokens":100,"tools":[{"name":"read","input_schema":{"type":"object"}}],"messages":[` + strings.Join(msgs, ",") + `]}`
				rec := httptest.NewRecorder()
				var u Usage
				code, msg := s.serveSubscription(rec, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body)), provider.Anthropic, "Claude Code", model, owner, []byte(body), &u, start)
				if code != 200 {
					t.Fatalf("%s: %d %s", model, code, msg)
				}
				var reply struct {
					Model   string `json:"model"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
					t.Fatalf("decode reply %s: %v", rec.Body, err)
				}
				text := ""
				if len(reply.Content) > 0 {
					text = reply.Content[0].Text
				}
				return reply.Model, text
			}

			// Turn 1: Opus makes a tool call and parks waiting for its result.
			ask("claude-opus-5-6", remapUser("read a"))

			callID := "call-a"
			if ids == "remapped" {
				callID = "client-a"
			}

			// Turn 2: Next request brings the tool_result but asks for Haiku.
			gotModel, gotText := ask("claude-haiku-5-5", remapUser("read a"), remapCalls(callID+"={}"), remapResults(callID+"=haiku-side"))
			if gotModel != "claude-haiku-5-5" || gotText != "new:claude-haiku-5-5" {
				t.Fatalf("haiku request got model=%q text=%q, want model=claude-haiku-5-5 text=new:claude-haiku-5-5", gotModel, gotText)
			}
			mu.Lock()
			runCount := len(started)
			var haikuReq *Request
			if len(gotReqs) >= 2 {
				haikuReq = gotReqs[1]
			}
			mu.Unlock()
			if runCount != 2 {
				t.Fatalf("started %d runs after haiku request, want 2", runCount)
			}
			if haikuReq.branch != nil {
				t.Fatalf("haiku request branched off opus session %+v; want nil so it is told the conversation whole", haikuReq.branch)
			}
			select {
			case got := <-opusDone:
				t.Fatalf("waiting opus run was handed %q instead of staying parked", got)
			default:
			}

			// Turn 3: The Opus continuation arrives and still resumes the waiting Opus run.
			gotModel, gotText = ask("claude-opus-5-6", remapUser("read a"), remapCalls(callID+"={}"), remapResults(callID+"=opus-result"))
			if gotModel != "claude-opus-5-6" || gotText != "opus:opus-result" {
				t.Fatalf("opus continuation got model=%q text=%q, want model=claude-opus-5-6 text=opus:opus-result", gotModel, gotText)
			}
			select {
			case got := <-opusDone:
				if got != "opus-result" {
					t.Fatalf("opus run received %q, want opus-result", got)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("waiting opus run never received its own result")
			}
			mu.Lock()
			finalRuns := len(started)
			mu.Unlock()
			if finalRuns != 2 {
				t.Fatalf("started %d runs total, want 2", finalRuns)
			}
			_ = opusWaiter
		})
	}
}

// A model listed under a local ID (SetModelID) starts its run under
// Anthropic's own model ID (p.OwnModelID). Tool results carrying that local
// ID must still match the waiting run via claudeOwnModel, while another
// model's local ID starts a run of its own.
func TestClaudeToolResultsMatchLocalModelAlias(t *testing.T) {
	for _, ids := range []string{"exact", "remapped"} {
		t.Run(ids, func(t *testing.T) {
			s := New()
			b := s.subscription
			t.Cleanup(b.abortAll)

			const owner = "claude\x00user@example.com"
			var mu sync.Mutex
			var started []*subscriptionRun

			start := func(_ context.Context, req *Request) (*subscriptionRun, <-chan Event, error) {
				mu.Lock()
				idx := len(started)
				own := req.Model
				switch req.Model {
				case "my-opus":
					own = "claude-opus-5-6"
				case "my-haiku":
					own = "claude-haiku-5-5"
				}
				run := &subscriptionRun{
					bridge:  b,
					token:   "alias-run-" + strconv.Itoa(idx),
					model:   own,
					pending: map[string]chan mcpToolResult{},
				}
				o := owner
				run.owner.Store(&o)
				started = append(started, run)
				mu.Unlock()

				b.mu.Lock()
				b.runs[run.token] = run
				b.mu.Unlock()

				events := run.attach()
				if idx == 0 {
					w := make(chan mcpToolResult, 1)
					run.mu.Lock()
					run.pending["call-alias"] = w
					run.mu.Unlock()
					b.mu.Lock()
					b.calls["call-alias"] = run
					b.mu.Unlock()

					run.emit(Event{Kind: KStart, MsgID: "m1", Model: own})
					run.emit(Event{Kind: KToolStart, ID: "call-alias", Name: "read"})
					run.emit(Event{Kind: KToolArgs, Text: `{}`})
					run.emit(Event{Kind: KStop, Stop: "tool"})
					run.endSegment()
					go func() {
						res, ok := <-w
						if !ok {
							return
						}
						text, _ := res.Content[0]["text"].(string)
						run.emit(Event{Kind: KStart, MsgID: "m2", Model: own})
						run.emit(Event{Kind: KText, Text: "kept:" + text})
						run.emit(Event{Kind: KStop, Stop: "stop"})
						run.endSegment()
					}()
				} else {
					run.emit(Event{Kind: KStart, MsgID: "m-new", Model: own})
					run.emit(Event{Kind: KText, Text: "fresh:" + own})
					run.emit(Event{Kind: KStop, Stop: "stop"})
					run.endSegment()
				}
				return run, events, nil
			}

			ask := func(listed, own string, msgs ...string) string {
				t.Helper()
				body := `{"model":` + strconv.Quote(listed) + `,"max_tokens":100,"tools":[{"name":"read","input_schema":{"type":"object"}}],"messages":[` + strings.Join(msgs, ",") + `]}`
				httpReq := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
				httpReq = httpReq.WithContext(context.WithValue(httpReq.Context(), claudeOwnModel{}, own))
				rec := httptest.NewRecorder()
				code, msg := s.serveSubscription(rec, httpReq, provider.Anthropic, "Claude Code", listed, owner, []byte(body), &Usage{}, start)
				if code != 200 {
					t.Fatalf("%s (%s): %d %s", listed, own, code, msg)
				}
				var reply struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || len(reply.Content) == 0 {
					t.Fatalf("decode reply %s: %v", rec.Body, err)
				}
				return reply.Content[0].Text
			}

			ask("my-opus", "claude-opus-5-6", remapUser("read"))
			callID := "call-alias"
			if ids == "remapped" {
				callID = "client-alias"
			}

			// Different aliased model must start a fresh run.
			if got := ask("my-haiku", "claude-haiku-5-5", remapUser("read"), remapCalls(callID+"={}"), remapResults(callID+"=h")); got != "fresh:claude-haiku-5-5" {
				t.Fatalf("my-haiku got %q, want fresh:claude-haiku-5-5", got)
			}
			// Same aliased model must resume the waiting Opus run.
			if got := ask("my-opus", "claude-opus-5-6", remapUser("read"), remapCalls(callID+"={}"), remapResults(callID+"=o")); got != "kept:o" {
				t.Fatalf("my-opus got %q, want kept:o", got)
			}
			mu.Lock()
			gotRuns := len(started)
			mu.Unlock()
			if gotRuns != 2 {
				t.Fatalf("started %d runs, want 2", gotRuns)
			}
		})
	}
}

// branch and retryBranch must not cut a live or shelved run's session for a
// request asking for another model.
func TestClaudeBranchAndRetryBranchKeepTheRequestedModel(t *testing.T) {
	dir := t.TempDir()
	const sid = "opus-sess"
	sessionBytes := strings.Join([]string{
		`{"uuid":"u1","sessionId":"` + sid + `","type":"user"}`,
		`{"uuid":"a1","sessionId":"` + sid + `","type":"assistant","message":{"id":"msg1","content":[{"type":"text","text":"ok"}]}}`,
		`{"uuid":"u2","sessionId":"` + sid + `","type":"user"}`,
		`{"uuid":"a-call","sessionId":"` + sid + `","type":"assistant","message":{"id":"msg2","content":[{"type":"tool_use","id":"toolu_1","name":"read","input":{}}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(sessionBytes), 0o600); err != nil {
		t.Fatal(err)
	}

	user := func(s string) Message { return Message{Role: "user", Parts: []Part{{Kind: Text, Text: s}}} }
	reply := Message{Role: "assistant", Parts: []Part{{Kind: Text, Text: "ok"}}}
	history := []Message{user("task"), reply, user("read it")}
	callMsg := Message{Role: "assistant", Parts: []Part{{Kind: ToolCall, ID: "toolu_1", Name: "read", Args: json.RawMessage(`{}`)}}}
	resMsg := Message{Role: "user", Parts: []Part{{Kind: ToolResult, CallID: "toolu_1", Text: "done"}}}
	const own = "claude\x00u"

	// 1. Live run: branch rejects another model and accepts the same model.
	b := newSubscriptionBridge()
	run := &subscriptionRun{
		sessionID: sid,
		sessions:  []string{dir},
		model:     "claude-opus-5-6",
		tui:       true,
		told:      historyKey(history),
		under:     systemKey(&Request{}),
		convKey:   conversationKeys(own, history)[0],
		backKey:   turnKey(own, &Request{Model: "claude-opus-5-6"}, history[:2]),
		backLine:  "a1",
		backMsg:   "msg1",
		started:   time.Now(),
		lines: map[string]callLine{
			"toolu_1": {uuid: "a-call", seq: 1, told: historyKey(history)},
		},
	}
	o := own
	run.owner.Store(&o)
	b.runs["r"] = run

	branchMsgs := append(append(slicesClone(history), callMsg), resMsg)
	if got, _ := b.branch(&Request{Model: "claude-haiku-5-5", Messages: branchMsgs}, own); got != nil {
		got.discard()
		t.Fatal("branch cut a live opus session for a haiku request")
	}
	if got, why := b.branch(&Request{Model: "claude-opus-5-6", Messages: branchMsgs}, own); got == nil {
		t.Fatalf("branch rejected same-model opus request: %s", why)
	}

	// 2. Live busy run: retryBranch rejects another model and accepts the same model.
	if got := b.retryBranch(&Request{Model: "claude-haiku-5-5", Messages: history}, own); got != nil {
		got.discard()
		t.Fatal("retryBranch cut a busy opus session for a haiku request")
	}
	if got := b.retryBranch(&Request{Model: "claude-opus-5-6", Messages: history}, own); got == nil {
		t.Fatal("retryBranch rejected same-model opus retry")
	} else {
		got.discard()
	}

	// 3. Shelved session (including shelfEntry round-trip): branch and
	// retryBranch reject another model and accept the same model.
	delete(b.runs, "r")
	projectsDir := filepath.Join(t.TempDir(), "projects", "work")
	if err := os.MkdirAll(projectsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectsDir, sid+".jsonl"), []byte(sessionBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := shelfEntry{
		Session:  sid,
		Sessions: []string{projectsDir},
		Owner:    own,
		Model:    "claude-opus-5-6",
		Conv:     conversationKeys(own, history)[0],
		Key:      "run:r",
		BackKey:  turnKey(own, &Request{Model: "claude-opus-5-6"}, history[:2]),
		BackLine: "a1",
		BackMsg:  "msg1",
		Told:     historyKey(history),
		Under:    systemKey(&Request{}),
		Started:  time.Now(),
		At:       time.Now(),
		TUI:      true,
		Lines:    []shelfEntryLine{{Call: "toolu_1", UUID: "a-call", Seq: 1, Told: historyKey(history)}},
		LineSeq:  1,
	}
	saved := entry.saved()
	if saved == nil || saved.model != "claude-opus-5-6" {
		t.Fatalf("shelfEntry.saved() = %+v, want model claude-opus-5-6", saved)
	}
	b.shelf["run:r"] = saved
	if got, _ := b.branch(&Request{Model: "claude-haiku-5-5", Messages: branchMsgs}, own); got != nil {
		got.discard()
		t.Fatal("branch cut a shelved opus session for a haiku request")
	}
	if got, why := b.branch(&Request{Model: "claude-opus-5-6", Messages: branchMsgs}, own); got == nil {
		t.Fatalf("branch rejected shelved same-model opus request: %s", why)
	}
	if got := b.retryBranch(&Request{Model: "claude-haiku-5-5", Messages: history}, own); got != nil {
		got.discard()
		t.Fatal("retryBranch cut a shelved opus session for a haiku request")
	}
	if got := b.retryBranch(&Request{Model: "claude-opus-5-6", Messages: history}, own); got == nil {
		t.Fatal("retryBranch rejected shelved same-model opus retry")
	} else {
		got.discard()
	}
}

func slicesClone(in []Message) []Message {
	out := make([]Message, len(in))
	copy(out, in)
	return out
}

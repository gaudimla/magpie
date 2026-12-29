package gateway

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/usage"
)

const (
	sealedCompactionItem  = `{"type":"compaction","id":"cmp_a","encrypted_content":"synthetic-first-seal"}`
	sealedCompactionStart = `data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_a","status":"in_progress","output":[]}}`
	sealedCompactionDone  = `data: {"type":"response.output_item.done","sequence_number":2,"output_index":0,"item":` + sealedCompactionItem + `}`
	sealedCompactionAsk   = `{"model":"group/g","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"summarize"}]},{"type":"compaction_trigger"}]}`
	sealedCompactionFail  = `data: {"type":"response.failed","response":{"id":"resp_a","status":"failed","error":{"code":"server_error","message":"synthetic upstream failure"}}}`
	sealedCompactionThink = `data: {"type":"response.output_item.done","sequence_number":1,"output_index":0,"item":{"type":"reasoning","id":"rs_a","summary":[{"type":"summary_text","text":"thinking before compaction"}]}}`
)

func sealedCompactionCompleted(output string) string {
	return `data: {"type":"response.completed","sequence_number":3,"response":{"id":"resp_a","status":"completed","output":` + output + `,"usage":{"input_tokens":9,"output_tokens":2,"total_tokens":11}}}`
}

func sealedCompactionZeroUsageCompleted(output string) string {
	return `data: {"type":"response.completed","sequence_number":3,"response":{"id":"resp_a","status":"completed","output":` + output + `,"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}}`
}

func sealedCompactionMember(t *testing.T, id, stream string) *scripted {
	t.Helper()
	upstream := &scripted{replies: []reply{{200, "text/event-stream", stream}}}
	responsesOn(t, id, upstream)
	nativeOn(t, id)
	return upstream
}

func TestSealedCompactionStreamClassification(t *testing.T) {
	for _, c := range []struct {
		name string
		ev   string
	}{
		{"done sealed", `data: {"type":"response.output_item.done","item":` + sealedCompactionItem + `}`},
		{"done summary sealed", `data: {"type":"response.output_item.done","item":{"type":"compaction_summary","encrypted_content":"seal"}}`},
		{"done context sealed", `data: {"type":"response.output_item.done","item":{"type":"context_compaction","encrypted_content":"seal"}}`},
		{"done missing seal", `data: {"type":"response.output_item.done","item":{"type":"compaction"}}`},
		{"done empty seal", `data: {"type":"response.output_item.done","item":{"type":"compaction","encrypted_content":""}}`},
		{"done blank seal", `data: {"type":"response.output_item.done","item":{"type":"compaction","encrypted_content":"   "}}`},
		{"done null seal", `data: {"type":"response.output_item.done","item":{"type":"compaction","encrypted_content":null}}`},
		{"done numeric seal", `data: {"type":"response.output_item.done","item":{"type":"compaction","encrypted_content":123}}`},
		{"added sealed", `data: {"type":"response.output_item.added","item":` + sealedCompactionItem + `}`},
		{"progress", `data: {"type":"response.in_progress","response":{"status":"in_progress"}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if kind, _, _ := streamEvent([]byte(c.ev)); kind != eventLead {
				t.Fatalf("streamEvent = %d, want eventLead (no early content commit)", kind)
			}
		})
	}
}

func TestSealedCompactionCompletedClassification(t *testing.T) {
	usage := `{"input_tokens":9,"output_tokens":2,"total_tokens":11}`
	zero := `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`
	for _, c := range []struct {
		name string
		data string
		kind int
	}{
		{"no done empty output", `{"type":"response.completed","response":{"status":"completed","output":[],"usage":` + usage + `}}`, eventEmptyEnd},
		{"no done zero usage", `{"type":"response.completed","response":{"status":"completed","output":[],"usage":` + zero + `}}`, eventError},
		{"final output sealed", `{"type":"response.completed","response":{"status":"completed","output":[` + sealedCompactionItem + `],"usage":` + usage + `}}`, eventContent},
		{"final output sealed zero usage", `{"type":"response.completed","response":{"status":"completed","output":[` + sealedCompactionItem + `],"usage":` + zero + `}}`, eventContent},
		{"final output context sealed", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"context_compaction","encrypted_content":"seal"}],"usage":` + usage + `}}`, eventContent},
		{"final output empty seal", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"compaction","encrypted_content":""}],"usage":` + usage + `}}`, eventEmptyEnd},
		{"final output reasoning", `{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"hm"}]}],"usage":` + usage + `}}`, eventEmptyEnd},
		{"failed", `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"synthetic upstream failure"}}}`, eventError},
		{"incomplete filter", `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[` + sealedCompactionItem + `]}}`, eventRefusal},
	} {
		t.Run(c.name, func(t *testing.T) {
			kind, _, _ := eventOf("", []byte(c.data))
			if kind != c.kind {
				t.Fatalf("eventOf = kind %d, want %d", kind, c.kind)
			}
		})
	}
}

func TestReadWholeSealedCompaction(t *testing.T) {
	for _, c := range []struct {
		name  string
		body  string
		empty bool
	}{
		{"sealed compaction", `{"status":"completed","output":[{"type":"compaction","encrypted_content":"seal"}]}`, false},
		{"sealed compaction summary", `{"status":"completed","output":[{"type":"compaction_summary","encrypted_content":"seal"}]}`, false},
		{"sealed context compaction", `{"status":"completed","output":[{"type":"context_compaction","encrypted_content":"seal"}]}`, false},
		{"reasoning and compaction", `{"status":"completed","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"hm"}]},{"type":"compaction","encrypted_content":"seal"}]}`, false},
		{"empty seal", `{"status":"completed","output":[{"type":"compaction","encrypted_content":""}]}`, true},
		{"missing seal", `{"status":"completed","output":[{"type":"compaction"}]}`, true},
		{"numeric seal", `{"status":"completed","output":[{"type":"compaction","encrypted_content":1}]}`, true},
		{"reasoning only", `{"status":"completed","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"hm"}]}]}`, true},
		{"empty output", `{"status":"completed","output":[]}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, empty := readWhole([]byte(c.body))
			if empty != c.empty {
				t.Fatalf("readWhole empty = %v, want %v", empty, c.empty)
			}
		})
	}
	if _, refused, _ := readWhole([]byte(`{"status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[` + sealedCompactionItem + `]}`)); !refused {
		t.Fatal("incomplete content_filter with sealed compaction is no longer refused")
	}
}

func TestNativeResponsesCompactionOnlyKeepsFirstMember(t *testing.T) {
	for _, test := range []struct {
		name   string
		stream string
		seals  int
	}{
		{"done and empty terminal output", sse(sealedCompactionStart, sealedCompactionDone, sealedCompactionCompleted("[]")), 1},
		{"done and terminal output", sse(sealedCompactionStart, sealedCompactionDone, sealedCompactionCompleted("["+sealedCompactionItem+"]")), 2},
		{"terminal output only", sse(sealedCompactionStart, sealedCompactionCompleted("["+sealedCompactionItem+"]")), 1},
		{"done and zero usage", sse(sealedCompactionStart, sealedCompactionDone, sealedCompactionZeroUsageCompleted("[]")), 1},
		{"done and null terminal output", sse(sealedCompactionStart, sealedCompactionDone, sealedCompactionCompleted("null")), 1},
		{"done context_compaction and empty terminal output", sse(sealedCompactionStart, `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"context_compaction","id":"cc_a","encrypted_content":"synthetic-first-seal"}}`, sealedCompactionCompleted("[]")), 1},
		{"after shown reasoning", sse(sealedCompactionStart, sealedCompactionThink, strings.Replace(sealedCompactionDone, `"output_index":0`, `"output_index":1`, 1), sealedCompactionCompleted("[]")), 1},
		{"after shown reasoning, terminal output only", sse(sealedCompactionStart, sealedCompactionThink, sealedCompactionCompleted("["+sealedCompactionItem+"]")), 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fresh(t)
			first := sealedCompactionMember(t, "a", test.stream)
			next := sealedCompactionMember(t, "b", nativeSealedReply("synthetic-next-seal"))
			refusalGroup(t, "a/m", "b/m")
			server := New()
			status, body := sendTo(server, "/v1/responses", sealedCompactionAsk)
			route := lastRoute(server)
			answers, handedOn := answersOf(usage.Load(time.Time{}))
			if status != http.StatusOK || first.n != 1 || next.n != 0 ||
				len(route.Tries) != 1 || len(handedOn) != 0 || len(answers) != 1 ||
				answers[0].Provider != "a" || answers[0].Status != http.StatusOK {
				t.Fatalf("status=%d first=%d next=%d tries=%+v handed_on=%+v answers=%+v body=%s",
					status, first.n, next.n, route.Tries, handedOn, answers, body)
			}
			if strings.Count(body, `"encrypted_content":"synthetic-first-seal"`) != test.seals ||
				strings.Count(body, `"type":"response.completed"`) != 1 {
				t.Fatalf("compaction or terminal event lost or duplicated: %s", body)
			}
		})
	}
}

func TestNativeResponsesCompactionNonAnswersStillHandOn(t *testing.T) {
	emptyItem := strings.Replace(sealedCompactionItem, "synthetic-first-seal", "", 1)
	missingItem := `{"type":"compaction","id":"cmp_a"}`
	numericItem := strings.Replace(sealedCompactionItem, `"synthetic-first-seal"`, `123`, 1)
	added := strings.Replace(sealedCompactionDone, "output_item.done", "output_item.added", 1)
	emptyDone := strings.Replace(sealedCompactionDone, sealedCompactionItem, emptyItem, 1)
	missingDone := strings.Replace(sealedCompactionDone, sealedCompactionItem, missingItem, 1)
	numericDone := strings.Replace(sealedCompactionDone, sealedCompactionItem, numericItem, 1)
	for _, test := range []struct {
		name           string
		stream         string
		status         int
		reason         string
		allowFirstSeal bool
	}{
		{"added only", sse(sealedCompactionStart, added, sealedCompactionCompleted("[]")), 502, emptyEnded, false},
		{"after shown reasoning, added only", sse(sealedCompactionStart, sealedCompactionThink, added, sealedCompactionCompleted("[]")), 502, emptyEnded, true},
		{"missing seal", sse(sealedCompactionStart, missingDone, sealedCompactionCompleted("[]")), 502, emptyEnded, false},
		{"after shown reasoning, missing seal", sse(sealedCompactionStart, sealedCompactionThink, missingDone, sealedCompactionCompleted("[]")), 502, emptyEnded, false},
		{"empty seal", sse(sealedCompactionStart, emptyDone, sealedCompactionCompleted("["+emptyItem+"]")), 502, emptyEnded, false},
		{"numeric seal", sse(sealedCompactionStart, numericDone, sealedCompactionCompleted("["+numericItem+"]")), 502, emptyEnded, false},
		{"progress only", sse(sealedCompactionStart, `data: {"type":"response.in_progress","response":{"id":"resp_a","status":"in_progress"}}`, sealedCompactionCompleted("[]")), 502, emptyEnded, false},
		{"reasoning only", sse(sealedCompactionStart, `data: {"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_a","encrypted_content":"synthetic-reasoning","summary":[{"type":"summary_text","text":"thinking"}]}}`, sealedCompactionCompleted("[]")), 502, emptyEnded, false},
		{"failed", sse(sealedCompactionStart, sealedCompactionDone, sealedCompactionFail), 502, "synthetic upstream failure", false},
		{"incomplete", sse(sealedCompactionStart, sealedCompactionDone, `data: {"type":"response.incomplete","response":{"id":"resp_a","status":"incomplete","incomplete_details":{"reason":"content_filter"},"output":[`+sealedCompactionItem+`]}}`), refusedStatus, "content_filter", false},
		{"ended short", sse(sealedCompactionStart, sealedCompactionDone), 502, errEndedShort.Error(), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fresh(t)
			first := sealedCompactionMember(t, "a", test.stream)
			next := sealedCompactionMember(t, "b", nativeSealedReply("synthetic-next-seal"))
			refusalGroup(t, "a/m", "b/m")
			server := New()
			status, body := sendTo(server, "/v1/responses", sealedCompactionAsk)
			route := lastRoute(server)
			answers, handedOn := answersOf(usage.Load(time.Time{}))
			if status != http.StatusOK || first.n != 1 || next.n != 1 ||
				len(route.Tries) != 2 || len(answers) != 1 || answers[0].Provider != "b" ||
				len(handedOn) != 1 || handedOn[0].Provider != "a" || handedOn[0].Status != test.status ||
				!strings.Contains(handedOn[0].Error, test.reason) ||
				(!test.allowFirstSeal && strings.Contains(body, "synthetic-first-seal")) || !strings.Contains(body, "synthetic-next-seal") ||
				strings.Count(body, `"type":"response.completed"`) != 1 {
				t.Fatalf("status=%d first=%d next=%d tries=%+v handed_on=%+v answers=%+v body=%s",
					status, first.n, next.n, route.Tries, handedOn, answers, body)
			}
		})
	}
}

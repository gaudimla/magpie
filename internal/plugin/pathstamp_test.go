package plugin

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestPathPluginEditRestartsTheHost (yansheng1003 on X: "每次改了需要重新
// magpie"): a plugin added by its path is the user's own code, edited in
// place. The host running had loaded it as it was, and an edit reached it
// only once magpie was quit and opened again. A change to any of its files
// (not its node_modules or .git) now starts the host again; nothing
// changed, or a plugin turned off, does not.
func TestPathPluginEditRestartsTheHost(t *testing.T) {
	storeSandbox(t)
	every := pathsEvery
	pathsEvery = 0 // every look walks: the test is about what is seen, not how often
	t.Cleanup(func() { pathsEvery = every })

	dir := filepath.Join(t.TempDir(), "my-plugin")
	for _, d := range []string{"src", "node_modules/dep", ".git"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	then := time.Now().Add(-time.Hour)
	write := func(rel, body string, at time.Time) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", `{"main":"src/index.js"}`, then)
	write("src/index.js", `export default async () => ({})`, then)
	write("node_modules/dep/index.js", `1`, then)
	write(".git/HEAD", `ref: refs/heads/main`, then)
	file := filepath.Join(t.TempDir(), "solo.js")
	if err := os.WriteFile(file, []byte(`export default async () => ({})`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, then, then); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(List{Plugins: []Entry{{Spec: dir}, {Spec: "file://" + file}}})
	writeList(t, string(b))

	prevStale := hostStale.Swap(false)
	t.Cleanup(func() { hostStale.Store(prevStale) })
	checkList() // the app has seen the plugins as they are
	hostStale.Store(false)
	stale := func() bool { checkList(); return hostStale.Swap(false) }

	if stale() {
		t.Fatal("nothing changed, and the host is stale")
	}
	write("node_modules/dep/index.js", `2`, then.Add(time.Minute))
	write(".git/HEAD", `ref: refs/heads/other`, then.Add(time.Minute))
	if stale() {
		t.Fatal("only its dependencies and .git changed, and the host was started again")
	}
	write("src/index.js", `export default async () => ({ v: 2 })`, then.Add(2*time.Minute))
	if !stale() {
		t.Fatal("the plugin's own code was edited, and the running host goes on with the old code")
	}
	if stale() {
		t.Fatal("one edit restarted the host twice")
	}
	if err := os.WriteFile(file, []byte(`export default async () => ({ v: 2 })`), 0o644); err != nil {
		t.Fatal(err)
	}
	if !stale() {
		t.Fatal("a plugin that is one file was edited, and the running host goes on with the old code")
	}

	// this magpie's own restart takes up the edit: no second restart
	write("src/index.js", `export default async () => ({ v: 3 })`, then.Add(3*time.Minute))
	Restart()
	if stale() {
		t.Fatal("this magpie's own restart was taken for an edit")
	}

	// an edit to a plugin turned off restarts nothing
	b, _ = json.Marshal(List{Plugins: []Entry{{Spec: dir, Off: true}}})
	writeList(t, string(b))
	stale()
	write("src/index.js", `export default async () => ({ v: 4 })`, then.Add(4*time.Minute))
	if stale() {
		t.Fatal("a plugin turned off was edited, and the host was started again")
	}
}

// A late read isn't an edit (#12134), whether the host loaded the plugin
// or it runs in magpie alone. Still pick up a real edit after the read.
func TestSlowPathReadLeavesTheHost(t *testing.T) {
	for _, kind := range []string{"provider", "middleware", "skipped at startup", "loaded during hold", "edited", "deleted", "manifest removed", "replaced"} {
		t.Run(kind, func(t *testing.T) {
			storeSandbox(t)
			dir := t.TempDir()
			main := filepath.Join(dir, "index.js")
			pkg := `{"main":"./index.js"}`
			if kind == "middleware" {
				pkg = `{"magpie":{"middleware":"./index.js"}}`
			}
			put(t, dir, "package.json", pkg)
			put(t, dir, "index.js", "export default {}")
			if InMagpieOnly(dir) != (kind == "middleware") {
				t.Fatal("wrong fixture kind")
			}
			b, _ := json.Marshal(List{Plugins: []Entry{{Spec: dir}}})
			writeList(t, string(b))
			every, prev := pathsEvery, hostStale.Swap(false)
			pathsEvery = 0
			t.Cleanup(func() { pathsEvery = every; hostStale.Store(prev); forgetFiles() })
			if kind == "provider" {
				noteFiles([]Loaded{{Spec: dir, Files: []string{main}}}, nil, time.Now())
			}
			checkList()
			hostStale.Store(false)
			before, seen := epoch(), SeenStampNow()
			_, parts := seenStampParts()
			release := make(chan struct{})
			restore := PathWaitForTest(20 * time.Millisecond)
			defer func() {
				if release != nil {
					restore()
					close(release)
				}
			}()
			_, err := OnPath(dir, "slow", func() (string, error) { <-release; return "", nil })
			if !errors.Is(err, ErrPathHeld) || Held(dir) == "" {
				t.Fatalf("read wasn't held: %v", err)
			}
			pathGates.Lock()
			done := pathGates.m[dir].busy
			pathGates.Unlock()
			if SeenStamp() == seen {
				t.Error("a rule pack can't tell the plugin is held")
			}
			skipped := kind == "skipped at startup"
			if skipped {
				why, _ := pathHold(dir, true)
				if why == "" {
					t.Error("the host didn't skip the plugin")
				}
				noteFiles([]Loaded{{Spec: dir, Error: why}}, parts, time.Now())
			}
			since := time.Now().Add(time.Minute)
			switch kind {
			case "loaded during hold", "edited", "deleted", "manifest removed", "replaced":
				noteFiles([]Loaded{{Spec: dir, Files: []string{main}}}, parts, since)
			}
			restart := skipped
			switch kind {
			case "edited", "replaced":
				fi, err := os.Stat(main)
				if err != nil {
					t.Fatal(err)
				}
				put(t, dir, "index.js", "export default {changed:true}")
				at := since.Add(time.Minute)
				if kind == "replaced" {
					at = fi.ModTime()
				}
				if err := os.Chtimes(main, at, at); err != nil {
					t.Fatal(err)
				}
				restart = true
			case "deleted", "manifest removed":
				file := main
				if kind == "manifest removed" {
					file = filepath.Join(dir, "package.json")
				}
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				restart = true
			}
			checkList()
			late := hostStale.Swap(false)
			restore()
			close(release)
			<-done
			release = nil
			checkList()
			if back := hostStale.Swap(false); late || back != restart || (epoch() != before) != restart {
				t.Errorf("host stale while held %v, after recovery %v (want %v)", late, back, restart)
			}
			if checkList() || hostStale.Swap(false) {
				t.Error("a recovery restarted the host twice")
			}
			if kind == "provider" {
				put(t, dir, "index.js", "export default {changed:true}")
				if !checkList() || !hostStale.Swap(false) || checkList() {
					t.Fatal("an edit must invalidate the host once")
				}
			}
		})
	}
}

// TestPathsLookedAtOnceASecond: checkList runs on every call to a plugin,
// and a path plugin's folder is walked; the walk is made again only once
// pathsEvery has gone by, or plugins.json changed.
func TestPathsLookedAtOnceASecond(t *testing.T) {
	storeSandbox(t)
	every := pathsEvery
	pathsEvery = time.Hour
	t.Cleanup(func() { pathsEvery = every })
	dir := t.TempDir()
	p := filepath.Join(dir, "index.js")
	if err := os.WriteFile(p, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(List{Plugins: []Entry{{Spec: dir}}})
	writeList(t, string(b))
	first := pathsStamp()
	at := time.Now().Add(time.Minute)
	if err := os.WriteFile(p, []byte("22"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(p, at, at)
	if pathsStamp() != first {
		t.Fatal("the folder was walked again inside pathsEvery")
	}
	pathsEvery = 0
	if pathsStamp() == first {
		t.Fatal("the edit wasn't seen once pathsEvery went by")
	}
}

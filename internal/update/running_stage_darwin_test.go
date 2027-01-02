package update

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/yetone/magpie/internal/appdir"
)

// #12224: the swap succeeded, but the previous app couldn't be moved to
// .magpie-old. A second user's process runs from the copy still in payload.
func TestStageKeepsTheReplacedApp(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cache, err := appdir.SystemCache()
	if err != nil {
		t.Fatal(err)
	}
	apps := filepath.Join(t.TempDir(), "Applications")
	bundle := filepath.Join(apps, "magpie.app")
	app(t, bundle, "old")
	program := filepath.Join("Contents", "MacOS", "magpie")
	theirs := startFrom(t, bundle)
	old, err := os.Stat(filepath.Join(bundle, program))
	if err != nil {
		t.Fatal(err)
	}
	stage := stageDir(apps)
	payload := filepath.Join(stage, stagedName)
	app(t, payload, "new")
	rename, open := renameFile, runFrom
	t.Cleanup(func() { renameFile, runFrom = rename, open })
	renameFile = func(from, to string) error {
		if from == payload && filepath.Dir(to) == retiredDir(bundle) {
			return os.ErrPermission
		}
		return rename(from, to)
	}
	if err := Install(payload, bundle); err != nil {
		t.Fatal(err)
	}
	if version(t, bundle) != "new" || version(t, payload) != "old" {
		t.Fatal("the swap didn't leave the old app in the download folder")
	}
	runFrom = func(string) bool { return false } // lsof doesn't see another user's process
	exe := filepath.Join(payload, program)
	alias := filepath.Join(t.TempDir(), "Apps")
	if err := os.Symlink(apps, alias); err != nil {
		t.Fatal(err)
	}
	got, err := freshStageDir(alias)
	if err != nil {
		t.Fatal(err)
	}
	if kept, err := os.Stat(exe); err != nil || !os.SameFile(old, kept) {
		t.Fatalf("next download removed the running program: %v", err)
	}
	if got != filepath.Join(cache, "update") {
		t.Fatalf("next download goes to %s, want the cache", got)
	}
	theirs.Process.Kill()
	theirs.Wait()
	if got, err := freshStageDir(apps); err != nil || got != stage {
		t.Fatalf("after exit: got %q, %v, want %s", got, err, stage)
	}
	if _, err := os.Stat(payload); !os.IsNotExist(err) {
		t.Errorf("the unused copy was not cleared: %v", err)
	}
}

// The cache is itself a possible swap location. Neither a second busy
// folder nor a failed process listing makes the first safe to reuse.
func TestStageChecksBothDownloads(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cache, err := appdir.SystemCache()
	if err != nil {
		t.Fatal(err)
	}
	apps := t.TempDir()
	beside, own := stageDir(apps), filepath.Join(cache, "update")
	first, second := filepath.Join(beside, stagedName), filepath.Join(own, stagedName)
	makeCopy := func(p, v string) string {
		t.Helper()
		app(t, p, v)
		exe := filepath.Join(p, "Contents", "MacOS", "magpie")
		if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exe, []byte(v), 0o755); err != nil {
			t.Fatal(err)
		}
		return exe
	}
	makeCopy(first, "first")
	open, paths := runFrom, exePaths
	t.Cleanup(func() { runFrom, exePaths = open, paths })
	runFrom = func(string) bool { return false }
	exePaths = func() ([]string, error) { return nil, os.ErrPermission }
	if got, err := freshStageDir(apps); err != nil || got != own {
		t.Fatalf("unreadable process list, empty cache: got %q, %v, want %s", got, err, own)
	}
	cacheExe := makeCopy(second, "second")
	refused := func(dir string) {
		t.Helper()
		if got, err := freshStageDir(dir); err == nil || got != "" {
			t.Fatalf("no safe download folder: got %q, %v", got, err)
		}
		if version(t, first) != "first" || version(t, second) != "second" {
			t.Fatal("a possibly running app was changed")
		}
	}
	refused(apps)
	runFrom = func(p string) bool { return p == first }
	exePaths = func() ([]string, error) {
		return []string{cacheExe}, nil
	}
	refused(apps)
	refused(filepath.Join(apps, "missing")) // the cache is the first choice
	runFrom = func(string) bool { return false }
	// Another install has the same names. Keep the copy while the
	// matching path can't be checked; once known distinct, clear ours.
	other := filepath.Join(stageDir(t.TempDir()), stagedName)
	exePaths = func() ([]string, error) {
		return []string{cacheExe, filepath.Join(other, "Contents", "MacOS", "magpie")}, nil
	}
	refused(apps)
	makeCopy(other, "other")
	if got, err := freshStageDir(apps); err != nil || got != beside {
		t.Fatalf("only the cache is in use: got %q, %v, want %s", got, err, beside)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Errorf("the unused payload was not cleared: %v", err)
	}
	if version(t, second) != "second" || version(t, other) != "other" {
		t.Fatal("the download beside the app changed another copy")
	}
}

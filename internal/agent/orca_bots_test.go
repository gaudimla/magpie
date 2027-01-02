package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// Orca shares its standard profiles' bots. Only an isolated data folder
// has bots of its own, even when none has been made there yet (#12116).
func TestOrcaBotsFollowTheDataFolder(t *testing.T) {
	h := syncHome(t)
	for _, key := range []string{"ORCA_USER_DATA_PATH", "ORCA_DEV_USER_DATA_PATH", "ORCA_USER_DATA"} {
		t.Setenv(key, "")
	}
	xdg := filepath.Join(h, "xdg")
	t.Setenv("XDG_DATA_HOME", xdg)
	standard, custom := filepath.Join(h, ".orca"), filepath.Join(h, "Isolated Orca")
	for _, root := range []string{standard, custom} {
		writeAll(t, map[string]string{filepath.Join(root, "bots", "a", "bot.json"): `{"name":"News"}`})
	}
	want := func(root string) {
		t.Helper()
		bots := OrcaBots(h)
		if len(bots) != 1 || bots[0].Dir != filepath.Join(root, "bots", "a") {
			var dirs []string
			for _, b := range bots {
				dirs = append(dirs, b.Dir)
			}
			t.Errorf("bots in %q, want one under %s", dirs, root)
		}
	}
	want(standard)
	for _, key := range []string{"ORCA_USER_DATA", "ORCA_DEV_USER_DATA_PATH", "ORCA_USER_DATA_PATH"} {
		t.Setenv(key, custom)
		want(custom)
		t.Setenv(key, "")
	}
	t.Setenv("ORCA_DEV_USER_DATA_PATH", standard)
	t.Setenv("ORCA_USER_DATA", custom)
	want(custom)
	t.Setenv("ORCA_USER_DATA_PATH", standard)
	want(standard)
	t.Setenv("ORCA_USER_DATA", "")
	t.Setenv("ORCA_DEV_USER_DATA_PATH", "")
	was := orcaOS
	t.Cleanup(func() { orcaOS = was })
	for system, app := range map[string]string{
		"darwin":  filepath.Join(h, "Library", "Application Support", "orca"),
		"windows": filepath.Join(h, "AppData", "Roaming", "Orca"),
		"linux":   filepath.Join(h, ".config", "ORCA"),
	} {
		orcaOS = system
		for _, root := range []string{app, app + "-dev"} {
			t.Setenv("ORCA_USER_DATA_PATH", root)
			want(standard)
		}
	}
	orcaOS = was
	for _, root := range []string{filepath.Join(xdg, "Orca"), filepath.Join(h, ".orca-A1b2c3d4"), "relative"} {
		t.Setenv("ORCA_USER_DATA_PATH", root)
		want(standard)
	}
	for _, root := range []string{filepath.Join(h, "empty"), filepath.Join(h, ".orca-1234567"), filepath.Join(h, "other", ".orca-12345678")} {
		t.Setenv("ORCA_USER_DATA_PATH", root)
		if len(OrcaBots(h)) != 0 {
			t.Errorf("empty isolated profile %q saw the standard bots", root)
		}
	}
}

// The bots made in Orca are found by themselves in ~/.orca/bots, each by
// the name its bot.json gives, and go with their folders (#11377). What
// isn't a bot is not listed: a group's home or a folder with no bot.json,
// one Orca has written half of, one with no name or a name that isn't a
// string, a file, and a folder whose name can't end an agent's id.
func TestOrcaBotsFound(t *testing.T) {
	h := t.TempDir()
	root := filepath.Join(h, ".orca", "bots")
	put := func(folder, bot string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, folder), 0o755); err != nil {
			t.Fatal(err)
		}
		if bot == "" {
			return
		}
		if err := os.WriteFile(filepath.Join(root, folder, "bot.json"), []byte(bot), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	same := func(want ...string) {
		t.Helper()
		var got []string
		for _, a := range OrcaBots(h) {
			got = append(got, a.ID+"="+a.Name)
			if a.Dir != filepath.Join(root, a.ID[len("orca#"):]) || a.Icon != "orca" || !a.Nested || !a.Detected() {
				t.Errorf("%s: %+v", a.ID, a)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("got %q, want %q", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("got %q, want %q", got, want)
			}
		}
	}

	same() // no Orca here
	put("reviewer", `{"id":"b1","name":" Reviewer ","folder":"reviewer","agent":"claude"}`)
	put("daily-news-2", `{"id":"b2","name":"每日新闻"}`)
	put("group", "")
	put("half", `{"id":"b3","name":"Ha`)
	put("nameless", `{"id":"b4","name":"  "}`)
	put("number", `{"id":"b5","name":7}`)
	put("a#b", `{"id":"b6","name":"Hash"}`)
	put(".trash", `{"id":"b7","name":"Trash"}`)
	if err := os.WriteFile(filepath.Join(root, "notes"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	same("orca#daily-news-2=Orca · 每日新闻", "orca#reviewer=Orca · Reviewer")

	// Orca has written the rest of it, and deleted another
	put("half", `{"id":"b3","name":"Half"}`)
	if err := os.RemoveAll(filepath.Join(root, "reviewer")); err != nil {
		t.Fatal(err)
	}
	same("orca#daily-news-2=Orca · 每日新闻", "orca#half=Orca · Half")
}

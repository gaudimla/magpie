package plugin

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// A plugin added by its path (a file or folder of the user's own, as a
// plugin's author has it while writing it) is loaded by the host as it
// was when the host started. An edit to it went unseen until magpie was
// quit and opened again (yansheng1003 on X: "每次改了需要重新magpie"), so
// what the host loaded is looked at as plugins.json is (checkList): once
// its files change, the host is started again with them, as the
// middleware already is (middleware.stamp).

// pathsEvery is how often the path plugins' files are looked at: checkList
// runs on every call to a plugin, and a folder is walked.
var pathsEvery = time.Second

// pathsMax bounds the files looked at in one plugin's folder: a path
// plugin pointed at a large tree is seen changing in its first files only.
const pathsMax = 2000

var pathsSeen struct {
	sync.Mutex
	at    time.Time
	list  string // plugins.json's stamp the paths were found under
	files int    // hostFiles.gen they were found under
	paths pathStamps
}

// The host compares the files it loaded. Readers in magpie itself (rule
// packs) must also notice a held path becoming readable for the first time.
type pathStamps struct {
	host, all string
	parts     map[string]string // each plugin's part of host, by spec
}

// hostFiles are, for each plugin added by its path, the files of its
// folder the last host to load it loaded as modules (Loaded.Files): the
// plugin's code. Only they, and its package.json, are looked at for an
// edit. Its folder holds more than its code: a plugin writes its own
// files there as it runs (the data its panel reads, a cache), and when
// every file was looked at, such a write started the host again, which
// ran the plugin, which wrote it again, every few seconds for hours,
// every other plugin started again with it (lzyleo on Discord). A plugin
// not loaded yet, or one that didn't load, has every file looked at.
var hostFiles struct {
	sync.Mutex
	of  map[string][]string
	gen int
	// The first walk of a new set of loaded files can itself be held.
	// Rebase only when that walk, not the previous one, comes back.
	pending map[string]pathLoad
}

type pathLoad struct {
	before string // this plugin's stamp when the host started
	since  time.Time
}

type pathWalk struct {
	stamp     string
	gen       int  // hostFiles.gen of the walk, not of the caller getting its last answer
	unchanged bool // only the set of files being watched changed
}

// forgetFiles forgets what every host loaded (hostFiles).
func forgetFiles() {
	hostFiles.Lock()
	if len(hostFiles.of) > 0 {
		hostFiles.of, hostFiles.pending = nil, nil
		hostFiles.gen++
	}
	hostFiles.Unlock()
}

// seenStamp is what the host loaded the plugins from: plugins.json and
// what is installed (listStamp), and the files of the plugins added by
// their path.
func seenStamp() string { s, _ := seenStampParts(); return s }

// seenStampHeld is seenStamp with plugins.json and what is installed looked
// at once a request (listStampHeld).
func seenStampHeld() string {
	ls := listStampHeld()
	return ls + "|" + pathsStampPartsAt(ls).host
}

// seenStampParts is seenStamp and each path plugin's part of it.
func seenStampParts() (string, map[string]string) {
	// plugins.json and bun's files are looked at once for both halves:
	// each was four stats, and every request a plugin serves (get) and
	// every list of the plugins (Cached) asks for this
	ls := listStamp()
	ps := pathsStampPartsAt(ls)
	return ls + "|" + ps.host, ps.parts
}

// pathsStamp is the files of every plugin on in plugins.json that was
// added by its path: their names, times and sizes. Walked at most once a
// pathsEvery, unless plugins.json or what the host loaded changed since.
func pathsStamp() string { return pathsStampPartsAt(listStamp()).all }

// pathsStampPartsAt is pathsStamp and each path plugin's part of it, with
// plugins.json's stamp, ls, read already.
func pathsStampPartsAt(ls string) pathStamps {
	pathsSeen.Lock()
	defer pathsSeen.Unlock()
	hostFiles.Lock()
	gen := hostFiles.gen
	if pathsSeen.list == ls && pathsSeen.files == gen && time.Since(pathsSeen.at) < pathsEvery {
		hostFiles.Unlock()
		return pathsSeen.paths
	}
	own, pending := maps.Clone(hostFiles.of), maps.Clone(hostFiles.pending)
	hostFiles.Unlock()
	var b, holds, prior strings.Builder
	var ready []string
	parts := map[string]string{}
	for _, e := range list().Plugins {
		if e.Off || !IsPath(e.Spec) {
			continue
		}
		// onPath gives the last walk while a read is held. That isn't an
		// edit: only a host that skipped the plugin needs a new start
		// when it can be read again (#12134).
		root := Target(e.Spec)
		walk, err := onPath(root, "walk", func() (pathWalk, error) {
			var w strings.Builder
			var unchanged bool
			if fs, ok := own[e.Spec]; ok {
				unchanged = stampFiles(&w, root, fs, pending[e.Spec])
			} else {
				stampPath(&w, root)
			}
			return pathWalk{w.String(), gen, unchanged}, nil
		})
		var part strings.Builder
		why, recovered := pathHold(root, false)
		if err != nil { // no earlier walk
			fmt.Fprintf(&part, "%s\x00held\n", root)
		} else if why != "" {
			fmt.Fprintf(&holds, "%s\x00held\n", root)
		}
		if recovered != 0 {
			fmt.Fprintf(&part, "%s\x00recovered:%d\n", root, recovered)
		}
		part.WriteString(walk.stamp)
		parts[e.Spec] = part.String()
		b.WriteString(part.String())
		if len(pending) != 0 {
			// Compare with the old scope only for a first complete walk
			// whose files all predate the host. Any other edit still shows.
			old := part.String()
			if load, ok := pending[e.Spec]; ok && err == nil && walk.gen == gen {
				ready = append(ready, e.Spec)
				if walk.unchanged {
					old = load.before
				}
			}
			prior.WriteString(old)
		}
	}
	if len(ready) != 0 {
		hostFiles.Lock()
		if gen == hostFiles.gen {
			for _, spec := range ready {
				delete(hostFiles.pending, spec)
			}
			listSeen.Lock()
			if listSeen.set && listSeen.stamp == ls+"|"+prior.String() {
				listSeen.stamp = ls + "|" + b.String()
			}
			listSeen.Unlock()
		}
		hostFiles.Unlock()
	}
	pathsSeen.at, pathsSeen.list, pathsSeen.files = time.Now(), ls, gen
	pathsSeen.paths = pathStamps{host: b.String(), all: b.String() + holds.String(), parts: parts}
	return pathsSeen.paths
}

// stampFiles writes the files the host loaded and the package.json that
// says what to load. On the first walk after init it also checks for an
// edit since the host started. Compare sizes as well as times for files
// in the old walk: a replacement can keep the original time.
func stampFiles(b *strings.Builder, root string, files []string, load pathLoad) bool {
	b.WriteString("loaded;")
	var manifest string
	if st, err := os.Stat(root); err == nil && st.IsDir() {
		manifest = filepath.Join(root, "package.json")
		files = append([]string{manifest}, files...)
	}
	unchanged := !load.since.IsZero()
	for _, p := range files {
		start := b.Len()
		fi, err := os.Stat(p)
		if err != nil {
			fmt.Fprint(b, p, ":gone;")
			if p != manifest { // a folder needn't have a package.json
				unchanged = false
			}
		} else {
			fmt.Fprint(b, p, ":", fi.ModTime().UnixNano(), ":", fi.Size(), ";")
			if !fi.ModTime().Before(load.since) {
				unchanged = false
			}
		}
		if unchanged && strings.Contains(load.before, p+":") && !strings.Contains(load.before, b.String()[start:]) {
			unchanged = false
		}
	}
	return unchanged
}

// noteFiles keeps the files each path plugin's host loaded (hostFiles),
// from the plugins a host just loaded (init's answer). The host was
// started at since, from the plugins as before stamped them. When what
// is looked at changes, so does the stamp, though nothing was edited:
// the stamp magpie has seen is then taken anew, as long as nothing else
// changed (plugins.json, what is installed, the other path plugins) and
// none of the files the host loaded was written since it started, so an
// edit made while it loaded still starts it again.
func noteFiles(ls []Loaded, before map[string]string, since time.Time) {
	moved := false
	hostFiles.Lock()
	defer hostFiles.Unlock()
	for _, l := range ls {
		if !IsPath(l.Spec) {
			continue
		}
		was, known := hostFiles.of[l.Spec]
		if l.Error != "" || len(l.Files) == 0 {
			if known {
				delete(hostFiles.of, l.Spec)
				delete(hostFiles.pending, l.Spec)
				moved = true
			}
			continue
		}
		if known && slices.Equal(was, l.Files) {
			continue
		}
		if hostFiles.of == nil {
			hostFiles.of = map[string][]string{}
			hostFiles.pending = map[string]pathLoad{}
		}
		hostFiles.of[l.Spec] = slices.Clone(l.Files)
		delete(hostFiles.pending, l.Spec)
		if old, ok := before[l.Spec]; ok {
			hostFiles.pending[l.Spec] = pathLoad{old, since}
		}
		moved = true
	}
	if moved {
		hostFiles.gen++ // the next look walks the new set through onPath
	}
}

// stampPath writes root's files to b: root itself when it is a file, else
// what is under it, its dependencies (node_modules) and hidden folders
// (.git) left out.
func stampPath(b *strings.Builder, root string) {
	n := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: as it is, nothing to compare
		}
		if d.IsDir() {
			if p != root && (d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if n++; n > pathsMax {
			return filepath.SkipAll
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			if target, err := os.Readlink(p); err == nil {
				fmt.Fprintf(b, "%s->%s;", p, target)
			}
			if t, err := os.Stat(p); err == nil {
				fi = t
			}
		}
		fmt.Fprint(b, p, ":", fi.ModTime().UnixNano(), ":", fi.Size(), ";")
		return nil
	})
}

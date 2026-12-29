package journal

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

func written(t *testing.T, j *Journal) string {
	t.Helper()
	data, err := json.Marshal(j.state)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

type killed struct {
	step    string
	dir     string
	renamed bool
}

type killer struct {
	t     *testing.T
	dir   string
	disk  disk
	steps []string
	kills []killed
}

func (k *killer) kill(step string, renamed bool) {
	k.t.Helper()
	dir := filepath.Join(k.t.TempDir(), "agent")
	if err := os.CopyFS(dir, os.DirFS(k.dir)); err != nil {
		k.t.Fatal(err)
	}
	k.kills = append(k.kills, killed{step: step, dir: dir, renamed: renamed})
}

func (k *killer) watched() disk {
	renamed := false
	return disk{
		create: func(path string) (*os.File, error) {
			renamed = false
			k.kill("before the temporary file", renamed)
			file, err := k.disk.create(path)
			k.steps = append(k.steps, "create")
			k.kill("after the temporary file", renamed)
			return file, err
		},
		sync: func(file *os.File) error {
			info, err := file.Stat()
			if err != nil {
				return err
			}
			step := "sync the file"
			if info.IsDir() {
				step = "sync the directory"
			}
			k.kill("before: "+step, renamed)
			err = k.disk.sync(file)
			k.steps = append(k.steps, step)
			k.kill("after: "+step, renamed)
			return err
		},
		rename: func(from, to string) error {
			err := k.disk.rename(from, to)
			k.steps = append(k.steps, "rename")
			renamed = true
			k.kill("after the rename", renamed)
			return err
		},
	}
}

func noSync(*os.File) error { return nil }

func TestAKillAtEachStepOfASaveLeavesTheStateBeforeOrAfterTheChange(t *testing.T) {
	t.Parallel()
	at := start
	now := func() time.Time { at = at.Add(time.Second); return at }
	dir := t.TempDir()
	j, err := Open(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	j.disk.sync = noSync
	k := &killer{t: t, dir: dir, disk: j.disk}
	j.disk = k.watched()

	var turn, first string
	begin := func(kind Kind, message string) func() error {
		return func() error {
			begun, err := j.BeginTurn(kind, message)
			turn = begun.ID
			return err
		}
	}
	end := func(ending Ending) func() error {
		return func() error { _, err := j.EndTurn(turn, ending); return err }
	}
	busy := func(message string) func() error {
		return func() error { _, err := j.Busy(message); return err }
	}
	changes := []struct {
		name string
		do   func() error
	}{
		{"NewRun", func() error { return j.NewRun("run-1") }},
		{"SetConversation", func() error { return j.SetConversation(Conversation{ID: "conversation-1", Directory: "/work"}) }},
		{"BeginTurn for a message", begin(KindWork, "message-1")},
		{"Shown", func() error { return j.Shown(turn, "message-1") }},
		{"SetLaunch", func() error { return j.SetLaunch(launch(1)) }},
		{"Busy", busy("message-2")},
		{"Read", func() error { return j.Read(turn, "message-2") }},
		{"Saved", func() error { return j.Saved("report-1") }},
		{"EndTurn completed", func() error { first = turn; return end(Ending{Reason: launcherwire.EndReasonCompleted})() }},
		{"BeginTurn of a compaction", begin(KindCompact, "")},
		{"EndTurn failed", end(Ending{Reason: launcherwire.EndReasonFailed, NextTry: start.Add(time.Hour)})},
		{"BeginTurn of the program", begin(KindProgram, "")},
		{"Busy before the stop", busy("message-3")},
		{"Stop", func() error { return j.Stop(turn) }},
		{"EndTurn stopped", end(Ending{Reason: launcherwire.EndReasonCompleted})},
		{"Confirm", func() error { return j.Confirm(first) }},
		{"ClearLaunch", j.ClearLaunch},
		{"NewRun again", func() error { return j.NewRun("run-2") }},
	}
	kills := 0
	for _, change := range changes {
		before := written(t, j)
		k.steps, k.kills = nil, nil
		if err := change.do(); err != nil {
			t.Fatalf("%s: %v", change.name, err)
		}
		after := written(t, j)
		if before == after {
			t.Errorf("%s changed nothing", change.name)
		}
		if want := []string{"create", "sync the file", "rename", "sync the directory"}; !slices.Equal(k.steps, want) {
			t.Errorf("%s took the steps %q, want one save with the steps %q", change.name, k.steps, want)
		}
		for _, kill := range append(k.kills, killed{step: "after the method returned", dir: dir, renamed: true}) {
			kills++
			want, which := before, "before"
			if kill.renamed {
				want, which = after, "after"
			}
			opened, err := Open(kill.dir, now)
			if err != nil {
				t.Errorf("%s, killed %s: open: %v", change.name, kill.step, err)
				continue
			}
			if got := written(t, opened); got != want {
				t.Errorf("%s, killed %s:\n got %s\nwant the state %s the change:\n     %s", change.name, kill.step, got, which, want)
			}
			if left := names(t, kill.dir); slices.ContainsFunc(left, func(name string) bool { return name != fileName }) {
				t.Errorf("%s, killed %s: the directory has %q after the open", change.name, kill.step, left)
			}
		}
	}
	if want := len(changes) * 8; kills != want {
		t.Errorf("the test killed %d times, want %d", kills, want)
	}
}

func TestAFailedSaveChangesNothingInMemory(t *testing.T) {
	t.Parallel()
	failure := errors.New("the disk is full")
	steps := map[string]func(*disk){
		"create": func(d *disk) { d.create = func(string) (*os.File, error) { return nil, failure } },
		"sync the file": func(d *disk) {
			d.sync = func(*os.File) error { return failure }
		},
		"rename": func(d *disk) { d.rename = func(string, string) error { return failure } },
		"sync the directory": func(d *disk) {
			sync := d.sync
			d.sync = func(file *os.File) error {
				if info, err := file.Stat(); err != nil || info.IsDir() {
					return errors.Join(failure, err)
				}
				return sync(file)
			}
		},
	}
	for step, fail := range steps {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.must(r.SetLaunch(launch(1)))
			turn := r.begin("message-1")
			before, working := written(t, r.Journal), r.disk
			fail(&r.disk)
			if _, err := r.EndTurn(turn, Ending{Reason: launcherwire.EndReasonCompleted}); !errors.Is(err, failure) {
				t.Errorf("EndTurn = %v, want the error of the disk", err)
			}
			if err := r.SetLaunch(launch(2)); !errors.Is(err, failure) {
				t.Errorf("SetLaunch = %v, want the error of the disk", err)
			}
			if after := written(t, r.Journal); after != before {
				t.Errorf("after the failed saves:\n got %s\nwant %s", after, before)
			}
			if left := names(t, r.dir); !slices.Equal(left, []string{fileName}) {
				t.Errorf("after the failed saves the directory has %q", left)
			}
			r.disk = working
			r.must(r.SetLaunch(launch(1)))
			r.reopen()
			if after := written(t, r.Journal); after != before {
				t.Errorf("opened after a save that repeats the state in memory:\n got %s\nwant %s", after, before)
			}
		})
	}
}

func TestAnEmptyJournalIsPrivateOnTheRealDisk(t *testing.T) {
	t.Parallel()
	shared := t.TempDir()
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{shared, filepath.Join(shared, "agent")} {
		j, err := Open(dir, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if got := written(t, j); got != `{"v":1}` {
			t.Errorf("a new journal is %s", got)
		}
		if err := j.NewRun("run-1"); err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]fs.FileMode{dir: 0o700, filepath.Join(dir, fileName): 0o600} {
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != want {
				t.Errorf("the mode of %s is %o, want %o", path, got, want)
			}
		}
	}
}

func TestOpenRefusesAFileThatItCannotRead(t *testing.T) {
	t.Parallel()
	files := map[string]func(path string) error{
		"not JSON":        func(path string) error { return os.WriteFile(path, []byte("{\"v\":1"), 0o600) },
		"empty":           func(path string) error { return os.WriteFile(path, nil, 0o600) },
		"null":            func(path string) error { return os.WriteFile(path, []byte("null"), 0o600) },
		"no version":      func(path string) error { return os.WriteFile(path, []byte("{}"), 0o600) },
		"another version": func(path string) error { return os.WriteFile(path, []byte("{\"v\":2}"), 0o600) },
		"a directory":     func(path string) error { return os.Mkdir(path, 0o700) },
	}
	for name, write := range files {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, fileName)
			if err := write(path); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(dir, time.Now); err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("Open = %v, want an error that names %s", err, path)
			}
		})
	}
}

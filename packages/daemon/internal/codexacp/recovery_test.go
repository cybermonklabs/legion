package codexacp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func (f *codexFixture) at(home, generation, fresh string) {
	f.home = home
	f.openedPath = filepath.Join(home, rolloutPath)
	f.cfg.Env = []string{"CODEX_HOME=" + home, "LEGION_CODEX_FRESH_GENERATION=" + fresh}
	f.cfg.ThreadFile = filepath.Join(home, "thread-"+generation+".json")
	f.cfg.Marketplace = ""
}

func newGeneration(t *testing.T, f *codexFixture, generation, fresh string) {
	t.Helper()
	home := filepath.Join(filepath.Dir(f.home), generation)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(home, "config.toml"), "model = \"gpt-5.5\"\n")
	f.at(home, generation, fresh)
}

func writeRollout(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, path, body)
}

func markerJSON(t *testing.T, marker threadMarker) string {
	t.Helper()
	data, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPrepareRefusesALaunchBesideAThreadThatNoLaunchRecorded(t *testing.T) {
	t.Parallel()
	for _, written := range []string{"only its rollout", "its rollout and its marker"} {
		t.Run(written, func(t *testing.T) {
			f := newCodexFixture(t)
			f.cfg.Marketplace = ""
			writeRollout(t, f.openedPath, rolloutHead+"\n")
			if written != "only its rollout" {
				writeFixture(t, f.cfg.ThreadFile, markerJSON(t, threadMarker{ThreadID: rootThread, TranscriptPath: f.openedPath}))
			}
			newGeneration(t, f, "8", "0")
			if _, err := f.prepare(t); err == nil {
				t.Fatal("an ordinary launch passed another launch's thread")
			}
			if f.starts != 0 {
				t.Fatalf("Codex was started %d times beside the unrecorded thread", f.starts)
			}
			newGeneration(t, f, "9", "9")
			if _, err := f.prepare(t); err != nil {
				t.Fatalf("an explicitly fresh launch was refused: %v", err)
			}
			if got := f.marker(t, "thread-9.json").TranscriptPath; got != f.openedPath {
				t.Fatalf("the fresh launch is bound to %s, want %s", got, f.openedPath)
			}
		})
	}
}

func TestPrepareRetriesAHomeInWhichNoThreadOpened(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	f.cfg.start = func(context.Context) (io.ReadWriteCloser, error) { return nil, os.ErrNotExist }
	if _, err := f.prepare(t); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing executable answered %v", err)
	}
	f.cfg.start = f.start
	f.cfg.ThreadFile = filepath.Join(f.home, "thread-8.json")
	if _, err := f.prepare(t); err != nil {
		t.Fatalf("the retry in the same home: %v", err)
	}
	if f.marker(t, "thread-7.json") != f.marker(t, "thread-8.json") {
		t.Fatal("the retry left its home without the original marker that a later launch resumes from")
	}
}

func TestPrepareContinuesAThreadWhoseLaunchDiedBeforeItsMarker(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	writeRollout(t, f.openedPath, rolloutHead+"\n")
	want := threadMarker{ThreadID: rootThread, TranscriptPath: f.openedPath}
	writeFixture(t, filepath.Join(f.home, openingMarker), markerJSON(t, want))
	f.cfg.ThreadFile = filepath.Join(f.home, "thread-8.json")
	prepared, err := f.prepare(t)
	if err != nil {
		t.Fatal(err)
	}
	if prepared.ThreadID != rootThread {
		t.Fatalf("the launch is bound to %q, want the thread that was opening", prepared.ThreadID)
	}
	for _, name := range []string{"thread-7.json", "thread-8.json"} {
		if got := f.marker(t, name); got != want {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
	for _, method := range f.methods() {
		if method == "thread/start" {
			t.Error("a second thread was opened beside the one that was opening")
		}
	}
}

func TestPrepareRefusesARolloutOfAnotherThread(t *testing.T) {
	t.Parallel()
	f := newCodexFixture(t)
	writeRollout(t, f.openedPath, `{"type":"session_meta","payload":{"id":"`+otherThread+`"}}`+"\n")
	writeFixture(t, filepath.Join(f.home, openingMarker), markerJSON(t, threadMarker{ThreadID: rootThread, TranscriptPath: f.openedPath}))
	if _, err := f.prepare(t); err == nil {
		t.Fatal("a rollout of another thread was accepted")
	}
	if f.starts != 0 {
		t.Fatalf("Codex was started %d times on the conflicting rollout", f.starts)
	}
}

func TestPrepareJudgesAnInterruptedFirstWrite(t *testing.T) {
	t.Parallel()
	const header = `{"timestamp":"2026-12-26T06:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"session_id":"` + rootThread + `","id":"` + rootThread + `"`
	for _, tc := range []struct {
		name, body, beside  string
		retry, resume, link bool
	}{
		{name: "empty file", retry: true},
		{name: "interrupted timestamp", body: `{"timestamp":"2026-12-`, retry: true},
		{name: "interrupted matching header", body: header + `,"cwd":"/partial`, retry: true},
		{name: "complete header without newline", body: header + `}}`, resume: true},
		{name: "torn foreign header", body: `{"timestamp":"2026-12-26T06:00:00.000Z","type":"session_meta","payload":{"session_id":"f`},
		{name: "torn foreign thread id", body: `{"timestamp":"2026-12-26T06:00:00.000Z","ordinal":0,"type":"session_meta","payload":{"session_id":"` + rootThread + `","id":"f`},
		{name: "invalid JSON", body: header + ` INVALID`},
		{name: "another record follows", body: header + "\n{}\n"},
		{name: "another transcript beside it", body: header, beside: "sessions/other.jsonl"},
		{name: "an original marker beside it", body: header, beside: "thread-7.json"},
		{name: "a later marker beside it", body: header, beside: "thread-8.json"},
		{name: "a second link to it", body: header, link: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCodexFixture(t)
			f.cfg.ThreadFile = filepath.Join(f.home, "thread-9.json")
			writeRollout(t, f.openedPath, tc.body)
			before, err := os.Stat(f.openedPath)
			if err != nil {
				t.Fatal(err)
			}
			binding := threadMarker{ThreadID: rootThread, TranscriptPath: f.openedPath}
			writeFixture(t, filepath.Join(f.home, openingMarker), markerJSON(t, binding))
			if tc.beside != "" {
				writeFixture(t, filepath.Join(f.home, tc.beside), markerJSON(t, binding))
			}
			if tc.link {
				if err := os.Link(f.openedPath, filepath.Join(f.home, "rollout-link")); err != nil {
					t.Fatal(err)
				}
			}
			lock, err := prepareNativeLaunch(&f.cfg)
			if lock != nil {
				defer func() { _ = lock.Close() }()
			}
			switch {
			case tc.retry:
				if err != nil || f.cfg.recoveredThread.ThreadID != "" {
					t.Fatalf("a retry after a torn first write = %v, %v", f.cfg.recoveredThread, err)
				}
				if _, err := os.Lstat(f.openedPath); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the unfinished rollout still has the active path: %v", err)
				}
				requireOneCopy(t, f.home, before, tc.body)
				return
			case tc.resume:
				if err != nil || f.cfg.recoveredThread != binding {
					t.Fatalf("a complete first record did not resume: %v, %v", f.cfg.recoveredThread, err)
				}
			case err == nil || lock != nil:
				t.Fatalf("an ambiguous rollout passed recovery: %v", f.cfg.recoveredThread)
			}
			if current, err := os.Stat(f.openedPath); err != nil || !os.SameFile(before, current) {
				t.Fatalf("recovery replaced the active rollout: %v", err)
			}
			if got, err := os.ReadFile(f.openedPath); string(got) != tc.body || err != nil {
				t.Fatalf("recovery changed the active rollout: %q, %v", got, err)
			}
		})
	}
}

func requireOneCopy(t *testing.T, home string, original os.FileInfo, body string) {
	t.Helper()
	copies := 0
	err := filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
		if err != nil || !os.SameFile(original, info) {
			return err
		}
		copies++
		got, err := os.ReadFile(path)
		if string(got) != body {
			t.Errorf("the saved first write = %q, want %q", got, body)
		}
		return err
	})
	if err != nil || copies != 1 {
		t.Fatalf("the home keeps %d copies of the unfinished rollout, want 1 (%v)", copies, err)
	}
}

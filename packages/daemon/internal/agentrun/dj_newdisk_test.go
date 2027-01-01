package agentrun_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

func init() {
	djNewWorkspace = func(settings *agentrun.Settings, made time.Time) { settings.NewWorkspace = made }
}

// The sentence in front of a prompt that the program takes and does not show, a job that ends in that turn,
// and a stop of the turn by a person. Its twin with a stopped-job note, which builds without the commit, is
// TestDJStoppedNoteAfterAStoppedHiddenTurnAndAJob.
func TestDJSentenceAfterAStoppedHiddenTurnAndAJob(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.settings.Log = slog.New(slog.DiscardHandler)
		r.agent.Play = djHidePlay
		r.launch()
		r.turn("m0", "[m0] Earlier work.").next()
		pass(time.Minute)
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(r.dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			switch entry.Name() {
			case "config", "role.md", "work":
				continue
			}
			if err := os.RemoveAll(filepath.Join(r.dir, entry.Name())); err != nil {
				t.Fatal(err)
			}
		}
		pass(time.Hour)
		r.settings.NewWorkspace = time.Now().UTC()
		r.launch()
		djHiddenStopWithJob(t, r)
	})
}

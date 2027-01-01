package agentrun_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
)

const counted = `{"id":"r2","status":"accepted"}`

func launchOf(attempt string, number uint64) journal.Launch {
	return journal.Launch{Issue: "LEG-7", Task: "build", Attempt: attempt, Number: number, BindingID: "b1"}
}

func (r *rig) turnThatSaves(message string, reports ...launcherwire.SavedReport) (paths []string) {
	r.t.Helper()
	r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		for _, saved := range reports {
			paths = append(paths, filepath.Join(r.settings.Saved, r.save(saved)+launcherwire.SavedRequestSuffix))
		}
		return agentruntest.Outcome{}
	}
	r.turn(message, "Do "+message+".").next()
	pass(time.Minute)
	return paths
}

func (r *rig) savedFiles() (names []string) {
	r.t.Helper()
	files, err := os.ReadDir(r.settings.Saved)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, file := range files {
		if file.Name() != launcherwire.TaskFile {
			names = append(names, file.Name())
		}
	}
	return names
}

func reportOf(attempt string, launch uint64, savedAt time.Duration) launcherwire.SavedReport {
	saved := report()
	saved.Attempt, saved.Launch, saved.SavedAt = attempt, launch, saved.SavedAt.Add(savedAt)
	return saved
}

func TestALateReportStaysUntilItIsOfNoUse(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]func(r *rig){
		"a report of its attempt counts": func(r *rig) {
			r.daemon.receipt = counted
			r.turnThatSaves("m3", reportOf("a1", 2, time.Hour))
		},
		"another attempt starts": func(r *rig) {
			r.startTask(launchOf("a2", 1))
			r.turnThatSaves("m3")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				late := r.turnThatSaves("m1", reportOf("a1", 1, 0))
				r.startTask(launchOf("a1", 2))
				r.turnThatSaves("m2")
				if files := r.savedFiles(); len(files) != 2 || !slices.Contains(files, filepath.Base(late[0])) {
					t.Fatalf("the disk has %v while the task of the late report goes on, want the report and its answer", files)
				}
				after(r)
				if files := r.savedFiles(); slices.Contains(files, filepath.Base(late[0])) {
					t.Fatalf("the disk still has the late report: %v", files)
				}
			})
		})
	}
}

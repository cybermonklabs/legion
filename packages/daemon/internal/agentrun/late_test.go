package agentrun_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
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

func (r *rig) mayStart(launch journal.Launch) launcherwire.MayStart {
	r.t.Helper()
	r.daemon.answer = agentrun.StartAnswer{Launch: launch}
	answer, may := r.startTask().(launcherwire.MayStart)
	if !may {
		r.t.Fatalf("got the answer %+v, want may-start", answer)
	}
	return answer
}

func (r *rig) savedFiles() (names []string) {
	r.t.Helper()
	files, err := os.ReadDir(r.settings.Saved)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, file := range files {
		names = append(names, file.Name())
	}
	return names
}

func reportOf(attempt string, launch uint64, savedAt time.Duration) launcherwire.SavedReport {
	saved := report()
	saved.Attempt, saved.Launch, saved.SavedAt = attempt, launch, saved.SavedAt.Add(savedAt)
	return saved
}

func TestAReportThatCameTooLateComesWithTheNextStartOfItsTask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		first := r.turnThatSaves("m1", reportOf("a1", 1, 0))
		if answer := r.mayStart(launchOf("a1", 1)); answer.EarlierReport != "" {
			t.Errorf("the launch that wrote the report gets it as the report of an earlier one: %s", answer.EarlierReport)
		}
		if answer := r.mayStart(launchOf("a1", 2)); answer.EarlierReport != first[0] {
			t.Errorf("the next launch gets the report %q, want %q: it does the same work again", answer.EarlierReport, first[0])
		}
		second := r.turnThatSaves("m2", reportOf("a1", 1, time.Hour), reportOf("a1", 2, 2*time.Hour))
		answer := r.mayStart(launchOf("a1", 3))
		if answer.EarlierReport != second[1] {
			t.Errorf("the next launch gets the report %q, want the newest one, %q", answer.EarlierReport, second[1])
		}
		if _, err := os.Stat(answer.EarlierReport); err != nil {
			t.Error(err)
		}
		if files := r.savedFiles(); len(files) != 6 {
			t.Errorf("the disk has %v, want the three reports with their answers", files)
		}
		if answer := r.mayStart(launchOf("a2", 4)); answer.EarlierReport != "" {
			t.Errorf("another attempt gets the report %q", answer.EarlierReport)
		}
	})
}

func TestAReportThatWasTakenOrRefusedIsNoEarlierReport(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"taken": counted, "an answer without a status": `{"id":"r2"}`, "an answer that is no receipt": "<html>",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				var given string
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					r.save(report())
					given = r.mayStart(launchOf("a1", 2)).EarlierReport
					return agentruntest.Outcome{}
				}
				r.launch()
				r.daemon.receipt = body
				r.turn("m1", "Do it.").next()
				pass(time.Minute)
				if given != "" {
					t.Fatalf("the next launch gets the report %q, but it did not come too late", given)
				}
			})
		})
	}
}

func TestALateReportStaysUntilItIsOfNoUse(t *testing.T) {
	t.Parallel()
	for name, after := range map[string]func(r *rig){
		"a report of its attempt counts": func(r *rig) {
			r.daemon.receipt = counted
			r.turnThatSaves("m3", reportOf("a1", 2, time.Hour))
		},
		"another attempt starts": func(r *rig) {
			r.mayStart(launchOf("a2", 1))
			r.turnThatSaves("m3")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := start(t)
				late := r.turnThatSaves("m1", reportOf("a1", 1, 0))
				r.mayStart(launchOf("a1", 2))
				r.turnThatSaves("m2")
				if files := r.savedFiles(); len(files) != 2 || !slices.Contains(files, filepath.Base(late[0])) {
					t.Fatalf("the disk has %v while the task of the late report goes on, want the report and its answer", files)
				}
				after(r)
				if files := r.savedFiles(); len(files) != 0 {
					t.Fatalf("the disk still has %v", files)
				}
			})
		})
	}
}

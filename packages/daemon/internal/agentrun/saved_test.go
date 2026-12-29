package agentrun_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func TestReportGoesOutBeforeTheEndOfItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			r.save(report())
			r.save(wait())
			return agentruntest.Outcome{}
		}
		sent, declared := 0, 0
		r.daemon.onEnd = func() { sent, declared = len(r.host.ran("resend")), len(r.daemon.waits) }
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Second)
		if sent != 1 || declared != 1 {
			t.Fatalf("before the end of the turn, %d reports and %d waits went out, want one of each", sent, declared)
		}
		if end := r.daemon.ends()[0]; len(end.Saved) != 2 {
			t.Fatalf("the end names the keys %q, want the report and the wait", end.Saved)
		}
	})
}

func TestEndsComeInOrderWhenTheDaemonIsBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.set(func(d *daemon) { d.down = true })
		first := r.turn("m1", "Do it.").next().(launcherwire.TurnStarted).Turn
		pass(time.Hour)
		second := r.turn("m2", "And this.").next().(launcherwire.TurnStarted).Turn
		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		pass(3 * time.Hour)
		r.daemon.set(func(d *daemon) { d.down = false })
		pass(5 * time.Minute)
		ends := r.daemon.ends()
		if len(ends) != 2 || ends[0].Turn != first || ends[1].Turn != second {
			t.Fatalf("the daemon got the ends %+v, want those of %s and %s", ends, first, second)
		}
	})
}

func TestStartTaskWaitsForAReportWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.answer = agentrun.StartAnswer{Launch: firstLaunch}
		r.host.refuse("all", true)
		r.save(report())
		if answer, waits := r.startTask().(launcherwire.MustWait); !waits || answer.Reason == "" {
			t.Fatalf("got the answer %+v, want wait with its reason", answer)
		}
		if r.daemon.asked != 0 {
			t.Fatal("the daemon was asked for a task while a report had no answer")
		}
		r.host.refuse("all", false)
		if _, may := r.startTask().(launcherwire.MayStart); !may {
			t.Fatal("the agent may not start after its report has an answer")
		}
	})
}

func TestStartTaskPassesTheDaemonsAnswerOn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		if answer, none := r.startTask().(launcherwire.NoTask); !none {
			t.Fatalf("got the answer %+v, want none", answer)
		}
		r.daemon.answer = agentrun.StartAnswer{Wait: "The project is paused."}
		if answer, waits := r.startTask().(launcherwire.MustWait); !waits || answer.Reason != "The project is paused." {
			t.Fatalf("got the answer %+v, want the daemon's reason", answer)
		}
		r.daemon.down = true
		if answer, waits := r.startTask().(launcherwire.MustWait); !waits || answer.Reason == "" {
			t.Fatalf("got the answer %+v, want wait while the daemon is down", answer)
		}
		r.daemon.down, r.daemon.answer = false, agentrun.StartAnswer{Launch: firstLaunch}
		answer, may := r.startTask().(launcherwire.MayStart)
		if !may || answer.Issue != "LEG-7" || answer.Task != "build" || answer.Attempt != "a1" || answer.Launch != 1 || answer.BindingID != "b1" {
			t.Fatalf("got the answer %+v, want may-start with the launch", answer)
		}
		kept, err := journal.Open(r.settings.Journal, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if launch, _ := kept.Launch(); launch != firstLaunch {
			t.Fatalf("the journal has the launch %+v, want %+v", launch, firstLaunch)
		}
	})
}

func TestReportWithoutAnAnswerComesAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			key = r.save(report())
			return agentruntest.Outcome{}
		}
		r.launch()
		r.host.refuse("all", true)
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		tries := len(r.host.ran("resend"))
		if tries < 10 || tries > 100 {
			t.Fatalf("the report was sent %d times in an hour", tries)
		}
		wantReasons(t, r, launcherwire.EndReasonCompleted)
		r.host.refuse("all", false)
		pass(5 * time.Minute)
		if _, err := os.Stat(filepath.Join(r.settings.Saved, key+launcherwire.SavedAnswerSuffix)); err != nil {
			t.Fatalf("the report has no answer: %v", err)
		}
		tries = len(r.host.ran("resend"))
		pass(time.Hour)
		if got := len(r.host.ran("resend")); got != tries {
			t.Fatalf("a report with an answer was sent %d times more", got-tries)
		}
	})
}

func TestWaitIsDeclaredOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var answer launcherwire.DeclareWaitAnswer
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			key = r.save(wait())
			answer = r.declareWait(key)
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(time.Hour)
		if answered, ok := answer.(launcherwire.WaitAnswered); !ok || answered.Status != 201 || answered.Body != `{"declared":true}` {
			t.Fatalf("got the answer %+v, want Dispatch's", answer)
		}
		if len(r.daemon.waits) != 1 {
			t.Fatalf("the daemon got the wait %d times, want once", len(r.daemon.waits))
		}
		if files, err := os.ReadDir(r.settings.Saved); err != nil || len(files) != 0 {
			t.Fatalf("the files %v of the finished wait are left (%v)", files, err)
		}
	})
}

func TestWaitWithoutAnAnswerIsSavedAndComesAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		r.daemon.set(func(d *daemon) { d.down = true })
		key := r.save(wait())
		if answer, saved := r.declareWait(key).(launcherwire.WaitSaved); !saved {
			t.Fatalf("got the answer %+v, want saved", answer)
		}
		r.daemon.set(func(d *daemon) { d.down = false })
		pass(5 * time.Minute)
		if _, err := os.Stat(filepath.Join(r.settings.Saved, key+launcherwire.SavedRequestSuffix)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the declared wait is still on the disk: %v", err)
		}
	})
}

func TestUnknownWaitIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := start(t)
		for _, key := range []string{"8e6bf817-2eff-481a-a548-19e2b661c673", "../journal/journal", r.save(report())} {
			if answer, ok := r.declareWait(key).(launcherwire.WaitAnswered); !ok || answer.Status != 404 {
				t.Errorf("the key %s got the answer %+v, want 404", key, answer)
			}
		}
	})
}

package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func failsUntil(next time.Time, saved ...string) func(*shimwire.LauncherTurnEnd) {
	return func(end *shimwire.LauncherTurnEnd) {
		end.Reason, end.NextTry, end.Saved = launcherwire.EndReasonFailed, next, saved
		end.Error = &shimwire.LauncherTurnError{Code: "server_error", Message: "API Error: 529 Overloaded"}
	}
}

func atTheLimit(saved ...string) func(*shimwire.LauncherTurnEnd) {
	return failsUntil(time.Time{}, saved...)
}

func (r *taskNoticeRig) wantArchitectReads(t *testing.T, says ...string) {
	t.Helper()
	for key, reason := range r.architect {
		for _, want := range says {
			if !strings.Contains(reason, want) {
				t.Errorf("the notice %s does not say %q:\n%s", key, want, reason)
			}
		}
	}
}

func ofEachReading(t *testing.T, test func(t *testing.T, read bool)) {
	for name, read := range map[string]bool{"the agent had read its task": true, "the agent had not read its task": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, read)
		})
	}
}

func TestTheArchitectHearsOfAModelErrorThatIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	ofEachReading(t, func(t *testing.T, read bool) {
		rig := newNoticeRigOf(t)
		rig.authority.textRead = read
		rig.endsTurn("turn-1", failsUntil(rig.at.Add(20*time.Minute)))
		rig.passes(15 * time.Minute)
		rig.wantHeard(t, "while the launcher waits for its new try", 0, 0)
		rig.beginsTurn("turn-2")
		rig.passes(time.Minute)
		rig.endsTurn("turn-2", atTheLimit())
		rig.passes(idleBeforeQuestion)
		rig.wantHeard(t, "before half a minute without a turn", 0, 0)
		rig.passes(time.Hour)
		rig.wantHeard(t, "an hour after the last try", 0, 1)
		rig.wantArchitectReads(t, "implementer of "+startTaskIssue, "build", startTaskAttempt, "server_error API Error: 529 Overloaded")

		rig.newDaemon(rig.notices.launches, givesWork)
		rig.says("", "turn-2")
		rig.passes(time.Hour)
		rig.wantHeard(t, "after a restart of the daemon", 0, 1)
	})
}

func TestTheArchitectHearsOfLaterModelErrorsAtMostOnceInAnHour(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.endsTurn("turn-1", atTheLimit())
	rig.passes(20 * time.Minute)
	rig.wantHeard(t, "after the first turn", 0, 1)
	for _, turn := range []string{"turn-2", "turn-3"} {
		rig.endsTurn(turn, atTheLimit())
		rig.passes(10 * time.Minute)
	}
	rig.wantHeard(t, "forty minutes after the first word", 0, 1)
	rig.passes(30 * time.Minute)
	rig.wantHeard(t, "an hour after the first word", 0, 2)
	rig.passes(3 * time.Hour)
	rig.wantHeard(t, "with no turn since then", 0, 2)
	rig.endsTurn("turn-4", nil)
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "after a turn that ended well", 1, 2)
}

func TestATurnThatSavedARequestBeforeItsModelErrorIsOver(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	reportWith(report.Applied)(rig)
	rig.endsTurn("turn-1", atTheLimit("report-1"))
	rig.passes(time.Hour)
	rig.wantHeard(t, "with a report that counts", 0, 0)

	rig = newAskedRig(t)
	rig.endsTurn("turn-1", rig.saysItWaits("wait-1", false))
	rig.passes(time.Minute)
	rig.endsTurn("turn-2", atTheLimit("wait-gone"))
	rig.passes(time.Hour)
	rig.wantHeard(t, "with no report and no wait that stands", 1, 0)
	if kinds := rig.kinds(t); kinds[0] != "report-missing" {
		t.Errorf("the agent got the message %q, want report-missing", kinds[0])
	}
}

func TestAnAgentThatStartsAgainAfterAModelErrorGoesOnWithItsTask(t *testing.T) {
	t.Parallel()
	ofEachReading(t, func(t *testing.T, read bool) {
		rig := newNoticeRigOf(t)
		rig.authority.textRead = read
		rig.endsTurn("turn-1", atTheLimit())
		rig.passes(time.Hour)
		rig.wantHeard(t, "after the model error", 0, 1)
		rig.startsAgain()
		rig.passes(time.Minute)
		want := []string{"task-waiting", "task-waiting"}
		if read {
			want = []string{"report-missing"}
		}
		if kinds := rig.kinds(t); !slices.Equal(kinds, want) || len(rig.architect) != 1 {
			t.Errorf("a minute after the new start: the agent got the messages %q and its architect %d, want %q and 1", kinds, len(rig.architect), want)
		}
	})
}

func TestNobodyHearsOfAModelErrorWhileTheProjectIsPaused(t *testing.T) {
	t.Parallel()
	held := taskWorkPaused
	rig := newTaskNoticeRig(t, func(context.Context, string) (taskWorkHold, error) { return held, nil }, nil)
	rig.authority.textRead = true
	rig.endsTurn("turn-1", atTheLimit())
	rig.passes(time.Hour)
	rig.wantHeard(t, "in the pause", 0, 0)
	held = taskWorkFree
	rig.passes(time.Minute)
	rig.wantHeard(t, "after the pause", 0, 1)
}

func TestNobodyHearsOfAModelErrorWhenTheNextTurnBegan(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	reads := rig.notices.idle.snapshot
	rig.notices.idle.snapshot = func(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
		rig.beginsTurn("turn-2")
		return reads(ctx, issue)
	}
	rig.endsTurn("turn-1", atTheLimit())
	rig.passes(time.Hour)
	if rig.snapshots == 0 {
		t.Fatal("nobody read the issue in an hour, so this shows nothing")
	}
	rig.wantHeard(t, "while the next turn runs", 0, 0)
	rig.notices.idle.snapshot = reads
	rig.endsTurn("turn-2", atTheLimit())
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "when that turn failed too", 0, 1)
}

func TestAnArchitectHearsItselfOfItsModelError(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.token = mustClaimToken(t, startTaskIssue, claim.RoleArchitect)
	rig.newDaemon(rig.notices.launches, givesWork)
	rig.waitsForAPerson()
	rig.endsTurn("turn-1", atTheLimit())
	rig.passes(time.Hour)
	rig.wantHeard(t, "while it waits for a person", 0, 0)
	rig.board.People.Waits[0].Answered = &dispatch.WorkflowPeopleSource{EventID: 7}
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "after the answer", 0, 1)
	rig.wantArchitectReads(t, "Your last turn", "build", startTaskAttempt, "529 Overloaded", "go on")
}

func TestTheArchitectHearsWhenTheLauncherGaveUpAfterAModelError(t *testing.T) {
	t.Parallel()
	ofEachReading(t, func(t *testing.T, read bool) {
		r := newStartAgainRig(t)
		r.authority.textRead = read
		r.running.host.agent.Work(func(*agentruntest.Turn) agentruntest.Outcome { return agentruntest.Overloaded() })
		testwait.Eventually(t, "the daemon has the end of the turn, and the agent rests", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.said.Turn == "" && r.said.Ended != "" && len(r.ends.ends()) == 1
		})
		r.passes(time.Hour)
		r.wantHeard(t, "an hour after the turn", 0, 1)
		r.wantArchitectReads(t, startTaskAttempt, "ended in a model error", "The error: ", "529 Overloaded")
		r.daemonStarts()
		r.passes(time.Hour)
		r.wantHeard(t, "after a restart of the daemon", 0, 1)
		r.works(r.starts)
		r.passes(time.Hour)
		r.wantHeard(t, "after a turn that ended well", 1, 1)
	})
}

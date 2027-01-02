package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

type heardLaunches struct {
	heard []string
	err   error
}

func (h *heardLaunches) tell(_ context.Context, token claim.Token, run taskway.Run, session string, launch shimwire.LauncherTaskLaunch) error {
	h.heard = append(h.heard, fmt.Sprintf("%s %s %d %s %s %s/%d %s", token, run.PodUID, run.Generation, session, launch.Issue,
		launch.Attempt, launch.Launch, launch.BindingID))
	return h.err
}

func newHeardRig(t *testing.T) (*taskNoticeRig, *heardLaunches) {
	t.Helper()
	rig, launcher := newNoticeRigOf(t), &heardLaunches{}
	rig.notices.launcher = launcher.tell
	return rig, launcher
}

func TestTheLauncherHearsOnceOfEachNoticeThatEnvoyTook(t *testing.T) {
	t.Parallel()
	rig, launcher := newHeardRig(t)
	rig.pass()
	row := startTaskLaunchRow(rig.token, startTaskSession, startTaskGeneration)
	want := fmt.Sprintf("%s pod-8 %d %s %s %s/%d %s", rig.token, startTaskGeneration, startTaskSession, startTaskIssue, row.Attempt,
		row.Launch, row.BindingID)
	if len(rig.sent) != 1 || !slices.Equal(launcher.heard, []string{want}) {
		t.Fatalf("the daemon sent %d notices and the launcher heard %q, want one notice and %q", len(rig.sent), launcher.heard, want)
	}
	rig.passes(time.Hour)
	if len(rig.sent) != 1 || len(launcher.heard) != 1 {
		t.Fatalf("in an hour the daemon sent %d notices and told the launcher %d times, want one of each", len(rig.sent), len(launcher.heard))
	}
}

func TestTheLauncherHearsNothingOfANoticeThatEnvoyDidNotTake(t *testing.T) {
	t.Parallel()
	rig, launcher := newHeardRig(t)
	tries := 0
	rig.notices.send = func(context.Context, notify.Message) error {
		tries++
		return errors.New("the session is not live")
	}
	rig.passes(time.Hour)
	if tries < 2 || len(launcher.heard) != 0 {
		t.Fatalf("Envoy refused %d tries, and the launcher heard %q, want at least two tries and nothing heard", tries, launcher.heard)
	}
}

func TestTheLauncherHearsOfTheNoticeAgainOnlyAfterAFailure(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err   error
		again bool
	}{
		"the run has no agent open":              {runtime.ErrAgentNotOpen, true},
		"the launcher did not answer":            {errors.Join(runtime.ErrOrderUnanswered, context.DeadlineExceeded), true},
		"the launcher takes no such word":        {fmt.Errorf("%w: %s", runtime.ErrOrderNotTaken, shimwire.LauncherOrderTaskWaits), false},
		"the run has another session of its own": {fmt.Errorf("%w: ses_2 is open", runtime.ErrOrderStale), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, launcher := newHeardRig(t)
			launcher.err = tc.err
			rig.pass()
			rig.at = rig.at.Add(taskNoticeRetry - taskNoticePace)
			rig.pass()
			if len(launcher.heard) != 1 {
				t.Fatalf("the launcher was told %d times before the retry was due, want once", len(launcher.heard))
			}
			launcher.err = nil
			rig.passes(time.Hour)
			want := 1
			if tc.again {
				want = 2
			}
			if len(rig.sent) != 1 || len(launcher.heard) != want {
				t.Fatalf("in an hour the daemon sent %d notices and told the launcher %d times, want one notice and %d words",
					len(rig.sent), len(launcher.heard), want)
			}
		})
	}
}

// A new registration of the session can come from a new launcher, which holds nothing of the old one. The notice that
// Envoy took does not go out again, and the new launcher hears of it.
func TestALauncherThatRegistersAgainHearsAgainOfATakenNotice(t *testing.T) {
	t.Parallel()
	rig, launcher := newHeardRig(t)
	rig.pass()
	rig.notices.registered(rig.token)
	rig.at = rig.at.Add(time.Second)
	rig.pass()
	rig.passes(time.Hour)
	if len(rig.sent) != 1 || len(launcher.heard) != 2 || launcher.heard[0] != launcher.heard[1] {
		t.Fatalf("the daemon sent %d notices and the launcher heard %q, want one notice and the same word twice", len(rig.sent), launcher.heard)
	}
}

// A daemon that starts again knows nothing of the notices before it. It sends the notice again under its first key, which
// Envoy gives nobody twice, and the launcher hears of it again.
func TestADaemonThatStartsAgainTellsTheLauncherAgainUnderTheFirstKey(t *testing.T) {
	t.Parallel()
	before, heardBefore := newHeardRig(t)
	before.pass()
	after, heardAfter := newHeardRig(t)
	after.pass()
	if len(before.sent) != 1 || len(after.sent) != 1 || before.sent[0].IdempotencyKey != after.sent[0].IdempotencyKey {
		t.Fatalf("the daemons sent %+v and %+v, want one notice each under one key", before.sent, after.sent)
	}
	if !slices.Equal(heardBefore.heard, heardAfter.heard) || len(heardAfter.heard) != 1 {
		t.Fatalf("the launcher heard %q before the start and %q after it, want the same word once each", heardBefore.heard, heardAfter.heard)
	}
}

func TestTheLauncherHearsNothingOfATaskThatTheAgentStarted(t *testing.T) {
	t.Parallel()
	rig, launcher := newHeardRig(t)
	rig.authority.textRead = true
	rig.passes(time.Hour)
	if len(rig.sent) != 0 || len(launcher.heard) != 0 {
		t.Fatalf("the daemon sent %+v and told the launcher %q about a task that the agent started, want nothing", rig.sent, launcher.heard)
	}
}

// The launcher asks once about a launch whose notice the agent had and did not start, and names it as silent after the
// next turn that ends the same way. The daemon that reads that end tells the architect once, also when it started anew
// between the two ends.
func TestTheArchitectHearsOnceOfATaskThatTheAgentWasToldOfAndDidNotStart(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	told := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	st := taskCustodyTestStore(t)
	for i, turn := range []string{"turn-3", "turn-5"} {
		runs := silentRuns(token, told)
		runs.refusals.tell = noticeKeeper(st)
		ended := silentEnd(&claim.TaskLaunch{Issue: told.Issue, Task: told.Task, Attempt: told.Attempt, Launch: told.Launch})
		ended.End.Turn, ended.End.Number = turn, uint64(3+2*i)
		if err := runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
			t.Fatal(err)
		}
	}
	if notices := noticesOfKind(t, st.Pool(), startTaskIssue, "message-refused"); len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Fatalf("the notices are %+v, want one for the architect", notices)
	}
}

// The launcher asks an architect only about its acceptance and its retro, so it has to hear which task waits.
func TestTheLauncherHearsTheRoleOfATaskThatWaitsForAnArchitect(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		agent claim.Role
		want  string
		reads int
	}{
		"an architect": {claim.RoleArchitect, "acceptance", 2},
		"a worker":     {claim.RoleImplementer, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			token := mustClaimToken(t, startTaskIssue, tc.agent)
			row := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
			rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{row})
			rig.notices.registry = taskway.NewRegistry()
			rig.notices.registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
			var heard []shimwire.LauncherTaskLaunch
			rig.notices.launcher = func(_ context.Context, _ claim.Token, _ taskway.Run, _ string, launch shimwire.LauncherTaskLaunch) error {
				heard = append(heard, launch)
				return nil
			}
			reads := 0
			rig.notices.role = func(_ context.Context, asked store.SavedTaskLaunch) (string, error) {
				if reads++; reads == 1 {
					return "", errors.New("Dispatch returned 503")
				}
				return map[string]string{row.Attempt: "acceptance"}[asked.Attempt], nil
			}
			rig.passes(time.Hour)
			if len(rig.sent) != 1 || reads != tc.reads || !slices.Equal(heard, []shimwire.LauncherTaskLaunch{{TaskLaunch: row.TaskLaunch, BindingID: row.BindingID, Role: tc.want}}) {
				t.Fatalf("the daemon sent %d notices, read the role %d times and the launcher heard %+v; want one notice, %d reads and one word with the role %q",
					len(rig.sent), reads, heard, tc.reads, tc.want)
			}
		})
	}
}

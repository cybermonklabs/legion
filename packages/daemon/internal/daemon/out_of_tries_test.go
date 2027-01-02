package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func TestTheIssueAboveHearsOnceThatTheLauncherOfItsSubArchitectTriesNoMore(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	const root, child = "LEGION-1", "LEGION-2"
	noticeTree(t, st.Pool(), record.NewStore(), false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, true)
	sup.deps.ArchitectOutOfTries = (&workflowRuntime{log: quietLogger()}).architectOutOfTries(st)
	runs, registry := newTaskwayRuns(), taskway.NewRegistry()
	for _, issue := range []string{root, child} {
		token := mustClaimToken(t, issue, claim.RoleArchitect)
		if _, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: root, Issue: issue,
			Role: claim.RoleArchitect, Session: "ses-1", Generation: 7, State: supervise.StateReady, Locator: agentPodLocator(token, 7)}); err != nil {
			t.Fatal(err)
		}
		registry.Ordered(token, taskway.Run{Generation: 7, PodUID: "pod-" + issue})
	}
	runs.serve(taskway.NewAgents(), registry, sup.post, st, time.Now, quietLogger())
	runs.decidesClaims(sup.decideNow)
	close(sup.restored)

	later := time.Now().Add(time.Minute)
	completed := func(turn string, number uint64) shimwire.LauncherTurnEnded {
		ended := turnEnd(7, "ses-child", turn, int(number))
		ended.End.At = time.Now().UTC()
		return ended
	}
	failed := func(session, turn string, number uint64, next time.Time) shimwire.LauncherTurnEnded {
		ended := failedTurnEnd(t, 7, turn, number, next, next.IsZero())
		ended.Session = session
		return ended
	}
	unasked := completed("turn-5", 5)
	unasked.End.Unasked = true
	for _, step := range []struct {
		name  string
		issue string
		ended shimwire.LauncherTurnEnded
		heard int
	}{
		{"a failed turn that gets a new try", child, failed("ses-child", "turn-1", 1, later), 0},
		{"the last try", child, failed("ses-child", "turn-2", 2, time.Time{}), 1},
		{"the last try, sent again", child, failed("ses-child", "turn-2", 2, time.Time{}), 1},
		{"the try of a later message", child, failed("ses-child", "turn-3", 3, time.Time{}), 1},
		{"the try of one more message", child, failed("ses-child", "turn-4", 4, time.Time{}), 1},
		{"a command that asked the model nothing", child, unasked, 1},
		{"the try after that command", child, failed("ses-child", "turn-6", 6, time.Time{}), 1},
		{"a turn that goes well", child, completed("turn-7", 7), 1},
		{"the last try after it", child, failed("ses-child", "turn-8", 8, time.Time{}), 2},
		{"the last try of a fresh session", child, failed("ses-fresh", "turn-9", 1, time.Time{}), 3},
		{"the last try of the root's own architect", root, failed("ses-root", "turn-10", 1, time.Time{}), 3},
	} {
		if err := runs.TurnEnded(t.Context(), mustClaimToken(t, step.issue, claim.RoleArchitect), "pod-"+step.issue, step.ended); err != nil {
			t.Fatalf("%s: the end of the turn = %v, want it answered", step.name, err)
		}
		if heard := noticesOfKind(t, st.Pool(), child, record.ProviderErrorsNotice); len(heard) != step.heard {
			t.Fatalf("after %s the issue above has heard %d times, want %d: %+v", step.name, len(heard), step.heard, heard)
		}
	}
	for _, notice := range noticesOfKind(t, st.Pool(), child, record.ProviderErrorsNotice) {
		if notice.Role != claim.RoleArchitect || !record.NoticeStartsAtParent(notice.Kind, notice.Role) ||
			!strings.Contains(notice.Reason, child) || !strings.Contains(notice.Reason, "API Error: 529 Overloaded") {
			t.Errorf("the notice is %+v, want one of the architect of %s, for the issue above, with the error", notice, child)
		}
	}
	if heard := noticesOfKind(t, st.Pool(), root, ""); len(heard) != 0 {
		t.Errorf("the root's own architect caused %+v, want nothing: nobody is above it", heard)
	}
}

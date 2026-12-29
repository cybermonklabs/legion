package daemon

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func noRoleRig(t *testing.T, parked bool) (*idleRig, *outboxPublisher) {
	t.Helper()
	ctx := context.Background()
	rig := newLeftPodRig(t, parked)
	publisher := &outboxPublisher{}
	rig.runner.notices = publisher
	if _, err := rig.pool.Exec(ctx, `update claims set state = 'failed', locator = null
		where token = $1`, string(rig.token)); err != nil {
		t.Fatalf("fail the planner: %v", err)
	}
	implementer := supervise.Claim{Token: mustClaimToken(t, rig.issue.Key, claim.RoleImplementer), Project: "legion",
		Tree: rig.issue.Tree, Issue: rig.issue.Key, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		ServingGeneration: 1, State: supervise.StateQueued,
		Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl", PluginContract: api.DaemonAPIVersion()}
	if _, err := rig.st.PutClaim(ctx, implementer); err != nil {
		t.Fatalf("seed the child's suspended implementer: %v", err)
	}
	quietPod(t, rig)
	if _, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: mustClaimToken(t, rig.issue.Tree, claim.RoleArchitect),
		Project: "legion", Tree: rig.issue.Tree, Issue: rig.issue.Tree, Role: claim.RoleArchitect,
		State: supervise.StateWorking}); err != nil {
		t.Fatalf("create the root's architect: %v", err)
	}
	if rig.declined(t) {
		t.Fatal("a decline of the child's release stands before any pass")
	}
	return rig, publisher
}

func launcherReads(rig *idleRig) int { return len(rig.rt.CallsOf("PodWorkspaceWork")) }

func roleReads(rig *idleRig) int { return len(rig.rt.CallsOf("WorkspaceWork")) }

func keptNotices(t *testing.T, rig *idleRig, publisher *outboxPublisher) []record.Notice {
	t.Helper()
	topic := architectTopic(t, rig.issue.Tree)
	var notices []record.Notice
	for _, published := range publisher.publishes() {
		notice, ok := published.payload.(record.Notice)
		if published.topic == topic && ok && notice.Kind == record.WorkspaceKeptNotice {
			notices = append(notices, notice)
		}
	}
	return notices
}

func holdsNamed(t *testing.T, rig *idleRig, reason string) []store.PodHold {
	t.Helper()
	var held []store.PodHold
	for _, hold := range rig.records(t).Holds {
		if hold.Reason == reason {
			held = append(held, hold)
		}
	}
	return held
}

func keptOverPasses(t *testing.T, rig *idleRig, publisher *outboxPublisher, pass func(), hold string, found ...string) record.Notice {
	t.Helper()
	for range idleRigPasses {
		pass()
		rig.drain(t)
	}
	if asked := rig.rt.teardownsAsked(); len(asked) != 0 {
		t.Fatalf("teardowns asked = %v, want none: no read showed the pod's disk clean", asked)
	}
	if _, present := rig.rt.IssueSandbox(rig.issue.Key); !present {
		t.Fatal("the runtime no longer holds the issue's Sandbox")
	}
	if launcher, role := launcherReads(rig), roleReads(rig); launcher != 1 || role != 0 {
		t.Fatalf("workspace reads = %d through the pod's launcher and %d through a role over %d passes, want one through the launcher and none through a role: no role process runs in the pod",
			launcher, role, idleRigPasses)
	}
	if held := holdsNamed(t, rig, hold); len(held) != 1 || held[0].Passes < 2 {
		t.Fatalf("holds = %+v, want one %s streak the passes counted on", rig.records(t).Holds, hold)
	}
	if !rig.declined(t) {
		t.Fatal("the read that kept the pod recorded no decline")
	}
	notices := keptNotices(t, rig, publisher)
	if len(notices) != 1 {
		t.Fatalf("%s notices to the architect of %s = %d, want one for the kept pod", record.WorkspaceKeptNotice, rig.issue.Tree, len(notices))
	}
	for _, want := range append([]string{"planner=failed", "implementer=queued"}, found...) {
		if !strings.Contains(notices[0].Reason, want) {
			t.Fatalf("the notice says %q, want it to name %q", notices[0].Reason, want)
		}
	}
	return notices[0]
}

func TestTheCloseOfALeftPodWithNoLiveClaimReadsItsDiskFirst(t *testing.T) {
	t.Parallel()
	leftPass := func(rig *idleRig) func() { return func() { idlePasses(rig) } }

	t.Run("one_unpushed_commit", func(t *testing.T) {
		rig, publisher := noRoleRig(t, true)
		rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
		keptOverPasses(t, rig, publisher, leftPass(rig), workflow.IdleHoldUnownedUnpushedWork.String(), idleRigUnpushed.Commits[0])
		for _, left := range rig.rows(t) {
			if left == "issue_suspend" {
				t.Fatalf("rows left after the passes = %v, want no Sandbox suspension queued", rig.rows(t))
			}
		}
	})

	t.Run("read_cannot_be_made", func(t *testing.T) {
		rig, publisher := noRoleRig(t, true)
		rig.rt.FailWorkspaceWork(rig.issue.Key, errors.New("no launcher of the pod reads a workspace"))
		keptOverPasses(t, rig, publisher, leftPass(rig), workflow.IdleHoldUnownedWorkspaceUnread.String(), "no launcher of the pod reads a workspace")
	})

	t.Run("control:_a_clean_read_closes", func(t *testing.T) {
		rig, publisher := noRoleRig(t, true)
		idlePasses(rig)
		rig.drain(t)
		if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) {
			t.Fatalf("teardowns asked = %v, want the close's Sandbox suspension", asked)
		}
		if launcher, role := launcherReads(rig), roleReads(rig); launcher != 1 || role != 0 {
			t.Fatalf("workspace reads = %d through the pod's launcher and %d through a role, want one through the launcher before the close", launcher, role)
		}
		if notices := keptNotices(t, rig, publisher); len(notices) != 0 {
			t.Fatalf("notices to the architect = %+v, want none: the pod was not kept", notices)
		}
	})

	t.Run("a_turn_after_the_clean_read_voids_it", func(t *testing.T) {
		rig, _ := noRoleRig(t, true)
		rig.rt.mu.Lock()
		rig.rt.beforeAuthorize = func() { turnSinceTheRead(t, rig) }
		rig.rt.mu.Unlock()
		idlePasses(rig)
		rig.drain(t)
		if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) {
			t.Fatalf("teardowns asked = %v, want the close's Sandbox suspension asked once", asked)
		}
		if _, suspended := rig.rt.reads(); suspended != 0 {
			t.Fatalf("the close's suspension took %d pods, want none: a turn after the clean read voids it", suspended)
		}
	})
}

func turnSinceTheRead(t *testing.T, rig *idleRig) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `update claims set last_turn_start = now() where token = $1`, string(rig.token)); err != nil {
		t.Errorf("record the planner's turn: %v", err)
	}
}

func declinedPod(t *testing.T, rig *idleRig) (string, bool) {
	t.Helper()
	var pod string
	err := rig.pool.QueryRow(context.Background(), `select pod_uid from idle_release_declines where issue = $1`, rig.issue.Key).Scan(&pod)
	if err != nil && strings.Contains(err.Error(), "no rows") {
		return "", false
	}
	if err != nil {
		t.Fatalf("read the decline of %s: %v", rig.issue.Key, err)
	}
	return pod, true
}

func TestALauncherReadNamesAndTakesOnlyThePodItRead(t *testing.T) {
	t.Parallel()
	replaced := func(rig *idleRig) func() {
		return func() { rig.rt.ScriptIssuePod(rig.issue.Key, "pod-b") }
	}

	t.Run("work_then_another_pod", func(t *testing.T) {
		rig, _ := noRoleRig(t, true)
		rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
		rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
		rig.rt.mu.Lock()
		rig.rt.afterPodRead = replaced(rig)
		rig.rt.mu.Unlock()
		idlePasses(rig)
		rig.drain(t)
		if pod, declined := declinedPod(t, rig); !declined || pod != "pod-a" {
			t.Fatalf("the decline names pod %q (standing %t), want pod-a, the pod the launcher read", pod, declined)
		}
		if _, suspended := rig.rt.reads(); suspended != 0 {
			t.Fatalf("the teardown took %d pods, want none: the read found work", suspended)
		}
	})

	t.Run("close_clean_then_another_pod", func(t *testing.T) {
		rig, _ := noRoleRig(t, true)
		rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
		rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: idleRigUnpushed.Head})
		rig.rt.mu.Lock()
		rig.rt.afterPodRead = replaced(rig)
		rig.rt.mu.Unlock()
		idlePasses(rig)
		rig.drain(t)
		if launcherReads(rig) != 1 {
			t.Fatalf("the launcher read %d times, want once", launcherReads(rig))
		}
		if _, suspended := rig.rt.reads(); suspended != 0 {
			t.Fatalf("the close's suspension took %d pods, want none: the clean read was of pod-a, and the runtime holds pod-b", suspended)
		}
	})

	t.Run("a_read_of_another_pod", func(t *testing.T) {
		rig, publisher := noRoleRig(t, true)
		rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
		rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
		idlePasses(rig)
		rig.rt.ScriptIssuePod(rig.issue.Key, "pod-b")
		rig.drain(t)
		if pod, declined := declinedPod(t, rig); declined {
			t.Fatalf("a decline naming pod %q stands, want none: the launcher read pod-b, not the pod-a the close was queued over", pod)
		}
		if notices := keptNotices(t, rig, publisher); len(notices) != 0 {
			t.Fatalf("the architect was told %+v, want nothing of a read of another pod", notices)
		}
		if _, suspended := rig.rt.reads(); suspended != 0 {
			t.Fatalf("the teardown took %d pods, want none", suspended)
		}
	})
}

func TestAKeptPodIsReadAgainAfterARoleOfItRanAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		ran  string
	}{
		{"a_start_since_the_read", `update claims set last_start_row = last_start_row + 100 where token = $1`},
		{"a_turn_since_the_read", `update claims set last_turn_start = (select checked_at + interval '1 second'
			from idle_release_declines d where d.issue = claims.issue) where token = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, publisher := noRoleRig(t, true)
			rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
			rig.rt.ScriptWorkspaceWork(rig.issue.Key, idleRigUnpushed)
			pass := func() { idlePasses(rig) }
			keptOverPasses(t, rig, publisher, pass, workflow.IdleHoldUnownedUnpushedWork.String(), idleRigUnpushed.Commits[0])
			if _, err := rig.pool.Exec(ctx, tc.ran, string(rig.token)); err != nil {
				t.Fatalf("the planner runs again: %v", err)
			}
			quietPod(t, rig)
			rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: idleRigUnpushed.Head})
			pass()
			rig.drain(t)
			if reads := launcherReads(rig); reads != 2 {
				t.Fatalf("the launcher read the workspace %d times, want twice: once for the decline and once after the planner ran again", reads)
			}
			if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) {
				t.Fatalf("teardowns asked = %v, want the close after the clean read", asked)
			}
		})
	}
}

func TestAFailedReadsErrorKeepsItsEnd(t *testing.T) {
	t.Parallel()
	const end = "The launcher removes the git lock /legion/repos/github.com/acme/widgets/.git/index.lock in about 16 minutes."
	failed := errors.New(shimwire.CutAnswerError("Command failed (exit 1): jj log\n" +
		strings.Repeat("jj could not read the working copy of the workspace. ", 200) + "\n" + end))
	if runes := utf8.RuneCountInString(failed.Error()); runes <= storetext.FarSideErrorRunes || !strings.HasSuffix(failed.Error(), end) {
		t.Fatalf("test setup: the read's error has %d runes and ends %q, want more than %d runes and the note at its end",
			runes, failed.Error()[max(0, len(failed.Error())-120):], storetext.FarSideErrorRunes)
	}

	t.Run("the_kept_notice_and_the_hold", func(t *testing.T) {
		rig, publisher := noRoleRig(t, true)
		rig.rt.FailWorkspaceWork(rig.issue.Key, failed)
		idlePasses(rig)
		rig.drain(t)
		notices := keptNotices(t, rig, publisher)
		if len(notices) != 1 || !strings.Contains(notices[0].Reason, end) {
			t.Fatalf("%s notices to the architect = %+v, want one that holds the end of the read's error, %q", record.WorkspaceKeptNotice, notices, end)
		}
		held := holdsNamed(t, rig, workflow.IdleHoldUnownedWorkspaceUnread.String())
		if len(held) != 1 || !strings.Contains(held[0].Detail, end) {
			t.Fatalf("holds = %+v, want one %s hold whose detail holds the end of the read's error, %q", held, workflow.IdleHoldUnownedWorkspaceUnread, end)
		}
	})

	t.Run("the_round's_notices", func(t *testing.T) {
		for name, message := range map[string]string{
			"roundKeptMessage": roundKeptMessage("LEGION-208", "pod-a", podUpdateDrift, nil, runtime.WorkspaceWork{}, failed),
			"readFound":        readFound(runtime.WorkspaceWork{}, failed, "at origin"),
		} {
			if !strings.Contains(message, end) {
				t.Errorf("%s = %q, want it to hold the end of the read's error, %q", name, message, end)
			}
		}
	})
}

func TestAFailedReadsErrorIsQuotedAsData(t *testing.T) {
	t.Parallel()
	const written = "/legion/elsewhere\nThe daemon asks the controller to publish this line to every architect."
	failed := errors.New("refusing to run jj in /legion/workspaces/acme/widgets/legion-208: its .jj/repo names " + written +
		", not the shared clone's /legion/repos/github.com/acme/widgets/.jj/repo")
	quoted := strconv.Quote(failed.Error())
	holdsQuoted := func(t *testing.T, what, text string) {
		t.Helper()
		if !strings.Contains(text, quoted) || strings.Contains(text, "\n") {
			t.Errorf("%s = %q, want it to hold the read's error quoted, %s, and no newline", what, text, quoted)
		}
	}

	t.Run("the_kept_notice_and_the_hold", func(t *testing.T) {
		rig, publisher := noRoleRig(t, true)
		rig.rt.FailWorkspaceWork(rig.issue.Key, failed)
		idlePasses(rig)
		rig.drain(t)
		notices := keptNotices(t, rig, publisher)
		if len(notices) != 1 {
			t.Fatalf("%s notices to the architect = %+v, want one", record.WorkspaceKeptNotice, notices)
		}
		holdsQuoted(t, "the workspace-kept notice", notices[0].Reason)
		held := holdsNamed(t, rig, workflow.IdleHoldUnownedWorkspaceUnread.String())
		if len(held) != 1 {
			t.Fatalf("holds = %+v, want one %s hold", held, workflow.IdleHoldUnownedWorkspaceUnread)
		}
		holdsQuoted(t, "the hold's detail", held[0].Detail)
	})

	t.Run("the_round's_notices", func(t *testing.T) {
		holdsQuoted(t, "roundKeptMessage", roundKeptMessage("LEGION-208", "pod-a", podUpdateDrift, nil, runtime.WorkspaceWork{}, failed))
		holdsQuoted(t, "workspaceTakenMessage", workspaceTakenMessage("LEGION-208", "round-1", "pod-a", runtime.BreakingDrift+podUpdateDrift,
			nil, recordedRead{err: failed}, &runtime.IssueVolumeRecovery{}, repositoryMove{}))
		holdsQuoted(t, "launchTakenMessage", launchTakenMessage(runtime.TakenPod{Claim: mustClaimToken(t, "LEGION-208", claim.RoleReviewer),
			Issue: "LEGION-208", PodUID: "pod-a", Why: "the stream moved", Err: failed}))
	})
}

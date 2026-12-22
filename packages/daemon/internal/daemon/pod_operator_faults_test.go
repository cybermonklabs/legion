package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func withPodFaultControllerStates(t *testing.T, test func(*testing.T, bool)) {
	t.Helper()
	t.Run("no controller", func(t *testing.T) { test(t, false) })
	t.Run("registered controller", func(t *testing.T) { test(t, true) })
}

func registerPodFaultController(t *testing.T, pool *store.Pool, registered bool) {
	t.Helper()
	if registered {
		registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	}
}

func wantPodFault(t *testing.T, pool *store.Pool, issue, kind string, legacy record.NoticeKind, reasonParts ...string) record.ControllerNotice {
	t.Helper()
	var id *int64
	var evidence []byte
	if err := pool.QueryRow(t.Context(), `select notice_row, evidence from operator_faults
		where issue = $1 and kind = $2`, issue, kind).Scan(&id, &evidence); err != nil {
		t.Fatalf("read %s's %s fault: %v", issue, kind, err)
	}
	if id != nil {
		t.Errorf("new fault references retired controller row %d", *id)
	}
	var fault record.ControllerNotice
	if err := json.Unmarshal(evidence, &fault); err != nil {
		t.Fatal(err)
	}
	if fault.Kind != legacy {
		t.Fatalf("fault evidence kind = %s, want %s", fault.Kind, legacy)
	}
	for _, want := range reasonParts {
		if !strings.Contains(fault.Reason, want) {
			t.Errorf("fault reason %q does not contain %q", fault.Reason, want)
		}
	}
	var faults, notices, posts int
	if err := pool.QueryRow(t.Context(), `select
		(select count(*) from operator_faults where issue = $1 and kind = $2),
		(select count(*) from outbox where issue = $1 and kind = 'controller_notice' and payload->>'kind' = $3),
		(select count(*) from outbox where issue = $1 and kind = 'dispatch_message' and payload->>'body' = $4)`,
		issue, kind, string(legacy), fault.Reason).Scan(&faults, &notices, &posts); err != nil {
		t.Fatal(err)
	}
	if faults != 1 || notices != 0 || posts != 1 {
		t.Errorf("got %d faults, %d controller rows and %d issue messages, want 1, 0, 1", faults, notices, posts)
	}
	return fault
}

func wantNoPodFault(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	var faults int
	if err := pool.QueryRow(t.Context(), `select count(*) from operator_faults where issue = $1`, issue).Scan(&faults); err != nil {
		t.Fatal(err)
	}
	if faults != 0 {
		t.Errorf("%s has %d operator faults, want none", issue, faults)
	}
}

func TestAWorkspaceWithoutAReaderIsAnOperatorFault(t *testing.T) {
	withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
		rig := newLeftPodRig(t, false)
		registerPodFaultController(t, rig.pool, registered)
		rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
		readsNoReader(rig.rt.Runtime, rig.issue.Key, readerPod)
		rig.w.releaseIdlePods(t.Context())
		var row record.OutboxRow
		row.Issue = rig.issue.Key
		if err := rig.pool.QueryRow(t.Context(), `select id, payload from outbox where issue = $1 and kind = $2`,
			rig.issue.Key, string(record.OutboxKindIssueBundle)).Scan(&row.ID, &row.Payload); err != nil {
			t.Fatal(err)
		}
		var check record.IssueWorkspaceCheck
		if err := json.Unmarshal(row.Payload, &check); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := rig.runner.checkIssueWorkspace(t.Context(), row, check); err != nil {
				t.Fatal(err)
			}
		}
		wantPodFault(t, rig.pool, rig.issue.Key, "workspace-no-reader", record.WorkspaceNoReaderNotice,
			readerPod, "found no reader", "legion issue confirm-pod-release", "person")
		wantNoReaderArchitectNotice(t, rig.pool, rig.issue.Key, readerPod)
	})
	t.Run("left pod close respects the check lease", func(t *testing.T) {
		withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
			rig := newLeftPodRig(t, false)
			registerPodFaultController(t, rig.pool, registered)
			row, check := queuedLeftPodCheck(t, rig)
			pod := check.PodUID
			if pod == "" {
				pod = readerPod
			}
			readsNoReader(rig.rt.Runtime, rig.issue.Key, pod)
			if _, err := rig.pool.Exec(t.Context(), `update outbox set lease_token = 'current-run',
				lease_until = now() + interval '5 minutes' where id = $1`, row.ID); err != nil {
				t.Fatal(err)
			}
			row.LeaseToken = "old-run"
			if err := rig.runner.checkIssueWorkspace(t.Context(), row, check); !errors.Is(err, record.ErrOutboxLeaseLost) {
				t.Fatalf("the old check returned %v, want the lease loss", err)
			}
			wantNoPodFault(t, rig.pool, rig.issue.Key)
			row.LeaseToken = "current-run"
			if err := rig.runner.checkIssueWorkspace(t.Context(), row, check); err != nil {
				t.Fatal(err)
			}
			wantPodFault(t, rig.pool, rig.issue.Key, "workspace-no-reader", record.WorkspaceNoReaderNotice,
				pod, "the close of the pod of an issue that left the workflow", "legion issue confirm-pod-release")
			wantNoReaderArchitectNotice(t, rig.pool, rig.issue.Key, pod)
		})
	})
}

func TestAnUpdateRoundWithoutAWorkspaceReaderIsAnOperatorFault(t *testing.T) {
	withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
		roles := []claim.Role{claim.RoleArchitect, claim.RoleImplementer}
		rig := newPodUpdateRig(t, readyWorker(claim.RoleArchitect), readyWorker(claim.RoleImplementer))
		registerPodFaultController(t, rig.pool, registered)
		readsNoReader(rig.rt, podUpdateIssue, podUpdatePod)
		rig.answerControllersRound(roles...)
		rig.roundEndsKept("over a pod no path can read", roles...)
		wantPodFault(t, rig.pool, podUpdateIssue, "workspace-no-reader", record.WorkspaceNoReaderNotice,
			podUpdatePod, "found no reader", "ended with no replacement", "legion issue confirm-pod-release")
		wantNoReaderArchitectNotice(t, rig.pool, podUpdateIssue, podUpdatePod)
	})
}

func wantNoReaderArchitectNotice(t *testing.T, pool *store.Pool, issue, pod string) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from workspace_no_reader_observations w
		join outbox o on o.id = w.architect_outbox_id and o.issue = w.issue
		where w.issue = $1 and w.pod_uid = $2 and w.controller_outbox_id is null
		and o.kind = 'notice' and o.payload->>'kind' = 'workspace-no-reader' and o.payload->>'role' = 'architect'
		and strpos(o.payload->>'reason', $2) > 0`, issue, pod).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("%s pod %s: found %d observations with their architect notice and no controller row, want one", issue, pod, count)
	}
}

func TestAWorkspaceKeptAfterAFailedArchitectDeliveryIsOneFault(t *testing.T) {
	const issue, pod, round = "LEGION-1", "pod-a", "round-pod-a"
	idle := keptMessage(issue, pod, nil, roundUnpushed, nil)
	cases := []struct {
		name  string
		kind  record.NoticeKind
		text  func(*testing.T) string
		want  []string
		lands bool
	}{
		{"idle release kept the disk", record.WorkspaceKeptNotice, func(*testing.T) string { return idle },
			[]string{pod, roundUnpushed.Commits[0], "Preserve"}, false},
		{"update round kept the disk", record.WorkspaceKeptNotice, func(*testing.T) string {
			return roundKeptMessage(issue, pod, round, "image changed", nil, roundUnpushed, nil)
		}, []string{round, "old image and settings", "Preserve"}, false},
		{"update round took the pod", record.WorkspaceTakenNotice, func(*testing.T) string {
			return workspaceTakenMessage(issue, round, pod, runtime.BreakingDrift+podUpdateDrift, nil,
				recordedRead{work: roundUnpushed}, true, repositoryMove{})
		}, []string{pod, round, "the volume is still there", roundUnpushed.Commits[0]}, false},
		{"launch took the volume", record.WorkspaceTakenNotice, func(t *testing.T) string {
			return launchTakenMessage(runtime.TakenPod{Claim: mustClaimToken(t, issue, claim.RoleTester),
				Issue: issue, PodUID: pod, Act: runtime.VolumeAct("box-a"), WithPod: true, Work: roundUnpushed})
		}, []string{"tester", "uid box-a", pod, "pushed copies", "is lost"}, false},
		{"architect received the notice", record.WorkspaceKeptNotice, func(*testing.T) string { return idle }, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				noticeTree(t, pool, records, false)
				registerPodFaultController(t, pool, registered)
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				publisher := &holderPublisher{}
				if tc.lands {
					architectClaim(t, sup, issue, supervise.StateWorking)
				} else {
					architectClaim(t, sup, issue, supervise.StateFailed)
					publisher.setAbsent(architectTopic(t, issue))
				}
				runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", project: "legion", records: records,
					notices: publisher, supervisor: sup, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
				notice := record.Notice{Kind: tc.kind, Role: claim.RoleArchitect, Reason: tc.text(t)}
				row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue, notice, time.Now()))
				for range 2 {
					if err := runner.notice(t.Context(), row, notice); err != nil {
						t.Fatal(err)
					}
				}
				if tc.lands {
					_, delivered := publisher.snapshot()
					if len(delivered) != 2 || delivered[0].topic != architectTopic(t, issue) {
						t.Fatalf("architect delivery control did not reach the architect: %+v", delivered)
					}
					wantNoPodFault(t, pool, issue)
					return
				}
				fault := wantPodFault(t, pool, issue, string(tc.kind), tc.kind, append([]string{"architect"}, tc.want...)...)
				if fault.Role != claim.RoleArchitect {
					t.Errorf("fault evidence role = %s, want architect", fault.Role)
				}
			})
		})
	}
}

func TestAnIdlePodHeldByASuspensionIsAnOperatorFault(t *testing.T) {
	withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
		rig := newIdleRig(t)
		registerPodFaultController(t, rig.pool, registered)
		rig.rt.ScriptIssuePod(rig.issue.Key, readerPod)
		rig.suspendedAs(t, supervise.SuspendedByController)
		rig.startWaitsForPod(t, "checker")
		for range 2 {
			rig.w.releaseUnownedPods(t.Context())
		}
		fault := wantPodFault(t, rig.pool, rig.issue.Key, "idle-suspension-held", record.PodWaitHeldNotice,
			"checker", readerPod, string(rig.token), "The controller suspended", "operator grant")
		if fault.Role != "checker" {
			t.Errorf("fault role = %s, want the waiting checker", fault.Role)
		}
	})
}

func TestADeclinedWorkspaceBlockingAnUpdateRoundIsAnOperatorFault(t *testing.T) {
	for _, tc := range []struct {
		name    string
		decline func(*podUpdateRig) (store.IdleReleaseDecline, error)
		want    []string
	}{
		{"known work", func(r *podUpdateRig) (store.IdleReleaseDecline, error) {
			return declineOf(claim.RoleImplementer, podUpdatePod, r.clock.Now(), roundUnpushed, nil), nil
		}, []string{"work that no branch or tag on origin holds", "Preserve"}},
		{"failed read", func(r *podUpdateRig) (store.IdleReleaseDecline, error) {
			return declineOf(claim.RoleImplementer, podUpdatePod, r.clock.Now(), runtime.WorkspaceWork{}, errRoundRead), nil
		}, []string{"The last read of its workspace failed", "Restore the workspace reader"}},
		{"no reader", func(r *podUpdateRig) (store.IdleReleaseDecline, error) {
			return noReaderDecline(podUpdateIssue, claim.RoleImplementer, store.PodReleaseUpdateRound, r.clock.Now(),
				noReaderRead(podUpdateIssue, podUpdatePod), store.DeclinedWork{})
		}, []string{"No path in the pod could read its workspace", "a person confirms the release"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
				rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
				registerPodFaultController(t, rig.pool, registered)
				rig.startWaits(checkerRole, checkerWaits, true)
				rig.clock.advance(time.Minute)
				decline, err := tc.decline(rig)
				if err != nil {
					t.Fatal(err)
				}
				rig.declines(decline)
				rig.sweepsSettled(2)
				want := append([]string{string(checkerRole), podUpdatePod, podUpdateRound}, tc.want...)
				fault := wantPodFault(t, rig.pool, podUpdateIssue, "update-workspace-declined", record.PodWaitHeldNotice, want...)
				if fault.Role != checkerRole {
					t.Errorf("fault role = %s, want the waiting checker", fault.Role)
				}
			})
		})
	}
}

func TestAnUpdateDeclineDoesNotRetellOverlappingWaitsAfterRestart(t *testing.T) {
	withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
		const critic, examiner, auditor = claim.Role("critic"), claim.Role("examiner"), claim.Role("auditor")
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{
			pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod, critic: podUpdatePod, examiner: podUpdatePod, auditor: podUpdatePod}},
		}, readyWorker(claim.RoleImplementer))
		registerPodFaultController(t, rig.pool, registered)
		rig.startWaits(checkerRole, checkerWaits, true)
		rig.clock.advance(time.Minute)
		declineWriters[0].write(rig, rig.clock.Now())
		rig.sweepsSettled(2)
		wantPodFault(t, rig.pool, podUpdateIssue, "update-workspace-declined", record.PodWaitHeldNotice, string(checkerRole))

		rig.startWaits(critic, checkerWaits, true)
		rig.sweepsSettled(2)
		if messages := rig.messages(); len(messages) != 2 || !strings.Contains(messages[1], string(critic)) {
			t.Fatalf("messages after the second wait = %q, want a new fault naming the critic", messages)
		}

		rig.startWaits(examiner, checkerWaits, true)
		rig.startWaits(auditor, checkerWaits, true)
		next := rig.restart()
		next.sweepsSettled(2)
		if messages := next.messages(); len(messages) != 4 {
			t.Fatalf("messages after restart = %q, want only two new fault messages", messages)
		}
		again := next.restart()
		again.sweepsSettled(2)
		for _, role := range []claim.Role{checkerRole, critic, examiner, auditor} {
			var faults, posts int
			if err := again.pool.QueryRow(again.ctx, `select count(*), count(*) filter (where exists (
				select 1 from outbox m where m.issue = f.issue and m.kind = 'dispatch_message' and m.payload->>'body' = f.evidence->>'reason'))
				from operator_faults f where f.issue = $1 and f.kind = 'update-workspace-declined' and f.evidence->>'role' = $2`,
				podUpdateIssue, string(role)).Scan(&faults, &posts); err != nil {
				t.Fatal(err)
			}
			if faults != 1 || posts != 1 {
				t.Errorf("%s has %d faults and %d corresponding posts, want one each", role, faults, posts)
			}
		}
		var linked int
		if err := again.pool.QueryRow(again.ctx, `select count(notice_row) from operator_faults
			where issue = $1 and kind = 'update-workspace-declined'`, podUpdateIssue).Scan(&linked); err != nil {
			t.Fatal(err)
		}
		if linked != 0 {
			t.Errorf("faults linked to retired controller rows = %d, want none", linked)
		}
		if messages := again.messages(); len(messages) != 4 {
			t.Fatalf("issue messages after the overlapping waits = %q, want one per wait", messages)
		}
		wantNoPodControllerRow(t, again.pool, podUpdateIssue, record.PodWaitHeldNotice)
	})
}

func TestARecurrentStartWaitInTheSameSlotRecordsAnotherFault(t *testing.T) {
	const critic = claim.Role("critic")
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{
		pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod, critic: podUpdatePod}},
	}, readyWorker(claim.RoleImplementer))
	registerPodFaultController(t, rig.pool, true)
	rig.startWaits(checkerRole, checkerWaits, true)
	recurrent := rig.startWaits(critic, checkerWaits, true)
	rig.clock.advance(time.Minute)
	declinedAt := rig.clock.Now()
	declineWriters[0].write(rig, declinedAt)
	seedLegacyPodFault(rig, record.OperatorFault{
		Kind: "update-workspace-declined", Issue: podUpdateIssue,
		Dedupe: "update-workspace-declined/" + podUpdateIssue + "/" + podUpdatePod + "/" + pods.DeclineUnpushedWork +
			"/" + declinedAt.UTC().Format(time.RFC3339Nano) + "/critic/critic",
		Evidence: record.ControllerNotice{Kind: record.PodWaitHeldNotice, Role: critic, Reason: "The critic's earlier wait was recorded."},
		OpenedAt: declinedAt,
	})
	rig.sweepsSettled(2)
	if faults := rig.podWaitHeldFaults(); len(faults) != 2 {
		t.Fatalf("the first two waits recorded %d faults, want 2", len(faults))
	}

	rig.startTried(recurrent, "Dispatch is down", false)
	rig.sweepsSettled(1)
	rig.clock.advance(time.Minute)
	rig.startTried(recurrent, checkerWaits, true)
	assert := func(current *podUpdateRig) {
		t.Helper()
		faults := current.podWaitHeldFaults()
		if len(faults) != 3 || faults[2].Role != critic || len(current.messages()) != 3 {
			t.Fatalf("recurring critic wait: faults %+v, issue posts %q; want one fault and post per wait", faults, current.messages())
		}
	}
	rig.sweepsSettled(2)
	assert(rig)
	next := rig.restart()
	next.sweepsSettled(2)
	assert(next)
}

func TestAnUpdateRoundHeldPastItsBoundRecordsTheOperatorAction(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind string
		arm  func(*testing.T, bool) *podUpdateRig
		want []string
	}{
		{"suspension", "update-suspended", func(t *testing.T, registered bool) *podUpdateRig {
			rig := faultRound(t, registered, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.suspendByOperator(claim.RoleTester)
			rig.clockAt(podUpdateBound)
			rig.sweepsSettled(2)
			return rig
		}, []string{"An operator suspended", "tester", "operator grant"}},
		{"no process", "update-no-process", func(t *testing.T, registered bool) *podUpdateRig {
			rig, group := suspendedAfterTheSnapshot(t, supervise.SuspendedByDaemon)
			registerPodFaultController(t, rig.pool, registered)
			rig.s.runtime = struct{ runtime.Runtime }{rig.rt}
			rig.clockAt(podUpdateBound)
			rig.s.reconcilePodUpdates(rig.ctx, group)
			return rig
		}, []string{"No claim of the issue records a process", "Restore the runtime's replacement route"}},
		{"unread pod", "update-pod-unread", func(t *testing.T, registered bool) *podUpdateRig {
			rig := faultRound(t, registered, readyWorker(claim.RoleImplementer))
			rig.rt.FailPodDrift(errors.New("the API server refused the pod read"))
			rig.clockAt(podUpdateBound.Add(-time.Minute))
			rig.tick()
			wantNoPodFault(t, rig.pool, podUpdateIssue)
			rig.clockAt(podUpdateBound)
			rig.sweepsSettled(2)
			return rig
		}, []string{"the API server refused the pod read", "Restore the runtime's pod read"}},
		{"replacement failed", "update-replacement-failed", func(t *testing.T, registered bool) *podUpdateRig {
			rig := faultRound(t, registered, readyWorker(claim.RoleImplementer))
			rig.rt.FailReplacePod(errors.New("the API server refused suspension"))
			rig.clockAt(podUpdateBound)
			rig.sweepsSettled(2)
			return rig
		}, []string{"the API server refused suspension", "the pod may be gone", "Verify"}},
		{"podless suspension", "update-podless-suspended", func(t *testing.T, registered bool) *podUpdateRig {
			rig := faultRound(t, registered, readyWorker(claim.RoleImplementer))
			rig.suspendByOperator(claim.RoleImplementer)
			rig.clockAt(podUpdateBound)
			rig.sweepsSettled(2)
			return rig
		}, []string{"No claim of this issue records a process in a pod", "An operator suspended", "operator grant"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
				rig := tc.arm(t, registered)
				fault := wantPodFault(t, rig.pool, podUpdateIssue, tc.kind, record.UpdateStalledNotice, tc.want...)
				if fault.Update == nil || fault.Update.Round != podUpdateRound || len(fault.Update.Waiting) == 0 {
					t.Fatalf("fault has no evidence of the round and waiting roles: %+v", fault.Update)
				}
			})
		})
	}
}

func TestAnUpdateRoundRecordsNewOperatorActionsWithoutRepeatingTheLegacyNotice(t *testing.T) {
	withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
		rig := faultRound(t, registered, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester), readyWorker(claim.RoleReviewer))
		rig.rt.FailPodDrift(errors.New("runtime read failed before claims were suspended"))
		rig.clockAt(podUpdateBound)
		rig.sweepsSettled(2)
		wantPodFault(t, rig.pool, podUpdateIssue, "update-pod-unread", record.UpdateStalledNotice,
			"runtime read failed before claims were suspended")

		rig.suspendByOperator(claim.RoleTester)
		rig.sweepsSettled(3)
		if messages := rig.messages(); len(messages) != 2 || !strings.Contains(messages[1], string(rig.tokens[claim.RoleTester])) {
			t.Fatalf("issue messages after the first suspension = %q, want the read fault and one suspension fault", messages)
		}

		rig.suspendByOperator(claim.RoleReviewer)
		rig.sweepsSettled(3)
		tester, reviewer := rig.claimOf(claim.RoleTester), rig.claimOf(claim.RoleReviewer)
		for _, held := range [][]supervise.Claim{{tester, reviewer}, {reviewer, tester}} {
			rig.s.tellUnreadPod(rig.ctx, podUpdateIssue, rig.snapshot(), podUpdateRound, podUpdatePod, podUpdateDrift, held,
				errors.New("runtime read failed before claims were suspended"), roundClock{now: rig.clock.Now(), grace: podUpdateGrace})
		}
		messages := rig.messages()
		if len(messages) != 3 || !strings.Contains(messages[2], string(rig.tokens[claim.RoleTester])) ||
			!strings.Contains(messages[2], string(rig.tokens[claim.RoleReviewer])) {
			t.Fatalf("issue messages after the second suspension = %q, want one new fault naming both suspensions", messages)
		}
		wantNoPodControllerRow(t, rig.pool, podUpdateIssue, record.UpdateStalledNotice)
		var faults, linked int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*), count(notice_row) from operator_faults
			where issue = $1 and kind = 'update-suspended'`, podUpdateIssue).Scan(&faults, &linked); err != nil {
			t.Fatal(err)
		}
		if faults != 2 || linked != 0 {
			t.Errorf("suspension faults = %d, linked = %d, want two episodes and no new legacy notices", faults, linked)
		}
	})
}

func TestAResuspendedClaimRecordsAnotherFaultInTheSameOpenRound(t *testing.T) {
	for _, podless := range []bool{false, true} {
		t.Run(fmt.Sprintf("podless=%t", podless), func(t *testing.T) {
			rig := faultRound(t, true, readyWorker(claim.RoleTester), readyWorker(claim.RoleImplementer))
			rig.clockAt(podUpdateBound)
			rig.rt.FailPodDrift(errors.New("the runtime cannot read the pod"))
			kind := "update-suspended"
			if podless {
				kind = "update-podless-suspended"
				// Without another hold an authorized launch replaces the round's pod.
				// This hold keeps the pod when the tester resumes.
				rig.suspendByOperator(claim.RoleImplementer)
			}
			rig.suspendByOperator(claim.RoleTester)
			key := string(rig.tokens[claim.RoleTester]) + ":operator"
			if podless {
				key = string(rig.tokens[claim.RoleImplementer]) + ":operator," + key
			}
			seedLegacyPodFault(rig, record.OperatorFault{
				Kind: kind, Issue: podUpdateIssue, OpenedAt: rig.clock.Now(),
				Dedupe: "update-stalled/" + podUpdateIssue + "/" + podUpdateRound + "/" + podUpdateStart.UTC().Format(time.RFC3339Nano) +
					"/" + kind + "/" + key,
				Evidence: record.ControllerNotice{Kind: record.UpdateStalledNotice, Reason: "An operator suspended the tester.",
					Update: &record.UpdateStalled{Round: podUpdateRound}},
			})
			rig.sweepsSettled(2)
			wantPodFault(t, rig.pool, podUpdateIssue, kind, record.UpdateStalledNotice, "An operator suspended")
			first := rig.claimOf(claim.RoleTester)

			rig.clock.advance(time.Minute)
			rig.resumeInPod(claim.RoleTester)
			rig.suspendByOperator(claim.RoleTester)
			again := rig.claimOf(claim.RoleTester)
			if first.UpdateRound != podUpdateRound || again.UpdateRound != first.UpdateRound || again.Generation <= first.Generation {
				t.Fatalf("resuspension changed round or did not advance launch generation: %s/%d to %s/%d",
					first.UpdateRound, first.Generation, again.UpdateRound, again.Generation)
			}
			rig.sweepsSettled(3)
			faults := rig.podFaultEvidence(record.UpdateStalledNotice, kind)
			if len(faults) != 2 || len(rig.messages()) != 2 {
				t.Fatalf("same claim suspended twice: %d faults and %d posts, want one of each per suspension", len(faults), len(rig.messages()))
			}
			for _, fault := range faults {
				if fault.Update == nil || fault.Update.Round != podUpdateRound {
					t.Fatalf("fault update = %+v, want the original round %s", fault.Update, podUpdateRound)
				}
			}
		})
	}
}

func faultRound(t *testing.T, registered bool, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, roles...)
	registerPodFaultController(t, rig.pool, registered)
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role.role, podUpdateRound)
	}
	rig.settleAll()
	return rig
}

func TestAnAllHeadsReadThatKeepsAPauseHeldDiskIsAnOperatorFault(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("read failed=%t", failed), func(t *testing.T) {
			withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
				rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
				registerPodFaultController(t, rig.pool, registered)
				wantRead := roundUnpushed.Commits[0]
				if failed {
					rig.rt.FailWorkspaceWork(podUpdateIssue, errRoundRead)
					wantRead = errRoundRead.Error()
				} else {
					rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
				}
				rig.drifts(podUpdateExchangeDrift)
				rig.refuseUntilReplaced(claim.RoleImplementer)
				pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
				holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
				endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))
				rig.diesRefused(claim.RoleImplementer)
				rig.awaitSwept(claim.RoleImplementer, "the round to read and keep the held disk", func(c supervise.Claim) bool {
					return len(rig.rt.CallsOf("PodWorkspaceWork")) == 1 && c.UpdateRound == ""
				})
				rig.sweepsSettled(2)
				fault := wantPodFault(t, rig.pool, podUpdateIssue, "update-kept-after-pause", record.UpdateStalledNotice,
					fmt.Sprintf("Pause %d", pause), podUpdatePod, "every head", "kept the pod and its disk", wantRead, "Preserve")
				if fault.Update == nil || fault.Update.Round != podUpdateRound || fault.Update.Pod != podUpdatePod {
					t.Fatalf("kept disk's fault update = %+v, want %s on pod %s", fault.Update, podUpdateRound, podUpdatePod)
				}
				wantWaiting(t, fault, map[claim.Role]bool{claim.RoleImplementer: false})
			})
		})
	}
}

func TestWaitsTheDaemonEndsAreNoFault(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
		wait func(*testing.T, bool) *podUpdateRig
	}{
		{"ended pause", "Pause hold 1 still keeps the pod", func(t *testing.T, registered bool) *podUpdateRig {
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			registerPodFaultController(t, rig.pool, registered)
			rig.s.tellPauseHeldWait(rig.ctx, podUpdateIssue, podUpdatePod, rig.snapshot(),
				[]record.WaitingStart{{Role: checkerRole, Slot: claim.Agent(checkerRole), Since: rig.clock.Now()}},
				podPlanRoles{}, nil, podHolds{{ID: 1, HeldAt: rig.clock.Now()}})
			rig.wantRecordedPodWait(checkerRole)
			return rig
		}},
		{"update allowance", "pod_update_max_open_rounds (1)", func(t *testing.T, registered bool) *podUpdateRig {
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			registerPodFaultController(t, rig.pool, registered)
			rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
			rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
			rig.startWaits(checkerRole, checkerWaits, true)
			rig.sweepsSettled(2)
			rig.wantRecordedPodWait(checkerRole)
			return rig
		}},
		{"two pods", "The claims of the issue record two pods.", func(t *testing.T, registered bool) *podUpdateRig {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			registerPodFaultController(t, rig.pool, registered)
			rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
			stale := rig.snapshot()
			rig.displacedInto(claim.RoleTester, podUpdateReplacementPod)
			rig.settleAll()
			rig.clockAt(podUpdateBound)
			rig.s.reconcilePodUpdates(rig.ctx, stale)
			rig.awaitClaim(claim.RoleImplementer, "the past-bound two-pod wait to be recorded", func(c supervise.Claim) bool { return c.UpdateToldAt != nil })
			return rig
		}},
		{"busy role machine", "the claim's machine is busy", func(t *testing.T, registered bool) *podUpdateRig {
			rig := faultRound(t, registered, readyWorker(claim.RoleImplementer))
			rig.clockAt(podUpdateBound.Add(orphanSweepInterval))
			release := sync.OnceFunc(rig.holdInDecision(claim.RoleImplementer))
			defer release()
			swept := make(chan struct{})
			group := rig.snapshot()
			go func() {
				defer close(swept)
				rig.s.reconcilePodUpdates(rig.worker(), group)
			}()
			testwait.Eventually(t, "the busy round to report its wait", func() bool {
				return strings.Contains(rig.logs.String(), "an update round is held past its bound")
			})
			release()
			testwait.Receive(t, "the busy round's sweep to end", swept)
			rig.awaitClaim(claim.RoleImplementer, "the past-bound busy wait to be recorded", func(c supervise.Claim) bool { return c.UpdateToldAt != nil })
			return rig
		}},
		{"no pod and no suspension", "The round waits for a claim of the issue to run again.", func(t *testing.T, registered bool) *podUpdateRig {
			rig := newPodUpdateRig(t, podlessMember(claim.RoleImplementer, supervise.StateLaunchUncertain, "", false))
			registerPodFaultController(t, rig.pool, registered)
			rig.s.tellPodlessRound(rig.ctx, podUpdateIssue, rig.snapshot(), podUpdateRound,
				roundClock{now: podUpdateBound, grace: podUpdateGrace})
			rig.awaitClaim(claim.RoleImplementer, "the past-bound podless wait to be recorded", func(c supervise.Claim) bool { return c.UpdateToldAt != nil })
			return rig
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
				rig := tc.wait(t, registered)
				waits := rig.s.podUpdateWaitsView()
				if len(waits) != 1 || waits[0].Issue != podUpdateIssue || waits[0].Round != podUpdateRound ||
					!strings.Contains(waits[0].Reason, tc.want) {
					t.Fatalf("readable waits = %+v, want this round and %q", waits, tc.want)
				}
				wantNoPodControllerRow(t, rig.pool, podUpdateIssue, record.PodWaitHeldNotice)
				wantNoPodControllerRow(t, rig.pool, podUpdateIssue, record.UpdateStalledNotice)
				wantNoPodFault(t, rig.pool, podUpdateIssue)
			})
		})
	}
	t.Run("concrete fault after a transient wait", func(t *testing.T) {
		withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
			rig := faultRound(t, registered, readyWorker(claim.RoleImplementer))
			rig.clockAt(podUpdateBound.Add(orphanSweepInterval))
			rig.s.tellLateRound(rig.ctx, podUpdateIssue, rig.snapshot(), podUpdateRound, podUpdatePod, podUpdateDrift,
				busyMemberReason(supervise.ErrMachineBusy), stallFault{}, roundClock{now: rig.clock.Now(), grace: podUpdateGrace})
			rig.awaitClaim(claim.RoleImplementer, "the past-bound busy wait to be recorded",
				func(c supervise.Claim) bool { return c.UpdateToldAt != nil })
			wantNoPodControllerRow(t, rig.pool, podUpdateIssue, record.UpdateStalledNotice)
			wantNoPodFault(t, rig.pool, podUpdateIssue)

			rig.rt.FailPodDrift(errors.New("runtime read failed after the machine became free"))
			rig.sweepsSettled(3)
			var noticeRow *int64
			var reason string
			var faults int
			if err := rig.pool.QueryRow(rig.ctx, `select notice_row, evidence->>'reason', count(*) over ()
				from operator_faults where issue = $1 and kind = 'update-pod-unread'`, podUpdateIssue).Scan(&noticeRow, &reason, &faults); err != nil {
				t.Fatalf("read the fault after the transient notice: %v", err)
			}
			if noticeRow != nil || faults != 1 || !strings.Contains(reason, "runtime read failed after the machine became free") {
				t.Fatalf("fault count = %d, notice row = %v, reason = %q, want one concrete fault with no new legacy notice", faults, noticeRow, reason)
			}
			wantNoPodControllerRow(t, rig.pool, podUpdateIssue, record.UpdateStalledNotice)
			if messages := rig.messages(); len(messages) != 1 || messages[0] != reason {
				t.Fatalf("issue messages = %q, want just the concrete fault", messages)
			}
		})
	})
}

func wantNoPodControllerRow(t *testing.T, pool *store.Pool, issue string, kind record.NoticeKind) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'controller_notice' and payload->>'kind' = $2`, issue, string(kind)).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("%s: found %d controller rows of kind %s, want none", issue, count, kind)
	}
}

func (r *podUpdateRig) wantRecordedPodWait(roles ...claim.Role) {
	r.t.Helper()
	got := r.s.podWaitHeldTold[podUpdateIssue]
	if len(got.waits) != len(roles) {
		r.t.Fatalf("recorded waits = %+v, want exactly %v", got.waits, roles)
	}
	for _, role := range roles {
		found := false
		for _, wait := range got.waits {
			found = found || wait.role == role
		}
		if !found {
			r.t.Errorf("recorded waits = %+v, missing %s", got.waits, role)
		}
	}
}

func (r *podUpdateRig) updateFaults() []record.ControllerNotice {
	r.t.Helper()
	return r.podFaultEvidence(record.UpdateStalledNotice, "")
}

func (r *podUpdateRig) podFaultEvidence(kind record.NoticeKind, faultKind string) []record.ControllerNotice {
	r.t.Helper()
	wantNoPodControllerRow(r.t, r.pool, podUpdateIssue, kind)
	rows, err := r.pool.Query(r.ctx, `select evidence from operator_faults
		where issue = $1 and evidence->>'kind' = $2 and ($3 = '' or kind = $3) order by id`,
		podUpdateIssue, string(kind), faultKind)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var faults []record.ControllerNotice
	for rows.Next() {
		var evidence record.ControllerNotice
		if err := rows.Scan(&evidence); err != nil {
			r.t.Fatal(err)
		}
		faults = append(faults, evidence)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return faults
}

func (r *podUpdateRig) wantSilentPodWait(roles ...claim.Role) {
	r.t.Helper()
	r.wantRecordedPodWait(roles...)
	if faults := r.podWaitHeldFaults(); len(faults) != 0 {
		r.t.Errorf("transient waits opened faults: %+v", faults)
	}
}

func seedLegacyPodFault(r *podUpdateRig, fault record.OperatorFault) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.RecordOperatorFault(ctx, tx, fault, true)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

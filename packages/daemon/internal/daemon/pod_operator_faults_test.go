package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
	var id int64
	var evidence, previous []byte
	if err := pool.QueryRow(t.Context(), `select f.notice_row, f.evidence, o.payload
		from operator_faults f join outbox o on o.id = f.notice_row and o.issue = f.issue
		where f.issue = $1 and f.kind = $2 and o.kind = 'controller_notice'`, issue, kind).Scan(&id, &evidence, &previous); err != nil {
		t.Fatalf("read %s's %s fault beside its controller notice: %v", issue, kind, err)
	}
	var fault, old record.ControllerNotice
	if err := json.Unmarshal(evidence, &fault); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(previous, &old); err != nil {
		t.Fatal(err)
	}
	if fault.Kind != legacy || old.Kind != legacy || fault.Role != old.Role {
		t.Fatalf("fault evidence = %+v, controller notice %d = %+v, want %s and the original role", fault, id, old, legacy)
	}
	if fault.Reason == old.Reason {
		t.Errorf("fault reason did not change for the operator: %s", fault.Reason)
	}
	if fault.Update != nil && old.Update != nil {
		got, err := json.Marshal(fault.Update)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(old.Update)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("fault update = %s, controller notice update = %s", got, want)
		}
	} else if fault.Update != old.Update {
		t.Errorf("fault update = %+v, controller notice update = %+v", fault.Update, old.Update)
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
	if faults != 1 || notices != 1 || posts != 1 {
		t.Errorf("got %d faults, %d legacy notices and %d issue messages, want one of each", faults, notices, posts)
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
		// Leave the legacy notice and issue message queued while the workspace check itself runs.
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
	})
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
				wantPodFault(t, pool, issue, string(tc.kind), tc.kind, append([]string{"architect"}, tc.want...)...)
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
		wantPodFault(t, rig.pool, rig.issue.Key, "idle-suspension-held", record.PodWaitHeldNotice,
			"checker", readerPod, string(rig.token), "The controller suspended", "operator grant")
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
				wantPodFault(t, rig.pool, podUpdateIssue, "update-workspace-declined", record.PodWaitHeldNotice, want...)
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
		rig.wantPodWaitToldOnce("the first wait behind a decline", checkerRole)

		rig.startWaits(critic, checkerWaits, true)
		rig.sweepsSettled(2)
		if notices := rig.podWaitHeldNotices(); len(notices) != 2 || notices[1].Role != critic {
			t.Fatalf("legacy notices after the second wait = %+v, want one for each waiter", notices)
		}

		rig.startWaits(examiner, checkerWaits, true)
		rig.startWaits(auditor, checkerWaits, true)
		next := rig.restart()
		next.sweepsSettled(2)
		if notices := next.podWaitHeldNotices(); len(notices) != 3 ||
			!strings.Contains(notices[2].Reason, string(examiner)) || !strings.Contains(notices[2].Reason, string(auditor)) ||
			strings.Contains(notices[2].Reason, string(checkerRole)) || strings.Contains(notices[2].Reason, string(critic)) {
			t.Fatalf("legacy notices after restart = %+v, want the third notice to name only the two new waiters", notices)
		}
		again := next.restart()
		again.sweepsSettled(2)
		if notices := again.podWaitHeldNotices(); len(notices) != 3 {
			t.Errorf("legacy notice count after all four waits were recorded = %d, want 3", len(notices))
		}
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
		if linked != 3 {
			t.Errorf("faults linked to legacy notices = %d, want one fault for each of the three legacy notices", linked)
		}
		if messages := again.messages(); len(messages) != 4 {
			t.Fatalf("issue messages after the overlapping waits = %q, want one per wait", messages)
		}
	})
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
		if notices := rig.notices(); len(notices) != 1 {
			t.Errorf("legacy notice count = %d, want only the original unread-pod notice", len(notices))
		}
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
				wantPodFault(t, rig.pool, podUpdateIssue, "update-kept-after-pause", record.UpdateStalledNotice,
					fmt.Sprintf("Pause %d", pause), podUpdatePod, "every head", "kept the pod and its disk", wantRead, "Preserve")
			})
		})
	}
}

func TestWaitsTheDaemonEndsAreNoFault(t *testing.T) {
	for _, tc := range []struct {
		name string
		wait func(*testing.T, bool) (*podUpdateRig, []record.ControllerNotice)
	}{
		{"ended pause", func(t *testing.T, registered bool) (*podUpdateRig, []record.ControllerNotice) {
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			registerPodFaultController(t, rig.pool, registered)
			rig.s.tellPauseHeldWait(rig.ctx, podUpdateIssue, podUpdatePod, rig.snapshot(),
				[]record.WaitingStart{{Role: checkerRole, Slot: claim.Agent(checkerRole), Since: rig.clock.Now()}},
				podPlanRoles{}, nil, podHolds{{ID: 1, HeldAt: rig.clock.Now()}})
			return rig, rig.podWaitHeldNotices()
		}},
		{"update allowance", func(t *testing.T, registered bool) (*podUpdateRig, []record.ControllerNotice) {
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			registerPodFaultController(t, rig.pool, registered)
			rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
			rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
			rig.startWaits(checkerRole, checkerWaits, true)
			rig.sweepsSettled(2)
			return rig, rig.podWaitHeldNotices()
		}},
		{"two pods", func(t *testing.T, registered bool) (*podUpdateRig, []record.ControllerNotice) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			registerPodFaultController(t, rig.pool, registered)
			rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
			stale := rig.snapshot()
			rig.displacedInto(claim.RoleTester, podUpdateReplacementPod)
			rig.settleAll()
			rig.clockAt(podUpdateBound)
			rig.s.reconcilePodUpdates(rig.ctx, stale)
			return rig, rig.notices()
		}},
		{"busy role machine", func(t *testing.T, registered bool) (*podUpdateRig, []record.ControllerNotice) {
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
			testwait.Eventually(t, "the busy round's controller notice or the sweep's end", func() bool {
				select {
				case <-swept:
					return true
				default:
					return len(rig.notices()) != 0
				}
			})
			release()
			testwait.Receive(t, "the busy round's sweep to end", swept)
			return rig, rig.notices()
		}},
		{"no pod and no suspension", func(t *testing.T, registered bool) (*podUpdateRig, []record.ControllerNotice) {
			rig := newPodUpdateRig(t, podlessMember(claim.RoleImplementer, supervise.StateLaunchUncertain, "", false))
			registerPodFaultController(t, rig.pool, registered)
			rig.s.tellPodlessRound(rig.ctx, podUpdateIssue, rig.snapshot(), podUpdateRound,
				roundClock{now: podUpdateBound, grace: podUpdateGrace})
			return rig, rig.notices()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withPodFaultControllerStates(t, func(t *testing.T, registered bool) {
				rig, existing := tc.wait(t, registered)
				if len(existing) != 1 {
					t.Fatalf("legacy notice count = %d, want one to show the wait reached the notice path", len(existing))
				}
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
			rig.awaitClaim(claim.RoleImplementer, "the legacy notice to be marked told",
				func(c supervise.Claim) bool { return c.UpdateToldAt != nil })
			if notices := rig.notices(); len(notices) != 1 || !strings.Contains(notices[0].Reason, "machine") {
				t.Fatalf("transient controller notices = %+v, want one notice about the busy machine", notices)
			}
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
			if notices := rig.notices(); len(notices) != 1 {
				t.Fatalf("legacy controller notice count = %d, want the original transient notice only", len(notices))
			}
			if messages := rig.messages(); len(messages) != 1 || messages[0] != reason {
				t.Fatalf("issue messages = %q, want just the concrete fault", messages)
			}
		})
	})
}

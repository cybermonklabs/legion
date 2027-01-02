package record

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type readCall func(ctx context.Context, tx pgx.Tx) error

const (
	approvalWithdrawalRead = "record Postgres.ForgetWithdrawnApproval"
	fenceApprovalIssue     = "FENCE-1"
	fenceApprovalArtifact  = "fence-approval-document"
	fenceApprovalAsk       = "fence-approval-ask"
)

var fenceApprovalAt = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

var listedFencedReads = []string{
	"record Postgres.Issues", "record Postgres.LiveIssues", "record Postgres.QueuedRootsUnder",
	"record Postgres.SlottedIssues", "record Postgres.OpenPullRequestsOnBase", "record Postgres.Slots",
	"record Postgres.OpenPullRequests", "record Postgres.HolderClaims",
	"record Postgres.AllPhases", "record Postgres.GatedIssues", "record Postgres.UnfinishedLanes",
	"record Postgres.PendingStatusWrites", "record Postgres.Assignments", "record Postgres.TreeTold",
	"record Postgres.InitFlowBoot", "record Postgres.FlowRunsTx", "record Postgres.FlowReadingsTx",
	"record FlowRepositoriesTx", "record FlowIssueFactsTx",
	"record Postgres.SparedThroughLinger",
	"record Postgres.SelectedClaimWork", "record Postgres.SelectedClaimIssues", "store Store.ShownIssuesTx",
}

const selectedClaimSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('A', 'A', 'TEST', 'a', 'implementing', 1, 'done', 'A', 1);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
	('claim-a', 'test', 'A', 'A', 'implementer', 1, '', '', 'queued', 0, 0, 0, 0);
insert into selected_claim_states (project, issue, trees) values ('TEST', 'B-1', '{A}'), ('PEER', 'C-1', '{A}')`

func selectedClaimWorkCall(records *Postgres, seed string, want SelectedClaimWork) readCall {
	return func(ctx context.Context, tx pgx.Tx) error {
		if seed != "" {
			if _, err := tx.Exec(ctx, seed); err != nil {
				return err
			}
		}
		got, err := records.SelectedClaimWork(ctx, tx)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("the publication work = %+v, want %+v", got, want)
		}
		return nil
	}
}

const (
	bindPreparedRead    = "store Store.BindPreparedTaskPod"
	restorePreparedRead = "store Store.RestorePreparedTaskBinding"
	exitPreparedRead    = "store Store.RecordPreparedTaskExit"
	preparedFenceIssue  = "A-17"
	preparedFenceRun    = "11000000-0000-4000-8000-000000000001"
)

var preparedFenceLocator = runtime.Locator{
	Runtime: runtime.RuntimeSandbox, Claim: "legion-test-a-17-implementer",
	Incarnation: runtime.SandboxIncarnation("prepared-pod", 1),
	Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "prepared", PodUID: "prepared-pod",
		Container: runtime.IssuePodContainer, Generation: 1},
}

func preparedFenceLaunch(number uint64) store.SavedTaskLaunch {
	launch := store.SavedTaskLaunch{
		TaskLaunch: claim.TaskLaunch{Issue: preparedFenceIssue, Task: "build", Attempt: preparedFenceRun, Launch: number},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: preparedFenceRun,
			BindingID: fmt.Sprintf("22000000-0000-4000-8000-%012d", number)},
		Claim: preparedFenceLocator.Claim,
	}
	if number >= 2 {
		launch.PreparedPod = &preparedFenceLocator
	}
	if number == 3 {
		launch.ProcessGeneration = preparedFenceLocator.Sandbox.Generation
		launch.Session = "prepared-session"
	}
	return launch
}

func argumentCalls(records *Postgres, st *store.Store, pods *store.PodRecords) map[string]readCall {
	const taskID = "a"
	const rowID = "f152995c-de90-4632-9abd-93ce64e33c20"
	worker := claim.Token("legion-test-test-1-implementer")
	locator := runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: worker, Incarnation: runtime.SandboxIncarnation("scope-test-pod", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "scope-test", PodUID: "scope-test-pod",
			Container: runtime.IssuePodContainer, Generation: 1},
	}
	launch := store.SavedTaskLaunch{
		TaskLaunch:      claim.TaskLaunch{Issue: "A-1", Task: taskID, Attempt: rowID, Launch: 1},
		TaskLaunchProof: claim.TaskLaunchProof{TeamRun: rowID, BindingID: rowID},
		Claim:           worker, ProcessGeneration: 1, ProcessLocator: &locator,
	}
	return map[string]readCall{
		"record Postgres.KeptApprovalWithdrawn": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.KeptApprovalWithdrawn(ctx, tx, KeptApproval{
				Artifact: fenceApprovalArtifact, Approved: 1, AnswerAt: fenceApprovalAt, Ask: fenceApprovalAsk,
			})
			return err
		},
		"record RecordApprovalAnswer": func(ctx context.Context, tx pgx.Tx) error {
			return RecordApprovalAnswer(ctx, tx, fenceApprovalIssue, fenceApprovalArtifact, 1, EventMark{Seq: 1, At: fenceApprovalAt}, fenceApprovalAsk)
		},
		approvalWithdrawalRead: func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ForgetWithdrawnApproval(ctx, tx, fenceApprovalIssue, fenceApprovalAsk, []string{fenceApprovalArtifact}, fenceApprovalAt)
			return err
		},
		"record Postgres.ForgetReopenedAsk": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ForgetReopenedAsk(ctx, tx, "A-1", "dispatch://A-1/ask/ask-1", EventMark{Seq: 2}, nil)
			return err
		},
		"record Postgres.KeptAskReopened": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.KeptAskReopened(ctx, tx, DecisionMark{
				Issue: "A-1", Ref: "dispatch://A-1/ask/ask-1", Decision: DecisionAskAnswered, Seq: 1,
			})
			return err
		},
		"record LaterCatchUpLaunch": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := LaterCatchUpLaunch(ctx, tx, "A-1", 1)
			return err
		},
		"record Postgres.InitFlowBoot": func(ctx context.Context, tx pgx.Tx) error {
			return records.InitFlowBoot(ctx, tx, testpg.Project, time.Now())
		},
		"record FlowRepositoriesTx": func(ctx context.Context, tx pgx.Tx) error {
			_, err := FlowRepositoriesTx(ctx, tx, testpg.Project, time.Now())
			return err
		},
		"record FlowIssueFactsTx": func(ctx context.Context, tx pgx.Tx) error {
			_, err := FlowIssueFactsTx(ctx, tx, testpg.Project, time.Now())
			return err
		},
		"record Postgres.PutDispatchIssues": func(ctx context.Context, tx pgx.Tx) error {
			return records.PutDispatchIssues(ctx, tx, []DispatchReading{
				{Key: "A-2", Project: "A", Seq: 1, Status: Carry("done"), ClaimedBy: "session-1", ClaimSeq: 1},
			})
		},
		"record Postgres.DispatchIssuesApplied": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.DispatchIssuesApplied(ctx, tx, []string{"A-2"})
			return err
		},
		"record Postgres.BeginDispatchRecovery": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.BeginDispatchRecovery(ctx, tx, "A", "listing")
			return err
		},
		"record Postgres.StageDispatchRecovery": func(ctx context.Context, tx pgx.Tx) error {
			generation, err := records.BeginDispatchRecovery(ctx, tx, "A", "listing")
			if err != nil {
				return err
			}
			return records.StageDispatchRecovery(ctx, tx, generation, []DispatchReading{
				{Key: "A-2", Project: "A", Seq: 1, Status: Carry("done")},
			})
		},
		"record Postgres.PublishDispatchRecovery": func(ctx context.Context, tx pgx.Tx) error {
			generation, err := records.BeginDispatchRecovery(ctx, tx, "A", "listing")
			if err != nil {
				return err
			}
			return records.PublishDispatchRecovery(ctx, tx, generation)
		},
		"record Postgres.AbandonDispatchRecovery": func(ctx context.Context, tx pgx.Tx) error {
			return records.AbandonDispatchRecovery(ctx, tx, "A")
		},
		"record Postgres.ReclaimDispatchRecovery": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ReclaimDispatchRecovery(ctx, tx, "A", 1)
			return err
		},
		"record Postgres.EarlierNotices": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.EarlierNotices(ctx, tx, "A", 1)
			return err
		},
		"record Postgres.RecentClaimIssues": func(ctx context.Context, tx pgx.Tx) error {
			now := time.Now()
			_, err := records.RecentClaimIssues(ctx, tx, "TEST", now.Add(-time.Hour), now)
			return err
		},
		"record Postgres.BaselineAgentTold": func(ctx context.Context, tx pgx.Tx) error {
			if treelock.ProjectRead(ctx) == nil {
				if _, err := tx.Exec(ctx, fenceSeed+`;
					insert into design_news_told (issue, audience, agent, session, versions, opening_owed, opening_seq, told_at)
					values ('A-1', 'holder', '', '', '{}'::jsonb, false, 0, now())`); err != nil {
					return err
				}
			}
			return records.BaselineAgentTold(ctx, tx, "A-1", ToldAgent{Name: "agent-a", Session: "session-a"}, "A", time.Now())
		},
		"record Postgres.ClaimStopSeen": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ClaimStopSeen(ctx, tx, "A-1", "OTHER-1", 1, time.Now())
			return err
		},
		"record Postgres.HoldStopSeq": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.HoldStopSeq(ctx, tx, "A-1", "OTHER-1", 1)
			return err
		},
		"record Postgres.ResumeOwnStop": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ResumeOwnStop(ctx, tx, "A-1", "session:session-a", 1)
			return err
		},
		"record Postgres.LockCheckWakeLease": func(ctx context.Context, tx pgx.Tx) error {
			return records.LockCheckWakeLease(ctx, tx, "A-1", 1, "lease-1", time.Now())
		},
		"record Postgres.AncestorsOf": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.AncestorsOf(ctx, tx, "TEST", []string{"TEST-1"})
			return err
		},
		"record Postgres.WaitEndCauses": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.WaitEndCauses(ctx, tx, "TEST", []Run{{
				Ref:   StepRef{task: TaskID{issue: "TEST-1", generation: 1, id: "default"}, kind: PlaceStep},
				Claim: "legion-test-test-1-implementer", Role: "implementer",
			}})
			return err
		},
		"record Postgres.ReleaseHeldDecisions": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ReleaseHeldDecisions(ctx, tx, "legion-test-test-1-implementer", "delivery-1", []DecisionMark{{Ref: "ref-1"}})
			return err
		},
		"record Postgres.RoleHolders": func(ctx context.Context, tx pgx.Tx) error {
			if treelock.ProjectRead(ctx) == nil {
				if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
					launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ('legion-test-test-1-implementer', 'test', 'TEST-1', 'TEST-1', 'implementer', 1, 'session-1', '', 'ready', 0, 0, 0, 0)`); err != nil {
					return err
				}
			}
			_, err := records.RoleHolders(ctx, tx, "TEST-1")
			return err
		},
		"record Postgres.SessionClaim": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.SessionClaim(ctx, tx, "TEST", "session-1")
			return err
		},
		"store PodRecords.ClaimBySession": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := pods.ClaimBySession(ctx, tx, "session-1")
			return err
		},
		"store Store.ClaimByBootTokenHash": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := st.ClaimByBootTokenHash(ctx, []byte("boot-token-hash"))
			return err
		},
		"store Store.ShownClaimsPage": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := st.ShownClaimsPage(ctx, "test", "TEST", time.Now(), "", 1)
			return err
		},
		"store UnappliedLaunchesTx": func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.UnappliedLaunchesTx(ctx, tx, "test", "launch")
			return err
		},
		"store Store.HoldSessions": func(ctx context.Context, tx pgx.Tx) error {
			_, err := st.HoldSessions(ctx, "TEST", "legion-test-test-1-implementer", []supervise.Hold{{Kind: supervise.HoldSessionID, Name: "session-1"}})
			return err
		},
		"store Store.Pause": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := st.Pause(ctx, store.PauseRequest{Project: "TEST", By: store.PauseActor{Kind: store.PauseByOperator},
				Reason: "the read fence's test", At: time.Now(),
				StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) { return store.PauseRow{}, nil }})
			return err
		},
		"store Store.ScanConversations": func(ctx context.Context, tx pgx.Tx) error {
			_, err := st.ScanConversations(ctx, []store.AgentConversation{{Session: "session-1", Project: "TEST", Issue: "TEST-1",
				Role: "implementer", Token: "legion-test-test-1-implementer", Harness: runtime.BackendOmp, StartedAt: time.Now(), RecordedAt: time.Now()}})
			return err
		},
		"store Store.GatewayClassesOf": func(ctx context.Context, _ pgx.Tx) error {
			_, err := st.GatewayClassesOf(ctx, testpg.Project, []string{"A-1"})
			return err
		},
		bindPreparedRead: func(ctx context.Context, _ pgx.Tx) error {
			return st.BindPreparedTaskPod(ctx, preparedFenceLaunch(1), preparedFenceLocator)
		},
		restorePreparedRead: func(ctx context.Context, _ pgx.Tx) error {
			return st.RestorePreparedTaskBinding(ctx, preparedFenceLaunch(2))
		},
		exitPreparedRead: func(ctx context.Context, _ pgx.Tx) error {
			return st.RecordPreparedTaskExit(ctx, preparedFenceLaunch(3),
				runtime.Observation{Kind: runtime.Gone, Locator: preparedFenceLocator, At: time.Now()})
		},
		"store Store.BindTaskProcessAt": func(ctx context.Context, _ pgx.Tx) error {
			return st.BindTaskProcessAt(ctx, launch, locator)
		},
		"store Store.BindTaskProcessBeforeBrief": func(ctx context.Context, _ pgx.Tx) error {
			return st.BindTaskProcessBeforeBrief(ctx, launch, locator)
		},
		"store Store.MarkTaskRecoveryNotice": func(ctx context.Context, _ pgx.Tx) error {
			replacement := launch
			replacement.Launch++
			return st.MarkTaskRecoveryNotice(ctx, replacement, "relaunch:scope-test")
		},
		"store Store.RecordObservedTaskExit": func(ctx context.Context, _ pgx.Tx) error {
			return st.RecordObservedTaskExit(ctx, launch, runtime.Observation{Kind: runtime.Gone, Locator: locator, At: time.Now()})
		},
		"store Store.RecordTaskScopeEnd": func(ctx context.Context, _ pgx.Tx) error {
			return st.RecordTaskScopeEnd(ctx, launch, runtime.Observation{Kind: runtime.Gone, Locator: locator, At: time.Now()})
		},
		"store Store.RecordTaskTake": func(ctx context.Context, _ pgx.Tx) error {
			return st.RecordTaskTake(ctx, store.SavedTaskTake{
				Issue: "A-1", Task: taskID, TeamRun: rowID, RequestID: rowID, ReadinessRevision: 1,
			}, rowID)
		},
		"store Store.RememberOutsideTaskGrants": func(ctx context.Context, _ pgx.Tx) error {
			return st.RememberOutsideTaskGrants(ctx, []store.OutsideTaskGrant{
				{Issue: "B-1", Task: taskID, Attempt: rowID, TeamRun: rowID, Team: "A-1"},
			})
		},
		"store Store.ReserveRunningTaskLaunch": func(ctx context.Context, _ pgx.Tx) error {
			_, err := st.ReserveRunningTaskLaunch(ctx, launch.TaskLaunch, rowID, worker, 1)
			return err
		},
		"store Store.ReserveOutsideTaskTake": func(ctx context.Context, _ pgx.Tx) error {
			_, err := st.ReserveOutsideTaskTake(ctx, "A-1", rowID, "B-1", taskID, 1, "test approval")
			return err
		},
		"record Postgres.RetractCheckResultDefect": func(ctx context.Context, tx pgx.Tx) error {
			return records.RetractCheckResultDefect(ctx, tx, "A-1", "test-check", rowID, "test-head", time.Now())
		},
		"record ReadLineFacts": func(ctx context.Context, tx pgx.Tx) error {
			_, err := ReadLineFacts(ctx, tx, records, "TEST", nil, nil)
			return err
		},
		"record ReadLineFactsUnder": func(ctx context.Context, tx pgx.Tx) error {
			_, err := ReadLineFactsUnder(ctx, tx, records, "TEST", nil, nil, SlotRule{})
			return err
		},
		"record Postgres.OpenPullRequestsOnBase": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.OpenPullRequestsOnBase(ctx, tx, "acme/widgets", "main")
			return err
		},
		"record RenameCandidates": func(ctx context.Context, tx pgx.Tx) error {
			_, err := RenameCandidates(ctx, tx, "TEST", "acme/widgets", nil)
			return err
		},
		"record ResetGatesAfterEarlierRelease": func(ctx context.Context, tx pgx.Tx) error {
			if treelock.ProjectRead(ctx) == nil {
				if _, err := tx.Exec(ctx, "insert into daemon_boot (project, started_at) values ('TEST', now())"); err != nil {
					return err
				}
			}
			_, err := ResetGatesAfterEarlierRelease(ctx, tx, records, "TEST", nil, time.Now())
			return err
		},
		"record RunsAStep": func(ctx context.Context, tx pgx.Tx) error { _, err := RunsAStep(ctx, tx, "agent"); return err },
		"record Postgres.tellGiveUp": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.tellGiveUp(ctx, tx, "TEST-1", 1, time.Now())
			return err
		},
		"record Postgres.PauseHeldRows": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.PauseHeldRows(ctx, tx, "TEST", time.Now())
			return err
		},
		"record Postgres.MarkPauseHeldRows": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.MarkPauseHeldRows(ctx, tx, "TEST", 1, time.Now())
			return err
		},
		"record Postgres.StartsOfIssueWaitingForPod": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StartsOfIssueWaitingForPod(ctx, tx, "TEST", "TEST-1")
			return err
		},
		"record Postgres.StartsWaitingForPodSince": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StartsWaitingForPodSince(ctx, tx, "TEST")
			return err
		},
		"store OpenPauseStopsTx": func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.OpenPauseStopsTx(ctx, tx, 1)
			return err
		},
		"record Postgres.SelectedClaimWork": selectedClaimWorkCall(records,
			selectedClaimSeed+";\n"+outboxRow("state_change", "PENDING"),
			SelectedClaimWork{Dirty: true, Tokens: []string{"test"}, Projects: []string{"PEER", "TEST", "PENDING"}, PendingProjects: []string{"PENDING"}}),
		"record Postgres.SelectedClaimIssues": func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, selectedClaimSeed); err != nil {
				return err
			}
			got, err := records.SelectedClaimIssues(ctx, tx, "TEST", "test")
			if err != nil {
				return err
			}
			if want := []string{"A", "B-1"}; !slices.Equal(got, want) {
				return fmt.Errorf("the changed issues = %v, want %v", got, want)
			}
			return nil
		},
		"record Postgres.SelectedClaimRecordedIssues": func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, selectedClaimSeed); err != nil {
				return err
			}
			got, err := records.SelectedClaimRecordedIssues(ctx, tx, "TEST", []string{"A", "B-1"})
			if err != nil {
				return err
			}
			if want := map[string]bool{"A": true}; !maps.Equal(got, want) {
				return fmt.Errorf("the recorded issues = %v, want %v", got, want)
			}
			return nil
		},
		"store Store.RetireObsoleteWorkAtBoot": func(ctx context.Context, _ pgx.Tx) error {
			return st.RetireObsoleteWorkAtBoot(ctx, "TEST", time.Now())
		},
		"store Store.ShownIssuesTx": func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, selectedClaimSeed); err != nil {
				return err
			}
			got, err := st.ShownIssuesTx(ctx, tx, "test", "TEST", []string{"A"}, time.Now())
			if err != nil {
				return err
			}
			if shown := got["A"].Claims; len(shown) != 1 || !shown[0].Over {
				return fmt.Errorf("the shown issues = %+v, want the over claim of A shown", got)
			}
			return nil
		},
		"record Postgres.ScheduleSelectedClaimRefresh": func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, selectedClaimSeed+`;
				update issues set linger_until = '2026-12-29T01:00:00Z' where key = 'A'`); err != nil {
				return err
			}
			got, err := records.ScheduleSelectedClaimRefresh(ctx, tx, "TEST", []string{"A"}, time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
			if err != nil {
				return err
			}
			if want := []string{"A"}; !slices.Equal(got, want) {
				return fmt.Errorf("the scheduled roots = %v, want %v", got, want)
			}
			return nil
		},
		// The actor owner methods cannot join the transaction that readUnder gives them: each opens a transaction of
		// its own, which takes no scope, so the sweep sees only that each sends a statement.
		// TestEachActorOwnerMethodRunsInTheFactsTransaction runs each in a fact, with records that reach its paths.
		"store Store.ReserveActorOwner": func(ctx context.Context, _ pgx.Tx) error {
			_, _, err := st.ReserveActorOwner(ctx, store.ActorOwner{Atespace: "legion-test", Name: "test-1-aaaaaaaa", Project: testpg.Project,
				Kind: store.ActorOwnerIssue, Key: "TEST-1",
				ActorOwnerState: store.ActorOwnerState{Template: "legion-actor", IntendedState: store.ActorRunning}})
			return err
		},
		"store Store.BindActorUID": func(ctx context.Context, _ pgx.Tx) error {
			_, err := st.BindActorUID(ctx, testpg.Project, "legion-test", "test-1-aaaaaaaa", "uid-1")
			return err
		},
		"store Store.ActorOwnerByUID": func(ctx context.Context, _ pgx.Tx) error {
			_, _, err := st.ActorOwnerByUID(ctx, testpg.Project, "uid-1")
			return err
		},
		"store Store.LiveActorOwner": func(ctx context.Context, _ pgx.Tx) error {
			_, _, err := st.LiveActorOwner(ctx, testpg.Project, store.ActorOwnerIssue, "TEST-1")
			return err
		},
		"store Store.ActorOwners": func(ctx context.Context, _ pgx.Tx) error {
			_, err := st.ActorOwners(ctx, testpg.Project)
			return err
		},
		"store Store.ChangeActorOwner": func(ctx context.Context, _ pgx.Tx) error {
			_, err := st.ChangeActorOwner(ctx, testpg.Project, "uid-1", 1, func(state store.ActorOwnerState) (store.ActorOwnerState, error) {
				return state, nil
			})
			return err
		},
		"store Store.MarkActorDeleted": func(ctx context.Context, _ pgx.Tx) error {
			_, err := st.MarkActorDeleted(ctx, testpg.Project, "uid-1")
			return err
		},
		"store Store.CloseUnboundActorOwner": func(ctx context.Context, _ pgx.Tx) error {
			_, err := st.CloseUnboundActorOwner(ctx, testpg.Project, "legion-test", "test-1-aaaaaaaa")
			return err
		},
	}
}

var silentRefusals = []string{
	"record Postgres.AssignTaskBranch",
	"record Postgres.CarryDefects",
	"record Postgres.CarryNextChangeDefects",
	"record Postgres.CarryPlan",
	"record Postgres.ClaimIntakeReplay",
	"record Postgres.ClaimRow",
	"record Postgres.ClearGeneration",
	"record Postgres.ClearTreeGeneration",
	"record Postgres.CloseIntakeGiveUp",
	"record Postgres.CompleteMergeSnapshot",
	"record Postgres.CompleteMergeSnapshotFromGitHub",
	"record Postgres.CompletePullRequestMerge",
	"record Postgres.ControllerSession",
	"record Postgres.CorrectIssueRepository",
	"record Postgres.Declare",
	"record Postgres.DiscardIntakeGiveUps",
	"record Postgres.Enqueue",
	"record Postgres.EnqueueDesignGates",
	"record Postgres.EnqueueGatedSteps",
	"record Postgres.EnqueueID",
	"record Postgres.EnqueueProjectController",
	"record Postgres.EnqueueStart",
	"record Postgres.EnqueueStateChange",
	"record Postgres.EnqueueUnder",
	"record Postgres.EndRun",
	"record Postgres.EndRunWait",
	"record Postgres.FillIssueRepository",
	"record Postgres.FillNextChangeStartHead",
	"record Postgres.ForgetOwnerStepTold",
	"record Postgres.GiveRunTask",
	"record Postgres.GiveUpIntakeMessage",
	"record Postgres.KeepFinal",
	"record Postgres.KeepLateCount",
	"record Postgres.KeepLaunch",
	"record Postgres.KeepRead",
	"record Postgres.KeepPendingStartTotals",
	"record Postgres.KeepStartTotals",
	"record Postgres.LandOwnWriteAsker",
	"record Postgres.LatestRunPullRequest",
	"record Postgres.MarkOwnerStepEnded",
	"record Postgres.MarkOwnerStepTold",
	"record Postgres.MarkRunEnded",
	"record Postgres.MarkSignedOff",
	"record Postgres.MoveTask",
	"record Postgres.OpenTreeLifecycle",
	"record Postgres.OpenUncountedStep",
	"record Postgres.PullRequestOfLatestRun",
	"record Postgres.PullRequestOfRun",
	"record Postgres.PullRequestOfTask",
	"record Postgres.PullRequestRowOfLatestRun",
	"record Postgres.PullRequestRowOfRun",
	"record Postgres.PullRequestRowOfTask",
	"record Postgres.PutAttestation",
	"record Postgres.PutCheckRead",
	"record Postgres.PutDefect",
	"record Postgres.PutDesignChanges",
	"record Postgres.PutDesignHistoryUnread",
	"record Postgres.PutDispatchIssue",
	"record Postgres.PutHandedOverRoot",
	"record Postgres.PutHandover",
	"record Postgres.PutIssue",
	"record Postgres.PutMergeSnapshot",
	"record Postgres.PutReviewAssignment",
	"record Postgres.PutRunWait",
	"record Postgres.PutStanding",
	"record Postgres.PutStandingNotingGatewayClass",
	"record Postgres.PutSubmittedReview",
	"record Postgres.PutTaskSteps",
	"record Postgres.QueueAdmissionBlock",
	"record Postgres.RecordLiveStartFailure",
	"record Postgres.RecordOwnWriteAsker",
	"record Postgres.RecordRefusedStart",
	"record Postgres.ReleaseTask",
	"record Postgres.ReportJoinedStep",
	"record Postgres.RetractJoinedReport",
	"record Postgres.RoleRun",
	"record Postgres.Run",
	"record Postgres.RunOfClaimWait",
	"record Postgres.RunOfWait",
	"record Postgres.SetPassedHead",
	"record Postgres.SetSubmittedReviewAttempt",
	"record Postgres.StartRun",
	"record Postgres.StartSubmittedReview",
	"record Postgres.StopTask",
	"record Postgres.TakeSignOff",
	"record Postgres.TaskRan",
	"record Postgres.WithdrawDefect",
	"store PodRecords.RecordVolumeNotice",
	"store PodRecords.VolumeNoticeCounts",
	"store Store.AdvanceControllerPublication",
	"store Store.EndPauseStop",
	"store Store.EndPodHoldStreaks",
	"store Store.HoldPodReplacement",
	"store Store.FinishProjectRelease",
	"store Store.IssueSuspension",
	"store Store.MintControllerThen",
	"store Store.PauseRefusesProjectRelease",
	"store Store.RecordPodReplacement",
	"store Store.RecordProjectRelease",
	"store Store.ReleaseIdleIssue",
	"store Store.Resume",
	"store Store.StartKeptPod",
	"store Store.StartProjectRelease",
	"store Store.TakeProject",
}

var silentEmpty = []string{
	"record Postgres.ArchitectEntries",
	"record Postgres.ArchitectLaunches",
	"record Postgres.AssignmentsFor",
	"record Postgres.ClaimKeptDecisions",
	"record Postgres.ClearWaitShown",
	"record Postgres.ClearWaitWithdrawals",
	"record Postgres.DeclaredWaitReleases",
	"record Postgres.DesignChangesOf",
	"record Postgres.DesignHistoryUnreadOf",
	"record Postgres.DispatchChildren",
	"record Postgres.DispatchIssuesOf",
	"record Postgres.EntryRuns",
	"record Postgres.FillTold",
	"record Postgres.ForgetKeptDecisions",
	"record Postgres.Gates",
	"record Postgres.ImportedTaskWorkflows",
	"record Postgres.IssuesByKey",
	"record Postgres.IssuesOf",
	"record Postgres.MarkEndedUnmerged",
	"record Postgres.OpenRuns",
	"record Postgres.PhaseEntries",
	"record Postgres.PhasesOf",
	"record Postgres.PlanVersionsInUse",
	"record Postgres.PlansOf",
	"record Postgres.ProjectionEntryRuns",
	"record Postgres.ProjectionPullRequests",
	"record Postgres.ProjectClaims",
	"record Postgres.ProveCarriedUnmergedHeads",
	"record Postgres.PullRequestSetsAndMergesOf",
	"record Postgres.PullRequestSetsOf",
	"record Postgres.PullRequestsOf",
	"record Postgres.PutAssignments",
	"record Postgres.PutDispatchClaim",
	"record Postgres.RoleClaims",
	"record Postgres.RoleRuns",
	"record Postgres.RootAsks",
	"record Postgres.Runs",
	"record Postgres.SessionOfTree",
	"record Postgres.StepRuns",
	"record Postgres.StoppedStep",
	"record Postgres.SubmittedReviewOf",
	"record Postgres.SweepPassedFailures",
	"record Postgres.TaskPullRequestRowsOf",
	"record Postgres.TaskRunMovements",
	"record Postgres.TreeLifecycles",
	"store PodRecords.ClaimByToken",
	"store Store.GrantClaim",
	"store Store.IssuesClaims",
	"store Store.IssuesClaimsTx",
	"store Store.IssuesReleasedForWait",
}

func methodCalls(pkg string, receiver any) map[string]readCall {
	value := reflect.ValueOf(receiver)
	calls := map[string]readCall{}
	contextType, txType, errorType := reflect.TypeFor[context.Context](), reflect.TypeFor[pgx.Tx](), reflect.TypeFor[error]()
	for i := range value.NumMethod() {
		method, kind := value.Method(i), value.Type().Method(i)
		if method.Type().NumIn() == 0 || method.Type().In(0) != contextType {
			continue
		}
		calls[pkg+" "+value.Type().Elem().Name()+"."+kind.Name] = func(ctx context.Context, tx pgx.Tx) error {
			args := []reflect.Value{reflect.ValueOf(ctx)}
			for i := 1; i < method.Type().NumIn(); i++ {
				if in := method.Type().In(i); in == txType {
					args = append(args, reflect.ValueOf(tx))
				} else {
					args = append(args, reflect.Zero(in))
				}
			}
			call := method.Call
			if method.Type().IsVariadic() {
				call = method.CallSlice
			}
			results := call(args)
			if len(results) == 0 || !method.Type().Out(len(results)-1).Implements(errorType) {
				return nil
			}
			err, _ := results[len(results)-1].Interface().(error)
			return err
		}
	}
	return calls
}

// Every function of the daemon that reads tree state across the project in the transaction a scope
// governs refuses to under a tree scope: a fact that holds some trees' keys must not decide on
// state of trees it does not hold, so such a read answers treelock.ErrNeedsExclusive before it is
// sent, and the runner runs the fact again exclusive. The test calls every exported method of
// record's Postgres, store's Store and store's PodRecords that takes a context, and the functions
// argumentCalls names, on a store whose statements a sqlcheck.Tracer classes. Each runs three
// times, each in a transaction of the test's own that stands for the runner's: under Exclusive(),
// where the trace shows whether it reads tree state across the project in that transaction; under
// ForTrees("A"), where it must send no such read where treelock.ProjectRead refuses and, where it
// sent one under Exclusive(), answer ErrNeedsExclusive; and with nothing taken, where it must not
// answer ErrNeedsExclusive. A read in a transaction the function opens for itself takes no scope,
// so the fence does not govern it (sqlcheck.Read.Taken).
//
// A silent call fails: a call that sends no statement under Exclusive() is one whose reads the test
// cannot see, a function that returns before its SQL when its arguments are zero among them. Such
// a call fails unless argumentCalls gives it arguments that reach its SQL, or a silent table names
// it by what it does instead: silentRefusals, which answer an error first, and silentEmpty, which
// answer nil for an empty input. A call a silent table names fails when it sends a statement or
// does the other thing, and a silent call that answers ErrNeedsExclusive under ForTrees("A") holds
// the guard over a read the test cannot see, so it fails until argumentCalls reaches that read. The
// other control is that the trace sees each read the plan names (listedFencedReads) read tree
// state across the project under Exclusive().
func TestEveryProjectReadOfTreeStateRefusesUnderATreeScope(t *testing.T) {
	t.Parallel()
	const lanes = 4
	var reads [lanes]map[string]bool
	var scoped [lanes]int
	t.Run("calls", func(t *testing.T) {
		for lane := range lanes {
			t.Run(fmt.Sprintf("lane_%d", lane+1), func(t *testing.T) {
				t.Parallel()
				st, trace, calls := fenceReadCalls(t)
				seedApprovalWithdrawalFence(t, st)
				names := slices.Sorted(maps.Keys(calls))
				reading := map[string]bool{}
				for i := lane; i < len(names); i += lanes {
					name := names[i]
					reading[name] = checkFenceRead(t, st, trace, name, calls[name])
				}
				reads[lane] = reading
				scoped[lane] = trace.Scoped()
			})
		}
	})
	t.Run("approval withdrawal reads only gates in its own tree", func(t *testing.T) {
		st, trace, calls := fenceReadCalls(t)
		seedApprovalWithdrawalFence(t, st)
		trees := treelock.ForTrees("A")
		_, err := readUnder(st, trace, &trees, func(ctx context.Context, tx pgx.Tx) error {
			if err := calls[approvalWithdrawalRead](ctx, tx); err != nil {
				return err
			}
			records := NewStore()
			for _, tc := range []struct {
				version   int
				withdrawn bool
			}{{1, true}, {2, false}} {
				withdrawn, err := records.KeptApprovalWithdrawn(ctx, tx, KeptApproval{Artifact: fenceApprovalArtifact, Approved: tc.version})
				if err != nil {
					return err
				}
				if withdrawn != tc.withdrawn {
					return fmt.Errorf("version %d withdrawn = %t, want %t", tc.version, withdrawn, tc.withdrawn)
				}
			}
			return nil
		})
		if err != nil {
			t.Errorf("an approval withdrawal under ForTrees(A): %v", err)
		}
	})
	reading := map[string]bool{}
	for _, results := range reads {
		for name, fenced := range results {
			if _, seen := reading[name]; seen {
				t.Errorf("the sweep called %s in more than one lane", name)
			}
			reading[name] = fenced
		}
	}
	count := len(reading)
	if count < 400 {
		t.Fatalf("the test called %d functions, fewer than the 400 record's Postgres and store's Store hold: it cannot see the reads", count)
	}
	for _, name := range listedFencedReads {
		if !reading[name] {
			t.Errorf("the trace saw %s read no tree state across the project under Exclusive(), and the plan names it as such a read: the check cannot see it", name)
		}
	}
	fenced := 0
	for _, read := range reading {
		if read {
			fenced++
		}
	}
	statements := 0
	for _, count := range scoped {
		statements += count
	}
	if statements == 0 {
		t.Fatal("the SQL tracer saw no statements under a tree scope")
	}
	t.Logf("the SQL tracer saw %d statements under a tree scope", statements)
	t.Logf("called %d functions; %d of them read tree state across the project", count, fenced)
}

func fenceReadCalls(t *testing.T) (*store.Store, *sqlcheck.Tracer, map[string]readCall) {
	t.Helper()
	trace := &sqlcheck.Tracer{All: true}
	st := fenceStore(t, trace)
	pods, err := st.PodRecordsOf(testpg.Project)
	if err != nil {
		t.Fatal(err)
	}
	records := NewStore()
	calls := argumentCalls(records, st, pods)
	for _, receiver := range []struct {
		pkg   string
		value any
	}{{"record", records}, {"store", st}, {"store", pods}} {
		for name, call := range methodCalls(receiver.pkg, receiver.value) {
			if _, ok := calls[name]; !ok {
				calls[name] = call
			}
		}
	}
	delete(calls, "store Store.BuildClaimIndexes")
	return st, trace, calls
}

func seedApprovalWithdrawalFence(t *testing.T, st *store.Store) {
	t.Helper()
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			($1, 'A', $2, 'issue with the approval request', 'implementing', 1, 'in_progress', 'A', 1),
			('FENCE-2', 'B', $2, 'issue with a gate on the document', 'implementing', 1, 'in_progress', 'B', 1)`,
			fenceApprovalIssue, testpg.Project)
		must(t, err)
		records := NewStore()
		must(t, records.PutGate(t.Context(), tx, DesignGate{
			Issue: fenceApprovalIssue, Step: DesignStepSpec, ArtifactID: fenceApprovalArtifact, LatestVersion: 3, ApprovedVersion: new(1),
			ApprovedMark: EventMark{Seq: 1, At: fenceApprovalAt},
		}))
		must(t, records.PutGate(t.Context(), tx, DesignGate{
			Issue: "FENCE-2", Step: DesignStepSpec, ArtifactID: fenceApprovalArtifact, LatestVersion: 3, ApprovedVersion: new(2),
			ApprovedMark: EventMark{Seq: 1, At: fenceApprovalAt},
		}))
	})
}

// fenceStore opens a store on a clone of the record test's database, whose statements tracer sees.
func fenceStore(t *testing.T, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	dsn, err := url.Parse(testpg.Clone(t, "legion_record_test"))
	if err != nil {
		t.Fatal(err)
	}
	dsn.RawQuery = strings.TrimPrefix(dsn.RawQuery+"&lock_timeout=100ms", "&")
	st, err := store.OpenGated(context.Background(), dsn.String(), pg.Gate{}, tracer)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	t.Cleanup(st.Close)
	testpg.ForProject(st.Pool())
	return st
}

// sentStatement is one statement that a traced store sent: its SQL, the backend that ran it, and whether its context
// held a scope of the tree lock, as the context of a fact's transaction does.
type sentStatement struct {
	sql   string
	pid   uint32
	taken bool
}

// statementLog keeps every statement that a store sends, where the read fence's tracer keeps only the reads of tree
// state across the project. It passes each statement on to a read fence tracer, whose count readUnder reads. That
// tracer sees this file as the sender of each statement, so it classes none of them.
type statementLog struct {
	*sqlcheck.Tracer
	mu   sync.Mutex
	sent []sentStatement
}

func (l *statementLog) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	held := treelock.HeldOf(ctx)
	l.mu.Lock()
	l.sent = append(l.sent, sentStatement{sql: data.SQL, pid: conn.PgConn().PID(), taken: held != nil && held.Taken()})
	l.mu.Unlock()
	return l.Tracer.TraceQueryStart(ctx, conn, data)
}

func (l *statementLog) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sent)
}

// actorOwnerStatements returns the statements sent since mark that name actor_owners.
func (l *statementLog) actorOwnerStatements(mark int) []sentStatement {
	l.mu.Lock()
	defer l.mu.Unlock()
	var named []sentStatement
	for _, sent := range l.sent[mark:] {
		if strings.Contains(sent.sql, "actor_owners") {
			named = append(named, sent)
		}
	}
	return named
}

type actorStep struct {
	name string
	call func(ctx context.Context, st *store.Store) error
}

// actorSteps calls each actor owner method once, in an order in which each call reaches the path that writes or reads
// a record: fenceSeed records the issue B-1 of TEST, and the steps before each call write the record it needs.
func actorSteps() []actorStep {
	issue := store.ActorOwner{Atespace: "legion-test", Name: "b-1-aaaaaaaa", Project: testpg.Project, Kind: store.ActorOwnerIssue, Key: "B-1",
		ActorOwnerState: store.ActorOwnerState{Template: "legion-actor", IntendedState: store.ActorRunning}}
	controller := issue
	controller.Name, controller.Kind, controller.Key = "controller-aaaaaaaa", store.ActorOwnerController, testpg.Project
	reached := func(ok bool, err error, what string) error {
		if err == nil && !ok {
			return errors.New(what)
		}
		return err
	}
	return []actorStep{
		{"store Store.ReserveActorOwner", func(ctx context.Context, st *store.Store) error {
			_, inserted, err := st.ReserveActorOwner(ctx, issue)
			return reached(inserted, err, "the reservation wrote no record")
		}},
		{"store Store.BindActorUID", func(ctx context.Context, st *store.Store) error {
			bound, err := st.BindActorUID(ctx, testpg.Project, issue.Atespace, issue.Name, "uid-1")
			return reached(bound.UID == "uid-1", err, "the bind wrote no UID")
		}},
		{"store Store.ActorOwnerByUID", func(ctx context.Context, st *store.Store) error {
			_, found, err := st.ActorOwnerByUID(ctx, testpg.Project, "uid-1")
			return reached(found, err, "the read found no record")
		}},
		{"store Store.LiveActorOwner", func(ctx context.Context, st *store.Store) error {
			_, found, err := st.LiveActorOwner(ctx, testpg.Project, store.ActorOwnerIssue, issue.Key)
			return reached(found, err, "the read found no record")
		}},
		{"store Store.ActorOwners", func(ctx context.Context, st *store.Store) error {
			owners, err := st.ActorOwners(ctx, testpg.Project)
			return reached(len(owners) == 1, err, "the read found no record")
		}},
		{"store Store.ChangeActorOwner", func(ctx context.Context, st *store.Store) error {
			changed, err := st.ChangeActorOwner(ctx, testpg.Project, "uid-1", 2, func(state store.ActorOwnerState) (store.ActorOwnerState, error) {
				state.IntendedState, state.DeleteReason = store.ActorDeleted, store.ActorDeleteCleanup
				return state, nil
			})
			return reached(changed.Revision == 3, err, "the change wrote no record")
		}},
		{"store Store.MarkActorDeleted", func(ctx context.Context, st *store.Store) error {
			closed, err := st.MarkActorDeleted(ctx, testpg.Project, "uid-1")
			return reached(closed.DeletedAt != nil, err, "the close wrote no deletion time")
		}},
		{"store Store.ReserveActorOwner of the controller", func(ctx context.Context, st *store.Store) error {
			_, inserted, err := st.ReserveActorOwner(ctx, controller)
			return reached(inserted, err, "the reservation wrote no record")
		}},
		{"store Store.CloseUnboundActorOwner", func(ctx context.Context, st *store.Store) error {
			closed, err := st.CloseUnboundActorOwner(ctx, testpg.Project, controller.Atespace, controller.Name)
			return reached(closed.DeletedAt != nil, err, "the close wrote no deletion time")
		}},
	}
}

// inFact runs call in a fact under scope, as the daemon runs one: in a transaction that takes scope first, and again
// under the exclusive barrier where the write fence refuses a write. It returns the backend of each attempt.
func inFact(st *store.Store, scope treelock.Scope, what string, call func(ctx context.Context) error) ([]uint32, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var pids []uint32
	err := store.TransactScoped(ctx, st.Pool(), what, scope, func(ctx context.Context, tx pgx.Tx) error {
		var pid int64
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			return err
		}
		pids = append(pids, uint32(pid))
		return call(ctx)
	})
	return pids, err
}

func seedFence(t *testing.T, st *store.Store) {
	t.Helper()
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(t.Context(), fenceSeed)
		must(t, err)
	})
}

// The sweep of TestEveryProjectReadOfTreeStateRefusesUnderATreeScope calls each actor owner method with a transaction
// that the method cannot join, and on a database with no actor record. This test runs each method where the daemon runs
// it, in a fact that holds the tree A, with records that reach each method's path. The read fence's tracer sees no
// read of tree state across the project that the fact's scope refuses. And each statement that names actor_owners runs
// in the fact's transaction: under the fact's scope, on the backend of one of the fact's attempts. Each check has a
// control that it can fail: the tracer classes a read that the plan names, and the sweep's route fails the second.
func TestEachActorOwnerMethodRunsInTheFactsTransaction(t *testing.T) {
	t.Parallel()
	trees, exclusive := treelock.ForTrees("A"), treelock.Exclusive()
	t.Run("no read of tree state across the project", func(t *testing.T) {
		t.Parallel()
		st, trace, calls := fenceReadCalls(t)
		seedFence(t, st)
		mark := trace.Mark()
		if _, err := readUnder(st, trace, &exclusive, calls["record Postgres.LiveIssues"]); err != nil {
			t.Fatalf("record Postgres.LiveIssues under Exclusive(): %v", err)
		}
		if !slices.ContainsFunc(trace.Since(mark), func(read sqlcheck.Read) bool { return read.Taken && read.Err == nil }) {
			t.Fatal("the tracer classed no statement of record Postgres.LiveIssues under Exclusive() as a read of tree state across the project, and the plan names it as one: it cannot see such a read")
		}
		for _, step := range actorSteps() {
			mark := trace.Mark()
			if _, err := inFact(st, trees, step.name, func(ctx context.Context) error { return step.call(ctx, st) }); err != nil {
				t.Errorf("%s in a fact that holds the tree A: %v", step.name, err)
				continue
			}
			for _, read := range trace.Since(mark) {
				if read.Refused || read.Err != nil {
					t.Errorf("%s in a fact that holds the tree A sent a read of tree state across the project, or one the trace cannot class: %s", step.name, read)
				}
			}
		}
	})
	t.Run("each statement in the fact's transaction", func(t *testing.T) {
		t.Parallel()
		log := &statementLog{Tracer: &sqlcheck.Tracer{}}
		st := fenceStore(t, log)
		seedFence(t, st)
		inTheFact := func(sent sentStatement, pids []uint32) bool { return sent.taken && slices.Contains(pids, sent.pid) }
		for _, step := range actorSteps() {
			mark := log.mark()
			pids, err := inFact(st, trees, step.name, func(ctx context.Context) error { return step.call(ctx, st) })
			if err != nil {
				t.Errorf("%s in a fact that holds the tree A: %v", step.name, err)
				continue
			}
			named := log.actorOwnerStatements(mark)
			if len(named) == 0 {
				t.Errorf("%s in a fact sent no statement that names actor_owners: the test cannot see where its statements run", step.name)
			}
			for _, sent := range named {
				if !inTheFact(sent, pids) {
					t.Errorf("%s sent %q on the backend %d, with a scope taken: %t; want it in the fact's transaction, under its scope, on the backend of one of its attempts %v",
						step.name, sent.sql, sent.pid, sent.taken, pids)
				}
			}
		}
		// The control is the sweep's route: the sweep takes its scope on a transaction of its own and gives it to the
		// method, which cannot join it and opens another. There, each statement of the method fails the check above.
		var sweep int64
		mark := log.mark()
		if _, err := readUnder(st, log.Tracer, &trees, func(ctx context.Context, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&sweep); err != nil {
				return err
			}
			_, _, err := st.ActorOwnerByUID(ctx, testpg.Project, "uid-1")
			return err
		}); err != nil {
			t.Fatalf("store Store.ActorOwnerByUID by the sweep's route: %v", err)
		}
		named := log.actorOwnerStatements(mark)
		if len(named) == 0 || slices.ContainsFunc(named, func(sent sentStatement) bool { return inTheFact(sent, []uint32{uint32(sweep)}) }) {
			t.Errorf("store Store.ActorOwnerByUID by the sweep's route sent %+v; want each statement outside the sweep's transaction (backend %d), which the check above refuses",
				named, sweep)
		}
	})
}

func checkFenceRead(t *testing.T, st *store.Store, trace *sqlcheck.Tracer, name string, call readCall) bool {
	t.Helper()
	trees, exclusive := treelock.ForTrees("A"), treelock.Exclusive()
	run := readUnder
	prepared := name == bindPreparedRead || name == restorePreparedRead || name == exitPreparedRead
	if prepared {
		run = readWithPreparedTasks
	}
	mark := trace.Mark()
	sent, err := run(st, trace, &exclusive, call)
	if errors.Is(err, treelock.ErrNeedsExclusive) || (prepared && err != nil) {
		t.Errorf("%s under Exclusive(): %v, want successful custody check or no fence refusal", name, err)
	}
	refuses, empty := slices.Contains(silentRefusals, name), slices.Contains(silentEmpty, name)
	switch {
	case (refuses || empty) && sent != 0:
		t.Errorf("%s sent %d statements under Exclusive(), and the silent tables say it sends none: remove its row", name, sent)
	case refuses && err == nil:
		t.Errorf("%s sent no statement and answered no error under Exclusive(): it belongs in silentEmpty, not silentRefusals", name)
	case empty && err != nil:
		t.Errorf("%s sent no statement and answered %v under Exclusive(): it belongs in silentRefusals, not silentEmpty", name, err)
	case !refuses && !empty && sent == 0:
		t.Errorf("%s sent no statement under Exclusive() (%v), so the test cannot see whether it reads tree state across the project: "+
			"give it arguments that reach its SQL in argumentCalls, or name it in silentRefusals or silentEmpty", name, err)
	}
	var fenced bool
	for _, read := range trace.Since(mark) {
		if !read.Taken {
			continue
		}
		if read.Err != nil {
			t.Errorf("%s under Exclusive() sent a statement the trace cannot class: %s", name, read)
			continue
		}
		fenced = true
	}
	mark = trace.Mark()
	_, err = run(st, trace, &trees, call)
	for _, read := range trace.Since(mark) {
		if read.Refused {
			t.Errorf("%s under ForTrees(A) sent a read of tree state across the project, or one the trace cannot class: %s. "+
				"Its first statement must be `if err := treelock.ProjectRead(ctx); err != nil { return …, err }`", name, read)
		}
	}
	if fenced && !errors.Is(err, treelock.ErrNeedsExclusive) {
		t.Errorf("%s reads tree state across the project, and under ForTrees(A) answers %v, want %v", name, err, treelock.ErrNeedsExclusive)
	}
	if prepared && !fenced && err != nil {
		t.Errorf("%s under ForTrees(A): %v, want a successful custody check", name, err)
	}
	if sent == 0 && errors.Is(err, treelock.ErrNeedsExclusive) {
		t.Errorf("%s holds the read fence's guard (it answers %v under ForTrees(A)) and sent no statement under Exclusive(), so the test "+
			"cannot see the read it guards: give it arguments that reach its SQL in argumentCalls", name, err)
	}
	if _, err := run(st, trace, nil, call); errors.Is(err, treelock.ErrNeedsExclusive) || (prepared && err != nil) {
		t.Errorf("%s with nothing taken: %v, want successful custody check or no fence refusal", name, err)
	}
	return fenced
}

func TestSparedThroughLingerKeepsHistoricalRootAndGenerationAndRefusesTreeScopes(t *testing.T) {
	t.Parallel()
	st, trace, _ := fenceReadCalls(t)
	records := NewStore()
	root := Issue{Key: "A", Generation: 1}
	next := Issue{Key: "A", Generation: 2}
	other := Issue{Key: "B", Generation: 1}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(t.Context(), fenceSeed+`; update issues set tree = 'A' where key = 'B-1'`)
		must(t, err)
		must(t, SpareThroughLinger(t.Context(), tx, root, []string{"A-1", "B-1"}))
		must(t, SpareThroughLinger(t.Context(), tx, next, []string{"B-1"}))
		must(t, SpareThroughLinger(t.Context(), tx, other, []string{"B-1"}))
		_, err = tx.Exec(t.Context(), `update issues set tree = 'B' where key = 'B-1'`)
		must(t, err)
	})
	exclusive := treelock.Exclusive()
	for _, tc := range []struct {
		name string
		root Issue
		want map[string]bool
	}{
		{"historical members", root, map[string]bool{"A-1": true, "B-1": true}},
		{"next generation", next, map[string]bool{"B-1": true}},
		{"other root", other, map[string]bool{"B-1": true}},
		{"no matching generation", Issue{Key: "A", Generation: 3}, map[string]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]bool
			sent, err := readUnder(st, trace, &exclusive, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = records.SparedThroughLinger(ctx, tx, tc.root)
				return err
			})
			if sent != 1 || err != nil || !maps.Equal(got, tc.want) {
				t.Fatalf("spared members of %s at generation %d: %d statements, got %v, err=%v; want one statement and %v",
					tc.root.Key, tc.root.Generation, sent, got, err, tc.want)
			}
			err = store.TransactWith(t.Context(), st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				before := trace.Sent()
				got, err := records.SparedThroughLinger(ctx, tx, tc.root)
				if sent := trace.Sent() - before; sent != 1 || err != nil || !maps.Equal(got, tc.want) {
					t.Fatalf("read-only spared members of %s at generation %d without a held scope: %d statements, got %v, err=%v; want one statement and %v",
						tc.root.Key, tc.root.Generation, sent, got, err, tc.want)
				}
				return err
			})
			must(t, err)
		})
	}
	for _, tree := range []string{"A", "B"} {
		t.Run("refuse tree "+tree, func(t *testing.T) {
			scope := treelock.ForTrees(tree)
			var got map[string]bool
			sent, err := readUnder(st, trace, &scope, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = records.SparedThroughLinger(ctx, tx, root)
				return err
			})
			if sent != 0 || !errors.Is(err, treelock.ErrNeedsExclusive) || got != nil {
				t.Fatalf("spared members under ForTrees(%s): %d statements, got %v, err=%v; want ErrNeedsExclusive and no result before SQL", tree, sent, got, err)
			}
		})
	}
}

func TestStopClaimUsesTheRecipientsTreeAndRefusesInvalidSourceSequencesBeforeSQL(t *testing.T) {
	t.Parallel()
	st, trace, _ := fenceReadCalls(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(t.Context(), fenceSeed)
		must(t, err)
	})
	claim := func(seq int64, claimed *bool) readCall {
		return func(ctx context.Context, tx pgx.Tx) error {
			var err error
			*claimed, err = records.ClaimStopSeen(ctx, tx, "A-1", "OTHER-1", seq, time.Now())
			return err
		}
	}
	exclusive := treelock.Exclusive()
	for _, seq := range []int64{0, -1} {
		var claimed bool
		sent, err := readUnder(st, trace, &exclusive, claim(seq, &claimed))
		if sent != 0 || err == nil || claimed {
			t.Fatalf("claim at %d: %d statements, claimed=%t, err=%v; want a refusal before SQL", seq, sent, claimed, err)
		}
	}
	for _, scope := range []treelock.Scope{exclusive, treelock.ForTrees("A")} {
		var claimed bool
		sent, err := readUnder(st, trace, &scope, claim(1, &claimed))
		if sent != 1 || err != nil || !claimed {
			t.Fatalf("positive claim under %v: %d statements, claimed=%t, err=%v; want one successful SQL statement", scope, sent, claimed, err)
		}
	}
	other := treelock.ForTrees("B")
	var claimed bool
	sent, err := readUnder(st, trace, &other, claim(1, &claimed))
	if why := fenceVerdict(err, false); why != "" || sent != 1 || claimed {
		t.Fatalf("claim outside its recipient's tree: %d statements, claimed=%t, err=%v; want the table's fence refusal: %s", sent, claimed, err, why)
	}
	t.Log("positive sequence: one statement under Exclusive and its recipient's tree; another tree refused it. Zero and negative sequences sent no SQL.")
}

func TestPublicationReadsCrossTreesOnlyUnderTheBarrierOrItsException(t *testing.T) {
	t.Parallel()
	st, trace, calls := fenceReadCalls(t)
	exclusive, trees := treelock.Exclusive(), treelock.ForTrees("A")
	for _, test := range []struct {
		name     string
		withheld int
	}{
		{"record Postgres.SelectedClaimWork", 2},
		{"record Postgres.SelectedClaimIssues", 1},
		{"record Postgres.SelectedClaimRecordedIssues", 1},
		{"store Store.ShownIssuesTx", 1},
		{"record Postgres.ScheduleSelectedClaimRefresh", 2},
	} {
		read := calls[test.name]
		sent, err := readUnder(st, trace, &exclusive, read)
		if err != nil {
			t.Errorf("%s under Exclusive(): %v", test.name, err)
			continue
		}
		refused, err := readUnder(st, trace, &trees, read)
		if !errors.Is(err, treelock.ErrNeedsExclusive) || refused != sent-test.withheld {
			t.Errorf("%s under ForTrees(A) sent %d statements and answered %v, want %d and %v",
				test.name, refused, err, sent-test.withheld, treelock.ErrNeedsExclusive)
		}
		allowed, err := readUnder(st, trace, &trees, func(ctx context.Context, tx pgx.Tx) error {
			return read(treelock.AllowProjectRead(ctx, "publish each owning lane without deciding tree state"), tx)
		})
		if err != nil || allowed != sent {
			t.Errorf("%s under ForTrees(A) with the publication's exception sent %d statements and answered %v, want %d and no error",
				test.name, allowed, err, sent)
		}
	}
}

func TestSelectedClaimWorkReadsSettingsBeforeItsConditionalTableQueries(t *testing.T) {
	t.Parallel()
	st, trace, _ := fenceReadCalls(t)
	records := NewStore()
	exclusive, trees := treelock.Exclusive(), treelock.ForTrees("A")
	at := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name, seed string
		want       SelectedClaimWork
		sent       int
		withheld   int
	}{
		{"clean", "", SelectedClaimWork{}, 1, 0},
		{"settings only", `select set_config('legion.selected_claims_boot', 'boot-run', true),
			set_config('legion.selected_claims_disable', 'on', true),
			set_config('legion.selected_claims_at', '2026-12-29T00:00:00Z', true)`,
			SelectedClaimWork{BootRun: "boot-run", Disable: true, At: at}, 2, 0},
		{"pending only", outboxRow("state_boot", "PENDING"),
			SelectedClaimWork{Projects: []string{"PENDING"}, PendingProjects: []string{"PENDING"}}, 3, 1},
		{"dirty only", selectedClaimSeed,
			SelectedClaimWork{Dirty: true, Tokens: []string{"test"}, Projects: []string{"PEER", "TEST"}}, 3, 1},
		{"dirty and pending", selectedClaimSeed + ";\n" + outboxRow("state_admission", "PENDING"),
			SelectedClaimWork{Dirty: true, Tokens: []string{"test"}, Projects: []string{"PEER", "TEST", "PENDING"}, PendingProjects: []string{"PENDING"}}, 4, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			read := selectedClaimWorkCall(records, test.seed, test.want)
			sent, err := readUnder(st, trace, &exclusive, read)
			if err != nil || sent != test.sent {
				t.Fatalf("under Exclusive(): sent %d statements, error %v; want %d and no error", sent, err, test.sent)
			}
			mark := trace.Mark()
			sent, err = readUnder(st, trace, &trees, read)
			if test.withheld == 0 {
				if err != nil {
					t.Errorf("settings-only work under ForTrees(A): %v", err)
				}
			} else if !errors.Is(err, treelock.ErrNeedsExclusive) {
				t.Errorf("table work under ForTrees(A) = %v, want %v", err, treelock.ErrNeedsExclusive)
			}
			if want := test.sent - test.withheld; sent != want {
				t.Errorf("under ForTrees(A): sent %d statements, want %d", sent, want)
			}
			for _, read := range trace.Since(mark) {
				if read.Refused {
					t.Errorf("under ForTrees(A): sent a project-wide table read before refusing: %s", read)
				}
			}
			sent, err = readUnder(st, trace, &trees, func(ctx context.Context, tx pgx.Tx) error {
				return read(treelock.AllowProjectRead(ctx, "publish each owning lane without deciding tree state"), tx)
			})
			if err != nil || sent != test.sent {
				t.Errorf("under the publication exception: sent %d statements, error %v; want %d and no error", sent, err, test.sent)
			}
		})
	}
}

func TestSelectedClaimRefreshGuardsItsEligibilityReadEvenWhenNothingQualifies(t *testing.T) {
	t.Parallel()
	st, trace, _ := fenceReadCalls(t)
	exclusive, trees := treelock.Exclusive(), treelock.ForTrees("A")
	for _, seed := range []string{"", selectedClaimSeed} {
		read := func(ctx context.Context, tx pgx.Tx) error {
			if seed != "" {
				if _, err := tx.Exec(ctx, seed); err != nil {
					return err
				}
			}
			got, err := NewStore().ScheduleSelectedClaimRefresh(ctx, tx, "TEST", []string{"A"}, time.Now())
			if err == nil && len(got) != 0 {
				return fmt.Errorf("ineligible roots scheduled %v, want none", got)
			}
			return err
		}
		want := 1
		if seed != "" {
			want++
		}
		if sent, err := readUnder(st, trace, &exclusive, read); err != nil || sent != want {
			t.Errorf("eligibility under Exclusive(): sent %d statements, error %v; want %d and no error", sent, err, want)
		}
		mark := trace.Mark()
		if sent, err := readUnder(st, trace, &trees, read); !errors.Is(err, treelock.ErrNeedsExclusive) || sent != want-1 {
			t.Errorf("eligibility under ForTrees(A): sent %d statements, error %v; want %d and %v",
				sent, err, want-1, treelock.ErrNeedsExclusive)
		}
		for _, read := range trace.Since(mark) {
			if read.Refused {
				t.Errorf("eligibility sent a project-wide read before refusing: %s", read)
			}
		}
		if sent, err := readUnder(st, trace, &trees, func(ctx context.Context, tx pgx.Tx) error {
			return read(treelock.AllowProjectRead(ctx, "publish each owning lane without deciding tree state"), tx)
		}); err != nil || sent != want {
			t.Errorf("eligibility under the publication exception: sent %d statements, error %v; want %d and no error", sent, err, want)
		}
	}
}

func readWithPreparedTasks(st *store.Store, trace *sqlcheck.Tracer, scope *treelock.Scope, read readCall) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), readBound)
	defer cancel()
	rollback := errors.New("roll back the prepared task fixture")
	var sent int
	var result error
	err := store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, 'A', 'TEST', 'prepared task', 'implementing', 1, 'in_progress', 'A', 1)`, preparedFenceIssue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'test', 'A', $2, 'implementer', 1, '', '', 'queued', 0, 0, 0, 0)`,
			preparedFenceLocator.Claim, preparedFenceIssue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue, team_run) values ($1, $2::uuid)`, preparedFenceIssue, preparedFenceRun); err != nil {
			return err
		}
		for number := uint64(1); number <= 3; number++ {
			launch := preparedFenceLaunch(number)
			if _, err := tx.Exec(ctx, `insert into task_agent_launches
				(issue, task_key, attempt, launch, binding_id, claim_token, team_run, session, process_generation, prepared_pod)
				values ($1, $2, $3::uuid, $4, $5::uuid, $6, $7::uuid, $8, $9, $10::jsonb)`,
				launch.Issue, launch.Task, launch.Attempt, launch.Launch, launch.BindingID, launch.Claim, launch.TeamRun,
				launch.Session, launch.ProcessGeneration, launch.PreparedPod); err != nil {
				return err
			}
		}
		treelock.HeldOf(ctx).MarkRunner()
		if scope != nil {
			if err := treelock.Take(ctx, tx, *scope); err != nil {
				return err
			}
		}
		before := trace.Sent()
		result = read(ctx, tx)
		sent = trace.Sent() - before
		return rollback
	})
	if !errors.Is(err, rollback) {
		return sent, err
	}
	return sent, result
}

func readUnder(st *store.Store, trace *sqlcheck.Tracer, scope *treelock.Scope, read readCall) (sent int, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), readBound)
	defer cancel()
	tx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	scoped := treelock.WithHeld(ctx, testpg.Project, pgx.ReadCommitted)
	defer treelock.HeldOf(scoped).End()
	treelock.HeldOf(scoped).MarkRunner()
	if scope != nil {
		if err := treelock.Take(scoped, tx, *scope); err != nil {
			return 0, fmt.Errorf("take: %w", err)
		}
	}
	before := trace.Sent()
	defer func() {
		sent = trace.Sent() - before
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("panicked: %v", recovered)
		}
	}()
	return 0, read(scoped, tx)
}

const readBound = 3 * time.Second

package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A leave drops the read of its issue's checks that waits to run where nothing will read it, and
// keeps it where something will. No judge reads the close of an issue at done (checksJudged), so
// with no open production check the read goes in the leave's own transaction. The next look of an
// open production check reads the newest stored read whether or not the issue is in the workflow
// (lookChecks), so with one open the read stays for that look.
func TestALeaveDropsTheReadOfItsChecksThatNothingReads(t *testing.T) {
	t.Parallel()
	t.Run("no production check reads it", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		mergedRoot(t, rig)
		if got := rig.rows(waitRoot, string(record.OutboxKindCloseRead)); got != 1 {
			t.Fatalf("close_read rows before the leave = %d, want the one the merge queued", got)
		}

		rootToBacklog(rig)

		rig.stands(waitRoot, phase.Done, "backlog")
		if got := rig.rows(waitRoot, string(record.OutboxKindCloseRead)); got != 0 {
			t.Fatalf("close_read rows after the leave = %d, want none: no judge and no open check reads the checks of %s", got, waitRoot)
		}
	})
	t.Run("an open production check reads it", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		root := rig.issue(waitRoot)
		factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
			return rig.engine.openCheck(ctx, tx, root, record.Merge{Repo: waitRepo, Number: waitRootNumber, SHA: waitRootMerge}, false)
		})
		if checks, reads := openCheckCount(rig, waitRoot), rig.rows(waitRoot, string(record.OutboxKindCloseRead)); checks != 1 || reads != 1 {
			t.Fatalf("before the leave %s holds %d open production checks and %d close_read rows, want one of each", waitRoot, checks, reads)
		}

		rootToBacklog(rig)

		if got := openCheckCount(rig, waitRoot); got != 1 {
			t.Fatalf("open production checks of %s after the leave = %d, want the check of its run, which the leave keeps", waitRoot, got)
		}
		if got := rig.rows(waitRoot, string(record.OutboxKindCloseRead)); got != 1 {
			t.Fatalf("close_read rows after the leave = %d, want the one the open check's next look reads", got)
		}
	})
}

// A leave deletes, of an issue's rows that wait to run, only the rows its decisions drop: a root's
// move to the backlog keeps each row of a kind leaveDecisions keeps, and each row of every other
// kind is gone once the move commits. The decisions name every kind of every lane whose rows an
// issue keys, so a kind a lane adds fails this test until it is decided.
func TestALeaveKeepsEveryRowItsTableKeeps(t *testing.T) {
	t.Parallel()
	kinds := issueKeyedKinds()
	if decided := slices.Sorted(maps.Keys(leaveDecisions)); !slices.Equal(decided, kinds) {
		t.Fatalf("the kinds leaveDecisions decides = %v, want the kinds of the lanes whose rows an issue keys = %v", decided, kinds)
	}
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	payloads := waitingPayloads(t, rig.now)
	if seeded := slices.Sorted(maps.Keys(payloads)); !slices.Equal(seeded, kinds) {
		t.Fatalf("the kinds the test queues a row of = %v, want every kind leaveDecisions decides = %v", seeded, kinds)
	}
	var gates map[record.DesignStep]record.DesignGate
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		gates, err = record.NewStore().GatesOf(t.Context(), tx, waitRoot)
		return err
	})
	for step, gate := range gates {
		if gate.PendingOnBasis() {
			t.Fatalf("the %s gate of %s waits on an ancestor's approval request: %+v, want no step of it waiting on one", step, waitRoot, gate)
		}
	}
	ids := seedWaitingRows(rig, payloads, rig.now.Add(24*time.Hour))

	rootToBacklog(rig)

	rig.stands(waitRoot, phase.Done, "backlog")
	standing := standingIDs(rig, slices.Collect(maps.Values(ids)))
	if !standing[ids[record.OutboxKindGatewayClass]] {
		t.Error("the waiting gateway-class row is gone after the issue left; want it kept")
	}
	for _, kind := range kinds {
		decision := leaveDecisions[kind]
		if got, want := standing[ids[kind]], decision == keptByLeave; got != want {
			t.Errorf("the waiting %s row %d stands after the leave: %t, want %t, since it is %s", kind, ids[kind], got, want, decision)
		}
	}
}

// A leave drops the reads of its issue's checks, and of an ancestor's approval request, that wait
// to run where nothing reads them (dropUnreadRows), and only those: a row a run has claimed does
// not wait, past its lease too (record.Store.OutboxWaiting), since its call may be on the wire and
// its run settles it, asking the same question: the close read after its failed read
// (ChecksReadUsed), the seed before its read (PendingBasisSeedWaits). So the leave drops the
// unclaimed row of each kind and leaves the claimed row of each to its run.
func TestALeaveLeavesARowARunHoldsPastItsLeaseToThatRun(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	payloads := waitingPayloads(t, rig.now)
	kinds := []record.OutboxKind{record.OutboxKindCloseRead, record.OutboxKindPendingBasisSeed}
	chosen := make(map[record.OutboxKind]record.OutboxPayload, len(kinds))
	for _, kind := range kinds {
		chosen[kind] = payloads[kind]
	}
	claimed := seedWaitingRows(rig, chosen, rig.now.Add(24*time.Hour))
	unclaimed := seedWaitingRows(rig, chosen, rig.now.Add(24*time.Hour))
	for _, kind := range kinds {
		if _, err := rig.pool.Exec(t.Context(), `update outbox set lease_token = 'a-run', lease_until = now() - interval '1 second' where id = $1`,
			claimed[kind]); err != nil {
			t.Fatalf("claim the %s row %d past its lease: %v", kind, claimed[kind], err)
		}
	}

	rootToBacklog(rig)

	rig.stands(waitRoot, phase.Done, "backlog")
	standing := standingIDs(rig, append(slices.Collect(maps.Values(claimed)), slices.Collect(maps.Values(unclaimed))...))
	for _, kind := range kinds {
		if !standing[claimed[kind]] {
			t.Errorf("the %s row %d a run holds past its lease is gone after the leave, want it standing: its run settles it", kind, claimed[kind])
		}
		if standing[unclaimed[kind]] {
			t.Errorf("the waiting %s row %d stands after the leave, want it dropped: nothing reads it", kind, unclaimed[kind])
		}
	}
}

// leaveDecision is what a leave does to a row of its issue that waits to run.
type leaveDecision string

const (
	keptByLeave         leaveDecision = "kept by the leave"
	droppedByMainsLeave leaveDecision = "dropped with the move out of the workflow"
	droppedWhereUnread  leaveDecision = "dropped where nothing reads it"
)

// leaveDecisions is the decision for each kind whose rows an issue keys: every kind of every lane
// but projectKeyedKinds.
var leaveDecisions = map[record.OutboxKind]leaveDecision{
	// Once the issue left, the read of its checks has a reader only in an open production check's
	// next look, the read of an ancestor's approval request only in a step that still waits on
	// that request, and the stacked carry read only in a close at done, since a leave at any other
	// status spends each stacked wait of the issue (dropUnreadRows).
	record.OutboxKindCloseRead:        droppedWhereUnread,
	record.OutboxKindPendingBasisSeed: droppedWhereUnread,
	record.OutboxKindStackedCarryRead: droppedWhereUnread,
	// The move is the issue's status now, so no status write queued before it may land over it:
	// dispatchIssue calls record.Store.DropStatusWrites before the leave.
	record.OutboxKindDispatchStatus: droppedByMainsLeave,
	// The write reads the issue's own Sandbox and its current class, or finishes if it is gone
	// (runtime/sandbox/gateway_class.go:612-645,706-745).
	record.OutboxKindGatewayClass: keptByLeave,
	// Each of the rest is still owed after the leave, or ends at its own run on a fence or a bound.
	record.OutboxKindSupervise:             keptByLeave,
	record.OutboxKindIssueSuspend:          keptByLeave,
	record.OutboxKindIssueBundle:           keptByLeave,
	record.OutboxKindIssueRelease:          keptByLeave,
	record.OutboxKindLingerClose:           keptByLeave,
	record.OutboxKindWorkspaceRemove:       keptByLeave,
	record.OutboxKindGateSeed:              keptByLeave,
	record.OutboxKindReparentSeed:          keptByLeave,
	record.OutboxKindIssueBranch:           keptByLeave,
	record.OutboxKindTaskBranch:            keptByLeave,
	record.OutboxKindTaskPullRequestsClose: keptByLeave,
	record.OutboxKindTaskCopyRemove:        keptByLeave,
	record.OutboxKindCheckWake:             keptByLeave,
	record.OutboxKindCheckLook:             keptByLeave,
	record.OutboxKindCheckBound:            keptByLeave,
	record.OutboxKindRetroBound:            keptByLeave,
	record.OutboxKindWaitDue:               keptByLeave,
	record.OutboxKindDispatchMessage:       keptByLeave,
	record.OutboxKindNotice:                keptByLeave,
	record.OutboxKindControllerNotice:      keptByLeave,
	record.OutboxKindRoleMessage:           keptByLeave,
	record.OutboxKindDesignGatesPublish:    keptByLeave,
	record.OutboxKindRoleHoldersPublish:    keptByLeave,
	record.OutboxKindCloseWaitPublish:      keptByLeave,
	record.OutboxKindCoreOutage:            keptByLeave,
	record.OutboxKindPhaseEnded:            keptByLeave,
	record.OutboxKindHookPrompt:            keptByLeave,
	record.OutboxKindCapPrompt:             keptByLeave,
	record.OutboxKindUpdateAsk:             keptByLeave,
	record.OutboxKindMergeQueueRead:        keptByLeave,
	record.OutboxKindMergeQueueRemoval:     keptByLeave,
	record.OutboxKindConflictConfirm:       keptByLeave,
	record.OutboxKindMergeForward:          keptByLeave,
	record.OutboxKindPullRequestLinkRead:   keptByLeave,
	record.OutboxKindPullRequestBranchRead: keptByLeave,
	record.OutboxKindAgentMessage:          keptByLeave,
	record.OutboxKindClaimRelease:          keptByLeave,
	record.OutboxKindDesignChanges:         keptByLeave,
	record.OutboxKindMergeRead:             keptByLeave,
	record.OutboxKindForwardMergeRead:      keptByLeave,
	record.OutboxKindStepRecord:            keptByLeave,
	record.OutboxKindPlanRecord:            keptByLeave,
	record.OutboxKindAttestationRecord:     keptByLeave,
	record.OutboxKindCorePoint:             keptByLeave,
}

// projectKeyedKinds are the kinds whose issue column holds the bare project key, so no row of them
// is one issue's.
var projectKeyedKinds = []record.OutboxKind{
	record.OutboxKindGatedStepsPublish, record.OutboxKindProjectControllerPublish,
	record.OutboxKindStateChange, record.OutboxKindStateAdmission, record.OutboxKindStateBoot,
}

// issueKeyedKinds is every kind of every lane (record.OutboxLanes) but projectKeyedKinds, sorted.
func issueKeyedKinds() []record.OutboxKind {
	var kinds []record.OutboxKind
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if !slices.Contains(projectKeyedKinds, kind) {
				kinds = append(kinds, kind)
			}
		}
	}
	slices.Sort(kinds)
	return kinds
}

// rootToBacklog is a person's move of the root to the backlog, recorded as admission records it
// after the engine (observe).
func rootToBacklog(rig *waitRig) {
	rig.t.Helper()
	root := rig.issue(waitRoot)
	rig.observe(intake.DispatchIssue{Key: waitRoot, Seq: root.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog",
		Title: root.Title, Rank: root.Rank, ResolvedRepo: waitRepo})
}

// openCheckCount is the number of key's open production checks.
func openCheckCount(rig *waitRig, key string) int {
	rig.t.Helper()
	var checks []record.ProductionCheck
	seedRecord(rig.t, rig.pool, func(tx pgx.Tx) error {
		var err error
		checks, err = record.NewStore().OpenProductionChecksOfIssue(rig.t.Context(), tx, key)
		return err
	})
	return len(checks)
}

// waitingPayloads is one payload of each kind whose rows an issue keys, for a row of waitRoot, each
// time in it at now. The pending-basis seed names an ancestor's request no gate of the root waits
// on.
func waitingPayloads(t *testing.T, now time.Time) map[record.OutboxKind]record.OutboxPayload {
	t.Helper()
	implementer, err := claim.NewToken("legion", waitRoot, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	branch := "legion/" + waitRoot
	payloads := []record.OutboxPayload{
		record.SuperviseRequest{Op: "suspend", Tree: waitRoot, Role: claim.RoleImplementer, Generation: waitGeneration},
		record.IssueSuspend{Tree: waitRoot, Generation: waitGeneration, TreeGeneration: waitGeneration},
		record.IssueWorkspaceCheck{Tree: waitRoot, Generation: waitGeneration, TreeGeneration: waitGeneration, Role: claim.RoleImplementer},
		record.IssueRelease{Tree: waitRoot, Generation: waitGeneration, TreeGeneration: waitGeneration},
		record.LingerClose{Generation: waitGeneration},
		record.WorkspaceRemove{Linger: waitGeneration, Tree: waitRoot},
		record.GateSeed{ArtifactID: "spec-208", Step: record.DesignStepSpec, Version: 1, Generation: waitGeneration},
		record.PendingBasisSeed{Step: record.DesignStepSpec, ArtifactID: "spec-208", BasisArtifactID: "spec-100", BasisVersion: 2,
			Ask: "ask-100", Generation: waitGeneration, RegisteredAt: now},
		record.ReparentSeed{Parent: "LEGION-100", Tree: "LEGION-100", Ran: "it ran as a tree of its own"},
		record.IssueBranch{Generation: waitGeneration},
		record.TaskBranch{Generation: waitGeneration, Task: "t1", Attempt: 1},
		record.TaskPullRequestsClose{Generation: waitGeneration, Numbers: []int{waitChildNumber}, Comment: "Merged in #42."},
		record.TaskCopyRemove{Task: "gone", Branch: branch + ".gone"},
		record.GatewayClass{Issue: waitRoot},
		record.CheckWakeDue{Look: 1, OpenedAt: now, WakeAt: now, Reason: "the wake the checking agent named"},
		record.CheckLook{Look: 1, OpenedAt: now},
		record.CheckBound{OpenedAt: now},
		record.RetroBound{Generation: waitGeneration},
		record.WaitDue{ID: "wait-208"},
		record.OrdinaryStatusWrite("testing", "retro", ""),
		record.MessagePost{Body: "A message on the issue."},
		record.Notice{Kind: "phase-finished", Role: claim.RoleArchitect, Summary: "The merge is done."},
		record.ControllerNotice{Kind: "worker-died", Role: claim.RoleArchitect, Reason: "the architect's claim failed"},
		record.RoleMessage{Role: string(claim.RoleImplementer), Body: "A message to the implementer."},
		record.DesignGatesPublish{Issue: waitRoot, Gates: []record.DesignGateDocument{}},
		record.RoleHoldersPublish{Issue: waitRoot},
		record.CloseWaitPublish{Generation: waitGeneration},
		record.PhaseEnded{Role: claim.RoleImplementer, From: phase.Implementing, To: phase.AwaitingChildren, Reason: "LEGION-209 is open"},
		record.HookPrompt{Hook: "back-to-work", Role: claim.RoleImplementer, From: phase.Testing, To: phase.Implementing, Count: 1,
			Counts: map[string]int{phase.Pair(phase.Testing, phase.Implementing): 1}, Prompt: "Read the failures first."},
		record.CapPrompt{Role: claim.RoleImplementer, Claim: implementer, Body: "Stop the rounds and agree one plan."},
		record.UpdateAsk{Role: claim.RoleImplementer, Round: "update-208", Text: "Get ready for the replacement of the pod."},
		record.MergeQueueRead{Repo: waitRepo, Number: waitRootNumber, Head: headOne},
		record.MergeQueueRemoval{Repo: waitRepo, Number: waitRootNumber, Head: headOne},
		record.ConflictConfirm{Repo: waitRepo, Number: waitRootNumber, Head: headOne, FirstReadAt: now},
		record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardWithdrawn, Head: headOne, Base: "main",
			Phase: phase.Merging, Repo: waitRepo, PullRequest: waitRootNumber, Why: record.ConflictMergeNext},
		record.PullRequestLinkRead{Repo: waitRepo, Number: 77},
		record.PullRequestBranchRead{Generation: waitGeneration, Repo: waitRepo, Number: waitRootNumber, Branches: []string{branch}},
		record.ClaimRelease{},
		record.DesignNewsReconcile{},
		record.CloseRead{Generation: waitGeneration},
		record.MergeRead{Issue: waitRoot, Generation: waitGeneration, Requester: claim.RoleController, Request: "Make the page load again."},
		record.ForwardMergeRead{ID: "forward-208", Generation: waitGeneration, Task: "t1", Repo: waitRepo, Number: waitRootNumber,
			BaseBranch: "main", From: headOne, Head: headTwo},
		record.StackedCarryRead{Repo: waitRepo, Branch: branch, Base: "legion/LEGION-100.b", After: now, Commit: headOne,
			Number: waitRootNumber, Head: headTwo},
		record.StepRecord{ID: "6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f", Task: "t1", Step: 1, Kind: "step",
			Role: string(claim.RoleImplementer), Generation: waitGeneration},
		record.PlanRecord{ID: "7a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d", Generation: waitGeneration, Source: "default",
			Tasks: []record.PlanRecordTask{{ID: "t1", Steps: []string{string(claim.RoleImplementer)}}}},
		record.AttestationRecord{Generation: waitGeneration, Task: "t1", Attester: string(claim.RoleTester), Place: 2,
			Step: "8b3c4d5e-6f7a-4b8c-9d0e-1f2a3b4c5d6e", Entry: 1, Attempt: 1, SourceHead: headOne, ReadHead: headOne, Verdict: "pass"},
		record.AgentMessage{Role: claim.RoleImplementer, Claim: implementer, Session: "session-208", Text: "A person's message to the implementer."},
		record.CoreOutage{Project: "LEGION", Action: "join", Item: 1, Effect: 1,
			Obligation: &record.ObligationRef{Kind: "step", Subject: waitRoot + "/default/1/implementer/1", Episode: 1}, LastError: "no start error is recorded"},
		record.CorePoint{Core: "workflow", Project: "LEGION", ID: 1, Due: now.UnixMilli(),
			Obligation: record.ObligationRef{Kind: "step", Subject: waitRoot + "/default/1/implementer/1", Episode: 1}, Point: "work"},
	}
	byKind := make(map[record.OutboxKind]record.OutboxPayload, len(payloads))
	for _, payload := range payloads {
		if _, twice := byKind[payload.OutboxKind()]; twice {
			t.Fatalf("two payloads of %s", payload.OutboxKind())
		}
		byKind[payload.OutboxKind()] = payload
	}
	return byKind
}

// seedWaitingRows queues one row of waitRoot of each of payloads, due at due, each of a shape the
// record's decoder takes (record.DecodeOutboxPayload), and answers each row's id by kind. The outbox
// holds one row of design_gates_publish and of role_holders_publish for an issue (a unique index on
// its issue), so the seeded row of each takes the place of any the setup queued.
func seedWaitingRows(rig *waitRig, payloads map[record.OutboxKind]record.OutboxPayload, due time.Time) map[record.OutboxKind]int64 {
	rig.t.Helper()
	for _, kind := range []record.OutboxKind{record.OutboxKindDesignGatesPublish, record.OutboxKindRoleHoldersPublish} {
		rig.ranOut(waitRoot, string(kind))
	}
	ids := make(map[record.OutboxKind]int64, len(payloads))
	seedRecord(rig.t, rig.pool, func(tx pgx.Tx) error {
		for _, kind := range slices.Sorted(maps.Keys(payloads)) {
			row, err := record.NewOutboxRow(waitRoot, payloads[kind], due)
			if err != nil {
				return fmt.Errorf("build the %s row: %w", kind, err)
			}
			if _, err := record.DecodeOutboxPayload(row); err != nil {
				return fmt.Errorf("decode the %s row: %w", kind, err)
			}
			if ids[kind], err = record.NewStore().EnqueueID(rig.t.Context(), tx, row); err != nil {
				return err
			}
		}
		return nil
	})
	return ids
}

// standingIDs is which of ids the outbox still holds.
func standingIDs(rig *waitRig, ids []int64) map[int64]bool {
	rig.t.Helper()
	rows, err := rig.pool.Query(rig.t.Context(), `select id from outbox where id = any($1)`, ids)
	if err != nil {
		rig.t.Fatalf("read which of the rows %v stand: %v", ids, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		rig.t.Fatalf("read which of the rows %v stand: %v", ids, err)
	}
	standing := make(map[int64]bool, len(held))
	for _, id := range held {
		standing[id] = true
	}
	return standing
}

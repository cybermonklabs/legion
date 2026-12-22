package record

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// guardsOutsideTheSweep lists guarded functions tested in packages that import record.
var guardsOutsideTheSweep = map[string]string{
	"internal/corerun/workflowcore composedCore.LockComposition": "the project-row bootstrap reads prior points in INSERT ... SELECT; TestComposedProjectBootstrapRetriesUnderTheExclusiveBarrier exercises that read",
}

// readCall calls one function of the daemon in tx, under ctx, and answers its error.
type readCall func(ctx context.Context, tx pgx.Tx) error

// listedFencedReads are the functions the plan names as reads of tree state across the project:
// under Exclusive() the trace must see each send one, or the check cannot see the reads it holds.
var listedFencedReads = []string{
	"record Postgres.ControllerNoticePending",
	"record Postgres.Issues", "record Postgres.LiveIssues", "record Postgres.QueuedRootsUnder",
	"record Postgres.SlottedIssues", "record Postgres.OpenPullRequestsOnBase", "record Postgres.Slots",
	"record HeldTodoWake", "record Postgres.OpenPullRequests", "record Postgres.HolderClaims",
	"record Postgres.AllPhases", "record Postgres.GatedIssues", "record Postgres.UnfinishedLanes",
	"record Postgres.PendingStatusWrites", "record Postgres.Assignments", "record Postgres.TreeTold",
}

const baselineAgentToldSeed = `insert into design_news_told
	(issue, audience, agent, session, lifecycle_tree, versions, opening_owed, opening_seq, told_at)
	values ('A-1', 'holder', '', '', 'A', '{}'::jsonb, false, 0, now())`

// argumentCalls calls each function that is no exported method, or whose SQL a zero argument does
// not reach (it returns first on an empty key, list or session, or refuses the argument), by its
// package and name, with arguments that reach its SQL: methodCalls calls every other with zero
// arguments.
func argumentCalls(records *Postgres, st *store.Store, pods *store.PodRecords) map[string]readCall {
	return map[string]readCall{
		"record Postgres.AdmitCloseComment": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.AdmitCloseComment(ctx, tx, NewCloseComment("A-1", "acme/widgets", 1, "closed"), time.Now())
			return err
		},
		"record Postgres.RecentClaimIssues": func(ctx context.Context, tx pgx.Tx) error {
			now := time.Now()
			_, err := records.RecentClaimIssues(ctx, tx, "TEST", now.Add(-time.Hour), now)
			return err
		},
		"record HeldTodoWake": func(ctx context.Context, tx pgx.Tx) error { _, _, err := HeldTodoWake(ctx, tx, "TEST"); return err },
		"record Postgres.BaselineAgentTold": func(ctx context.Context, tx pgx.Tx) error {
			// A fresh agent's record is written from the record of the issue's own audience, and the
			// standing credits that count on that record are copied onto it: the read of those
			// credits is the project's (design_news_standing). Under a tree scope the call refuses
			// before it reads, and the write fence would refuse the rows, so they are written only
			// where the read runs.
			if treelock.ProjectRead(ctx) == nil {
				if _, err := tx.Exec(ctx, fenceSeed+";\n"+baselineAgentToldSeed); err != nil {
					return err
				}
			}
			return records.BaselineAgentTold(ctx, tx, "A-1", ToldAgent{Name: "agent-a", Session: "session-a"}, "A", time.Now())
		},
		"record Postgres.AncestorsOf": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.AncestorsOf(ctx, tx, "TEST", []string{"TEST-1"})
			return err
		},
		"record Postgres.Attestations": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.Attestations(ctx, tx, "A-1", 1)
			return err
		},
		"record Postgres.ArchitectStallsUntold": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ArchitectStallsUntold(ctx, tx, []ArchitectStall{{Issue: "TEST-1", Tree: "TEST-1", Generation: 1}})
			return err
		},
		"record Postgres.DeleteIssueManagers": func(ctx context.Context, tx pgx.Tx) error {
			return records.DeleteIssueManagers(ctx, tx, []string{"A-1"})
		},
		"record Postgres.IssueManagers": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.IssueManagers(ctx, tx, []string{"A-1"})
			return err
		},
		"record Postgres.ReleaseHeldDecisions": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ReleaseHeldDecisions(ctx, tx, "legion-test-test-1-implementer", "delivery-1", []DecisionMark{{Ref: "ref-1"}})
			return err
		},
		"record Postgres.RoleHolders": func(ctx context.Context, tx pgx.Tx) error {
			// A role holder with a session, so the call reaches the read of its holds (each keyed by
			// its claim, a column of unnest() over the parameters). The write fence would refuse the
			// claim's row under ForTrees(A), so the row is written only where ProjectRead allows.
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
		"record Postgres.StatusWriteByID": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StatusWriteByID(ctx, tx, "00000000-0000-4000-8000-000000000001")
			return err
		},
		// An attempt whose lease holds no outbox row writes nothing, so the call reads which write the
		// row keeps, by its outbox row.
		"record Postgres.PutStatusWriteAttempt": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.PutStatusWriteAttempt(ctx, tx, StatusWriteID{WriteID: "00000000-0000-4000-8000-000000000001",
				Issue: "TEST-1", OutboxRow: 1, ReadSeq: 1}, "lease-1")
			return err
		},
		"store PodRecords.ClaimBySession": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := pods.ClaimBySession(ctx, tx, "session-1")
			return err
		},
		"store PodRecords.ClaimInReleaseBySession": func(ctx context.Context, tx pgx.Tx) error {
			_, _, _, err := pods.ClaimInReleaseBySession(ctx, tx, "session-1")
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
		// A record with no project or issue refuses before its SQL.
		"store Store.RecordPodRelease": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := st.RecordPodRelease(ctx, store.PodRelease{Project: "TEST", Issue: "TEST-1", Release: 1})
			return err
		},
		// liveClaimsOf's read, through its caller. Pause takes the barrier exclusive in a transaction of
		// its own, so it reaches the read only where the test's transaction holds nothing.
		"store Store.Pause": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := st.Pause(ctx, store.PauseRequest{Project: "TEST", By: store.PauseActor{Kind: store.PauseByOperator},
				Reason: "the read fence's test", At: time.Now(),
				StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) { return store.PauseRow{}, nil }})
			return err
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
		"record Postgres.StackedMergesOnBase": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StackedMergesOnBase(ctx, tx, "acme/widgets", "main")
			return err
		},
		"record RenameCandidates": func(ctx context.Context, tx pgx.Tx) error {
			_, err := RenameCandidates(ctx, tx, "TEST", "acme/widgets", nil)
			return err
		},
		"record ResetGatesAfterEarlierRelease": func(ctx context.Context, tx pgx.Tx) error {
			// An earlier boot with no verdict mark, which the reset reads before it reads the gates.
			// Under a tree scope the reset refuses before it reads, and the write fence would refuse
			// the boot's row, so the row is written only where the read runs.
			if treelock.ProjectRead(ctx) == nil {
				if _, err := tx.Exec(ctx, "insert into daemon_boot (project, started_at) values ('TEST', now())"); err != nil {
					return err
				}
			}
			_, err := ResetGatesAfterEarlierRelease(ctx, tx, records, "TEST", nil, time.Now())
			return err
		},
		"record RunsAStep": func(ctx context.Context, tx pgx.Tx) error { _, err := RunsAStep(ctx, tx, "agent"); return err },
		"record Postgres.countIntakeGiveUp": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.countIntakeGiveUp(ctx, tx, "TEST", NoticeGiveUp{ID: 1, Consumer: "legion-go-TEST-dispatch"}, time.Now())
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
		"record Postgres.TakeInHolds": func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.TakeInHolds(ctx, tx, []Issue{{Key: "A-1", Tree: "A", Generation: 1}})
			return err
		},
		"record Postgres.TakeoversWaitingFor": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.TakeoversWaitingFor(ctx, tx, []string{"A-1"})
			return err
		},
		"record Postgres.TreeTakesRetroWake": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.TreeTakesRetroWake(ctx, tx, "A", time.Now())
			return err
		},
		"record Postgres.StartsWaitingForPodSince": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StartsWaitingForPodSince(ctx, tx, "TEST")
			return err
		},
		"store PauseLetOutsTx": func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.PauseLetOutsTx(ctx, tx, "TEST", 1, "implementer", time.Now())
			return err
		},
		"store OpenPauseStopsTx": func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.OpenPauseStopsTx(ctx, tx, 1)
			return err
		},
	}
}

// silentRefusals are the calls that answer an error for their zero arguments before they send any
// statement: each checks its arguments first.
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
	"record Postgres.EndRun",
	"record Postgres.EndRunWait",
	"record Postgres.FillIssueRepository",
	"record Postgres.FillNextChangeStartHead",
	"record Postgres.ForgetOwnerStepTold",
	"record Postgres.GiveRunTask",
	"record Postgres.GiveUpIntakeMessage",
	"record Postgres.HoldTask",
	"record Postgres.KeepFinal",
	"record Postgres.KeepLateCount",
	"record Postgres.KeepLaunch",
	"record Postgres.KeepRead",
	"record Postgres.KeepStartTotals",
	"record Postgres.LandOwnWriteAsker",
	"record Postgres.LatestRunPullRequest",
	"record Postgres.MarkOwnerStepEnded",
	"record Postgres.MarkOwnerStepTold",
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
	"record Postgres.PutReleaseRetry",
	"record Postgres.PutReviewAssignment",
	"record Postgres.PutRunWait",
	"record Postgres.PutStanding",
	"record Postgres.PutStandingNotingGatewayClass",
	"record Postgres.PutSubmittedReview",
	"record Postgres.QueueAdmissionBlock",
	"record Postgres.RecordLiveStartFailure",
	"record Postgres.RecordOwnWriteAsker",
	"record Postgres.RecordRefusedStart",
	"record Postgres.RefuseBranch",
	"record Postgres.ReleaseTask",
	"record Postgres.ReportJoinedStep",
	"record Postgres.RetractJoinedReport",
	"record Postgres.RoleRun",
	"record Postgres.Run",
	"record Postgres.RunOfWait",
	"record Postgres.SetPassedHead",
	"record Postgres.SetSubmittedReviewAttempt",
	"record Postgres.StartRun",
	"record Postgres.StartSubmittedReview",
	"record Postgres.StopTask",
	"record Postgres.TakeSignOff",
	"record Postgres.WithdrawDefect",
	"store PodRecords.ArmPodBackstop",
	"store PodRecords.RecordVolumeNotice",
	"store PodRecords.VolumeNoticeCounts",
	"store Store.AdvanceControllerPublication",
	"store Store.CancelIssueRelease",
	"store Store.CommitIssueRelease",
	"store Store.ConfirmPodRelease",
	"store Store.DeclineIssueRelease",
	"store Store.DeclineLeftPodClose",
	"store Store.DeclinePodReplacement",
	"store Store.EndLivePausePodHold",
	"store Store.EndPauseStop",
	"store Store.EndPodHoldStreaks",
	"store Store.HoldPodReplacement",
	"store Store.FinishProjectRelease",
	"store Store.IssueRelease",
	"store Store.IssueReleaseCheck",
	"store Store.IssueReleaseStop",
	"store Store.IssueSuspension",
	"store Store.MintControllerThen",
	"store Store.PauseRefusesProjectRelease",
	"store Store.RecordPodReplacement",
	"store Store.RecordProjectRelease",
	"store Store.ReleaseIdleIssue",
	"store Store.ReleaseIdleIssueTx",
	"store Store.ReleaseSuspendedClaim",
	"store Store.Resume",
	"store Store.SettleUnrecordedRelease",
	"store Store.StartKeptPod",
	"store Store.StartProjectRelease",
	"store Store.TakeProject",
	"store Store.UsePodReleaseConfirmation",
}

// silentEmpty are the calls that answer nil, and send no statement, for their zero arguments: each
// returns at once for an empty key, list or set.
var silentEmpty = []string{
	"record Postgres.ArchitectEntries",
	"record Postgres.ArchitectLaunches",
	"record Postgres.AssignmentsFor",
	"record Postgres.CheckStatesSeqs",
	"record Postgres.ClaimKeptDecisions",
	"record Postgres.ClearWaitShown",
	"record Postgres.ClearWaitWithdrawals",
	"record Postgres.ControllerNoticesPending",
	"record Postgres.DesignChangesOf",
	"record Postgres.DesignHistoryUnreadOf",
	"record Postgres.DispatchChildren",
	"record Postgres.DispatchIssuesOf",
	"record Postgres.EntryRuns",
	"record Postgres.FillTold",
	"record Postgres.ForgetKeptDecisions",
	"record Postgres.Gates",
	"record Postgres.IssuesByKey",
	"record Postgres.IssuesOf",
	"record Postgres.OpenRuns",
	"record Postgres.PhaseEntries",
	"record Postgres.PhasesOf",
	"record Postgres.PlansOf",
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
	"record Postgres.SubmittedReviewsOf",
	"record Postgres.SweepPassedFailures",
	"record Postgres.TaskPullRequestRowsOf",
	"record Postgres.TellArchitectsStalled",
	"record Postgres.TreeLifecycles",
	"store PodRecords.ClaimByToken",
	"store PodRecords.ClaimInReleaseByToken",
	"store Store.GrantClaim",
	"store Store.IssuesClaims",
	"store Store.IssuesClaimsTx",
	"store Store.IssuesReleasedForWait",
}

// methodCalls is a call of each exported method of receiver whose first parameter is a context,
// by name ("<pkg> <Type>.<Method>"): with the call's transaction where a parameter is a pgx.Tx and
// the zero value of every other parameter. Its error is the method's last result where that is an
// error, and nil otherwise.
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
	trace := &sqlcheck.Tracer{All: true}
	st, err := store.OpenTraced(context.Background(), testpg.Clone(t, "legion_record_test"), trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	t.Cleanup(st.Close)
	testpg.ForProject(st.Pool())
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
	// The boot builds its indexes on a separate connection with no tracer. It does not
	// use the caller's transaction, and BuildClaimIndexes has its own PostgreSQL tests.
	delete(calls, "store Store.BuildClaimIndexes")
	if len(calls) < 400 {
		t.Fatalf("the test found %d functions to call, fewer than the 400 record's Postgres and store's Store hold: it cannot see the reads", len(calls))
	}

	trees, exclusive := treelock.ForTrees("A"), treelock.Exclusive()
	reading := map[string]bool{}
	var senders []string
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		call := calls[name]
		mark := trace.Mark()
		sent, err := readUnder(st, trace, &exclusive, call)
		if errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Errorf("%s under Exclusive(): %v, want no refusal", name, err)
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
		for _, read := range trace.Since(mark) {
			if read.Err == nil {
				senders = append(senders, read.Callers...)
			}
			if !read.Taken {
				continue
			}
			if read.Err != nil {
				t.Errorf("%s under Exclusive() sent a statement the trace cannot class: %s", name, read)
				continue
			}
			reading[name] = true
		}
		mark = trace.Mark()
		_, err = readUnder(st, trace, &trees, call)
		for _, read := range trace.Since(mark) {
			if read.Refused {
				t.Errorf("%s under ForTrees(A) sent a read of tree state across the project, or one the trace cannot class: %s. "+
					"Its first statement must be `if err := treelock.ProjectRead(ctx); err != nil { return …, err }`", name, read)
			}
		}
		if reading[name] && !errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Errorf("%s reads tree state across the project, and under ForTrees(A) answers %v, want %v", name, err, treelock.ErrNeedsExclusive)
		}
		if sent == 0 && errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Errorf("%s holds the read fence's guard (it answers %v under ForTrees(A)) and sent no statement under Exclusive(), so the test "+
				"cannot see the read it guards: give it arguments that reach its SQL in argumentCalls", name, err)
		}
		mark = trace.Mark()
		if _, err := readUnder(st, trace, nil, call); errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Errorf("%s with nothing taken: %v, want no refusal", name, err)
		}
		for _, read := range trace.Since(mark) {
			if read.Err == nil {
				senders = append(senders, read.Callers...)
			}
		}
	}
	for _, name := range listedFencedReads {
		if !reading[name] {
			t.Errorf("the trace saw %s read no tree state across the project under Exclusive(), and the plan names it as such a read: the check cannot see it", name)
		}
	}
	for _, guard := range treelockReferences(t)["ProjectRead"] {
		if _, ok := guardsOutsideTheSweep[guard]; ok {
			continue
		}
		pkg, function, _ := strings.Cut(guard, " ")
		frame := pkg + "." + function
		if !slices.ContainsFunc(senders, func(sender string) bool {
			return sender == frame || strings.HasPrefix(sender, frame+".func") || strings.HasPrefix(sender, frame+"[")
		}) {
			t.Errorf("%s holds the read fence's guard, and no call sent a read of tree state across the project through it under Exclusive() "+
				"or with nothing taken, so the test cannot see the read it guards: give argumentCalls arguments that reach it, "+
				"through its caller where it is unexported, or name it in guardsOutsideTheSweep with the reason", guard)
		}
	}
	t.Logf("called %d functions; %d of them read tree state across the project", len(calls), len(reading))
}

func TestTakeoverReadFenceSelectors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	trace := &sqlcheck.Tracer{All: true}
	st, err := store.OpenTraced(ctx, testpg.Clone(t, "legion_record_test"), trace)
	must(t, err)
	t.Cleanup(st.Close)
	testpg.ForProject(st.Pool())
	records := NewStore()
	_, err = st.Pool().Exec(ctx, fenceSeed+";\n"+baselineAgentToldSeed+`;
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('A-1', 1, 1, 'owner', 'plan-a', 'architect', now()),
			('A-1', 2, 1, 'owner', 'plan-a2', 'architect', now()),
			('B-1', 1, 1, 'owner', 'plan-b', 'architect', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, state, block_id)
		select issue, generation, named.task, version, named.task, 'waiting', named.task || '-block'
		from issue_plans cross join (values ('build'), ('review')) named(task);
		insert into task_attestations (issue, generation, task, attester, position, entry, attempt,
			source_head, read_head, verdict, task_block_id, attester_block_id)
		values ('A-1', 1, 'build', 'review', 1, 1, 1, 'a-head', 'read-head', 'pass', 'build-block', 'review-block'),
			('A-1', 1, 'build', 'review', 1, 1, 1, 'old-block-head', 'read-head', 'pass', 'old-build-block', 'review-block'),
			('A-1', 1, 'build', 'review', 1, 1, 1, 'old-attester-head', 'read-head', 'pass', 'build-block', 'old-review-block'),
			('A-1', 2, 'build', 'review', 1, 1, 1, 'another-run', 'read-head', 'pass', 'build-block', 'review-block'),
			('B-1', 1, 'build', 'review', 1, 1, 1, 'another-issue', 'read-head', 'pass', 'build-block', 'review-block');
		insert into issue_managers (issue, tree, managed_away, operation) values
			('A-1', 'B', true, '00000000-0000-4000-8000-000000000001'),
			('A', 'D', false, '00000000-0000-4000-8000-000000000002'),
			('B-1', 'E', true, '00000000-0000-4000-8000-000000000003'),
			('E', 'D', false, '00000000-0000-4000-8000-000000000004');
		update issues set phase = 'admitted' where key = 'B-1';
		insert into take_ins (operation, issue, tree, session, task, block_id, include_children, issues, state, moved)
		values ('00000000-0000-4000-8000-000000000005', 'A-1', 'B', 'session-b', '', '', false, array['A-1'], 'pending', '{}'),
			('00000000-0000-4000-8000-000000000006', 'B-1', 'B', 'session-b', '', '', false, array['B-1'], 'taken', '{"B-1":1}')`)
	must(t, err)
	now := time.Now().UTC()
	_, err = st.Pool().Exec(ctx, `insert into run_retros
		(issue, generation, tree, recipient_root, started_at, retro_started_at, opened_at, bound_at, agent, ended_at, outcome, ended_by)
		values ('B-1', 1, 'B', 'A', $1, $1, $1, $1, 'claim-b', null, '', ''),
			('A-1', 1, 'C', null, $1, $1, $1, $1, 'claim-a', $1, 'passed', 'report')`, now.Add(-30*time.Minute))
	must(t, err)

	a, ab, exclusive := treelock.ForTrees("A"), treelock.ForTrees("A", "B"), treelock.Exclusive()
	keyed := func(t *testing.T, scope treelock.Scope, read readCall) {
		t.Helper()
		mark := trace.Mark()
		if sent, err := readUnder(st, trace, &scope, read); sent == 0 || err != nil {
			t.Fatalf("sent %d statements and returned %v; want a successful keyed call", sent, err)
		}
		for _, read := range trace.Since(mark) {
			if read.Taken {
				t.Fatalf("keyed call sent a project-wide or unclassified statement: %s", read)
			}
		}
	}
	t.Run("attestations of one issue and run", func(t *testing.T) {
		keyed(t, a, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := records.Attestations(ctx, tx, "A-1", 1)
			must(t, err)
			if len(rows) != 1 || rows[0].SourceHead != "a-head" {
				t.Errorf("attestations = %+v; want only the current verdict for A-1 run 1", rows)
			}
			return nil
		})
	})
	t.Run("retro recipient and legacy tree", func(t *testing.T) {
		for _, tc := range []struct {
			tree string
			at   time.Time
			want bool
		}{{"A", now, true}, {"B", now, false}, {"C", now, true}, {"C", now.Add(2 * time.Hour), false}} {
			keyed(t, treelock.ForTrees(tc.tree), func(ctx context.Context, tx pgx.Tx) error {
				takes, err := records.TreeTakesRetroWake(ctx, tx, tc.tree, tc.at)
				if err == nil && takes != tc.want {
					t.Errorf("retro wake for %s at %s = %t; want %t", tc.tree, tc.at, takes, tc.want)
				}
				return err
			})
		}
	})
	t.Run("take-in holds by issue", func(t *testing.T) {
		keyed(t, ab, func(ctx context.Context, tx pgx.Tx) error {
			pending, taken, err := records.TakeInHolds(ctx, tx, []Issue{{Key: "A-1"}, {Key: "B-1"}})
			must(t, err)
			if !maps.Equal(pending, map[string]string{"A-1": "B"}) || !maps.Equal(taken, map[string]struct{}{"B-1": {}}) {
				t.Errorf("take-in holds = %v pending, %v taken; want A-1 pending in B and only B-1 taken", pending, taken)
			}
			pending, taken, err = records.TakeInHolds(ctx, tx, []Issue{{Key: "A-1"}})
			if err == nil && (!maps.Equal(pending, map[string]string{"A-1": "B"}) || len(taken) != 0) {
				t.Errorf("A-1 take-in holds = %v pending, %v taken; want only A-1 pending in B", pending, taken)
			}
			return err
		})
	})
	op := func(id int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", id) }
	t.Run("takeovers by issue, destination, and both roots", func(t *testing.T) {
		for _, tc := range []struct {
			keys []string
			want []string
		}{
			{[]string{"A-1"}, []string{op(1), op(2)}},      // a reservation on the issue and one on its physical root
			{[]string{"B"}, []string{op(1)}},               // the receiving tree has no matching issue row
			{[]string{"B-1"}, []string{op(3), op(4)}},      // a reservation on the issue and one on its managing root
			{[]string{"A-1", "B"}, []string{op(1), op(2)}}, // both selectors find operation 1 but return it once
		} {
			keyed(t, ab, func(ctx context.Context, tx pgx.Tx) error {
				ops, err := records.TakeoversWaitingFor(ctx, tx, tc.keys)
				if err == nil && !slices.Equal(ops, tc.want) {
					t.Errorf("takeovers waiting for %v = %v; want %v", tc.keys, ops, tc.want)
				}
				return err
			})
		}
	})
	t.Run("manager reads and deletes by issue", func(t *testing.T) {
		keyed(t, a, func(ctx context.Context, tx pgx.Tx) error {
			got, err := records.IssueManagers(ctx, tx, []string{"A-1"})
			if err == nil && !maps.Equal(got, map[string]Manager{"A-1": {Tree: "B", ManagedAway: true, Operation: op(1)}}) {
				t.Errorf("managers of A-1 = %v; want its manager in B on operation 1", got)
			}
			return err
		})
		keyed(t, exclusive, func(ctx context.Context, tx pgx.Tx) error {
			must(t, records.DeleteIssueManagers(ctx, tx, []string{"A-1"}))
			got, err := records.IssueManagers(ctx, tx, []string{"A-1", "B-1"})
			if err == nil && !maps.Equal(got, map[string]Manager{"B-1": {Tree: "E", ManagedAway: true, Operation: op(3)}}) {
				t.Errorf("managers after deleting A-1's = %v; want only B-1's", got)
			}
			return err
		})
	})
	t.Run("a fresh agent's standing-credit scan", func(t *testing.T) {
		call := func(ctx context.Context, tx pgx.Tx) error {
			return records.BaselineAgentTold(ctx, tx, "A-1", ToldAgent{Name: "agent-a", Session: "session-a"}, "A", now)
		}
		if sent, err := readUnder(st, trace, &a, call); sent != 0 || !errors.Is(err, treelock.ErrNeedsExclusive) {
			t.Errorf("baseline under A sent %d statements and returned %v; want refusal before SQL", sent, err)
		}
		for _, scope := range []*treelock.Scope{&exclusive, nil} {
			mark := trace.Mark()
			_, err := readUnder(st, trace, scope, call)
			must(t, err)
			if !slices.ContainsFunc(trace.Since(mark), func(read sqlcheck.Read) bool {
				return read.Err == nil && !read.Refused && read.Taken == (scope != nil) &&
					strings.Contains(read.SQL, "from design_news_standing()")
			}) {
				t.Error("baseline did not reach the authorized project-wide standing-credit scan")
			}
		}
	})
}

// readUnder calls read in a transaction of st after taking scope where it is set, and answers how
// many statements trace saw the call send, in any transaction. The transaction stands for the
// runner's, as writeUnder's does: the runner would answer ErrNeedsExclusive by running the read
// again exclusive, and the test reads the refusal itself. A call that panics answers its panic as
// an error, and one that runs past readBound answers its context's.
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

// readBound is how long one call of readUnder may run. Eight store methods (AdmitClaim and the tree
// lifecycle's among them) take the barrier exclusive in a transaction of their own, which waits for
// the test's transaction until the bound ends; every other call takes milliseconds.
const readBound = 3 * time.Second

// The cache refresh gains a waiver only once it publishes with a generation fence.
var projectReadAllowed = map[string]string{}

// A waiver skips both the read fence and its trace. The observed references must match the
// allowlist, and the scan must see the ordinary guards so an empty walk cannot pass.
func TestOnlyTheCacheRefreshAllowsAProjectRead(t *testing.T) {
	t.Parallel()
	references := treelockReferences(t)
	if guards := len(references["ProjectRead"]); guards < 50 {
		t.Fatalf("the scan finds treelock.ProjectRead in %d functions, fewer than 50: it cannot see treelock's references", guards)
	}
	sites := references["AllowProjectRead"]
	for _, site := range sites {
		if _, allowed := projectReadAllowed[site]; !allowed {
			t.Errorf("%s names treelock.AllowProjectRead but is not in the allowlist", site)
		}
	}
	for _, site := range slices.Sorted(maps.Keys(projectReadAllowed)) {
		if !slices.Contains(sites, site) {
			t.Errorf("the allowlist names %s but the declaration does not reference treelock.AllowProjectRead", site)
		}
	}
}

// treelockPath is the import path of package treelock.
const treelockPath = "github.com/sjawhar/legion/daemon/internal/treelock"

// treelockReferences collects production references to each treelock function, once per
// function or file-level declaration site, including aliases, dot imports, and function values.
func treelockReferences(t *testing.T) map[string][]string {
	t.Helper()
	root := filepath.Join("..", "..")
	references := map[string][]string{}
	files := 0
	skipDir := func(name string) bool {
		return name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
	}
	for _, dir := range []string{"cmd", "internal"} {
		files += eachDeclaration(t, root, dir, skipDir, func(file, function string, parsed *ast.File, decl ast.Decl) {
			pkg := filepath.ToSlash(filepath.Dir(file))
			if pkg == "internal/treelock" || strings.HasPrefix(pkg, "internal/testpg") {
				return
			}
			local := ""
			for _, spec := range parsed.Imports {
				if strings.Trim(spec.Path.Value, `"`) != treelockPath {
					continue
				}
				local = "treelock"
				if spec.Name != nil {
					local = spec.Name.Name
				}
			}
			if local == "" || local == "_" {
				return
			}
			name := pkg + " " + function
			if function == packageLevel {
				name = file + " " + packageLevel
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				referenced := ""
				switch typed := node.(type) {
				case *ast.SelectorExpr:
					if x, ok := typed.X.(*ast.Ident); ok && x.Name == local {
						referenced = typed.Sel.Name
					}
				case *ast.Ident:
					if local == "." {
						referenced = typed.Name
					}
				}
				if referenced != "" && !slices.Contains(references[referenced], name) {
					references[referenced] = append(references[referenced], name)
				}
				return true
			})
		})
	}
	if files < 100 {
		t.Fatalf("read %d non-test Go files of the daemon's source, want the whole of it", files)
	}
	return references
}

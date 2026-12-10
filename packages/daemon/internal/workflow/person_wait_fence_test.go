package workflow

import (
	"bytes"
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// inCommitScope runs read in a transaction with the commit scope a held send's log line needs
// (store.OnCommit), as the daemon's executor reads a row's fence (store.TransactWith).
func inCommitScope(t *testing.T, pool *pgxpool.Pool, read func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, read); err != nil {
		t.Fatal(err)
	}
}

// queuedConflictNotice is the one conflict notice the outbox holds for LEGION-208, as the
// executor decodes it.
func queuedConflictNotice(t *testing.T, pool *pgxpool.Pool) record.RoleMessage {
	t.Helper()
	for _, row := range queuedRows(t, pool) {
		if message, ok := row.payload.(record.RoleMessage); ok && message.Conflict != nil {
			return message
		}
	}
	t.Fatalf("the outbox holds no conflict notice")
	return record.RoleMessage{}
}

// A merge-forward ask and a conflict notice queued before the tree began to wait on a person end
// undelivered at the executor's fence (MergeForwardAt, ConflictNoticeAt): the row was written
// while nothing held it, and the question opened before the executor read it. The control reads
// the same rows with no question open and delivers them.
func TestARowQueuedBeforeThePersonsWaitEndsUndelivered(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question opened after the row was queued"
		}
		t.Run("merge-forward ask "+name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			queued := mergeForwardMessages(t, pool)
			if len(queued) != 1 || queued[0].Step != record.MergeForwardAsk {
				t.Fatalf("the confirmed conflict queued %+v, want the implementer's one ask", queued)
			}
			if waits {
				waitsOnThePerson(t, pool)
			}
			var left string
			engine := readsAfter(2 * conflictConfirmWait)
			inCommitScope(t, pool, func(ctx context.Context, tx pgx.Tx) (err error) {
				_, _, left, err = MergeForwardAt(ctx, record.NewStore(), tx, engine.Deployment(), engine.pushHold(), "LEGION-208", queued[0])
				return err
			})
			if waits && left == "" {
				t.Fatalf("the ask queued before the wait is delivered while the tree waits on a person, want it left undelivered")
			}
			if !waits && left != "" {
				t.Fatalf("the ask is left undelivered (%q) with no question open, want it delivered", left)
			}
		})
		t.Run("conflict notice "+name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("ci"))
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			notice := queuedConflictNotice(t, pool)
			if notice.Role != implementerToken {
				t.Fatalf("the confirmed conflict queued a notice to %s, want %s", notice.Role, implementerToken)
			}
			if waits {
				waitsOnThePerson(t, pool)
			}
			var issue *record.Issue
			inCommitScope(t, pool, func(ctx context.Context, tx pgx.Tx) (err error) {
				issue, _, err = ConflictNoticeAt(ctx, record.NewStore(), tx, readsAfter(2*conflictConfirmWait).pushHold(), "LEGION-208",
					*notice.Conflict, claim.Token(notice.Role))
				return err
			})
			if waits && issue != nil {
				t.Fatalf("the notice queued before the wait is delivered while the tree waits on a person, want it left undelivered")
			}
			if !waits && issue == nil {
				t.Fatalf("the notice is left undelivered with no question open, want it delivered")
			}
		})
	}
}

// While the tree waits on a person, a worker the daemon relaunches while another role's merge
// forward is owed is not held (holdStartedWorker): the hold names a merge the wait keeps anyone
// from making, and the end of the wait sends the ask and the hold together (resumePushes). On the
// default steps the implementer is asked in testing and the tester held; the question opens; the
// ready of the tester's launch 2 queues no hold and logs one held line naming the question. The
// control, with no question open, holds the tester again.
func TestAPersonsWaitHoldsNoWorkerForAMergeForward(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := testerHeldWhileTheImplementerMerges(t)
			if waits {
				waitsOnThePerson(t, pool)
			}
			before := len(mergeForwardMessages(t, pool))
			var logged bytes.Buffer
			applyRefusingNothing(t, pool, loggingEngine(3*time.Minute, &logged),
				intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleTester, Launch: 2})
			var held []string
			for _, message := range mergeForwardMessages(t, pool)[before:] {
				if message.Step == record.MergeForwardHold {
					held = append(held, string(message.Role))
				}
			}
			if waits && len(held) != 0 {
				t.Fatalf("the tester's launch 2 was held %v while the tree waits on a person, want no hold", held)
			}
			if !waits && !reflect.DeepEqual(held, []string{string(claim.RoleTester)}) {
				t.Fatalf("the tester's launch 2 was held %v with no question open, want the tester held once", held)
			}
			if lines := heldLines(t, &logged); waits != (lines > 0) {
				t.Fatalf("log %s holds %d sends, want a held line %t", logged.String(), lines, waits)
			}
		})
	}
}

// With two questions of the tree open on the person's turn, answering one leaves the tree waiting
// on the other: no read of the pull request is asked, and the conflict confirmed meanwhile asks
// nobody. Answering the second ends the wait and asks the one read. A person's reply that hands a
// question's turn to the agent ends a wait on that question as its close does.
func TestThePersonsWaitEndsOnlyWhenNothingIsWithThePerson(t *testing.T) {
	t.Parallel()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	t.Run("two questions, answered one by one", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
		waitsOnThePerson(t, pool)
		seedQuestion(t, pool, "ask-second", 4)
		var ended bytes.Buffer
		engine := loggingEngine(0, &ended)
		closesTheQuestion(t, pool, engine)
		if reads := waitEnds(t, &ended); len(reads) != 0 {
			t.Fatalf("answering one of two open questions asks reads of %v, want none: the tree still waits on the other", reads)
		}
		applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead(requiresCI))
		applyRefusingNothing(t, pool, readsAfter(2*conflictConfirmWait), conflictingRead(requiresCI))
		if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
			t.Fatalf("merge-forward messages %+v while the second question is open, want none", messages)
		}
		engine = loggingEngine(3*conflictConfirmWait, &ended)
		applyRefusingNothing(t, pool, engine, intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-second", Kind: record.AskQuestion,
			State: "answered", Actor: askPerson, Mark: askSeq(10)})
		if reads := waitEnds(t, &ended); len(reads) != 1 || reads[0] != "LEGION-208" {
			t.Fatalf("answering the last open question asks reads of %v, want one of LEGION-208", reads)
		}
	})
	t.Run("a reply that hands the turn to the agent", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
		waitsOnThePerson(t, pool)
		var ended bytes.Buffer
		engine := loggingEngine(0, &ended)
		applyRefusingNothing(t, pool, engine, intake.DispatchAskReply{Key: "LEGION-208", Ask: personAsk, Kind: record.AskQuestion,
			WaitingOn: "agent", Actor: askPerson, Mark: askSeq(9), Comment: "comment-1"})
		if reads := waitEnds(t, &ended); len(reads) != 1 || reads[0] != "LEGION-208" {
			t.Fatalf("the person's reply handing the question to the agent asks reads of %v, want one of LEGION-208", reads)
		}
	})
}

// A person's approval reaches the daemon as two facts: the approval request's close
// (ask.answered) and the document's approval (artifact.approved). In either order, the wait ends
// once: the first fact asks one read of the pull request and the second asks none.
func TestAnApprovalEndsTheWaitOnceInEitherOrder(t *testing.T) {
	t.Parallel()
	closeAsk := intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: "artifact-208",
		State: "answered", Actor: askPerson, Mark: askSeq(9)}
	approve := approvalOf(askPerson, nil)
	approve.Mark = askSeq(10)
	for name, facts := range map[string][]intake.Fact{
		"the ask's close first":         {closeAsk, approve},
		"the document's approval first": {approve, closeAsk},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutRootAsk(t.Context(), tx, record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval",
					Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "human", WaitingOnSeq: 3, Seq: 3})
			})
			var ended bytes.Buffer
			for i, fact := range facts {
				engine := loggingEngine(time.Duration(i)*time.Minute, &ended)
				applyRefusingNothing(t, pool, engine, fact)
				if reads := waitEnds(t, &ended); i == 0 && !reflect.DeepEqual(reads, []string{"LEGION-208"}) {
					t.Fatalf("the first fact of the approval asks reads of %v, want one of LEGION-208", reads)
				}
			}
			if reads := waitEnds(t, &ended); !reflect.DeepEqual(reads, []string{"LEGION-208"}) {
				t.Fatalf("the approval's two facts ask reads of %v, want exactly one of LEGION-208", reads)
			}
		})
	}
}

// The wait is the tree's: a question open on the root holds the merge-forward ask of a child's
// pull request too, and its close asks a read of the child's pull request. The control, with no
// question open, asks the child's implementer at the second read.
func TestAPersonsWaitOnTheRootHoldsAChildsAsk(t *testing.T) {
	t.Parallel()
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	childRead := func() intake.PullRequestMergeability {
		read := conflictingRead(requiresCI)
		read.Number = 43
		return read
	}
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the root's question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
			seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-208", Parent: new("LEGION-208"), Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Rank: "V"})
			pr := settledGreen("lint")
			pr.State, pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.HeadSHA =
				record.PullRequestOpen, "LEGION-209", "sjawhar/legion", 43, "legion/LEGION-209", "main", conflictHead
			seedPR(t, pool, pr)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleImplementer, Claim: "child-implement-claim", Entry: 1})
			if waits {
				waitsOnThePerson(t, pool)
			}
			applyRefusingNothing(t, pool, readsAfter(0), childRead())
			applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), childRead())
			messages := mergeForwardMessages(t, pool)
			if waits && len(messages) != 0 {
				t.Fatalf("merge-forward messages %+v for the child while the root waits on a person, want none", messages)
			}
			if !waits && (len(messages) != 1 || messages[0].PullRequest != 43 || messages[0].Role != claim.RoleImplementer) {
				t.Fatalf("merge-forward messages %+v with no question open, want the child's implementer asked once", messages)
			}
			if !waits {
				return
			}
			var ended bytes.Buffer
			engine := loggingEngine(2*conflictConfirmWait, &ended)
			closesTheQuestion(t, pool, engine)
			if reads := waitEnds(t, &ended); !reflect.DeepEqual(reads, []string{"LEGION-209"}) {
				t.Fatalf("closing the root's question asks reads of %v, want one of the child LEGION-209", reads)
			}
		})
	}
}

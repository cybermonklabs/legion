package workflowcore_test

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The migrations of the release whose testing move follows Dispatch's check states, newest last:
// a rollback runs their ways back newest first.
var testingMoveMigrations = []int{20261220145249, 20261220145250, 20261220145251}

// A tester whose report on a test record with a serial waits on the check states holds a completed
// row and no verdict, and the release before moves a tested step only at a completion with a
// verdict. The core of that release owes a task only through a step obligation of its own, which a
// reopened row does not open, so the way back of 20261220145250_phase_verdict_gone reopens the row
// and puts the tester's claim one entry behind its open run (claims.given_entry); that release's
// admission pass sends a claim behind its run's entry that entry's task again (engine.OwedEntry,
// SendOwedEntry). This seeds such a waiting tester, given its entry, with the row a report on a
// record of serial 3 leaves while the daemon holds no state event, runs the three ways back newest
// first as an operator runs them, rolls forward, and asks the admission's rule and its send. Before
// the way back the tester is owed nothing, which is the control that the rule can answer no; after
// it the row is reopened, the claim's given entry is 0, the rule answers owed, and the send queues
// the tester's start of its entry.
func TestTheVerdictWayBackOwesAWaitingTesterItsStartAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test the work", Given: "test the work"})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c4"})
	tester := runOf(t, r.load(workflow.Event{}), string(claim.RoleTester))
	r.seedTesterClaim(claim.Token(tester.Claim), 1)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, Claim: claim.Token(tester.Claim),
			StepTask: tester.Task, StepPlace: int(tester.Place), HandoffCommit: "c4", HandoffRecord: "rec-test", HandoffVersion: 1,
			HandoffReport: `{"head":"c4"}`, HandoffSession: "ses-tester", Summary: "tested", CompletedAt: epoch, StatesSerial: new(int64(3)),
			TestedHead: "c4"})
	})
	if got := r.rows(`select row(handoff_commit, states_serial, verdict)::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`(c4,3,"")`}) {
		t.Fatalf("the seeded tester's row = %v, want it completed at c4 with serial 3 and no verdict, waiting on the states", got)
	}
	if r.owedEntry(claim.Token(tester.Claim)) {
		t.Fatal("the waiting tester, given its entry, is owed its start before the way back: the rule cannot tell the way back's work")
	}

	for i := len(testingMoveMigrations) - 1; i >= 0; i-- {
		block, err := migrations.WayBack(testingMoveMigrations[i])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(t.Context(), block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back of %d as an operator runs it: %v", testingMoveMigrations[i], err)
		}
	}
	if got := r.rows(`select row(handoff_commit, handoff_record, completed_at = '0001-01-01 00:00:00+00')::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`("","",t)`}) {
		t.Fatalf("the tester's row after the ways back = %v, want it reopened", got)
	}
	if got := r.rows(`select given_entry::text from claims where token = $1`, tester.Claim); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the tester claim's given entry after the ways back = %v, want 0, one behind its run's entry 1", got)
	}

	r.rollForward()
	if !r.owedEntry(claim.Token(tester.Claim)) {
		t.Fatal("after the ways back the reopened tester is owed no start: the release before would never send it its task again")
	}
	r.sendOwedEntry(claim.Token(tester.Claim))
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Entry != 1 {
		t.Fatalf("the outbox holds the starts %+v after the admission's send, want the tester's start of entry 1", starts)
	}
}

// seedTesterClaim writes the tester's claim of the issue, idle, at its generation, given its
// role's entry given (supervise.Claim.GivenEntry).
func (r *rig) seedTesterClaim(token claim.Token, given int64) {
	r.t.Helper()
	st, err := store.Open(r.t.Context(), r.pool.Config().ConnString())
	if err != nil {
		r.t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutClaim(r.t.Context(), supervise.Claim{Token: token, Project: "LEGION", Tree: issueKey, Issue: issueKey,
		Role: claim.RoleTester, TreeEpoch: 1, Generation: 7, ServingGeneration: 7, State: supervise.StateIdle, GivenEntry: given}); err != nil {
		r.t.Fatal(err)
	}
}

// rollForward applies again each migration of the testing move the ways back took away, oldest
// first, as the next upgrade's Migrate does. A migration of another change, newer or older, is left
// as the rig applied it: no way back took it away.
func (r *rig) rollForward() {
	r.t.Helper()
	all, err := migrations.All()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, m := range all {
		if !slices.Contains(testingMoveMigrations, m.Version) {
			continue
		}
		if _, err := r.pool.Exec(r.t.Context(), m.SQL); err != nil {
			r.t.Fatalf("apply %d again: %v", m.Version, err)
		}
		if _, err := r.pool.Exec(r.t.Context(), `insert into schema_version (version) values ($1::bigint)`, m.Version); err != nil {
			r.t.Fatal(err)
		}
	}
}

// engine is the workflow engine the admission pass sends with, wired to the core as the rig's
// adapter's is.
func (r *rig) engine() *engine.Engine {
	return engine.New(record.NewStore(), engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch },
		ReadMergeState: func(pr engine.PullRequestKey) { r.reads <- pr }}, slog.New(slog.DiscardHandler), workflowtest.Core)
}

// testerRun is the issue as the record holds it, the role run of the tester's claim token, and
// the open run of the tester's step.
func testerRun(ctx context.Context, tx pgx.Tx, token claim.Token) (record.Issue, record.RoleRun, record.Run, error) {
	records := record.NewStore()
	issue, err := records.Issue(ctx, tx, issueKey)
	if err != nil {
		return record.Issue{}, record.RoleRun{}, record.Run{}, err
	}
	run, err := records.RoleRun(ctx, tx, token, *issue, claim.RoleTester)
	if err != nil {
		return record.Issue{}, record.RoleRun{}, record.Run{}, err
	}
	open, err := records.OpenRuns(ctx, tx, []string{issueKey})
	if err != nil {
		return record.Issue{}, record.RoleRun{}, record.Run{}, err
	}
	for _, step := range open {
		if step.Role == claim.RoleTester {
			return *issue, run, step, nil
		}
	}
	return *issue, run, record.Run{}, nil
}

// owedEntry is the admission's rule over the tester (engine.OwedEntry): whether its claim, given
// the entry it was last queued a task of, is behind the entry of the tester's open run.
func (r *rig) owedEntry(token claim.Token) bool {
	r.t.Helper()
	var owed bool
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		issue, run, step, err := testerRun(ctx, tx, token)
		if err != nil {
			return err
		}
		owed = step.Entry.Entry > 0 && engine.OwedEntry(run, issue, claim.RoleTester, step.Entry.Entry)
		return nil
	})
	return owed
}

// sendOwedEntry sends the tester the work of its open run's entry, as the admission pass sends a
// role behind its entry, on the scope of the tester's step's task.
func (r *rig) sendOwedEntry(token claim.Token) {
	r.t.Helper()
	e := r.engine()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		issue, _, step, err := testerRun(ctx, tx, token)
		if err != nil {
			return err
		}
		s, err := e.PromotedScope(ctx, tx, issue, claim.RoleTester)
		if err != nil {
			return err
		}
		return e.SendOwedEntry(ctx, tx, s, claim.RoleTester, step)
	})
}

// rows is each row query answers, as text.
func (r *rig) rows(query string, args ...any) []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), query, args...)
	if err != nil {
		r.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}

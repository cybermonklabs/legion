package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// messageRowKinds is every outbox kind a daemon message to one role, or to the controller, was
// queued under. The daemon's carrier carries each of them, so the outbox keeps a row of none.
var messageRowKinds = []record.OutboxKind{
	record.OutboxKindNotice, record.OutboxKindControllerNotice, record.OutboxKindMergeQueueRemoval, record.OutboxKindMergeForward,
	record.OutboxKindHookPrompt, record.OutboxKindPhaseEnded, record.OutboxKindCapPrompt, record.OutboxKindRoleMessage,
	record.OutboxKindUpdateAsk,
}

// messageRows is how many rows of each message kind (messageRowKinds) the outbox holds, naming only
// the kinds it holds any of.
func messageRows(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	kinds := make([]string, 0, len(messageRowKinds))
	for _, kind := range messageRowKinds {
		kinds = append(kinds, string(kind))
	}
	return countsByKind(t, pool, `select kind, count(*) from outbox where kind = any($1) group by kind`, kinds)
}

// raisedMessages is how many raises of each message kind message_raises holds.
func raisedMessages(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	return countsByKind(t, pool, `select kind, count(*) from message_raises group by kind`)
}

func countsByKind(t *testing.T, pool *pgxpool.Pool, query string, args ...any) map[string]int {
	t.Helper()
	rows, err := pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("count by kind: %v", err)
	}
	defer rows.Close()
	counted := map[string]int{}
	for rows.Next() {
		var kind string
		var count int
		if err := rows.Scan(&kind, &count); err != nil {
			t.Fatalf("scan a kind's count: %v", err)
		}
		counted[kind] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the kinds' counts: %v", err)
	}
	return counted
}

// raiseIdentityColumns is every column message_raises has: who a message is for and what it is
// about, never its words or when it is due.
var raiseIdentityColumns = []string{"claim", "created_at", "id", "issue", "kind", "project", "refs", "role", "sub_kind"}

// raiseRefKeys is every key a raise's record ids (message_raises.refs) may hold.
var raiseRefKeys = []string{"catch_up", "conflict", "decision", "head", "number", "ownerStep", "pod", "pullRequest", "repo", "resend_of", "round"}

// requireIdentityOnly fails the test unless message_raises holds a raise's identity and nothing
// of its words: no column beside raiseIdentityColumns, and no record id beside raiseRefKeys.
func requireIdentityOnly(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select column_name from information_schema.columns
		where table_schema = current_schema() and table_name = 'message_raises' order by column_name`)
	if err != nil {
		t.Fatalf("read message_raises' columns: %v", err)
	}
	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("scan a column of message_raises: %v", err)
		}
		columns = append(columns, column)
	}
	rows.Close()
	if !slices.Equal(columns, raiseIdentityColumns) {
		t.Fatalf("message_raises has the columns %v, want the identity alone %v", columns, raiseIdentityColumns)
	}
	refs, err := pool.Query(t.Context(), `select id, refs from message_raises order by id`)
	if err != nil {
		t.Fatalf("read the raises' record ids: %v", err)
	}
	defer refs.Close()
	for refs.Next() {
		var id int64
		var body []byte
		if err := refs.Scan(&id, &body); err != nil {
			t.Fatalf("scan a raise's record ids: %v", err)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(body, &keys); err != nil {
			t.Fatalf("decode raise %d's record ids %s: %v", id, body, err)
		}
		for key := range keys {
			if !slices.Contains(raiseRefKeys, key) {
				t.Errorf("raise %d keeps %q among its record ids (%s), which is no record id", id, key, body)
			}
		}
	}
	if err := refs.Err(); err != nil {
		t.Fatalf("iterate the raises' record ids: %v", err)
	}
}

// A child's admission through the line is one fact that writes its records and tells its tree:
// the child's branch, its architect's and planner's starts, its status and its plan record are
// outbox rows the daemon runs, as TestRegisteredOpenGateRecordsChildAndStartsPlanningAtItsSlot reads
// them, and the child-status notice to the architect above is a message, which the carrier carries.
// The outbox keeps every record row and no row of the message; the message is raised, with its
// identity alone kept.
func TestAChildsAdmissionKeepsItsRecordRowsAndNoMessageRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Planning, Generation: 4, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})

	engine := testEngine(config.DesignGateRootIssues, nil)
	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "dispatch", "child-todo", intake.DispatchIssue{
		Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 1, Type: "issue.updated", Status: "todo", Title: "child", Parent: "LEGION-208", Rank: "V",
	}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact: %v", err)
	}
	startUnblockedChildren(t, pool, engine)

	assertOutboxCount(t, pool, "issue_branch", 1)
	assertOutboxCount(t, pool, "supervise", 2)
	assertOutboxCount(t, pool, "dispatch_status", 1)
	assertOutboxCount(t, pool, "plan_record", 1)
	if got := messageRows(t, pool); len(got) != 0 {
		t.Fatalf("the outbox holds message rows %v after the child's admission, want none: the carrier carries every message, and the outbox keeps no row of one", got)
	}
	if got := raisedMessages(t, pool); got[string(record.OutboxKindNotice)] == 0 {
		t.Fatalf("the child's admission raised the messages %v, want the child-status notice to its architect among them", got)
	}
	requireIdentityOnly(t, pool)
}

// A CI settlement of the head of a pull request in testing is one fact that records the head's
// checks and tells the roles that decide on them (tellChecks): the architect, the tester and the
// implementer, as TestASettlementMovesNothingAndTellsTheThreeRoles reads them. The record keeps the
// checks, the outbox holds no row of the messages, and each message is raised with its identity
// alone kept.
func TestACISettlementRecordsItsChecksAndKeepsNoMessageRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "tester-claim"})

	applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))

	if pr := recordedPR(t, pool, "LEGION-208"); !slices.Contains(pr.Failing, "unit") {
		t.Fatalf("control: the pull request's record holds the failing checks %v after the settlement, want unit among them", pr.Failing)
	}
	if got := messageRows(t, pool); len(got) != 0 {
		t.Fatalf("the outbox holds message rows %v after the CI settlement, want none: the carrier carries every message, and the outbox keeps no row of one", got)
	}
	if got := raisedMessages(t, pool); len(got) == 0 {
		t.Fatal("the CI settlement raised no message, want the messages that tell the three roles")
	}
	requireIdentityOnly(t, pool)
}

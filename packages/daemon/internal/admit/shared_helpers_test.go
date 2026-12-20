package admit

import (
	"cmp"
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The started parent many cases drive, the Dispatch child under it, and an issue of another tree
// that holds the cap's one slot where a case needs the cap full.
const (
	spParent = "LEGION-300"
	spChild  = "LEGION-301"
	spFiller = "LEGION-390"
)

// pwReviewSummary is what the reviewer reported with its completion of the round a review decides.
const pwReviewSummary = "every thread of the round read"

// pwAdmission is the admission pass of these cases, quiet as quiet builds one, over a workflow
// engine of the test project whose deployment carries a hook on every move back (`every: 1`, no
// `moves`, prompting the implementer), configured as the workflow package's own tests configure a
// deployment hook. The facts apply through this engine and the pass moves issues through it, as in
// the daemon, where both are one engine.
func pwAdmission(t *testing.T, cap int) *Admission {
	t.Helper()
	admission := quiet(t, cap)
	admission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow },
		Hooks: []workflow.Hook{{Name: "back", On: workflow.HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer},
			Prompt: "Read the failing check first."}}}, nil, workflowtest.Core)
	return admission
}

// pwApply applies fact as the daemon applies one: through the mirror of Dispatch's issues, the
// workflow engine and the admission pass, in one transaction (intake.ApplyFact), and answers what
// the handlers answered, a refusal included.
func pwApply(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := applyRankedFact(t, context.Background(), pool, source, id, fact,
		blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

// pwApplied is pwApply for a fact the workflow takes: a refused fact changed nothing, and would
// prove nothing about a move.
func pwApplied(t *testing.T, pool *pgxpool.Pool, admission *Admission, source, id string, fact intake.Fact) {
	t.Helper()
	if result := pwApply(t, pool, admission, source, id, fact); result.Refusal != nil {
		t.Fatalf("%s was refused %s: %s", id, result.Refusal.Code, result.Refusal.Message)
	}
}

// pwRouted is fact as the route that takes it builds it: an architect's request_backward_move names
// what api's phaseBackward reads of its issue for the architect of the issue's tree
// (rootArchitectsRead): that architect's claim, the issue's generation and the run of the step the
// issue stands in, which the workflow holds to the run that stands under the fact's lock
// (BACKWARD_STALE_ENTRY). A table builds its facts before its case seeds the issue, so the read is
// made here, as the case applies the fact. Any other fact is applied as it was built.
func pwRouted(t *testing.T, pool *pgxpool.Pool, fact intake.Fact) intake.Fact {
	t.Helper()
	move, ok := fact.(intake.BackwardMove)
	if !ok || move.Requester != claim.RoleArchitect {
		return fact
	}
	move.By, move.Generation, move.Entry = rootArchitectsRead(t, pool, move.Issue)
	return move
}

// pwPullRequest records key's pull request #42, at head head-42 on base main, in state, with
// GitHub's last answer for that head mergeable and clean, so an approval of it ends its round.
func pwPullRequest(t *testing.T, pool *pgxpool.Pool, key string, state record.PullRequestState) {
	t.Helper()
	pwPullRequestNumbered(t, pool, key, 42, state)
}

// pwPullRequestNumbered records the same reviewable head as pwPullRequest at a distinct pull
// request number, so several issues can have pull requests in the same repository.
func pwPullRequestNumbered(t *testing.T, pool *pgxpool.Pool, key string, number int, state record.PullRequestState) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		pr := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: number, Branch: "legion/" + key, HeadSHA: "head-42",
			Generation: 1, State: state, Base: "main", Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
		if err := record.NewStore().PutPullRequest(context.Background(), tx, pr); err != nil {
			t.Fatalf("record the pull request of %s: %v", key, err)
		}
	})
}

// pwReview is a review of head-42 submitted by a maintainer with write access to the repository,
// delivered by its webhook: a review that decides the round (workflow's DecidesRound).
func pwReview(state, body string) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 7, SubmittedAt: fixedNow.Add(-time.Minute), State: state,
		CommitID: "head-42", HeadSHA: "head-42", Author: "a-maintainer", AuthorCanWrite: true, Body: body}
}

// pwPayloads is every outbox payload of type P queued for key, in outbox order.
func pwPayloads[P record.OutboxPayload](t *testing.T, pool *pgxpool.Pool, key string) []P {
	t.Helper()
	var got []P
	for _, effect := range effects(t, pool) {
		if payload, ok := effect.payload.(P); ok && effect.issue == key {
			got = append(got, payload)
		}
	}
	return got
}

// pnSession is the session token's claim records.
func pnSession(t *testing.T, pool *pgxpool.Pool, token claim.Token) string {
	t.Helper()
	var session string
	if err := pool.QueryRow(context.Background(), `select session from claims where token = $1`, string(token)).Scan(&session); err != nil {
		t.Fatalf("read the session of %s: %v", token, err)
	}
	return session
}

// pnState is the state `legion state` shows of the test project now (projection.Project over the
// stored records), under the engine's own design-gate steps.
func pnState(t *testing.T, pool *pgxpool.Pool, admission *Admission) api.State {
	t.Helper()
	var state api.State
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if state, err = projection.Project(context.Background(), projection.Inputs{Tx: tx, Store: record.NewStore(), Project: testProject,
			Steps: admission.engine.GatedSteps(), Now: fixedNow}); err != nil {
			t.Fatalf("project the state: %v", err)
		}
	})
	return state
}

// pnBlocked is key's row of `admission.blocked`: what it waits on, and whether the list holds it.
func pnBlocked(state api.State, key string) ([]string, bool) {
	for _, row := range state.Admission.Blocked {
		if row.Issue == key {
			return row.BlockedBy, true
		}
	}
	return nil, false
}

// keptWorkerStart is the id of key's one start of role's phase worker — the supervise start that
// names a phase and carries that phase's task (workflow.StartOrOwe) — and whether that start is
// marked for the issue's admission slot. It fails unless key holds exactly one such start of role.
func keptWorkerStart(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) (int64, bool) {
	t.Helper()
	var ids []int64
	var marks []bool
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select id, coalesce(payload->>'needsSlot', '') = 'true' from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2
			and payload ? 'task' and payload ? 'phase' order by id`, key, string(role))
		if err != nil {
			t.Fatalf("list the %s's starts of %s: %v", role, key, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var marked bool
			if err := rows.Scan(&id, &marked); err != nil {
				t.Fatalf("scan a start of %s: %v", key, err)
			}
			ids, marks = append(ids, id), append(marks, marked)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the starts of %s: %v", key, err)
		}
	})
	if len(ids) != 1 {
		t.Fatalf("the %s's phase-worker starts of %s = %v, want one", role, key, ids)
	}
	return ids[0], marks[0]
}

// keptDue says whether the lifecycle lane's listing of key at fixedNow holds row id: record.Store's
// DueRows read in a read-only transaction of its own, as the lane lists its rows (daemon's
// outbox.listDue).
func keptDue(t *testing.T, pool *pgxpool.Pool, key string, id int64) bool {
	t.Helper()
	due := false
	if err := store.TransactWith(context.Background(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().DueRows(ctx, tx, testProject, key, []record.OutboxKind{record.OutboxKindSupervise}, fixedNow)
		if err != nil {
			return err
		}
		for _, row := range rows {
			due = due || row.ID == id
		}
		return nil
	}); err != nil {
		t.Fatalf("list what a lane may run for %s: %v", key, err)
	}
	return due
}

// keptClaim is a lane's claim of row id at fixedNow, made in a transaction of its own as the lane
// makes it (daemon's outbox.runRow): the row it leased, and whether the claim was its.
func keptClaim(t *testing.T, pool *pgxpool.Pool, id int64) (record.OutboxRow, bool) {
	t.Helper()
	var row record.OutboxRow
	var claimed bool
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, claimed, err = record.NewStore().ClaimRow(ctx, tx, id, fixedNow, time.Minute)
		return err
	}); err != nil {
		t.Fatalf("claim outbox row %d: %v", id, err)
	}
	return row, claimed
}

// keptClaimsStartOf fails unless a lane's claim of row id is its and leases role's start into at,
// and then finishes the row under that lease, as the lane does once it has delivered the task.
func keptClaimsStartOf(t *testing.T, pool *pgxpool.Pool, id int64, role claim.Role, at phase.Phase) {
	t.Helper()
	row, claimed := keptClaim(t, pool, id)
	if !claimed || row.ID != id {
		t.Fatalf("the lane's claim of row %d = %+v, claimed %t; want it claimed", id, row, claimed)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the claimed row %d: %v", id, err)
	}
	if start, ok := payload.(record.SuperviseRequest); !ok || start.Op != "start" || start.Role != role || start.Phase != at || !start.NeedsSlot {
		t.Fatalf("the claimed row %d = %+v, want the %s's start of %s, marked for the issue's slot", id, payload, role, at)
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().FinishOutbox(ctx, tx, id, row.LeaseToken)
	}); err != nil {
		t.Fatalf("finish outbox row %d under its lease: %v", id, err)
	}
}

// keptAdmittedNow fails unless key holds a slot granted at fixedNow, the clock of this test's
// passes: a slot an ordinary promotion of this test gave it, not one it carried from before.
func keptAdmittedNow(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	for _, slot := range slots(t, pool) {
		if slot.Issue == key {
			if !slot.AdmittedAt.Equal(fixedNow) {
				t.Fatalf("the slot of %s = %#v, want one granted at %v", key, slot, fixedNow)
			}
			return
		}
	}
	t.Fatalf("slots = %#v, want %s holding one", slots(t, pool), key)
}

// spPass runs one admission pass over the stored state in a transaction of its own, which settles
// the runs its moves end and whose commit runs the pass's commit hooks, as the pass every fact runs
// does (intake.ApplyFact).
func spPass(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	spPassBeforeRank(t, pool, admission)
	drainRank(t, pool, admission)
}

func spPassBeforeRank(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), countedFixturePool(pool), func(ctx context.Context, tx pgx.Tx) error {
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, _, err := (&operation{Admission: admission}).promote(ctx, tx); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("the admission pass: %v", err)
	}
}

// spSeedParent records key as the root of a running tree standing in at, at the status that
// phase shows, holding an admission slot where slotted, with shape for whatever else the record
// carries.
func spSeedParent(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, slotted bool, shape func(*record.Issue)) {
	t.Helper()
	status := cmp.Or(workflow.PhaseStatus(at), "in_progress")
	if slotted {
		seedStarted(t, pool, key, at, func(issue *record.Issue) {
			issue.Status = status
			if shape != nil {
				shape(issue)
			}
		})
		return
	}
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Tree: key, Phase: at, Generation: 1, Status: status, Rank: key, HandedOver: true}
	if shape != nil {
		shape(&issue)
	}
	putIssue(t, pool, issue)
	seedLifecycle(t, pool, key)
}

// spMirror writes what Dispatch says of key now — its status, its parent and the keys it waits
// on — at sequence seq, which a later write must pass to replace it: seedMirrorChild's row at a
// later sequence, for a test that changes what Dispatch shows.
func spMirror(t *testing.T, pool *pgxpool.Pool, key, status, parent string, seq int64, waits ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: testProject, Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(waits)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("write the mirror of %s: %v", key, err)
		}
	})
}

// spSeedPhase records one phases row.
func spSeedPhase(t *testing.T, pool *pgxpool.Pool, row record.PhaseRow) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, row); err != nil {
			t.Fatalf("record the %s's phases row of %s: %v", row.Role, row.Issue, err)
		}
	})
}

// spLine is the project's waiting line as the pass judges it (blockers.JudgeLine over the stored
// state), entry by entry, with the kind and the part each stands in.
func spLine(t *testing.T, pool *pgxpool.Pool) []record.LineEntry {
	t.Helper()
	var line []record.LineEntry
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		issues, err := records.LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list issues: %v", err)
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		if _, _, line, _, err = blockers.JudgeLine(ctx, tx, records, testProject, issues, slots, facts, nil, fixedNow); err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
	})
	return line
}

// spEntry is key's entry of line, nil where it stands in none.
func spEntry(line []record.LineEntry, key string) *record.LineEntry {
	for i := range line {
		if line[i].Issue.Key == key {
			return &line[i]
		}
	}
	return nil
}

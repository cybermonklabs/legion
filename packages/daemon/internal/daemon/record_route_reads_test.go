package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

const (
	parkedRoot     = "LEGION-400"
	parkedChild    = "LEGION-401"
	lingeringRoot  = "LEGION-410"
	lingeringChild = "LEGION-411"
)

func (r *observedRig) seedRecordFields(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	const waiting = "LEGION-302"
	opened := observedAt.Add(-time.Hour)
	r.src.gatedSteps = []record.DesignStep{record.DesignStepSpec}
	lingers := observedAt.Add(time.Hour)
	lingering := observedIssue(lingeringRoot, lingeringRoot, "", "done", phase.Done)
	lingering.LingerUntil = &lingers
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for _, issue := range []record.Issue{
			observedIssue(parkedRoot, parkedRoot, "", "backlog", phase.Admitted),
			observedIssue(parkedChild, parkedRoot, parkedRoot, "in_progress", phase.Accepting),
			lingering,
			observedIssue(lingeringChild, lingeringRoot, lingeringRoot, "in_progress", phase.Accepting),
		} {
			if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
				return err
			}
		}
		for key, drawn := range map[string]record.Assignment{
			"LEGION-300": {Experiment: config.MemoryExperimentName, Unit: string(config.ExperimentTree), Variant: config.MemoryVariantMemory},
			"LEGION-302": {Experiment: "planning", Unit: string(config.ExperimentIssue), Variant: "b", Plan: string(config.PlanGroupDefault)},
		} {
			drawn.Mode, drawn.DrawnAt = string(config.ExperimentRandom), &opened
			if _, err := records.PutAssignments(ctx, tx, key, []record.Assignment{drawn}); err != nil {
				return err
			}
		}
		if err := records.MarkOwnerPlanSelected(ctx, tx, "LEGION-302", 1); err != nil {
			return err
		}
		if err := records.PutGoalCheck(ctx, tx, record.GoalCheck{Issue: "LEGION-300", Opening: "opening-300", Generation: 1,
			OpenedAt: opened, DueAt: observedAt.Add(time.Hour)}); err != nil {
			return err
		}
		verifying, err := records.Issue(ctx, tx, "LEGION-307")
		if err != nil {
			return err
		}
		if err := records.PutProductionCheck(ctx, tx, openCheck(*verifying, "merge-307")); err != nil {
			return err
		}
		open, err := records.OpenRuns(ctx, tx, []string{waiting, parkedChild})
		if err != nil {
			return err
		}
		if len(open) != 2 {
			return fmt.Errorf("the seed holds the open runs %+v, want one of %s and one of %s", open, waiting, parkedChild)
		}
		for _, run := range open {
			if run.Ref.Issue() != waiting {
				continue
			}
			if err := records.PutRunWait(ctx, tx, run.Ref, run.Claim, record.RunWait{ID: "wait-302", WaitingOn: "the remote check",
				Session: "ses_" + string(run.Claim), DeclaredAt: opened, WakeAt: observedAt.Add(time.Hour), TakenEntry: run.Entry.Entry}); err != nil {
				return err
			}
		}
		catchUp, err := record.NewOutboxRow("LEGION-300", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect,
			PacedAt: observedAt.Add(time.Minute), PacedFrom: opened, CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, observedAt.Add(time.Minute))
		if err != nil {
			return err
		}
		_, err = records.EnqueueID(ctx, tx, catchUp)
		return err
	})
	for _, owned := range []struct {
		root, child string
		state       supervise.ClaimState
	}{{parkedRoot, parkedChild, supervise.StateIdle}, {lingeringRoot, lingeringChild, supervise.StateQueued}} {
		owner := observedClaim(t, owned.root, owned.root, claim.RoleArchitect, owned.state)
		owner.GivenEntry = 3
		if _, err := r.claims.PutClaim(ctx, owner); err != nil {
			t.Fatalf("write the claim %s: %v", owner.Token, err)
		}
		if _, err := r.pool.Exec(ctx, `update step_starts set claim = $1 where issue = $2 and run = 'open'`, owner.Token, owned.child); err != nil {
			t.Fatalf("give the step of %s to its root's architect: %v", owned.child, err)
		}
	}
	if _, err := r.pool.Exec(ctx, `update claims set step_at = now() + interval '1 hour' where issue = $1`, waiting); err != nil {
		t.Fatalf("make a step of %s the last move of its tree: %v", waiting, err)
	}
	if _, err := r.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, awaits_pod_since)
		values ('supervise', 'LEGION-301', '{"op": "start", "tree": "LEGION-300", "role": "planner", "generation": 1}', 1, $1, 'waits for its pod', $2)`,
		observedAt.Add(time.Hour), opened); err != nil {
		t.Fatalf("queue a start that waits for its pod: %v", err)
	}
}

type routeStatement struct {
	sql       string
	args      []any
	admission bool
}

type routeTrace struct {
	mu   sync.Mutex
	sent []routeStatement
}

func (r *routeTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.keep(data.SQL, data.Args)
	return ctx
}

func (*routeTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *routeTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		r.keep(query.SQL, query.Arguments)
	}
	return ctx
}

func (*routeTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*routeTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *routeTrace) keep(sql string, args []any) {
	admission := slices.ContainsFunc(claimsCallers(), func(frame string) bool {
		return strings.HasSuffix(frame, "/blockers.JudgeAdmissionUnder")
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, routeStatement{sql: sql, args: slices.Clone(args), admission: admission})
}

func (r *routeTrace) take() []routeStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

func rowsScanned(t *testing.T, plan json.RawMessage) float64 {
	t.Helper()
	var rows float64
	for _, node := range pgplan.Nodes(t, plan) {
		if node.Relation != "" && node.Type != "Bitmap Index Scan" {
			rows += (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck) * node.Loops
		}
	}
	return rows
}

type routeReads struct {
	issue, admission map[string]float64
}

func (r *observedRig) recordReads(t *testing.T, keys ...string) routeReads {
	t.Helper()
	ctx := context.Background()
	trace := &routeTrace{}
	traced, err := store.OpenGated(ctx, r.pool.Config().ConnString(), pg.Gate{}, trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	defer traced.Close()
	testpg.ForProject(traced.Pool())
	src := *r.src
	src.store = traced
	snapshot := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	reads := routeReads{issue: map[string]float64{}, admission: map[string]float64{}}
	for _, key := range keys {
		trace.take()
		if err := store.TransactWith(ctx, traced.Pool(), snapshot, func(ctx context.Context, tx pgx.Tx) error {
			state, err := src.Record(ctx, tx, key)
			if _, answered := state.Issues[key]; err == nil && !answered {
				t.Errorf("the record route answers no %s", key)
			}
			return err
		}); err != nil {
			t.Fatalf("read the record of %s: %v", key, err)
		}
		sent := trace.take()
		if err := store.TransactWith(ctx, r.pool, snapshot, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
				return fmt.Errorf("plan the small tables as large ones: %w", err)
			}
			for _, statement := range sent {
				if text := strings.TrimSpace(statement.sql); !strings.HasPrefix(text, "select") && !strings.HasPrefix(text, "with") {
					continue
				}
				var raw []byte
				if err := tx.QueryRow(ctx, "explain (analyze, timing off, format json) "+statement.sql, statement.args...).Scan(&raw); err != nil {
					return fmt.Errorf("explain %s: %w", statement.sql, err)
				}
				of := reads.issue
				if statement.admission {
					of = reads.admission
				}
				of[key+": "+strings.Join(strings.Fields(statement.sql), " ")] += rowsScanned(t, pgplan.OnePlan(t, raw))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return reads
}

func (r *observedRig) addTrees(t *testing.T, first, last int, closed bool) {
	t.Helper()
	ctx := context.Background()
	for _, table := range []struct{ name, issue, set, closed string }{
		{name: "issues", issue: "key", set: `'{}'`, closed: `'{"phase": "done", "status": "done", "dispatch_status": "done", "held_from": null, "hold_reason": null}'`},
		{name: "issue_plans", issue: "issue", set: `'{}'`},
		{name: "plan_tasks", issue: "issue", set: `'{}'`, closed: `'{"state": "done", "hold_reason": ""}'`},
		{name: "retained_task_roles", issue: "issue", set: `'{}'`},
		{name: "step_starts", issue: "issue", set: `'{"declared_wait": null}'`, closed: `'{"run": "ended"}'`},
		{name: "phases", issue: "issue", set: `'{}'`},
		{name: "claims", issue: "issue", set: `'{}'`, closed: `'{"state": "queued"}'`},
		{name: "tree_lifecycles", issue: "tree", set: `'{}'`},
		{name: "design_gates", issue: "issue", set: `'{}'`},
		{name: "experiment_assignments", issue: "issue_key", set: `'{}'`},
		{name: "goal_checks", issue: "issue", set: `'{}'`},
		{name: "production_checks", issue: "issue", set: `'{}'`},
		{name: "outbox", issue: "issue", set: `jsonb_build_object('id', nextval('outbox_id_seq'))`},
	} {
		set := table.set
		if closed && table.closed != "" {
			set += " || " + table.closed
		}
		var into, from string
		if err := r.pool.QueryRow(ctx, `select string_agg(quote_ident(attname), ', ' order by attnum), string_agg('made.' || quote_ident(attname), ', ' order by attnum)
			from pg_attribute where attrelid = $1::text::regclass and attnum > 0 and not attisdropped and attgenerated = ''`, table.name).Scan(&into, &from); err != nil {
			t.Fatalf("read the columns of %s: %v", table.name, err)
		}
		added, err := r.pool.Exec(ctx, fmt.Sprintf(`with copied as materialized (select * from %[1]s where %[4]s ~ '^LEGION-30[0-9]$')
			insert into %[1]s (%[2]s) select %[3]s from copied cross join generate_series($1::int, $2::int) n
			cross join lateral jsonb_populate_record(null::%[1]s, replace(replace(to_jsonb(copied)::text, 'LEGION-30', 'LEGION-' || 1000 + n),
				'legion-30', 'legion-' || 1000 + n)::jsonb || %[5]s) made`, table.name, into, from, table.issue, set), first, last)
		if err != nil {
			t.Fatalf("copy the %s of LEGION-300's tree: %v", table.name, err)
		}
		if added.RowsAffected() < int64(last-first+1) {
			t.Fatalf("copied %d rows of %s for %d trees, want one or more a tree", added.RowsAffected(), table.name, last-first+1)
		}
	}
	if _, err := r.pool.Exec(ctx, "analyze"); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyTheAdmissionOfTheRecordRouteReadsMoreInALargerProject(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	r.seedRecordFields(t)
	const closed = "LEGION-10010"
	keys := []string{"LEGION-300", "LEGION-302", "LEGION-100", parkedChild, "LEGION-7", closed}
	r.addTrees(t, 1, 40, true)
	before := r.recordReads(t, keys...)
	r.addTrees(t, 41, 65, true)
	r.addTrees(t, 66, 90, false)
	after := r.recordReads(t, keys...)
	for _, statement := range slices.Sorted(maps.Keys(after.issue)) {
		if rows, sent := before.issue[statement]; !sent || after.issue[statement] > rows {
			t.Errorf("with 50 more trees a statement outside the admission reads %.0f rows, want no more than the %.0f of before: %.400s", after.issue[statement], rows, statement)
		}
	}
	for _, statement := range slices.Sorted(maps.Keys(after.admission)) {
		if grown := after.admission[statement] - before.admission[statement]; grown != 0 {
			t.Logf("the admission reads %.0f rows where it read %.0f: %.200s", after.admission[statement], before.admission[statement], statement)
		}
	}
	if total(after.admission) <= total(before.admission) {
		t.Errorf("the admission reads %.0f rows with 50 more trees and %.0f before, so the added trees do not reach what the project reads", total(after.admission), total(before.admission))
	}
}

func total(reads map[string]float64) float64 {
	var rows float64
	for _, read := range reads {
		rows += read
	}
	return rows
}

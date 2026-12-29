package main

import (
	"context"
	_ "embed"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

//go:embed obsolete_holds_precheck.sql
var obsoleteHoldsPrecheck string

type stopClass struct {
	name      word
	migration string
	means     word
	issues    string
}

const obsoleteHolds = "obsolete_holds"

var stopClasses = []stopClass{
	{"wait.legacy_agent", "", "a running task waits for its agent and names no start that is owed",
		`select p.issue from plan_tasks p join issues i on i.key = p.issue and i.generation = p.generation
			where p.state = 'running' and p.step_wait = 'agent' and p.agent_wait_effect = 0`},
	{"claim.suspended.operator", "suspension_removed", "the migration queues an agent that a person stopped",
		`select issue from claims where state = 'suspended' and suspended_by = 'operator'`},
	{"claim.suspended.controller", "suspension_removed", "the migration queues an agent that the controller stopped",
		`select issue from claims where state = 'suspended' and suspended_by = 'controller'`},
	{"claim.suspended.kept_phase_task", "claim_suspension_removed", "the new daemon retires the phase task that the suspension kept",
		`select c.issue from claims c join pending_task_deliveries d on d.claim_token = c.token
			where c.state = 'suspended' and d.phase <> '' and c.suspended_by in ('operator', 'controller', 'released', 'project_release')`},
	{"claim.retired.stop_marked", "stop_rule_marks_removed", "the migration queues an agent whose stop is marked",
		`select issue from claims where state = 'retired' and retired_at_write_mark > 0`},
	{"claim.retired.start_outlived", "stop_rule_marks_removed", "a start that the stop refused can run again",
		`select o.issue from outbox o join claims c on c.issue = o.issue and c.role = o.payload->>'role'
			and coalesce(o.payload->>'claim', 'legion-' || c.project || '-' || lower(c.issue) || '-' || c.role) = c.token
			where o.kind = 'supervise' and o.payload->>'op' = 'start'
			and c.state = 'retired' and c.retired_at_write_mark > 0 and o.write_mark <= c.retired_at_write_mark`},
	{"hold.person", obsoleteHolds, "a hold for a person ends and its step starts again",
		`select i.key from issues i
			where i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'
			and i.phase = 'held' and coalesce(i.hold_reason, '') in ('', 'escalated')
		union all
		select t.issue from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
			where i.issue_state not in ('done', 'verifying') and i.phase not in ('done', 'verifying') and i.status <> 'done'
			and t.state = 'held' and t.hold_reason in ('', 'escalated')`},
}

func (c *check) stops(ctx context.Context) (word, error) {
	conn, err := c.copies.connect(ctx, untouched)
	if err != nil {
		return "", err
	}
	defer hangUp(ctx, conn)
	if _, err := conn.Exec(ctx, "set default_transaction_read_only = on"); err != nil {
		return "", err
	}
	rows, err := conn.Query(ctx, "select key, status = any($1::text[]) from issues", record.OutOfWorkflowStatuses)
	if err != nil {
		return "", err
	}
	parked := map[string]bool{}
	var key string
	var out bool
	if _, err := pgx.ForEachRow(rows, []any{&key, &out}, func() error {
		parked[key] = out
		return nil
	}); err != nil {
		return "", err
	}
	judged, skipped := 0, 0
	for _, class := range stopClasses {
		if class.migration != "" && !c.pendingNamed(class.migration) {
			skipped++
			c.report.note("%s: skipped, the store already has the migration %s", class.name, word(class.migration))
			continue
		}
		judged++
		rows, err := conn.Query(ctx, class.issues)
		if err != nil {
			return "", err
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return "", err
		}
		c.stopCount(class.name, class.means, keys, parked)
	}
	if err := c.rememberStopped(ctx, conn); err != nil {
		return "", err
	}
	if !c.pendingNamed(obsoleteHolds) {
		skipped++
		c.report.note("obsolete_holds_precheck: skipped, the store already has the migration %s", word(obsoleteHolds))
		return say("%d classes judged, %d skipped", judged, skipped), nil
	}
	conditions, err := conn.Query(ctx, obsoleteHoldsPrecheck)
	if err != nil {
		return "", err
	}
	var condition string
	var count int64
	var keys []string
	_, err = pgx.ForEachRow(conditions, []any{&condition, &count, &keys}, func() error {
		judged++
		c.stopCount("obsolete_holds_precheck", c.report.names.condition(condition), slices.Clone(keys), parked)
		return nil
	})
	return say("%d classes judged, %d skipped", judged, skipped), err
}

func (c *check) rememberStopped(ctx context.Context, conn *pgx.Conn) error {
	c.stopped = map[string]string{}
	for _, stop := range []struct{ migration, claims string }{
		{"claim_suspension_removed", "select token, issue from claims where state = 'suspended' and suspended_by in ('operator', 'controller')"},
		{"stop_rule_marks_removed", "select token, issue from claims where state = 'retired' and retired_at_write_mark > 0"},
	} {
		if !c.pendingNamed(stop.migration) {
			continue
		}
		rows, err := conn.Query(ctx, stop.claims)
		if err != nil {
			return err
		}
		var token, issue string
		if _, err := pgx.ForEachRow(rows, []any{&token, &issue}, func() error {
			c.stopped[token] = issue
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func (c *check) stopCount(name, means word, keys []string, parked map[string]bool) {
	if len(keys) == 0 {
		return
	}
	in, out := issues{}, issues{}
	inside, outside := 0, 0
	for _, key := range keys {
		if parked[key] {
			outside++
			out.add(key)
		} else {
			inside++
			in.add(key)
		}
	}
	line := say("%s: %d in the workflow%s, %d out of it%s", name, inside, bracketed(in), outside, bracketed(out))
	if inside == 0 {
		c.report.note("%s: %s", line, means)
		return
	}
	c.report.findNamed(in.sorted(), say("%s: %s, so settle it before the stop", line, means))
}

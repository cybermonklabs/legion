package main

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

const outcomesTable = "base_merge_read_outcomes"

const (
	countOutcomes = `select outcome, count(*), count(distinct outbox_id) from base_merge_read_outcomes group by outcome order by outcome`

	countWritten = `select pull->>'outcome', count(*) from outbox cross join jsonb_array_elements(payload->'pulls') as pull
		where kind = 'base_merge_read' and pull ? 'outcome' group by 1 order by 1`

	countQueued = `select kind, count(*) from outbox where kind in ('base_merge_read', 'base_recheck', 'base_settlement') group by kind order by kind`

	readOwed = `with targets as (
			select payload->>'branch' as branch, lower(pull->>'repo') as repo, (pull->>'number')::int as number, (pull->>'fence')::timestamptz as fence
			from outbox cross join jsonb_array_elements(payload->'pulls') as pull
			where kind = 'base_merge_read' and coalesce(pull->>'outcome', '') = '' %s)
		select coalesce(max(p.issue), ''), bool_or(coalesce(p.state = 'open' and p.base = t.branch and p.merge_read_fence = t.fence
			and p.state_read_at <= t.fence, false))
		from targets t left join pull_requests p on lower(p.repo) = t.repo and p.number = t.number
		group by t.repo, t.number order by t.repo, t.number`

	notAnswered = `and not exists (select from base_merge_read_outcomes o where o.outbox_id = outbox.id
			and o.repo = pull->>'repo' and o.number = (pull->>'number')::int)`
)

type baseReads struct {
	stands                 bool
	table, written, queued map[string]int64
	requests               int64
	current, stale         int64
	owed                   issues
}

func (b *baseReads) empty() bool {
	return b == nil || len(b.table)+len(b.written)+len(b.queued) == 0
}

func counts(ctx context.Context, conn *pgx.Conn, sql string) (map[string]int64, error) {
	rows, err := conn.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	found := map[string]int64{}
	var name string
	var count int64
	_, err = pgx.ForEachRow(rows, []any{&name, &count}, func() error {
		found[name] += count
		return nil
	})
	return found, err
}

func readBaseReads(ctx context.Context, conn *pgx.Conn) (*baseReads, error) {
	b := &baseReads{table: map[string]int64{}, owed: issues{}}
	if err := conn.QueryRow(ctx, "select to_regclass($1::text) is not null", outcomesTable).Scan(&b.stands); err != nil {
		return nil, err
	}
	answered := ""
	if b.stands {
		answered = notAnswered
		rows, err := conn.Query(ctx, countOutcomes)
		if err != nil {
			return nil, err
		}
		var outcome string
		var count, requests int64
		if _, err := pgx.ForEachRow(rows, []any{&outcome, &count, &requests}, func() error {
			b.table[outcome] = count
			return nil
		}); err != nil {
			return nil, err
		}
		if err := conn.QueryRow(ctx, "select count(distinct outbox_id) from base_merge_read_outcomes").Scan(&b.requests); err != nil {
			return nil, err
		}
	}
	var err error
	if b.written, err = counts(ctx, conn, countWritten); err != nil {
		return nil, err
	}
	if b.queued, err = counts(ctx, conn, countQueued); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, summarize(readOwed, answered))
	if err != nil {
		return nil, err
	}
	var issue string
	var current bool
	_, err = pgx.ForEachRow(rows, []any{&issue, &current}, func() error {
		if !current {
			b.stale++
			return nil
		}
		b.current++
		b.owed.add(issue)
		return nil
	})
	return b, err
}

func (b *baseReads) String() string {
	return summarize("outcomes in the table: %s; outcomes inside queued rows: %s; targets owed an answer: %d current, %d not current; queued rows: base_merge_read=%d base_recheck=%d base_settlement=%d",
		outcomeCounts(b.table), outcomeCounts(b.written), b.current, b.stale, b.queued["base_merge_read"], b.queued["base_recheck"], b.queued["base_settlement"])
}

func outcomeCounts(counts map[string]int64) string {
	return summarize("answered=%d no_answer=%d superseded=%d", counts["answered"], counts["no_answer"], counts["superseded"])
}

func total(counts map[string]int64) int64 {
	var sum int64
	for _, count := range counts {
		sum += count
	}
	return sum
}

func (c *check) readUntouchedBaseReads(ctx context.Context, conn *pgx.Conn) error {
	var err error
	if c.baseReads, err = readBaseReads(ctx, conn); err != nil {
		return err
	}
	if c.baseReads.stands {
		c.report.find(nil, "the new daemon does not know the table %s, which holds %d row(s) of %d open request(s)",
			outcomesTable, total(c.baseReads.table), c.baseReads.requests)
	}
	return nil
}

func (c *check) judgeBaseReads(ctx context.Context) (string, error) {
	before := c.baseReads
	if before.empty() {
		return "the store holds no base read", nil
	}
	c.report.note("before: %s", before)
	if c.copies.made[booted] {
		conn, err := c.copies.connect(ctx, booted)
		if err != nil {
			return "", err
		}
		defer hangUp(ctx, conn)
		after, err := readBaseReads(ctx, conn)
		if err != nil {
			return "", err
		}
		c.report.note("after:  %s", after)
	} else {
		c.report.note("after:  not counted, because the store was not migrated")
	}
	if before.current > 0 {
		c.report.find(before.owed.sorted(), "%s: %d target(s) are still owed an answer, and the new daemon never asks for them again (%d more are not current)",
			c.projects[0], before.current, before.stale)
	}
	for _, held := range []struct {
		name  string
		count int64
	}{
		{outcomesTable, total(before.table)},
		{"base_merge_read.outcome", total(before.written)},
		{"base_merge_read", before.queued["base_merge_read"]},
		{"base_recheck", before.queued["base_recheck"]},
		{"base_settlement", before.queued["base_settlement"]},
	} {
		if held.count == 0 {
			continue
		}
		at := slices.IndexFunc(c.manifest.Unread, func(rule unreadRule) bool { return rule.Name == held.name })
		switch {
		case at < 0:
			c.report.find(nil, "%s: %d stored, and no reviewed entry says what becomes of them", held.name, held.count)
		case c.manifest.Unread[at].Verdict == verdictUnsure:
			c.report.find(nil, "%s: %d stored, UNSURE: %s", held.name, held.count, c.manifest.Unread[at].Reason)
		default:
			c.report.note("%s: %d stored, %s: %s", held.name, held.count, c.manifest.Unread[at].Verdict, c.manifest.Unread[at].Reason)
		}
	}
	return summarize("%d target(s) owed an answer", before.current), nil
}

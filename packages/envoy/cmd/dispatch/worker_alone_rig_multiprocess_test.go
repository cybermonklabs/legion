//go:build multiprocess && testhooks

package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r workerAloneRig) forRow(t *testing.T, wait time.Duration) workerAloneRig {
	r.t = t
	r.ctx, r.cancel = context.WithTimeout(testwait.Context(t), wait+30*time.Second)
	return r
}

func (r *workerAloneRig) waitFor(what string, holds func() bool) {
	r.t.Helper()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if holds() {
			return
		}
		select {
		case <-r.ctx.Done():
			r.t.Fatalf("waiting for %s: %v", what, r.ctx.Err())
		case <-r.p.Exited:
			r.t.Fatalf("worker exited while waiting for %s: %v", what, r.p.Cmd.ProcessState)
		case <-tick.C:
		}
	}
}

func (r *workerAloneRig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Pool.Exec(r.ctx, query, args...); err != nil {
		r.t.Fatalf("seed worker input: %v\n%s", err, query)
	}
}

func (r *workerAloneRig) scan(query string, args []any, dest ...any) {
	r.t.Helper()
	if err := r.db.Pool.QueryRow(r.ctx, query, args...).Scan(dest...); err != nil {
		r.t.Fatalf("read worker fixture or result: %v\n%s", err, query)
	}
}

func (r *workerAloneRig) sqlBool(query string, args ...any) bool {
	r.t.Helper()
	var held bool
	r.scan(query, args, &held)
	return held
}

func (r *workerAloneRig) waitSQL(query string, args ...any) {
	r.t.Helper()
	r.waitFor(query, func() bool { return r.sqlBool(query, args...) })
}

func workerAloneSQL(query string) func(*workerAloneRig) {
	return func(r *workerAloneRig) { r.waitSQL(query) }
}

const workerAloneActor = `'{"kind":"user","id":"alice"}'`

func (r *workerAloneRig) seedIssues() {
	textversionstest.SeedIssue(r.t, r.db)
	textversionstest.Commit(r.t, r.db, func(tx pgx.Tx) {
		textversionstest.InsertIssue(r.t, tx, 2, "Uncounted tasks", "- [x] a\n- [ ] b")
		textversionstest.InsertIssue(r.t, tx, 3, "Open ask to withdraw")
	})
	r.exec(`insert into comments (issue_key, author, body) values ('ACME-1', ` + workerAloneActor + `, 'Term statistics input zqxpl.')`)
}

func (r *workerAloneRig) zzKeyFill() {
	from := time.Now()
	defer func() {
		var line string
		if err := r.db.Pool.QueryRow(context.Background(), `select format('steps %s, open %s, first start to last end %s, sum of steps %s, slowest: %s; open: %s',
			count(*), count(*) filter (where done_at is null), max(done_at) - min(started_at), sum(done_at - started_at),
			(select string_agg(table_name || ' ' || (done_at - started_at), ', ') from (select * from key_fills where started_at is not null and done_at is not null order by done_at - started_at desc limit 6) s),
			(select string_agg(table_name || ' started ' || coalesce((now() - started_at)::text, 'never'), ', ') from key_fills where done_at is null)) from key_fills`).Scan(&line); err != nil {
			line = err.Error()
		}
		r.t.Errorf("zz key fill waited %s: %s", time.Since(from).Round(time.Millisecond), line)
	}()
	r.waitSQL(`select count(*) > 0 and bool_and(done_at is not null) from key_fills`)
}

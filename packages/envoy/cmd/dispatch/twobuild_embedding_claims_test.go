//go:build twobuild

package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The statements the release before migration 20261217104500 claims, renews and retries pending
// rows of embeddings with, as its queue sends them (embedqueue/queue.go and claim.go of 8a83649a),
// its helpers' text written out: each moves next_attempt_at, which is the claim itself.
// previousClaimWindow is that release's claimWindow.
const (
	previousClaimStatement = `
		with head as (
			select kind, id, (text_snapshot !~ '[^[:space:]]') as nothing from embeddings
			where embedded_hash is distinct from content_hash
			  and next_attempt_at <= now()
			  and not dead
			order by next_attempt_at, kind, id
			limit $1
			for update skip locked
		),
		settled as (
			update embeddings e set embedding = null, embedded_hash = e.content_hash, model = $3::text, embedded_at = now(),
			    attempt_count = 0, confirmed_failures = 0, dead = false, dead_model = null, next_attempt_at = now()
			from head where head.nothing and e.kind = head.kind and e.id = head.id
			returning e.kind, e.id
		),
		claimed as (
			update embeddings e set next_attempt_at = now() + $2
			from head where not head.nothing and e.kind = head.kind and e.id = head.id
			returning e.kind, e.id, e.text_snapshot, e.content_hash, e.attempt_count, e.confirmed_failures
		)
		select false, kind, id, text_snapshot, content_hash, attempt_count, confirmed_failures from claimed
		union all
		select true, kind, id, '', '', 0, 0 from settled`
	previousRenewalStatement = `
		update embeddings e set next_attempt_at = now() + $4
		from unnest($1::text[], $2::text[], $3::text[]) as v(kind, id, content_hash)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash`
	previousRetryStatement = `
		update embeddings e
		set attempt_count = v.attempts, confirmed_failures = v.confirmed_failures,
		    next_attempt_at = v.next_attempt_at, dead = v.dead,
		    dead_model = case when v.dead then $8::text end
		from unnest($1::text[], $2::text[], $3::text[], $4::int[], $5::int[], $6::timestamptz[], $7::bool[])
		  as v(kind, id, content_hash, attempts, confirmed_failures, next_attempt_at, dead)
		where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash`
	previousClaimWindow = 2 * time.Minute
)

// rollRows is how many pending rows TestARollsTwoBuildsClaimNoPendingRowTogetherAndLoseNone stages,
// and rollHeld how many of them each claim of this build takes.
const (
	rollRows = 12
	rollHeld = 6
)

// During a roll the release before claims pending rows through next_attempt_at and this build
// claims them in embeddings_claims (migration 20261217104500). On a database the two builds
// migrated in production's order, twelve rows are pending, every other one holding the vector of an
// earlier text. This build claims six; the release before's claim of twelve then claims the six
// others alone: its update of each row this build holds writes nothing (embeddings_claim_held), so
// such a row keeps its version and is no claim of that release's. Neither build then claims a row
// again: this build honours the next_attempt_at the release before set, and the release before's
// claim of this build's rows writes nothing again. That release's renewal and its late retry of
// this build's rows write nothing to them either. Once both builds' claims lapse, this build claims
// six and the release before the six others: every row is claimed, none by both.
func TestARollsTwoBuildsClaimNoPendingRowTogetherAndLoseNone(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	database := laneDatabaseAfter(t, build, twoBuildCurrentBeside(t, build))
	ctx := testwait.Context(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// The lane's database holds the embeddings of the rows the earlier build's seed wrote
	// (laneDatabase), and how many of them are still pending in the template varies with the boots
	// that made it. The claims below take the oldest pending rows, so every pending row of the lane
	// is settled first; the row staged here, older than any the roll stages, stands for one the
	// template left pending, so the settle is tested whatever the template holds.
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, next_attempt_at)
		values ('comment', 'lane-left', 'A text the template left unembedded', 'lane-left', '2019-01-01')`)
	exec(`update embeddings set embedded_hash = content_hash where embedded_hash is distinct from content_hash and not dead`)
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embeddings where embedded_hash is distinct from content_hash and not dead`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("the lane's database holds %d pending rows (%v) before the test stages its own, want none", pending, err)
	}
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, next_attempt_at)
		select 'comment', 'roll-' || lpad(n::text, 2, '0'), 'Text ' || n, 'new-' || lpad(n::text, 2, '0'),
		       case when n % 2 = 0 then 'old-' || n end,
		       case when n % 2 = 0 then ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector end,
		       case when n % 2 = 0 then 'first' end,
		       case when n % 2 = 0 then now() end,
		       '2020-01-01'::timestamptz + make_interval(secs => n)
		from generate_series(1, $1::int) n`, rollRows)
	all := make([]string, rollRows)
	for n := range all {
		all[n] = fmt.Sprintf("roll-%02d", n+1)
	}

	current := func(limit int) []string {
		t.Helper()
		claimed, err := embedqueue.ClaimPendingForTest(ctx, database, limit)
		if err != nil {
			t.Fatalf("this build's claim: %v", err)
		}
		ids := make([]string, len(claimed))
		for i, row := range claimed {
			ids[i] = row[1]
		}
		slices.Sort(ids)
		return ids
	}
	previous := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, previousClaimStatement, rollRows, previousClaimWindow, "dev:previous")
		if err != nil {
			t.Fatalf("the release before's claim: %v", err)
		}
		ids, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var settled bool
			var kind, id, text, hash string
			var attempts, failures int
			if err := row.Scan(&settled, &kind, &id, &text, &hash, &attempts, &failures); err != nil {
				return "", err
			}
			if settled {
				return "", fmt.Errorf("the release before's claim settled %s, which has a text to embed", id)
			}
			return id, nil
		})
		if err != nil {
			t.Fatalf("the release before's claim: %v", err)
		}
		slices.Sort(ids)
		return ids
	}

	held := current(rollHeld)
	if want := all[:rollHeld]; !slices.Equal(held, want) {
		t.Fatalf("this build claimed %v, want the six oldest %v", held, want)
	}
	versions := rollVersions(t, database, held)
	if taken := previous(); !slices.Equal(taken, rollOthers(all, held)) {
		t.Fatalf("beside this build's claims the release before claimed %v, want the six rows this build does not hold %v", taken, rollOthers(all, held))
	}
	requireRollVersions(t, database, "the release before's claim", versions)
	if again := current(rollRows); len(again) != 0 {
		t.Fatalf("this build claimed %v again, want none: the release before holds its rows through next_attempt_at", again)
	}
	if again := previous(); len(again) != 0 {
		t.Fatalf("the release before claimed %v again, want none", again)
	}
	requireRollVersions(t, database, "the release before's second claim", versions)

	kinds, ids, hashes := rollColumns(held)
	exec(previousRenewalStatement, kinds, ids, hashes, previousClaimWindow)
	requireRollVersions(t, database, "the release before's renewal", versions)
	attempts, failures, due, dead := make([]int32, len(held)), make([]int32, len(held)), make([]time.Time, len(held)), make([]bool, len(held))
	for i := range held {
		attempts[i], due[i] = 1, time.Now().Add(time.Hour)
	}
	exec(previousRetryStatement, kinds, ids, hashes, attempts, failures, due, dead, "dev:previous")
	requireRollVersions(t, database, "the release before's late retry", versions)

	exec(`update embeddings_claims set claimed_until = now() - interval '1 second' where starts_with(id, 'roll-')`)
	exec(`update embeddings set next_attempt_at = now() - interval '1 second' where starts_with(id, 'roll-')`)
	mine, theirs := current(rollHeld), previous()
	if len(mine) != rollHeld || !slices.Equal(theirs, rollOthers(all, mine)) {
		t.Fatalf("once both builds' claims lapsed this build claimed %v and the release before %v, want six and the six others", mine, theirs)
	}
}

// rollOthers is the ids of all that ids does not name, in order.
func rollOthers(all, ids []string) []string {
	return slices.DeleteFunc(slices.Clone(all), func(id string) bool { return slices.Contains(ids, id) })
}

// rollColumns is the kind, id and content_hash of each staged row ids names, the columns the
// release before's renewal and retry match a row by.
func rollColumns(ids []string) (kinds, rowIDs, hashes []string) {
	for _, id := range ids {
		kinds = append(kinds, "comment")
		rowIDs = append(rowIDs, id)
		hashes = append(hashes, "new-"+id[len("roll-"):])
	}
	return kinds, rowIDs, hashes
}

// rollVersions is the version, ctid and xmin, of each staged row ids names: a row whose version is
// unchanged was written nothing, so PostgreSQL inserted it into no index, HNSW or other.
func rollVersions(t *testing.T, database *store.Store, ids []string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id, ctid::text || ' ' || xmin::text from embeddings where kind = 'comment' and id = any($1::text[])`, ids)
	if err != nil {
		t.Fatal(err)
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil {
		t.Fatal(err)
	}
	versions := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		versions[pair[0]] = pair[1]
	}
	return versions
}

// requireRollVersions fails t unless each row of before keeps its version after what.
func requireRollVersions(t *testing.T, database *store.Store, what string, before map[string]string) {
	t.Helper()
	if after := rollVersions(t, database, slices.Collect(maps.Keys(before))); !maps.Equal(after, before) {
		t.Fatalf("%s wrote rows this build holds: their versions went from %v to %v, want them unwritten", what, before, after)
	}
}

package oauthstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// refreshSweepCandidatesSeed writes the 1,000 candidates of each family size, $1 the time the
// bands of expiries count from: a family of one row per candidate, never rotated, in band 1; the
// first 99 rows of each of eleven 100-row families (ten of them for the eleventh) in band 2; and
// the first 1,000 rows of the 10,000-row family in band 3. Every row of the two larger sizes is
// rotated, active with its grace past. The three sizes' i-th candidates are inserted side by side.
const refreshSweepCandidatesSeed = `insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
select format('c-%s-%s', lpad(i::text, 4, '0'), s.size), r.request_id,
       jsonb_build_object('pad', repeat('x', 700)), true, r.grace,
       $1::timestamptz + s.band * interval '24 hours' + i * interval '1 second'
from generate_series(1, 1000) i
cross join lateral (values (1, 1), (100, 2), (10000, 3)) s(size, band)
cross join lateral (select case s.size
    when 1 then format('f1-%s', lpad(i::text, 4, '0'))
    when 100 then format('f100-%s', lpad(((i - 1) / 99 + 1)::text, 2, '0'))
    else 'f10000' end request_id,
  case s.size when 1 then null
    when 100 then now() - (100 - ((i - 1) % 99 + 1)) * interval '15 minutes'
    else now() - (10000 - i) * interval '15 minutes' end grace) r
order by i, s.size`

// refreshSweepRestSeed writes the rest of each 100-row and the 10,000-row family in band 4, after
// every candidate, $1 as above: each row rotated, active with its grace past, but the family's
// last, its successor, which is never rotated.
const refreshSweepRestSeed = `insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
select format('h-%s-%s', f.request_id, lpad(j::text, 5, '0')), f.request_id,
       jsonb_build_object('pad', repeat('x', 700)), true,
       case when j < f.size then now() - (f.size - j) * interval '15 minutes' end,
       $1::timestamptz + 4 * interval '24 hours' + j * interval '1 second'
from (select format('f100-%s', lpad(n::text, 2, '0')) request_id, 100 size, case when n = 11 then 11 else 100 end first
        from generate_series(1, 11) n
      union all select 'f10000', 10000, 1001) f
cross join generate_series(f.first, f.size) j
order by j, f.request_id`

// TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsThanForOneOf100 holds the refresh
// sweep's two statements to reading no more for a candidate the larger its family is. The fixture
// holds 1,000 families of one row (a never-rotated token), eleven families of 100 rows and one of
// 10,000, each as rotation leaves it: every rotated row active with its grace past, and one
// successor never rotated. Each size gives 1,000 candidates, the oldest rows, in a band of
// expiries of its own (bands 1, 2 and 3), and the three sizes' i-th candidates are inserted side
// by side, so the candidates of each size lie on the same heap pages and primary-key leaves and a
// call's reads differ only by what it reads of the families. The rest of each family's rows
// expire in band 4, after every candidate. Each request is padded to 700 bytes, so a heap page
// holds about ten rows. The table's autovacuum is off, so no vacuum changes the pages the test
// measures while it runs.
//
// For each size the test runs, measured under each plan-cache mode (the custom and the generic
// plan), the candidates statement from the start of the size's band and the delete over the 1,000
// candidates it answers. Each candidate of the two larger sizes is past its grace and its family's
// successor is redeemable, so the delete checks each one's family and keeps it; the test holds the
// fixture to that check running once per candidate. It fails where a plan reads
// oauth_refresh_tokens with no index condition, or where a call over the 10,000-row family reads
// more shared blocks than the same call over the 100-row families. As the control it measures the
// rule's own delete (refreshDeleteByTheRule) over the same candidates, whose family check reads
// every active row of the candidate's family, and holds it to failing that comparison under each
// mode, so the comparison is one that can fail.
func TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsThanForOneOf100(t *testing.T) {
	ctx := context.Background()
	_, pool := newStore(t)
	asOwner(t, ctx, pool, `alter table oauth_refresh_tokens set (autovacuum_enabled = false)`)
	var base time.Time
	if err := pool.QueryRow(ctx, `select now() + interval '30 days'`).Scan(&base); err != nil {
		t.Fatalf("read the time the bands count from: %v", err)
	}
	for _, seed := range []string{refreshSweepCandidatesSeed, refreshSweepRestSeed} {
		if _, err := pool.Exec(ctx, seed, base); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	asOwner(t, ctx, pool, `analyze oauth_refresh_tokens`)

	const (
		candidates = "sweepRefreshCandidates"
		deletion   = "sweepRefreshDelete"
		byTheRule  = "refreshDeleteByTheRule"
	)
	type call struct {
		statement, mode string
		size            int
	}
	type measured struct {
		blocks, ms float64
		plan       json.RawMessage
	}
	calls := map[call]measured{}
	measure := func(c call, statement explaintest.Statement) {
		t.Helper()
		plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, pool, statement, c.mode, "json"))
		label := fmt.Sprintf("%s over families of %d rows under %s", c.statement, c.size, c.mode)
		if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "oauth_refresh_tokens"); len(unkeyed) > 0 {
			t.Errorf("%s reads oauth_refresh_tokens with no index condition %v:\n%s", label, unkeyed, explaintest.Outline(t, plan))
		}
		var top struct {
			ActualTotalTime float64 `json:"Actual Total Time"`
		}
		if err := json.Unmarshal(plan, &top); err != nil {
			t.Fatalf("%s: decode the top node's time: %v", label, err)
		}
		node := explaintest.Nodes(t, plan)[0]
		m := measured{blocks: node.SharedHitBlocks + node.SharedReadBlocks, ms: top.ActualTotalTime, plan: plan}
		calls[c] = m
		t.Logf("%s: %.0f shared blocks in %.3f ms (the top node's actual total time); index scans %v\n%s",
			label, m.blocks, m.ms, explaintest.IndexScans(t, plan), explaintest.Outline(t, plan))
	}

	sizes := []struct{ size, band int }{{1, 1}, {100, 2}, {10000, 3}}
	for _, family := range sizes {
		cursor := base.Add(time.Duration(family.band) * 24 * time.Hour)
		for _, mode := range explaintest.PlanCacheModes {
			measure(call{candidates, mode, family.size},
				explaintest.Statement{SQL: oauthstore.SweepRefreshCandidates, Args: []any{1000, cursor, ""}})
		}

		rows, err := pool.Query(ctx, oauthstore.SweepRefreshCandidates, 1000, cursor, "")
		if err != nil {
			t.Fatalf("read the candidates of band %d: %v", family.band, err)
		}
		signatures, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var (
				signature string
				expiresAt time.Time
			)
			err := row.Scan(&signature, &expiresAt)
			return signature, err
		})
		if err != nil {
			t.Fatalf("read the candidates of band %d: %v", family.band, err)
		}
		suffix := fmt.Sprintf("-%d", family.size)
		if i := slices.IndexFunc(signatures, func(s string) bool { return !strings.HasSuffix(s, suffix) }); len(signatures) != 1000 || i >= 0 {
			t.Fatalf("band %d's candidates are %d rows, the first not ending in %q at %d: the fixture does not give the families of %d rows 1,000 candidates in a band of their own",
				family.band, len(signatures), suffix, i, family.size)
		}

		for _, mode := range explaintest.PlanCacheModes {
			measure(call{deletion, mode, family.size},
				explaintest.Statement{SQL: oauthstore.SweepRefreshDelete, Args: []any{signatures}})
			measure(call{byTheRule, mode, family.size},
				explaintest.Statement{SQL: refreshDeleteByTheRule, Args: []any{signatures}})
			if family.size == 1 {
				continue
			}
			plan := calls[call{deletion, mode, family.size}].plan
			if !slices.ContainsFunc(explaintest.Nodes(t, plan), func(n explaintest.Node) bool {
				return n.Relation == "oauth_refresh_tokens" && n.Loops == 1000
			}) {
				t.Fatalf("%s's %s plan over families of %d rows runs no read of oauth_refresh_tokens 1,000 times, so the fixture does not make it check each candidate's family:\n%s",
					deletion, mode, family.size, explaintest.Outline(t, plan))
			}
		}
	}

	var table strings.Builder
	fmt.Fprintf(&table, "%-22s %-18s %6s %8s %10s", "statement", "plan_cache_mode", "family", "blocks", "ms")
	for _, statement := range []string{candidates, deletion, byTheRule} {
		for _, mode := range explaintest.PlanCacheModes {
			for _, family := range sizes {
				m := calls[call{statement, mode, family.size}]
				fmt.Fprintf(&table, "\n%-22s %-18s %6d %8.0f %10.3f", statement, mode, family.size, m.blocks, m.ms)
			}
		}
	}
	t.Logf("shared blocks and time of each call:\n%s", table.String())

	// requireNoMoreBlocks fails tb where statement's call under mode over the 10,000-row family
	// read more shared blocks than its call over the 100-row families.
	requireNoMoreBlocks := func(tb testing.TB, statement, mode string) {
		tb.Helper()
		small, large := calls[call{statement, mode, 100}], calls[call{statement, mode, 10000}]
		if large.blocks > small.blocks {
			tb.Errorf("%s's %s plan read %.0f shared blocks for 1,000 candidates of the 10,000-row family and %.0f for 1,000 of the 100-row families; want no more for the larger family\n10,000-row family:\n%s\n100-row families:\n%s",
				statement, mode, large.blocks, small.blocks, explaintest.Outline(tb, large.plan), explaintest.Outline(tb, small.plan))
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		requireNoMoreBlocks(t, candidates, mode)
		requireNoMoreBlocks(t, deletion, mode)
		explaintest.RequireControlFails(t, byTheRule+"'s "+mode+" plan", "the control",
			"a family check that reads a family's redeemable rows from one that reads every active row of the family",
			calls[call{byTheRule, mode, 10000}].plan,
			func(tb testing.TB) { requireNoMoreBlocks(tb, byTheRule, mode) })
	}
}

// refreshDeleteByTheRule is the refresh sweep's delete with its family check written as the rule
// reads, with the grace test GetRefreshTokenSession tests a token by (`grace_until is null or
// grace_until >= now()`). No index reads that form as one range, so the sweep runs
// oauthstore.SweepRefreshDelete, and TestTheRefreshSweepDeletesExactlyTheRowsTheRuleDeletes holds
// the sweep to deleting the same rows.
const refreshDeleteByTheRule = `delete from oauth_refresh_tokens t where signature = any($1)
	and (not t.active or t.expires_at <= now() or t.grace_until < now())
	and not exists (select 1 from oauth_refresh_tokens r where r.request_id = t.request_id
		and r.active and r.expires_at > now() and (r.grace_until is null or r.grace_until >= now()))`

// TestTheRefreshSweepDeletesExactlyTheRowsTheRuleDeletes holds the sweep to the rule its delete
// stands for (refreshDeleteByTheRule) over a table of families, each a case the rule decides: a
// family keeps every row while one of them is redeemable, and loses every row once none is. Rows
// sit on the rule's boundaries: a grace that ends at now() is still running, and an expiry at
// now() has passed. Two families hold the ended branch a retry inside the grace leaves, as
// RotateRefreshToken leaves it: the first redemption's successor, inactive and never rotated,
// which keeps neither family. One keeps its rows for the retry's own successor, and the other,
// whose retry's successor has expired, loses them. Everything runs in one transaction, so every
// statement sees the same now(). The rule's delete runs first, under a savepoint the test then
// rolls back, and must leave the rows the cases keep, or the fixture does not hold the case it
// names; Sweep must then leave the same rows. A family kept for its replay still serves it after
// the sweep: its rotated token reads as inactive with its request, and revoking the family hands
// its credential to Reused and ends every one of its rows.
func TestTheRefreshSweepDeletesExactlyTheRowsTheRuleDeletes(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	credential := newCredential(t, pool)
	var reused []string
	s.Reused = func(_ context.Context, _ pgx.Tx, id string) error {
		reused = append(reused, id)
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx = oauthstore.WithTx(ctx, tx)

	// secs is an offset from now() in seconds; a row whose grace is nil was never rotated.
	secs := func(n float64) *float64 { return &n }
	const day = 86400
	cases := []struct {
		signature, family string
		active            bool
		grace             *float64
		expiry            float64
		kept              bool
	}{
		{"rotated-old", "rotated", true, secs(-1), day, true},
		{"rotated-new", "rotated", true, nil, day, true},
		{"retrying-1", "retrying", true, secs(30), day, true},
		{"handing-over-old", "handing-over", true, secs(-3600), day, true},
		{"handing-over-mid", "handing-over", true, secs(30), day, true},
		{"grace-ends-now-revoked", "grace-ends-now", false, nil, day, true},
		{"grace-ends-now-1", "grace-ends-now", true, secs(0), day, true},
		{"inactive-beside-live-old", "inactive-beside-live", false, secs(-1), day, true},
		{"inactive-beside-live-new", "inactive-beside-live", true, nil, day, true},
		{"expired-beside-live-old", "expired-beside-live", true, nil, -1, true},
		{"expired-beside-live-new", "expired-beside-live", true, nil, day, true},
		{"retried-old", "retried", true, secs(-1), day, true},
		{"retried-ended", "retried", false, nil, day, true},
		{"retried-new", "retried", true, nil, day, true},
		{"spent-1", "spent", true, secs(-1), day, false},
		{"revoked-old", "revoked", false, secs(-1), day, false},
		{"revoked-new", "revoked", false, nil, day, false},
		{"lapsed-1", "lapsed", true, nil, -1, false},
		{"expires-now-1", "expires-now", true, nil, 0, false},
		{"head-lapsed-old", "head-lapsed", true, secs(-3600), day, false},
		{"head-lapsed-new", "head-lapsed", true, nil, -1, false},
		{"head-revoked-old", "head-revoked", true, secs(-1), day, false},
		{"head-revoked-new", "head-revoked", false, nil, day, false},
		{"in-grace-lapsed-1", "in-grace-lapsed", true, secs(30), -1, false},
		{"retried-lapsed-old", "retried-lapsed", true, secs(-1), day, false},
		{"retried-lapsed-ended", "retried-lapsed", false, nil, day, false},
		{"retried-lapsed-new", "retried-lapsed", true, nil, -1, false},
	}
	// The replayed family's rows are written through the store, so they hold a real request and
	// name the credential a revoke of the family ends.
	replayed := []string{"replayed-old", "replayed-new"}
	signatures, kept := slices.Clone(replayed), slices.Clone(replayed)
	for _, c := range cases {
		if _, err := tx.Exec(ctx, `insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
			values ($1, $2, '{}', $3, now() + make_interval(secs => $4), now() + make_interval(secs => $5))`,
			c.signature, c.family, c.active, c.grace, c.expiry); err != nil {
			t.Fatalf("seed %s: %v", c.signature, err)
		}
		signatures = append(signatures, c.signature)
		if c.kept {
			kept = append(kept, c.signature)
		}
	}
	slices.Sort(kept)
	for _, signature := range replayed {
		if err := s.CreateRefreshTokenSession(ctx, signature, "", tokenRequest(t, s, "replayed", credential)); err != nil {
			t.Fatalf("CreateRefreshTokenSession %s: %v", signature, err)
		}
	}
	if _, err := tx.Exec(ctx, `update oauth_refresh_tokens set grace_until = now() - interval '1 second' where signature = 'replayed-old'`); err != nil {
		t.Fatalf("end replayed-old's grace: %v", err)
	}

	left := func(after string) []string {
		t.Helper()
		rows, err := tx.Query(ctx, `select signature from oauth_refresh_tokens`)
		if err != nil {
			t.Fatalf("read the rows left after %s: %v", after, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the rows left after %s: %v", after, err)
		}
		slices.Sort(got)
		return got
	}
	// missing is each of want's signatures that got does not hold.
	missing := func(want, got []string) []string {
		var out []string
		for _, signature := range want {
			if !slices.Contains(got, signature) {
				out = append(out, signature)
			}
		}
		return out
	}

	if _, err := tx.Exec(ctx, `savepoint rule`); err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	if _, err := tx.Exec(ctx, refreshDeleteByTheRule, signatures); err != nil {
		t.Fatalf("the rule's delete: %v", err)
	}
	byTheRule := left("the rule's delete")
	if _, err := tx.Exec(ctx, `rollback to savepoint rule`); err != nil {
		t.Fatalf("rollback to savepoint: %v", err)
	}
	if !slices.Equal(byTheRule, kept) {
		t.Fatalf("the rule's delete left %v, where the cases keep %v; it deleted %v, which their cases keep, and kept %v, which their cases delete: the fixture does not hold the case it names",
			byTheRule, kept, missing(kept, byTheRule), missing(byTheRule, kept))
	}

	if err := s.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	bySweep := left("the sweep")
	if !slices.Equal(bySweep, byTheRule) {
		t.Errorf("the sweep left %v and the rule's delete %v: only the sweep deleted %v, and only the rule deleted %v",
			bySweep, byTheRule, missing(byTheRule, bySweep), missing(bySweep, byTheRule))
	}

	request, err := s.GetRefreshTokenSession(ctx, "replayed-old", &oauth2.DefaultSession{})
	if !errors.Is(err, oauth2.ErrInactiveToken) || request == nil || request.GetID() != "replayed" {
		id := "no request"
		if request != nil {
			id = request.GetID()
		}
		t.Fatalf("replayed-old after the sweep = (%s, %v), want its request replayed and ErrInactiveToken", id, err)
	}
	if err := s.RevokeRefreshToken(ctx, "replayed"); err != nil {
		t.Fatalf("RevokeRefreshToken: %v", err)
	}
	if !slices.Equal(reused, []string{credential}) {
		t.Errorf("Reused saw %v, want the replayed family's one credential %s", reused, credential)
	}
	var active int
	if err := tx.QueryRow(ctx, `select count(*) from oauth_refresh_tokens where request_id = 'replayed' and active`).Scan(&active); err != nil || active != 0 {
		t.Errorf("the replayed family's active rows after its revoke = %d (%v), want 0", active, err)
	}
}

// refreshSweepBranchedCandidatesSeed writes 1,000 candidates of each family size, side by side as
// refreshSweepCandidatesSeed does: the first 99 rows of each of eleven 100-row families (ten of
// them for the eleventh), and the first 1,000 rows of one 10,000-row family. Each family has
// rotated with a retry at every tenth rotation, as RotateRefreshToken leaves it: every tenth row
// is the head of a branch the retry ended, inactive and never rotated, every row up to the last
// retry (ten rows before the family's end) is inactive, and every other row is rotated with its
// grace past.
const refreshSweepBranchedCandidatesSeed = `insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
select format('b-%s-%s', lpad(i::text, 4, '0'), s.size), r.request_id,
       jsonb_build_object('pad', repeat('x', 700)), r.k > s.size - 10,
       case when r.k % 10 = 0 then null else now() - (s.size - r.k) * interval '15 minutes' end,
       now() + interval '30 days'
from generate_series(1, 1000) i
cross join (values (100), (10000)) s(size)
cross join lateral (select case s.size when 100 then format('b100-%s', lpad(((i - 1) / 99 + 1)::text, 2, '0'))
    else 'b10000' end request_id,
  case s.size when 100 then (i - 1) % 99 + 1 else i end k) r
order by i, s.size`

// refreshSweepBranchedRestSeed writes the rest of each family of refreshSweepBranchedCandidatesSeed
// the same way, ending in the family's successor, active and never rotated.
const refreshSweepBranchedRestSeed = `insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
select format('b-rest-%s-%s', f.request_id, lpad(k::text, 5, '0')), f.request_id,
       jsonb_build_object('pad', repeat('x', 700)), k > f.size - 10,
       case when k = f.size or k % 10 = 0 then null else now() - (f.size - k) * interval '15 minutes' end,
       now() + interval '30 days'
from (select format('b100-%s', lpad(n::text, 2, '0')) request_id, 100 size, case when n = 11 then 11 else 100 end first
        from generate_series(1, 11) n
      union all select 'b10000', 10000, 1001) f
cross join generate_series(f.first, f.size) k
order by k, f.request_id`

// refreshSweepLiveFamiliesSeed writes twenty other families of 1,000 rows each that never
// retried, as ordinary rotation leaves them: every rotated row active with its grace past, and one
// successor never rotated, so the table holds the active rows a live broker's does.
const refreshSweepLiveFamiliesSeed = `insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
select format('l-%s-%s', lpad(n::text, 2, '0'), lpad(k::text, 4, '0')), format('live-%s', lpad(n::text, 2, '0')),
       jsonb_build_object('pad', repeat('x', 700)), true,
       case when k < 1000 then now() - (1000 - k) * interval '15 minutes' end,
       now() + interval '30 days'
from generate_series(1, 1000) k cross join generate_series(1, 20) n
order by k, n`

// refreshDeleteReadingEndedBranches is a refresh sweep delete whose family check tests active only
// as text, which no index condition can carry, so whatever index it reads it reads every row of
// the family that is never rotated or in its grace, the inactive heads of ended branches among
// them. Its offset 0 keeps the check a subplan run for each candidate, so the planner cannot read
// the families once into a hash.
const refreshDeleteReadingEndedBranches = `delete from oauth_refresh_tokens t where signature = any($1)
	and (not t.active or t.expires_at <= now() or t.grace_until < now())
	and not exists (select 1 from oauth_refresh_tokens r where r.request_id = t.request_id
		and coalesce(r.grace_until, 'infinity') >= now() and r.active::text = 'true' and r.expires_at > now() offset 0)`

// TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsWithEndedBranchesThanForOneOf100 holds
// the refresh sweep's delete to reading no more for a candidate the larger its family is when the
// family's client has retried refreshes. A token redeemed again inside its grace makes
// RotateRefreshToken end every other row of the family, so the successor the first redemption
// wrote stays in the family inactive and never rotated, one row for each retry, for as long as the
// family keeps a redeemable row. The fixture gives a family of 100 rows and one of 10,000 the same
// rate of retries, one in ten rotations, so the larger family holds 999 such rows and the smaller
// 9, and takes 1,000 candidates of each size; twenty other families that never retried hold the
// table's other active rows. It fails where the delete reads oauth_refresh_tokens with no index
// condition, or where its call over the 10,000-row family reads more shared blocks than the same
// call over the 100-row families. The control is refreshDeleteReadingEndedBranches, held to
// failing that comparison under each mode, so the comparison is one that can fail.
func TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsWithEndedBranchesThanForOneOf100(t *testing.T) {
	ctx := context.Background()
	_, pool := newStore(t)
	asOwner(t, ctx, pool, `alter table oauth_refresh_tokens set (autovacuum_enabled = false)`)
	for _, seed := range []string{refreshSweepBranchedCandidatesSeed, refreshSweepBranchedRestSeed, refreshSweepLiveFamiliesSeed} {
		if _, err := pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	asOwner(t, ctx, pool, `analyze oauth_refresh_tokens`)
	var ended100, ended10000 int
	if err := pool.QueryRow(ctx, `select count(*) filter (where request_id = 'b100-01'), count(*) filter (where request_id = 'b10000')
		from oauth_refresh_tokens where not active and grace_until is null`).Scan(&ended100, &ended10000); err != nil {
		t.Fatalf("count the ended branches: %v", err)
	}
	if ended100 != 9 || ended10000 != 999 {
		t.Fatalf("the families hold %d and %d ended branches, want 9 and 999: the fixture does not hold the case it names", ended100, ended10000)
	}

	type call struct {
		statement, mode string
		size            int
	}
	blocks := map[call]float64{}
	plans := map[call]json.RawMessage{}
	for _, size := range []int{100, 10000} {
		rows, err := pool.Query(ctx, `select signature from oauth_refresh_tokens where signature ~ $1 order by signature`, fmt.Sprintf(`^b-[0-9]{4}-%d$`, size))
		if err != nil {
			t.Fatalf("read the candidates of the families of %d rows: %v", size, err)
		}
		signatures, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(signatures) != 1000 {
			t.Fatalf("the families of %d rows have %d candidates (%v), want 1,000", size, len(signatures), err)
		}
		for _, mode := range explaintest.PlanCacheModes {
			for statement, sql := range map[string]string{"sweepRefreshDelete": oauthstore.SweepRefreshDelete, "refreshDeleteReadingEndedBranches": refreshDeleteReadingEndedBranches} {
				c := call{statement, mode, size}
				plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, pool, explaintest.Statement{SQL: sql, Args: []any{signatures}}, mode, "json"))
				label := fmt.Sprintf("%s over families of %d rows with ended branches under %s", statement, size, mode)
				if statement == "sweepRefreshDelete" {
					if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "oauth_refresh_tokens"); len(unkeyed) > 0 {
						t.Errorf("%s reads oauth_refresh_tokens with no index condition %v:\n%s", label, unkeyed, explaintest.Outline(t, plan))
					}
					if !slices.ContainsFunc(explaintest.Nodes(t, plan), func(n explaintest.Node) bool {
						return n.Relation == "oauth_refresh_tokens" && n.Loops == 1000
					}) {
						t.Fatalf("%s runs no read of oauth_refresh_tokens 1,000 times, so the fixture does not make it check each candidate's family:\n%s", label, explaintest.Outline(t, plan))
					}
				}
				node := explaintest.Nodes(t, plan)[0]
				blocks[c], plans[c] = node.SharedHitBlocks+node.SharedReadBlocks, plan
				t.Logf("%s: %.0f shared blocks\n%s", label, blocks[c], explaintest.Outline(t, plan))
			}
		}
	}

	requireNoMoreBlocks := func(tb testing.TB, statement, mode string) {
		tb.Helper()
		small, large := call{statement, mode, 100}, call{statement, mode, 10000}
		if blocks[large] > blocks[small] {
			tb.Errorf("%s's %s plan read %.0f shared blocks for 1,000 candidates of the 10,000-row family with 999 ended branches and %.0f for 1,000 of the 100-row families with 9 each; want no more for the larger family\n10,000-row family:\n%s",
				statement, mode, blocks[large], blocks[small], explaintest.Outline(tb, plans[large]))
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		requireNoMoreBlocks(t, "sweepRefreshDelete", mode)
		explaintest.RequireControlFails(t, "refreshDeleteReadingEndedBranches's "+mode+" plan", "the control",
			"a family check that skips the ended branches of a family from one that reads them",
			plans[call{"refreshDeleteReadingEndedBranches", mode, 10000}],
			func(tb testing.TB) { requireNoMoreBlocks(tb, "refreshDeleteReadingEndedBranches", mode) })
	}
}

// refreshSweepSingleFamiliesSeed writes $1 more families of one row each, never rotated, that
// expire after every candidate of refreshSweepCandidatesSeed and refreshSweepRestSeed, as logins
// that never refreshed leave them.
const refreshSweepSingleFamiliesSeed = `insert into oauth_refresh_tokens (signature, request_id, request, active, grace_until, expires_at)
select format('s-%s', lpad(n::text, 6, '0')), format('single-%s', lpad(n::text, 6, '0')), '{}', true, null,
       now() + interval '60 days'
from generate_series(1, $1::int) n`

// TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsAmongManyFamiliesOfOneRow holds the
// refresh sweep's delete to reading no more for a candidate the larger its family is on a table
// where families of one row far outnumber the large ones. Which index the planner reads a family
// through depends on the rest of the table, and the statement must stay bounded whichever table
// it meets. The fixture is TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsThanForOneOf100's,
// with 50,000 more families of one row. It fails where a plan reads oauth_refresh_tokens with no
// index condition, or where the delete's call over the 10,000-row family reads more shared blocks
// than the same call over the 100-row families, under either plan. The rule's own delete is the
// control, held to failing that comparison under each mode.
func TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsAmongManyFamiliesOfOneRow(t *testing.T) {
	ctx := context.Background()
	_, pool := newStore(t)
	seedRefreshSweepFamilies(t, ctx, pool, 50000)
	asOwner(t, ctx, pool, `analyze oauth_refresh_tokens`)
	requireTheFamilyCheckBounded(t, ctx, pool, "among 50,000 families of one row")
}

// TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsBeforeItsIndexIsAnalyzed holds the
// refresh sweep's delete to the bound of
// TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsThanForOneOf100, on its families, in the
// state a broker's table is in once migration 0063 commits: analyzed before
// oauth_refresh_tokens_redeemable existed, so the planner holds none of the statistics of that
// index's expression and prices its range by a default. The test reads the index's definition,
// drops it, seeds and analyzes the table, and builds the index again from that definition; it holds
// the fixture to the index having no statistics of its own.
func TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsBeforeItsIndexIsAnalyzed(t *testing.T) {
	ctx := context.Background()
	_, pool := newStore(t)
	var definition string
	if err := pool.QueryRow(ctx, `select pg_get_indexdef('oauth_refresh_tokens_redeemable'::regclass)`).Scan(&definition); err != nil {
		t.Fatalf("read oauth_refresh_tokens_redeemable's definition: %v", err)
	}
	asOwner(t, ctx, pool, `drop index oauth_refresh_tokens_redeemable`)
	seedRefreshSweepFamilies(t, ctx, pool, 0)
	asOwner(t, ctx, pool, `analyze oauth_refresh_tokens`, definition)
	// pg_stats shows a LOGIN only the rows of columns it may read, and the serving LOGIN may read
	// no index, so the administrator reads whether the index has statistics, in the serving schema.
	var schema string
	if err := pool.QueryRow(ctx, `select current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("read the serving schema: %v", err)
	}
	var statistics int
	if err := storetest.AdminPool(t, pool).QueryRow(ctx, `select count(*) from pg_stats where schemaname = $1 and tablename = 'oauth_refresh_tokens_redeemable'`, schema).Scan(&statistics); err != nil || statistics != 0 {
		t.Fatalf("oauth_refresh_tokens_redeemable has %d rows of statistics (%v), want none: the fixture does not hold the state it names", statistics, err)
	}
	requireTheFamilyCheckBounded(t, ctx, pool, "before anything analyzed the index")
}

// asOwner runs each statement on the fixture's administrator pool: altering, analyzing and
// indexing oauth_refresh_tokens are its owner's to do, and storetest.URL's serving LOGIN, which
// the broker's own statements run as, does not own it. An analyze it ran would skip the table
// with a warning, so the plans the tests measure would have no statistics.
func asOwner(t *testing.T, ctx context.Context, pool *pgxpool.Pool, statements ...string) {
	t.Helper()
	admin := storetest.AdminPool(t, pool)
	for _, statement := range statements {
		if _, err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// seedRefreshSweepFamilies writes TestTheRefreshSweepReadsNoMoreBlocksForAFamilyOf10000RowsThanForOneOf100's
// families and singles more families of one row, in a table whose autovacuum is off, so no vacuum
// or analyze changes what the test measures.
func seedRefreshSweepFamilies(t *testing.T, ctx context.Context, pool *pgxpool.Pool, singles int) {
	t.Helper()
	asOwner(t, ctx, pool, `alter table oauth_refresh_tokens set (autovacuum_enabled = false)`)
	var base time.Time
	if err := pool.QueryRow(ctx, `select now() + interval '30 days'`).Scan(&base); err != nil {
		t.Fatalf("read the time the bands count from: %v", err)
	}
	for _, seed := range []string{refreshSweepCandidatesSeed, refreshSweepRestSeed} {
		if _, err := pool.Exec(ctx, seed, base); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, refreshSweepSingleFamiliesSeed, singles); err != nil {
		t.Fatalf("seed the families of one row: %v", err)
	}
}

// requireTheFamilyCheckBounded measures the refresh sweep's delete over the 1,000 candidates of the
// 100-row families and of the 10,000-row family that seedRefreshSweepFamilies writes, under each
// plan-cache mode, and fails t where a plan reads oauth_refresh_tokens with no index condition, or
// where the call over the 10,000-row family reads more shared blocks than the one over the 100-row
// families. The rule's own delete is the control, held to failing that comparison under each mode.
// situation names the table's state in each message.
func requireTheFamilyCheckBounded(t *testing.T, ctx context.Context, pool *pgxpool.Pool, situation string) {
	t.Helper()
	type call struct {
		statement, mode string
		size            int
	}
	blocks := map[call]float64{}
	plans := map[call]json.RawMessage{}
	for _, size := range []int{100, 10000} {
		rows, err := pool.Query(ctx, `select signature from oauth_refresh_tokens where signature ~ $1 order by signature`, fmt.Sprintf(`^c-[0-9]{4}-%d$`, size))
		if err != nil {
			t.Fatalf("read the candidates of the families of %d rows: %v", size, err)
		}
		signatures, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(signatures) != 1000 {
			t.Fatalf("the families of %d rows have %d candidates (%v), want 1,000", size, len(signatures), err)
		}
		for _, mode := range explaintest.PlanCacheModes {
			for statement, sql := range map[string]string{"sweepRefreshDelete": oauthstore.SweepRefreshDelete, "refreshDeleteByTheRule": refreshDeleteByTheRule} {
				c := call{statement, mode, size}
				plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, pool, explaintest.Statement{SQL: sql, Args: []any{signatures}}, mode, "json"))
				label := fmt.Sprintf("%s over families of %d rows %s under %s", statement, size, situation, mode)
				if statement == "sweepRefreshDelete" {
					if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "oauth_refresh_tokens"); len(unkeyed) > 0 {
						t.Errorf("%s reads oauth_refresh_tokens with no index condition %v:\n%s", label, unkeyed, explaintest.Outline(t, plan))
					}
					if !slices.ContainsFunc(explaintest.Nodes(t, plan), func(n explaintest.Node) bool {
						return n.Relation == "oauth_refresh_tokens" && n.Loops == 1000
					}) {
						t.Fatalf("%s runs no read of oauth_refresh_tokens 1,000 times, so the fixture does not make it check each candidate's family:\n%s", label, explaintest.Outline(t, plan))
					}
				}
				node := explaintest.Nodes(t, plan)[0]
				blocks[c], plans[c] = node.SharedHitBlocks+node.SharedReadBlocks, plan
				t.Logf("%s: %.0f shared blocks; index scans %v", label, blocks[c], explaintest.IndexScans(t, plan))
			}
		}
	}

	requireNoMoreBlocks := func(tb testing.TB, statement, mode string) {
		tb.Helper()
		small, large := call{statement, mode, 100}, call{statement, mode, 10000}
		if blocks[large] > blocks[small] {
			tb.Errorf("%s's %s plan read %.0f shared blocks for 1,000 candidates of the 10,000-row family and %.0f for 1,000 of the 100-row families, %s; want no more for the larger family\n10,000-row family:\n%s",
				statement, mode, blocks[large], blocks[small], situation, explaintest.Outline(tb, plans[large]))
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		requireNoMoreBlocks(t, "sweepRefreshDelete", mode)
		explaintest.RequireControlFails(t, "refreshDeleteByTheRule's "+mode+" plan", "the control",
			"a family check that reads a family's redeemable rows from one that reads every active row of the family",
			plans[call{"refreshDeleteByTheRule", mode, 10000}],
			func(tb testing.TB) { requireNoMoreBlocks(tb, "refreshDeleteByTheRule", mode) })
	}
}

// TestTheRefreshFamilyReadersReadTheTableThroughAnIndex holds the statements that read a refresh
// token family by its request_id outside the sweep to reading oauth_refresh_tokens through an index
// condition, on each of the three tables the sweep's block tests measure, under the custom and the
// generic plan. Migration 0063 drops oauth_refresh_tokens_request, so oauth_refresh_tokens_redeemable
// serves them, and it serves RevokeRefreshToken's read of a family's credentials only because it
// holds every row: that read takes inactive rows too. Each statement is given a family of 100 rows,
// since a family that holds most of a table is read fastest whole under any schema. The control is
// the drop with oauth_refresh_tokens_redeemable made partial on active, under which the credentials
// read has no index to use.
func TestTheRefreshFamilyReadersReadTheTableThroughAnIndex(t *testing.T) {
	ctx := context.Background()
	requireIndexed := func(tb testing.TB, label string, plan json.RawMessage) {
		tb.Helper()
		if unkeyed := explaintest.ScansWithoutIndexCondOf(tb, plan, "oauth_refresh_tokens"); len(unkeyed) > 0 {
			tb.Errorf("%s reads oauth_refresh_tokens with no index condition %v:\n%s", label, unkeyed, explaintest.Outline(tb, plan))
		}
	}
	for _, table := range []struct {
		name              string
		retried           bool
		singles           int
		family, signature string
	}{
		{name: "ordinary rotation", family: "f100-01", signature: "c-0001-100"},
		{name: "rotation with a retry at every tenth rotation", retried: true, family: "b100-01", signature: "b-0001-100"},
		{name: "ordinary rotation among 50,000 families of one row", singles: 50000, family: "f100-01", signature: "c-0001-100"},
	} {
		_, pool := newStore(t)
		seeds := []string{refreshSweepBranchedCandidatesSeed, refreshSweepBranchedRestSeed, refreshSweepLiveFamiliesSeed}
		if !table.retried {
			seedRefreshSweepFamilies(t, ctx, pool, table.singles)
			seeds = nil
		}
		for _, seed := range seeds {
			if _, err := pool.Exec(ctx, seed); err != nil {
				t.Fatalf("seed: %v", err)
			}
		}
		asOwner(t, ctx, pool, `analyze oauth_refresh_tokens`)
		credentials := explaintest.Statement{SQL: oauthstore.RefreshFamilyCredentials, Args: []any{table.family}}
		for _, statement := range []struct {
			name string
			explaintest.Statement
		}{
			{"RotateRefreshToken's end of the earlier branch", explaintest.Statement{SQL: oauthstore.RefreshFamilyEndOtherBranches, Args: []any{table.family, table.signature}}},
			{"RevokeRefreshToken's read of the family's credentials", credentials},
			{"RevokeRefreshToken's end of the family", explaintest.Statement{SQL: oauthstore.RefreshFamilyRevoke, Args: []any{table.family}}},
		} {
			for _, mode := range explaintest.PlanCacheModes {
				label := fmt.Sprintf("%s on %s under %s", statement.name, table.name, mode)
				plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, pool, statement.Statement, mode, "json"))
				requireIndexed(t, label, plan)
				t.Logf("%s: index scans %v", label, explaintest.IndexScans(t, plan))
			}
		}
		if table.name != "ordinary rotation" {
			continue
		}
		// The control drops and builds the table's index, which its owner alone may do.
		tx, err := storetest.AdminPool(t, pool).Begin(ctx)
		if err != nil {
			t.Fatalf("begin the control's transaction: %v", err)
		}
		var partial string
		if err := tx.QueryRow(ctx, `select pg_get_indexdef('oauth_refresh_tokens_redeemable'::regclass) || ' where active'`).Scan(&partial); err != nil {
			t.Fatalf("read oauth_refresh_tokens_redeemable's definition: %v", err)
		}
		for _, statement := range []string{`drop index oauth_refresh_tokens_redeemable`, partial, `analyze oauth_refresh_tokens`} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		for _, mode := range explaintest.PlanCacheModes {
			label := fmt.Sprintf("RevokeRefreshToken's read of the family's credentials under %s, with the index partial on active", mode)
			plan := json.RawMessage(explaintest.ExplainBuffered(t, ctx, tx, credentials, mode, "json"))
			explaintest.RequireControlFails(t, label, "the control",
				"a schema whose index serves the read of a family's inactive rows from one that leaves it a scan of the table",
				plan, func(tb testing.TB) { requireIndexed(tb, label, plan) })
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll back the control: %v", err)
		}
	}
}

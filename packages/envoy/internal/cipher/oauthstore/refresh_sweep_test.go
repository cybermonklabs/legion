package oauthstore_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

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

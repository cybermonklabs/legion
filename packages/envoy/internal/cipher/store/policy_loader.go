package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
)

// loaderPeriodColumns are the columns of policy_loader_periods every read of a row scans, in
// scanLoaderPeriod's order.
const loaderPeriodColumns = `period_seconds, period_start, attempt_id::text, claimant_id::text, claim_until, attempt_number, retry_at, served`

// scanLoaderPeriod reads one row of loaderPeriodColumns, or Found false for none.
func scanLoaderPeriod(row pgx.Row) (policyrev.LoaderPeriod, error) {
	var p policyrev.LoaderPeriod
	var retry *time.Time
	err := row.Scan(&p.PeriodSeconds, &p.PeriodStart, &p.AttemptID, &p.ClaimantID, &p.ClaimUntil, &p.AttemptNumber, &retry, &p.Served)
	if errors.Is(err, pgx.ErrNoRows) {
		return policyrev.LoaderPeriod{}, nil
	}
	if err != nil {
		return policyrev.LoaderPeriod{}, err
	}
	p.Found = true
	if retry != nil {
		p.RetryAt = *retry
	}
	return p, nil
}

// PolicyLoaderPeriod reads the durable period row of periodSeconds as stored, on the store's pool,
// holding no lock: what a scheduled attempt whose commit answer was lost reads to learn whether its
// commit served the period, and what a test compares with the claim a process logged.
func (s *Store) PolicyLoaderPeriod(ctx context.Context, periodSeconds int64) (policyrev.LoaderPeriod, error) {
	return scanLoaderPeriod(s.Pool.QueryRow(ctx, `select `+loaderPeriodColumns+` from policy_loader_periods where period_seconds=$1`, periodSeconds))
}

// ClaimPolicyLoad decides request in one short READ COMMITTED transaction and commits a new attempt
// when it admits one, before the caller makes any store call: the policy-loader advisory class
// first (advisory.PolicyLoader), so two processes never decide one period at once, then the period
// row for update, then PostgreSQL's clock read after both waits (clock_timestamp, never the
// transaction's start), against which policyrev.DecideClaim judges every expiry, retry and period
// bound. The claimant's own clock (request.Now) is read after both waits too, just before that
// clock read is sent, so the attempt's Deadline is the claimant's moment of the decision plus its
// Budget: the registry and row waits before it are no part of the attempt's time, and the clock
// read's answer, the commit and the answer's way back are, so a Budget the period's end caps is
// not stretched by a late answer to that read. No Go time is compared with a PostgreSQL time. A
// claimed attempt replaces the row's attempt, or the whole row for a later period, with a new
// identity the database draws, and starts with no retry time. Nothing else is written: a request
// that takes no claim leaves the row as it was. The transaction holds no policy head lock, so it
// can wait on no commit that waits on it.
func (s *Store) ClaimPolicyLoad(ctx context.Context, request policyrev.LoaderRequest) (policyrev.LoaderAnswer, error) {
	if request.PeriodSeconds <= 0 {
		return policyrev.LoaderAnswer{}, fmt.Errorf("claim a policy load: a period of %d seconds", request.PeriodSeconds)
	}
	var answer policyrev.LoaderAnswer
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := advisory.Xact(ctx, tx, advisory.PolicyLoader()); err != nil {
			return err
		}
		row, err := scanLoaderPeriod(tx.QueryRow(ctx, `select `+loaderPeriodColumns+` from policy_loader_periods where period_seconds=$1 for update`, request.PeriodSeconds))
		if err != nil {
			return err
		}
		var decided time.Time
		if request.Now != nil {
			decided = request.Now()
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		answer = policyrev.DecideClaim(row, request, now)
		if answer.State == policyrev.LoaderClaimed && request.Now != nil {
			answer.Deadline = decided.Add(answer.Budget)
		}
		if answer.State != policyrev.LoaderClaimed {
			return nil
		}
		claim := &answer.Claim
		return tx.QueryRow(ctx, `insert into policy_loader_periods
			(period_seconds, period_start, attempt_id, claimant_id, claim_until, attempt_number, retry_at, served)
			values ($1, $2, gen_random_uuid(), $3, $4, $5, null, false)
			on conflict (period_seconds) do update set period_start=excluded.period_start, attempt_id=excluded.attempt_id,
				claimant_id=excluded.claimant_id, claim_until=excluded.claim_until, attempt_number=excluded.attempt_number,
				retry_at=null, served=false
			returning attempt_id::text, claim_until`,
			claim.PeriodSeconds, claim.PeriodStart, claim.ClaimantID, claim.ClaimUntil, claim.AttemptNumber).Scan(&claim.AttemptID, &claim.ClaimUntil)
	})
	if err != nil {
		return policyrev.LoaderAnswer{}, err
	}
	return answer, nil
}

// ReleasePolicyLoad ends a known failure of claim's attempt: where the period row still names that
// attempt unserved, its claim lapses now and the period's shared retry time becomes now plus
// policyrev.LoaderBackoffAfter(the attempt's number), capped at the period's end, all by
// PostgreSQL's clock. A row another attempt replaced, or one the attempt's own commit served, is
// left as it is, so a late failure clears no replacement and reopens no served period. It touches
// the period row alone, under no advisory lock. It answers how long after that clock reading the
// failed process may claim the period again, policyrev.LoaderRecheck past the retry time, and zero
// where it released nothing.
func (s *Store) ReleasePolicyLoad(ctx context.Context, claim policyrev.LoaderClaim) (time.Duration, error) {
	var wait float64
	released := false
	err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// The row lock first, in a statement of its own, so the clock the update reads comes after
		// any wait for a commit that holds the row.
		if _, err := tx.Exec(ctx, `select 1 from policy_loader_periods where period_seconds=$1 for update`, claim.PeriodSeconds); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `with clock as (select clock_timestamp() as ts)
			update policy_loader_periods set claim_until=least(claim_until, clock.ts),
				retry_at=least(clock.ts + make_interval(secs => $5), period_start + make_interval(secs => period_seconds))
			from clock
			where period_seconds=$1 and period_start=$2 and attempt_id=$3::uuid and claimant_id=$4::uuid and not served
			returning extract(epoch from (retry_at - clock.ts))::float8`,
			claim.PeriodSeconds, claim.PeriodStart, claim.AttemptID, claim.ClaimantID,
			policyrev.LoaderBackoffAfter(claim.AttemptNumber).Seconds()).Scan(&wait)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		released = err == nil
		return err
	})
	if err != nil || !released {
		return 0, err
	}
	return time.Duration(wait*float64(time.Second)) + policyrev.LoaderRecheck, nil
}

// loaderClaimLive is the predicate, on a policy_loader_periods row this transaction already holds
// locked, that the row still admits the claim of $2 (period start), $3 (attempt) and $4
// (claimant): that very attempt, unserved, its claim unexpired, and PostgreSQL's clock, read as
// the statement runs, inside the row's period, from its start up to but not including its end,
// whatever claim_until a private or malformed row holds.
const loaderClaimLive = `period_start=$2 and attempt_id=$3::uuid and claimant_id=$4::uuid and not served
	and claim_until > clock_timestamp()
	and clock_timestamp() >= period_start and clock_timestamp() < period_start + make_interval(secs => period_seconds)`

// serveLoaderClaim marks claim's period served inside the guarded revision commit tx, which
// already holds the head lock and the period row's (lockLoaderClaim), so the clock it reads comes
// after every wait the commit made: only where the row still admits the claim (loaderClaimLive).
// Anything else is policyrev.ErrClaimLost, which rolls back the whole commit.
func serveLoaderClaim(ctx context.Context, tx pgx.Tx, claim policyrev.LoaderClaim) error {
	tag, err := tx.Exec(ctx, `update policy_loader_periods set served=true
		where period_seconds=$1 and `+loaderClaimLive,
		claim.PeriodSeconds, claim.PeriodStart, claim.AttemptID, claim.ClaimantID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%w: period %d of %s, attempt %d (%s)", policyrev.ErrClaimLost, claim.PeriodSeconds, claim.PeriodStart.UTC().Format(time.RFC3339), claim.AttemptNumber, claim.AttemptID)
	}
	return nil
}

// lockLoaderClaim takes claim's period row for update inside the guarded revision commit, after
// the head lock, in a statement of its own, and then, with the row held, refuses at once
// (policyrev.ErrClaimLost) a claim the row no longer admits (loaderClaimLive), so an expired,
// replaced, served or out-of-period attempt writes no revision before its final check
// (serveLoaderClaim) refuses it again. The admission is read by a later statement than the lock,
// so its clock is read after any wait for the row.
func lockLoaderClaim(ctx context.Context, tx pgx.Tx, claim policyrev.LoaderClaim) error {
	if _, err := tx.Exec(ctx, `select 1 from policy_loader_periods where period_seconds=$1 for update`, claim.PeriodSeconds); err != nil {
		return err
	}
	var live bool
	err := tx.QueryRow(ctx, `select `+loaderClaimLive+` from policy_loader_periods where period_seconds=$1`,
		claim.PeriodSeconds, claim.PeriodStart, claim.AttemptID, claim.ClaimantID).Scan(&live)
	if errors.Is(err, pgx.ErrNoRows) {
		live = false
	} else if err != nil {
		return err
	}
	if !live {
		return fmt.Errorf("%w: period %d of %s, attempt %d (%s)", policyrev.ErrClaimLost, claim.PeriodSeconds, claim.PeriodStart.UTC().Format(time.RFC3339), claim.AttemptNumber, claim.AttemptID)
	}
	return nil
}

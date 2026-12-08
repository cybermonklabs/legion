package policy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/clock"
)

// A bound Current's scheduled full load is shared: one process of every process on the database
// completes it in each period, a period being its length and its UTC start aligned to the Unix
// epoch (periodStart), the period the scheduled due time falls in rather than the moment a lease
// was taken. Each process arms its timer at the period boundaries and at the moments its rechecks
// name, and at each it asks the database for the period's claim (Revisions.ClaimPolicyLoad), a
// short transaction under the policy-loader advisory class that commits before any store call. The
// process that wins logs its claim (LoaderClaimMessage) and runs the ordinary full load from its
// own start head and listing start, committing through the guarded head with the claim on its
// candidate, so the commit that validates also marks the period served, or none of it commits.
// The attempt has policyrev.LoaderAttempt from its claim, or the rest of its period if less; its
// claim lapses at policyrev.LoaderLease, capped the same way. A known failure releases its own
// attempt with a shared retry time (Revisions.ReleasePolicyLoad), which other processes may claim
// at and the failed one claims at policyrev.LoaderRecheck past; a process that finds another's
// live claim looks again every LoaderRecheck while it stands, so it finds that claim's early
// release, and the retry time the release set, without waiting for its expiry. No process lists
// the store for a period it did not claim, and a claim that fails to commit lists nothing. Nothing
// in this holds a database transaction or lock across a store call: the claim commits before the
// listing and the guarded commit runs after it.
//
// Between scheduled loads the process follows the committed head (followHead): on each head hint
// (HeadChanged, which cmd/cipherd registers on its one listener hub for
// policyrev.HeadChangedChannel and for each reconnection) and at each period boundary its own
// scheduled load did not run, it reads the head and adopts it with no listing where its whole
// configured candidate equals it, and only verifies it where the head is fully validated and the
// candidate differs: one listing whose reconstruction may commit nothing but a validation of that
// same head (fullLoad.verify). At such a boundary the follower also names the groups of this
// process's own policy to the group reader (wantGroups), as the full load it did not run would
// have: a process that wins no claim still reads a group its policy newly names, and retries a
// failed first read, within each period and with no listing of its own. A hint alone names none.

// errViewDiffers is a head follower's verification load whose reconstructed candidate is not the
// captured head's complete identity: it commits, publishes and validates nothing, and keeps every
// anchor as it was.
var errViewDiffers = errors.New("the verification load's complete view is not the head's")

// errServedUnadopted is a scheduled load whose commit answer was lost and whose reconciliation
// found the period served by its own attempt, but the head no longer its candidate's identity, or
// unreadable: the commit happened and the period is served, and this process publishes nothing.
// A later head is never replaced by the reconciled candidate.
var errServedUnadopted = errors.New("the scheduled load's commit served its period, and the head is no longer its candidate")

// errUnreconciled is a scheduled load whose commit answer was lost and whose read of the period
// row failed too: it publishes nothing and leaves the durable state for another read or the
// claim's expiry.
var errUnreconciled = errors.New("the scheduled load's commit answer was lost, and the period row could not be read")

// loaderCall bounds each of the scheduled loader's own statements, the claim and the release, on
// the Current's clock, so a database that does not answer holds the scheduler no longer.
const loaderCall = 15 * time.Second

// periodStart is the UTC start of the period of length period that at falls in,
// floor(at / period) * period counted from the Unix epoch (internal/dispatch/duty's
// periodBoundary rule).
func periodStart(at time.Time, period time.Duration) time.Time {
	ns, p := at.UnixNano(), period.Nanoseconds()
	start := ns - ns%p
	if ns%p < 0 {
		start -= p
	}
	return time.Unix(0, start).UTC()
}

// schedule is a bound Current's scheduled loader until ctx ends. At its start it inspects the
// current period's row and takes part in an unserved attempt that row already holds, creating no
// attempt of a period nobody claimed; it then wakes at each period boundary, whose due time it
// keeps however late its timer fires, and at each recheck a claim or release names within the
// period. A due time is dropped only once the database has judged it (ended or superseded); a
// boundary that passed while a tick ran is handed at once, and only the latest of several.
func (c *Current) schedule(ctx context.Context, every time.Duration) {
	seconds := int64(every / time.Second)
	due := periodStart(c.clock.Now(), every)
	next := due.Add(every)
	_, wait := c.tick(ctx, seconds, due, true)
	var timer clock.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		at, recheck := next, false
		if wait > 0 {
			if r := c.clock.Now().Add(wait); r.Before(next) {
				at, recheck = r, true
			}
		}
		if timer == nil {
			timer = c.clock.NewTimer(at.Sub(c.clock.Now()))
		} else {
			timer.ResetAt(at)
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C():
		}
		if !recheck {
			due, next = next, next.Add(every)
		}
		var ran bool
		ran, wait = c.tick(ctx, seconds, due, false)
		if !recheck && !ran {
			// The periodic head check: a process whose scheduled load did not run this period
			// reads the head once, so a hint it never heard reaches it within the period, and
			// names its groups to the group reader as that load would have (groupsDue).
			c.groupsDue.Store(true)
			c.HeadChanged()
		}
		if now := c.clock.Now(); !next.After(now) {
			if latest := periodStart(now, every); latest.After(next) {
				next = latest
			}
		}
	}
}

// tick asks for the claim of the period due starts, and runs the scheduled load where the claim
// commits (scheduled). It answers whether that load ran and how long until this process should
// look again within the period, zero for not before the next one. A claim transaction that fails
// looks again in policyrev.LoaderRecheck, and lists nothing.
func (c *Current) tick(ctx context.Context, seconds int64, due time.Time, inspect bool) (bool, time.Duration) {
	ask, cancel := c.clock.WithTimeout(ctx, loaderCall)
	answer, err := c.loader.Revisions.ClaimPolicyLoad(ask, policyrev.LoaderRequest{PeriodSeconds: seconds, PeriodStart: due, ClaimantID: c.loader.Claimant, Inspect: inspect, Now: c.clock.Now})
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn(LoaderClaimFailedMessage, "period_start", due.UTC().Format(time.RFC3339), "error", err)
		}
		return false, policyrev.LoaderRecheck
	}
	if answer.State != policyrev.LoaderClaimed {
		return false, answer.Recheck
	}
	return true, c.scheduled(ctx, answer.Claim, answer.Deadline)
}

// scheduled is one claimed attempt, from the claim's committed line to its outcome: the full load
// with claim on its candidate, ending at deadline on the Current's clock, the claim's moment of
// decision on that clock plus its budget (policyrev.LoaderAnswer.Deadline), however long the
// claim's commit and answer took, the writer lock's wait included. The load runs on a goroutine of
// its own, so the attempt ends at its deadline whether or
// not a store call it made honors its context: a call whose outcome is unknown may finish late,
// but the attempt's claim is released at the deadline, and its later commit, refused by the lapsed
// claim, publishes, validates and serves nothing; it counts its own outcome when it ends. A
// success, its own commit confirmed (reconcile included), records the claim's period on the served
// gauge (recordServed), on the load's goroutine, before the outcome reaches the scheduler; one that
// confirms only after a later period's success was recorded leaves the gauge at that later period.
// A lost claim is no failure of this process's, and it reads the period's state again. A known
// failure, the deadline among them, releases its own attempt and answers the release's recheck. It
// answers how long until this process should look again within the period.
func (c *Current) scheduled(ctx context.Context, claim policyrev.LoaderClaim, deadline time.Time) time.Duration {
	slog.Info(LoaderClaimMessage,
		"period_seconds", claim.PeriodSeconds,
		"period_start", claim.PeriodStart.UTC().Format(time.RFC3339Nano),
		"attempt_id", claim.AttemptID,
		"claimant_id", claim.ClaimantID,
		"claim_until", claim.ClaimUntil.UTC().Format(time.RFC3339Nano),
		"attempt_number", claim.AttemptNumber)
	attempt, cancel := c.clock.WithDeadline(ctx, deadline)
	done := make(chan error, 1)
	go func() {
		reads, first, err := c.reload(attempt, causeScheduled, fullLoad{claim: &claim})
		if err == nil || errors.Is(err, errServedUnadopted) {
			c.recordServed(claim.PeriodStart)
		}
		done <- err
		if err == nil {
			_ = c.readValues(ctx, context.WithoutCancel(ctx), reads, first)
		}
	}()
	var err error
	select {
	case err = <-done:
	case <-attempt.Done():
		select {
		case err = <-done:
		default:
			err = fmt.Errorf("the scheduled policy load passed its deadline, %s: %w", deadline.UTC().Format(time.RFC3339Nano), attempt.Err())
		}
	}
	cancel()
	if err == nil || errors.Is(err, errServedUnadopted) {
		c.failing = c.logOutcome(ctx, nil, c.failing)
		if err != nil && ctx.Err() == nil {
			slog.Info("broker: the scheduled policy load served its period, and the head moved past its commit before this process adopted it", "attempt_id", claim.AttemptID, "error", err)
		}
		return 0
	}
	if errors.Is(err, policyrev.ErrClaimLost) || errors.Is(err, errUnreconciled) {
		// Not this attempt's period to release: another attempt holds it or served it, or this
		// one's own commit may have. The row says which, and when to look again.
		if ctx.Err() == nil {
			slog.Warn("broker: the scheduled policy load committed nothing of its own: its claim is gone, or its commit's outcome unread", "attempt_id", claim.AttemptID, "error", err)
		}
		_, wait := c.tick(ctx, claim.PeriodSeconds, claim.PeriodStart, false)
		return wait
	}
	c.failing = c.logOutcome(ctx, err, c.failing)
	release, cancel := c.clock.WithTimeout(context.WithoutCancel(ctx), loaderCall)
	wait, releaseErr := c.loader.Revisions.ReleasePolicyLoad(release, claim)
	cancel()
	switch {
	case releaseErr != nil:
		slog.Warn("broker: policy loader release failed; its claim lapses at its expiry", "attempt_id", claim.AttemptID, "error", releaseErr)
		return policyrev.LoaderRecheck
	case wait <= 0:
		// The row no longer names this attempt: read what it holds now.
		_, wait = c.tick(ctx, claim.PeriodSeconds, claim.PeriodStart, false)
	}
	return wait
}

// reconcile settles a scheduled commit whose answer said nothing of whether it committed, as a
// lost COMMIT acknowledgment leaves it: it reads the durable period row and then the head, on a
// context its attempt's end does not cut. Only the period row naming this very attempt served
// confirms the commit; a row naming another attempt is a lost claim, and an unserved row of this
// attempt a commit that failed. A confirmed commit is adopted only where the head is still this
// candidate's complete identity, validated: a later head is never replaced by it
// (errServedUnadopted), and no second listing is made. A failed period read publishes nothing and
// leaves the durable state as it is (errUnreconciled). Nothing here deletes or reopens a served
// period.
func (c *Current) reconcile(ctx context.Context, candidate policyrev.Candidate, claim policyrev.LoaderClaim, uncertain error) (policyrev.Head, error) {
	read, cancel := c.clock.WithTimeout(context.WithoutCancel(ctx), loaderCall)
	defer cancel()
	period, err := c.loader.Revisions.PolicyLoaderPeriod(read, claim.PeriodSeconds)
	if err != nil {
		return policyrev.Head{}, fmt.Errorf("%w: the commit answered %w; the read answered %w", errUnreconciled, uncertain, err)
	}
	if !period.Found || !period.PeriodStart.Equal(claim.PeriodStart) || period.AttemptID != claim.AttemptID {
		return policyrev.Head{}, fmt.Errorf("%w: the commit answered %w", policyrev.ErrClaimLost, uncertain)
	}
	if !period.Served {
		return policyrev.Head{}, uncertain
	}
	head, err := c.loader.Revisions.PolicyIdentity(read)
	if err != nil {
		return policyrev.Head{}, fmt.Errorf("%w: reading the head after it: %w", errServedUnadopted, err)
	}
	if !candidate.SameIdentity(head) || head.ValidatedRevision != head.Revision || head.Revision < candidate.Base {
		return policyrev.Head{}, fmt.Errorf("%w: the head is revision %d of snapshot %s", errServedUnadopted, head.Revision, head.SnapshotDigest)
	}
	return head, nil
}

// HeadChanged asks the head follower to read the committed head again, without blocking: a hint
// while one is pending is folded into it, so any number of hints costs one read of the latest
// head. cmd/cipherd calls it from its listener hub, for each policyrev.HeadChangedChannel
// notification and after each LISTEN that succeeds, and the scheduled loader at each period
// boundary its own load did not serve. An unbound Current follows no head, and a hint to one is
// dropped.
func (c *Current) HeadChanged() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// followHead is a bound Current's head follower until ctx ends: for each wake, one attempt bounded
// by policyrev.LoaderAttempt on the Current's clock, from its head read through any guarded
// completion (follow). It adds no delay and no budget of its own: wakes that arrive during an
// attempt fold into one more.
func (c *Current) followHead(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wake:
		}
		attempt, cancel := c.clock.WithTimeout(ctx, policyrev.LoaderAttempt)
		reads, first, err := c.follow(attempt)
		cancel()
		switch {
		case err == nil:
			_ = c.readValues(ctx, context.WithoutCancel(ctx), reads, first)
		case ctx.Err() == nil:
			slog.Info("broker: the policy head follower changed nothing", "error", err)
		}
	}
}

// following is what a head follower does with one head it read.
type following int

const (
	// followNone: nothing; the head is the one published, older, of another immutable
	// configuration, or a partial head whose candidate differs, which its name-reread path settles.
	followNone following = iota
	// followAdopt: the whole configured candidate equals the head, which is adopted with no
	// listing, no commit and no validation written.
	followAdopt
	// followVerify: a fully validated head the candidate differs from, which one verification
	// load may validate only by reconstructing that same complete identity.
	followVerify
)

// followed classifies head for the follower against what this process published: never a head
// older than its own (older), never one of another profile generation, profile file,
// configuration or descriptor version, nothing for the head it publishes already, at its
// validation pair; an adoption where its whole configured candidate, built from base before any
// local value refusal (revisionCandidate), has head's complete identity; and a verification only
// where head carries its own matching full validation. The caller holds mu.
func (c *Current) followed(head policyrev.Head) (following, error) {
	published := c.base.Head
	switch {
	case head.Revision == 0, c.older(head), !c.sameConfiguration(head), head.DescriptorVersion != DescriptorVersion:
		return followNone, nil
	case head.Revision == published.Revision && head.ValidatedRevision == published.ValidatedRevision && head.ValidatedAt.Equal(published.ValidatedAt):
		return followNone, nil
	}
	candidate, err := revisionCandidate(c.loader, c.base, c.descriptor, c.configurationDigest)
	if err != nil {
		return followNone, err
	}
	switch {
	case candidate.SameIdentity(head):
		return followAdopt, nil
	case head.ValidatedRevision != head.Revision || head.ValidatedAt.IsZero():
		return followNone, nil
	}
	return followVerify, nil
}

// follow is one head-following attempt under the writer lock: a preliminary identity read, which
// decides alone whether anything is to be done, then, for a verification, one complete head read
// whose result alone supplies the classification again, the candidate comparison and the load's
// Base, and the verification load from it (reloadFrom in mode verify). Head reads and adoptions
// count no load; the verification counts one catch_up outcome from its captured head read on.
// An attempt that takes the writer lock while the periodic head check's request stands
// (groupsDue) names base's groups to the group reader as it ends, whatever its outcome, unless its
// verification load has named them already (wantGroups).
func (c *Current) follow(ctx context.Context) ([]valueRead, bool, error) {
	if err := c.lock(ctx); err != nil {
		return nil, false, err
	}
	defer c.unlock()
	defer func() {
		if c.groupsDue.Load() {
			c.wantGroups()
		}
	}()
	probe, err := c.loader.Revisions.PolicyIdentity(ctx)
	if err != nil {
		return nil, false, err
	}
	switch action, err := c.followed(probe); {
	case err != nil:
		return nil, false, err
	case action == followAdopt:
		c.adopt(probe)
		return nil, false, nil
	case action == followNone:
		return nil, false, nil
	}
	head, err := c.loader.Revisions.PolicyHead(ctx)
	if err != nil {
		c.countLoad(causeCatchUp, err)
		return nil, false, err
	}
	switch action, err := c.followed(head); {
	case err != nil:
		c.countLoad(causeCatchUp, err)
		return nil, false, err
	case action == followAdopt:
		c.adopt(head)
		return nil, false, nil
	case action == followNone:
		return nil, false, nil
	}
	reads, first, err := c.reloadFrom(ctx, head, fullLoad{verify: true})
	c.countLoad(causeCatchUp, err)
	return reads, first, err
}

// adopt publishes head as the revision of the set base already holds, through the ordinary
// publication path, with no listing, no commit and no validation written. The caller holds mu.
func (c *Current) adopt(head policyrev.Head) {
	head.Snapshot = nil
	adopted := *c.base
	adopted.Head = head
	c.base = &adopted
	c.publish(c.withhold(), false)
}

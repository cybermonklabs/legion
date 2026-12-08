// Package policyrev holds the committed policy revision's types: the head and its identity, the
// candidate a complete load commits, the five audited fields of each served name, the refusals of
// a commit, and the scheduled loader's durable period claim that a scheduled candidate carries.
// internal/cipher/store reads and commits them on Postgres, and internal/cipher/policy builds and
// adopts them through the narrow interface it declares (policy.Revisions).
//
// It is a leaf on purpose: the standard library and nothing else. The agent-secrets client
// (cmd/cipher) links internal/cipher/policy, and a database import here would carry the
// broker's store, pgx and OAuth packages into a binary that has no reason to hold them.
package policyrev

import (
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

var (
	// ErrHeadMoved is a refused publication, not a metadata-store failure: the head moved while
	// the load was running. No candidate state or validation stamp was committed.
	ErrHeadMoved = errors.New("the policy head moved while the load was running")
	// ErrConfiguration is a candidate of a lower profile generation than the head's, or of the
	// head's generation with another profile-file or configuration digest.
	ErrConfiguration = errors.New("the policy generation or configuration conflicts with the committed head")
	// ErrIncomplete is a partial reread's candidate that would activate a higher profile
	// generation, or the first revision, which only a complete full load may.
	ErrIncomplete = errors.New("only a complete full policy load can activate a higher profile generation")
	// ErrClaimLost is a scheduled load whose period claim is no longer its own when it completes:
	// the claim expired by PostgreSQL's clock, another attempt replaced it, the period was served,
	// or the row names another period. Its commit rolled back, revision, audit, validation and
	// served mark together.
	ErrClaimLost = errors.New("the scheduled policy load's period claim is no longer this attempt's")
)

// HeadChangedChannel is the PostgreSQL channel the transaction that moves the head's revision
// notifies, with an empty payload, as it commits: a wake hint to the other broker processes, which
// read the committed head themselves. A rolled-back transaction delivers nothing, and a commit
// that only stamps a validation sends nothing.
const HeadChangedChannel = "broker_policy_head_changed"

// Head is the stored identity and snapshot, not a reconstruction using this binary's
// defaults. Revision zero means that no head exists. The validation pair may describe an earlier
// revision after a partial reread; it is usable only when ValidatedRevision equals Revision.
// A head read never refreshes that observation.
type Head struct {
	Revision            int64
	SnapshotDigest      string
	ProfileGeneration   int64
	ProfileFileDigest   string
	ConfigurationDigest string
	DescriptorVersion   int
	ValidatedRevision   int64
	ValidatedAt         time.Time
	Snapshot            json.RawMessage
}

// RevisionString is the exact base-10 revision used in JSON audit fields.
func (h Head) RevisionString() string { return strconv.FormatInt(h.Revision, 10) }

// Admits reports whether a process of profile generation, profile-file digest file and
// configuration digest configuration can reach h: h is of a lower generation, which that
// process's complete load activates, or of that process's own generation, file and
// configuration. A head of a higher generation, or of the same generation with another file or
// configuration digest, is one no load of that process's immutable profile file and
// configuration reaches (ErrConfiguration). It reads no revision: an empty head's zero
// generation and empty digests are compared as any other's.
func (h Head) Admits(generation int64, file, configuration string) bool {
	return generation > h.ProfileGeneration || generation == h.ProfileGeneration && file == h.ProfileFileDigest && configuration == h.ConfigurationDigest
}

// Fields are the five effective authorization fields audited for a served name. They are
// stored inside the snapshot's audited member, so an older head is never reinterpreted with a
// later binary's profiles. MaxGrant is a Go duration, with 0s meaning no cap; Judge is seconds.
type Fields struct {
	Owner      string `json:"owner"`
	Tier       string `json:"tier"`
	Requesters string `json:"requesters"`
	MaxGrant   string `json:"max-grant"`
	Judge      uint32 `json:"judge"`
}

// Candidate is one complete configured observation. Base is the head read before listing
// for a full load, or the published revision on which a partial reread was built. Started belongs
// only to Full: the instant immediately before that load began listing, never its completion.
// Claim belongs only to a scheduled Full load: the period attempt its commit marks served in the
// same transaction, and nil for an initial, explicit, catch-up or verification load, or a reread.
type Candidate struct {
	Base                int64
	SnapshotDigest      string
	ProfileGeneration   int64
	ProfileFileDigest   string
	ConfigurationDigest string
	DescriptorVersion   int
	Snapshot            json.RawMessage
	Full                bool
	Started             time.Time
	Claim               *LoaderClaim
}

// SameIdentity reports whether c and h are one complete configured identity: the same snapshot
// digest, profile generation, profile-file digest, configuration digest and descriptor version.
// Revision and validation are not compared.
func (c Candidate) SameIdentity(h Head) bool {
	return c.SnapshotDigest == h.SnapshotDigest && c.ProfileGeneration == h.ProfileGeneration &&
		c.ProfileFileDigest == h.ProfileFileDigest && c.ConfigurationDigest == h.ConfigurationDigest &&
		c.DescriptorVersion == h.DescriptorVersion
}

// The scheduled loader's bounds. An attempt has LoaderAttempt from the moment its claim commits
// for its listing, reconstruction, validation and commit; its claim lapses LoaderLease after the
// claim, the 15 seconds more leaving room for cancellation and rollback; and a process that finds
// another's live claim looks again LoaderRecheck later, however far that claim's expiry, so a
// release ahead of the expiry reaches it within that long, while one that finds a pending retry
// looks again at the moment it may claim. Each is capped at the end of the attempt's period. A
// known failure releases its attempt and sets the period's shared retry time LoaderBackoff later
// (LoaderBackoffAfter).
const (
	LoaderAttempt = 120 * time.Second
	LoaderLease   = 135 * time.Second
	LoaderRecheck = 5 * time.Second
)

// LoaderBackoffAfter is the wait a known failure of the period's attempt number sets before the
// next claim of that period: 15, 30 and 60 seconds after the first three attempts and 120 after
// every later one. It counts attempts, an abandoned one among them, since the period row holds
// no other count.
func LoaderBackoffAfter(attempt int64) time.Duration {
	switch {
	case attempt <= 1:
		return 15 * time.Second
	case attempt == 2:
		return 30 * time.Second
	case attempt == 3:
		return 60 * time.Second
	default:
		return 120 * time.Second
	}
}

// LoaderClaim is one committed scheduled attempt: the period it serves, named by its length and
// its UTC start aligned to the Unix epoch, the attempt's own identity, the process that holds it,
// the moment it lapses by PostgreSQL's clock, and its number within the period. A Candidate that
// carries one commits only while the period row still names this attempt, unserved and unexpired.
type LoaderClaim struct {
	PeriodSeconds int64
	PeriodStart   time.Time
	AttemptID     string
	ClaimantID    string
	ClaimUntil    time.Time
	AttemptNumber int64
}

// PeriodEnd is the moment claim's period ends.
func (c LoaderClaim) PeriodEnd() time.Time {
	return c.PeriodStart.Add(time.Duration(c.PeriodSeconds) * time.Second)
}

// LoaderRequest asks for the claim of one period for one process: the period is the one the
// scheduled due time falls in, never the moment of asking. Inspect is a starting process's look:
// it claims only an unserved attempt the row already holds for that period, and creates no
// attempt of a period nobody has claimed. Now is the claimant's own clock, which the claim
// transaction reads after every lock wait and just before it reads PostgreSQL's clock, so the
// attempt's deadline (LoaderAnswer.Deadline) stands on that clock and counts that read's answer,
// the commit and the answer's way back, never the wait for the registry lock or the row; nil
// leaves Deadline unset.
type LoaderRequest struct {
	PeriodSeconds int64
	PeriodStart   time.Time
	ClaimantID    string
	Inspect       bool
	Now           func() time.Time
}

// LoaderState is what a claim request came to.
type LoaderState string

const (
	// LoaderClaimed: the request committed a new attempt (LoaderAnswer.Claim).
	LoaderClaimed LoaderState = "claimed"
	// LoaderServed: an attempt already served the period.
	LoaderServed LoaderState = "served"
	// LoaderHeld: another attempt holds an unexpired claim.
	LoaderHeld LoaderState = "held"
	// LoaderBackoff: a known failure set a retry time this process has not reached.
	LoaderBackoff LoaderState = "backoff"
	// LoaderSuperseded: the row holds a later period than the one asked for.
	LoaderSuperseded LoaderState = "superseded"
	// LoaderEnded: the period asked for has ended.
	LoaderEnded LoaderState = "ended"
	// LoaderNotStarted: the period asked for has not begun by PostgreSQL's clock.
	LoaderNotStarted LoaderState = "not_started"
	// LoaderUnclaimed: an inspection found no attempt of the period to take part in.
	LoaderUnclaimed LoaderState = "unclaimed"
)

// LoaderAnswer is what a claim request came to: its State, and for LoaderClaimed the committed
// Claim, the attempt's Budget, LoaderAttempt or the period's remaining time if less, both by
// PostgreSQL's clock, and its Deadline: the claimant's own clock (LoaderRequest.Now) as it stood
// just before PostgreSQL's clock was read, plus Budget, the moment by that clock the attempt's
// whole load, validation and commit must have ended however late the answer arrives, so a Budget
// the period's end cut short is not stretched by the time that read took to answer. No time of one
// clock is compared with the other's. Recheck is, for a request that took no claim, how long after
// the database's clock read this process should look again: LoaderRecheck while another's claim is
// live, so a release before its expiry is found within that long; the time until the shared retry
// time, and LoaderRecheck past it for its own failure's; the time until a period that has not
// begun starts; and zero for not before the next period.
type LoaderAnswer struct {
	State    LoaderState
	Claim    LoaderClaim
	Budget   time.Duration
	Deadline time.Time
	Recheck  time.Duration
}

// LoaderPeriod is the durable period row of one period length as stored: scheduling state alone,
// never a policy, digest, revision or validation time. Found is false where no period of that
// length was ever claimed. RetryAt is zero where no known failure set one.
type LoaderPeriod struct {
	Found         bool
	PeriodSeconds int64
	PeriodStart   time.Time
	AttemptID     string
	ClaimantID    string
	ClaimUntil    time.Time
	AttemptNumber int64
	RetryAt       time.Time
	Served        bool
}

// DecideClaim is what request comes to against row, the period row of request's length as the
// claim transaction locked it (Found false for none), at now, PostgreSQL's clock read after every
// lock wait of that transaction. A claim lapses at ClaimUntil and a retry falls due at RetryAt
// exactly; the process whose attempt failed waits LoaderRecheck past RetryAt, while every other
// may claim at it. A live claim is looked at again LoaderRecheck later however far its expiry, as
// its holder may fail and release it early, and a pending retry at its eligibility. A claimed
// answer carries the new attempt's number, period and claimant, a lapse at the earlier of now plus
// LoaderLease and the period's end, and the Budget; the caller adds the attempt's identity as it
// writes the row.
func DecideClaim(row LoaderPeriod, request LoaderRequest, now time.Time) LoaderAnswer {
	start := request.PeriodStart.UTC()
	end := start.Add(time.Duration(request.PeriodSeconds) * time.Second)
	switch {
	case row.Found && row.PeriodStart.After(start):
		return LoaderAnswer{State: LoaderSuperseded}
	case !end.After(now):
		return LoaderAnswer{State: LoaderEnded}
	case start.After(now):
		return LoaderAnswer{State: LoaderNotStarted, Recheck: start.Sub(now)}
	}
	current := row.Found && row.PeriodStart.Equal(start)
	if !current && request.Inspect {
		return LoaderAnswer{State: LoaderUnclaimed}
	}
	attempt := int64(1)
	if current {
		switch {
		case row.Served:
			return LoaderAnswer{State: LoaderServed}
		case row.ClaimUntil.After(now):
			return LoaderAnswer{State: LoaderHeld, Recheck: LoaderRecheck}
		}
		if !row.RetryAt.IsZero() {
			eligible := row.RetryAt
			if row.ClaimantID == request.ClaimantID {
				eligible = eligible.Add(LoaderRecheck)
			}
			if eligible.After(now) {
				return LoaderAnswer{State: LoaderBackoff, Recheck: eligible.Sub(now)}
			}
		}
		attempt = row.AttemptNumber + 1
	}
	until := now.Add(LoaderLease)
	if until.After(end) {
		until = end
	}
	return LoaderAnswer{
		State:  LoaderClaimed,
		Claim:  LoaderClaim{PeriodSeconds: request.PeriodSeconds, PeriodStart: start, ClaimantID: request.ClaimantID, ClaimUntil: until, AttemptNumber: attempt},
		Budget: min(LoaderAttempt, end.Sub(now)),
	}
}

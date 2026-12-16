// Package cistore holds the ingest-side aggregation of GitHub CI observations.

// Each check_run and check_suite webhook, and the workflow event a workflow_run names for its check
// suite, folds into a per-commit State record in a JetStream KV bucket via compare-and-swap rather
// than being published raw; concurrent observations of one commit share one write (see update). A
// summary loop (see loop.go) emits one checks envelope when a commit is quiet
// and its recorded CI work is complete; it runs a pass only when a cached record
// changed or one it waits on falls due. All coordination state lives in
// KV, so aggregation is durable, restart-safe, and correct across listener
// replicas; the in-memory state is a rebuildable WatchAll read-cache and the
// queue of observations waiting for their commit's write.
package cistore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
)

// recordBudget bounds how long one write of a commit's record retries. It retries a lost
// compare-and-swap, and a transient KV error (kvErrorLasts), from a fresh read. Concurrent
// observations of one commit within this process are combined into one write (update), so the
// writers that conflict on the KV revision are the few that remain: the summary loop's settlement
// transitions and another listener task during a deploy. Each backs off with jitter before
// retrying, so a bounded time budget lets them serialize rather than a fixed attempt count. The
// transient errors it outlasts are a NATS reconnect (a request refused while the connection
// reconnects, since the reconnect buffer is off, and a request that was in flight when the
// connection went away, given up on at the rewatch that follows the reconnect: kvCall) and a
// JetStream 503 while a server restarts.
// A caller that queues behind a write in progress waits for that write and then its own, so a
// Record can take two budgets, and RecordWait holds it to that, every KV call included. The webhook
// handler records a check_run once for each PR it lists, one after another, under one context for
// the delivery (webhook.GitHubHandler), so a delivery listing k PRs can take up to 2k budgets
// unless that context ends first; that needs a write to lose its compare-and-swap for its whole
// budget, and after combining only the summary loop's transitions and another listener task's
// batches write the same record. The summary loop's transitions (casState) answer no request and
// still wait the JetStream MaxWait.
const recordBudget = 2 * time.Second
const recordBackoffCap = 50 * time.Millisecond

// RecordWait bounds one Record, RecordSuite or RecordSuiteEvent as a whole: the wait for a write it
// queues behind and its own write, two budgets (update). A read through nats.go's legacy KV handle
// takes no context and waits up to the JetStream MaxWait (10 s, Open), and a write's create or
// update is sent under the write's context (write), so each KV call is waited for only until this
// wait, or the caller's context, ends (kvCall): a silent bus fails the record then rather than
// holding it, and every caller queued behind it, for the MaxWait. Within that wait a call is still
// waited for past its write's own budget, so a server that stalls for less and then answers loses
// nothing.
//
// It is exported so a test of another package can read this bound, the deadline a record arms on
// the store's clock, rather than copy it.
const RecordWait = 2 * recordBudget

// checkRunID is a GitHub check-run id. Records written before ids were
// validated at ingress carry it as a decimal string; new records carry a
// number. Id-less legacy checks omit the field when they are persisted again.
type checkRunID uint64

func (id *checkRunID) UnmarshalJSON(raw []byte) error {
	var n uint64
	if err := json.Unmarshal(raw, &n); err == nil && n > 0 {
		*id = checkRunID(n)
		return nil
	}
	var legacy string
	if err := json.Unmarshal(raw, &legacy); err == nil {
		if n, err := strconv.ParseUint(legacy, 10, 64); err == nil && n > 0 {
			*id = checkRunID(n)
			return nil
		}
	}
	return fmt.Errorf("cistore: check run ID %s is not a positive integer", raw)
}

// Check is the last-known state of a single named check for a commit.
type Check struct {
	Name       string     `json:"name,omitempty"`
	CheckRunID checkRunID `json:"check_run_id,omitempty"`
	URL        string     `json:"url"`
	Status     string     `json:"status"`     // queued|in_progress|completed
	Conclusion string     `json:"conclusion"` // success|failure|... ("" until completed)
	// ObservedAt orders observations of this run (completion, else start).
	ObservedAt string `json:"observed_at"`
	// AppID is the id of the GitHub App that posted the run, as the observation carries it
	// (contracts.CIObservation.AppID), and empty where the observation named none. A listener or
	// a Dispatch of an earlier release drops it at its next write of the record.
	AppID string `json:"app_id,omitempty"`
	// SuiteID is the check suite the run is of (contracts.CIObservation.SuiteID), empty where the
	// observation named none and on every run written before the record kept it.
	SuiteID string `json:"suite_id,omitempty"`
	// MergeWindow says the listener first wrote this run with the merge window's mark
	// (mergeWindowRun, WithMergeWindowApp). The run is named contracts.MergeWindowCheck and its
	// App matches that setting. The snapshot (Hash) leaves a marked run out.
	// Every later write of the same CheckRunID keeps the stored mark, including an unmarked run.
	// A Writer never first marks a run. A window run it discovers after a lost webhook is ordinary
	// and can re-arm the head once. An earlier-release writer drops the mark, after which the same
	// run remains ordinary even when a configured listener writes it again.
	MergeWindow bool `json:"merge_window,omitempty"`
	// Concluded is the newest run of this name below CheckRunID in the run's own suite that
	// concluded (concludes), kept while the run has not: with graph-only CI a pull_request workflow
	// run skips a job that another counted run of the same head runs, and the skipped job's check
	// run can have the higher id, which alone would hide the other run's failure. The name's
	// concluded run, which the snapshot takes and the settlement names in concluded_runs while the
	// check's own run is skipped (SummaryOf), is the newest such run among every candidate of the
	// name (State.concluded); it decides no group and no check_runs entry. A concluded run never
	// comes from another suite, so the runs of a suite found uncounted leave with every concluded run
	// of theirs. The zero value is none. A listener of the release before ignores it on read and
	// drops it at its next write, as an earlier writer drops AppID.
	Concluded ConcludedRun `json:"concluded,omitzero"`
}

// ConcludedRun is the run a check keeps below its own (Check.Concluded): its id, GitHub's
// conclusion word of it, its link and when it concluded. It is a value, so two checks still
// compare whole (applyCheckRun).
type ConcludedRun struct {
	CheckRunID checkRunID `json:"check_run_id"`
	Conclusion string     `json:"conclusion"`
	URL        string     `json:"url"`
	ObservedAt string     `json:"observed_at"`
}

// UnmarshalJSON reads records written by deployed listeners: their checks
// carry updated_at instead of observed_at. The retired updated_at becomes
// observed_at.
func (check *Check) UnmarshalJSON(data []byte) error {
	type checkAlias Check
	*check = Check{}
	wire := struct {
		*checkAlias
		ObservedAt *string `json:"observed_at"`
		UpdatedAt  string  `json:"updated_at"`
	}{checkAlias: (*checkAlias)(check)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.ObservedAt != nil {
		check.ObservedAt = *wire.ObservedAt
		return nil
	}
	check.ObservedAt = wire.UpdatedAt
	return nil
}

// Suite is the last-known state of one GitHub check suite for a commit. Its status is the one
// GitHub reports, but for a workflow run waiting for a person to approve it (awaitsApproval),
// which GitHub reports completed with the conclusion action_required and which is written with the
// status waiting (approvalWaitStatus), its conclusion and NoPullRequest kept. A listener that
// writes no mark keeps a suite's status and holds GitHub Actions' suite that has not completed, so
// it holds such a head too; NoPullRequest alone it drops at its next write, and it would settle the
// head green. A record written before the listener stopped taking a suite before
// it completes (contracts.GithubCIObservations) may hold a run_count field of its suites, which
// this release no longer reads and the next write of the record drops.
type Suite struct {
	ID         string `json:"id"`
	AppID      string `json:"app_id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	ObservedAt string `json:"observed_at"`
	// NoPullRequest says GitHub listed no pull request on the suite
	// (contracts.CIObservation.SuiteListsNoPullRequest), as it lists none on a fork's suite. It is
	// false where GitHub listed one, and on every suite written before this field, so a suite an
	// earlier writer wrote completed holds no head on it (suiteHolds); one written waiting holds by
	// its status, with the field or without it. The snapshot (Hash) leaves it out.
	NoPullRequest bool `json:"no_pull_request,omitempty"`
}

// Status is the newest commit status of one context on a commit (statusRead.apply), in success,
// failure, error or pending, with its creator. A status is an entry of its own kind: a check run of
// its name is another entry, it never stands for a check run nor for the tester or architect check
// run that carries a verdict, and it takes no part in whether the head is ready to settle
// (SettlementReady). Dispatch's CI reconcile records it from GitHub's read of the head; no webhook
// does, since a status event names no pull request.
type Status struct {
	Context string `json:"context"`
	State   string `json:"state"` // success|failure|error|pending
	// CreatedAt is GitHub's created_at, which orders two statuses of one context.
	CreatedAt   string `json:"created_at"`
	URL         string `json:"url"`
	Description string `json:"description"`
	// ObservedAt is when the record took this status, in Unix milliseconds (as LastEventAt).
	ObservedAt int64 `json:"observed_at"`
	// CreatorLogin and CreatorID are the account that created the status, as GitHub named it
	// (contracts.StatusObservation), empty and 0 where it named none.
	CreatorLogin string `json:"creator_login,omitempty"`
	CreatorID    int64  `json:"creator_id,omitempty"`
}

// SettlementClaim is the durable right to publish one settlement snapshot.
// Claims prevent replicas from publishing the same episode concurrently.
// Verify says the claim waits for a GitHub read before it publishes (verify.go),
// which gives it a longer life before another replica may reclaim it or take it
// over (claimWindow). ID identifies that claim across refresh and takeover, even
// if a deleted record is recreated with the same generation, snapshot and clock.
// A verify request names that ID and generation; only their surviving claim may
// adopt it. Claims with no request keep an empty ID. ClaimedAt is when the holder
// last wrote the claim, at its claim, takeover (TakeOverClaim) or last refresh:
// a takeover writes a later one to fence the earlier holder out.
// An older writer drops fields it does not know. A missing ID proves no ownership.
// ReclaimSettlement moves an unidentified claim's generation before a listener claims it again
// with a fresh ID and request. With verify on, an older Dispatch that drops IDs settles no head.
type SettlementClaim struct {
	ID         string `json:"id,omitempty"`
	Hash       string `json:"hash"`
	Generation uint64 `json:"generation"`
	ClaimedAt  int64  `json:"claimed_at"`
	Verify     bool   `json:"verify,omitempty"`
}

// sameHolder reports whether c is the claim of claimID and generation as its holder last wrote
// it at claimedAt. The ID names the claim's incarnation and ClaimedAt its holder within that ID,
// which a refresh or a takeover rewrites. Callers add the snapshot and record checks their
// transition requires.
func (c *SettlementClaim) sameHolder(claimID string, generation uint64, claimedAt int64) bool {
	return c != nil && c.ID == claimID && c.Generation == generation && c.ClaimedAt == claimedAt
}

// State is the aggregated set of checks, suites and commit statuses for one (owner, repo, PR
// number, head SHA).
type State struct {
	Owner  string           `json:"owner"`
	Repo   string           `json:"repo"`
	Number string           `json:"number"`
	SHA    string           `json:"sha"`
	Checks map[string]Check `json:"checks"`
	Suites map[string]Suite `json:"suites"`
	// Statuses holds the newest commit status of each context, keyed by context (statusRead.apply),
	// and is left out of a record that holds none.
	Statuses map[string]Status `json:"statuses,omitempty"`
	// StatusesUnread says the last read of the head's commit statuses did not take every status
	// GitHub holds, or the record could not hold one it took, so GitHub may hold a newer status of
	// a context than Statuses keeps (statusRead.apply).
	StatusesUnread bool `json:"statuses_unread,omitempty"`
	// StatusesMarked counts the reads that left the record's statuses unread, each one moving it,
	// so a whole read that began before one of them (statusRead.since) does not leave them read.
	// The snapshot (Hash) leaves it out.
	StatusesMarked uint64 `json:"statuses_marked,omitempty"`
	// SuiteEvents holds, for each check suite whose GitHub Actions workflow event a writer learned,
	// that event, keyed by suite id; a suite absent from it has an unknown event. The snapshot (Hash)
	// leaves it out.
	SuiteEvents map[string]string `json:"suite_events,omitempty"`
	// SuiteRuns holds, for each check name key, the newest run of the name in each suite that is
	// counted or of an unknown event (counts), keyed by suite id ("" for a run whose suite is
	// unknown), for every such run but the one Checks holds for the name, which has the highest id
	// (placeCandidates); it holds no empty map. No run of a suite whose event GitHub does not count is
	// a candidate, and Suites holds no such suite (applySuiteEvent). Checks alone decides whether the
	// head can settle (SettlementReady) and what the settlement names; SuiteRuns keeps the runs that
	// take the place of the check's when the suite of the run Checks holds turns out uncounted. A
	// listener or a Dispatch of the release before ignores SuiteEvents, SuiteRuns and each run's
	// SuiteID, and drops them at its next write.
	SuiteRuns      map[string]map[string]Check `json:"suite_runs,omitempty"`
	LastEventAt    int64                       `json:"last_event_at"`
	Generation     uint64                      `json:"generation"`
	EmittedCount   uint64                      `json:"emitted_count"`
	SettledEmitted bool                        `json:"settled_emitted"`
	Claim          *SettlementClaim            `json:"claim,omitempty"`
	// Overflowed says the listener never settles this head again, because the head is past what it
	// can publish: a check run or check suite was refused because it would take the record past
	// maxRecordBytes or the record's settlement past maxSettlementBytes even with no commit status
	// in the record (write), or NATS refused the settlement itself (markOverflowed, from the
	// summary loop). A commit status never marks a record overflowed: at a bound it gives way to
	// the check runs (write). A head that settled before it overflowed keeps its last settlement;
	// nothing supersedes it.
	Overflowed bool `json:"overflowed,omitempty"`
	// Webhook says a webhook has written this record: the listener's webhook route set it
	// (Store.Record, Store.RecordSuite, Store.RecordSuiteEvent), and a read of the head written into
	// the record keeps it.
	// Only a record with it carries its head on by itself (carries), since only then do webhooks
	// keep it as the head's CI changes. A record without it is read again by Dispatch's pass on a
	// wait of its own while the pull request is open at that commit, and the listener asks no read
	// of it (cachedRecord's waiting): one Dispatch's read made, as of a fork's head, whose webhooks
	// name no pull request and which the listener drops, and one last written by a listener or a
	// Dispatch that does not know the field, which drops it -- every record in the bucket when this
	// release is deployed, and one a writer of the release before writes again during the roll. The
	// snapshot (Hash) leaves it out.
	Webhook bool `json:"webhook,omitempty"`
	// WebhookAt is when, in Unix milliseconds on the listener's clock, a listener's webhook last
	// wrote the record (marked): the time of its mark, which Dispatch's pass tells the listener it
	// runs beside by (Writer.ReadMarks). A read of Dispatch's written into the record
	// keeps it, so no read or write of Dispatch's makes a mark newer. A listener that marks records
	// but predates the field writes the mark without it and drops it at each write;
	// such a record's mark is as old as its last event (LastEventAt), and the next read
	// Dispatch writes into it keeps that time here before the write moves the last event. The
	// snapshot (Hash) leaves it out.
	WebhookAt int64 `json:"webhook_at,omitempty"`
	// Schema is recordSchema on every record this listener writes (encodeRecord). A record last
	// written by a listener that settled only a pull request's head has none (legacyBacklog). An
	// older listener ignores the field, and its own writes drop it. A listener of a release before
	// commit statuses drops Statuses the same way, at its next write of the record, and the
	// reconcile writes them back only once GitHub's answer for the head changes, since a pass
	// writes nothing while the head's fingerprint holds.
	Schema int `json:"schema,omitempty"`
	// VerifiedRev is the newest revision of this head's verify request (verifyKey) that Dispatch's
	// CI reconcile answered: it read the request at that revision, then read the head from GitHub
	// whole, wrote what it read into this record, and then wrote VerifiedRev (Writer.MarkVerified).
	// VerifiedStream is the identity of the bucket's stream that revision is of (streamIdentity),
	// since a bucket deleted and created again numbers its revisions from 1 again. Within one
	// stream VerifiedRev only grows. A listener that asked with ENVOY_CI_VERIFY on publishes only
	// once both answer its own request in the stream the bucket is held in (ClaimStillHeld). Hash
	// takes neither: an answer moves no snapshot. A listener of an earlier release drops both at
	// its next write of the record, as it drops Schema, which costs at most one more verify read.
	VerifiedRev    uint64 `json:"verified_rev,omitempty"`
	VerifiedStream int64  `json:"verified_stream,omitempty"`
	// VerifyHeldRev is the newest revision of this head's verify request that Dispatch's CI
	// reconcile held its answer to: it read the head from GitHub whole, wrote what it read, and
	// found a check suite GitHub still runs, so it wrote no answer and reads the head again
	// (Writer.MarkHeld, cireconcile's judgeSuites). VerifyHeldStream is the identity of the stream
	// that revision is of, as VerifiedStream is for an answer: a hold of another stream does not
	// compare with it, the next hold replaces it whatever its revision, and a listener's wait counts
	// only a hold of the stream its own request is of (verifyWait.stream). VerifyHeldAt is when
	// Dispatch last held it, in Unix milliseconds on Dispatch's clock. The listener compares
	// VerifyHeldAt only with an earlier value of its own reading, never with its own clock: a wait
	// counts a verifyTimeout towards its ERROR only where Dispatch neither answered nor held its
	// request since its last look (checkVerify). A hold is no answer, and Hash takes none of the
	// three. A listener of an earlier release ignores them and drops them at its next write of the
	// record.
	VerifyHeldRev    uint64 `json:"verify_held_rev,omitempty"`
	VerifyHeldStream int64  `json:"verify_held_stream,omitempty"`
	VerifyHeldAt     int64  `json:"verify_held_at,omitempty"`
	// VerifyStopped is the snapshot (Hash) of the last settlement episode given up: by the summary
	// loop (giveUp), its request deleted by Dispatch unanswered or its head's last observation the
	// bucket's TTL old, or by Dispatch (Writer.RetireVerify), which writes the same transition
	// (stopEpisode) with the snapshot its claim carries. VerifyStops is how many episodes of that
	// snapshot were given up in a row, and
	// VerifyRetryAt the millisecond from which a listener claims the head again: the give-up's
	// backoff, verifyBackoff doubled at each give-up of the snapshot after its first, up to
	// verifyBackoffMax (verifyBackoffAfter). VerifyRetryAt is zero for a give-up made once the
	// head's last observation was the bucket's TTL old: that head is given up for good, and its
	// record expires. While the record still hashes to VerifyStopped and VerifyRetryAt has not
	// come, no listener claims the head (verifyStopped); a new observation that moves the snapshot,
	// which is any but a run of the merge window's own (Check.MergeWindow), ends the stop at once,
	// and so does Dispatch's clear of it (Writer.ClearVerifyStop), which empties all three.
	// A listener of an earlier release drops all three at its next write.
	VerifyStopped string `json:"verify_stopped,omitempty"`
	VerifyStops   int    `json:"verify_stops,omitempty"`
	VerifyRetryAt int64  `json:"verify_retry_at,omitempty"`
	// SettledHash is the snapshot (Hash) of a published settlement verified by Dispatch.
	// MarkSettled writes it after a Verify claim and preserves it across resettlements of that
	// snapshot. A publication with verify off cannot establish it.
	// Each of these changes clears it, whether or not the change re-arms anything: an ordinary
	// check run, a suite, a suite's uncounted workflow event or a commit status change that re-arms
	// the record, and any write that moves the snapshot (sealRecord). A change and its return
	// therefore cannot preserve verification. A marked merge-window run keeps it, as do writes that
	// change neither the snapshot nor the settlement: a claim, a verify answer, a run's App or suite
	// alone, a suite's listing alone, a counted suite's workflow event, or a commit status's newer
	// time in the same state of the same creator. While SettledHash equals Hash, the summary loop
	// can settle the head again without a verify request (resettles).
	// An earlier-release writer drops it, which costs the next settlement a verify read.
	SettledHash string `json:"settled_hash,omitempty"`
	// ExpiresAt, LastExpiresAt and MultiKey are what one read of a head through a settler's Reader
	// found of the keys it folded into this state (Reader.Head, WithSettlerLookup): when the first
	// of those keys leaves the bucket, its earliest put plus the bucket's MaxAge, when the last of
	// them does, its latest put plus the MaxAge, both zero where the bucket has no MaxAge, and
	// whether more than one key was folded. The bucket's own expiry decides them, so no record
	// carries them: they are never written, never decoded and never part of the snapshot (Hash).
	ExpiresAt     time.Time `json:"-"`
	LastExpiresAt time.Time `json:"-"`
	MultiKey      bool      `json:"-"`
}

// recordSchema stamps every record this listener writes.
const recordSchema = 1

// encodeRecord stamps st with recordSchema and encodes an observation's write. casState stamps
// listener transitions too. The writer's guarded stop and clear preserve the existing schema.
func encodeRecord(st *State) ([]byte, error) {
	st.Schema = recordSchema
	return json.Marshal(st)
}

// handoverGrace is how long past its debounce a record without a schema can still settle, so every
// such record admitted is at most debounce+handoverGrace old. Five minutes is the smallest round
// figure above the startup floor in the table in
// docs/solutions/architecture-patterns/envoy-ci-summary.md, the time a stop-then-start compose
// deploy of a listener with the GitHub webhook route takes from the old listener's SIGTERM to the
// new one's first pass, so a head that finished during a degraded handover still settles; a wider
// grace would only make admitted settlements later. That doc holds the derivation, its constants and the dated measurements.
const handoverGrace = 5 * time.Minute

// legacyBacklog reports whether r is a head-gated listener's leftover: it has no schema and its
// last event is at least debounce plus handoverGrace before now. A record without a schema settles
// only in [debounce, debounce+handoverGrace) after its last event; past that it never settles, and
// it stays settled_emitted false with no schema until the bucket's seven-day TTL expires it, which
// is expected. An observation that changes the record stamps it, and the commit then settles as any
// other; a stamped record is never held back, so a settlement pending across a restart still
// publishes. Seven days after the last head-gated listener stops, no record without a schema
// remains.
//
// A record without a schema whose last_event_at is ahead of this listener's clock publishes once
// wall time reaches its band. Raising ENVOY_CI_DEBOUNCE moves the band's far edge with it, so a
// restart with a larger debounce admits the records whose last event falls in the added slice.
func legacyBacklog(r cachedRecord, now int64, debounce time.Duration) bool {
	return r.Schema == 0 && now-r.LastEventAt >= (debounce+handoverGrace).Milliseconds()
}

// due reports whether r is waiting to settle at now: unsettled, not given up at now
// (verifyStopped), ready (SettlementReady), quiet for debounce since its last event, and not a
// head-gated listener's leftover (legacyBacklog).
func due(r cachedRecord, now int64, debounce time.Duration) bool {
	return !r.SettledEmitted &&
		!verifyStopped(r, now) &&
		r.ready &&
		now-r.LastEventAt >= debounce.Milliseconds() &&
		!legacyBacklog(r, now, debounce)
}

// UnmarshalJSON maps the retired resettled marker to the durable fact that
// this record emitted at least one settlement.
func (state *State) UnmarshalJSON(data []byte) error {
	type stateAlias State
	*state = State{}
	wire := struct {
		*stateAlias
		Resettled bool `json:"resettled"`
	}{stateAlias: (*stateAlias)(state)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if (wire.Resettled || state.SettledEmitted) && state.EmittedCount == 0 {
		state.EmittedCount = 1
	}
	return nil
}

// retiredHeadKind marks the head record an earlier listener kept per pull request under its own
// key, to settle only a pull request's head. Settlements do not depend on the head, so nothing
// writes or reads one; a record left in the bucket waits out its TTL uncached.
const retiredHeadKind = "head"

// Key derives a KV-safe key from the commit identity, each segment spelled as the CI evidence
// contract spells one (cievidence.Segment), which is lossless for GitHub's names. The key is never
// parsed back (State carries the identity fields), so it only needs to be unique and valid per
// commit.
func Key(owner, repo, number, sha string) string {
	return cievidence.Segment(owner) + "." +
		cievidence.Segment(repo) + ".pr" +
		cievidence.Segment(number) + "." +
		cievidence.Segment(sha)
}

// Hash is a stable, order-independent fingerprint of the CI state. It includes
// check-run attempts and check-suite state so a re-run becomes a distinct
// delivery even when it resolves to the same conclusion. It includes every
// candidate of each name, the run Checks holds and those SuiteRuns holds, by its
// id, status and conclusion, and never the suite a run is of nor any suite's
// workflow event (SuiteEvents), so a run whose suite a read restores moves
// nothing, and a record with no SuiteRuns hashes as it did before the record kept
// them. It includes each commit status's context and state, and its creator's id
// and lower-cased login where the status names an id, as a status's own entry
// beside the checks', so a new context, a changed state or a creator a reader
// would trust differently moves the snapshot, a new time, link, description or a
// login's case does not, and a record with no status creator id hashes as it did
// before the record kept creators. It includes whether the record's statuses are
// unread (StatusesUnread) only where they are, so a record never marked hashes as
// it did before the mark existed. For
// included checks it includes the name's concluded run (State.concluded), its id
// and conclusion, only where the name keeps one, so a new concluded run moves
// the snapshot and a record that keeps none hashes as it did before checks kept
// one.
//
// It leaves out every run of the merge window's own (Check.MergeWindow): the
// snapshot is the CI runs a verify answer verified, apart from the run the merge
// window posts about them, so such a run moves neither the snapshot nor, through
// sealRecord, the Generation, and a record with no such run hashes as it did
// before the record marked them.
func (s State) Hash() string {
	snapshot := s.snapshot()
	return hex.EncodeToString(snapshot[:])
}

// snapshot is the fingerprint Hash writes, as its bytes: what the store's copy keeps of the
// record's runs, suites and statuses (cachedRecord). It takes every check run but the merge
// window's own (Check.MergeWindow; Hash says why). The listener and Dispatch both write records
// and both compute it (sealRecord's generation, a claim's hash), so it reads the record alone:
// the mark the writing store set, never a setting of the store that computes it.
func (s State) snapshot() [sha256.Size]byte {
	h := sha256.New()
	checkNames := make([]string, 0, len(s.Checks))
	for name, check := range s.Checks {
		if !check.MergeWindow {
			checkNames = append(checkNames, name)
		}
	}
	sort.Strings(checkNames)
	for _, name := range checkNames {
		check := s.Checks[name]
		h.Write([]byte("check\x00" + name + "\x00" + strconv.FormatUint(uint64(check.CheckRunID), 10) + "\x00" + check.Status + "\x00" + check.Conclusion + "\x01"))
		if concluded := s.concluded(name); concluded != (ConcludedRun{}) {
			h.Write([]byte("concluded\x00" + name + "\x00" + strconv.FormatUint(uint64(concluded.CheckRunID), 10) + "\x00" + concluded.Conclusion + "\x01"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.SuiteRuns)) {
		runs := slices.SortedFunc(maps.Values(s.SuiteRuns[name]), checkOrder)
		for _, run := range runs {
			if !run.MergeWindow {
				h.Write([]byte("suiterun\x00" + name + "\x00" + strconv.FormatUint(uint64(run.CheckRunID), 10) + "\x00" + run.Status + "\x00" + run.Conclusion + "\x01"))
			}
		}
	}
	suiteIDs := make([]string, 0, len(s.Suites))
	for id := range s.Suites {
		suiteIDs = append(suiteIDs, id)
	}
	sort.Strings(suiteIDs)
	for _, id := range suiteIDs {
		suite := s.Suites[id]
		h.Write([]byte("suite\x00" + id + "\x00" + suite.AppID + "\x00" + suite.Status + "\x00" + suite.Conclusion + "\x01"))
	}
	for _, name := range statusContexts(s.Statuses) {
		status := s.Statuses[name]
		line := "status\x00" + name + "\x00" + status.State
		if status.CreatorID != 0 {
			line += "\x00" + strconv.FormatInt(status.CreatorID, 10) + "\x00" + strings.ToLower(status.CreatorLogin)
		}
		h.Write([]byte(line + "\x01"))
	}
	if s.StatusesUnread {
		h.Write([]byte("statuses unread\x01"))
	}
	var snapshot [sha256.Size]byte
	h.Sum(snapshot[:0])
	return snapshot
}

// head is the head the record is of.
func (s State) head() contracts.CIHead {
	return contracts.CIHead{Owner: s.Owner, Repo: s.Repo, Number: s.Number, SHA: s.SHA}
}

// statusContexts returns the contexts of statuses in order, nil when it holds none.
func statusContexts(statuses map[string]Status) []string {
	if len(statuses) == 0 {
		return nil
	}
	contexts := make([]string, 0, len(statuses))
	for name := range statuses {
		contexts = append(contexts, name)
	}
	sort.Strings(contexts)
	return contexts
}

type Store struct {
	mu sync.RWMutex
	// cache is the copy of the bucket: a row of each record (cachedRecord), its revision fence,
	// marks and read epoch (kvwatch.Copy), which every write site reaches through. A record it
	// removes is a change for the summary loop (removedLocked).
	cache kvwatch.Copy[cachedRecord]
	// watcher feeds the cache and holds the handle the store writes through. Every watcher it
	// installs reads the whole bucket again (ciCache): the cache keeps every record through the
	// read and removes those the read found no evidence of only once it completes. The summary
	// loop schedules from the cache alone (no KV fallback) and learns of its changes through the
	// change feed, so a dead watcher silently stops summaries; Ping exposes its terminal error to
	// the listener, which re-establishes the watcher or exits for Docker to restart.
	watcher *kvwatch.Watcher

	// kv is the one seam a store reaches its bucket through: every record read and write takes
	// its handle from it (write, ClaimStillHeld, CarriesHead), and casState takes the same handle
	// with the epoch it fences on from the watcher itself (kvwatch.Watcher.Handle). The
	// listener's store (Open) takes the cache watcher's handle, which Rewatch moves to the new
	// connection on every reconnect, so each attempt takes the handle installed last; a writer
	// (OpenWriter) has no watcher and holds one bound handle instead.
	kv func() bus.KeyValue

	// The change feed, guarded by mu. feedAttached says a summary loop consumes it
	// (attachSummary). While it is set, changed holds the keys whose cached record changed since
	// the loop last took them (takeChanges), and cacheReset says the cache was emptied for a
	// recreated bucket since then. changedWake carries one wake-up for any number of changes; a
	// send never blocks.
	feedAttached bool
	changed      map[string]struct{}
	cacheReset   bool
	changedWake  chan struct{}

	// rewatchMu guards rewatched, which Rewatch closes and replaces. Rewatch runs on every NATS
	// reconnect and when the listener's self-health rebuilds a watcher, so a write's KV call still
	// waiting when it closes may have been sent on a connection that went away (kvCall).
	rewatchMu sync.Mutex
	rewatched chan struct{}

	// combineMu guards combiners, which holds, for each commit's record, the mutations waiting to
	// be written to it (update).
	combineMu sync.Mutex
	combiners map[string]*keyCombiner

	// logger writes the store's JSON lines, which an alarm can count (write).
	logger *logging.Logger

	// clock times the store's RecordWait contexts, write retry budgets and backoffs, and the
	// summary loop's grid. It also supplies record and claim timestamps. WithClock and
	// WithWriterClock replace the production clock.Real() for tests.
	// Bus-owned request limits and legacy JetStream MaxWait remain separate: ReadStreamState
	// applies its client's bucket-read limit, and leader reads add that limit when their parent
	// reports no deadline. The server keeps the bucket's expiry on its own wall clock.
	clock clock.Clock
	// verify says the summary loop asks Dispatch's CI reconcile for a GitHub read of a head
	// before it publishes the head's settlement (WithVerify, verify.go). Off, it publishes as
	// soon as it holds the claim, as every listener before ENVOY_CI_VERIFY did.
	verify bool
	// mergeWindowApp is the GitHub App whose run named contracts.MergeWindowCheck the listener
	// marks as the merge window's own (WithMergeWindowApp, applyCheckRun).
	// It is empty in every Writer and in a listener configured to mark no run.
	mergeWindowApp string
	// summaryObserver observes the natural summary passes when explicitly configured for a test.
	summaryObserver SummaryObserver
	// ttl is the expiry the store opened the bucket with (WithTTL): a verify wait whose head's last
	// observation is this old is given up at its next verifyTimeout (checkVerify), and a head given
	// up once its last observation is this old is given up for good (stopVerify). Zero, in a
	// writer's store, which gives nothing up.
	ttl time.Duration
	// maxAge is the MaxAge of the bucket in milliseconds, as the store last read it from the
	// bucket's status (learnMaxAge, which the expiry sweep runs: keepExpiry), 0 until a read has
	// answered and maxAgeNone where the bucket has none. The server removes a record that old with
	// no marker, so the watcher delivers nothing for it, and the copy drops its row by this age
	// itself (cached, sweepExpired). While it is 0 no row is dropped for its age.
	maxAge atomic.Int64
	// casHook, when set, runs in each write attempt after the attempt read the record and before
	// its compare-and-swap (write, casRecord): a test makes another write land there, so the
	// attempt loses its compare-and-swap and retries. Nil in every store but a test's.
	casHook func(key string)
	// queueHook, when set, runs with a record's key after each place where a caller may have
	// joined or left that record's queue of callers waiting to be written (update, leave,
	// writeBatch), once combineMu is let go. It runs where the queue did not change too: leave runs
	// it for a caller whose mutation writeBatch had already taken out of the queue into the batch
	// being written, which leaves the queue as it was. So a listener reads the queue again on each
	// run and takes no run for a change: a test waits on it for a caller to have queued
	// (waitQueued) rather than asking the queue at a pace. Nil in every store but a test's.
	queueHook func(key string)
}

type openOpts struct {
	replicas        int
	ttl             time.Duration
	clock           clock.Clock
	verify          bool
	summaryObserver SummaryObserver
	mergeWindowApp  string
}

// Option configures Open.
type Option func(*openOpts)

// WithReplicas sets the deployment's replica count (bus.ReplicasEnvVar, default 1) for the CI
// state bucket: the count a new bucket is created at, and the count an existing bucket with fewer
// copies is raised to at open (bus.EnsureKeyValue) and by the listener's keeper after it
// (bus.WithKeptBuckets). It stays there while every program of the deployment carries one count.
func WithReplicas(n int) Option {
	return func(o *openOpts) {
		if n > 0 {
			o.replicas = n
		}
	}
}

// WithTTL sets the per-key expiry so stale per-commit state auto-cleans.
func WithTTL(d time.Duration) Option {
	return func(o *openOpts) {
		if d > 0 {
			o.ttl = d
		}
	}
}

// WithClock sets the clock the store's own waits are timed on, clock.Real() by default (Store.clock).
func WithClock(c clock.Clock) Option {
	return func(o *openOpts) {
		if c != nil {
			o.clock = c
		}
	}
}

// WithVerify turns on the listener's verify-before-announce (ENVOY_CI_VERIFY=on): the summary
// loop publishes a head's settlement only after Dispatch's CI reconcile has read the head from
// GitHub after the loop asked (verify.go).
func WithVerify(on bool) Option {
	return func(o *openOpts) {
		o.verify = on
	}
}

// WithMergeWindowApp names the GitHub App that posts the merge window's own check run
// (ENVOY_MERGE_WINDOW_APP_ID): a run named contracts.MergeWindowCheck that this App posted is
// written into the head's record marked (Check.MergeWindow), unless the record already holds the
// same run, which keeps the mark it holds, and while the head's settlement waits on its verify
// answer it takes no claim away and starts no verify request (applyCheckRun). Empty, the default,
// counts no run as the merge window's, so every run re-arms as it always did.
func WithMergeWindowApp(id string) Option {
	return func(o *openOpts) { o.mergeWindowApp = id }
}

// WithSummaryObserver observes the summary loop's natural scheduling decisions and completed
// passes. It does not request or reschedule passes; nil leaves the loop unobserved.
func WithSummaryObserver(observer SummaryObserver) Option {
	return func(o *openOpts) { o.summaryObserver = observer }
}

// Open connects the CI-state KV bucket and starts the WatchAll cache. The bucket is one a
// listener copies, which bus.EnsureKeyValue creates only through a test fixture's connection
// (bus.CreateCopiedBucketsOn), and otherwise answers bus.ErrBucketMissing. Mirrors store.Open:
// the cache is populated asynchronously by watch() so Open never blocks on per-key Gets. The store
// and its cache watcher log through logger. ctx bounds the bucket's open (bus.EnsureKeyValue).
func Open(ctx context.Context, nc *nats.Conn, logger *logging.Logger, opts ...Option) (*Store, error) {
	o := openOpts{replicas: 1, ttl: bus.CIStateBucketMaxAge, clock: clock.Real()}
	for _, f := range opts {
		f(&o)
	}
	js, err := bus.JetStreamOn(nc, nats.MaxWait(10*time.Second))
	if err != nil {
		return nil, err
	}
	kv, err := bus.EnsureKeyValue(ctx, nc, js, &nats.KeyValueConfig{
		Bucket:   bus.CIStateBucket,
		Replicas: o.replicas,
		Storage:  nats.FileStorage,
		TTL:      o.ttl,
	})
	if err != nil {
		return nil, err
	}
	s := &Store{
		combiners:       map[string]*keyCombiner{},
		rewatched:       make(chan struct{}),
		changedWake:     make(chan struct{}, 1),
		logger:          logger,
		clock:           o.clock,
		verify:          o.verify,
		summaryObserver: o.summaryObserver,
		ttl:             o.ttl,
		mergeWindowApp:  o.mergeWindowApp,
	}
	s.cache = newCICopy(s)
	s.watcher = kvwatch.New("cistore", kv, ciCache{s}, kvwatch.WithLogger(logger.Slog()))
	// The cache watcher holds the handle, so the seam asks it on every call: Rewatch moves the
	// watcher's handle to the new connection on every reconnect. It reads the field rather than
	// holding the watcher, as the calls it replaced did, so a watcher rebuilt over the same store
	// is the one asked.
	s.kv = func() bus.KeyValue { return s.watcher.KV() }
	s.watcher.Start()
	return s, nil
}

// Writer is the CI record bucket as a process that only writes it holds it: exactly RecordRuns,
// RecordSuite, RecordSuiteEvents, RecordStatusRead, RecordStatusesUnread, RecordStatusesUnasked,
// StatusMarks, CarriesHead, ReadHead, HasRecord, MaxAge,
// ReadMarks, VerifyRequests, MarkVerified, DoneVerifying, RetireVerify, ClearVerifyStop,
// ReadRequests and DoneReading, and no way to reach the store behind it. Everything else on Store
// belongs to the listener's store and would panic here: the cache, the summary loop, Ping, Rewatch,
// StopWatch, EndWatch, WaitForCacheReady and the settlement transitions all go through the watcher
// a writer has not got, so the type a caller is given offers none of them rather than a comment
// telling it which to leave alone. The one watch a writer reads through is its process's watch of
// the verify requests (requests, VerifyWatch), which every writer the process binds shares.
type Writer struct {
	store    *Store
	requests *VerifyWatch
}

type writerOpts struct {
	clock clock.Clock
}

// WriterOption configures OpenWriter.
type WriterOption func(*writerOpts)

// WithWriterClock sets the clock a writer runs on, clock.Real() by default and when c is nil, as
// WithClock does for Open's store (Store.clock): the moment it stamps on each record it writes
// (LastEventAt, which the listener's summary loop counts the debounce from) is read on it, and each
// write's record wait (RecordWait), retry budget and backoff are timed on it. The read and verify
// requests' RecordWait contexts use it too, independently of the bus's own request limits.
func WithWriterClock(c clock.Clock) WriterOption {
	return func(o *writerOpts) {
		if c != nil {
			o.clock = c
		}
	}
}

// OpenWriter binds the existing CI state bucket for a process that writes records and reads none
// of them into a cache: no watcher of the records, no cache, no change feed and no summary loop.
// It creates nothing. If bus.OpenKeyValue reports that the bucket does not exist, the caller
// can bind it again later rather than making one of its own.
//
// requests is the process's one watch of the verify requests (NewVerifyWatch), which the writer
// lists them from (VerifyRequests) and takes each one it is done with out of (DoneVerifying): a
// caller that binds a writer for each pass hands every one the same watch, which lives as long as
// the process, never as long as a writer.
//
// It takes the JetStream context beside the connection, as bus.OpenKeyValue does, so a caller
// binding through a bus.Client passes natsClient.JS() and natsClient.Connection() and reads both
// under the client's own lock: the client replaces both when it reconnects a closed connection,
// and reading either field directly would race that replacement. The two must come from one
// client, since the handle's watches go through the connection's own jetstream handle
// (bus.WrapKeyValue).
//
// The store behind a writer touches no cached state (only the watcher's hooks, ciCache, and
// casState write the cache, and a writer reaches neither), so a writer holds nothing per head and
// grows with nothing.
// It never calls Rewatch either, so the channel nextRewatch hands its KV calls never closes and a
// write of its own is never given up on for a rewatch (kvCall); it is given up on only when its
// caller's context ends. The handle stays usable across a reconnect, since nats.go reconnects the
// same *nats.Conn under it.
//
// Its options are WriterOptions alone (WithWriterClock). The listener's Open owns the bucket's
// copies and TTL, verify, the merge-window App and the summary observer.
// No Option of Open's reaches a Writer.
func OpenWriter(conn *nats.Conn, js nats.JetStreamContext, logger *logging.Logger, requests *VerifyWatch, opts ...WriterOption) (*Writer, error) {
	o := writerOpts{clock: clock.Real()}
	for _, f := range opts {
		f(&o)
	}
	kv, err := bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket)
	if err != nil {
		return nil, err
	}
	s := &Store{
		combiners: map[string]*keyCombiner{},
		rewatched: make(chan struct{}),
		logger:    logger,
		clock:     o.clock,
	}
	// One handle for the store's life: nothing moves it, since a writer has no watcher to
	// rewatch. The cache stays its zero value, since nothing a writer calls reads or writes it.
	s.kv = func() bus.KeyValue { return kv }
	return &Writer{store: s, requests: requests}, nil
}

// RecordRuns folds every check run of one head into the head's record in one compare-and-swap
// (recordRuns), and reports whether that changed it: runs the record already holds, or ones its own
// rules refuse as older, change nothing and are no news for a caller counting what a pass did.
// Restoring only a dropped AppID, or a run's suite, writes the record and reports a change without
// re-arming the head or changing its quiet period.
// The runs land together or none of them does, so a write that fails never leaves the record
// holding some of a head's finished runs without the rest.
func (w *Writer) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	return w.store.recordRuns(ctx, observations)
}

// RecordSuite folds one check_suite observation into the head's record and reports whether that
// changed it, as RecordRuns does.
func (w *Writer) RecordSuite(ctx context.Context, observation contracts.CIObservation) (bool, error) {
	return w.store.recordSuite(ctx, observation, byRead)
}

// RecordStatusRead writes one whole read of head's commit statuses into the head's record in one
// compare-and-swap (recordStatusRead), and reports whether that changed it, as RecordRuns does: a
// read that took every status GitHub listed and whose earlier writes all landed. statuses is the
// newest status of each context the read listed, and since is the record's StatusesMarked as the
// read found it before it read any of the head's check evidence (Writer.StatusMarks). The record's
// statuses are read after it only where it then holds each one listed, equal or newer, and no read
// has marked them unread since: a status the record's bounds refuse leaves them unread
// (statusRead.apply). It
// refuses, with an error and before anything is read, a status of another head, or one with no
// context or in a state other than success, failure, error and pending
// (contracts.CommitStatusState): contracts.NormalizeStatusObservation maps no other, so a caller
// that sends one has skipped that mapping.
func (w *Writer) RecordStatusRead(ctx context.Context, head contracts.CIHead, statuses []contracts.StatusObservation, since uint64) (bool, error) {
	return w.store.recordStatusRead(ctx, head, &statusRead{listed: statuses, since: since})
}

// RecordStatusesUnread writes a read of head that did not take its commit statuses whole -- its
// listing failed or held an item it could not keep, a write of what it took did not land, or its
// check runs held one it could not record, which may keep a status from proving its check -- and
// reports whether that changed the record: the record's statuses are marked unread, so none it
// kept decides, until a whole read that begins after this one is written. It marks a record that
// holds no status, and makes one where there is none, so an older read cannot write a first status
// as read after it.
func (w *Writer) RecordStatusesUnread(ctx context.Context, head contracts.CIHead) (bool, error) {
	return w.store.recordStatusRead(ctx, head, &statusRead{unread: true})
}

// RecordStatusesUnasked writes a read of head that took none of its commit statuses and saw none
// of them fail, its token holding no Commit statuses, and reports whether that changed the record:
// a record that holds statuses is marked unread, so none it kept decides, and any other is left as
// it is.
func (w *Writer) RecordStatusesUnasked(ctx context.Context, head contracts.CIHead) (bool, error) {
	return w.store.recordStatusRead(ctx, head, &statusRead{unread: true, unasked: true})
}

// RecordSuiteEvents folds the workflow events of one head's check suites into the head's record in
// one compare-and-swap, and reports whether that changed it, as RecordRuns does. Events of more
// than one head are refused before anything is read, and no event is no write.
func (w *Writer) RecordSuiteEvents(ctx context.Context, observations []contracts.SuiteEventObservation) (bool, error) {
	if len(observations) == 0 {
		return false, nil
	}
	head := observations[0]
	for _, observation := range observations[1:] {
		if observation.Owner != head.Owner || observation.Repo != head.Repo || observation.Number != head.Number || observation.SHA != head.SHA {
			return false, fmt.Errorf("cistore: suite events of %s/%s#%s@%s and %s/%s#%s@%s in one write; a write carries the events of one head",
				head.Owner, head.Repo, head.Number, head.SHA, observation.Owner, observation.Repo, observation.Number, observation.SHA)
		}
	}
	return w.store.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, w.store.marked(byRead, func(st *State) bool {
		changed := false
		for _, observation := range observations {
			if w.store.applySuiteEvent(st, observation) {
				changed = true
			}
		}
		return changed
	}))
}

// writeSource says who writes an observation into a record, which decides the record's Webhook
// mark and its time (WebhookAt): byRead is Dispatch's read of the head (Writer), which leaves the
// mark as it found it, and byWebhook is the listener's webhook (Store.Record, Store.RecordSuite,
// Store.RecordSuiteEvent), which sets it.
type writeSource int

const (
	byRead writeSource = iota
	byWebhook
)

// marked wraps mutate in what source's write does to the record's Webhook mark and its time. A
// webhook sets the mark, and the setting is itself a change worth writing, though it moves neither
// the settlement nor the quiet period: the snapshot (Hash) leaves the mark and its time out, and
// only mutate's own change re-arms the record. A webhook write that changes the record stamps the
// mark's time on the store's clock; one that changes nothing writes nothing, so it moves no time.
// A read leaves the mark as it is, so a record a read made has none and one a webhook wrote keeps
// it, and its time, through every read written into it. A read written into a marked record with
// no time, which a listener that predates WebhookAt wrote, keeps the record's last event from
// before the write as the mark's time (State.WebhookAt).
func (s *Store) marked(source writeSource, mutate func(*State) bool) func(*State) bool {
	if source == byRead {
		return func(st *State) bool {
			last := st.LastEventAt
			if !mutate(st) {
				return false
			}
			readWritten(st, last)
			return true
		}
	}
	return func(st *State) bool {
		set := !st.Webhook
		st.Webhook = true
		if !mutate(st) && !set {
			return false
		}
		st.WebhookAt = s.clock.Now().UnixMilli()
		return true
	}
}

// readWritten does to st, a record a read's write changed, what marked says a read does to the
// Webhook mark's time: last is the record's last event before the write.
func readWritten(st *State, last int64) {
	if st.Webhook && st.WebhookAt == 0 {
		st.WebhookAt = last
	}
}

// Carriage is what the bucket's records of one head say to a reader deciding whether to read the
// head from GitHub again: of every record of the head together (Writer.CarriesHead), or of one
// record alone (HeadRecord, Writer.ReadHead).
type Carriage struct {
	// Carried says the head is carried on with no one reading GitHub for it again. Of one record
	// it is that record's own rule (carries): the record overflowed, or a webhook marked it and it
	// holds a check run or a suite that holds the head. From CarriesHead it is the effective
	// answer: a record carries the head, unless the head's records folded together (MergeStates)
	// wait on an end (waitsOnAnEnd) and none of them is a marked record that itself waits on one.
	// A stopped record is not carried.
	Carried bool
	// Overflowed says a record overflowed (State.Overflowed), which no read mends.
	Overflowed bool
	// Created is when the newest of the records that carry the head was put, the latest put of
	// any of their keys, from which the bucket's MaxAge expires that key; zero where Carried is
	// false.
	Created time.Time
	// Stopped says the record's settlement episode is given up and no listener claims the head
	// while it stays so (stoppedAt): only a new observation, the stop's backoff or Dispatch's clear
	// of the stop (Writer.ClearVerifyStop) ends it.
	Stopped bool
	// Stop is what a clear of the stop is guarded on, as the record held it, and Stream the
	// identity of the bucket's stream it was read in (streamIdentity); both are zero for a record
	// that is not stopped.
	Stop   VerifyStop
	Stream int64
}

// CarriesHead answers what the bucket's records of one head say (Carriage). A record carries the
// head on by itself when a webhook has written it (State.Webhook) and it holds a check run, whose
// head settles once its runs are terminal and, while one is not, has the listener ask for a read
// of the head (read requests), or a suite that holds it (suiteHolds), which has the listener ask
// for reads too, and when it overflowed. A record of commit statuses alone, or of finished suites
// with no check run, carries nothing: no settlement comes of it and the listener asks no read of
// it. Neither does a record without the webhook mark, which may be one only Dispatch's reads
// change.
//
// Nor does a stopped record (stoppedAt), whatever it holds: no listener claims the head while the
// stop lasts, which may be for good, so a head whose pull request is open at it again would wait
// for a new observation. CarriesHead answers it as stopped, with the values a clear of the stop
// is guarded on and the stream they were read in, so the reader that reads the head again can
// end the stop (Writer.ClearVerifyStop).
//
// Only a listener that marks records ever writes the mark, so a reader tells by the marks the
// bucket's records hold (ReadMarks) whether such a listener runs.
//
// The listener keys a record by the repository as each webhook spells it, so one head can have a
// record under each spelling of its repository's name that differs in case alone. CarriesHead
// reads every one of them (headKeys, then a read of each from the stream's leader, GetFromLeader),
// never only the key of the spelling it was asked, and answers the latest put among those that
// carry the head, so an older record under the asked spelling does not hide a newer one under
// another. It reads the bucket and never a cache, so it answers from what the bucket holds rather
// than from this process's own writes: the bucket's TTL expires a key under an unchanged head, and
// a record may be deleted, after which the head must be read in full again. The scan and its reads
// share one RecordWait on the writer's clock (Store.clock), so a read the bucket does not answer
// ends with that wait's deadline rather than the handle's RequestTimeout for each key.
//
// The record under the asked spelling is read after the bucket's stream identity
// (streamIdentity), so a stopped one answers its stop with the stream read before its leader read:
// a stream read after the record could label an old stop with a recreated stream's identity. The
// stop and its label come from that ordered pair; a recreation between them leaves an older
// label, which ClearVerifyStop refuses. A stopped record under another spelling carries nothing
// and answers no stop.
//
// Even where a record carries the head, CarriesHead answers nothing carried, with no time, when the
// head's CI as a settler's Reader folds the head's records (MergeStates) waits on an end
// (waitsOnAnEnd) and none of those records is one the listener asks Dispatch to read: a record with
// the webhook mark that itself waits on an end (cachedRecord's waiting), and is not stopped. Dispatch
// then reads the head itself. A marked record whose run finished beside an unmarked record of a
// newer run of the same check still running, as a read written under another spelling of the name
// leaves them, is such a head: the fold holds the running run, and the listener asks no read of the
// unmarked record. Whether the listener reads at once, or stops, retries or backs off first,
// changes nothing here; a fold that holds an overflowed record waits on nothing a read could bring.
// The records folded are those under every spelling of the asked repository's name, the keys a
// settler's Reader folds. A lone record is judged by itself, with no fold.
func (w *Writer) CarriesHead(owner, repo, number, sha string) (Carriage, error) {
	ctx, cancel := w.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	kv := w.store.kv()
	asked := Key(owner, repo, number, sha)
	scanned, err := headKeys(ctx, w.store.clock, kv, number, sha, asked)
	if err != nil {
		return Carriage{}, err
	}
	var carriage Carriage
	var states []State
	if len(scanned) > 1 {
		states = make([]State, 0, len(scanned))
	}
	// listenerReads says a record read is one the listener asks Dispatch to read (cachedRecord's
	// waiting), which leaves the carriage as the records decide it.
	listenerReads := false
	now := w.store.clock.Now().UnixMilli()
	for _, found := range scanned {
		var stream int64
		if found.Key() == asked {
			if stream, err = streamIdentity(ctx, kv); err != nil {
				return Carriage{}, err
			}
		}
		st, created, revision, held, err := leaderRecord(ctx, kv, found.Key())
		if err != nil {
			return Carriage{}, err
		}
		stopped := held && stoppedAt(st, now)
		if stopped && found.Key() == asked {
			carriage.Stopped, carriage.Stop, carriage.Stream = true, stopOf(st, revision), stream
			carriage.Overflowed = carriage.Overflowed || st.Overflowed
		}
		if !held {
			continue
		}
		if len(scanned) > 1 {
			states = append(states, st)
		}
		if stopped {
			continue
		}
		carriage.Overflowed = carriage.Overflowed || st.Overflowed
		if carries(st) {
			carriage.Carried = true
			if created.After(carriage.Created) {
				carriage.Created = created
			}
		}
		listenerReads = listenerReads || (waitsOnAnEnd(st) && st.Webhook)
	}
	if !carriage.Carried || carriage.Overflowed || listenerReads {
		return carriage, nil
	}
	if len(states) > 1 && waitsOnAnEnd(MergeStates(states...)) {
		carriage.Carried, carriage.Created = false, time.Time{}
	}
	return carriage, nil
}

// leaderRecord reads the record under a key a scan found (headKeys) from the stream's leader
// within ctx, with when it was put and the revision it is at, and answers false where the bucket
// removed the key since.
func leaderRecord(ctx context.Context, kv bus.KeyValue, key string) (State, time.Time, uint64, bool, error) {
	entry, err := kv.GetFromLeader(ctx, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return State{}, time.Time{}, 0, false, nil
	}
	if err != nil {
		return State{}, time.Time{}, 0, false, err
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return State{}, time.Time{}, 0, false, fmt.Errorf("cistore: the record of %s does not decode: %w", entry.Key(), err)
	}
	return st, entry.Created(), entry.Revision(), true, nil
}

// HeadRecord is what one read of the bucket's record of a head under one key says
// (Writer.ReadHead): what that record alone says of the head (Carriage, by the rule CarriesHead
// reads each record by, the zero Carriage where the bucket holds no record under the key), whether
// the bucket holds a record under the head's key at all (Found), the record's snapshot
// (Snapshot), and whether the record waits on an end (WaitsOnAnEnd).
type HeadRecord struct {
	Carriage
	// Found says the bucket holds a record under the head's key, which may carry nothing; a head
	// with no record at all has none.
	Found bool
	// state is the record as the read decoded it, which Snapshot fingerprints and WaitsOnAnEnd
	// reads only when a reader asks: a reader that compares the record across a write of its own
	// takes the snapshot then, and one that asks only whether the record carries its head hashes
	// nothing.
	state State
}

// Snapshot is the record's snapshot (State.Hash) as its bytes: it moves where a check run, a suite,
// a commit status's context or state, its creator's id or login (without case), or whether the
// record's statuses are unread changes, and not where a write changes only what the snapshot
// leaves out, such as an App id or a run's suite a write restores, a suite's workflow event that
// removes nothing, whether GitHub listed a pull request on a suite, a status's time or link, the
// case of its creator's login, or the webhook mark. A head with no record has the snapshot of an
// empty one.
func (r HeadRecord) Snapshot() [sha256.Size]byte {
	return r.state.snapshot()
}

// WaitsOnAnEnd reports whether the record holds its head on something GitHub ends (waitsOnAnEnd):
// a check run that has not finished, or a suite that holds the head. A reader that finds the end
// in GitHub's answers knows the record lacks it, whether or not the record carries the head. A
// head with no record waits on nothing.
func (r HeadRecord) WaitsOnAnEnd() bool {
	return waitsOnAnEnd(r.state)
}

// SuiteEvent is the GitHub Actions workflow event a writer recorded for the head's check suite
// suiteID (State.SuiteEvents), and whether the record holds one.
func (r HeadRecord) SuiteEvent(suiteID string) (event string, known bool) {
	event, known = r.state.SuiteEvents[suiteID]
	return event, known
}

// StatusMarks is the count of reads that marked the statuses of each record of one head unread
// (State.StatusesMarked), by the record's key, as one read of the bucket found them
// (Writer.StatusMarks).
type StatusMarks struct {
	number, sha string
	byKey       map[string]uint64
}

// Of is the count of the head's record under owner and repo's spelling, 0 where the read found no
// record under it.
func (m StatusMarks) Of(owner, repo string) uint64 {
	return m.byKey[Key(owner, repo, m.number, m.sha)]
}

// StatusMarks reads the count of reads that marked the statuses unread of the head's record under
// every spelling of the repository's name (headKeys, as CarriesHead reads them), within one
// RecordWait. A whole read takes it before it reads any of the head's check evidence and hands
// RecordStatusRead the count of the record its status write goes to (StatusMarks.Of), whose
// spelling its caller may learn only from GitHub's answer, or take from a request: the read does
// not know it when it begins. It writes nothing.
func (w *Writer) StatusMarks(owner, repo, number, sha string) (StatusMarks, error) {
	ctx, cancel := w.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	kv := w.store.kv()
	scanned, err := headKeys(ctx, w.store.clock, kv, number, sha, Key(owner, repo, number, sha))
	if err != nil {
		return StatusMarks{}, err
	}
	marks := StatusMarks{number: number, sha: sha, byKey: make(map[string]uint64, len(scanned))}
	for _, found := range scanned {
		st, _, _, held, err := leaderRecord(ctx, kv, found.Key())
		if err != nil {
			return StatusMarks{}, err
		}
		if held {
			marks.byKey[found.Key()] = st.StatusesMarked
		}
	}
	return marks, nil
}

// ReadHead reads the bucket's record of one head under the key of the spelling it is asked alone
// (Key(owner, repo, number, sha)), with one KV Get, and for a stopped record the stream identity
// and then the record again from the leader (CarriesHead), and answers what CarriesHead leaves out
// (HeadRecord): whether the bucket holds a record under the key at all (Found), which tells a
// missing record from one that carries nothing, the record's snapshot (HeadRecord.Snapshot) and
// whether it waits on an end (HeadRecord.WaitsOnAnEnd). Its Carriage is what that one record says
// by CarriesHead's rule (carries), with the record's put as Created where it carries the head, or
// the stop of a stopped record; CarriesHead answers the same of the records under every spelling
// of the repository's name together, so a record under another spelling may carry a head this one
// leaves uncarried, and leaves a head uncarried where their fold waits on an end no listener asks
// a read for, though this one record carries it. It writes nothing. An error is a read that failed
// or a value that does not decode, never an absent record.
func (w *Writer) ReadHead(owner, repo, number, sha string) (HeadRecord, error) {
	key := Key(owner, repo, number, sha)
	kv := w.store.kv()
	entry, err := kv.Get(key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return HeadRecord{}, nil
	}
	if err != nil {
		return HeadRecord{}, err
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return HeadRecord{}, fmt.Errorf("cistore: the record of %s does not decode: %w", key, err)
	}
	if !stoppedAt(st, w.store.clock.Now().UnixMilli()) {
		return unstoppedRecord(st, entry.Created()), nil
	}
	read, cancel := w.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	stream, err := streamIdentity(read, kv)
	if err != nil {
		return HeadRecord{}, err
	}
	entry, err = kv.GetFromLeader(read, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return HeadRecord{}, nil
	}
	if err != nil {
		return HeadRecord{}, err
	}
	var current State
	if err := json.Unmarshal(entry.Value(), &current); err != nil {
		return HeadRecord{}, fmt.Errorf("cistore: the record of %s does not decode: %w", key, err)
	}
	if !stoppedAt(current, w.store.clock.Now().UnixMilli()) {
		return unstoppedRecord(current, entry.Created()), nil
	}
	return HeadRecord{
		Carriage: Carriage{Overflowed: current.Overflowed, Stopped: true, Stop: stopOf(current, entry.Revision()), Stream: stream},
		Found:    true,
		state:    current,
	}, nil
}

// unstoppedRecord is what one record that is not stopped says of its head (ReadHead): its own
// carriage by CarriesHead's rule (carries), with created, when it was put, as Created where it
// carries the head.
func unstoppedRecord(st State, created time.Time) HeadRecord {
	record := HeadRecord{
		Carriage: Carriage{Carried: carries(st), Overflowed: st.Overflowed},
		Found:    true,
		state:    st,
	}
	if record.Carried {
		record.Created = created
	}
	return record
}

// HasRecord answers whether the bucket holds a record of one head under any spelling of its
// repository's name that differs in case alone, and when the newest of them was put: the latest
// put of any of their keys, from which the bucket's MaxAge expires that key. It reads the keys
// alone (headKeys), within ctx and RecordWait on the writer's clock (Store.clock), and asks GitHub
// nothing.
func (w *Writer) HasRecord(ctx context.Context, owner, repo, number, sha string) (exists bool, created time.Time, err error) {
	scanned, err := headKeys(ctx, w.store.clock, w.store.kv(), number, sha, Key(owner, repo, number, sha))
	if err != nil {
		return false, time.Time{}, err
	}
	for _, entry := range scanned {
		if entry.Created().After(created) {
			created = entry.Created()
		}
	}
	return len(scanned) > 0, created, nil
}

// MaxAge answers the bucket's MaxAge, read now from its status (learnMaxAge), after which the
// server removes a key its last put has not renewed; 0 where the bucket has none.
func (w *Writer) MaxAge() (time.Duration, error) {
	if err := w.store.learnMaxAge(); err != nil {
		return 0, err
	}
	return max(time.Duration(w.store.maxAge.Load())*time.Millisecond, 0), nil
}

// carries reports whether st carries its head on by itself (Writer.CarriesHead): it overflowed,
// which no read mends, or it holds the webhook mark and a check run or a suite that holds it.
func carries(st State) bool {
	if st.Overflowed {
		return true
	}
	if !st.Webhook {
		return false
	}
	if len(st.Checks) > 0 {
		return true
	}
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return true
		}
	}
	return false
}

// Ping verifies the KV bucket is reachable and its cache watcher is alive.
func (s *Store) Ping() error {
	if err := s.watcher.Check(); err != nil {
		return err
	}
	return s.watcher.Err()
}

// Rewatch moves the cache's watcher and the handle the store writes through to conn
// (kvwatch.Watcher.Rewatch), and then gives up on every write's KV call still waiting for an
// answer (kvCall), since it runs on every reconnect: their retries take the handle it installed.
// It gives them up even when the move fails, since after a reconnect the connection they were sent
// on went away either way. The move waits on nothing past ctx, the reconnect hook's run
// (kvwatch.Watcher.Rewatch).
func (s *Store) Rewatch(ctx context.Context, conn *nats.Conn) error {
	err := s.watcher.Rewatch(ctx, conn)
	s.rewatchMu.Lock()
	close(s.rewatched)
	s.rewatched = make(chan struct{})
	s.rewatchMu.Unlock()
	return err
}

// ciCache is the store as the cache its watcher feeds (kvwatch.Cache). The hooks are its own
// type's, not the store's methods, so nothing but the watcher calls them.
type ciCache struct{ s *Store }

// BeginRead starts a read of the CI bucket (kvwatch.Copy.BeginRead). Every record stays.
func (c ciCache) BeginRead(read kvwatch.Read) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache.BeginRead(read)
	if read.Recreated && s.feedAttached {
		// The bucket was deleted and created again, so nothing the loop knew of it still stands:
		// it drops what it knew at its next pass (takeChanges), and this read tells it afresh.
		s.cacheReset = true
		s.changed = nil
		s.wakeSummary()
	}
}

// Apply takes one record the read delivered (kvwatch.Copy.Delivered), and logs a value it could not
// decode, which evicted the record. A record that moves the copy on and that the copy keeps is a
// change for the summary loop (markStoredLocked); a removal reports itself (removedLocked). A
// verify request (verifyKey) or a read request (readKey) is Dispatch's to read, and the copy keeps
// no entry of it (isRequestKey).
func (c ciCache) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	if isRequestKey(entry.Key) {
		return
	}
	s := c.s
	s.mu.Lock()
	moved := s.movedLocked(read.Epoch, entry.Key, entry.Revision)
	malformed := s.cache.Delivered(entry)
	s.markStoredLocked(entry.Key, moved)
	s.mu.Unlock()
	if malformed != nil {
		s.logger.Warn("cistore watch evicted malformed value",
			slog.String("key", entry.Key),
			slog.Uint64("revision", entry.Revision),
			slog.String("error", malformed.Error()),
		)
	}
}

// CompleteRead removes every record and fence entry the read found no evidence of: the bucket no
// longer holds it.
func (c ciCache) CompleteRead(kvwatch.Read) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache.CompleteRead()
}

// newCICopy is the copy of the CI bucket s keeps: the one place its records are decoded, each to
// its row (decodeRecord), and the one place a record the bucket no longer holds is reported to the
// summary loop. Every removal the copy makes for the bucket's sake comes through Removed -- a
// delete or purge marker, a retired head, a record it cannot decode, and a read's sweep -- so the
// loop hears of each once.
func newCICopy(s *Store) kvwatch.Copy[cachedRecord] {
	return kvwatch.NewCopy(kvwatch.Rows[cachedRecord]{Decode: decodeRecord, Removed: s.removedLocked})
}

// DecodeState is the state a put record of the bucket leaves, whose row the cache keeps
// (decodeRecord), and whether it leaves one. A retired head record, and a state stored under a key
// other than the one its identity builds, are not kept: the summary loop addresses a record by the
// key its identity builds, so a record stored under any other key could never be claimed, and it
// waits out its TTL uncached. It is exported for a reader of the bucket's watch in another
// package, which reads each put as the listener's own copy reads it.
func DecodeState(entry kvwatch.Entry) (State, bool, error) {
	var marker struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(entry.Value, &marker); err == nil && marker.Kind == retiredHeadKind {
		return State{}, false, nil
	}
	var st State
	if err := json.Unmarshal(entry.Value, &st); err != nil {
		return State{}, false, err
	}
	if entry.Key != Key(st.Owner, st.Repo, st.Number, st.SHA) {
		return State{}, false, nil
	}
	return st, true, nil
}

// removedLocked is what the copy records beside it when it removes a record for the bucket's sake
// (kvwatch.Rows.Removed): the key is a change for the summary loop. Callers hold s.mu.
func (s *Store) removedLocked(key string, _ cachedRecord) {
	s.markChangedLocked(key)
}

// movedLocked reports whether a record of key at revision, applied through a handle of epoch,
// moves the copy on from what it holds: a key it holds nothing for, or one whose fence is older.
// A record the copy already holds at that revision is no change for the summary loop -- the
// watcher delivers every write-through again, and every read of the whole bucket delivers every
// record it holds, so counting those would settle the whole fleet after each reconnect. Callers
// hold s.mu.
func (s *Store) movedLocked(epoch uint64, key string, revision uint64) bool {
	if _, cached := s.cache.Get(key); !cached {
		return true
	}
	return revision > s.cache.FenceFor(epoch, key)
}

// markStoredLocked marks key changed for the summary loop when the record just applied moved the
// copy on (moved) and the copy kept it. A record the copy keeps none of -- a retired head, a state
// under a foreign key, a value that does not decode, a delete or purge marker -- leaves the copy
// as it was, unless it took away a record the copy held, and that removal reports itself
// (removedLocked). Marking one here would mark a key the cache holds nothing for, so every read
// of the whole bucket that streamed past one, after a reconnect or a Rewatch, would wake the loop
// for a pass with nothing to look at. Callers hold s.mu.
func (s *Store) markStoredLocked(key string, moved bool) {
	if !moved {
		return
	}
	if _, kept := s.cache.Get(key); kept {
		s.markChangedLocked(key)
	}
}

// markChangedLocked adds key to the change feed and wakes the summary loop, when one is attached.
func (s *Store) markChangedLocked(key string) {
	if !s.feedAttached {
		return
	}
	if s.changed == nil {
		s.changed = map[string]struct{}{}
	}
	s.changed[key] = struct{}{}
	s.wakeSummary()
}

// wakeSummary sends the summary loop one wake-up, unless one is already waiting.
func (s *Store) wakeSummary() {
	select {
	case s.changedWake <- struct{}{}:
	default:
	}
}

// attachSummary starts the change feed for a summary loop and returns the channel that wakes it.
// Every record the cache holds counts as changed, so the loop's first pass looks at each once. A
// store feeds one summary loop at a time: a second attach panics, since two loops would split the
// feed and leave records unsettled.
func (s *Store) attachSummary() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.feedAttached {
		panic("cistore: a second summary loop attached to one store")
	}
	s.feedAttached = true
	s.changed = make(map[string]struct{}, s.cache.Len())
	for key := range s.cache.All() {
		s.changed[key] = struct{}{}
	}
	s.wakeSummary()
	return s.changedWake
}

// detachSummary stops the change feed; a later attachSummary starts it again from the whole cache.
func (s *Store) detachSummary() {
	s.mu.Lock()
	s.feedAttached = false
	s.changed = nil
	s.cacheReset = false
	s.mu.Unlock()
}

// takeChanges returns the keys whose cached record changed since the last call, and whether the
// bucket was recreated under the cache since then, and clears both. The caller owns the map
// it returns.
func (s *Store) takeChanges() (keys map[string]struct{}, reset bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys, s.changed = s.changed, nil
	reset, s.cacheReset = s.cacheReset, false
	return keys, reset
}

// maxAgeNone is maxAge for a bucket whose status answered with no MaxAge: nothing expires.
const maxAgeNone = -1

// cached returns key's row, and whether the cache holds one. A row whose record the bucket's MaxAge
// has expired (expired) is no row: cached takes it out of the copy and marks the key changed, so
// the summary loop files it again and finds nothing, and no held line, verify answer or settlement
// acts on it.
func (s *Store) cached(key string) (cachedRecord, bool) {
	s.mu.RLock()
	row, ok := s.cache.Get(key)
	s.mu.RUnlock()
	if !ok || !s.expired(row) {
		return row, ok
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, still := s.cache.Get(key); still && current.Revision == row.Revision {
		s.dropExpiredLocked(key)
	}
	return cachedRecord{}, false
}

// expired reports whether the bucket's MaxAge has expired r's record by the wall clock, the clock
// the server expires records by, never a summary pass's own now, which a test moves. It answers
// false until the store has read the bucket's MaxAge (learnMaxAge), and for a row with no stored
// time.
func (s *Store) expired(r cachedRecord) bool {
	age := s.maxAge.Load()
	return age > 0 && r.stored != 0 && r.stored <= time.Now().UnixMilli()-age
}

// dropExpiredLocked takes key's row out of the copy for its record's expiry, with the key's fence
// entry (Copy.Forget): the server has removed that record and every earlier revision of the key, so
// no result the fence would drop is still on its way, and a kept entry would grow the fence by one
// key for each record the bucket expires until a completed read of the bucket. It marks the key a
// change for the summary loop. Callers hold s.mu.
func (s *Store) dropExpiredLocked(key string) {
	s.cache.Forget(key)
	s.markChangedLocked(key)
}

// learnMaxAge reads the bucket's MaxAge from its status, one request bounded by the JetStream
// context's wait, and keeps it for expired. A read that fails changes nothing.
func (s *Store) learnMaxAge() error {
	status, err := s.kv().Status()
	if err != nil {
		return err
	}
	age := int64(maxAgeNone)
	if ttl := status.TTL(); ttl > 0 {
		age = ttl.Milliseconds()
	}
	s.maxAge.Store(age)
	return nil
}

// sweepExpired drops from the copy every row whose record the bucket's MaxAge has expired: a row the
// summary loop never reads again, such as a settled head's, would otherwise stay until a read of the
// whole bucket. The expiry sweep runs it each expirySweep (keepExpiry); MaxAge is days, so the walk
// of every row costs nothing beside it.
func (s *Store) sweepExpired() {
	if s.maxAge.Load() <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, row := range s.cache.All() {
		if s.expired(row) {
			s.dropExpiredLocked(key)
		}
	}
}

// storedAt reads key's record as the bucket stored it at revision: the record a row of revision
// was made from, whole (cachedRecord). The stream's leader answers it, with the stream message get
// every listener's grant holds (bus.KeyValue.GetRevisionFromLeader), within RecordWait on the
// store's clock. It answers nats.ErrKeyNotFound only where the bucket holds no put of key at
// revision: a later write of the key replaced it, since the bucket keeps one revision of each key,
// a marker stands there, or the stream removed the record.
func (s *Store) storedAt(key string, revision uint64) (State, error) {
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	entry, err := s.kv().GetRevisionFromLeader(ctx, key, revision)
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		return State{}, err
	}
	return st, nil
}

// WatchErr is the cache watcher's terminal error, or nil while it runs.
func (s *Store) WatchErr() error {
	return s.watcher.Err()
}

// NeedsRead reports whether the copy does not follow its bucket with no read under way to make it,
// which only a Rewatch repairs (kvwatch.Watcher.NeedsRead).
func (s *Store) NeedsRead() bool {
	return s.watcher.NeedsRead()
}

// Disconnected says the connection the cache's watcher reads through was lost
// (kvwatch.Watcher.Disconnected).
func (s *Store) Disconnected() {
	s.watcher.Disconnected()
}

// StopWatch retires the cache's watcher for a shutdown (kvwatch.Watcher.Stop).
func (s *Store) StopWatch() {
	s.watcher.Stop()
}

// EndWatch ends the cache's watchers at shutdown, within ctx, while the connection still carries
// requests (kvwatch.Watcher.End).
func (s *Store) EndWatch(ctx context.Context) {
	s.watcher.End(ctx)
}

// WaitForCacheReady blocks until the watcher has delivered every existing key, or until ctx is
// done.
func (s *Store) WaitForCacheReady(ctx context.Context) error {
	return s.watcher.WaitReady(ctx)
}

// Record folds one check observation of a webhook into the per-commit state via CAS, waiting for
// it no longer than ctx allows (update), and sets the record's webhook mark (marked). It answers
// the error alone, which is the shape webhook.CIRecorder takes and all the webhook handler has a
// use for.
func (s *Store) Record(ctx context.Context, observation contracts.CIObservation) error {
	_, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, s.marked(byWebhook, func(st *State) bool {
		return s.applyCheckRun(st, observation)
	}))
	return err
}

// recordRuns folds every check run of observations, all of one head, into that head's record as
// one mutation, so one compare-and-swap writes them all or none (update, write), and reports
// whether any of them changed the record. Each run goes through the record's own rules
// (applyCheckRun), in the order given, exactly as it would written alone. A write past the
// record's bounds is refused whole, as one webhook's observation past them is: the record is
// written as it was, marked Overflowed, so it never settles on part of the head (write, atBounds).
// Runs of more than one head are refused before anything is read, and no run is no write.
func (s *Store) recordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	if len(observations) == 0 {
		return false, nil
	}
	head := observations[0]
	for _, observation := range observations[1:] {
		if observation.Owner != head.Owner || observation.Repo != head.Repo || observation.Number != head.Number || observation.SHA != head.SHA {
			return false, fmt.Errorf("cistore: check runs of %s/%s#%s@%s and %s/%s#%s@%s in one write; a write carries the runs of one head",
				head.Owner, head.Repo, head.Number, head.SHA, observation.Owner, observation.Repo, observation.Number, observation.SHA)
		}
	}
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, s.marked(byRead, func(st *State) bool {
		changed := false
		for _, observation := range observations {
			if s.applyCheckRun(st, observation) {
				changed = true
			}
		}
		return changed
	}))
}

// applyCheckRun folds one check run into st and reports whether that changed it. The record keeps,
// for each name, the newest run of each suite that is counted or of an unknown event (counts): the
// candidates of the name, the one with the highest id in Checks and the others in SuiteRuns
// (placeCandidates). A run of a suite whose event GitHub does not count enters no record and
// changes nothing, unless the record holds the same run with no suite, as a writer that kept no
// suites wrote it: that run leaves the record with it, as does a concluded run of its id.
//
// Within its suite a run meets the rules a run of its name always met. An observation of the same
// run that may not replace the held one (observationMayReplace, which ranks a finished run over a
// running or queued one) changes nothing, and neither does one st already holds. A run older than
// the one its suite holds (checkRunIDIsOlder) changes nothing either, unless it concludes
// (concludes) while the held run does not and may replace the held run's concluded run
// (concludedMayReplace): it is then that concluded run (Check.Concluded). A newer run keeps the
// held run as its concluded run where the held run concludes, and the held run's concluded run
// where it does not; a run that concludes keeps none, since it decides its check alone. A run with
// no suite that the record holds under the id of a run that names its suite is that run, and moves
// to the suite before the rules apply; a run that names no suite, of the id of a run the record
// holds in a suite, is that run, and meets it there.
//
// A change stamps the record's LastEventAt on the store's clock. The record keeps the App that
// posted each run (Check.AppID) and the suite it is of (Check.SuiteID). An observation that differs
// from the held run only in the App or the suite it names is written and moves neither the
// settlement nor the quiet period, as a suite's listing alone does (recordSuite): neither is a new
// fact of the head's CI. A record written before the record kept them holds neither, and a writer
// of an earlier release drops both at each write, so a read writes the same run back with them,
// which must take no claim away.
//
// A run already held under the same CheckRunID keeps its stored mark (Check.MergeWindow).
// Only a new run takes the store's mark (mergeWindowRun), and a Writer marks no new run.
// A window run first found by Dispatch therefore counts as ordinary and can re-arm the head once.
// The snapshot leaves marked runs out, so changing a stored mark at each writer's configuration
// would move the snapshot and Generation and invalidate a waiting claim.
// A configured listener therefore keeps an unmarked run unmarked, including a run whose mark an
// earlier-release writer dropped. Losing that mark costs at most one more verify round per run.
//
// A run of the merge window's own (mergeWindowRun, marked Check.MergeWindow) that takes the place
// of no run or of an earlier run of the window's is written and re-arms nothing but a settled
// record: the snapshot leaves both out (Hash), so the CI runs an answer verified stand. While the
// head's settlement waits on its verify answer, the run takes no claim away and starts no new
// verify request: the claim, its snapshot and its one request stay, and the settlement the answer
// publishes is built from the record as it then stands (ClaimStillHeld), which names the window's
// newest run. On a settled head the run re-arms the record but keeps SettledHash.
// If the earlier settlement was verified, the loop settles again without a verify request
// (resettles), naming the new run so a merger held by the window wakes on that settlement.
//
// Every other change of a candidate -- a run that is not the merge window's, and the window's run
// in the place of a run of its name that was not (a run of that name from another App, or an
// earlier run that holds no mark), whose snapshot moves -- re-arms the record (rearm), which takes
// a held claim away, and clears SettledHash, whether or not rearm acted.
func (s *Store) applyCheckRun(st *State, observation contracts.CIObservation) bool {
	key, suite, id := observation.CheckName, observation.SuiteID, checkRunID(observation.CheckRunID)
	if !st.counts(suite) {
		if !st.dropUnsuitedRun(key, id) {
			return false
		}
		st.LastEventAt = s.clock.Now().UnixMilli()
		rearm(st)
		st.SettledHash = ""
		return true
	}
	runs := st.candidatesOf(key)
	if suite == "" {
		for held, run := range runs {
			if held != "" && run.CheckRunID == id {
				suite = held
				break
			}
		}
	}
	moved, folded := false, false
	if unsuited, ok := runs[""]; ok && suite != "" && unsuited.CheckRunID == id {
		delete(runs, "")
		unsuited.SuiteID = suite
		if held, ok := runs[suite]; ok {
			unsuited, folded = foldRuns(held, unsuited), true
		}
		runs[suite], moved = unsuited, true
	}
	current, held := runs[suite]
	next := Check{
		Name:       observation.CheckName,
		CheckRunID: id,
		URL:        observation.URL,
		Status:     observation.Status,
		Conclusion: observation.Conclusion,
		ObservedAt: observation.ObservedAt,
		AppID:      observation.AppID,
		SuiteID:    suite,
	}
	if held && next.CheckRunID == current.CheckRunID {
		next.MergeWindow = current.MergeWindow
	} else {
		next.MergeWindow = s.mergeWindowRun(observation)
	}
	if held {
		next = applyToSuiteRun(current, next)
		if current == next && !moved {
			return false
		}
	}
	runs[suite] = next
	st.placeCandidates(key, runs)
	if held && !folded {
		named := current
		named.AppID = next.AppID
		if named == next {
			return true
		}
	}
	st.LastEventAt = s.clock.Now().UnixMilli()
	if next.MergeWindow && (!held || current.MergeWindow) {
		if st.SettledEmitted {
			rearm(st)
		}
		return true
	}
	rearm(st)
	st.SettledHash = ""
	return true
}

// applyToSuiteRun is the run current's suite holds once run, a newer observation of the same
// suite, meets current by the rules applyCheckRun names: current itself where run changes nothing.
func applyToSuiteRun(current, run Check) Check {
	next := run
	switch {
	case checkRunIDIsOlder(uint64(run.CheckRunID), uint64(current.CheckRunID)):
		if !concludes(run) || concludes(current) || !concludedMayReplace(run, current.Concluded) {
			return current
		}
		next = current
		next.Concluded = run.concludedRun()
	case run.CheckRunID == current.CheckRunID:
		if !observationMayReplace(run.ObservedAt, current.ObservedAt, run.Status, current.Status) {
			return current
		}
		next.Concluded = current.Concluded
	case concludes(current):
		next.Concluded = current.concludedRun()
	default:
		next.Concluded = current.Concluded
	}
	if concludes(next) {
		next.Concluded = ConcludedRun{}
	}
	return next
}

// counts reports whether st counts the runs of the check suite suite: a suite whose GitHub Actions
// workflow event st does not know, a run that names no suite among them, since GitHub may never
// name the event, and a suite whose event GitHub evaluates for the pull request
// (contracts.CountedWorkflowEvent). A run of another App counts whatever its suite: only an Actions
// suite has a workflow event.
func (st State) counts(suite string) bool {
	event, known := st.SuiteEvents[suite]
	return !known || contracts.CountedWorkflowEvent(event)
}

// candidatesOf is every run st holds of the name key, by suite id: Checks[key] and SuiteRuns[key].
func (st State) candidatesOf(key string) map[string]Check {
	runs := make(map[string]Check, len(st.SuiteRuns[key])+1)
	for suite, run := range st.SuiteRuns[key] {
		runs[suite] = run
	}
	if check, ok := st.Checks[key]; ok {
		if held, ok := runs[check.SuiteID]; ok {
			check = foldRuns(held, check)
		}
		runs[check.SuiteID] = check
	}
	return runs
}

// candidateNames is every name key st holds a run of, in Checks or SuiteRuns.
func (st State) candidateNames() []string {
	names := slices.Collect(maps.Keys(st.Checks))
	for name := range st.SuiteRuns {
		if _, ok := st.Checks[name]; !ok {
			names = append(names, name)
		}
	}
	return names
}

// placeCandidates writes runs, every run of the name key by suite id, into st: the run with the
// highest id into Checks, the others into SuiteRuns, and the name nowhere where runs is empty.
// SuiteRuns holds no empty map.
func (st *State) placeCandidates(key string, runs map[string]Check) {
	topSuite, found := "", false
	for suite, run := range runs {
		if !found || checkOrder(run, runs[topSuite]) > 0 {
			topSuite, found = suite, true
		}
	}
	if found {
		if st.Checks == nil {
			st.Checks = map[string]Check{}
		}
		st.Checks[key] = runs[topSuite]
	} else {
		delete(st.Checks, key)
	}
	var rest map[string]Check
	for suite, run := range runs {
		if suite != topSuite {
			if rest == nil {
				rest = make(map[string]Check, len(runs)-1)
			}
			rest[suite] = run
		}
	}
	if rest != nil {
		if st.SuiteRuns == nil {
			st.SuiteRuns = map[string]map[string]Check{}
		}
		st.SuiteRuns[key] = rest
		return
	}
	delete(st.SuiteRuns, key)
	if len(st.SuiteRuns) == 0 {
		st.SuiteRuns = nil
	}
}

// foldRuns is the one run of a suite that a and b, two runs or two copies of one run of it, leave,
// in either order: the one checkOrder ranks higher, keeping as its concluded run the newest run
// below it that concluded among the other run and both their concluded runs, and none where it
// concludes itself.
func foldRuns(a, b Check) Check {
	if checkOrder(a, b) < 0 {
		a, b = b, a
	}
	kept := newerConcluded(a.Concluded, b.Concluded)
	if b.CheckRunID < a.CheckRunID && concludes(b) {
		kept = newerConcluded(kept, b.concludedRun())
	}
	if concludes(a) {
		kept = ConcludedRun{}
	}
	a.Concluded = kept
	return a
}

// newerConcluded is the newer of two concluded runs: the higher id, and of one id the later time it
// was observed at (observedOrder), then the rest of it as written. None, the zero value, has no id.
func newerConcluded(a, b ConcludedRun) ConcludedRun {
	if cmp.Or(
		cmp.Compare(a.CheckRunID, b.CheckRunID),
		observedOrder(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.URL, b.URL)) >= 0 {
		return a
	}
	return b
}

// concluded is the concluded run of the name key that the snapshot and the settlement take: the
// newest run below the run Checks holds that concluded, among every candidate of the name and each
// one's own concluded run (Check.Concluded), and none where the held run concludes itself. Every
// candidate is counted or of an unknown event, so a run of an uncounted suite is never the
// concluded run. A record with no SuiteRuns answers the check's own concluded run.
func (st State) concluded(key string) ConcludedRun {
	top := st.Checks[key]
	if concludes(top) {
		return ConcludedRun{}
	}
	kept := top.Concluded
	for _, run := range st.SuiteRuns[key] {
		if run.CheckRunID >= top.CheckRunID {
			continue
		}
		kept = newerConcluded(kept, run.Concluded)
		if concludes(run) {
			kept = newerConcluded(kept, run.concludedRun())
		}
	}
	return kept
}

// dropUnsuitedRun takes out of st the run of the name key with no suite whose id is id, and every
// concluded run of the name with that id, and reports whether it took any: a writer that kept no
// suites wrote that run, and a run of the same id that names an uncounted suite says it is one
// GitHub does not count.
func (st *State) dropUnsuitedRun(key string, id checkRunID) bool {
	runs := st.candidatesOf(key)
	dropped := false
	if unsuited, ok := runs[""]; ok && unsuited.CheckRunID == id {
		delete(runs, "")
		dropped = true
	}
	for suite, run := range runs {
		if run.Concluded.CheckRunID == id {
			run.Concluded = ConcludedRun{}
			runs[suite] = run
			dropped = true
		}
	}
	if dropped {
		st.placeCandidates(key, runs)
	}
	return dropped
}

// dropSuite takes the check suite suite, and every run of it, out of st, and reports whether st
// held the suite or a run of it.
func (st *State) dropSuite(suite string) bool {
	_, dropped := st.Suites[suite]
	delete(st.Suites, suite)
	for _, key := range st.candidateNames() {
		runs := st.candidatesOf(key)
		if _, ok := runs[suite]; ok {
			delete(runs, suite)
			st.placeCandidates(key, runs)
			dropped = true
		}
	}
	return dropped
}

// concludes reports whether c is a run that concluded with a word other than skipped: completed,
// with a conclusion classify reads as an end (a completed run with none is still running), and
// with a run id. Without an id nothing orders the run below a newer one of its name, and the record
// writes a concluded run's id even when it is 0, which checkRunID refuses to read back. A neutral
// run concludes: its job chose that conclusion, where a skipped job ran nothing.
func concludes(c Check) bool {
	return c.CheckRunID > 0 && c.Status == "completed" && !cievidence.Conclusion(c.Conclusion).RanNothing() && classify(c) != catRunning
}

// concludedRun is c as the concluded run of a newer run of its name (Check.Concluded).
func (c Check) concludedRun() ConcludedRun {
	return ConcludedRun{CheckRunID: c.CheckRunID, Conclusion: c.Conclusion, URL: c.URL, ObservedAt: c.ObservedAt}
}

// concludedMayReplace reports whether run, which concludes, may replace kept, the concluded run its
// check keeps: a run with a higher id may, as may the same run observed no earlier, ordered as two
// finished observations of one run are (observationMayReplace). The zero kept, none, has no id, so
// any run may replace it.
func concludedMayReplace(run Check, kept ConcludedRun) bool {
	if run.CheckRunID != kept.CheckRunID {
		return run.CheckRunID > kept.CheckRunID
	}
	return observationMayReplace(run.ObservedAt, kept.ObservedAt, run.Status, "completed")
}

// mergeWindowRun reports whether the listener may first mark observation as the window's run:
// its name is contracts.MergeWindowCheck and its App matches WithMergeWindowApp.
// The name alone proves nothing. A Writer or a listener given no App marks no new run.
func (s *Store) mergeWindowRun(observation contracts.CIObservation) bool {
	return s.mergeWindowApp != "" && observation.CheckName == contracts.MergeWindowCheck && observation.AppID == s.mergeWindowApp
}

// RecordSuite folds a check_suite observation of a webhook into the per-commit state, waiting for
// it no longer than ctx allows (update), and sets the record's webhook mark (marked). It answers
// the error alone, as Record does.
func (s *Store) RecordSuite(ctx context.Context, observation contracts.CIObservation) error {
	_, err := s.recordSuite(ctx, observation, byWebhook)
	return err
}

// RecordSuiteEvent folds the workflow event of a workflow_run webhook's check suite into the head's
// record, waiting for it no longer than ctx allows (update), and sets the record's webhook mark
// (marked). It answers the error alone, as Record does.
func (s *Store) RecordSuiteEvent(ctx context.Context, observation contracts.SuiteEventObservation) error {
	_, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, s.marked(byWebhook, func(st *State) bool {
		return s.applySuiteEvent(st, observation)
	}))
	return err
}

// applySuiteEvent folds the workflow event of one check suite into st and reports whether that
// changed it. An event st already holds changes nothing. An event GitHub counts (counts) is
// written and re-arms nothing: it removes nothing, and a run of the suite counted before it was
// known. An event GitHub does not count takes the suite and its runs out of st (dropSuite), so the
// newest counted run of each name stands again, and where it took anything that is a change of the
// head's CI: it re-arms the record, clears SettledHash and restarts the quiet period. Later runs and
// suites of that suite change nothing (applyCheckRun, recordSuite).
func (s *Store) applySuiteEvent(st *State, observation contracts.SuiteEventObservation) bool {
	suite, event := observation.SuiteID, observation.Event
	if suite == "" || event == "" {
		return false
	}
	if held, known := st.SuiteEvents[suite]; known && suiteEventOrder(event, held) <= 0 {
		return false
	}
	if st.SuiteEvents == nil {
		st.SuiteEvents = map[string]string{}
	}
	st.SuiteEvents[suite] = event
	if contracts.CountedWorkflowEvent(event) || !st.dropSuite(suite) {
		return true
	}
	st.LastEventAt = s.clock.Now().UnixMilli()
	rearm(st)
	st.SettledHash = ""
	return true
}

// suiteEventOrder ranks two events named for one suite, above zero where a prevails: an event
// GitHub does not count over one it counts, then the lesser word. GitHub names one event for a
// workflow run, so two never differ; the rank only makes the outcome of every order the same, as
// the runs an uncounted event took out never come back.
func suiteEventOrder(a, b string) int {
	return cmp.Or(boolOrder(!contracts.CountedWorkflowEvent(a), !contracts.CountedWorkflowEvent(b)), strings.Compare(b, a))
}

// CIRun is the run that proves a check named name for the CI App appID (decimal string) at this
// record's head: among the candidates of the name (Checks and SuiteRuns under
// contracts.CheckNameKey(name)), the run whose AppID equals appID with the highest CheckRunID. An
// empty appID never matches, not even a run that names no App. Every candidate is counted or of an
// unknown event, so CIRun filters by the App alone; it is the one selector of a check's run.
func (s State) CIRun(name, appID string) (Check, bool) {
	if appID == "" {
		return Check{}, false
	}
	var found Check
	for _, run := range s.candidatesOf(contracts.CheckNameKey(name)) {
		if run.AppID == appID && run.CheckRunID > found.CheckRunID {
			found = run
		}
	}
	return found, found.CheckRunID > 0
}

// recordSuite is the one body both forms of RecordSuite share, and reports whether the
// observation changed the head's record: an observation that repeats the stored suite changes
// nothing, and so does a suite whose workflow event GitHub does not count (counts), which the
// record never holds. One that differs from the stored suite only in whether GitHub listed a pull
// request on it (NoPullRequest) is written and moves neither the settlement nor the quiet period,
// as a newer commit status in the same state and of the same creator does (statusRead.apply): the
// snapshot (Hash) leaves that fact out, and a listener of the release before writes the record
// without it, so a Dispatch writing it back after each such write must not re-arm a head that
// listener has claimed or settled. Every other change re-arms the head, clears SettledHash and
// restarts the quiet period.
//
// A workflow run waiting for a person to approve it (awaitsApproval), from either source, is
// written with the status waiting (approvalWaitStatus), its conclusion action_required and
// NoPullRequest kept. A listener that writes no mark keeps a suite's status and holds GitHub
// Actions' suite that has not completed, so it holds such a head, where NoPullRequest alone it
// drops at its next write and settles the head green. An observation is ordered against the stored
// suite by the status GitHub reported for it (reportedStatus), so the same observation of the
// suite, written completed at the same updated_at by a writer that knows no waiting status, is
// replaced by this form, which re-arms the record as any new state of a suite does; and GitHub's
// approved suite, at a newer updated_at, replaces this form. A record a listener that writes no
// mark wrote again holds the form without NoPullRequest, and the next read writes it back as a
// change of the listing alone.
func (s *Store) recordSuite(ctx context.Context, observation contracts.CIObservation, source writeSource) (bool, error) {
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, s.marked(source, func(st *State) bool {
		if !st.counts(observation.SuiteID) {
			return false
		}
		if st.Suites == nil {
			st.Suites = map[string]Suite{}
		}
		next := Suite{
			ID:            observation.SuiteID,
			AppID:         observation.AppID,
			Status:        observation.Status,
			Conclusion:    observation.Conclusion,
			ObservedAt:    observation.ObservedAt,
			NoPullRequest: observation.SuiteListsNoPullRequest,
		}
		if awaitsApproval(next) {
			next.Status = approvalWaitStatus
		}
		if current, ok := st.Suites[observation.SuiteID]; ok {
			if !observationMayReplace(observation.ObservedAt, current.ObservedAt, observation.Status, reportedStatus(current)) || current == next {
				return false
			}
			relisted := current
			relisted.NoPullRequest = next.NoPullRequest
			if relisted == next {
				st.Suites[observation.SuiteID] = next
				return true
			}
		}
		st.Suites[observation.SuiteID] = next
		rearm(st)
		st.SettledHash = ""
		st.LastEventAt = s.clock.Now().UnixMilli()
		return true
	}))
}

// recordStatusRead folds one read of head's commit statuses into the head's record in one
// compare-and-swap, and reports whether that changed it (statusRead.apply). A status of another
// head, or one with no context or in a state the record does not keep
// (contracts.CommitStatusState), is refused before anything is read.
func (s *Store) recordStatusRead(ctx context.Context, head contracts.CIHead, read *statusRead) (bool, error) {
	for _, observation := range read.listed {
		if observation.Owner != head.Owner || observation.Repo != head.Repo || observation.Number != head.Number || observation.SHA != head.SHA {
			return false, fmt.Errorf("cistore: commit status %q of %s/%s#%s@%s in a read of %s/%s#%s@%s; a read carries the statuses of one head",
				observation.Context, observation.Owner, observation.Repo, observation.Number, observation.SHA, head.Owner, head.Repo, head.Number, head.SHA)
		}
		if observation.Context == "" || !contracts.CommitStatusState(observation.State) {
			return false, fmt.Errorf("cistore: commit status %q in state %q not recorded: the record keeps a status in success, failure, error or pending alone",
				observation.Context, observation.State)
		}
	}
	read.clock = s.clock
	return s.combine(ctx, State{Owner: head.Owner, Repo: head.Repo, Number: head.Number, SHA: head.SHA}, &pendingMutation{statuses: read})
}

// statusRead is one read of a head's commit statuses as a write carries it (recordStatusRead).
type statusRead struct {
	// listed is the newest status of each context a whole read listed, and since the record's
	// StatusesMarked as that read found it before it read any of the head's check evidence.
	listed []contracts.StatusObservation
	since  uint64
	// unread says the read took not every status GitHub holds, and unasked that it took none and
	// saw none fail, so it marks only a record that holds statuses.
	unread, unasked bool
	clock           clock.Clock
	// recorded is the contexts of the listed statuses the last apply recorded, which give way at the
	// record's bounds (atBounds).
	recorded []string
}

// apply folds the read into st and reports whether that changed it. The record keeps the newest
// status of each context by GitHub's created_at (statusMayReplace), in success, failure, error or
// pending, with its creator, so an older status than the kept one changes nothing and a newer
// pending status replaces an earlier success. A new context, or a newer status in another state, of
// another creator id or of another login (compared without case, as GitHub compares logins), moves
// the snapshot (Hash): it re-arms a settled head, clears SettledHash and restarts its quiet period,
// as a late check run does, so the head settles again. A newer status in the same state of the same
// creator is recorded, its time, link, description and the login's case replacing the kept ones,
// and moves neither the snapshot nor the quiet period, so no settlement follows it.
//
// The record's statuses are then unread (StatusesUnread) where the read did not take every status
// GitHub holds or the record does not hold each one listed, and each such read moves
// StatusesMarked: a status a reader would take from the record might not be its context's newest.
// A whole read leaves them read only where no read has moved StatusesMarked since it began
// (since), so a whole read that began before a read that found them incomplete, and lands after
// it, leaves them unread for a later whole read to read. A change of the mark moves the snapshot
// and re-arms a settled head as a changed status does, so what a reader decided from the kept
// statuses is decided again; StatusesMarked alone moves neither. A read that asked for no status
// marks a record that holds none nothing, as no kept status can decide there.
//
// statuses is unset where the read's statuses give way at the record's bounds (atBounds): no listed
// status is recorded, and a record left lacking one is marked unread where it holds any status, or
// where dropped says the write dropped the statuses it held to fit, which leaves the mark room. One
// that holds none is left as it is, so the mark alone never takes a record past its bound.
func (r *statusRead) apply(st *State, statuses, dropped bool) bool {
	r.recorded = r.recorded[:0]
	last := st.LastEventAt
	now := r.clock.Now().UnixMilli()
	changed := false
	stamp := func() {
		rearm(st)
		st.SettledHash = ""
		st.LastEventAt = now
		changed = true
	}
	unread := r.unread
	for _, observation := range r.listed {
		next, changes := statusFor(st, observation)
		if !changes {
			continue
		}
		if !statuses {
			unread = true
			continue
		}
		current, held := st.Statuses[observation.Context]
		next.ObservedAt = now
		if st.Statuses == nil {
			st.Statuses = map[string]Status{}
		}
		st.Statuses[observation.Context] = next
		r.recorded = append(r.recorded, observation.Context)
		changed = true
		if !held || current.State != next.State || current.CreatorID != next.CreatorID || !strings.EqualFold(current.CreatorLogin, next.CreatorLogin) {
			stamp()
		}
	}
	overtaken := !unread && st.StatusesMarked != r.since
	marks := len(st.Statuses) > 0 || dropped || (statuses && !r.unasked)
	switch {
	case unread && marks:
		st.StatusesMarked++
		changed = true
		if !st.StatusesUnread {
			st.StatusesUnread = true
			stamp()
		}
	case overtaken:
		if marks && !st.StatusesUnread {
			st.StatusesUnread = true
			stamp()
		}
	case !unread && st.StatusesUnread:
		st.StatusesUnread = false
		stamp()
	}
	if changed {
		readWritten(st, last)
	}
	return changed
}

// statusFor is observation as the record keeps it, and whether it changes st: a status of a
// context st keeps none of, or one that may replace the kept status (statusMayReplace) and differs
// from it beside when the record took it.
func statusFor(st *State, observation contracts.StatusObservation) (Status, bool) {
	next := Status{
		Context:      observation.Context,
		State:        observation.State,
		CreatedAt:    observation.CreatedAt,
		URL:          observation.URL,
		Description:  observation.Description,
		CreatorLogin: observation.CreatorLogin,
		CreatorID:    observation.CreatorID,
	}
	current, held := st.Statuses[observation.Context]
	if !held {
		return next, true
	}
	if !statusMayReplace(observation.CreatedAt, current.CreatedAt) {
		return next, false
	}
	next.ObservedAt = current.ObservedAt
	return next, current != next
}

// statusMayReplace reports whether a commit status created at incomingAt may replace the kept
// status of its context, created at storedAt: an older one may not. A status's state is no rank of
// its own, so at an equal time, or with neither time readable, the later one read wins, as
// observationMayReplace orders two observations of one rank.
func statusMayReplace(incomingAt, storedAt string) bool {
	return observationMayReplace(incomingAt, storedAt, "completed", "completed")
}

func rearm(st *State) {
	if !st.SettledEmitted && (st.Claim == nil || st.Claim.Generation != st.Generation) {
		return
	}
	bumpGeneration(st)
	st.SettledEmitted = false
}

// bumpGeneration advances the delivery identity after a mutation invalidates a
// settlement snapshot. ClaimSettlement and MarkSettled deliberately do not
// call it: claiming reserves the current snapshot, while marking preserves the
// identity of the snapshot that was published.
func bumpGeneration(st *State) {
	st.Generation++
}

func observationMayReplace(incomingAt, storedAt, incomingStatus, storedStatus string) bool {
	incoming, incomingErr := time.Parse(time.RFC3339, incomingAt)
	stored, storedErr := time.Parse(time.RFC3339, storedAt)
	incomingValid := incomingErr == nil
	storedValid := storedErr == nil
	switch {
	case incomingValid && storedValid:
		if incoming.Before(stored) {
			return false
		}
		if incoming.After(stored) {
			return true
		}
		return statusRank(incomingStatus) >= statusRank(storedStatus)
	case !incomingValid && storedValid:
		return false
	case incomingValid:
		return true
	default:
		// A missing timestamp cannot order two observations, so preserve receipt
		// order for two timestamp-less values. A timestamp-less incoming never
		// displaces a stored observation with a usable timestamp.
		return true
	}
}

func statusRank(status string) int {
	if status == "completed" {
		return 1
	}
	return 0
}

func checkRunIDIsOlder(incoming, stored uint64) bool {
	return incoming < stored
}

// MergeStates folds separate records of one commit into one State, and answers the same whatever
// order they come in: the records a settler's Reader finds of one head under each spelling of its
// repository's name (Reader.Head), and the records of each pull request open at one commit. Two
// records can hold the same run, as the listener copies a run onto each pull request GitHub lists
// on it, and a record keeps its own revision in the bucket however old its runs are (MarkSettled
// rewrites one and changes none), so the fold ranks what the records hold and never the order or
// the revision they were read at.
//
// Each suite and commit status is the one the records rank highest (suiteOrder, statusOrder), and
// each suite's workflow event the one suiteEventOrder ranks highest. The runs of a name are the
// candidates of every record, folded per suite as two runs of a suite fold (foldRuns), a run with
// no suite folded into the suite of a run of its id that names one, as a write moves it
// (applyCheckRun); then every run and suite of a suite whose event GitHub does not count, and
// every concluded run of such a run's id, leave the fold, and the candidates are placed as a write
// places them (placeCandidates). The webhook mark and the overflow are any record's, and the last
// event, the mark's time and the schema the greatest any holds. The identity is that of the
// record whose key sorts first. The rest of a record is about settling that one record (its claim,
// generation, emitted settlements and verify answers) and stays out, as do ExpiresAt,
// LastExpiresAt and MultiKey, which a read sets on what it answers. The listener's own rule for a
// new observation of one record, which takes the later of two copies of one run read in an order
// it knows (observationMayReplace), is apart from this one and unchanged.
func MergeStates(states ...State) State {
	if len(states) == 0 {
		return State{}
	}
	first := states[0]
	for _, st := range states[1:] {
		if identityOrder(st, first) < 0 {
			first = st
		}
	}
	merged := State{Owner: first.Owner, Repo: first.Repo, Number: first.Number, SHA: first.SHA,
		Checks: map[string]Check{}, Suites: map[string]Suite{}}
	runs := map[string]map[string]Check{}
	for _, st := range states {
		for _, name := range st.candidateNames() {
			if runs[name] == nil {
				runs[name] = map[string]Check{}
			}
			for suite, run := range st.candidatesOf(name) {
				if held, ok := runs[name][suite]; ok {
					run = foldRuns(held, run)
				}
				runs[name][suite] = run
			}
		}
		for id, event := range st.SuiteEvents {
			if merged.SuiteEvents == nil {
				merged.SuiteEvents = map[string]string{}
			}
			if held, ok := merged.SuiteEvents[id]; !ok || suiteEventOrder(event, held) > 0 {
				merged.SuiteEvents[id] = event
			}
		}
		for id, suite := range st.Suites {
			if held, ok := merged.Suites[id]; !ok || suiteOrder(suite, held) > 0 {
				merged.Suites[id] = suite
			}
		}
		for name, status := range st.Statuses {
			if merged.Statuses == nil {
				merged.Statuses = map[string]Status{}
			}
			if held, ok := merged.Statuses[name]; !ok || statusOrder(status, held) > 0 {
				merged.Statuses[name] = status
			}
		}
		merged.Webhook = merged.Webhook || st.Webhook
		merged.StatusesUnread = merged.StatusesUnread || st.StatusesUnread
		merged.StatusesMarked = max(merged.StatusesMarked, st.StatusesMarked)
		merged.Overflowed = merged.Overflowed || st.Overflowed
		merged.WebhookAt = max(merged.WebhookAt, st.WebhookAt)
		merged.LastEventAt = max(merged.LastEventAt, st.LastEventAt)
		merged.Schema = max(merged.Schema, st.Schema)
	}
	for id := range merged.Suites {
		if !merged.counts(id) {
			delete(merged.Suites, id)
		}
	}
	for name, bySuite := range runs {
		if unsuited, ok := bySuite[""]; ok {
			for suite, run := range bySuite {
				if suite != "" && run.CheckRunID == unsuited.CheckRunID {
					unsuited.SuiteID = suite
					bySuite[suite] = foldRuns(run, unsuited)
					delete(bySuite, "")
					break
				}
			}
		}
		var uncounted []checkRunID
		for suite, run := range bySuite {
			if !merged.counts(suite) {
				uncounted = append(uncounted, run.CheckRunID)
				delete(bySuite, suite)
			}
		}
		for suite, run := range bySuite {
			if slices.Contains(uncounted, run.Concluded.CheckRunID) {
				run.Concluded = ConcludedRun{}
				bySuite[suite] = run
			}
		}
		merged.placeCandidates(name, bySuite)
	}
	return merged
}

// identityOrder orders two records by the key their identity builds, then by the identity as
// written, so MergeStates takes its identity from the same record in any order.
func identityOrder(a, b State) int {
	return cmp.Or(
		strings.Compare(Key(a.Owner, a.Repo, a.Number, a.SHA), Key(b.Owner, b.Repo, b.Number, b.SHA)),
		strings.Compare(a.Owner, b.Owner), strings.Compare(a.Repo, b.Repo),
		strings.Compare(a.Number, b.Number), strings.Compare(a.SHA, b.SHA))
}

// checkOrder ranks two runs of one name, or two copies of one run, above zero where a ranks
// higher: the higher run id, as checkRunIDIsOlder keeps it, then the later time it was observed
// at, a time that reads ranking above one that does not (observedOrder), then the further status
// (progressRank), then a conclusion over none, then the conclusion, and last the rest of the copy
// as written, so two copies that differ in anything but their concluded run rank the same way in
// any order (foldRuns keeps the newer concluded run of both). Of two copies of one run neither of
// which carries a time, the one that finished ranks highest, where the listener would keep
// whichever came last.
func checkOrder(a, b Check) int {
	return cmp.Or(
		cmp.Compare(a.CheckRunID, b.CheckRunID),
		observedOrder(a.ObservedAt, b.ObservedAt),
		cmp.Compare(progressRank(a.Status), progressRank(b.Status)),
		concludedOrder(a.Conclusion, b.Conclusion),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.Status, b.Status),
		strings.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.URL, b.URL),
		strings.Compare(a.Name, b.Name),
		strings.Compare(a.AppID, b.AppID),
		strings.Compare(a.SuiteID, b.SuiteID),
		boolOrder(a.MergeWindow, b.MergeWindow))
}

// suiteOrder ranks two records' copies of one suite as checkOrder ranks a check's, with no run id:
// the later time, then the further status GitHub reported (reportedStatus), then a conclusion over
// none, then the conclusion, and last the rest of the copy as written.
func suiteOrder(a, b Suite) int {
	return cmp.Or(
		observedOrder(a.ObservedAt, b.ObservedAt),
		cmp.Compare(progressRank(reportedStatus(a)), progressRank(reportedStatus(b))),
		concludedOrder(a.Conclusion, b.Conclusion),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.Status, b.Status),
		strings.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.AppID, b.AppID),
		boolOrder(a.NoPullRequest, b.NoPullRequest))
}

// statusOrder ranks two records' copies of one context's commit status for MergeStates: the one
// GitHub created later, as statusMayReplace keeps it, and where neither time orders them, the rest
// of the copy as written.
func statusOrder(a, b Status) int {
	return cmp.Or(
		observedOrder(a.CreatedAt, b.CreatedAt),
		strings.Compare(a.State, b.State),
		strings.Compare(a.CreatedAt, b.CreatedAt),
		cmp.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.URL, b.URL),
		strings.Compare(a.Description, b.Description),
		strings.Compare(a.Context, b.Context),
		cmp.Compare(a.CreatorID, b.CreatorID),
		strings.Compare(a.CreatorLogin, b.CreatorLogin))
}

// observedOrder orders two RFC 3339 times, above zero where a is later: a time that reads is
// later than one that does not, as a copy with no time never replaces one with a time
// (observationMayReplace), and two that do not read are equal.
func observedOrder(a, b string) int {
	at, aErr := time.Parse(time.RFC3339, a)
	bt, bErr := time.Parse(time.RFC3339, b)
	switch {
	case aErr == nil && bErr == nil:
		return at.Compare(bt)
	case aErr == nil:
		return 1
	case bErr == nil:
		return -1
	}
	return 0
}

// progressRank is how far a status has gone: completed, then in_progress, then queued, then any
// other.
func progressRank(status string) int {
	switch status {
	case "completed":
		return 3
	case "in_progress":
		return 2
	case "queued":
		return 1
	}
	return 0
}

// concludedOrder ranks a conclusion over none.
func concludedOrder(a, b string) int {
	return boolOrder(a != "", b != "")
}

// boolOrder ranks true over false.
func boolOrder(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// ErrRecordOverflowed is what a settler's Reader answers, inside an *OverflowError, for a head one
// of whose records overflowed (State.Overflowed): the listener settles that record never again and
// no read mends it, so a reader tells it apart from a read that failed, which a later read may
// mend, with errors.Is.
var ErrRecordOverflowed = errors.New("cistore: the CI record overflowed")

// OverflowError is a settler's Reader's answer for a head one of whose records overflowed
// (Reader.Head, WithSettlerLookup). It wraps ErrRecordOverflowed and carries what the read found of
// every key of the head it matched, the overflowed ones included, as State does for a record the
// read answers: when the first of them leaves the bucket (ExpiresAt), when the last does
// (LastExpiresAt), both zero where the bucket has no MaxAge, and whether it matched more than one
// (MultiKey). Once an overflowed key expires, a key beside it answers alone.
type OverflowError struct {
	Owner, Repo, Number, SHA string
	ExpiresAt, LastExpiresAt time.Time
	MultiKey                 bool
}

func (e *OverflowError) Error() string {
	return fmt.Sprintf("cistore: a CI record of %s/%s#%s at %s overflowed, so the listener never settles it and no read mends it",
		e.Owner, e.Repo, e.Number, e.SHA)
}

// Unwrap is ErrRecordOverflowed, which errors.Is finds.
func (e *OverflowError) Unwrap() error {
	return ErrRecordOverflowed
}

// casBackoff returns a full-jitter, capped-exponential backoff for CAS retries.
func casBackoff(attempt int) time.Duration {
	base := time.Millisecond << attempt
	if base <= 0 || base > recordBackoffCap {
		base = recordBackoffCap
	}
	return time.Duration(rand.Int64N(int64(base) + 1))
}

// casState is casRecord on the handle the cache's watcher reads (kvwatch.Watcher.Handle), with
// the record it wrote put into the cache. A written record reaches the cache only while the
// bucket the write went to is the one the watcher reads: a revision of a bucket since recreated
// would fence out the new bucket's, which number from 1 again.
func (s *Store) casState(key string, apply func(st *State) (ok bool, err error)) (State, bool, error) {
	kv, epoch := s.watcher.Handle()
	state, revision, ok, err := s.casRecord(context.Background(), kv, key, kv.Update, func(st *State) (bool, error) {
		ok, err := apply(st)
		if ok && err == nil {
			st.Schema = recordSchema
		}
		return ok, err
	})
	if err != nil || !ok {
		return state, ok, err
	}
	written := cachedOf(state, revision)
	// Stored a moment ago: the update returns no time, so this clock's stands in for it.
	written.stored = time.Now().UnixMilli()
	s.mu.Lock()
	moved := s.movedLocked(epoch, key, revision)
	s.cache.Put(s.watcher, epoch, key, written, revision)
	if moved {
		s.markChangedLocked(key)
	}
	s.mu.Unlock()
	return state, true, nil
}

// casRecord reads key's record through kv, has apply change it, and writes it back with update at
// the revision it read, retrying a lost compare-and-swap within recordBudget and ctx. apply runs
// again on the record read afresh at each retry, so its guard holds of the record the write
// replaces. It answers the record as written and the revision the write got, or, where apply
// declined, the record apply declined. It preserves the schema and writes no cache: casState
// stamps listener transitions and updates their cache, while a Writer uses casRecord alone, with
// a write under its caller's context (bus.KeyValue.UpdateWithin).
//
// The first read is a direct get, which any copy of a replicated bucket near enough to current
// answers (bus.KeyValue.Get). A write over a copy's stale answer is refused by the compare-and-swap,
// but a decline is not: apply declining on a record a copy has not brought up to date would answer
// "no" for a record the bucket holds otherwise, and a mark of a published settlement that declines
// so leaves its claim standing, which a later pass reclaims and publishes again. So a decline
// stands only on the stream leader's read (bus.KeyValue.GetFromLeader), which holds every write
// the bucket took, and every read after a lost compare-and-swap is the leader's too. A record a
// copy answers missing is read from the leader the same way, since a copy behind the record's
// create answers it missing: only the leader's nats.ErrKeyNotFound is answered.
func (s *Store) casRecord(ctx context.Context, kv bus.KeyValue, key string, update func(key string, value []byte, last uint64) (uint64, error), apply func(st *State) (ok bool, err error)) (State, uint64, bool, error) {
	deadline := s.clock.Now().Add(recordBudget)
	fromLeader := false
	for attempt := 0; ; attempt++ {
		var entry nats.KeyValueEntry
		var err error
		if fromLeader {
			entry, err = kv.GetFromLeader(ctx, key)
		} else {
			entry, err = kv.Get(key)
		}
		if errors.Is(err, nats.ErrKeyNotFound) && !fromLeader {
			fromLeader = true
			continue
		}
		if err != nil {
			return State{}, 0, false, err
		}
		var state State
		if err := json.Unmarshal(entry.Value(), &state); err != nil {
			return State{}, 0, false, err
		}
		ok, err := apply(&state)
		if err != nil {
			return State{}, 0, false, err
		}
		if !ok {
			if !fromLeader {
				fromLeader = true
				continue
			}
			return state, 0, false, nil
		}
		buf, err := json.Marshal(&state)
		if err != nil {
			return State{}, 0, false, err
		}
		if s.casHook != nil {
			s.casHook(key)
		}
		revision, err := update(key, buf, entry.Revision())
		if err == nil {
			return state, revision, true, nil
		}
		if !bus.IsCASConflict(err) {
			return State{}, 0, false, err
		}
		if s.clock.Now().After(deadline) {
			return State{}, 0, false, errors.New("cistore: state transition exceeded CAS budget")
		}
		fromLeader = true
		if err := s.clock.Sleep(ctx, casBackoff(attempt)); err != nil {
			return State{}, 0, false, err
		}
	}
}

// ClaimSettlement atomically acquires the right to publish a ready state
// generation without changing that generation, after re-reading the durable
// state. It applies due to the durable record, not the cache snapshot. A store
// with verify on marks the claim Verify, so every replica gives it the longer
// life a claim waiting for a GitHub read needs (claimWindow), unless the claim
// settles the head again with no read (resettles).
func (s *Store) ClaimSettlement(key, expectedHash string, expectedGeneration uint64, now int64, debounce time.Duration) (State, bool, error) {
	var claimID string
	state, claimed, err := s.casState(key, func(state *State) (bool, error) {
		if state.Claim != nil || state.Generation != expectedGeneration {
			return false, nil
		}
		current := cachedOf(*state, 0)
		if current.Hash() != expectedHash || !due(current, now, debounce) {
			return false, nil
		}
		verify := s.verify && !resettles(state.SettledHash, expectedHash)
		if verify && claimID == "" {
			claimID = id.New()
		}
		state.Claim = &SettlementClaim{
			Hash:       expectedHash,
			Generation: expectedGeneration,
			ClaimedAt:  s.clock.Now().UnixMilli(),
			Verify:     verify,
		}
		if verify {
			state.Claim.ID = claimID
		}
		return true, nil
	})
	if err != nil || !claimed {
		return State{}, false, err
	}
	return state, true, nil
}

// ClaimStillHeld is the authorization point of a settlement: the last check before the summary
// loop publishes one (publish), and the one it makes on a fresh read of the durable record rather
// than on the cache. It answers whether this exact snapshot still holds the settlement right: the
// claim of generation is on the record with the snapshot hash, as its holder last wrote it, the
// record still hashes to it, no settlement of it has been marked, and the record is still ready to
// settle (SettlementReady); and it answers the record it read, which is the record the settlement
// is built from, so what is published is what the check authorized. Every publication needs that
// readiness, one with no verify request too: an overflow writes the record as it stood, marked
// Overflowed (atBounds), and a run of the merge window's own is left out of the snapshot (Hash),
// so neither moves the snapshot or the Generation (applyCheckRun), and the claim alone would
// still authorize a record that overflowed after it was taken, or one holding a run that has not
// concluded, the window's own among them.
// The read is the stream leader's (bus.KeyValue.GetFromLeader): a copy of a replicated
// bucket that has not applied a reclaim, a takeover, or a re-arm that replaced the claimed
// snapshot, would answer that the claim still holds, and the listener would publish a snapshot it
// no longer has the right to. generation, hash and claimID are the claim's, as its holder knows
// them, never the read record's own: even a claim with the same generation, snapshot and timestamp
// belongs to another incarnation when its ID differs. A missing ID is not an ownership fallback.
//
// claimedAt is the claim's ClaimedAt as the holder last wrote it, at its claim (ClaimSettlement),
// its takeover or its last refresh (refreshClaim), and names the holder within the claim's
// ID and generation. A takeover (TakeOverClaim, which holds the rule) writes a later one, so from then on
// this read refuses the earlier holder, and only the listener that took the claim over publishes
// the episode.
//
// requested is the revision of the one verify request of the claim's episode that the holder waits
// on (verify.go, verifyWait.requested): the request it wrote under this claim, or the one of the
// same ID and generation that it found in the bucket when it took the claim (ask). requested is zero where
// the holder waits on no request: a listener with ENVOY_CI_VERIFY off, and a claim that settles a
// head again whose only change since its last published settlement is a merge window run
// (resettles). Such a publication needs the checks above, readiness among them, and no more, and
// now and debounce are not read.
// An answer at or past requested authorizes however long after the request it came:
// Dispatch reads a request's revision before it reads GitHub, so such an answer read GitHub after
// a request written after the episode's claim was first taken. Anything that read brought that
// changed the record, but a run of the merge window's own (applyCheckRun), moved its Generation
// and took the claim away. The episode has that one request: its holder writes it once and holds
// the claim while it waits, and a claim taken over or taken again waits on it too, so a slow
// answer is never left below a newer request of the same episode. Within a surviving claim ID,
// Generation, not the snapshot, carries record changes: rearm moves it at the first record change
// but a merge window run while a claim of that generation is held, not at later changes after that
// claim was invalidated. A record whose statuses change and return to what they were is refused,
// though it hashes as it did. A recreated record instead has a new claim ID, even if its generation
// and hash equal the earlier record's.
// A request also needs the claim live at now, with more than claimMargin of its life left
// (claimLive), so an answer for a claim that has run out authorizes nothing whether or not a
// replica has reclaimed it or taken it over yet; its holder takes it again before it publishes
// (checkVerify).
// It also needs the record's VerifiedRev at or past requested and its VerifiedStream the identity
// of the stream the bucket is held in now (read fresh, streamIdentity), so Dispatch read the head
// from GitHub after the claim's request, in the stream the request is of; VerifiedRev below
// the record's own revision, which holds of every answer of the record's stream, since the
// answer's write lands after the request it answers. So the readiness every publication needs is
// read on what that read merged into the record. A webhook the listener fails to write after
// this read, and a run GitHub creates after it, come after the settlement, as a run created after
// a settlement always did: their observation re-arms the record when it lands, and the head
// settles again, superseding this one. A merge window run that lands after this read and before
// the settlement is marked re-arms the record at the mark (MarkSettled).
func (s *Store) ClaimStillHeld(key string, generation uint64, hash, claimID string, claimedAt int64, requested uint64, now int64, debounce time.Duration) (State, bool, error) {
	kv := s.kv()
	entry, err := kv.GetFromLeader(context.Background(), key)
	if err != nil {
		return State{}, false, err
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		return State{}, false, err
	}
	held := !state.SettledEmitted &&
		state.Generation == generation &&
		state.Claim.sameHolder(claimID, generation, claimedAt) &&
		state.Claim.Hash == hash &&
		SettlementReady(state) &&
		state.Hash() == hash
	if requested == 0 || !held {
		return state, held, nil
	}
	if !claimLive(state.Claim, now, debounce) || state.VerifiedRev < requested || state.VerifiedRev >= entry.Revision() {
		return state, false, nil
	}
	read, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	stream, err := streamIdentity(read, kv)
	if err != nil {
		return State{}, false, err
	}
	return state, state.VerifiedStream == stream, nil
}

// TakeOverClaim takes over the claim the record under key carries for generation and the snapshot
// hash: a claim waiting for a GitHub read (Verify) whose life has run out, its ClaimedAt before
// staleBefore, which the caller reads from the claim's window (claimWindow). It is a
// compare-and-swap on the durable record, not the cache snapshot, and takes the claim only where
// the record is still at that generation and hashes to that snapshot, unsettled and due at now
// (due). It preserves the claim's ID, generation, hash and Verify, so a request with that same
// nonempty ID and generation still stands for it (ask). It rejects a legacy claim or one whose ID
// an older writer dropped. ReclaimSettlement must first move that record's generation so an
// earlier holder that checks only generation and hash can no longer publish or change its claim.
// For an identified claim, takeover writes a ClaimedAt later than the one it replaces.
// The earlier holder's later reads refuse it (ClaimStillHeld, refreshClaim, stopVerify).
// A publication already authorized can still finish after the takeover; ReleaseClaim and
// MarkSettled also compare ClaimedAt, so its delayed completion cannot change the successor's
// claim. It answers the record as written, and false where the record no longer carries such a
// claim: one its holder refreshed meanwhile, one another listener took over first, or one of a
// record that has moved on.
func (s *Store) TakeOverClaim(key string, generation uint64, hash string, staleBefore, now int64, debounce time.Duration) (State, bool, error) {
	state, taken, err := s.casState(key, func(state *State) (bool, error) {
		claim := state.Claim
		if claim == nil || claim.ID == "" || !claim.Verify || claim.Generation != generation || claim.Hash != hash ||
			state.Generation != generation || claim.ClaimedAt >= staleBefore {
			return false, nil
		}
		current := cachedOf(*state, 0)
		if current.Hash() != hash || !due(current, now, debounce) {
			return false, nil
		}
		claim.ClaimedAt = max(s.clock.Now().UnixMilli(), claim.ClaimedAt+1)
		return true, nil
	})
	if err != nil || !taken {
		return State{}, false, err
	}
	return state, true, nil
}

// ReclaimSettlement releases a claim from a replica that died before publish:
// a claim of an older generation than the record's, and a claim of the record's
// own generation whose life has run out, its ClaimedAt before staleBefore, which
// the caller reads from its configured debounce and the claim's kind
// (claimWindow). It moves the record's Generation, so the record's next claim is
// a new episode. A listener with verify on takes an identified claim waiting for a GitHub read
// over instead (TakeOverClaim), where the record is still at its generation and snapshot.
// An unidentified claim must be reclaimed to fence an earlier generation-only holder.
func (s *Store) ReclaimSettlement(key string, generation uint64, staleBefore int64) (bool, error) {
	_, reclaimed, err := s.casState(key, func(state *State) (bool, error) {
		if state.Claim == nil ||
			state.Claim.Generation != generation ||
			(state.Generation == generation && state.Claim.ClaimedAt >= staleBefore) {
			return false, nil
		}
		state.Claim = nil
		bumpGeneration(state)
		return true, nil
	})
	return reclaimed, err
}

// ReleaseClaim clears the claim of generation and claimID as its caller last wrote it at claimedAt,
// after a failed publication or a record overflow. A takeover or refresh changes ClaimedAt, and a
// new incarnation changes ID, so a delayed release leaves that claim unchanged.
func (s *Store) ReleaseClaim(key string, generation uint64, claimID string, claimedAt int64) (bool, error) {
	_, released, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(claimID, generation, claimedAt) {
			return false, nil
		}
		state.Claim = nil
		bumpGeneration(state)
		return true, nil
	})
	return released, err
}

// MarkSettled records a successfully published claim only while the durable claim still matches
// published's claim ID, generation and ClaimedAt. If published has no claim, or the durable claim
// belongs to another holder, it leaves the record unchanged. An observation that re-armed the
// record without replacing its holder keeps its newer snapshot unsettled, but does not erase the
// fact that the obsolete snapshot emitted. published is the record the settlement was built from
// (ClaimStillHeld's read), whose Generation is the claim's. A verified claim establishes SettledHash.
// A no-request publication preserves only an existing SettledHash equal to its claim's Hash.
// Every other publication clears it. A merge-window run that arrived after the authorization
// read moved no generation, so the mark re-arms the record to include that run in another
// settlement. Only an already-verified snapshot can settle again without a verify request.
func (s *Store) MarkSettled(key string, published State) (bool, error) {
	generation := published.Generation
	if published.Claim == nil || published.Claim.Generation != generation {
		return false, nil
	}
	_, marked, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(published.Claim.ID, generation, published.Claim.ClaimedAt) {
			return false, nil
		}
		state.EmittedCount++
		if state.Generation == generation && state.Claim.Hash == state.Hash() {
			state.SettledEmitted = true
			if state.Claim.Verify || resettles(state.SettledHash, state.Claim.Hash) {
				state.SettledHash = state.Claim.Hash
			} else {
				state.SettledHash = ""
			}
			if !sameMergeWindowRuns(*state, published) {
				rearm(state)
			}
		}
		state.Claim = nil
		return true, nil
	})
	return marked, err
}

// sameMergeWindowRuns reports whether a and b hold the same runs of the merge window's own
// (Check.MergeWindow), each the same Check.
func sameMergeWindowRuns(a, b State) bool {
	for name, check := range a.Checks {
		if check.MergeWindow && b.Checks[name] != check {
			return false
		}
	}
	for name, check := range b.Checks {
		if check.MergeWindow && a.Checks[name] != check {
			return false
		}
	}
	return true
}

// resettles reports whether hash is the verified snapshot retained in State.SettledHash.
// A marked merge-window run can re-arm a settled record without changing that snapshot.
// The next settlement then needs no verify request of its own.
// An unverified publication establishes no SettledHash, and every ordinary CI change clears it.
func resettles(settledHash, hash string) bool {
	return settledHash != "" && settledHash == hash
}

// markOverflowed marks key's record overflowed, so it never settles: NATS refused its settlement,
// which it would refuse at every attempt.
func (s *Store) markOverflowed(key string) error {
	_, _, err := s.casState(key, func(state *State) (bool, error) {
		if state.Overflowed {
			return false, nil
		}
		state.Overflowed = true
		return true, nil
	})
	return err
}

// approvalWaitStatus is the status a workflow run waiting for a person to approve it
// (awaitsApproval) is written with (recordSuite): GitHub's own status word for a check that waits
// on a person or a rule before it runs. GitHub reports that suite completed, with the conclusion
// action_required; the record keeps that conclusion and NoPullRequest beside this status. A
// listener that writes no mark keeps a suite's status and holds GitHub Actions' suite that has not
// completed, so it holds such a head too; with NoPullRequest alone, which it drops at its next
// write, it settles the head green on CI GitHub has not run.
const approvalWaitStatus = "waiting"

// awaitsApproval reports whether suite, as GitHub reports it, is a workflow run waiting for a
// person to approve it: GitHub Actions' (contracts.GithubSuiteCanHold, or no App named, as suiteHolds reads
// it), completed, concluded action_required, and with no pull request listed on it
// (NoPullRequest). recordSuite writes such a suite with the status approvalWaitStatus.
func awaitsApproval(suite Suite) bool {
	actions := contracts.GithubSuiteCanHold(suite.AppID)
	return actions && suite.Status == "completed" && suite.Conclusion == "action_required" && suite.NoPullRequest
}

// reportedStatus is the status GitHub reported for the stored suite s, which recordSuite orders
// an observation against: completed for a suite in the form of a workflow run waiting for
// approval (approvalWaitStatus with the conclusion action_required, since a suite GitHub reports
// not completed has no conclusion), and s's own status otherwise.
func reportedStatus(s Suite) string {
	if s.Status == approvalWaitStatus && s.Conclusion == "action_required" {
		return "completed"
	}
	return s.Status
}

// SettlementReady reports whether st can settle: every check it holds is terminal, one check has
// a run id, no suite holds it (suiteHolds), and the record holds every check of its commit, which
// an overflowed one does not. A check is the run Checks holds for its name; a lower run of another
// suite (SuiteRuns) holds nothing, as a lower run of its name never did. It is exported for a
// reader of the bucket in another package, which tells a record the listener will settle from one
// it will not by the listener's own rule.
func SettlementReady(st State) bool {
	if st.Overflowed || !terminal(st) {
		return false
	}
	if !hasCheckRunID(st) {
		return false
	}
	for _, suite := range st.Suites {
		if suiteHolds(suite) {
			return false
		}
	}
	return true
}

// suiteHolds reports whether suite holds its head from settling, in either of two cases.
//
// It is not completed, and it is GitHub Actions' (contracts.GithubSuiteCanHold) or the record names no App
// for it, which fails safe, since such a suite may be Actions'. Every recorded run holds the head
// until it finishes, whatever its suite (terminal). Another App's suite that is not completed
// holds nothing: GitHub creates a suite for each App that may write checks, on every push, whether
// or not the App ever adds a run, and a suite completes only through its runs, so the suite of an
// App that adds none stays queued for ever. The one suite that is not completed a writer records
// is a workflow run waiting for approval, written waiting (approvalWaitStatus, below). No other
// enters a record: the webhook route takes no requested or rerequested check_suite delivery
// (contracts.GithubCIObservations), which is the only delivery that carries one, and Dispatch's CI
// reconcile records only suites GitHub reports completed. So for any other suite this case
// governs the records written before that, for their seven-day life (WithTTL). A head such a
// suite held settles at the first summary pass that finds its record in the store's copy
// (attachSummary, StartSummaryLoop), with no new webhook.
//
// Or it is GitHub Actions' (or names no App), completed, concluded action_required, and GitHub
// listed no pull request on it (NoPullRequest): a workflow run waiting for a person to approve it,
// as GitHub holds the runs of a fork's pull request from a first-time contributor and lists no pull
// request on a fork's suite. Such a suite has no check run yet, and the workflows that need no
// approval run beside it, so a record of their finished runs would settle green on CI GitHub has
// not run. Dispatch and the listener write such a suite with the status waiting
// (approvalWaitStatus, recordSuite), its conclusion and NoPullRequest kept, so it holds by the
// first case: a listener that writes no mark keeps the status and holds GitHub Actions' suite that
// has not completed, so it holds such a head too, where NoPullRequest alone it drops at its next
// write and settles the head green. This case governs a suite a writer that knows no waiting status
// wrote completed with NoPullRequest. Held either way, the record waits on that end
// (waitsOnAnEnd), so the listener asks Dispatch to read the head on its doubling wait (read
// requests) until the person approves the run -- GitHub then runs the suite, whose runs hold the
// head until they finish and whose new status and conclusion replace these -- or the pull request
// moves on.
//
// A suite of the same kind that lists its pull request holds nothing: on a head in the pull
// request's own repository GitHub waits for approval of a run a bot started, such as a workflow
// that runs on every review when an App posts its review, and nobody approves those, so holding
// on one would leave the head unsettled for good. Another App's suite concludes action_required
// only through a check run of its own that concluded so (GitHub reports the highest-priority run
// conclusion as the suite's), and that run is in the record and counts as failing (classify), so
// such a head settles red rather than waiting.
func suiteHolds(suite Suite) bool {
	if suite.Status == "completed" {
		return awaitsApproval(suite)
	}
	return contracts.GithubSuiteCanHold(suite.AppID)
}

// hasCheckRunID reports whether one of st's checks has a run id; a record whose checks have none
// does not settle (SettlementReady), and its held line names it (logHeld).
func hasCheckRunID(st State) bool {
	for _, check := range st.Checks {
		if check.CheckRunID > 0 {
			return true
		}
	}
	return false
}

func terminal(st State) bool {
	if len(st.Checks) == 0 {
		return false
	}
	for _, check := range st.Checks {
		switch classify(check) {
		case catRunning, catQueued:
			return false
		}
	}
	return true
}

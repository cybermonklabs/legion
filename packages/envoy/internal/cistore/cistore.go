// Package cistore holds the ingest-side aggregation of GitHub CI observations.

// Each check_run and check_suite webhook folds into a per-commit State record
// in a JetStream KV bucket via compare-and-swap rather than being published
// raw; concurrent observations of one commit share one write (see update). A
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

// RecordWait bounds one Record or RecordSuite as a whole: the wait for a write it queues behind and
// its own write, two budgets (update). A read through nats.go's legacy KV handle takes no context
// and waits up to the JetStream MaxWait (10 s, Open), and a write's create or update is sent under
// the write's context (write), so each KV call is waited for only until this wait, or the caller's
// context, ends (kvCall): a silent bus fails the record then rather than holding it, and every
// caller queued behind it, for the MaxWait. Within that wait a call is still waited for past its
// write's own budget, so a server that stalls for less and then answers loses nothing.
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
	// MergeWindow says the listener first wrote this run with the merge window's mark
	// (mergeWindowRun, WithMergeWindowApp). The run is named contracts.MergeWindowCheck and its
	// App matches that setting. The snapshot (Hash) leaves a marked run out.
	// Every later write of the same CheckRunID keeps the stored mark, including an unmarked run.
	// A Writer never first marks a run. A window run it discovers after a lost webhook is ordinary
	// and can re-arm the head once. An earlier-release writer drops the mark, after which the same
	// run remains ordinary even when a configured listener writes it again.
	MergeWindow bool `json:"merge_window,omitempty"`
	// Concluded is the newest run of this name below CheckRunID that concluded (concludes), kept
	// while the check's own run has not: with graph-only CI a pull_request workflow run skips a job
	// that a workflow_dispatch run of the same head runs, and the skipped job's check run can have
	// the higher id, which alone would hide the dispatched run's failure. It decides no group and
	// no check_runs entry; the settlement names it in concluded_runs while the check's own run is
	// skipped (SummaryOf). The zero value is none. A listener of the release before ignores it on
	// read and drops it at its next write, as an earlier writer drops AppID.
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

// Status is the newest terminal commit status of one context on a commit (recordStatus). A status
// is an entry of its own kind: a check run of its name is another entry, it never stands for a
// check run nor for the tester or architect check run that carries a verdict, and it takes no
// part in whether the head is ready to settle (SettlementReady). Dispatch's CI reconcile records
// it from GitHub's read of the head. The listener's `status` webhook, whose event names no pull
// request, records it in the head's evidence record and, while a branch may be at that head, in
// each pull request's record of the head the bucket holds (writeHead).
type Status struct {
	Context string `json:"context"`
	State   string `json:"state"` // success|failure|error
	// CreatedAt is GitHub's created_at, which orders two statuses of one context.
	CreatedAt   string `json:"created_at"`
	URL         string `json:"url"`
	Description string `json:"description"`
	// ObservedAt is when the record took this status, in Unix milliseconds (as LastEventAt).
	ObservedAt int64 `json:"observed_at"`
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
	// Statuses holds the newest terminal commit status of each context, keyed by context
	// (recordStatus), and is left out of a record that holds none.
	Statuses       map[string]Status `json:"statuses,omitempty"`
	LastEventAt    int64             `json:"last_event_at"`
	Generation     uint64            `json:"generation"`
	EmittedCount   uint64            `json:"emitted_count"`
	SettledEmitted bool              `json:"settled_emitted"`
	Claim          *SettlementClaim  `json:"claim,omitempty"`
	// Overflowed says the listener never settles this head again, because the head is past what it
	// can publish: a check run or check suite was refused because it would take the record past
	// maxRecordBytes or the record's settlement past maxSettlementBytes even with no commit status
	// in the record (write), or NATS refused the settlement itself (markOverflowed, from the
	// summary loop). A commit status never marks a record overflowed: at a bound it gives way to
	// the check runs (write). A head that settled before it overflowed keeps its last settlement;
	// nothing supersedes it.
	Overflowed bool `json:"overflowed,omitempty"`
	// Webhook says a webhook has written this record: the listener's webhook route set it
	// (Store.Record, Store.RecordSuite), and a read of the head written into the record keeps it.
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
	// check run, a suite or commit status change that re-arms the record, and any write that moves
	// the snapshot (sealRecord). A change and its return therefore cannot preserve verification.
	// A marked merge-window run keeps it, as do writes that change neither the snapshot nor the
	// settlement: a claim, a verify answer, a run's App alone, a suite's listing alone, or a commit
	// status's newer time in the same state. While SettledHash equals Hash, the summary loop can
	// settle the head again without a verify request (resettles).
	// An earlier-release writer drops it, which costs the next settlement a verify read.
	SettledHash string `json:"settled_hash,omitempty"`
	// Ext is what this build derives from the head's evidence record beside the fields above
	// (RecordExt), and nil on a record the build before wrote last: its State has no such field, so
	// it drops Ext at its next write and stamps schema 1 (encodeRecord), and this build derives Ext
	// again at its next write (settlementFrom).
	Ext *RecordExt `json:"ext,omitempty"`
	// ExpiresAt, LastExpiresAt and MultiKey are what one read of a head through a settler's Reader
	// found of the keys it folded into this state (Reader.Head, WithSettlerLookup): when the first
	// of those keys leaves the bucket, its earliest put plus the bucket's MaxAge, when the last of
	// them does, its latest put plus the MaxAge, both zero where the bucket has no MaxAge, and
	// whether more than one key was folded. The bucket's own expiry decides them, so no record
	// carries them: they are never written, never decoded and never part of the snapshot (Hash).
	ExpiresAt     time.Time `json:"-"`
	LastExpiresAt time.Time `json:"-"`
	MultiKey      bool      `json:"-"`

	// restored says the one write that changed this record restored only what the build before
	// dropped (Ext, and schema 2), on a record whose checks, suites and statuses are those the
	// head's evidence record gives: the settlement it stands at holds, so sealRecord moves neither
	// its generation nor its SettledHash although the snapshot takes Ext's entries again. It is
	// never written.
	restored bool
	// giveWay is how much of its commit statuses the write this record is made for leaves out at
	// the record's bound (atBounds), so a write from the head's evidence record leaves out as much
	// of what the evidence holds (settlementFrom). It is never written.
	giveWay giveWay
}

// RecordExt is what a pull request's record of this build holds beside the build before's fields,
// derived from the head's evidence record at each write (settlementFrom). Each field is left out
// where it holds nothing.
type RecordExt struct {
	// OtherRuns holds, for each name two or more Apps' check runs share, each App's newest run of
	// that name other than the name's run of highest check-run id, which Checks holds: one App's
	// pass of a name never hides another App's run of it. Sorted by name, then check-run id.
	OtherRuns []Check `json:"other_runs,omitempty"`
	// AllStatuses holds each context's newest commit status in any state, pending included, with
	// its creator, keyed by context; Statuses holds each context's newest terminal one. The
	// settlement names each as one item of its all_statuses (Summary.AllStatuses).
	AllStatuses map[string]NewestStatus `json:"all_statuses,omitempty"`
	// UnresolvedRuns is the marker: the sorted check-run ids of the runs Checks or OtherRuns projects
	// that the head's evidence record holds unresolved or guarded, each projected in progress with
	// no conclusion. It holds no conclusion, name or time of a run, so two stores given the same
	// observations in any order write the same marker. Where this record outlives its head's
	// evidence, the next series of the head guards each run it names until a read returns the run
	// (evidenceValue.Guards), so a completion that arrives after the expiry passes none of them. The
	// snapshot (Hash) leaves it out, and a change of it alone re-arms nothing (diffExt).
	UnresolvedRuns []checkRunID `json:"unresolved_runs,omitempty"`
	// EvidenceSeq is the sequence of the head's evidence record this record was derived from.
	EvidenceSeq uint64 `json:"evidence_seq,omitempty"`
	// Listing is the listing that named this pull request as one carrying its head.
	Listing *Listing `json:"listing,omitempty"`
	// Publishing is the publishing mark of the record's generation and snapshot (markPublishing):
	// written, with verify on, by a claim's holder once the authorization point approved its
	// settlement and just before it publishes it, and cleared when the settlement is marked
	// (MarkSettled), or with the claim where it is let go with a new generation. While it stands
	// for the record's generation and snapshot, that generation's settlement may have left the
	// listener: a stale claim it counts for is renewed at its generation, never reclaimed
	// (RenewSettlement, ReclaimSettlement); a give-up of the claim's request and a release after a
	// failed publish keep the generation and the mark (stopVerify, ReleaseClaim); and a re-arm moves
	// the generation even with no claim (rearm). It is no field of the evidence record: a write from
	// the evidence record that re-arms nothing keeps it, one that re-arms drops it (settlementFrom),
	// the snapshot (Hash) leaves it out, and the build before drops it with Ext at its next write.
	Publishing *PublishingMark `json:"publishing,omitempty"`
}

// PublishingMark names the settlement a publishing mark commits to: the record's generation,
// snapshot and claim ID. It names no moment of a claim, so a refresh or takeover that preserves
// the ID keeps the mark counting (State.markCounts).
type PublishingMark struct {
	ClaimID    string `json:"claim_id,omitempty"`
	Generation uint64 `json:"generation"`
	Snapshot   string `json:"snapshot"`
}

// markStands reports whether s's Ext holds a publishing mark of s's own generation and of hash,
// s's snapshot: that generation's settlement may have left the listener, whatever claim s carries.
func (s State) markStands(hash string) bool {
	return s.Ext != nil && s.Ext.Publishing != nil && s.Ext.Publishing.Generation == s.Generation && s.Ext.Publishing.Snapshot == hash
}

// markCounts reports whether s's publishing mark counts for the claim s carries: the mark stands
// for s's generation and snapshot hash (markStands), and the claim is of that generation and
// snapshot, with the mark's claim id.
func (s State) markCounts(hash string) bool {
	return s.Claim != nil && s.markStands(hash) && s.Claim.Generation == s.Generation && s.Claim.Hash == hash &&
		s.Ext.Publishing.ClaimID == s.Claim.ID
}

// publishingMarked is markCounts of s's own snapshot: whether a stale claim of s is renewed rather
// than reclaimed (RenewSettlement, ReclaimSettlement). A record that re-armed after the mark holds a
// newer generation, and the mark no longer counts.
func (s State) publishingMarked() bool {
	return s.markCounts(s.Hash())
}

// sameClaim reports whether a and b are one claim, as its holder knows it: the same id, generation,
// snapshot and claimed_at. A claim another listener renewed (RenewSettlement) or refreshed is of
// the same generation and snapshot, but not of the same claimed_at.
func sameClaim(a, b SettlementClaim) bool {
	return a.ID == b.ID && a.Generation == b.Generation && a.Hash == b.Hash && a.ClaimedAt == b.ClaimedAt
}

// derivedExt is ext, a record's Ext, as this build derives it from the head's evidence record: nil
// where ext holds a publishing mark and nothing else, which is the mark of a claim of a record the
// build before wrote last (markPublishing), so that record still reads as the build before's.
func derivedExt(ext *RecordExt) *RecordExt {
	if ext == nil || (ext.Publishing != nil && markOnly(ext)) {
		return nil
	}
	return ext
}

// markOnly reports whether ext holds no field but Publishing: a record this build derived holds the
// sequence of the evidence record it was derived from, which is never zero.
func markOnly(ext *RecordExt) bool {
	return len(ext.OtherRuns) == 0 && len(ext.AllStatuses) == 0 && len(ext.UnresolvedRuns) == 0 && ext.EvidenceSeq == 0 && ext.Listing == nil
}

// clearPublishing removes st's publishing mark, and Ext with it where the mark was all Ext held, so
// a record the build before wrote last is left as it was before the mark.
func clearPublishing(st *State) {
	if st.Ext == nil || st.Ext.Publishing == nil {
		return
	}
	if markOnly(st.Ext) {
		st.Ext = nil
		return
	}
	st.Ext.Publishing = nil
}

// NewestStatus is a context's newest commit status in any state as a pull request's record keeps
// it (RecordExt.AllStatuses): the entry Statuses keeps of a status, and the login and id of the
// status's creator, which a settlement's all_statuses names.
type NewestStatus struct {
	Status
	CreatorLogin string `json:"creator_login,omitempty"`
	CreatorID    int64  `json:"creator_id,omitempty"`
}

// Listing is how a pull request was named as one carrying its head, and when: a pull request's
// record is written only for the pull request the newest listing names, and, by a commit status
// that names no pull request and whose delivery does not show that no branch is at the commit, for
// each pull request an earlier listing named (writeHead). The listing stays in the pull request's
// own record, never in the head's evidence record, whose versions are its evidence's changes alone.
type Listing struct {
	// By is the source that named it: listedByWebhook (a webhook's pull_requests), listedByRead
	// (Dispatch's read of the open pull request) or listedByRecord (the record the build before
	// wrote, which names its own pull request).
	By string `json:"by"`
	// At is when, in Unix milliseconds on the store's clock, the record took that listing; for a
	// record the build before wrote, its mark's time, else its last event.
	At int64 `json:"at"`
}

// The sources of a Listing.
const (
	listedByWebhook = "webhook"
	listedByRead    = "read"
	listedByRecord  = "record"
)

// recordSchema stamps every record this listener writes that holds no Ext, as the build before
// stamps every record it writes; derivedSchema stamps one that holds Ext.
const (
	recordSchema  = 1
	derivedSchema = 2
)

// stampSchema stamps st with its schema: derivedSchema where it holds Ext, which only this build's
// writes from the head's evidence record give it, and recordSchema otherwise. Every write of an
// observation (encodeRecord) and every listener transition (casState) stamps it, and the writer's
// guarded stop and clear keep the schema they read, so a record without the stamp was last written
// by a head-gated listener.
func stampSchema(st *State) {
	st.Schema = recordSchema
	if st.Ext != nil {
		st.Schema = derivedSchema
	}
}

// encodeRecord stamps st with its schema (stampSchema) and encodes an observation's write.
func encodeRecord(st *State) ([]byte, error) {
	stampSchema(st)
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
// delivery even when it resolves to the same conclusion. It includes each
// commit status's context and state alone, as a status's own entry beside the
// checks', so a new context or a changed state moves the snapshot, a new time,
// link or description does not, and a record with no status hashes as it did
// before the record held statuses. For included checks it includes the concluded run
// (Check.Concluded), its id and conclusion, only where the check keeps one, so a
// new concluded run moves the snapshot and a record that keeps none hashes as it
// did before checks kept one.
//
// It leaves out every run of the merge window's own (Check.MergeWindow): the
// snapshot is the CI runs a verify answer verified, apart from the run the merge
// window posts about them, so such a run moves neither the snapshot nor, through
// sealRecord, the Generation, and a record with no such run hashes as it did
// before the record marked them. A record of this build hashes as the build before
// hashes it where its Ext holds no other run and no context whose newest status is
// not terminal; otherwise one entry of each follows (snapshot).
func (s State) Hash() string {
	snapshot := s.snapshot()
	return hex.EncodeToString(snapshot[:])
}

// snapshot is the fingerprint Hash writes, as its bytes: what the store's copy keeps of the
// record's runs, suites and statuses (cachedRecord). It takes every check run but the merge
// window's own (Check.MergeWindow; Hash says why). The listener and Dispatch both write records
// and both compute it (sealRecord's generation, a claim's hash), so it reads the record alone:
// the mark the writing store set, never a setting of the store that computes it. The build
// before's byte stream comes first, then one entry for each run of Ext's OtherRuns and one for
// each context of Ext's AllStatuses whose newest status is not terminal.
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
		if check.Concluded != (ConcludedRun{}) {
			h.Write([]byte("concluded\x00" + name + "\x00" + strconv.FormatUint(uint64(check.Concluded.CheckRunID), 10) + "\x00" + check.Concluded.Conclusion + "\x01"))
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
		h.Write([]byte("status\x00" + name + "\x00" + s.Statuses[name].State + "\x01"))
	}
	if s.Ext != nil {
		others := s.Ext.OtherRuns
		if !slices.IsSortedFunc(others, compareChecks) {
			others = slices.Clone(others)
			slices.SortFunc(others, compareChecks)
		}
		for _, run := range others {
			h.Write([]byte("other\x00" + run.Name + "\x00" + strconv.FormatUint(uint64(run.CheckRunID), 10) + "\x00" + run.Status + "\x00" + run.Conclusion + "\x01"))
		}
		for _, name := range statusContexts(s.Ext.AllStatuses) {
			if state := s.Ext.AllStatuses[name].State; !contracts.TerminalStatusState(state) {
				h.Write([]byte("newest\x00" + name + "\x00" + state + "\x01"))
			}
		}
	}
	var snapshot [sha256.Size]byte
	h.Sum(snapshot[:0])
	return snapshot
}

// compareChecks orders checks by name, then check-run id, as Ext's OtherRuns keeps them.
func compareChecks(a, b Check) int {
	if c := strings.Compare(a.Name, b.Name); c != 0 {
		return c
	}
	return cmp.Compare(a.CheckRunID, b.CheckRunID)
}

// head is the head the record is of.
func (s State) head() contracts.CIHead {
	return contracts.CIHead{Owner: s.Owner, Repo: s.Repo, Number: s.Number, SHA: s.SHA}
}

// statusContexts returns the contexts of statuses (Statuses, or Ext's AllStatuses) in order, nil
// when it holds none.
func statusContexts[S Status | NewestStatus](statuses map[string]S) []string {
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
	// evidence is an optional, caller-opened bucket. Only the head fence writes a head's state in it
	// (changeHead), and the revision loop's lease and publishing state are its only other keys.
	evidence bus.KeyValue
	// lifetime is how long a head's source series lives after its last source change, its
	// deadline's distance (D3, D15): evidenceLifetime in every store but a test's, which sets a
	// short one before it writes, as it sets a hook.
	lifetime time.Duration
	// cutHook, when set, runs before a revision loop of the store writes its accounting's
	// checkpoint (writeCut), and false answers that the loop writes none: a test makes a process
	// whose checkpoint is missing. Nil in every store but a test's.
	cutHook func() bool
	// sweepHook, when set, runs at each timed sweep of a revision loop of the store (keepAccounts),
	// and false answers that the loop skips it: a test runs each sweep itself (sweepDue), at the time
	// it names. Nil in every store but a test's.
	sweepHook func() bool
	// refusals counts the source changes of the evidence bucket this store refused before commit
	// (refuseChange).
	refusals refusalCounts
	// fenceHook, when set, runs with each refusal of a head write's expectation the head fence
	// classified as a conflict (changeHead), before it reads the head again. Nil in every store but
	// a test's.
	fenceHook func(head cievidence.Head, err error)
	// slotHook, when set, runs with a head each time a source change of it finds both its revision
	// slots owed and waits (changeHead). Nil in every store but a test's.
	slotHook func(head cievidence.Head)
	// sendHook, when set, runs with a head before each send of it reads the head to commit its
	// first send (startSend), within the send's ctx: a test holds a sender there. Nil in every
	// store but a test's.
	sendHook func(ctx context.Context, head cievidence.Head)
	// publishingHook, when set, answers the publishing state each head snapshot decides under in
	// place of the state the stream's leader answered (readPublishing): a test plants an old read
	// there. Nil in every store but a test's.
	publishingHook func(publishingState) publishingState
	// encodeRevision is the store's one encoder of a revision's text, cievidence.EncodeRevision
	// in every store: the first send of a current revision (freezeSend) and a revision's move to
	// the kept slot before any send of it (sourceTransition) encode through it, once each, and the
	// revision check of a source change (encodeEvidence) too. A test replaces it with an encoder
	// that writes other compressed bytes for the same JSON; no production caller sets it.
	encodeRevision func(cievidence.Revision) ([]byte, error)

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
	// markHook, when set, runs in each publication of a claim taken with verify on (publish): with
	// false after the authorization point approved it and before its publishing mark is written
	// (markPublishing), and with true once the mark has committed, before the authorization point
	// reads the record again. A test stands the holder still at either point, past its claim's
	// life or while another listener writes. Nil in every store but a test's.
	markHook func(committed bool)
	// repairHook, when set, runs with a record's key each time a repair of values an older writer
	// dropped (repairDropped) is about to read the record: a test lands another listener's write
	// there. Nil in every store but a test's.
	repairHook func(key string)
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
	evidence        bus.KeyValue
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
	if o.evidence.Opened() && o.evidence.Bucket() != cievidence.EvidenceBucketName {
		return nil, fmt.Errorf("cistore: evidence handle names bucket %q, want %q", o.evidence.Bucket(), cievidence.EvidenceBucketName)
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
		evidence:        o.evidence,
		lifetime:        evidenceLifetime,
		encodeRevision:  cievidence.EncodeRevision,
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
// RecordSuite, RecordStatus, RecordAnswer, RecordPartialAnswer, RecordUnreadable, EvidenceSeq,
// CarriesHead, ReadHead, HasRecord, MaxAge, ReadMarks, VerifyRequests, MarkVerified,
// DoneVerifying, RetireVerify, ClearVerifyStop, ReadRequests, DoneReading, Asks and DoneAsking, and
// no way to reach the store behind it. Everything else on Store belongs to the listener's store and
// would panic here: the cache, the summary loop, Ping, Rewatch, StopWatch, EndWatch,
// WaitForCacheReady and the settlement transitions all go through the watcher a writer has not
// got, so the type a caller is given offers none of them rather than a comment telling it which to
// leave alone. The one watch a writer reads through is its process's watch of the verify requests
// (requests, VerifyWatch), which every writer the process binds shares.
type Writer struct {
	store    *Store
	requests *VerifyWatch
}

type writerOpts struct {
	clock    clock.Clock
	evidence bus.KeyValue
	state    bus.KeyValue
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

// WithWriterStateBucket gives OpenWriter the CI state bucket's handle to write through in place of
// the one it opens on its connection: for a test that wraps the handle's legacy and jetstream
// handles (bus.NewKeyValue) to inject a fault, since a write given its caller's context goes
// through the jetstream handle, which OpenWriter builds from the connection. The handle must name
// bus.CIStateBucket.
func WithWriterStateBucket(kv bus.KeyValue) WriterOption {
	return func(o *writerOpts) { o.state = kv }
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
// Its options are WriterOptions alone (WithWriterClock, WithWriterEvidenceBucket and
// WithWriterStateBucket). The listener's Open owns the settlement bucket's copies and TTL,
// verify, the merge-window App and the summary observer. No Option of Open's reaches a Writer.
func OpenWriter(conn *nats.Conn, js nats.JetStreamContext, logger *logging.Logger, requests *VerifyWatch, opts ...WriterOption) (*Writer, error) {
	o := writerOpts{clock: clock.Real()}
	for _, f := range opts {
		f(&o)
	}
	kv := o.state
	if !kv.Opened() {
		var err error
		if kv, err = bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket); err != nil {
			return nil, err
		}
	} else if kv.Bucket() != bus.CIStateBucket {
		return nil, fmt.Errorf("cistore: state handle names bucket %q, want %q", kv.Bucket(), bus.CIStateBucket)
	}
	if o.evidence.Opened() && o.evidence.Bucket() != cievidence.EvidenceBucketName {
		return nil, fmt.Errorf("cistore: evidence handle names bucket %q, want %q", o.evidence.Bucket(), cievidence.EvidenceBucketName)
	}
	s := &Store{
		combiners:      map[string]*keyCombiner{},
		rewatched:      make(chan struct{}),
		logger:         logger,
		clock:          o.clock,
		evidence:       o.evidence,
		lifetime:       evidenceLifetime,
		encodeRevision: cievidence.EncodeRevision,
	}
	// One handle for the store's life: nothing moves it, since a writer has no watcher to
	// rewatch. The cache stays its zero value, since nothing a writer calls reads or writes it.
	s.kv = func() bus.KeyValue { return kv }
	return &Writer{store: s, requests: requests}, nil
}

// RecordRuns folds every check run of one head into the head's record in one compare-and-swap
// (recordRuns), and reports whether that changed it: runs the record already holds, or ones its own
// rules refuse as older, change nothing and are no news for a caller counting what a pass did.
// Restoring only a dropped AppID writes the record and reports a change without re-arming the
// head or changing its quiet period.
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

// RecordStatus folds one commit status into the head's record and reports whether that changed
// it, as RecordRuns does (recordStatus). A status the record already holds, an older one than the
// record keeps for its context, and one the record's bounds refuse (write) change nothing.
// It takes a status in any state: with an evidence bucket the head's evidence record keeps it and
// each pull request's record keeps the newest terminal one of its context in its statuses; without
// one, a status in no terminal state (contracts.TerminalStatusState) changes nothing. A status with
// no context is always refused.
func (w *Writer) RecordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	return w.store.recordStatus(ctx, observation)
}

// writeSource says who writes an observation into a record, which decides the record's Webhook
// mark and its time (WebhookAt): byRead is Dispatch's read of the head (Writer), which leaves the
// mark as it found it, and byWebhook is the listener's webhook (Store.Record, Store.RecordSuite),
// which sets it.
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
			if st.Webhook && st.WebhookAt == 0 {
				st.WebhookAt = last
			}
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

// Snapshot is the record's snapshot (State.Hash) as its bytes: it moves where a check run, a suite
// or a commit status the settlement reads changes, and not where a write changes only what the
// snapshot leaves out, such as an App id a write restores, whether GitHub listed a pull request
// on a suite, a status's time or link, or the webhook mark. A head with no record has the
// snapshot of an empty one.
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
// use for. With an evidence bucket the observation goes into the head's evidence record, and the
// record of the pull request it names is derived from that (writeHead); without one the record
// folds it by its own rules, as the build before does (applyCheckRun).
func (s *Store) Record(ctx context.Context, observation contracts.CIObservation) error {
	if s.evidence.Opened() {
		_, _, err := s.writeHead(ctx, evidenceHeadOf(observation), s.naming(observation.Number, byWebhook), foldRuns([]contracts.CIObservation{observation}), listedWrite)
		return err
	}
	_, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", s.marked(byWebhook, withoutExt(func(st *State) bool {
		return s.applyCheckRun(st, observation)
	})))
	return err
}

// recordRuns folds every check run of observations, all of one head, into that head's record as
// one mutation, so one compare-and-swap writes them all or none (update, write), and reports
// whether any of them changed the record. Each run goes through the record's own rules
// (applyCheckRun), in the order given, exactly as it would written alone. A write past the
// record's bounds is refused whole, as one webhook's observation past them is: the record is
// written as it was, marked Overflowed, so it never settles on part of the head (write, atBounds).
// Runs of more than one head are refused before anything is read, and no run is no write. With an
// evidence bucket the runs go into the head's evidence record in one change instead, and the
// record of the pull request they name is derived from it (writeHead).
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
	if s.evidence.Opened() {
		_, changed, err := s.writeHead(ctx, evidenceHeadOf(head), s.naming(head.Number, byRead), foldRuns(observations), listedWrite)
		return changed, err
	}
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", s.marked(byRead, withoutExt(func(st *State) bool {
		changed := false
		for _, observation := range observations {
			if s.applyCheckRun(st, observation) {
				changed = true
			}
		}
		return changed
	})))
}

// withoutExt is mutate, a fold of the build before's rules (a store with no evidence bucket), that
// drops the record's Ext wherever it changes the record, as the build before drops it: the fold
// derives none, so Ext's runs and statuses would no longer be the record's.
func withoutExt(mutate func(*State) bool) func(*State) bool {
	return func(st *State) bool {
		if !mutate(st) {
			return false
		}
		st.Ext = nil
		return true
	}
}

// applyCheckRun folds one check run into st and reports whether that changed it. An observation of
// the same run that may not replace the held one (observationMayReplace, which ranks a finished run
// over a running or queued one) changes nothing, and neither does one st already holds. A run older
// than the one st holds of its name (checkRunIDIsOlder) changes nothing either, unless it concludes
// (concludes) while the held run does not and may replace the check's concluded run
// (concludedMayReplace): it is then that concluded run (Check.Concluded). A newer run keeps the
// held run as its concluded run where the held run concludes, and the held run's concluded run
// where it does not; a run that concludes keeps none, since it decides its check alone.
//
// A change stamps the record's LastEventAt on the store's clock. The record keeps the App that
// posted each run (Check.AppID). An observation that differs from the held run only in the App it
// names is written and moves neither the settlement nor the quiet period, as a suite's listing
// alone does (recordSuite): a run's App is no new fact of the head's CI. A record written before
// the record kept the App holds none, and a writer of an earlier release drops it at each write,
// so a read writes the same run back with its App, which must take no claim away.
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
// Every other change -- a run that is not the merge window's, and the window's run in the place
// of a run of its name that was not (a run of that name from another App, or an earlier run that
// holds no mark), whose snapshot moves -- re-arms the record (rearm), which takes a held claim
// away, and clears SettledHash, whether or not rearm acted.
func (s *Store) applyCheckRun(st *State, observation contracts.CIObservation) bool {
	if st.Checks == nil {
		st.Checks = map[string]Check{}
	}
	key := observation.CheckName
	current, held := st.Checks[key]
	next := Check{
		Name:       observation.CheckName,
		CheckRunID: checkRunID(observation.CheckRunID),
		URL:        observation.URL,
		Status:     observation.Status,
		Conclusion: observation.Conclusion,
		ObservedAt: observation.ObservedAt,
		AppID:      observation.AppID,
	}
	if held && next.CheckRunID == current.CheckRunID {
		next.MergeWindow = current.MergeWindow
	} else {
		next.MergeWindow = s.mergeWindowRun(observation.CheckName, observation.AppID)
	}
	if held {
		switch {
		case checkRunIDIsOlder(observation.CheckRunID, uint64(current.CheckRunID)):
			run := next
			if !concludes(run) || concludes(current) || !concludedMayReplace(run, current.Concluded) {
				return false
			}
			next = current
			next.Concluded = run.concludedRun()
		case observation.CheckRunID == uint64(current.CheckRunID):
			if !observationMayReplace(observation.ObservedAt, current.ObservedAt, observation.Status, current.Status) {
				return false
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
		if current == next {
			return false
		}
		named := current
		named.AppID = next.AppID
		if named == next {
			st.Checks[key] = next
			return true
		}
	}
	st.Checks[key] = next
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

// mergeWindowRun reports whether the listener may first mark a run named name, posted by the App
// appID, as the window's run: its name is contracts.MergeWindowCheck and its App matches
// WithMergeWindowApp. The name alone proves nothing. A Writer or a listener given no App marks no
// new run. Both paths a run takes into a record ask it (applyCheckRun, pullFields).
func (s *Store) mergeWindowRun(name, appID string) bool {
	return s.mergeWindowApp != "" && name == contracts.MergeWindowCheck && appID == s.mergeWindowApp
}

// RecordSuite folds a check_suite observation of a webhook into the per-commit state, waiting for
// it no longer than ctx allows (update), and sets the record's webhook mark (marked). It answers
// the error alone, as Record does.
func (s *Store) RecordSuite(ctx context.Context, observation contracts.CIObservation) error {
	_, err := s.recordSuite(ctx, observation, byWebhook)
	return err
}

// RecordStatus folds a commit status of a webhook into its head's record, waiting for it no longer
// than ctx allows, and answers the error alone, as Record does (recordStatus). A `status` delivery
// names no pull request, so with an evidence bucket the status goes into the head's evidence record
// and, unless the delivery shows that no branch is at the head (NoBranchHead), into each pull
// request's record of the head the bucket holds, by the listing that record keeps and with no
// webhook mark; without one it is recorded nowhere.
func (s *Store) RecordStatus(ctx context.Context, observation contracts.StatusObservation) error {
	_, err := s.recordStatus(ctx, observation)
	return err
}

// recordSuite is the one body both forms of RecordSuite share, and reports whether the
// observation changed the head's record: an observation that repeats the stored suite changes
// nothing. One that differs from the stored suite only in whether GitHub listed a pull request on
// it (NoPullRequest) is written and moves neither the settlement nor the quiet period, as a newer
// commit status in the same state does (recordStatus): the snapshot (Hash) leaves that fact out,
// and a listener of the release before writes the record without it, so a Dispatch writing it
// back after each such write must not re-arm a head that listener has claimed or settled.
// Every other change re-arms the head, clears SettledHash and restarts the quiet period.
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
//
// With an evidence bucket the observation goes into the head's evidence record, and the record of
// the pull request it names is derived from it (writeHead); a workflow run's event of a suite,
// which names no pull request, updates an existing series only. It neither starts a series nor
// releases a read deferred by a commit status. Without an evidence bucket it writes nothing.
func (s *Store) recordSuite(ctx context.Context, observation contracts.CIObservation, source writeSource) (bool, error) {
	if s.evidence.Opened() {
		kind := listedWrite
		if observation.Status == "" {
			kind = workflowEventOnly
		}
		_, changed, err := s.writeHead(ctx, evidenceHeadOf(observation), s.naming(observation.Number, source), foldSuite(observation), kind)
		return changed, err
	}
	if observation.Status == "" && observation.WorkflowEvent != "" {
		return false, nil
	}
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", s.marked(source, withoutExt(func(st *State) bool {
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
	})))
}

// recordStatus folds one commit status into the head's record and reports whether that changed
// it. The record keeps the newest status of each context by GitHub's created_at (statusMayReplace),
// so an older status than the kept one changes nothing. A new context, or a newer status in
// another state, re-arms a settled head, clears SettledHash and restarts its quiet period, as a
// late check run does, so the head settles again and that settlement names it. A newer status in
// the same state is recorded, its time, link and description replacing the kept ones, and moves
// neither the snapshot (Hash) nor the quiet period, so no settlement follows it. At the record's
// bounds a status gives way and is not recorded (write). A status with no context is refused
// before anything is read.
//
// With an evidence bucket a status in any state goes into the head's evidence record, and the
// record of the pull request it names is derived from it (writeHead): its statuses keep each context's
// newest terminal status (contracts.TerminalStatusState, the rule of statuses alone) and its Ext
// each context's newest status in any state. A `status` webhook's (Webhook), which names no pull
// request, writes the record of each pull request of the head the bucket holds, by the listing that
// record keeps (writeHead), unless its delivery lists branches that contain the head and none is at
// it (NoBranchHead): then no pull request from a branch of the repository was at the head when
// GitHub made the status, and it writes no record. A pull request whose record a later write makes
// takes it then. Nor does such a status ask a read of a head whose record it made (ReadDeferred)
// until a write names a pull request of the head.
// Without an evidence bucket, the record keeps a status in success, failure or error of a pull
// request alone: another state, and a status that names no pull request, change nothing and are no
// error.
func (s *Store) recordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	if observation.Context == "" {
		return false, fmt.Errorf("cistore: commit status in state %q of %s/%s@%s has no context, which keys a status",
			observation.State, observation.Owner, observation.Repo, observation.SHA)
	}
	if s.evidence.Opened() {
		head := cievidence.Head{Owner: observation.Owner, Repo: observation.Repo, SHA: observation.SHA}
		kind := listedWrite
		switch {
		case observation.Webhook && observation.NoBranchHead:
			kind = statusOffBranchHeads
		case observation.Webhook:
			kind = statusEventOnly
		}
		_, changed, err := s.writeHead(ctx, head, s.naming(observation.Number, byRead), foldStatus(observation), kind)
		return changed, err
	}
	if observation.Number == "" || !contracts.TerminalStatusState(observation.State) {
		return false, nil
	}
	name := observation.Context
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, name, s.marked(byRead, withoutExt(func(st *State) bool {
		next := Status{
			Context:     name,
			State:       observation.State,
			CreatedAt:   observation.CreatedAt,
			URL:         observation.URL,
			Description: observation.Description,
		}
		current, held := st.Statuses[name]
		if held {
			if !statusMayReplace(observation.CreatedAt, current.CreatedAt) {
				return false
			}
			next.ObservedAt = current.ObservedAt
			if current == next {
				return false
			}
		}
		now := s.clock.Now().UnixMilli()
		next.ObservedAt = now
		if st.Statuses == nil {
			st.Statuses = map[string]Status{}
		}
		st.Statuses[name] = next
		if !held || current.State != next.State {
			rearm(st)
			st.SettledHash = ""
			st.LastEventAt = now
		}
		return true
	})))
}

// statusMayReplace reports whether a commit status created at incomingAt may replace the kept
// status of its context, created at storedAt: an older one may not. Every status the record keeps
// is terminal, so at an equal time, or with neither time readable, the later one read wins, as
// observationMayReplace orders two observations of one rank.
func statusMayReplace(incomingAt, storedAt string) bool {
	return observationMayReplace(incomingAt, storedAt, "completed", "completed")
}

// rearm moves st's generation where a change of its snapshot invalidates a settlement of it: one
// published and marked (SettledEmitted), one a claim of the current generation holds, or one whose
// generation st's Ext marks publishing (RecordExt.Publishing), which may have left the listener
// with no claim standing, as a give-up of a marked claim's request leaves it (stopVerify).
func rearm(st *State) {
	marked := st.Ext != nil && st.Ext.Publishing != nil && st.Ext.Publishing.Generation == st.Generation
	if !st.SettledEmitted && (st.Claim == nil || st.Claim.Generation != st.Generation) && !marked {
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
// Each check, suite and commit status is the one the records rank highest (checkOrder,
// suiteOrder, statusOrder). The webhook mark and the overflow are any record's, and the last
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
	for _, st := range states {
		for name, check := range st.Checks {
			if held, ok := merged.Checks[name]; !ok || checkOrder(check, held) > 0 {
				merged.Checks[name] = check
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
		merged.Overflowed = merged.Overflowed || st.Overflowed
		merged.WebhookAt = max(merged.WebhookAt, st.WebhookAt)
		merged.LastEventAt = max(merged.LastEventAt, st.LastEventAt)
		merged.Schema = max(merged.Schema, st.Schema)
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

// checkOrder ranks two records' copies of one check for MergeStates, above zero where a ranks
// higher: the higher run id, as checkRunIDIsOlder keeps it, then the later time it was observed
// at, a time that reads ranking above one that does not (observedOrder), then the further status
// (progressRank), then a conclusion over none, then the conclusion, and last the rest of the copy
// as written, so two copies that differ in anything rank the same way in any order. Of two copies
// of one run neither of which carries a time, the one that finished ranks highest, where the
// listener would keep whichever came last.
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
		strings.Compare(a.Name, b.Name))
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
		strings.Compare(a.Context, b.Context))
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
			stampSchema(st)
		}
		return ok, err
	})
	if err != nil || !ok {
		return state, ok, err
	}
	s.putWritten(epoch, key, state, revision)
	return state, true, nil
}

// putWritten puts st, which a write through the handle of epoch stored under key at revision, into
// the cache, and marks the key changed where the cache held another revision of it.
func (s *Store) putWritten(epoch uint64, key string, st State, revision uint64) {
	written := cachedOf(st, revision)
	// Stored a moment ago: the update returns no time, so this clock's stands in for it.
	written.stored = time.Now().UnixMilli()
	s.mu.Lock()
	defer s.mu.Unlock()
	moved := s.movedLocked(epoch, key, revision)
	s.cache.Put(s.watcher, epoch, key, written, revision)
	if moved {
		s.markChangedLocked(key)
	}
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
// settles the head again with no read (resettles). With an evidence bucket it first
// folds the record into the head's evidence record (the bridge, bridgeBeforeClaim):
// where the record holds what that one does not, the record is written again from it
// and this claim is not taken, since the snapshot it expected has moved. A verify claim takes the
// claim ID of a publishing mark standing for the record's generation and the expected snapshot
// (markStands), so the next claim of a settlement that may already have left the listener is again
// the marked claim, which no replica reclaims (ReclaimSettlement); any other verify claim mints a
// fresh ID.
func (s *Store) ClaimSettlement(key, expectedHash string, expectedGeneration uint64, now int64, debounce time.Duration) (State, bool, error) {
	if s.evidence.Opened() {
		if bridged, err := s.bridgeBeforeClaim(key); err != nil || bridged {
			return State{}, false, err
		}
	}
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
		state.Claim = &SettlementClaim{
			Hash:       expectedHash,
			Generation: expectedGeneration,
			ClaimedAt:  s.clock.Now().UnixMilli(),
			Verify:     verify,
		}
		switch {
		case !verify:
		case state.markStands(expectedHash) && state.Ext.Publishing.ClaimID != "":
			state.Claim.ID = state.Ext.Publishing.ClaimID
		default:
			if claimID == "" {
				claimID = id.New()
			}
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
// Its compare-and-swap refuses a claim marked publishing for the record's generation and
// snapshot (State.publishingMarked): that claim's settlement may have left the listener, so it
// is renewed at its generation (RenewSettlement), and a reclaim racing its mark never makes the
// next generation beside the holder's publication.
func (s *Store) ReclaimSettlement(key string, generation uint64, staleBefore int64) (bool, error) {
	_, reclaimed, err := s.casState(key, func(state *State) (bool, error) {
		if state.Claim == nil ||
			state.Claim.Generation != generation ||
			(state.Generation == generation && state.Claim.ClaimedAt >= staleBefore) ||
			state.publishingMarked() {
			return false, nil
		}
		state.Claim = nil
		clearPublishing(state)
		bumpGeneration(state)
		return true, nil
	})
	return reclaimed, err
}

// RenewSettlement takes over a stale claim whose holder could have published its settlement before
// it died, keeping its generation: the claim was taken with verify off (Claim.Verify false), so its
// holder published as soon as it claimed, with no answer to wait for, or the record's Ext marks it
// publishing for the record's generation and snapshot (State.publishingMarked), which its holder
// writes only once the authorization point approved its settlement, just before it publishes
// (markPublishing). The claim is of the record's generation and of the snapshot hash, which the
// record still hashes to; it was claimed before staleBefore; and the record is still due at now.
// The record then carries a new claim of that generation and snapshot, stamped taken now, with
// this store's verify setting, and answers it, so the caller settles it as any claim it took
// (publishClaim). With verify on the claim keeps its ID, or takes a fresh one where it has none,
// since a verify request names its claim's ID (ask); with verify off it carries none, as every
// claim that waits on no request does (publish). With verify on that claim asks a verify request
// and publishes only on the answer to the request its ID names, never on an answer to an earlier
// holder's claim as that holder wrote it (sameClaim). The mark keeps counting for it, since it names no
// claimed_at, and a claim taken with verify off that this store renews with verify on is marked
// here, since its holder may have published already: a holder of the new claim that dies too
// leaves it to be renewed again rather than reclaimed. The settlement it publishes has the same
// generation, snapshot and dedupe key as the one the dead holder may have published. The envelope
// carries no Nats-Msg-Id, so the stream stores both copies, and each reader takes the second for a
// copy of the first by its generation and snapshot: every reader sees one identity across a crash
// between a publish and its mark.
//
// A claim taken with verify on and not marked is never renewed here, answered or not: its holder
// published nothing, since it publishes only once its mark has committed. An identified one is
// taken over with its request (TakeOverClaim); any other is reclaimed with a new generation
// (ReclaimSettlement), and the record's next claim asks again.
//
// The rule is this build's. The build before reclaims every stale claim with a new generation, and
// keeps doing so during this build's rolling deploy: it drops Ext, the mark with it, at its next
// write. A claim whose record moved after it was claimed is reclaimed that way here too, and the
// record settles again at the next generation. The generation only ever grows.
func (s *Store) RenewSettlement(key string, generation uint64, hash string, staleBefore, now int64, debounce time.Duration) (State, bool, error) {
	var claimID string
	state, renewed, err := s.casState(key, func(state *State) (bool, error) {
		if state.Claim == nil || (state.Claim.Verify && !state.publishingMarked()) || state.Claim.Generation != generation ||
			state.Generation != generation || state.Claim.Hash != hash || state.Claim.ClaimedAt >= staleBefore {
			return false, nil
		}
		current := cachedOf(*state, 0)
		if current.Hash() != hash || !due(current, now, debounce) {
			return false, nil
		}
		state.Claim.ClaimedAt = s.clock.Now().UnixMilli()
		state.Claim.Verify = s.verify
		switch {
		case !s.verify:
			state.Claim.ID = ""
		case state.Claim.ID == "":
			if claimID == "" {
				claimID = id.New()
			}
			state.Claim.ID = claimID
		}
		if s.verify && !state.publishingMarked() {
			setPublishing(state)
		}
		return true, nil
	})
	if err != nil || !renewed {
		return State{}, false, err
	}
	return state, true, nil
}

// markPublishing writes the publishing mark of own's settlement into key's record
// (RecordExt.Publishing), which own's holder does with verify on once the authorization point
// (ClaimStillHeld) approved the claim's settlement, just before it publishes it (publish): a crash
// between that publish and its mark (MarkSettled) leaves the mark standing, and the process that
// finds the claim stale renews it at its generation (RenewSettlement) rather than reclaiming it.
// The compare-and-swap lands only while the record still carries own itself (sameClaim: its id,
// generation, snapshot and claimed_at), unsettled, at own's generation and snapshot; a reclaim or
// a renewal that landed first leaves nothing of own's to mark. It does not ask whether the claim is
// still live: a mark that commits after the claim ran out is caught by the authorization point the
// holder reads again after it, which refuses, so the holder publishes nothing, and the claim it
// marked is renewed with a verify request of its own. A record whose mark already counts for the
// claim is not written again, and answers true. The mark is no change of evidence: the snapshot
// (Hash) leaves it out, so it moves no generation and re-arms nothing.
func (s *Store) markPublishing(key string, own SettlementClaim) (bool, error) {
	var held bool
	_, marked, err := s.casState(key, func(state *State) (bool, error) {
		held = false
		if state.SettledEmitted || state.Claim == nil || !sameClaim(*state.Claim, own) ||
			state.Generation != own.Generation || state.Hash() != own.Hash {
			return false, nil
		}
		if state.publishingMarked() {
			held = true
			return false, nil
		}
		setPublishing(state)
		return true, nil
	})
	if err != nil {
		return false, err
	}
	return marked || held, nil
}

// setPublishing writes the publishing mark of the settlement of the claim st carries
// (RecordExt.Publishing), making Ext for a record the build before wrote last, which holds none.
func setPublishing(st *State) {
	if st.Ext == nil {
		st.Ext = &RecordExt{}
	}
	st.Ext.Publishing = &PublishingMark{ClaimID: st.Claim.ID, Generation: st.Claim.Generation, Snapshot: st.Claim.Hash}
}

// ReleaseClaim clears the claim of generation and claimID as its caller last wrote it at claimedAt,
// after a failed publication or a record overflow. A takeover or refresh changes ClaimedAt, and a
// new incarnation changes ID, so a delayed release leaves that claim unchanged. A claim the record
// marks publishing (State.publishingMarked) keeps its generation and the mark: its publish that
// errored may have reached the stream, since a timeout is an unknown outcome, not proof of no
// commit (D3), so the record's next claim publishes the same identity on a fresh answer. Any other
// claim's release moves the generation.
func (s *Store) ReleaseClaim(key string, generation uint64, claimID string, claimedAt int64) (bool, error) {
	_, released, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(claimID, generation, claimedAt) {
			return false, nil
		}
		if !state.publishingMarked() {
			clearPublishing(state)
			bumpGeneration(state)
		}
		state.Claim = nil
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
// It also clears the claim's publishing mark (markPublishing). A record an older writer wrote over
// the claim between the publication and the mark, dropping values it does not know, is first
// restored inside the compare-and-swap where restoring only those values returns it to the published
// snapshot (restoreDroppedAt), so the mark settles it at the hash it published.
func (s *Store) MarkSettled(key string, published State) (bool, error) {
	generation := published.Generation
	if published.Claim == nil || published.Claim.Generation != generation {
		return false, nil
	}
	var value *evidenceValue
	_, marked, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(published.Claim.ID, generation, published.Claim.ClaimedAt) {
			return false, nil
		}
		if err := s.restoreDroppedAt(state, published, &value); err != nil {
			return false, err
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
		clearPublishing(state)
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
// an overflowed one does not. It is exported for a reader of the bucket in another package, which
// tells a record the listener will settle from one it will not by the listener's own rule.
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

// terminal reports whether st holds a check and every check it holds has finished: each entry of
// its checks and of its Ext's OtherRuns, so another App's run of a shared name holds the head as
// the name's own run does.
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
	return !holdsOtherRun(st)
}

// holdsOtherRun reports whether a run of st's Ext's OtherRuns has not finished.
func holdsOtherRun(st State) bool {
	if st.Ext == nil {
		return false
	}
	for _, run := range st.Ext.OtherRuns {
		switch classify(run) {
		case catRunning, catQueued:
			return true
		}
	}
	return false
}

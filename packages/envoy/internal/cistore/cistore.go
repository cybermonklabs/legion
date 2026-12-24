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
	"github.com/sjawhar/envoy/checknames"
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
	// StartedAt is the run's started_at, as the observation carries it
	// (contracts.CIObservation.StartedAt), "" where none named it; an observation of the same run
	// that names none keeps the one held. It decides whether a run of ci-ok's proves a check
	// (checkStart); a listener or a Dispatch of an earlier release drops it at its next write of the
	// record, after which the time the record observed the run stands in for it.
	StartedAt string `json:"started_at,omitempty"`
	// AppID is the id of the GitHub App that posted the run, as the observation carries it
	// (contracts.CIObservation.AppID), and empty where the observation named none. A listener or
	// a Dispatch of an earlier release drops it at its next write of the record.
	AppID string `json:"app_id,omitempty"`
	// MergeWindow says the listener first wrote this run with the merge window's mark
	// (mergeWindowRun, WithMergeWindowApp). The run is named checknames.MergeWindowCheck or
	// checknames.MergeOrderCheck, and its App matches that setting. The snapshot (Hash) leaves it out.
	// Every later write of the same CheckRunID keeps the stored mark, including an unmarked run.
	// A Writer never first marks a window run. A window run it discovers after a lost webhook is
	// ordinary and can re-arm the head once. An earlier-release writer drops the mark, after which
	// the same run remains ordinary even when a configured listener writes it again.
	MergeWindow bool `json:"merge_window,omitempty"`
	// MergeBot says the listener first wrote this run with the merge bot's mark (mergeBotRun,
	// WithMergeBotApp): the run is named checknames.MergeBotCheck and its App matches that setting.
	// The run passes on a head only after the head's group passed, so no settlement waits on it:
	// the snapshot (Hash) leaves it out and it re-arms nothing (applyCheckRun). The mark follows
	// its CheckRunID as MergeWindow does, and an earlier-release writer drops it the same way.
	MergeBot bool `json:"merge_bot,omitempty"`
	// Verification keeps Dispatch's approval check available to the merger without
	// letting the check's own output become CI evidence that it can wait on.
	// Like MergeBot, the mark follows the CheckRunID across writes.
	Verification bool `json:"verification,omitempty"`
	// VerificationUpdatedAt orders this marked run's results across records of the same head.
	// It is the recorder's Unix time in microseconds for the last observed change to the result.
	VerificationUpdatedAt int64 `json:"verification_updated_at,omitempty"`
	// Concluded is the newest run of this name below CheckRunID that concluded (concludes), kept
	// while the check's own run has not: with graph-only CI a pull_request workflow run skips a job
	// that a workflow_dispatch run of the same head runs, and the skipped job's check run can have
	// the higher id, which alone would hide the dispatched run's failure. It decides no group and
	// no check_runs entry; the settlement names it in concluded_runs while the check's own run is
	// skipped (SummaryOf). The zero value is none. A listener of the release before ignores it on
	// read and drops it at its next write, as an earlier writer drops AppID.
	Concluded ConcludedRun `json:"concluded,omitzero"`
	// BeforeCIOKEnd is, for a check of ci-ok's (contracts.NamesCIOK) whose own run did not begin
	// before contracts.CIOKEvidenceEnd (provesCIOK), the completed run of its name of the highest
	// id below its own that began before that instant (beforeCIOKEndRun): from that instant a run of
	// ci-ok's proves no check, since a check names the job or the test target that proves it and
	// ci-ok, which judges every job of its run, names neither. So the newest run of ci-ok's from
	// before it decides a check whatever later run of the name the head holds, and Dispatch's check
	// states settler reads it here, as the results route reads GitHub's. The zero value is none. It
	// decides no group, no check_runs entry and no snapshot (Hash). A listener or a Dispatch of an
	// earlier release drops it at its next write of the record, which then holds no run that proves
	// a check, so the settler reads the check as having no run: never a pass.
	BeforeCIOKEnd CIOKRun `json:"before_ci_ok_end,omitzero"`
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

// CIOKRun is a run of ci-ok's from before contracts.CIOKEvidenceEnd that a check keeps below its
// own (Check.BeforeCIOKEnd): the run as a concluded run holds it, and its start, "" where the
// record held none.
type CIOKRun struct {
	ConcludedRun
	StartedAt string `json:"started_at,omitempty"`
}

// AppRun is a run that the record keeps beside a check's own run as the newest run of the check's
// name by another App (State.ChecksByApp): its id, its status, GitHub's conclusion word of it and
// when the record observed it, which order two observations of one run as they order a check's
// (observationMayReplace). It is a value, so two records' runs compare whole (keepAppRuns).
type AppRun struct {
	CheckRunID            checkRunID `json:"check_run_id"`
	Status                string     `json:"status"`
	Conclusion            string     `json:"conclusion"`
	Verification          bool       `json:"verification,omitempty"`
	ObservedAt            string     `json:"observed_at"`
	VerificationUpdatedAt int64      `json:"verification_updated_at,omitempty"`
}

// appRun is c as the newest run of its name by its App (State.ChecksByApp).
func (c Check) appRun() AppRun {
	return AppRun{CheckRunID: c.CheckRunID, Status: c.Status, Conclusion: c.Conclusion, ObservedAt: c.ObservedAt,
		Verification: c.Verification, VerificationUpdatedAt: c.VerificationUpdatedAt}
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
// it from GitHub's read of the head; no webhook does, since a status event names no pull request.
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
	// VerificationChanged orders a same-ID terminal update after this claim's settlement.
	VerificationChanged bool `json:"verification_changed,omitempty"`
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
	// ChecksByApp holds, of each check name, the newest run of each App other than the App of the
	// name's own run in Checks, keyed by the name and then by the App's id as the run's
	// observation names it. Checks keeps one run per name, the run of highest id, so without it a
	// newer run of a name by another App takes the place of the run of the App that a base
	// branch's rules name for the check; together the two hold the newest run of each check name
	// per App, which the settlement names in check_runs_by_app (SummaryOf). It holds no run
	// without an App and no run by the merge window or merge bot that matches that producer's
	// own check. Marked Dispatch verification runs stay readable by their allowed App without
	// moving the snapshot. Configured readers ignore older verification runs from other Apps
	// without deleting them. This map is left out where no
	// name has runs of two Apps, so such a record is written, hashed and settled in the bytes of
	// the release before it. A listener or a Dispatch of an earlier release ignores it on read and
	// drops it at its next write of the record, as it drops Check.Concluded, and its settlement
	// still names each check once in check_runs. This release reads a record without it by Checks
	// alone, one run per name, and fills it again at its next write of a run of another App, as the
	// reconcile's next read of GitHub writes one; a rollback leaves Checks as this release wrote it.
	ChecksByApp map[string]map[string]AppRun `json:"checks_by_app,omitempty"`
	// Statuses holds the newest terminal commit status of each context, keyed by context
	// (recordStatus), and is left out of a record that holds none.
	Statuses       map[string]Status `json:"statuses,omitempty"`
	LastEventAt    int64             `json:"last_event_at"`
	Generation     uint64            `json:"generation"`
	EmittedCount   uint64            `json:"emitted_count"`
	SettledEmitted bool              `json:"settled_emitted"`
	// SettledReadMarks records the interpretation used by the last settlement.
	SettledReadMarks bool             `json:"settled_read_marks,omitempty"`
	Claim            *SettlementClaim `json:"claim,omitempty"`
	// HeldVerificationRuns preserve the prior observation when a claim delays a pass.
	HeldVerificationRuns []AppRun `json:"held_verification_runs,omitempty"`
	// Overflowed says the listener never settles this head again, because the head is past what it
	// can publish: a check run or check suite was refused because it would take the record past
	// maxRecordBytes or the record's settlement past maxSettlementBytes even with no commit status
	// in the record (write), or NATS refused the settlement itself (markOverflowed, from the
	// summary loop). A commit status never marks a record overflowed: at a bound it gives way to
	// the check runs (write). A head that settled before it overflowed keeps its last settlement;
	// nothing supersedes it.
	Overflowed bool `json:"overflowed,omitempty"`
	// Webhook says a webhook attributed to this pull request has written the record
	// (Store.Record, Store.RecordSuite). Dispatch's reads and Store.RecordHeld leave the mark
	// unchanged. The listener does not ask for reads of unmarked records (cachedRecord's waiting).
	// Dispatch's pass reads them again on its own wait while the pull request is open at that
	// commit, unless the pass's read shows
	// that the listener's webhooks name the pull request in its own repository for every run and
	// suite, or that GitHub answered nothing, and the rest of the stamp's conditions hold: a pass
	// beside a listener that marks records, a whole read, no pending status, no verify stop, and a
	// record that waits on no end (cireconcile's takeUpHead). A fork webhook that names no pull
	// request can update an existing record without marking it (Store.RecordHeld). A writer
	// that predates the field drops it. The snapshot (Hash) leaves it out.
	Webhook bool `json:"webhook,omitempty"`
	// WebhookAt is the mark's time in Unix milliseconds on the listener's clock. Dispatch uses
	// it to tell which listener it runs beside (Writer.ReadMarks). Dispatch reads and held
	// writes do not advance it. An older listener can write the mark without a time; the next
	// read or held write keeps the record's previous LastEventAt as the mark's time. The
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
	// which excludes runs marked as the merge window's, merge bot's or Dispatch verification,
	// ends the stop at once, and so does Dispatch's clear of it
	// (Writer.ClearVerifyStop), which empties all three.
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
	// A marked merge-window or merge-bot run keeps it, as do writes that change neither the
	// snapshot nor the settlement: a claim, a verify answer, a run's App alone, a suite's listing
	// alone, or a commit status's newer time in the same state. While SettledHash equals Hash, the
	// summary loop can settle the head again without a verify request (resettles).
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

	// verificationApps belongs to the reader, not the durable record.
	verificationApps []string
}

// WithVerificationApps returns a view whose CI readers ignore Dispatch verification runs from
// other Apps, including runs stored before the list was set. It leaves the stored runs intact.
// The caller must not modify ids while the view is in use.
func (s State) WithVerificationApps(ids []string) State {
	s.verificationApps = ids
	return s
}

func foreignVerificationRun(ids []string, name, app string) bool {
	return name == checknames.DispatchVerificationCheck && len(ids) != 0 && !slices.Contains(ids, app)
}

func (s State) ignoresVerificationRun(name, app string) bool {
	return foreignVerificationRun(s.verificationApps, name, app)
}

// readsConcludedRun requires publisher attribution for configured verification readers:
// the older-run fallback does not itself store an App.
func (s State) readsConcludedRun(name string, run ConcludedRun) bool {
	if run == (ConcludedRun{}) {
		return false
	}
	if name != checknames.DispatchVerificationCheck || len(s.verificationApps) == 0 {
		return true
	}
	for app, held := range s.ChecksByApp[name] {
		if held.CheckRunID == run.CheckRunID && !s.ignoresVerificationRun(name, app) {
			return true
		}
	}
	return false
}

// VerificationMarked reports whether the admitted primary Dispatch verification run is marked.
func (s State) VerificationMarked() bool {
	check, _ := s.VerificationCheck()
	return check.Verification
}

// VerificationCheck returns the newest admitted Dispatch verification run.
func (s State) VerificationCheck() (Check, bool) {
	const name = checknames.DispatchVerificationCheck
	check, ok := s.readPrimaryCheck(name, s.Checks[name])
	return check, ok && check.CheckRunID != 0
}

// AdmitsVerificationApp reports whether the current reader allows a stored verification App.
func (s State) AdmitsVerificationApp(app string) bool {
	return !s.ignoresVerificationRun(checknames.DispatchVerificationCheck, app)
}

func (s State) readPrimaryCheck(name string, check Check) (Check, bool) {
	if !s.ignoresVerificationRun(name, check.AppID) {
		return check, true
	}
	return s.allowedSecondaryVerificationCheck()
}

// allowedSecondaryVerificationCheck supplies the named result if the stored primary is foreign.
// Keep the primary and those other App copies on disk unchanged for readers with the list unset.
func (s State) allowedSecondaryVerificationCheck() (Check, bool) {
	const name = checknames.DispatchVerificationCheck
	var best AppRun
	var publisher string
	for app, run := range s.ChecksByApp[name] {
		if s.ignoresVerificationRun(name, app) {
			continue
		}
		if run.CheckRunID > best.CheckRunID || (run.CheckRunID == best.CheckRunID && app < publisher) {
			best, publisher = run, app
		}
	}
	if best.CheckRunID == 0 {
		return Check{}, false
	}
	return Check{Name: name, CheckRunID: best.CheckRunID, AppID: publisher, Status: best.Status,
		Conclusion: best.Conclusion, ObservedAt: best.ObservedAt, Verification: best.Verification,
		VerificationUpdatedAt: best.VerificationUpdatedAt}, true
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
// delivery even when it resolves to the same conclusion. It includes each
// commit status's context and state alone, as a status's own entry beside the
// checks', so a new context or a changed state moves the snapshot, a new time,
// link or description does not, and a record with no status hashes as it did
// before the record held statuses. For included checks it includes the concluded run
// (Check.Concluded), its id and conclusion, only where the check keeps one, so a
// new concluded run moves the snapshot and a record that keeps none hashes as it
// did before checks kept one. It includes each run of another App the record keeps
// beside a check's own (State.ChecksByApp), its name, App, id, status and
// conclusion, so such a run that arrives, or that moves on, moves the snapshot, and
// a record that keeps none hashes as it did before the record kept them.
//
// It hashes only CI evidence, not the checks that Dispatch posts about that evidence.
// Those checks cannot invalidate the verify answer or, through sealRecord, its Generation.
func (s State) Hash() string {
	snapshot := s.snapshot()
	return hex.EncodeToString(snapshot[:])
}

// snapshot is the fingerprint Hash writes, as its bytes: what the store's copy keeps of the
// record's runs, suites and statuses (cachedRecord). The listener and Dispatch compute it with
// the same App list. Stored marks always exclude their runs, even when the list is unset.
func (s State) snapshot() [sha256.Size]byte {
	h := sha256.New()
	checkNames := make([]string, 0, len(s.Checks))
	for name, check := range s.Checks {
		if !check.MergeWindow && !check.MergeBot && !check.Verification && !s.ignoresVerificationRun(name, check.AppID) {
			checkNames = append(checkNames, name)
		}
	}
	sort.Strings(checkNames)
	for _, name := range checkNames {
		check := s.Checks[name]
		h.Write([]byte("check\x00" + name + "\x00" + strconv.FormatUint(uint64(check.CheckRunID), 10) + "\x00" + check.Status + "\x00" + check.Conclusion + "\x01"))
		if s.readsConcludedRun(name, check.Concluded) {
			h.Write([]byte("concluded\x00" + name + "\x00" + strconv.FormatUint(uint64(check.Concluded.CheckRunID), 10) + "\x00" + check.Concluded.Conclusion + "\x01"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.ChecksByApp)) {
		runs := s.ChecksByApp[name]
		for _, app := range slices.Sorted(maps.Keys(runs)) {
			run := runs[app]
			if run.Verification || s.ignoresVerificationRun(name, app) {
				continue
			}
			h.Write([]byte("app run\x00" + name + "\x00" + app + "\x00" + strconv.FormatUint(uint64(run.CheckRunID), 10) + "\x00" + run.Status + "\x00" + run.Conclusion + "\x01"))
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
	// commits indexes the copy's rows by commit: under each commit's key (commitKey), the bucket
	// key of every record the copy holds of that commit. It is kept beside the copy, from the
	// hooks that see every row the copy stores and removes (storedLocked, removedLocked) and by
	// hand where the copy's own removals pass no hook (dropExpiredLocked), and guarded by mu with
	// the copy. A CI delivery that names no pull request is written onto each record it names
	// (RecordHeld, heldHeads): about 11,800 such deliveries an hour in production, each one map
	// lookup here, where a watch of the bucket per delivery would make and drop a JetStream
	// consumer for each and a walk of every row would cost O(records) for each.
	commits map[string]map[string]struct{}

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
	// mergeWindowApp is the App whose merge-window and Legion merge order runs the listener marks.
	// It is empty in every Writer and in a listener configured to mark no run.
	mergeWindowApp string
	// mergeBotApp is the GitHub App whose run named checknames.MergeBotCheck the listener marks as
	// the merge bot's own (WithMergeBotApp, applyCheckRun). It is empty in every Writer and in a
	// listener configured to mark no run.
	mergeBotApp         string
	verificationApps    []string
	dropLogMu           sync.Mutex
	droppedVerification map[uint64]struct{}
	dropLogOrder        []uint64
	dropLogNext         int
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
	replicas         int
	ttl              time.Duration
	clock            clock.Clock
	verify           bool
	summaryObserver  SummaryObserver
	mergeWindowApp   string
	mergeBotApp      string
	verificationApps []string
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

// WithMergeWindowApp names the GitHub App that posts checknames.MergeWindowCheck and
// checknames.MergeOrderCheck. A mark keeps a verified snapshot unless the run replaces an
// ordinary run of that name. Empty, the default, marks no new window runs.
func WithMergeWindowApp(id string) Option {
	return func(o *openOpts) { o.mergeWindowApp = id }
}

// WithMergeBotApp names the GitHub App that posts the merge bot's own check run
// (ENVOY_MERGE_BOT_APP_ID): a run named checknames.MergeBotCheck that this App posted is written
// into the head's record marked (Check.MergeBot), unless the record already holds the same run,
// which keeps the mark it holds. Such a run re-arms nothing: it takes no claim away, starts no
// verify request and settles no settled head again (applyCheckRun). Empty, the default, counts no
// run as the merge bot's, so every run re-arms as it always did.
func WithMergeBotApp(id string) Option {
	return func(o *openOpts) { o.mergeBotApp = id }
}

// WithVerificationApps identifies the GitHub Apps allowed to post Dispatch verification.
// With no Apps configured, a check of that name is ordinary CI.
func WithVerificationApps(ids []string) Option {
	return func(o *openOpts) { o.verificationApps = slices.Clone(ids) }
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
		combiners:        map[string]*keyCombiner{},
		commits:          map[string]map[string]struct{}{},
		rewatched:        make(chan struct{}),
		changedWake:      make(chan struct{}, 1),
		logger:           logger,
		clock:            o.clock,
		verify:           o.verify,
		summaryObserver:  o.summaryObserver,
		ttl:              o.ttl,
		mergeWindowApp:   o.mergeWindowApp,
		mergeBotApp:      o.mergeBotApp,
		verificationApps: o.verificationApps,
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
// RecordSuite, RecordStatus, CarriesHead, ReadHead, HasRecord, MaxAge, ReadMarks, VerifyRequests,
// MarkVerified, DoneVerifying, RetireVerify, ClearVerifyStop, ReadRequests and DoneReading, and no
// way
// to reach the store behind it. Everything else on Store belongs to the listener's store and would
// panic here: the cache, the summary loop, Ping, Rewatch, StopWatch, EndWatch, WaitForCacheReady
// and the settlement transitions all go through the watcher a writer has not got, so the type a
// caller is given offers none of them rather than a comment telling it which to leave alone. The
// one watch a writer reads through is its process's watch of the verify requests (requests,
// VerifyWatch), which every writer the process binds shares.
type Writer struct {
	store    *Store
	requests *VerifyWatch
}

type writerOpts struct {
	clock            clock.Clock
	verificationApps []string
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

// WithWriterVerificationApps uses the listener's App allow-list for runs recovered from GitHub.
func WithWriterVerificationApps(ids []string) WriterOption {
	apps := slices.Clone(ids)
	return func(o *writerOpts) { o.verificationApps = apps }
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
// The listener alone owns the bucket's copy, TTL, verify, window and bot markings, and summary.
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
		combiners:        map[string]*keyCombiner{},
		rewatched:        make(chan struct{}),
		logger:           logger,
		clock:            o.clock,
		verificationApps: o.verificationApps,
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
// record keeps for its context, and one the record's bounds refuse (write) change nothing. It
// refuses, with an error, a status with no context or in a state other than success, failure and
// error (contracts.TerminalStatusState): contracts.NormalizeStatusObservation maps no other, so a
// caller that sends one has skipped that mapping.
func (w *Writer) RecordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	return w.store.recordStatus(ctx, observation)
}

// writeSource says who writes an observation into a record, which decides the record's Webhook
// mark and its time (WebhookAt): byRead is Dispatch's read of the head (Writer), which leaves the
// mark as it found it, byWebhook is the listener's webhook of a delivery that names the record's
// pull request (Store.Record, Store.RecordSuite), which sets it, and byHeld is the listener's
// webhook of a delivery that names no pull request, written onto each record of its commit
// (Store.RecordHeld), which leaves the mark as a read does: who carries an open head is the
// record's own question, and a held write changes none of it.
type writeSource int

const (
	byRead writeSource = iota
	byWebhook
	byHeld
)

// marked wraps mutate in what source's write does to the record's Webhook mark and its time. A
// webhook sets the mark, and the setting is itself a change worth writing, though it moves neither
// the settlement nor the quiet period: the snapshot (Hash) leaves the mark and its time out, and
// only mutate's own change re-arms the record. A webhook write that changes the record stamps the
// mark's time on the store's clock; one that changes nothing writes nothing, so it moves no time.
// A read leaves the mark as it is, so a record a read made has none and one a webhook wrote keeps
// it, and its time, through every read written into it. A held write leaves it as a read does
// (byHeld). A read written into a marked record with no time, which a listener that predates
// WebhookAt wrote, keeps the record's last event from before the write as the mark's time
// (State.WebhookAt).
func (s *Store) marked(source writeSource, mutate func(*State) bool) func(*State) bool {
	if source == byRead || source == byHeld {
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
	// holds a check run other than marked Dispatch verification, or a suite that holds the head.
	// From CarriesHead it is the effective answer: a record carries the head, unless the records
	// folded together (MergeStates) wait on an end and none is a marked record that itself waits on one.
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

// CarriesHead answers what the bucket's records of one head say (Carriage). An overflowed record
// carries the head because no read repairs it. Otherwise, a webhook must have written the record,
// and the record must hold a CI run other than marked Dispatch verification or a suite that holds
// the head. The listener then settles the head or asks Dispatch to read it. A record with only
// statuses, finished suites, or marked Dispatch verification still needs the reconcile to find CI.
//
// A stopped record (stoppedAt) does not carry its head, whatever it holds. No listener claims it while the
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
		st = st.WithVerificationApps(w.store.verificationApps)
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
	entry, err := w.store.kv().Get(key)
	return w.readHead(key, entry, err)
}

// ReadHeadFromLeader is ReadHead with the record read from the stream's leader within RecordWait,
// as CarriesHead reads every record, where ReadHead's one KV Get may be answered by a copy of the
// bucket up to one write behind the leader (bus.KeyValue.Get). A reader that decides on what a
// write of its own just put, such as Dispatch's stamp of a head from its read (cireconcile's
// takeUpHead), reads it here: a copy may still answer the record as it was before that write, or
// no record, or the record without a stop that has landed since.
func (w *Writer) ReadHeadFromLeader(owner, repo, number, sha string) (HeadRecord, error) {
	key := Key(owner, repo, number, sha)
	read, cancel := w.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	entry, err := w.store.kv().GetFromLeader(read, key)
	return w.readHead(key, entry, err)
}

// readHead is what ReadHead and ReadHeadFromLeader answer of the record of key that their first
// read answered (entry, err): for a stopped record, the stream identity and then the record again
// from the leader, so the stop holds the stream it was read with.
func (w *Writer) readHead(key string, entry nats.KeyValueEntry, err error) (HeadRecord, error) {
	kv := w.store.kv()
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
	st = st.WithVerificationApps(w.store.verificationApps)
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
	current = current.WithVerificationApps(w.store.verificationApps)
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
// which no read mends, or a webhook wrote it and it holds a check other than marked Dispatch
// verification or a suite that holds it. A verification-only record needs the reconcile to find its CI.
func carries(st State) bool {
	if st.Overflowed {
		return true
	}
	if !st.Webhook {
		return false
	}
	for name, check := range st.Checks {
		if check, ok := st.readPrimaryCheck(name, check); ok && !check.Verification {
			return true
		}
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
// loop hears of each once, and the commit index drops the key with it. Every row it stores comes
// through Stored, which indexes the key under its commit.
func newCICopy(s *Store) kvwatch.Copy[cachedRecord] {
	return kvwatch.NewCopy(kvwatch.Rows[cachedRecord]{Decode: s.decodeRecord, Stored: s.storedLocked, Removed: s.removedLocked})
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

// commitKey is the key of one commit in the commit index: its repository, case-folded as GitHub
// reads an owner and a repository name, and the commit as the webhook spells it. GitHub writes a
// commit in lower-case hexadecimal, 40 digits of a SHA-1 repository's or 64 of a SHA-256 one's,
// and the index reads neither length nor alphabet: whatever a delivery carries as its head is
// what a record of that head was keyed by.
func commitKey(owner, repo, sha string) string {
	return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + sha
}

// storedLocked is what the copy records beside it when it stores a row (kvwatch.Rows.Stored): the
// key goes into the commit index under its row's commit. A row with no number is no pull
// request's record, and a held write never makes one (RecordHeld), so it is left out. A key's row
// never moves to another commit, since a record stored under a key other than the one its
// identity builds is not kept (DecodeState). Callers hold s.mu.
func (s *Store) storedLocked(key string, row cachedRecord) {
	if row.Number == "" {
		return
	}
	commit := commitKey(row.Owner, row.Repo, row.SHA)
	keys := s.commits[commit]
	if keys == nil {
		keys = map[string]struct{}{}
		s.commits[commit] = keys
	}
	keys[key] = struct{}{}
}

// forgetCommitLocked takes key out of the commit index, and the commit out of it once no key of
// that commit is left, so the index holds a commit only while the copy holds a record of it.
// Callers hold s.mu.
func (s *Store) forgetCommitLocked(key string, row cachedRecord) {
	commit := commitKey(row.Owner, row.Repo, row.SHA)
	keys := s.commits[commit]
	delete(keys, key)
	if len(keys) == 0 {
		delete(s.commits, commit)
	}
}

// removedLocked is what the copy records beside it when it removes a record for the bucket's sake
// (kvwatch.Rows.Removed): the key leaves the commit index, and it is a change for the summary
// loop. Callers hold s.mu.
func (s *Store) removedLocked(key string, row cachedRecord) {
	s.forgetCommitLocked(key, row)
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
	if row, held := s.cache.Get(key); held {
		s.forgetCommitLocked(key, row)
	}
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
	return st.WithVerificationApps(s.verificationApps), nil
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

// RearmMarkReads gives a settled head a new publication when startup changes whether
// the listener reads a verification App list. An unchanged CI snapshot stays verified.
func (s *Store) RearmMarkReads(ctx context.Context) error {
	if err := s.WaitForCacheReady(ctx); err != nil {
		return err
	}
	readMarks := s.readsVerificationMarks()
	var keys []string
	s.mu.RLock()
	for key, row := range s.cache.All() {
		if row.SettledEmitted && !row.Overflowed && row.verificationRunID != 0 && row.settledReadMarks != readMarks {
			keys = append(keys, key)
		}
	}
	s.mu.RUnlock()
	count := 0
	var failures error
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			failures = errors.Join(failures, err)
			break
		}
		state, changed, err := s.casStateContext(ctx, key, func(st *State) (bool, error) {
			if !st.SettledEmitted || st.Overflowed || st.SettledReadMarks == readMarks || st.storedVerificationRunID() == 0 {
				return false, nil
			}
			rearm(st)
			return true, nil
		})
		if err != nil {
			if !errors.Is(err, nats.ErrKeyNotFound) {
				failures = errors.Join(failures, fmt.Errorf("re-arm %s: %w", key, err))
			}
			continue
		}
		if changed {
			count++
			s.logger.Info("dispatch verification marks read again: head re-armed",
				slog.String("owner", state.Owner), slog.String("repo", state.Repo),
				slog.String("number", state.Number), slog.String("sha", state.SHA),
				slog.Uint64("check_run_id", uint64(state.storedVerificationRunID())))
		}
	}
	s.logger.Info("dispatch verification marks read again", slog.Int("count", count))
	return failures
}

func (s *Store) readsVerificationMarks() bool {
	return len(s.verificationApps) != 0
}

func (st State) storedVerificationRunID() checkRunID {
	const name = checknames.DispatchVerificationCheck
	if check := st.Checks[name]; check.CheckRunID != 0 {
		return check.CheckRunID
	}
	var id checkRunID
	for _, run := range st.ChecksByApp[name] {
		id = max(id, run.CheckRunID)
	}
	return id
}

// Record folds one check observation of a webhook into the per-commit state via CAS, waiting for
// it no longer than ctx allows (update), and sets the record's webhook mark (marked). It answers
// the error alone, which is the shape webhook.CIRecorder takes and all the webhook handler has a
// use for. With verification Apps configured, another App's Dispatch verification run is dropped
// unwritten, with one log per recent run ID. A first verification mark logs
// "dispatch verification run marked" with the head and run ID, as mergeBotRunMarked does.
func (s *Store) Record(ctx context.Context, observation contracts.CIObservation) error {
	if observation.AppID != "" && s.dropForeignVerificationRun(observation) {
		return nil
	}
	var markLog string
	changed, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", func(st *State) bool {
		markLog = ""
		observation := withKnownCheckApp(st, observation)
		if s.dropForeignVerificationRun(observation) {
			return false
		}
		before := st.Checks[observation.CheckName]
		beforeApp := st.ChecksByApp[observation.CheckName][observation.AppID]
		applied := s.marked(byWebhook, func(st *State) bool {
			return s.applyAttributedCheckRun(st, observation)
		})(st)
		after := st.Checks[observation.CheckName]
		if applied && before.CheckRunID != after.CheckRunID {
			switch {
			case after.Verification:
				markLog = "dispatch verification run marked"
			case after.MergeBot:
				markLog = mergeBotRunMarked
			}
		} else if applied && observation.CheckName == checknames.DispatchVerificationCheck {
			afterApp := st.ChecksByApp[observation.CheckName][observation.AppID]
			if afterApp.Verification && afterApp.CheckRunID != beforeApp.CheckRunID {
				markLog = "dispatch verification run marked"
			}
		}
		return applied
	})
	if err == nil && changed && markLog != "" {
		s.logOwnRun(markLog, observation)
	}
	return err
}

const verificationDropLogCapacity = 4096

// Remember recent drops so webhook redeliveries do not repeatedly log them.
// A stream of distinct foreign runs must not grow the listener's memory forever.
func (s *Store) rememberForeignVerification(id uint64) bool {
	s.dropLogMu.Lock()
	defer s.dropLogMu.Unlock()
	if _, seen := s.droppedVerification[id]; seen {
		return false
	}
	if s.droppedVerification == nil {
		s.droppedVerification = make(map[uint64]struct{})
		s.dropLogOrder = make([]uint64, 0, verificationDropLogCapacity)
	}
	if len(s.dropLogOrder) < verificationDropLogCapacity {
		s.dropLogOrder = append(s.dropLogOrder, id)
	} else {
		delete(s.droppedVerification, s.dropLogOrder[s.dropLogNext])
		s.dropLogOrder[s.dropLogNext] = id
		s.dropLogNext = (s.dropLogNext + 1) % verificationDropLogCapacity
	}
	s.droppedVerification[id] = struct{}{}
	return true
}

func (s *Store) logOwnRun(message string, observation contracts.CIObservation) {
	s.logger.Info(message,
		slog.String("owner", observation.Owner),
		slog.String("repo", observation.Repo),
		slog.String("number", observation.Number),
		slog.String("sha", observation.SHA),
		slog.Uint64("check_run_id", observation.CheckRunID))
}

const mergeBotRunMarked = "merge bot run marked"

// RecordHeld folds observation, a CI delivery of a commit that names no pull request
// (contracts.GithubCIUnattributed), into every record the store already holds of that commit,
// under any spelling of the repository and whatever App made the run, and answers the heads of
// the records it changed, in the order it wrote them. GitHub lists only open pull requests on a
// check run, so a run that ends, or is rerun, after its pull request merges names none, and this
// is how it reaches the merged head's record.
//
// It makes no record. A record keyed by no pull request is one the summary loop could never
// settle on a pull request's subject, and it would hold every push and merge-queue commit for the
// bucket's whole age; a commit the store holds no record of is therefore no write and no head,
// and a record the index still names that the bucket no longer holds is never written again
// (pendingMutation.heldOnly). A merged head whose record has expired is answered from the rows
// Dispatch kept at the merge or at the last settlement instead. A record that already holds the
// observation, or whose own rules refuse it as older, is no head either: the write changed
// nothing there.
//
// Each write is the attributed path's own rule, with the record's own owner, repository and
// number in the observation's place: a run through applyCheckRun, a check suite through
// applySuite. It keeps the record's webhook mark as it finds it (byHeld), so who carries an open
// head does not change and only the record's content arrives sooner, and it re-arms the record as
// any other change does, so the summary loop settles each record it changed.
//
// It answers only while the copy can be served (kvwatch.Watcher.Servable), waiting within
// RecordWait for its first read: from the listener's start until that read completes, the commit
// index names no record, and a delivery answered then would be answered as if its commit had none,
// with a 200 that GitHub never redelivers; a copy that has stopped following the bucket for longer
// than its stale bound is refused for the same reason. It answers kvwatch.ErrRefilling instead,
// which the webhook route answers 503 before it publishes anything, and the redelivery sweep asks
// for the delivery again.
//
// A record past its bounds refuses the observation (bus.ErrTooLarge), as it refuses every
// observation it has not seen: that is the record's own outcome, and the write goes on to the
// commit's other records. The refusals are answered once the write is done, beside the heads it
// wrote, as one error that is a bus.ErrTooLarge naming each refusing record: the webhook route
// logs it on the line the webhook-refused alarm counts and goes on with the delivery. Any other
// failed write is the error at once, with the heads changed before it: the webhook route logs
// those and answers the delivery as it answers a failed attributed write, and nothing is
// published.
func (s *Store) RecordHeld(ctx context.Context, observation contracts.CIObservation) ([]contracts.CIHead, error) {
	wait, cancel := s.clock.WithTimeout(ctx, RecordWait)
	_ = s.watcher.WaitReady(wait)
	cancel()
	if err := s.watcher.Servable(); err != nil {
		return nil, err
	}
	heads := s.heldHeads(observation.Owner, observation.Repo, observation.SHA)
	written := make([]contracts.CIHead, 0, len(heads))
	var refused error
	for _, head := range heads {
		held := observation
		held.Owner, held.Repo, held.Number = head.Owner, head.Repo, head.Number
		mutate := func(st *State) bool { return s.applyCheckRun(st, held) }
		if held.CheckName == "" {
			mutate = func(st *State) bool { return s.applySuite(st, held) }
		}
		changed, err := s.updateHeld(ctx, held.Owner, held.Repo, held.Number, held.SHA, s.marked(byHeld, mutate))
		if errors.Is(err, bus.ErrTooLarge) {
			if refused == nil {
				refused = err
			} else {
				refused = fmt.Errorf("%w; %w", refused, err)
			}
			continue
		}
		if err != nil {
			return written, err
		}
		if changed {
			written = append(written, head)
		}
	}
	return written, refused
}

// heldHeads is the head of every record the copy holds of one commit, by the commit index: each
// pull request whose head is that commit, under the repository as its own webhook spelled it. A
// row the bucket's MaxAge has expired is left out, as it is everywhere else the copy is read
// (cached), so a held write never writes a record the bucket no longer holds. The heads are
// ordered by pull request number, then owner and repository, so a delivery's lines and its
// answer read the same way on every listener.
func (s *Store) heldHeads(owner, repo, sha string) []contracts.CIHead {
	s.mu.RLock()
	defer s.mu.RUnlock()
	keys := s.commits[commitKey(owner, repo, sha)]
	heads := make([]contracts.CIHead, 0, len(keys))
	for key := range keys {
		row, held := s.cache.Get(key)
		if !held || s.expired(row) {
			continue
		}
		heads = append(heads, row.CIHead)
	}
	slices.SortFunc(heads, headOrder)
	return heads
}

func headOrder(a, b contracts.CIHead) int {
	return cmp.Or(numberOrder(a.Number, b.Number), strings.Compare(a.Owner, b.Owner), strings.Compare(a.Repo, b.Repo))
}

func numberOrder(a, b string) int {
	an, aErr := strconv.ParseUint(a, 10, 64)
	bn, bErr := strconv.ParseUint(b, 10, 64)
	if aErr == nil && bErr == nil {
		return cmp.Compare(an, bn)
	}
	return strings.Compare(a, b)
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
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", s.marked(byRead, func(st *State) bool {
		changed := false
		for _, observation := range observations {
			if s.applyCheckRun(st, observation) {
				changed = true
			}
		}
		return changed
	}))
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
// A CI change stamps the record's LastEventAt on the store's clock. The record keeps the App that
// posted each run (Check.AppID) and the run's start (Check.StartedAt). An observation that differs
// from the held run only in the App it names or its start is written and moves neither the
// settlement nor the quiet period, as a suite's listing alone does (recordSuite): neither is a new
// fact of the head's CI. A record written before the record kept them holds none, and a writer of
// an earlier release drops them at each write, so a read writes the same run back with them, which
// must take no claim away.
//
// A check of ci-ok's keeps the newest run of its name the record observed completed and started
// before contracts.CIOKEvidenceEnd, beside a later own run (Check.BeforeCIOKEnd,
// foldBeforeCIOKEnd), an older run arriving after a later one included. A change of that run
// changes what the check states settler reads, so it re-arms the record as any other change does;
// an earlier-release writer that drops it leaves no run to take it again from, so it never
// re-arms the record twice for one run.
//
// The same CheckRunID keeps its stored marks. Only a new run takes the store's mark; the
// reconciler can mark Dispatch verification, but only the listener can first mark the window's
// or the bot's check.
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
// A run of the merge bot's own (mergeBotRun, marked Check.MergeBot) that takes the place of no run
// or of an earlier run of the bot's is written and re-arms nothing, a settled record included: the
// snapshot leaves both out, and nothing waits on the run, which passes only after the head's group
// passed. It takes no claim away, starts no verify request, keeps SettledHash and publishes no
// settlement again.
//
// A new completed verification run, a changed conclusion, or an advanced GitHub time re-arms
// a settled record. On an unsettled record, such a change at the same marked run ID advances
// the generation. If the current generation has a claim, the advance waits for its publication:
// the verification request remains valid, and readers take the update at the next settlement.
//
// A change that moves the CI snapshot, such as replacing an unmarked run with a marked one,
// re-arms the record (rearm) and clears SettledHash.
//
// Beside the run of its name, the record keeps the newest run of each other App of that name
// (State.ChecksByApp): a run of another App that is older than the name's own run, which the
// rules above leave out, is kept there where it is the newest of its App's runs of the name, and
// so is the run a newer run of another App takes the place of. Ordinary runs beside the newest
// run move the snapshot and re-arm the record. A marked verification run stays out of the
// snapshot but can wake a reader that uses its App's conclusion. A run whose observation names
// no App is kept there for no App. The configured App or a mark on the held run identifies
// the publisher of the merge window's or merge bot's own check, including for an unconfigured
// writer that rereads an older run from the same App.
func (s *Store) applyCheckRun(st *State, observation contracts.CIObservation) bool {
	observation = withKnownCheckApp(st, observation)
	if s.dropForeignVerificationRun(observation) {
		return false
	}
	return s.applyAttributedCheckRun(st, observation)
}

// withKnownCheckApp fills a null publisher only from an observation of the same run ID.
func withKnownCheckApp(st *State, observation contracts.CIObservation) contracts.CIObservation {
	id := checkRunID(observation.CheckRunID)
	if observation.AppID == "" && id != 0 {
		current := st.Checks[observation.CheckName]
		if current.CheckRunID == id {
			observation.AppID = current.AppID
		} else {
			for app, run := range st.ChecksByApp[observation.CheckName] {
				if run.CheckRunID == id {
					observation.AppID = app
					break
				}
			}
		}
	}
	return observation
}

func (s *Store) applyAttributedCheckRun(st *State, observation contracts.CIObservation) bool {
	name := observation.CheckName
	current := st.Checks[name]
	id := checkRunID(observation.CheckRunID)
	if name == checknames.DispatchVerificationCheck {
		previous := st.ChecksByApp[name][observation.AppID]
		var verification bool
		switch {
		case current.CheckRunID == id:
			verification = current.Verification
		case previous.CheckRunID == id:
			verification = previous.Verification
		default:
			verification = s.verificationRun(observation)
		}
		if verification || current.Verification {
			return s.applyVerificationRun(st, observation, current, previous, verification)
		}
	}
	marked := current.MergeWindow || current.MergeBot
	ownApp := s.ownCheckApp(name)
	if ownApp == "" && marked {
		ownApp = current.AppID
	}
	owned := ownApp != "" && observation.AppID == ownApp ||
		current.CheckRunID == id && marked
	if owned && len(st.ChecksByApp[name]) == 0 &&
		(current.CheckRunID >= id || current.AppID == "" || marked) {
		return s.applyNamedRun(st, observation, false)
	}
	runs := appRunsOf(st, name, ownApp)
	changed := s.applyNamedRun(st, observation, false)
	if !owned {
		run := AppRun{CheckRunID: id, Status: observation.Status, Conclusion: observation.Conclusion, ObservedAt: observation.ObservedAt}
		replace := appRunMayReplace
		if name == checknames.DispatchVerificationCheck {
			run.VerificationUpdatedAt = s.verificationUpdateTime(run, st.ChecksByApp[name][observation.AppID])
			replace = verificationRunMayReplace
		}
		runs = foldAppRun(runs, observation.AppID, run, replace)
	}
	if !keepAppRuns(st, name, runs) {
		return changed
	}
	st.LastEventAt = s.clock.Now().UnixMilli()
	rearm(st)
	st.SettledHash = ""
	return true
}

func (s *Store) applyVerificationRun(st *State, observation contracts.CIObservation, current Check, previous AppRun, marked bool) bool {
	name, app := observation.CheckName, observation.AppID
	id := checkRunID(observation.CheckRunID)
	if len(st.ChecksByApp[name]) == 0 && (current.CheckRunID == 0 || current.AppID == app) {
		if id < current.CheckRunID {
			return false
		}
		return s.applyNamedRun(st, observation, marked)
	}
	runs := appRunsOf(st, name, "")
	changed := false
	if id >= current.CheckRunID {
		changed = s.applyNamedRun(st, observation, marked)
	}
	if named := st.Checks[name]; id != named.CheckRunID && app != named.AppID {
		next := AppRun{CheckRunID: id, Status: observation.Status, Conclusion: observation.Conclusion,
			ObservedAt: observation.ObservedAt, Verification: marked}
		next.VerificationUpdatedAt = s.verificationUpdateTime(next, previous)
		runs = foldAppRun(runs, app, next, verificationRunMayReplace)
	}
	if !keepAppRuns(st, name, runs) {
		return changed
	}
	if next := st.ChecksByApp[name][app]; next != previous && next.CheckRunID != 0 {
		if next.Verification {
			s.wakeForVerificationRun(st, next, previous)
		} else {
			st.LastEventAt = s.clock.Now().UnixMilli()
			rearm(st)
			st.SettledHash = ""
		}
	}
	return true
}

// ownCheckApp is the configured publisher of one of our own checks. A check name alone does not
// identify its publisher.
func (s *Store) ownCheckApp(name string) string {
	switch name {
	case checknames.MergeWindowCheck, checknames.MergeOrderCheck:
		return s.mergeWindowApp
	case checknames.MergeBotCheck:
		return s.mergeBotApp
	default:
		return ""
	}
}

// applyNamedRun folds observation into the run of its name (State.Checks) by applyCheckRun's
// rules, and reports whether that changed st.
func (s *Store) applyNamedRun(st *State, observation contracts.CIObservation, verification bool) bool {
	if st.Checks == nil {
		st.Checks = map[string]Check{}
	}
	key := observation.CheckName
	current, held := st.Checks[key]
	next := Check{
		Name:         observation.CheckName,
		CheckRunID:   checkRunID(observation.CheckRunID),
		URL:          observation.URL,
		Status:       observation.Status,
		Conclusion:   observation.Conclusion,
		ObservedAt:   observation.ObservedAt,
		StartedAt:    observation.StartedAt,
		AppID:        observation.AppID,
		Verification: verification,
	}
	if held && next.CheckRunID == current.CheckRunID {
		next.MergeWindow, next.MergeBot = current.MergeWindow, current.MergeBot
		next.StartedAt = cmp.Or(next.StartedAt, current.StartedAt)
	} else {
		next.MergeWindow, next.MergeBot = s.mergeWindowRun(observation), s.mergeBotRun(observation)
	}
	incoming := next
	if held {
		switch {
		case checkRunIDIsOlder(observation.CheckRunID, uint64(current.CheckRunID)):
			run := next
			if !concludes(run) || concludes(current) || !concludedMayReplace(run, current.Concluded) {
				// The record keeps its own run, but an older run of ci-ok's from before the end
				// may be the one that decides (Check.BeforeCIOKEnd): taking it changes what the
				// check states settler reads, so it re-arms the record as any other change does.
				kept := current
				foldBeforeCIOKEnd(key, &kept, run)
				if kept == current {
					return false
				}
				st.Checks[key] = kept
				st.LastEventAt = s.clock.Now().UnixMilli()
				rearm(st)
				st.SettledHash = ""
				return true
			}
			next = current
			next.Concluded = run.concludedRun()
		case observation.CheckRunID == uint64(current.CheckRunID):
			replace := appRunMayReplace
			if key == checknames.DispatchVerificationCheck {
				replace = verificationRunMayReplace
			}
			if !replace(next.appRun(), current.appRun()) {
				return false
			}
			next.Concluded = current.Concluded
		case current.Verification:
			// Keep this displaced result by App, never as ordinary CI fallback.
		case concludes(current):
			next.Concluded = current.concludedRun()
		default:
			next.Concluded = current.Concluded
		}
		if concludes(next) {
			next.Concluded = ConcludedRun{}
		}
		next.BeforeCIOKEnd = CIOKRun{}
		foldBeforeCIOKEnd(key, &next, current)
		foldBeforeCIOKEnd(key, &next, incoming)
	}
	if key == checknames.DispatchVerificationCheck {
		next.VerificationUpdatedAt = s.verificationUpdateTime(next.appRun(), current.appRun())
	}
	if held {
		if current == next {
			return false
		}
		named := current
		named.AppID, named.StartedAt = next.AppID, next.StartedAt
		if named == next {
			st.Checks[key] = next
			return true
		}
	}
	st.Checks[key] = next
	if next.Verification && (!held || current.Verification || foreignVerificationRun(s.verificationApps, key, current.AppID)) {
		s.wakeForVerificationRun(st, next.appRun(), current.appRun())
		return true
	}
	st.LastEventAt = s.clock.Now().UnixMilli()
	if next.MergeBot && (!held || current.MergeBot) {
		return true
	}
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

// appRunsOf is the newest run of each App of the check name that st keeps, keyed as ChecksByApp
// keys them: the runs of other Apps beside the name's own run, and that run under its App
// (foldAppRun). A record of the earlier form, which keeps no ChecksByApp, answers its own run
// alone. The map belongs to the caller. A configured publisher or its existing mark identifies
// an own check that must not be carried beside the primary run.
func appRunsOf(st *State, name, ownApp string) map[string]AppRun {
	runs := maps.Clone(st.ChecksByApp[name])
	if ownApp != "" {
		delete(runs, ownApp)
	}
	if own, held := st.Checks[name]; held && !own.MergeWindow && !own.MergeBot && own.AppID != ownApp {
		runs = foldAppRun(runs, own.AppID, own.appRun(), appRunRanksAbove(name))
	}
	return runs
}

// foldAppRun is runs, the newest run of each App of one check name, with run, a run of the App
// app, folded in: run is that App's run where runs holds none of that App, or one of a lower id,
// or, at the same id, one that replaces(run, held) lets run take the place of. A run that names no
// App ("") can stand for no App's run, since a base branch's rules name an App by its id, and a
// run with no id is ordered against none of its App's, so neither changes anything: a run that a
// writer of an earlier release left with no App is kept here once an observation names its App.
// So the fold keeps the same runs in any order. runs may be nil; one that is not is changed in
// place.
func foldAppRun(runs map[string]AppRun, app string, run AppRun, replaces func(run, held AppRun) bool) map[string]AppRun {
	if run.CheckRunID == 0 || app == "" {
		return runs
	}
	if held, found := runs[app]; found {
		if run.CheckRunID < held.CheckRunID {
			return runs
		}
		if run.CheckRunID == held.CheckRunID {
			verification := run.Verification || held.Verification
			if !replaces(run, held) {
				run = held
			}
			run.Verification = verification
		}
	}
	if runs == nil {
		runs = map[string]AppRun{}
	}
	runs[app] = run
	return runs
}

// appRunMayReplace reports whether an observation may replace the same run in the record.
func appRunMayReplace(run, held AppRun) bool {
	return observationMayReplace(run.ObservedAt, held.ObservedAt, run.Status, held.Status)
}

func verificationRunMayReplace(run, held AppRun) bool {
	// Dispatch advances the completion time when it corrects a result. At the same instant a
	// passing observation may be a stale replay, not evidence that a recorded failure cleared.
	if run.CheckRunID != 0 && run.CheckRunID == held.CheckRunID &&
		run.Status == "completed" && held.Status == "completed" &&
		verificationMayPass(run.Conclusion) && !verificationMayPass(held.Conclusion) &&
		cievidence.Conclusion(held.Conclusion).Class() != cievidence.ClassNotCompleted {
		at := verificationResultTime(run.ObservedAt)
		if !at.IsZero() && at.Equal(verificationResultTime(held.ObservedAt)) {
			return false
		}
	}
	return appRunMayReplace(run, held) || undatedVerificationBlocksPass(run, held)
}

// The exception applies only to Dispatch verification, even during rollback.
func undatedVerificationBlocksPass(run, held AppRun) bool {
	return run.CheckRunID != 0 && run.CheckRunID == held.CheckRunID &&
		run.Status == "completed" && verificationMayPass(held.Conclusion) && !verificationMayPass(run.Conclusion) &&
		cievidence.Conclusion(run.Conclusion).Class() != cievidence.ClassNotCompleted &&
		verificationResultTime(run.ObservedAt).IsZero()
}

// appRunRanksAbove is whether run ranks above held, two copies of one run (appRunOrder), the rule
// by which records fold in any order (MergeStates).
func appRunRanksAbove(name string) func(AppRun, AppRun) bool {
	verification := name == checknames.DispatchVerificationCheck
	return func(run, held AppRun) bool { return appRunOrder(run, held, verification) > 0 }
}

// keepAppRuns stores runs beside the primary run, excluding its App and any copy of its run ID.
// The ID also identifies duplicates when the record lacks an App. It reports whether the
// secondary runs changed and leaves out empty maps.
func keepAppRuns(st *State, name string, runs map[string]AppRun) bool {
	own := st.Checks[name]
	delete(runs, own.AppID)
	maps.DeleteFunc(runs, func(_ string, run AppRun) bool { return run.CheckRunID == own.CheckRunID })
	if maps.Equal(runs, st.ChecksByApp[name]) {
		return false
	}
	if len(runs) == 0 {
		delete(st.ChecksByApp, name)
		if len(st.ChecksByApp) == 0 {
			st.ChecksByApp = nil
		}
		return true
	}
	if st.ChecksByApp == nil {
		st.ChecksByApp = map[string]map[string]AppRun{}
	}
	st.ChecksByApp[name] = runs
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

// checkStart is when c, a run the record holds, began: its StartedAt, and where the record holds
// none that reads, the time it observed the run, its start for a run in progress and its
// completion for a completed one, never before the start; zero where neither reads.
func checkStart(c Check) time.Time {
	if started, err := time.Parse(time.RFC3339, c.StartedAt); err == nil {
		return started
	}
	observed, _ := time.Parse(time.RFC3339, c.ObservedAt)
	return observed
}

// provesCIOK reports whether c, the record's run of the check named name, is a run of ci-ok's
// that can prove a check: one that began before contracts.CIOKEvidenceEnd (checkStart,
// contracts.CIOKRunProves).
func provesCIOK(name string, c Check) bool {
	return contracts.NamesCIOK(name) && contracts.CIOKRunProves(checkStart(c))
}

// beforeCIOKEndRun is c, the record's run of the check named name (the record's key of it), as a
// run of ci-ok's from before contracts.CIOKEvidenceEnd (Check.BeforeCIOKEnd): a completed run with
// an id that can prove a check (provesCIOK). Any other c is the zero value, none.
func beforeCIOKEndRun(name string, c Check) CIOKRun {
	if c.CheckRunID == 0 || c.Status != "completed" || !provesCIOK(name, c) {
		return CIOKRun{}
	}
	return CIOKRun{ConcludedRun: c.concludedRun(), StartedAt: c.StartedAt}
}

// foldBeforeCIOKEnd takes into own.BeforeCIOKEnd, own being the record's run of the check named
// name, the run of ci-ok's from before the end that c, another copy of that check, holds: itself
// (beforeCIOKEndRun) or its own BeforeCIOKEnd, where it ranks above the one own holds
// (beforeCIOKEndOrder) and is not own's own run. A check whose own run can prove it itself
// (provesCIOK), in progress or completed, or of a name that is not ci-ok's, keeps none: its own
// run decides, as the results route takes the newest run of ci-ok's that began before the end.
func foldBeforeCIOKEnd(name string, own *Check, c Check) {
	if !contracts.NamesCIOK(name) || provesCIOK(name, *own) {
		own.BeforeCIOKEnd = CIOKRun{}
		return
	}
	for _, run := range [2]CIOKRun{c.BeforeCIOKEnd, beforeCIOKEndRun(name, c)} {
		if run.CheckRunID > 0 && run.CheckRunID != own.CheckRunID && beforeCIOKEndOrder(run, own.BeforeCIOKEnd) > 0 {
			own.BeforeCIOKEnd = run
		}
	}
}

// beforeCIOKEndOrder ranks two runs of ci-ok's from before the end, above zero where a ranks higher:
// the higher id, then the later observation of one run, then the rest as written, so the rank is
// the same in any order (MergeStates). The zero value, none, ranks below every run.
func beforeCIOKEndOrder(a, b CIOKRun) int {
	return cmp.Or(
		cmp.Compare(a.CheckRunID, b.CheckRunID),
		observedOrder(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.URL, b.URL),
		strings.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.StartedAt, b.StartedAt))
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

// mergeBotRun reports whether the listener may first mark observation as the merge bot's run: its
// name is checknames.MergeBotCheck and its App matches WithMergeBotApp. The name alone proves
// nothing. A Writer or a listener given no App marks no new run.
func (s *Store) mergeBotRun(observation contracts.CIObservation) bool {
	return s.mergeBotApp != "" && observation.CheckName == checknames.MergeBotCheck && observation.AppID == s.mergeBotApp
}

// mergeWindowRun reports whether a check of either window name came from the configured App.
func (s *Store) mergeWindowRun(observation contracts.CIObservation) bool {
	return s.mergeWindowApp != "" && observation.AppID == s.mergeWindowApp &&
		(observation.CheckName == checknames.MergeWindowCheck || observation.CheckName == checknames.MergeOrderCheck)
}

func (s *Store) verificationRun(observation contracts.CIObservation) bool {
	return observation.CheckName == checknames.DispatchVerificationCheck && slices.Contains(s.verificationApps, observation.AppID)
}

func (s *Store) dropForeignVerificationRun(observation contracts.CIObservation) bool {
	if !foreignVerificationRun(s.verificationApps, observation.CheckName, observation.AppID) {
		return false
	}
	if s.rememberForeignVerification(observation.CheckRunID) {
		s.logOwnRun("dispatch verification run of another app dropped", observation)
	}
	return true
}

func verificationWakes(next, previous AppRun) bool {
	return next.Verification && next.Status == "completed" &&
		classify(Check{Status: next.Status, Conclusion: next.Conclusion}) != catRunning &&
		verificationResultChanged(next, previous)
}

// A time-only change matters because readers order a verification result across records by
// that GitHub time. Equivalent timestamps and older observations are not new results.
func verificationResultChanged(next, previous AppRun) bool {
	return next.CheckRunID != previous.CheckRunID || next.Status != previous.Status ||
		next.Conclusion != previous.Conclusion ||
		(next.ObservedAt != previous.ObservedAt && observedOrder(next.ObservedAt, previous.ObservedAt) > 0)
}

func (s *Store) verificationUpdateTime(next, previous AppRun) int64 {
	// Restoring the setting must not drop ordering data already written for this run.
	alreadyTracked := next.CheckRunID == previous.CheckRunID && previous.VerificationUpdatedAt > 0
	if !next.Verification && (next.Status != "completed" ||
		(len(s.verificationApps) != 0 && !alreadyTracked && !undatedVerificationBlocksPass(next, previous))) {
		return 0
	}
	// An exact replay of an unstamped legacy run must not re-arm its settled CI.
	if !verificationResultChanged(next, previous) {
		return previous.VerificationUpdatedAt
	}
	return max(s.clock.Now().UnixMicro(), previous.VerificationUpdatedAt+1)
}

func (s *Store) wakeForVerificationRun(st *State, next, previous AppRun) {
	if !verificationWakes(next, previous) {
		return
	}
	st.LastEventAt = s.clock.Now().UnixMilli()
	if st.SettledEmitted {
		rearm(st)
	} else if next.CheckRunID == previous.CheckRunID {
		// A reader can already have this run at this generation. Preserve a current claim,
		// then supersede its settlement.
		if st.Claim != nil && st.Claim.Generation == st.Generation {
			st.Claim.VerificationChanged = true
			if !verificationMayPass(previous.Conclusion) && verificationMayPass(next.Conclusion) {
				i := slices.IndexFunc(st.HeldVerificationRuns, func(run AppRun) bool {
					return run.CheckRunID == previous.CheckRunID
				})
				if i < 0 {
					st.HeldVerificationRuns = append(st.HeldVerificationRuns, previous)
				} else {
					st.HeldVerificationRuns[i] = previous
				}
			}
		} else {
			bumpGeneration(st)
		}
	}
}

func (s State) verificationRead(run AppRun) AppRun {
	if verificationMayPass(run.Conclusion) {
		for _, held := range s.HeldVerificationRuns {
			if held.CheckRunID == run.CheckRunID {
				return held
			}
		}
	}
	return run
}

func (s State) verificationCheckRead(check Check) Check {
	run := s.verificationRead(check.appRun())
	check.Status, check.Conclusion = run.Status, run.Conclusion
	check.ObservedAt, check.VerificationUpdatedAt = run.ObservedAt, run.VerificationUpdatedAt
	return check
}

// RecordSuite folds a check_suite observation of a webhook into the per-commit state, waiting for
// it no longer than ctx allows (update), and sets the record's webhook mark (marked). It answers
// the error alone, as Record does.
func (s *Store) RecordSuite(ctx context.Context, observation contracts.CIObservation) error {
	_, err := s.recordSuite(ctx, observation, byWebhook)
	return err
}

// recordSuite is the one body both forms of RecordSuite share, and reports whether the
// observation changed the head's record (applySuite).
func (s *Store) recordSuite(ctx context.Context, observation contracts.CIObservation, source writeSource) (bool, error) {
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", s.marked(source, func(st *State) bool {
		return s.applySuite(st, observation)
	}))
}

// applySuite folds one check suite into st and reports whether that changed it: an observation
// that repeats the stored suite changes nothing. One that differs from the stored suite only in
// whether GitHub listed a pull request on it (NoPullRequest) is written and moves neither the
// settlement nor the quiet period, as a newer commit status in the same state does (recordStatus):
// the snapshot (Hash) leaves that fact out, and a listener of the release before writes the record
// without it, so a Dispatch writing it back after each such write must not re-arm a head that
// listener has claimed or settled.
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
func (s *Store) applySuite(st *State, observation contracts.CIObservation) bool {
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
}

// recordStatus folds one commit status into the head's record and reports whether that changed
// it. The record keeps the newest status of each context by GitHub's created_at (statusMayReplace),
// so an older status than the kept one changes nothing. A new context, or a newer status in
// another state, re-arms a settled head, clears SettledHash and restarts its quiet period, as a
// late check run does, so the head settles again and that settlement names it. A newer status in
// the same state is recorded, its time, link and description replacing the kept ones, and moves
// neither the snapshot (Hash) nor the quiet period, so no settlement follows it. At the record's
// bounds a status gives way and is not recorded (write). A status with no context, or in a state
// the record does not keep (contracts.TerminalStatusState), is refused before anything is read.
func (s *Store) recordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	if observation.Context == "" || !contracts.TerminalStatusState(observation.State) {
		return false, fmt.Errorf("cistore: commit status %q in state %q not recorded: the record keeps a status in success, failure or error alone",
			observation.Context, observation.State)
	}
	name := observation.Context
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, name, s.marked(byRead, func(st *State) bool {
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
	}))
}

// statusMayReplace reports whether a commit status created at incomingAt may replace the kept
// status of its context, created at storedAt: an older one may not. Every status the record keeps
// is terminal, so at an equal time, or with neither time readable, the later one read wins, as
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
	st.HeldVerificationRuns = nil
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
// Each check, each App's newest run of a check's name beside it (State.ChecksByApp), each suite
// and each commit status is the one the records rank highest (checkOrder, appRunOrder,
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
		Checks: map[string]Check{}, Suites: map[string]Suite{}, verificationApps: first.verificationApps}
	byApp := map[string]map[string]AppRun{}
	const verification = checknames.DispatchVerificationCheck
	// Compare versions of the same run in each physical record before comparing records.
	// After expiry a newer run ID from the recreated key still takes precedence.
	type source struct {
		key string
		id  checkRunID
	}
	type recordResult struct {
		order      VerificationUpdate
		conclusion string
	}
	orderOf := func(generation uint64, run AppRun) VerificationUpdate {
		return VerificationUpdate{Generation: generation, ObservedAt: run.ObservedAt, UpdatedAt: run.VerificationUpdatedAt}
	}
	var current map[source]recordResult
	if len(states) > 1 {
		for _, st := range states {
			var key string
			keep := func(run AppRun) {
				if !verificationOrderApplies(run) {
					return
				}
				if current == nil {
					current = make(map[source]recordResult)
				}
				if key == "" {
					key = Key(st.Owner, st.Repo, st.Number, st.SHA)
				}
				ref := source{key, run.CheckRunID}
				run = st.verificationRead(run)
				next := orderOf(st.Generation, run)
				if prior, found := current[ref]; !found || next.CompareInRecord(prior.order, run.Conclusion, prior.conclusion) > 0 {
					current[ref] = recordResult{next, run.Conclusion}
				}
			}
			if check := st.Checks[verification]; !st.ignoresVerificationRun(verification, check.AppID) {
				keep(check.appRun())
			}
			for app, run := range st.ChecksByApp[verification] {
				if !st.ignoresVerificationRun(verification, app) {
					keep(run)
				}
			}
		}
	}
	var dated map[checkRunID]bool
	noteDated := func(run AppRun) {
		if verificationOrderApplies(run) && !verificationResultTime(run.ObservedAt).IsZero() {
			if dated == nil {
				dated = make(map[checkRunID]bool)
			}
			dated[run.CheckRunID] = true
		}
	}
	for _, st := range states {
		var key string
		olderVerification := func(run AppRun) bool {
			if len(current) == 0 || !verificationOrderApplies(run) {
				return false
			}
			if key == "" {
				key = Key(st.Owner, st.Repo, st.Number, st.SHA)
			}
			held, found := current[source{key, run.CheckRunID}]
			return found && orderOf(st.Generation, run).CompareInRecord(held.order, run.Conclusion, held.conclusion) < 0
		}
		for name, check := range st.Checks {
			if name == verification {
				var admitted bool
				check, admitted = st.readPrimaryCheck(name, check)
				if !admitted {
					continue
				}
				check = st.verificationCheckRead(check)
				if olderVerification(check.appRun()) {
					continue
				}
				noteDated(check.appRun())
				if !st.readsConcludedRun(name, check.Concluded) {
					check.Concluded = ConcludedRun{}
				}
			}
			held, ok := merged.Checks[name]
			if !ok || checkOrder(name, check, held) > 0 {
				merged.Checks[name] = check
			}
			if ok && check.CheckRunID == held.CheckRunID && (check.Verification || held.Verification) {
				kept := merged.Checks[name]
				kept.Verification = true
				merged.Checks[name] = kept
			}
			if !check.MergeWindow && !check.MergeBot && check.AppID != "" && check.CheckRunID != 0 {
				byApp[name] = foldAppRun(byApp[name], check.AppID, check.appRun(), appRunRanksAbove(name))
			}
		}
		for name, appRuns := range st.ChecksByApp {
			runs := byApp[name]
			ranksAbove := appRunRanksAbove(name)
			for app, run := range appRuns {
				if name == verification {
					if st.ignoresVerificationRun(name, app) {
						continue
					}
					run = st.verificationRead(run)
					if olderVerification(run) {
						continue
					}
					noteDated(run)
				}
				runs = foldAppRun(runs, app, run, ranksAbove)
			}
			if len(runs) > 0 {
				byApp[name] = runs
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
	// A check of ci-ok's keeps the run from before the end that ranks highest among every copy,
	// each copy's own run and its BeforeCIOKEnd alike (foldBeforeCIOKEnd), so a pull request that
	// holds only a later run at the commit hides no earlier run another holds there, in any order.
	for name, check := range merged.Checks {
		if !contracts.NamesCIOK(name) {
			continue
		}
		check.BeforeCIOKEnd = CIOKRun{}
		for _, st := range states {
			if held, ok := st.Checks[name]; ok {
				foldBeforeCIOKEnd(name, &check, held)
			}
		}
		merged.Checks[name] = check
	}
	// Each App's newest run of a name is the copy of that App's runs of the name that the records
	// rank highest, kept beside the merged check as a record keeps it (keepAppRuns), so a record
	// that holds only another App's newer run of the name hides no run of the App another holds.
	for name, runs := range byApp {
		keepAppRuns(&merged, name, runs)
	}
	if check, ok := merged.Checks[verification]; ok && check.Verification {
		check.Conclusion = (VerificationUpdate{ObservedAt: check.ObservedAt}).ReadConclusion(check.Conclusion, dated[check.CheckRunID])
		merged.Checks[verification] = check
	}
	for app, run := range merged.ChecksByApp[verification] {
		if run.Verification {
			run.Conclusion = (VerificationUpdate{ObservedAt: run.ObservedAt}).ReadConclusion(run.Conclusion, dated[run.CheckRunID])
			merged.ChecksByApp[verification][app] = run
		}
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
func checkOrder(name string, a, b Check) int {
	if order := appRunOrder(a.appRun(), b.appRun(), name == checknames.DispatchVerificationCheck); order != 0 {
		return order
	}
	return cmp.Or(
		strings.Compare(a.URL, b.URL),
		strings.Compare(a.Name, b.Name),
		strings.Compare(a.AppID, b.AppID),
		strings.Compare(a.StartedAt, b.StartedAt))
}

// appRunOrder ranks two copies of one App's run of a check name for MergeStates, above zero where
// a ranks higher, as checkOrder ranks two copies of a check: the higher run id, then the later
// time it was observed at, then the further status, then a conclusion over none, and last the
// rest of the copy as written, so two copies that differ in anything rank the same way in any
// order.
func appRunOrder(a, b AppRun, verification bool) int {
	if id := cmp.Compare(a.CheckRunID, b.CheckRunID); id != 0 {
		return id
	}
	if verification {
		orderedA, orderedB := verificationOrderApplies(a), verificationOrderApplies(b)
		if ranked := boolOrder(orderedA, orderedB); ranked != 0 {
			return ranked
		}
		if orderedA {
			if order := compareVerificationResults(a.ObservedAt, a.VerificationUpdatedAt, a.Conclusion, b.ObservedAt, b.VerificationUpdatedAt, b.Conclusion); order != 0 {
				return order
			}
		}
	}
	if order := observedOrder(a.ObservedAt, b.ObservedAt); order != 0 {
		return order
	}
	return cmp.Or(
		cmp.Compare(progressRank(a.Status), progressRank(b.Status)),
		concludedOrder(a.Conclusion, b.Conclusion),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.Status, b.Status),
		strings.Compare(a.ObservedAt, b.ObservedAt))
}

// verificationOrderApplies leaves ordinary, unfinished unmarked copies in the ordinary CI fold.
// Completed copies join even when a previous release left both times unset.
func verificationOrderApplies(run AppRun) bool {
	return run.Verification || run.Status == "completed"
}

func verificationResultTime(observed string) time.Time {
	at, _ := time.Parse(time.RFC3339, observed)
	return at
}

// A successful run and a no-result run both satisfy the window's review-mode rule.
func verificationMayPass(conclusion string) bool {
	class := cievidence.Conclusion(conclusion).Class()
	return class == cievidence.ClassPass || class == cievidence.ClassNoResult
}

func verificationTimeRank(at time.Time, conclusion string) int {
	if !at.IsZero() {
		return 1
	}
	if verificationMayPass(conclusion) {
		return 0
	}
	return 2
}

// compareVerificationResults is the common order for the same verification run in the record
// fold and in the window. A missing GitHub time cannot prove a success over a dated result,
// and an undated non-pass keeps the check from passing. A recorder's later stamp cannot
// distinguish a correction from a replay at the same GitHub completion time.
func compareVerificationResults(observed string, updated int64, conclusion string, heldObserved string, heldUpdated int64, heldConclusion string) int {
	at, heldAt := verificationResultTime(observed), verificationResultTime(heldObserved)
	if !at.IsZero() && at.Equal(heldAt) {
		if order := boolOrder(verificationTerminalNonPass(conclusion), verificationTerminalNonPass(heldConclusion)); order != 0 {
			return order
		}
	}
	return compareVerificationResultsAt(at, heldAt, observed, updated, conclusion, heldObserved, heldUpdated, heldConclusion)
}

func verificationTerminalNonPass(conclusion string) bool {
	class := cievidence.Conclusion(conclusion).Class()
	return class == cievidence.ClassFail || class == cievidence.ClassCancelled
}

func compareVerificationResultsAt(at, heldAt time.Time, observed string, updated int64, conclusion string, heldObserved string, heldUpdated int64, heldConclusion string) int {
	return cmp.Or(
		cmp.Compare(verificationTimeRank(at, conclusion), verificationTimeRank(heldAt, heldConclusion)),
		at.Compare(heldAt),
		cmp.Compare(updated, heldUpdated),
		boolOrder(!verificationMayPass(conclusion), !verificationMayPass(heldConclusion)),
		strings.Compare(conclusion, heldConclusion),
		strings.Compare(observed, heldObserved))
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
	return s.casStateContext(context.Background(), key, apply)
}

func (s *Store) casStateContext(ctx context.Context, key string, apply func(st *State) (ok bool, err error)) (State, bool, error) {
	kv, epoch := s.watcher.Handle()
	state, revision, ok, err := s.casRecord(ctx, kv, key, kv.Update, func(st *State) (bool, error) {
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
		state = state.WithVerificationApps(s.verificationApps)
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
	state = state.WithVerificationApps(s.verificationApps)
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
// Every other publication clears it. A marked window run or a changed verification result that
// arrived after the authorization read can require a fresh settlement at the same verified hash.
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
			state.SettledReadMarks = s.readsVerificationMarks()
			if state.Claim.Verify || resettles(state.SettledHash, state.Claim.Hash) {
				state.SettledHash = state.Claim.Hash
			} else {
				state.SettledHash = ""
			}
			if state.Claim.VerificationChanged || settlementWakeRunsChanged(*state, published) {
				rearm(state)
			}
		}
		state.Claim = nil
		return true, nil
	})
	return marked, err
}

// settlementWakeRunsChanged reports whether a window run or a waking verification run differs
// between published and current: such a run can land while the previous settlement is being
// published, and needs a settlement of its own.
func settlementWakeRunsChanged(current, published State) bool {
	for name, check := range current.Checks {
		if (!check.MergeWindow && !check.Verification) || current.ignoresVerificationRun(name, check.AppID) {
			continue
		}
		previous := published.Checks[name]
		if (check.MergeWindow && previous != check) || verificationWakes(check.appRun(), previous.appRun()) {
			return true
		}
	}
	for name, check := range published.Checks {
		if check.MergeWindow && current.Checks[name] != check {
			return true
		}
	}
	const verification = checknames.DispatchVerificationCheck
	for app, run := range current.ChecksByApp[verification] {
		if current.ignoresVerificationRun(verification, app) {
			continue
		}
		previous := published.ChecksByApp[verification][app]
		if named := published.Checks[verification]; named.AppID == app {
			previous = named.appRun()
		}
		if verificationWakes(run, previous) {
			return true
		}
	}
	return false
}

// resettles reports whether hash is the verified snapshot retained in State.SettledHash.
// A marked window run or an updated terminal verification run can re-arm a settled record
// without changing that snapshot.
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
	for name, check := range st.Checks {
		if check, ok := st.readPrimaryCheck(name, check); ok && check.CheckRunID > 0 && !check.Verification {
			return true
		}
	}
	return false
}

func terminal(st State) bool {
	if len(st.Checks) == 0 {
		return false
	}
	for name, check := range st.Checks {
		check, admitted := st.readPrimaryCheck(name, check)
		if !admitted || check.Verification {
			continue
		}
		switch classify(check) {
		case catRunning, catQueued:
			return false
		}
	}
	return true
}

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
	"iter"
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
	"unicode/utf8"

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
	// AppID is the id of the GitHub App that posted the run, as the observation carries it
	// (contracts.CIObservation.AppID), and empty where the observation named none. A listener or
	// a Dispatch of an earlier release drops it at its next write of the record.
	AppID string `json:"app_id,omitempty"`
	// SuiteID is the check suite the run is of (contracts.CIObservation.SuiteID), and StartedAt and
	// CompletedAt the run's start and end as GitHub gives them; each is empty where the observation
	// named none, and on every run written before the record kept them. An observation of the same
	// run that names no start keeps the one held. Dispatch's selection tells one suite's attempts and
	// its jobs of one name apart by them, and the start decides whether a run of ci-ok's proves a
	// check (checkStart). Like AppID, they move neither the settlement nor the quiet period
	// (applyCheckRun), and a listener or a Dispatch of an earlier release drops them at its next
	// write of the record, after which the time the record observed a run of ci-ok's stands in for
	// its start.
	SuiteID     string `json:"suite_id,omitempty"`
	StartedAt   string `json:"started_at,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
	// RunAttempt is the attempt of its suite's workflow run the run is placed in by a repair answer
	// of Dispatch's read of the suite's newest-attempt runs (contracts.CIObservation.RunAttempt),
	// and 0 where no such answer placed it. A later write of the run that places it nowhere keeps
	// it. It moves neither the settlement nor the quiet period, and only decides whether a re-run
	// suite is whole (suitesWhole).
	RunAttempt int `json:"run_attempt,omitempty"`
	// MergeWindow says the listener first wrote this run with the merge window's mark
	// (mergeWindowRun, WithMergeWindowApp). The run is named contracts.MergeWindowCheck and its
	// App matches that setting. The snapshot (Hash) leaves a marked run out.
	// Every later write of the same CheckRunID keeps the stored mark, including an unmarked run.
	// A Writer never first marks a run. A window run it discovers after a lost webhook is ordinary
	// and can re-arm the head once. An earlier-release writer drops the mark, after which the same
	// run remains ordinary even when a configured listener writes it again.
	MergeWindow bool `json:"merge_window,omitempty"`
	// MergeBot says the listener first wrote this run with the merge bot's mark (mergeBotRun,
	// WithMergeBotApp): the run is named contracts.MergeBotCheck and its App matches that setting.
	// The run passes on a head only after the head's group passed, so no settlement waits on it:
	// the snapshot (Hash) leaves it out and it re-arms nothing (applyCheckRun). The mark follows
	// its CheckRunID as MergeWindow does, and an earlier-release writer drops it the same way.
	MergeBot bool `json:"merge_bot,omitempty"`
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
	// before it decides a check whatever later run of the name the head holds. A settler that reads
	// no Runs (a Dispatch that has this field and not State.Runs) reads that run here; this build's
	// selection finds it among Runs. The zero value is none. It decides no group, no check_runs
	// entry and no snapshot (Hash). A listener or a Dispatch that has no such field drops it at its
	// next write of the record, which then holds no run that proves a check, so that settler reads
	// the check as having no run: never a pass.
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
	// LatestRuns is the suite's latest_check_runs_count as its newest observation gave it, how many
	// check runs its newest attempt holds, and 0 where none gave one. CompletedAttempt is the newest
	// attempt of the suite the record held when it took that observation completed (newestAttempt),
	// 0 for an observation that is not completed. Both decide only whether the suite is whole
	// (suitesWhole), and the snapshot (Hash) leaves them out.
	LatestRuns       int `json:"latest_runs,omitempty"`
	CompletedAttempt int `json:"completed_attempt,omitempty"`
}

// Status is the newest terminal commit status of one context on a commit (applyStatus). A status
// is an entry of its own kind: a check run of its name is another entry, it never stands for a
// check run nor for the tester or architect check run that carries a verdict, and it takes no
// part in whether the head is ready to settle (SettlementReady). Dispatch's CI reconcile records
// it from GitHub's read of the head (recordStatus), and the listener from a `status` delivery of
// its App's webhook, onto every record of the commit (Store.RecordStatusHeld).
type Status struct {
	// ID is GitHub's decimal id of the status, which orders two statuses created at the same time
	// (statusMayReplace); empty for a status of the reconcile's read, which carries none.
	ID      string `json:"id,omitempty"`
	Context string `json:"context"`
	State   string `json:"state"` // success|failure|error
	// CreatedAt is GitHub's created_at, which orders two statuses of one context.
	CreatedAt   string `json:"created_at"`
	URL         string `json:"url"`
	Description string `json:"description"`
	// ObservedAt is when the record took this status, in Unix milliseconds (as LastEventAt).
	ObservedAt int64 `json:"observed_at"`
}

// maxSuiteAttempts is how many attempts of a suite's workflow run the record keeps, the newest: a
// run older than the oldest kept attempt belongs to no attempt, so Dispatch's selection reads its
// name ambiguous rather than pass. maxSuitePathBytes bounds a suite's workflow file as Dispatch
// bounds a workflow file in a repository's .dispatch/ci-checks.yaml.
const (
	maxSuiteAttempts  = 100
	maxSuitePathBytes = 1000
)

// SuiteFacts is what the record knows of one GitHub Actions check suite (State.SuiteFacts): what a
// workflow_run delivery (Store.RecordSuiteEvent) or a listing of the head's workflow runs
// (Writer.RecordWorkflowRuns) gave of it, or that such a listing did not give it.
type SuiteFacts struct {
	// Path is the suite's workflow file, cut to maxSuitePathBytes on a UTF-8 boundary.
	Path string `json:"path,omitempty"`
	// Event is the event that started the suite's workflow run, which decides whether GitHub
	// counts the suite's runs for the pull request (contracts.CountedWorkflowEvent).
	Event string `json:"event,omitempty"`
	// RunID is the decimal id of the suite's workflow run, which a re-run keeps.
	RunID string `json:"run_id,omitempty"`
	// Attempts are the attempts of the workflow run the record was given, sorted by Number, the
	// newest maxSuiteAttempts kept.
	Attempts []Attempt `json:"attempts,omitempty"`
	// Listed says a listing of the head's workflow runs ran and did not give the suite, so the
	// record holds it with no facts and no settle asks a read for it again; the facts a later
	// write gives take the mark away.
	Listed bool `json:"listed,omitempty"`
}

// Attempt is one attempt of a suite's workflow run: its number (run_attempt) and the first start
// any write gave it (run_started_at), empty until a write gives one.
type Attempt struct {
	Number    int    `json:"number"`
	StartedAt string `json:"started_at,omitempty"`
}

// Known reports whether the record holds the suite's facts: its event, which a write gives only
// with the workflow file, the run id and the attempt of the same delivery or listing
// (applySuiteEvent).
func (f SuiteFacts) Known() bool {
	return f.Event != ""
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
	ChecksByApp map[string]map[string]AppRun `json:"checks_by_app,omitempty"`
	Suites map[string]Suite `json:"suites"`
	// Statuses holds the newest terminal commit status of each context, keyed by context
	// (recordStatus), and is left out of a record that holds none.
	Statuses       map[string]Status `json:"statuses,omitempty"`
	LastEventAt    int64             `json:"last_event_at"`
	Generation     uint64            `json:"generation"`
	EmittedCount   uint64            `json:"emitted_count"`
	SettledEmitted bool              `json:"settled_emitted"`
	Claim          *SettlementClaim  `json:"claim,omitempty"`
	// Runs holds, under each check's key (as Checks is keyed), every other run of that name at the
	// head that a writer saw, of every App and suite, sorted by CheckRunID: Checks holds the run of
	// the highest id, which the listener settles from, and Dispatch's selection reads each run,
	// since one suite's attempts and its jobs of one name are told apart only by their runs. A run
	// in Runs keeps no concluded run (Check.Concluded), and moves neither the settlement nor the
	// quiet period.
	Runs map[string][]Check `json:"runs,omitempty"`
	// RunsWhole says Runs holds every run a writer of the record saw: a record this build creates
	// starts whole (update), a whole listing of the head's check runs makes it whole
	// (Writer.RecordHeadRuns), and every other write leaves it as it found it. A listener or a
	// Dispatch of an earlier release drops Runs and this mark at its next write, so a record it
	// rewrote reads as not whole, and the runs this build writes after it do not make it whole.
	RunsWhole bool `json:"runs_whole,omitempty"`
	// SuiteFacts holds what the record knows of each GitHub Actions check suite, keyed by decimal
	// suite id (SuiteFacts). It moves no quiet period, and an earlier release drops it at its next
	// write. The attempts it holds decide whether a re-run suite is whole (suitesWhole).
	SuiteFacts map[string]SuiteFacts `json:"suite_facts,omitempty"`
	// JobAttempts holds, under each workflow job's id, which is its check run's id and so a
	// checkRunID, the attempt of its suite's workflow run the job ran in, from every workflow_job
	// delivery the listener took while it held this record (Store.NoteJobAttempt). DroppedRuns
	// holds, under each suite's decimal id, the sorted ids of the suite's check runs the webhook
	// route did not record by the verdict rule (Store.NoteDroppedRun). Both decide only whether a
	// suite is whole (suitesWhole): they move neither the snapshot (Hash) nor the quiet period, and
	// an earlier release drops them at its next write, which holds such a suite back until a repair
	// answer places its runs.
	JobAttempts map[checkRunID]int      `json:"job_attempts,omitempty"`
	DroppedRuns map[string][]checkRunID `json:"dropped_runs,omitempty"`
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
	// which is any but a run of the merge window's or the merge bot's own (Check.MergeWindow,
	// Check.MergeBot), ends the stop at once, and so does Dispatch's clear of it
	// (Writer.ClearVerifyStop), which empties all three.
	// A listener of an earlier release drops all three at its next write.
	VerifyStopped string `json:"verify_stopped,omitempty"`
	VerifyStops   int    `json:"verify_stops,omitempty"`
	VerifyRetryAt int64  `json:"verify_retry_at,omitempty"`
	// FormerHead is a known former head of this pull request. Unlike the episode stop, it
	// survives changes to the snapshot and has no deadline. Only a current-head proof clears it.
	FormerHead bool `json:"former_head,omitempty"`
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
		!r.formerHead &&
		!verifyStopped(r, now) &&
		r.ready &&
		now-r.LastEventAt >= debounce.Milliseconds() &&
		!legacyBacklog(r, now, debounce)
}

// UnmarshalJSON maps the retired resettled marker to the durable fact that
// this record emitted at least one settlement.
func (state *State) UnmarshalJSON(data []byte) error {
	_, err := state.decodeJSON(data)
	return err
}

// decodeJSON reports whether the input names a record kind. DecodeState can
// skip its separate marker check for the common record with no kind.
func (state *State) decodeJSON(data []byte) (hasKind bool, err error) {
	type stateAlias State
	*state = State{}
	wire := struct {
		*stateAlias
		Resettled bool            `json:"resettled"`
		Kind      json.RawMessage `json:"kind"`
	}{stateAlias: (*stateAlias)(state)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return false, err
	}
	if (wire.Resettled || state.SettledEmitted) && state.EmittedCount == 0 {
		state.EmittedCount = 1
	}
	return len(wire.Kind) != 0, nil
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
// It leaves out every run of the merge window's own (Check.MergeWindow) and of the
// merge bot's (Check.MergeBot): the snapshot is the CI runs a verify answer verified,
// apart from the runs the window and the bot post about them, so such a run moves
// neither the snapshot nor, through sealRecord, the Generation, and a record with no
// such run hashes as it did before the record marked them.
func (s State) Hash() string {
	snapshot := s.snapshot()
	return hex.EncodeToString(snapshot[:])
}

// snapshot is the fingerprint Hash writes, as its bytes: what the store's copy keeps of the
// record's runs, suites and statuses (cachedRecord). It takes every check run but the merge
// window's and the merge bot's own (Check.MergeWindow, Check.MergeBot; Hash says why). The
// listener and Dispatch both write records and both compute it (sealRecord's generation, a
// claim's hash), so it reads the record alone: the mark the writing store set, never a setting of
// the store that computes it.
func (s State) snapshot() [sha256.Size]byte {
	h := sha256.New()
	checkNames := make([]string, 0, len(s.Checks))
	for name, check := range s.Checks {
		if !check.MergeWindow && !check.MergeBot {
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
	for _, name := range slices.Sorted(maps.Keys(s.ChecksByApp)) {
		runs := s.ChecksByApp[name]
		for _, app := range slices.Sorted(maps.Keys(runs)) {
			run := runs[app]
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

// HoldsEverySuite reports whether the record holds, for each check suite of GitHub Actions
// (contracts.GithubActionsAppID) that a run in Checks or Runs is of, the suite's facts or the
// listed mark (HoldsSuite). An Actions run that names no suite fails it, since no fact of its
// suite can be found: a whole read of the head writes the run again with its suite. Dispatch's
// settler and its CI reconcile both read a head's record by it.
func (s State) HoldsEverySuite() bool {
	for run := range s.eachRun() {
		if run.AppID == contracts.GithubActionsAppID && !s.HoldsSuite(run.SuiteID) {
			return false
		}
	}
	return true
}

// HoldsSuite reports whether the record holds the facts of the suite suiteID or the mark that a
// listing of the head's workflow runs did not give it (SuiteFacts.Listed).
func (s State) HoldsSuite(suiteID string) bool {
	facts, held := s.SuiteFacts[suiteID]
	return held && (facts.Known() || facts.Listed)
}

// eachRun yields every run the record holds: the one of each name in Checks and the others in
// Runs.
func (s State) eachRun() iter.Seq[Check] {
	return func(yield func(Check) bool) {
		for _, check := range s.Checks {
			if !yield(check) {
				return
			}
		}
		for _, runs := range s.Runs {
			for _, run := range runs {
				if !yield(run) {
					return
				}
			}
		}
	}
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
	// mergeWindowApp is the GitHub App whose run named contracts.MergeWindowCheck the listener
	// marks as the merge window's own (WithMergeWindowApp, applyCheckRun).
	// It is empty in every Writer and in a listener configured to mark no run.
	mergeWindowApp string
	// mergeBotApp is the GitHub App whose run named contracts.MergeBotCheck the listener marks as
	// the merge bot's own (WithMergeBotApp, applyCheckRun). It is empty in every Writer and in a
	// listener configured to mark no run.
	mergeBotApp string
	// verdictApp is the configured verdict App, whose runs need no suite (WithVerdictApp,
	// suitesWhole). It is empty in every Writer and in a listener configured with none.
	verdictApp string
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
	// pendingJobs holds one mutex for each commit whose pending job attempts this process has
	// written (pendingLock), so its own writes of one entry do not race each other.
	pendingJobs sync.Map
}

type openOpts struct {
	replicas        int
	ttl             time.Duration
	clock           clock.Clock
	verify          bool
	summaryObserver SummaryObserver
	mergeWindowApp  string
	mergeBotApp     string
	verdictApp      string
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

// WithMergeBotApp names the GitHub App that posts the merge bot's own check run
// (ENVOY_MERGE_BOT_APP_ID): a run named contracts.MergeBotCheck that this App posted is written
// into the head's record marked (Check.MergeBot), unless the record already holds the same run,
// which keeps the mark it holds. Such a run re-arms nothing: it takes no claim away, starts no
// verify request and settles no settled head again (applyCheckRun). Empty, the default, counts no
// run as the merge bot's, so every run re-arms as it always did.
func WithMergeBotApp(id string) Option {
	return func(o *openOpts) { o.mergeBotApp = id }
}

// WithVerdictApp names the configured verdict App (ENVOY_REVIEWER_APP_ID), whose completed suites
// the webhook route and Dispatch's read never record (contracts.VerdictAppsOwnSuite): the
// whole-suite rule skips its runs, so where that App is GitHub Actions a head whose Actions run
// names a suite the record lacks still settles (settlementReady). Empty, the default, skips none.
func WithVerdictApp(id string) Option {
	return func(o *openOpts) { o.verdictApp = id }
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
		commits:         map[string]map[string]struct{}{},
		rewatched:       make(chan struct{}),
		changedWake:     make(chan struct{}, 1),
		logger:          logger,
		clock:           o.clock,
		verify:          o.verify,
		summaryObserver: o.summaryObserver,
		ttl:             o.ttl,
		mergeWindowApp:  o.mergeWindowApp,
		mergeBotApp:     o.mergeBotApp,
		verdictApp:      o.verdictApp,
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
// RecordHeadRuns, RecordWorkflowRuns, RecordSuite, RecordStatus, CarriesHead, ReadHead, HasRecord,
// MaxAge, ReadMarks, VerifyRequests, MarkVerified, DoneVerifying, RetireVerify, ClearVerifyStop,
// ReadRequests and DoneReading, and no way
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
// copies and TTL, verify, the merge-window and merge-bot Apps and the summary observer.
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
// Restoring only a dropped AppID writes the record and reports a change without re-arming the
// head or changing its quiet period.
// The runs land together or none of them does, so a write that fails never leaves the record
// holding some of a head's finished runs without the rest.
func (w *Writer) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	return w.store.recordRuns(ctx, observations)
}

// RecordHeadRuns folds a whole listing of one head's check runs into the head's record in one
// compare-and-swap, each run by the record's own rules as RecordRuns writes it (Checks keeps the
// newest run of each name, Runs the others), and marks the record's runs whole (State.RunsWhole),
// also where the listing holds no run: the listing holds every run GitHub has at the head, so the
// record then holds each one. It reports whether that changed the record, and refuses, with an
// error and before it reads anything, a run of another head than head.
func (w *Writer) RecordHeadRuns(ctx context.Context, head contracts.CIHead, runs []contracts.CIObservation) (bool, error) {
	for _, run := range runs {
		if run.Owner != head.Owner || run.Repo != head.Repo || run.Number != head.Number || run.SHA != head.SHA {
			return false, fmt.Errorf("cistore: a check run of %s/%s#%s@%s in the listing of %s/%s#%s@%s; a listing carries the runs of its head",
				run.Owner, run.Repo, run.Number, run.SHA, head.Owner, head.Repo, head.Number, head.SHA)
		}
	}
	s := w.store
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", s.marked(byRead, func(st *State) bool {
		changed := !st.RunsWhole
		st.RunsWhole = true
		for _, run := range runs {
			if s.applyCheckRun(st, run) {
				changed = true
			}
		}
		return changed
	}))
}

// RecordWorkflowRuns folds a whole listing of one head's workflow runs into the head's record in
// one compare-and-swap: each run's facts of its suite (applySuiteEvent, where an attempt keeps the
// start the record holds), and the listed mark (SuiteFacts.Listed) of each suite the listing did
// not give and whose facts the record lacks, of two kinds: each GitHub Actions suite of the
// record's runs, and each id in suites, the decimal ids of the GitHub Actions suites of the check
// runs the same read writes, which the record may hold no run of yet. It reports whether that
// changed the record, and refuses, with an error and before it reads anything, a run of another
// head than head.
func (w *Writer) RecordWorkflowRuns(ctx context.Context, head contracts.CIHead, runs []contracts.SuiteEventObservation, suites []string) (bool, error) {
	given := make(map[string]struct{}, len(runs))
	for _, run := range runs {
		if run.Owner != head.Owner || run.Repo != head.Repo || run.Number != head.Number || run.SHA != head.SHA {
			return false, fmt.Errorf("cistore: a workflow run of %s/%s#%s@%s in the listing of %s/%s#%s@%s; a listing carries the runs of its head",
				run.Owner, run.Repo, run.Number, run.SHA, head.Owner, head.Repo, head.Number, head.SHA)
		}
		given[run.SuiteID] = struct{}{}
	}
	s := w.store
	return s.update(ctx, head.Owner, head.Repo, head.Number, head.SHA, "", s.marked(byRead, func(st *State) bool {
		changed := false
		for _, run := range runs {
			if applySuiteEvent(st, run) {
				changed = true
			}
		}
		list := func(suite string) {
			if _, listed := given[suite]; listed || suite == "" || st.HoldsSuite(suite) {
				return
			}
			if st.SuiteFacts == nil {
				st.SuiteFacts = map[string]SuiteFacts{}
			}
			facts := st.SuiteFacts[suite]
			facts.Listed = true
			st.SuiteFacts[suite] = facts
			changed = true
		}
		for run := range st.eachRun() {
			if run.AppID == contracts.GithubActionsAppID {
				list(run.SuiteID)
			}
		}
		for _, suite := range suites {
			list(suite)
		}
		return changed
	}))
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

// HoldsEverySuite is State.HoldsEverySuite of the record: true for a head with no record, which
// holds no run.
func (r HeadRecord) HoldsEverySuite() bool {
	return r.state.HoldsEverySuite()
}

// HoldsSuite is State.HoldsSuite of the record: false for a head with no record.
func (r HeadRecord) HoldsSuite(suiteID string) bool {
	return r.state.HoldsSuite(suiteID)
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
	return w.readHead(key, entry, err)
}

// ReadHeadFromLeader reads the leader when the caller depends on a write a replica may not hold.
func (w *Writer) ReadHeadFromLeader(owner, repo, number, sha string) (HeadRecord, error) {
	key := Key(owner, repo, number, sha)
	read, cancel := w.store.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	entry, err := w.store.kv().GetFromLeader(read, key)
	return w.readHead(key, entry, err)
}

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
// loop hears of each once, and the commit index drops the key with it. Every row it stores comes
// through Stored, which indexes the key under its commit.
func newCICopy(s *Store) kvwatch.Copy[cachedRecord] {
	return kvwatch.NewCopy(kvwatch.Rows[cachedRecord]{Decode: func(entry kvwatch.Entry) (cachedRecord, bool, error) { return decodeRecord(entry, s.verdictApp) }, Stored: s.storedLocked, Removed: s.removedLocked})
}

// DecodeState is the state a put record of the bucket leaves, whose row the cache keeps
// (decodeRecord), and whether it leaves one. A retired head record, a commit's pending job attempts
// (pendingJobsKind), and a state stored under a key other than the one its identity builds, are
// not kept: the summary loop addresses a record by the key its identity builds, so a record stored
// under any other key could never be claimed, and it waits out its TTL uncached. It is exported
// for a reader of the bucket's watch in another package, which reads each put as the listener's
// own copy reads it.
func DecodeState(entry kvwatch.Entry) (State, bool, error) {
	var st State
	hasKind, err := st.decodeJSON(entry.Value)
	if hasKind || err != nil {
		// A marker need not have the shape of a commit record.
		// Parse just its kind, with the same duplicate and null handling
		// as the original marker reader.
		var marker struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal(entry.Value, &marker) == nil && (marker.Kind == retiredHeadKind || marker.Kind == pendingJobsKind) {
			return State{}, false, nil
		}
	}
	if err != nil {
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
// use for. A write that first marks a run the merge bot's (mergeBotRun) logs mergeBotRunMarked
// with the head and the run's id, so an operator can see which runs no settlement waits on.
func (s *Store) Record(ctx context.Context, observation contracts.CIObservation) error {
	var markedBot bool
	changed, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", s.marked(byWebhook, func(st *State) bool {
		if !s.mergeBotRun(observation) {
			return s.applyCheckRun(st, observation)
		}
		before, held := st.Checks[observation.CheckName]
		applied := s.applyCheckRun(st, observation)
		after := st.Checks[observation.CheckName]
		markedBot = applied && after.MergeBot && !(held && before.CheckRunID == after.CheckRunID)
		return applied
	}))
	if err == nil && changed && markedBot {
		s.logger.Info(mergeBotRunMarked,
			slog.String("owner", observation.Owner),
			slog.String("repo", observation.Repo),
			slog.String("number", observation.Number),
			slog.String("sha", observation.SHA),
			slog.Uint64("check_run_id", observation.CheckRunID))
	}
	return err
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
	return s.recordHeld(ctx, observation.Owner, observation.Repo, observation.SHA, "", func(head contracts.CIHead) func(*State) bool {
		held := observation
		held.Owner, held.Repo, held.Number = head.Owner, head.Repo, head.Number
		if held.CheckName == "" {
			return func(st *State) bool { return s.applySuite(st, held) }
		}
		return func(st *State) bool { return s.applyCheckRun(st, held) }
	})
}

// RecordStatusHeld folds observation, the commit status of a `status` delivery, which names no
// pull request (contracts.GithubStatusEventObservation), into every record the store already
// holds of its commit, as RecordHeld folds a check run, and answers how many records it changed.
// Each write is the read's own rule (applyStatus): the record keeps the newest terminal status of
// each context, and a new context, or a newer status in another state, re-arms the record. It
// keeps the record's webhook mark as it finds it (byHeld), makes no record, and at the record's
// bounds the status gives way (write), as RecordHeld's write does.
//
// A status in a state the record does not keep (contracts.TerminalStatusState), pending among
// them, changes no record and is no error, nor is one whose delivery lists branches that contain
// the commit, none at it (contracts.StatusObservation.NoBranchHead): no pull request from a branch
// of the repository was at the commit when GitHub made the status, so a record the store holds of
// it is a head a pull request has moved past, which the status would re-arm and settle again. A
// status with no context is refused before anything is read. It answers, waits and fails as
// RecordHeld does.
func (s *Store) RecordStatusHeld(ctx context.Context, observation contracts.StatusObservation) (records int, err error) {
	if observation.Context == "" {
		return 0, fmt.Errorf("cistore: commit status in state %q of %s/%s@%s has no context, which keys a status",
			observation.State, observation.Owner, observation.Repo, observation.SHA)
	}
	if !contracts.TerminalStatusState(observation.State) || observation.NoBranchHead {
		return 0, nil
	}
	heads, err := s.recordHeld(ctx, observation.Owner, observation.Repo, observation.SHA, observation.Context, func(contracts.CIHead) func(*State) bool {
		return func(st *State) bool { return s.applyStatus(st, observation) }
	})
	return len(heads), err
}

// recordHeld writes the mutation write gives for each head into every record the store already
// holds of the commit sha of owner/repo (heldHeads), as RecordHeld says, and answers the heads of
// the records it changed, in the order it wrote them. status is the context of the commit status
// the mutation records, and empty for a check run or a check suite (update).
func (s *Store) recordHeld(ctx context.Context, owner, repo, sha, status string, write func(head contracts.CIHead) func(*State) bool) ([]contracts.CIHead, error) {
	wait, cancel := s.clock.WithTimeout(ctx, RecordWait)
	_ = s.watcher.WaitReady(wait)
	cancel()
	if err := s.watcher.Servable(); err != nil {
		return nil, err
	}
	heads := s.heldHeads(owner, repo, sha)
	written := make([]contracts.CIHead, 0, len(heads))
	var refused error
	for _, head := range heads {
		changed, err := s.updateHeld(ctx, head.Owner, head.Repo, head.Number, sha, status, s.marked(byHeld, write(head)))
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

// applyCheckRun folds one check run into st and reports whether that changed it. Checks holds the
// run of the highest id of each name, and Runs every other run of the name (keepRun): a newer run
// moves the run Checks held into Runs, and an older one is kept there. An observation of the same
// run that may not replace the held one (observationMayReplace, which ranks a finished run over a
// running or queued one) changes nothing, and neither does one st already holds. A run older than
// the one Checks holds of its name (checkRunIDIsOlder) changes nothing in Checks, unless it
// concludes (concludes) while the held run does not and may replace the check's concluded run
// (concludedMayReplace): it is then that concluded run (Check.Concluded). A newer run keeps the
// held run as its concluded run where the held run concludes, and the held run's concluded run
// where it does not; a run that concludes keeps none, since it decides its check alone.
//
// A change of Checks stamps the record's LastEventAt on the store's clock; a change of Runs alone
// is written and moves neither the settlement nor the quiet period, which the listener takes from
// Checks. The record keeps the App that posted each run (Check.AppID), its suite, start and end,
// and the attempt a repair answer placed it in (Check.RunAttempt), which a write that places it
// nowhere keeps. An observation that differs from the held run only in those is written and moves
// neither the settlement nor the quiet period, as a suite's listing alone does (recordSuite):
// none is a new fact of the head's CI. A record written before the record kept them holds none,
// and a writer of an earlier release drops them at each write, so a read writes the same run back
// with them, which must take no claim away.
//
// A check of ci-ok's keeps the newest run of its name the record observed completed and started
// before contracts.CIOKEvidenceEnd, beside a later own run (Check.BeforeCIOKEnd,
// foldBeforeCIOKEnd), an older run arriving after a later one included. A change of that run
// changes what the check states settler reads, so it re-arms the record as any other change does;
// an earlier-release writer that drops it leaves no run to take it again from, so it never
// re-arms the record twice for one run.
//
// A run already held under the same CheckRunID keeps its stored marks (Check.MergeWindow,
// Check.MergeBot). Only a new run takes the store's mark (mergeWindowRun, mergeBotRun), and a
// Writer marks no new run.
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
// A run of the merge bot's own (mergeBotRun, marked Check.MergeBot) that takes the place of no run
// or of an earlier run of the bot's is written and re-arms nothing, a settled record included: the
// snapshot leaves both out, and nothing waits on the run, which passes only after the head's group
// passed. It takes no claim away, starts no verify request, keeps SettledHash and publishes no
// settlement again.
//
// Every other change -- a run that is neither the merge window's nor the merge bot's, and such a
// run in the place of a run of its name that was not (a run of that name from another App, or an
// earlier run that holds no mark), whose snapshot moves -- re-arms the record (rearm), which takes
// a held claim away, and clears SettledHash, whether or not rearm acted.
func (s *Store) applyCheckRun(st *State, observation contracts.CIObservation) (changed bool) {
	if st.Checks == nil {
		st.Checks = map[string]Check{}
	}
	key := observation.CheckName
	current, held := st.Checks[key]
	if observation.AppID == "" {
		if current.CheckRunID == checkRunID(observation.CheckRunID) {
			observation.AppID = current.AppID
		} else {
			for app, run := range st.ChecksByApp[key] {
				if run.CheckRunID == checkRunID(observation.CheckRunID) {
					observation.AppID = app
					break
				}
			}
		}
	}
	defer func() {
		if changed && st.reconcileLegacyApps(key, current) {
			st.LastEventAt = s.clock.Now().UnixMilli()
			rearm(st)
			st.SettledHash = ""
		}
	}()
	next := Check{
		Name:        observation.CheckName,
		CheckRunID:  checkRunID(observation.CheckRunID),
		URL:         observation.URL,
		Status:      observation.Status,
		Conclusion:  observation.Conclusion,
		ObservedAt:  observation.ObservedAt,
		AppID:       observation.AppID,
		SuiteID:     observation.SuiteID,
		StartedAt:   observation.StartedAt,
		CompletedAt: observation.CompletedAt,
		RunAttempt:  observation.RunAttempt,
	}
	if held && next.CheckRunID == current.CheckRunID {
		next.MergeWindow, next.MergeBot = current.MergeWindow, current.MergeBot
		next.StartedAt = cmp.Or(next.StartedAt, current.StartedAt)
		next.RunAttempt = cmp.Or(next.RunAttempt, current.RunAttempt)
	} else {
		next.MergeWindow, next.MergeBot = s.mergeWindowRun(observation), s.mergeBotRun(observation)
	}
	incoming := next
	if held {
		// kept says an older run changed Runs, a change written whatever Checks does.
		kept := false
		switch {
		case checkRunIDIsOlder(observation.CheckRunID, uint64(current.CheckRunID)):
			run := next
			kept = st.keepRun(key, run)
			if !concludes(run) || concludes(current) || !concludedMayReplace(run, current.Concluded) {
				// The record keeps its own run, but an older run of ci-ok's from before the end
				// may be the one that decides (Check.BeforeCIOKEnd): taking it changes what the
				// check states settler reads, so it re-arms the record as any other change does.
				folded := current
				foldBeforeCIOKEnd(key, &folded, run)
				if folded == current {
					return kept
				}
				st.Checks[key] = folded
				st.LastEventAt = s.clock.Now().UnixMilli()
				rearm(st)
				st.SettledHash = ""
				return true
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
			st.keepRun(key, current)
		default:
			next.Concluded = current.Concluded
			st.keepRun(key, current)
		}
		if concludes(next) {
			next.Concluded = ConcludedRun{}
		}
		next.BeforeCIOKEnd = CIOKRun{}
		foldBeforeCIOKEnd(key, &next, current)
		foldBeforeCIOKEnd(key, &next, incoming)
		if current == next {
			return kept
		}
		named := current
		named.AppID, named.SuiteID, named.StartedAt, named.CompletedAt, named.RunAttempt = next.AppID, next.SuiteID, next.StartedAt, next.CompletedAt, next.RunAttempt
		if named == next {
			st.Checks[key] = next
			return true
		}
	}
	st.Checks[key] = next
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

// keepRun keeps run, a run of the check key that Checks does not hold, in st's Runs, in order of
// its id, and reports whether that changed st. A run Runs holds under the same id is replaced only
// as Checks' run of a name is (observationMayReplace), and keeps its stored mark
// (Check.MergeWindow). A run in Runs keeps no concluded run.
func (st *State) keepRun(key string, run Check) bool {
	run.Concluded = ConcludedRun{}
	runs := st.Runs[key]
	i, found := slices.BinarySearchFunc(runs, run.CheckRunID, func(held Check, id checkRunID) int {
		return cmp.Compare(held.CheckRunID, id)
	})
	if found {
		held := runs[i]
		run.MergeWindow = held.MergeWindow
		run.RunAttempt = cmp.Or(run.RunAttempt, held.RunAttempt)
		if run == held || !observationMayReplace(run.ObservedAt, held.ObservedAt, run.Status, held.Status) {
			return false
		}
		runs[i] = run
		return true
	}
	if st.Runs == nil {
		st.Runs = map[string][]Check{}
	}
	st.Runs[key] = slices.Insert(runs, i, run)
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
// name is contracts.MergeBotCheck and its App matches WithMergeBotApp. The name alone proves
// nothing. A Writer or a listener given no App marks no new run.
func (s *Store) mergeBotRun(observation contracts.CIObservation) bool {
	return s.mergeBotApp != "" && observation.CheckName == checknames.MergeBotCheck && observation.AppID == s.mergeBotApp
}

// mergeWindowRun reports whether the listener may first mark observation as the window's run:
// its name is contracts.MergeWindowCheck and its App matches WithMergeWindowApp.
// The name alone proves nothing. A Writer or a listener given no App marks no new run.
func (s *Store) mergeWindowRun(observation contracts.CIObservation) bool {
	return s.mergeWindowApp != "" && observation.CheckName == checknames.MergeWindowCheck && observation.AppID == s.mergeWindowApp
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
//
// A suite keeps the runs its newest attempt holds (Suite.LatestRuns), and a completed one the
// newest attempt the record held as it took it (Suite.CompletedAttempt, newestAttempt), which
// suitesWhole reads. The same observation taken again, at the same updated_at, keeps the larger
// attempt and the count it held where it gives none, and is written with neither the settlement
// nor the quiet period moved, as a change of the listing alone is: it states no new fact of the
// suite, only that the record now knows a later attempt of it.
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
		LatestRuns:    observation.SuiteLatestRuns,
	}
	if awaitsApproval(next) {
		next.Status = approvalWaitStatus
	}
	attemptOfSuite(st, &next)
	if current, ok := st.Suites[observation.SuiteID]; ok {
		if !observationMayReplace(observation.ObservedAt, current.ObservedAt, observation.Status, reportedStatus(current)) {
			return false
		}
		keepSuiteCounts(&next, current)
		if current == next {
			return false
		}
		relisted := current
		relisted.NoPullRequest, relisted.LatestRuns, relisted.CompletedAttempt = next.NoPullRequest, next.LatestRuns, next.CompletedAttempt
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

// RecordSuiteEvent folds what a workflow_run delivery says of its check suite into the head's
// record (applySuiteEvent), waiting for it no longer than ctx allows (update), and sets the
// record's webhook mark (marked). It answers the error alone, as Record does.
func (s *Store) RecordSuiteEvent(ctx context.Context, observation contracts.SuiteEventObservation) error {
	_, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", s.marked(byWebhook, func(st *State) bool {
		return applySuiteEvent(st, observation)
	}))
	return err
}

// applySuiteEvent folds what observation says of its suite into st.SuiteFacts and reports whether
// that changed it. A suite is taken only with its event, and the workflow file (cut to
// maxSuitePathBytes on a UTF-8 boundary), the event and the run id are written where the record
// holds none: GitHub gives one of each for a workflow run. The attempt is added where the record
// lacks it, the newest maxSuiteAttempts kept, and keeps the first start any write gave it, so a
// later action of the attempt or a listing that gives another start changes nothing. Facts take
// the listed mark away. The facts move neither the snapshot nor the quiet period, which the
// listener takes from Checks alone; a new attempt can hold a completed suite back as not whole
// (suitesWhole).
func applySuiteEvent(st *State, observation contracts.SuiteEventObservation) bool {
	if observation.SuiteID == "" || observation.Event == "" {
		return false
	}
	held := st.SuiteFacts[observation.SuiteID]
	next := SuiteFacts{
		Path:     cmp.Or(held.Path, cutPath(observation.Path)),
		Event:    cmp.Or(held.Event, observation.Event),
		RunID:    cmp.Or(held.RunID, observation.RunID),
		Attempts: held.Attempts,
	}
	if observation.Attempt > 0 {
		next.Attempts = withAttempt(held.Attempts, Attempt{Number: observation.Attempt, StartedAt: observation.RunStartedAt})
	}
	if !held.Listed && next.Path == held.Path && next.Event == held.Event && next.RunID == held.RunID && slices.Equal(next.Attempts, held.Attempts) {
		return false
	}
	if st.SuiteFacts == nil {
		st.SuiteFacts = map[string]SuiteFacts{}
	}
	st.SuiteFacts[observation.SuiteID] = next
	return true
}

// withAttempt is attempts, sorted by Number, with attempt in it, and attempts itself where that
// changes nothing: an attempt it lacks is added, the newest maxSuiteAttempts kept, and one it holds
// with no start takes attempt's start. It never changes attempts in place, which a caller compares
// the answer with.
func withAttempt(attempts []Attempt, attempt Attempt) []Attempt {
	i, found := slices.BinarySearchFunc(attempts, attempt.Number, func(held Attempt, number int) int {
		return cmp.Compare(held.Number, number)
	})
	if found {
		if attempts[i].StartedAt != "" || attempt.StartedAt == "" {
			return attempts
		}
		started := slices.Clone(attempts)
		started[i].StartedAt = attempt.StartedAt
		return started
	}
	added := slices.Insert(slices.Clip(attempts), i, attempt)
	return added[max(len(added)-maxSuiteAttempts, 0):]
}

// cutPath is path cut to maxSuitePathBytes, at the start of the rune the bound falls in.
func cutPath(path string) string {
	if len(path) <= maxSuitePathBytes {
		return path
	}
	cut := maxSuitePathBytes
	for cut > 0 && !utf8.RuneStart(path[cut]) {
		cut--
	}
	return path[:cut]
}

// recordStatus folds one commit status of a read into the head's record (applyStatus) and reports
// whether that changed it. At the record's bounds a status gives way and is not recorded (write).
// A status with no context, or in a state the record does not keep
// (contracts.TerminalStatusState), is refused before anything is read.
func (s *Store) recordStatus(ctx context.Context, observation contracts.StatusObservation) (bool, error) {
	if observation.Context == "" || !contracts.TerminalStatusState(observation.State) {
		return false, fmt.Errorf("cistore: commit status %q in state %q not recorded: the record keeps a status in success, failure or error alone",
			observation.Context, observation.State)
	}
	return s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, observation.Context, s.marked(byRead, func(st *State) bool {
		return s.applyStatus(st, observation)
	}))
}

// applyStatus folds one terminal commit status into st and reports whether that changed it. The
// record keeps the newest status of each context (statusMayReplace), so an older status than the
// kept one changes nothing. A new context, or a newer status in another state, re-arms a settled
// head, clears SettledHash and restarts its quiet period, as a late check run does, so the head
// settles again and that settlement names it. A newer status in the same state is recorded, its
// time, id, link and description replacing the kept ones, and moves neither the snapshot (Hash)
// nor the quiet period, so no settlement follows it.
func (s *Store) applyStatus(st *State, observation contracts.StatusObservation) bool {
	name := observation.Context
	next := Status{
		ID:          observation.ID,
		Context:     name,
		State:       observation.State,
		CreatedAt:   observation.CreatedAt,
		URL:         observation.URL,
		Description: observation.Description,
	}
	current, held := st.Statuses[name]
	if held {
		if !statusMayReplace(next, current) {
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
}

// statusMayReplace reports whether the commit status incoming may replace stored, the kept status
// of its context: one GitHub created earlier may not, and of two created at the same time, one of a
// lower id may not (statusIDOrder), as GitHub numbers the statuses it makes
// (cievidence.CompareStatus). Every status the record keeps is terminal, so where neither time nor
// id orders them, the later one read wins, as observationMayReplace orders two observations of one
// rank.
func statusMayReplace(incoming, stored Status) bool {
	if !observationMayReplace(incoming.CreatedAt, stored.CreatedAt, "completed", "completed") {
		return false
	}
	return observedOrder(incoming.CreatedAt, stored.CreatedAt) != 0 || statusIDOrder(incoming.ID, stored.ID) >= 0
}

// statusIDOrder orders two of GitHub's decimal status ids, above zero where a is the higher, and 0
// where either is none: a status of the reconcile's read carries no id.
func statusIDOrder(a, b string) int {
	an, aErr := strconv.ParseUint(a, 10, 64)
	bn, bErr := strconv.ParseUint(b, 10, 64)
	if aErr != nil || bErr != nil {
		return 0
	}
	return cmp.Compare(an, bn)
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
// Each check, suite and commit status is the one the records rank highest (checkOrder,
// suiteOrder, statusOrder). Runs holds every other run of each name any record holds, in Checks or
// in Runs, each run once in the copy checkOrder ranks highest, sorted by id; the facts of each
// suite are every record's together (mergeFacts), as are their job attempts (the greater where two
// differ) and their dropped runs; and the runs are whole only where each record's are, since a
// record that is not whole may lack a run no other record holds. The webhook mark and
// the overflow are any record's, and the last event, the mark's time and the schema the greatest
// any holds. The identity is that of the record whose key sorts first. The rest of a record is
// about settling that one record (its claim, generation, emitted settlements and verify answers)
// and stays out, as do ExpiresAt, LastExpiresAt and MultiKey, which a read sets on what it
// answers. The listener's own rule for a new observation of one record, which takes the later of
// two copies of one run read in an order it knows (observationMayReplace), is apart from this one
// and unchanged.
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
		Checks: map[string]Check{}, Suites: map[string]Suite{}, RunsWhole: true}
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
		for id, facts := range st.SuiteFacts {
			if merged.SuiteFacts == nil {
				merged.SuiteFacts = map[string]SuiteFacts{}
			}
			merged.SuiteFacts[id] = mergeFacts(merged.SuiteFacts[id], facts)
		}
		mergeNotes(&merged, st)
		merged.RunsWhole = merged.RunsWhole && st.RunsWhole
		merged.Webhook = merged.Webhook || st.Webhook
		merged.Overflowed = merged.Overflowed || st.Overflowed
		merged.WebhookAt = max(merged.WebhookAt, st.WebhookAt)
		merged.LastEventAt = max(merged.LastEventAt, st.LastEventAt)
		merged.Schema = max(merged.Schema, st.Schema)
	}
	// others holds, for each name, every run but the one merged.Checks holds, by id.
	var others map[string]map[checkRunID]Check
	other := func(name string, run Check) {
		if run.CheckRunID == merged.Checks[name].CheckRunID {
			return
		}
		run.Concluded = ConcludedRun{}
		if others == nil {
			others = map[string]map[checkRunID]Check{}
		}
		byID := others[name]
		if byID == nil {
			byID = map[checkRunID]Check{}
			others[name] = byID
		}
		if held, ok := byID[run.CheckRunID]; !ok || checkOrder(run, held) > 0 {
			byID[run.CheckRunID] = run
		}
	}
	for _, st := range states {
		for name, check := range st.Checks {
			other(name, check)
		}
		for name, runs := range st.Runs {
			for _, run := range runs {
				other(name, run)
			}
		}
	}
	for name, byID := range others {
		if merged.Runs == nil {
			merged.Runs = make(map[string][]Check, len(others))
		}
		merged.Runs[name] = slices.SortedFunc(maps.Values(byID), func(a, b Check) int {
			return cmp.Compare(a.CheckRunID, b.CheckRunID)
		})
	}
	for _, st := range states {
		for name, appRuns := range st.ChecksByApp {
			for app, run := range appRuns {
				merged.keepLegacyApp(name, app, run)
			}
		}
	}
	for name := range merged.Runs {
		merged.reconcileLegacyApps(name, Check{})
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
	return merged
}

// mergeFacts is the facts of one suite that two records hold, together, the same in either order:
// each of the workflow file, the event and the run id that either holds (the lesser where they
// differ, which GitHub's one value of each for a workflow run never does), each attempt either
// holds (mergeAttempts), and the listed mark where either holds it and neither the facts.
func mergeFacts(a, b SuiteFacts) SuiteFacts {
	merged := SuiteFacts{
		Path:     eitherText(a.Path, b.Path),
		Event:    eitherText(a.Event, b.Event),
		RunID:    eitherText(a.RunID, b.RunID),
		Attempts: mergeAttempts(a.Attempts, b.Attempts),
	}
	merged.Listed = (a.Listed || b.Listed) && !merged.Known()
	return merged
}

// eitherText is the one of a and b that is not empty, the lesser where neither is.
func eitherText(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return min(a, b)
}

// mergeAttempts is the attempts of a and b, each sorted by Number, together, sorted by Number and
// the newest maxSuiteAttempts kept. An attempt both hold keeps the start one of them holds, the
// earlier where they differ (observedOrder, then the lesser text): each record kept the first
// start a write gave it, and the fold cannot tell which write came first.
func mergeAttempts(a, b []Attempt) []Attempt {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	merged := make([]Attempt, 0, len(a)+len(b))
	for len(a) > 0 || len(b) > 0 {
		switch {
		case len(b) == 0 || (len(a) > 0 && a[0].Number < b[0].Number):
			merged, a = append(merged, a[0]), a[1:]
		case len(a) == 0 || b[0].Number < a[0].Number:
			merged, b = append(merged, b[0]), b[1:]
		default:
			attempt := a[0]
			if start := b[0].StartedAt; attempt.StartedAt == "" || (start != "" && cmp.Or(observedOrder(start, attempt.StartedAt), strings.Compare(start, attempt.StartedAt)) < 0) {
				attempt.StartedAt = start
			}
			merged, a, b = append(merged, attempt), a[1:], b[1:]
		}
	}
	return merged[max(len(merged)-maxSuiteAttempts, 0):]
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
		strings.Compare(a.Name, b.Name),
		strings.Compare(a.AppID, b.AppID),
		strings.Compare(a.SuiteID, b.SuiteID),
		strings.Compare(a.StartedAt, b.StartedAt),
		strings.Compare(a.CompletedAt, b.CompletedAt),
		boolOrder(a.MergeWindow, b.MergeWindow),
		cmp.Compare(a.RunAttempt, b.RunAttempt))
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
		boolOrder(a.NoPullRequest, b.NoPullRequest),
		cmp.Compare(a.LatestRuns, b.LatestRuns),
		cmp.Compare(a.CompletedAttempt, b.CompletedAttempt))
}

// statusOrder ranks two records' copies of one context's commit status for MergeStates: the one
// GitHub created later, as statusMayReplace keeps it, then of two created at the same time the one
// of the higher id (statusIDOrder), and where neither orders them, the rest of the copy as written.
func statusOrder(a, b Status) int {
	return cmp.Or(
		observedOrder(a.CreatedAt, b.CreatedAt),
		statusIDOrder(a.ID, b.ID),
		strings.Compare(a.State, b.State),
		strings.Compare(a.CreatedAt, b.CreatedAt),
		strings.Compare(a.ID, b.ID),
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
			st.Schema = recordSchema
		}
		return ok, err
	})
	if err != nil || !ok {
		return state, ok, err
	}
	written := cachedOf(state, revision, s.verdictApp)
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
		current := cachedOf(*state, 0, s.verdictApp)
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
	held := !state.SettledEmitted && !state.FormerHead &&
		state.Generation == generation &&
		state.Claim.sameHolder(claimID, generation, claimedAt) &&
		state.Claim.Hash == hash &&
		settlementReady(state, s.verdictApp) &&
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
		current := cachedOf(*state, 0, s.verdictApp)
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

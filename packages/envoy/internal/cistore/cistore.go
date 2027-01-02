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
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"hash"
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
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
)

const recordBudget = 2 * time.Second
const recordBackoffCap = 50 * time.Millisecond

// RecordWait bounds the write of one Record or RecordSuite: the wait for a write it queues behind and
// its own write, two budgets (update). The wait that leaves a record to other writers after a won
// write (awaitGap) never reaches into the second. A read through nats.go's legacy KV handle takes
// no context and waits up to the JetStream MaxWait (10 s, Open), and a write's create or update is
// sent under the write's context (write), so each KV call is waited for only until this wait, or
// the caller's context, ends (kvCall): a silent bus fails the record then rather than holding it,
// and every caller queued behind it, for the MaxWait. Within that wait a call is still waited for
// past its write's own budget, so a put that a stalled server takes late still counts. Where the late
// answer is that another store wrote the record first, the write has no time left for another try. A
// write that gives up fails only the caller that leads it: the others that it carried go into the next
// write while their own wait lasts.
// A write whose create of a record may have landed then has one more such wait, which its caller's
// end does not cut short, to take in the commit's pending job attempts (takePendingJobs): a message
// delivered again finds the record, creates nothing and takes in none.
//
// It is exported so a test of another package can read this bound, the deadline a record arms on
// the store's clock, rather than copy it.
const RecordWait = 2 * recordBudget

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
	Name          string       `json:"name,omitempty"`
	CheckRunID    checkRunID   `json:"check_run_id,omitempty"`
	URL           string       `json:"url"`
	Status        string       `json:"status"`
	Conclusion    string       `json:"conclusion"`
	ObservedAt    string       `json:"observed_at"`
	AppID         string       `json:"app_id,omitempty"`
	SuiteID       string       `json:"suite_id,omitempty"`
	StartedAt     string       `json:"started_at,omitempty"`
	CompletedAt   string       `json:"completed_at,omitempty"`
	RunAttempt    int          `json:"run_attempt,omitempty"`
	MergeWindow   bool         `json:"merge_window,omitempty"`
	MergeBot      bool         `json:"merge_bot,omitempty"`
	Concluded     ConcludedRun `json:"concluded,omitzero"`
	BeforeCIOKEnd CIOKRun      `json:"before_ci_ok_end,omitzero"`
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
	return check.decodeWire(func(wire any) error { return json.Unmarshal(data, wire) })
}

// UnmarshalJSONFrom is UnmarshalJSON read from the decoder it is handed, which every decode of a
// record goes through (encoding/json is built on encoding/json/v2, which takes this method before
// UnmarshalJSON). A check holds its run's link, so a record at its 384 KiB bound is mostly checks;
// through UnmarshalJSON the decoder scanned each check whole to hand it over as bytes, and the
// method then parsed those bytes again. Here the check is parsed once, from the decoder, under the
// options of the decode it is part of.
func (check *Check) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return check.decodeWire(func(wire any) error { return jsonv2.UnmarshalDecode(dec, wire) })
}

func (check *Check) decodeWire(decode func(wire any) error) error {
	type checkAlias Check
	*check = Check{}
	wire := struct {
		*checkAlias
		ObservedAt *string `json:"observed_at"`
		UpdatedAt  string  `json:"updated_at"`
	}{checkAlias: (*checkAlias)(check)}
	if err := decode(&wire); err != nil {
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
// this release no longer reads and the next write of the record drops. LatestRuns is GitHub's count
// of the suite's newest runs, and countedNoRuns where GitHub counted none: an absent field is a
// count GitHub never gave, and a build that knows no such value keeps it and holds nothing on it.
// TrimmedAttempt and TrimmedThrough mark a suite whose runs an earlier build dropped to keep the
// record within its bound, TrimmedThrough alone once a later attempt of the suite ended: a read
// takes the record for one that lacks runs, and clears the marks.
type Suite struct {
	ID               string     `json:"id"`
	AppID            string     `json:"app_id"`
	Status           string     `json:"status"`
	Conclusion       string     `json:"conclusion"`
	ObservedAt       string     `json:"observed_at"`
	NoPullRequest    bool       `json:"no_pull_request,omitempty"`
	LatestRuns       int        `json:"latest_runs,omitempty"`
	CompletedAttempt int        `json:"completed_attempt,omitempty"`
	TrimmedAttempt   int        `json:"trimmed_attempt,omitempty"`
	TrimmedThrough   checkRunID `json:"trimmed_through,omitempty"`
}

// Status is the newest terminal commit status of one context on a commit (applyStatus). A status
// is an entry of its own kind: a check run of its name is another entry, it never stands for a
// check run nor for the tester or architect check run that carries a verdict. It holds no head
// back, and a failed one ends the wait for a workflow with no job (knownFailure). The listener
// records it from a `status` delivery of its App's webhook, onto every record of the commit
// (Store.RecordStatusHeld).
type Status struct {
	ID          string `json:"id,omitempty"`
	Context     string `json:"context"`
	State       string `json:"state"`
	CreatedAt   string `json:"created_at"`
	URL         string `json:"url"`
	Description string `json:"description"`
	ObservedAt  int64  `json:"observed_at"`
}

const (
	maxSuiteAttempts  = 100
	maxSuitePathBytes = 1000
)

// SuiteFacts is what the record knows of one GitHub Actions check suite (State.SuiteFacts): what a
// workflow_run delivery (Store.RecordSuiteEvent) gave of it, or what a listing of the head's
// workflow runs by a Dispatch of the release before gave of it, or that such a listing did not
// give it.
type SuiteFacts struct {
	Name     string    `json:"name,omitempty"`
	Path     string    `json:"path,omitempty"`
	Event    string    `json:"event,omitempty"`
	RunID    string    `json:"run_id,omitempty"`
	Attempts []Attempt `json:"attempts,omitempty"`
	Listed   bool      `json:"listed,omitempty"`
}

// Attempt is one attempt of a suite's workflow run: its number (run_attempt), the first start any
// write gave it (run_started_at) and the earliest end any write gave it, the updated_at of the run
// once its status was completed. Each is empty until a write gives one.
type Attempt struct {
	Number    int    `json:"number"`
	StartedAt string `json:"started_at,omitempty"`
	EndedAt   string `json:"ended_at,omitempty"`
}

// Known reports whether the record holds the suite's facts: its event, which a write gives only
// with the workflow file, the run id and the attempt of the same delivery or listing
// (applySuiteEvent).
func (f SuiteFacts) Known() bool {
	return f.Event != ""
}

// SettlementClaim is the durable right to publish one settlement snapshot.
// Claims prevent replicas from publishing the same episode concurrently.
// ClaimedAt is when the claim was written, which with Generation names its holder. Verify marks a
// claim that a listener of an earlier release holds while it waits for an answer: it keeps the
// longer life that release gives it (claimWindow), so a replica of this release does not take the
// head from a replica of that one during a roll. No program of this release sets it.
type SettlementClaim struct {
	Hash       string `json:"hash"`
	Generation uint64 `json:"generation"`
	ClaimedAt  int64  `json:"claimed_at"`
	Verify     bool   `json:"verify,omitempty"`
}

func (c *SettlementClaim) sameHolder(generation uint64, claimedAt int64) bool {
	return c != nil && c.Generation == generation && c.ClaimedAt == claimedAt
}

const verifyClaimWindow = 4 * time.Minute

func claimWindow(claim *SettlementClaim, debounce time.Duration) time.Duration {
	window := 2 * debounce
	if claim.Verify {
		window = max(window, verifyClaimWindow)
	}
	return window
}

// State is the aggregated set of checks, suites and commit statuses for one (owner, repo, PR
// number, head SHA). RepositoryID and RepositoryNodeID are GitHub's ids of the repository, as the
// newest webhook delivery that changed the record named them (identified), empty until one does.
type State struct {
	Owner            string                       `json:"owner"`
	Repo             string                       `json:"repo"`
	Number           string                       `json:"number"`
	SHA              string                       `json:"sha"`
	RepositoryID     string                       `json:"repository_id,omitempty"`
	RepositoryNodeID string                       `json:"repository_node_id,omitempty"`
	Checks           map[string]Check             `json:"checks"`
	ChecksByApp      map[string]map[string]AppRun `json:"checks_by_app,omitempty"`
	Suites           map[string]Suite             `json:"suites"`
	Statuses         map[string]Status            `json:"statuses,omitempty"`
	LastEventAt      int64                        `json:"last_event_at"`
	Generation       uint64                       `json:"generation"`
	EmittedCount     uint64                       `json:"emitted_count"`
	SettledEmitted   bool                         `json:"settled_emitted"`
	Claim            *SettlementClaim             `json:"claim,omitempty"`
	Runs             map[string][]Check           `json:"runs,omitempty"`
	RunsWhole        bool                         `json:"runs_whole,omitempty"`
	SuiteFacts       map[string]SuiteFacts        `json:"suite_facts,omitempty"`
	JobAttempts      map[checkRunID]int           `json:"job_attempts,omitempty"`
	DroppedRuns      map[string][]checkRunID      `json:"dropped_runs,omitempty"`
	Overflowed       bool                         `json:"overflowed,omitempty"`
	Webhook          bool                         `json:"webhook,omitempty"`
	WebhookAt        int64                        `json:"webhook_at,omitempty"`
	Schema           int                          `json:"schema,omitempty"`
	VerifiedRev      uint64                       `json:"verified_rev,omitempty"`
	VerifiedStream   int64                        `json:"verified_stream,omitempty"`
	VerifyStopped    string                       `json:"verify_stopped,omitempty"`
	VerifyRetryAt    int64                        `json:"verify_retry_at,omitempty"`
	SettledHash      string                       `json:"settled_hash,omitempty"`
	SettledRunsHash  string                       `json:"settled_runs_hash,omitempty"`
	RefusedHash      string                       `json:"refused_hash,omitempty"`
	ExpiresAt        time.Time                    `json:"-"`
	LastExpiresAt    time.Time                    `json:"-"`
	HeadRecords      []State                      `json:"-"`
	runsMissing      bool
}

const recordSchema = 1

func encodeRecord(st *State) ([]byte, error) {
	buf, _, err := st.encode()
	return buf, err
}

const handoverGrace = 5 * time.Minute

func legacyBacklog(r cachedRecord, now int64, debounce time.Duration) bool {
	return r.Schema == 0 && now-r.LastEventAt >= (debounce+handoverGrace).Milliseconds()
}

func verifyStopped(r cachedRecord, now int64) bool {
	return r.stopped && (r.VerifyRetryAt == 0 || now < r.VerifyRetryAt)
}

func stoppedAt(st State, now int64) bool {
	return st.VerifyStopped != "" && st.Claim == nil && !st.SettledEmitted &&
		(st.VerifyRetryAt == 0 || now < st.VerifyRetryAt)
}

func due(r cachedRecord, now int64, debounce time.Duration) bool {
	return !r.SettledEmitted &&
		!verifyStopped(r, now) &&
		r.ready &&
		now-r.LastEventAt >= debounce.Milliseconds() &&
		!legacyBacklog(r, now, debounce)
}

// UnmarshalJSON maps the retired resettled marker to the durable fact that
// this record emitted at least one settlement. It restores a packed run list (MarshalJSON), and
// reads the runs as not whole where the list cannot be read or an earlier build dropped the runs of
// a suite (Suite.TrimmedThrough), until a listing of the head brings them.
func (state *State) UnmarshalJSON(data []byte) error {
	_, err := state.decodeJSON(data)
	return err
}

// UnmarshalJSONFrom is UnmarshalJSON read from the decoder it is handed, as Check's is: a
// json.Unmarshal of a whole record into a State no longer scans the record once to hand it over as
// bytes before parsing it.
func (state *State) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	_, err := state.decodeWire(func(wire any) error { return jsonv2.UnmarshalDecode(dec, wire) })
	return err
}

func (state *State) decodeJSON(data []byte) (bool, error) {
	return state.decodeWire(func(wire any) error { return json.Unmarshal(data, wire) })
}

func (state *State) decodeWire(decode func(wire any) error) (bool, error) {
	type stateAlias State
	*state = State{}
	wire := struct {
		*stateAlias
		Resettled bool            `json:"resettled"`
		Kind      json.RawMessage `json:"kind"`
		Packed    *packedRuns     `json:"packed_runs"`
	}{stateAlias: (*stateAlias)(state)}
	if err := decode(&wire); err != nil {
		return false, err
	}
	state.settledCount(wire.Resettled)
	state.restoreRuns(wire.Packed)
	return len(wire.Kind) != 0, nil
}

// settledCount is decodeWire's rule for a decoded state: a record that emitted a settlement, by the
// retired resettled marker (resettled) or by SettledEmitted, emitted at least one.
func (state *State) settledCount(resettled bool) {
	if (resettled || state.SettledEmitted) && state.EmittedCount == 0 {
		state.EmittedCount = 1
	}
}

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
// merge bot's (Check.MergeBot), and one of theirs in State.Runs that has no such mark yet
// (hiddenMergeRun), so that gaining the mark moves nothing: the snapshot is the CI that the window and
// the bot judge, apart from the runs they post about it, so such a run moves
// neither the snapshot nor, through sealRecord, the Generation, and a record with no
// such run hashes as it did before the record marked them.
func (s State) Hash() string {
	snapshot := s.snapshot()
	return hex.EncodeToString(snapshot[:])
}

func (s State) snapshot() [sha256.Size]byte {
	return s.snapshotOf(projectRuns(s))
}

func (s State) snapshotOf(view runView) [sha256.Size]byte {
	h := sha256.New()
	s.hashNames(h, view.supersededActions)
	hashCurrentRuns(h, s, view.runs)
	var snapshot [sha256.Size]byte
	h.Sum(snapshot[:0])
	return snapshot
}

// VerifiedSettlementStands reports whether the record is as its last verified settlement left it. SettledHash is the
// hash of its check names, the one form a build that knows no run-level hash checks; SettledRunsHash is the record's
// Hash, kept where the two differ. A settlement of such an earlier build stands until a change to the record clears it.
func (s State) VerifiedSettlementStands() bool {
	switch {
	case s.SettledHash == "":
		return false
	case s.SettledRunsHash != "":
		return s.SettledRunsHash == s.Hash()
	}
	return s.SettledHash == s.Hash() || s.SettledHash == s.namesHash()
}

func (s State) namesHash() string {
	h := sha256.New()
	s.hashNames(h, nil)
	return hex.EncodeToString(h.Sum(nil))
}

func (s *State) verifiedAt(hash string) {
	s.SettledHash, s.SettledRunsHash = s.namesHash(), ""
	if s.SettledHash != hash {
		s.SettledRunsHash = hash
	}
}

func (s *State) unverify() {
	s.SettledHash, s.SettledRunsHash = "", ""
}

func (s State) resettles(hash string) bool {
	return s.SettledHash != "" && cmp.Or(s.SettledRunsHash, s.SettledHash) == hash
}

func (s State) hashNames(h hash.Hash, superseded map[checkRunID]bool) {
	checkNames := make([]string, 0, len(s.Checks))
	for name, check := range s.Checks {
		if !check.MergeWindow && !check.MergeBot && !superseded[check.CheckRunID] {
			checkNames = append(checkNames, name)
		}
	}
	sort.Strings(checkNames)
	for _, name := range checkNames {
		check := s.Checks[name]
		h.Write([]byte("check\x00" + name + "\x00" + strconv.FormatUint(uint64(check.CheckRunID), 10) + "\x00" + check.Status + "\x00" + check.Conclusion + "\x01"))
		if check.Concluded != (ConcludedRun{}) && !superseded[check.Concluded.CheckRunID] {
			h.Write([]byte("concluded\x00" + name + "\x00" + strconv.FormatUint(uint64(check.Concluded.CheckRunID), 10) + "\x00" + check.Concluded.Conclusion + "\x01"))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.ChecksByApp)) {
		runs := s.ChecksByApp[name]
		for _, app := range slices.Sorted(maps.Keys(runs)) {
			run := runs[app]
			if app == contracts.GithubActionsAppID && superseded[run.CheckRunID] {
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
}

func (s State) head() contracts.CIHead {
	return contracts.CIHead{Owner: s.Owner, Repo: s.Repo, Number: s.Number, SHA: s.SHA}
}

// HoldsEverySuite reports whether the record holds, for each check suite of GitHub Actions
// (contracts.GithubActionsAppID) that a run in Checks or Runs is of, the suite's facts or the
// listed mark (HoldsSuite). An Actions run that names no suite fails it, since no fact of its
// suite can be found.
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

func (s State) eachRun() iter.Seq[Check] {
	return func(yield func(Check) bool) {
		for name, check := range s.Checks {
			check.Name = cmp.Or(check.Name, name)
			if !yield(check) {
				return
			}
		}
		for name, runs := range s.Runs {
			for _, run := range runs {
				run.Name = cmp.Or(run.Name, name)
				if !yield(run) {
					return
				}
			}
		}
	}
}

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
	mu      sync.RWMutex
	cache   kvwatch.Copy[cachedRecord]
	watcher *kvwatch.Watcher
	commits map[string]map[string]struct{}

	kv func() bus.KeyValue

	feedAttached bool
	changed      map[string]struct{}
	cacheReset   bool
	changedWake  chan struct{}

	rewatchMu sync.Mutex
	rewatched chan struct{}

	combineMu sync.Mutex
	combiners map[string]*keyCombiner
	gaps      map[string]chan struct{}

	logger *logging.Logger

	clock          clock.Clock
	mergeWindowApp string
	mergeBotApp    string
	verdictApp     string
	maxAge         atomic.Int64
	pendingJobs    sync.Map
	written        writtenRecords
	direct         directReads

	testHooks storeTestHooks
}

type openOpts struct {
	replicas       int
	ttl            time.Duration
	clock          clock.Clock
	mergeWindowApp string
	mergeBotApp    string
	verdictApp     string

	testHooks storeTestHooks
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

// WithMergeWindowApp names the GitHub App that posts the merge window's own check run
// (ENVOY_MERGE_WINDOW_APP_ID): a run named contracts.MergeWindowCheck that this App posted is
// written into the head's record marked (Check.MergeWindow), unless the record already holds the
// same run as the name's own, which keeps the mark it holds, and it takes no claim away
// (applyCheckRun). A run the record keeps beside the name's own (State.Runs) takes the mark from
// any copy that carries it. The store files neither this App's runs of the name nor a marked run
// among the other Apps' runs (State.ChecksByApp), and takes this App's out where it finds them,
// such as one a Dispatch of an earlier release filed there. Empty, the default, counts no run as
// the merge window's, so every run re-arms as it always did, and keeps a run out of the other Apps'
// runs by its mark alone.
func WithMergeWindowApp(id string) Option {
	return func(o *openOpts) { o.mergeWindowApp = id }
}

// WithMergeBotApp names the GitHub App that posts the merge bot's own check run
// (ENVOY_MERGE_BOT_APP_ID): a run named contracts.MergeBotCheck that this App posted is written
// into the head's record marked (Check.MergeBot), unless the record already holds the same run as
// the name's own, which keeps the mark it holds; a run the record keeps beside the name's own takes
// the mark from any copy that carries it, as WithMergeWindowApp's does. Such a run re-arms
// nothing: it takes no claim away and settles no settled head again (applyCheckRun). Empty, the
// default, counts no run as the merge bot's, so every run re-arms as it always did.
func WithMergeBotApp(id string) Option {
	return func(o *openOpts) { o.mergeBotApp = id }
}

// WithVerdictApp names the configured verdict App (ENVOY_REVIEWER_APP_ID), whose completed suites
// the webhook route never records (contracts.VerdictAppsOwnSuite): the
// whole-suite rule skips its runs, so where that App is GitHub Actions a head whose Actions run
// names a suite the record lacks still settles (membershipGaps). Empty, the default, skips none.
func WithVerdictApp(id string) Option {
	return func(o *openOpts) { o.verdictApp = id }
}

// Open connects the CI-state KV bucket and starts the WatchAll cache. The bucket is one a
// listener copies, which bus.EnsureKeyValue opens and never creates: a missing one answers
// bus.ErrBucketMissing. Mirrors store.Open:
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
		direct:         directReads{slots: make(chan struct{}, directReadsAtOnce), unasked: map[directQuestion]*directAsk{}},
		combiners:      map[string]*keyCombiner{},
		gaps:           map[string]chan struct{}{},
		commits:        map[string]map[string]struct{}{},
		rewatched:      make(chan struct{}),
		changedWake:    make(chan struct{}, 1),
		logger:         logger,
		clock:          o.clock,
		testHooks:      o.testHooks,
		mergeWindowApp: o.mergeWindowApp,
		mergeBotApp:    o.mergeBotApp,
		verdictApp:     o.verdictApp,
	}
	s.cache = newCICopy(s)
	s.watcher = kvwatch.New("cistore", kv, ciCache{s}, kvwatch.WithLogger(logger.Slog()))
	s.kv = func() bus.KeyValue { return s.watcher.KV() }
	s.watcher.Start()
	return s, nil
}

type writeSource int

const (
	byWebhook writeSource = iota
	byHeld
)

func identified(repository contracts.RepositoryIDs, mutate func(*State) bool) func(*State) bool {
	return func(st *State) bool {
		if !mutate(st) {
			return false
		}
		if repository.ID != "" {
			st.RepositoryID = repository.ID
		}
		if repository.NodeID != "" {
			st.RepositoryNodeID = repository.NodeID
		}
		return true
	}
}

func (s *Store) marked(source writeSource, mutate func(*State) bool) func(*State) bool {
	if source == byHeld {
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

type ciCache struct{ s *Store }

// BeginRead starts a read of the CI bucket (kvwatch.Copy.BeginRead). Every record stays.
func (c ciCache) BeginRead(read kvwatch.Read) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cache.BeginRead(read)
	if read.Recreated && s.feedAttached {
		s.cacheReset = true
		s.changed = nil
		s.wakeSummary()
	}
}

// Apply takes one record the read delivered (kvwatch.Copy.Delivered), and logs a value it could not
// decode, which evicted the record. A record that moves the copy on and that the copy keeps is a
// change for the summary loop (markStoredLocked); a removal reports itself (removedLocked). The copy
// keeps no entry of a request (isRequestKey): a read request (readKey), which the summary loop
// writes, or a verify request, which only a listener of an earlier release writes.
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

const verifyKeyPrefix = "verify"

func streamIdentity(ctx context.Context, kv bus.KeyValue) (int64, error) {
	state, err := kv.ReadStreamState(ctx)
	eventline.APIError("streamIdentity", "STREAM.INFO", err)
	if err != nil {
		return 0, err
	}
	return state.Created.UnixNano(), nil
}

func newCICopy(s *Store) kvwatch.Copy[cachedRecord] {
	return kvwatch.NewCopy(kvwatch.Rows[cachedRecord]{Decode: s.decodeRecord, DecodesEntryAlone: true, Stored: s.storedLocked, Removed: s.removedLocked})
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

func commitKey(owner, repo, sha string) string {
	return strings.ToLower(owner) + "/" + strings.ToLower(repo) + "@" + sha
}

func (s *Store) storedLocked(key string, row, _ cachedRecord, _ bool) {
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

func (s *Store) forgetCommitLocked(key string, row cachedRecord) {
	commit := commitKey(row.Owner, row.Repo, row.SHA)
	keys := s.commits[commit]
	delete(keys, key)
	if len(keys) == 0 {
		delete(s.commits, commit)
	}
}

func (s *Store) removedLocked(key string, row cachedRecord) {
	s.forgetCommitLocked(key, row)
	s.markChangedLocked(key)
}

func (s *Store) movedLocked(epoch uint64, key string, revision uint64) bool {
	if _, cached := s.cache.Get(key); !cached {
		return true
	}
	return revision > s.cache.FenceFor(epoch, key)
}

func (s *Store) markStoredLocked(key string, moved bool) {
	if !moved {
		return
	}
	if _, kept := s.cache.Get(key); kept {
		s.markChangedLocked(key)
	}
}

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

func (s *Store) wakeSummary() {
	select {
	case s.changedWake <- struct{}{}:
	default:
	}
}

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

func (s *Store) detachSummary() {
	s.mu.Lock()
	s.feedAttached = false
	s.changed = nil
	s.cacheReset = false
	s.mu.Unlock()
}

func (s *Store) takeChanges() (keys map[string]struct{}, reset bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys, s.changed = s.changed, nil
	reset, s.cacheReset = s.cacheReset, false
	return keys, reset
}

const maxAgeNone = -1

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

func (s *Store) expired(r cachedRecord) bool {
	return r.stored != 0 && pastMaxAge(time.UnixMilli(r.stored), time.Duration(s.maxAge.Load())*time.Millisecond, s.clock.Now())
}

func (s *Store) dropExpiredLocked(key string) {
	if row, held := s.cache.Get(key); held {
		s.forgetCommitLocked(key, row)
	}
	s.cache.Forget(key)
	s.markChangedLocked(key)
}

func (s *Store) learnMaxAge() error {
	status, err := s.kv().Status()
	eventline.APIError("Store.learnMaxAge", "STREAM.INFO", err)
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

func (s *Store) storedAt(key string, revision uint64) (State, error) {
	ctx, cancel := s.clock.WithTimeout(context.Background(), RecordWait)
	defer cancel()
	kv := s.kv()
	entry, err := kv.GetRevisionFromLeader(ctx, key, revision)
	if errors.Is(err, nats.ErrKeyNotFound) {
		newest, listed := kv.GetListedFromLeader(ctx, key)
		if listed == nil && newest.Revision() == revision {
			entry, err = newest, nil
		} else if listed != nil && !errors.Is(listed, nats.ErrKeyNotFound) {
			err = listed
		}
	}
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

// ReadErr is the cache watcher's report of its reads that have not completed, as
// kvwatch.Watcher.ReadErr counts them, or nil.
func (s *Store) ReadErr() error {
	return s.watcher.ReadErr()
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

func (s *Store) CacheServable() bool {
	return s.watcher.Servable() == nil
}

// Decision is what the record's rules decided about an observation of a check, suite facts,
// commit status or head note. An empty decision contributes nothing.
type Decision string

const (
	// DecisionNew is an observation of a check run, suite, suite facts or status the record did not hold.
	DecisionNew Decision = "new"
	// DecisionTransition is changed suite facts, a status or head note, or a held check run or suite
	// whose state the record took as new: a newer run of the check's name, an older run the record
	// keeps beside the check's own (State.Runs), as its concluded run (Check.Concluded), as ci-ok's
	// run from before contracts.CIOKEvidenceEnd (Check.BeforeCIOKEnd), as its App's newest run of the
	// name (State.ChecksByApp), or a later state of the same run or suite.
	DecisionTransition Decision = "transition"
	// DecisionRepeat is an observation the record holds already, or holds a newer one of: a
	// redelivery, a duplicate or a late copy. It changes no state of the head; one that changes only
	// a held run's App, suite, start, end or attempt, or a held suite's NoPullRequest, LatestRuns or
	// CompletedAttempt, is written and is a repeat too, as is one whose run in State.Runs loses only
	// its BeforeCIOKEnd or gains only the link it lacked, an older copy that gives the check's own
	// run only its link, and a copy that moves only the link or the time of its concluded run.
	DecisionRepeat Decision = "repeat"
)

// Record folds one check observation of a webhook into the per-commit state via CAS, waiting for it
// no longer than ctx allows (update), but for the pending job attempts of a record that it may have
// created (RecordWait), and sets the record's webhook mark (marked). It answers what the record's
// rules decided (applyCheckRun), or the error of a write that failed, with no decision. The
// decision is the one of the apply whose record was written, a retry's included, which the outcome
// of update follows. A write that first marks a run the merge bot's (mergeBotRun) logs
// mergeBotRunMarked with the head and the run's id, so an operator can see which runs no settlement
// waits on.
func (s *Store) Record(ctx context.Context, observation contracts.CIObservation) (Decision, error) {
	var decision Decision
	var markedBot bool
	changed, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", identified(observation.Repository, s.marked(byWebhook, func(st *State) bool {
		before, held := st.Checks[observation.CheckName]
		applied, decided := s.applyCheckRun(st, observation)
		decision = decided
		if s.mergeBotRun(observation) {
			after := st.Checks[observation.CheckName]
			markedBot = applied && after.MergeBot && !(held && before.CheckRunID == after.CheckRunID)
		}
		return applied
	})))
	if err == nil && changed && markedBot {
		s.logger.Info(mergeBotRunMarked,
			slog.String("owner", observation.Owner),
			slog.String("repo", observation.Repo),
			slog.String("number", observation.Number),
			slog.String("sha", observation.SHA),
			slog.Uint64("check_run_id", observation.CheckRunID))
	}
	if err != nil {
		return "", err
	}
	return decision, nil
}

const mergeBotRunMarked = "merge bot run marked"

// RecordHeld folds observation, a CI delivery of a commit that names no pull request
// (contracts.GithubCIUnattributed), into every record the store already holds of that commit,
// under any spelling of the repository and whatever App made the run, and answers each record it
// read, in the order it wrote them: the record's head, what the record's rules decided of the
// observation, and whether the write changed the record (HeldRecord). GitHub lists only open pull
// requests on a check run, so a run that ends, or is rerun, after its pull request merges names
// none, and this is how it reaches the merged head's record.
//
// It makes no record. A record keyed by no pull request is one the summary loop could never
// settle on a pull request's subject, and it would hold every push and merge-queue commit for the
// bucket's whole age; a commit the store holds no record of is therefore no write and no record
// answered, and a record the index still names that the bucket no longer holds is never written
// again (pendingMutation.heldOnly) and is not answered. A merged head whose record has expired is
// answered from the rows Dispatch kept at the merge or at the last settlement instead. A record
// that already holds the observation, or whose own rules refuse it as older, is answered as a
// repeat that the write did not change, so a redelivery is told from a commit with no record.
//
// Each write is the attributed path's own rule, with the record's own owner, repository and
// number in the observation's place: a run through applyCheckRun, a check suite through
// applySuite. It keeps the record's webhook mark as it finds it (byHeld), so who carries an open
// head does not change and only the record's content arrives sooner, and it re-arms the record as
// any other change does, so the summary loop settles each record it changed.
//
// It finds those records in the copy while the copy follows its bucket. Otherwise, before the first
// read completes as well, it asks the stream's leader for them (headsOfCommit): the copy can then
// lack a record of the commit, and a delivery answered as if there were none gets a 200, which
// GitHub never redelivers. One request answers each event of the commit that waited when it was sent,
// and directReadsAtOnce requests run at a time. An event that waits is answered from the copy once the
// copy follows, and it waits no longer than RecordWait. The request's failure is the answered error,
// which the webhook route answers 503 before it tells any session, and the redelivery sweep asks for
// the delivery again. Where the leader cannot read one record of the commit, the request still gives
// the others, and they take the observation.
//
// A record past its bounds refuses the observation (contracts.ErrCIRecordBound), as it refuses
// every observation it has not seen: that is the record's own outcome, and the write goes on to
// the commit's other records. The refusals are answered once the write is done, beside the
// records it read, as one error that is a contracts.ErrCIRecordBound naming each refusing record,
// which is not answered as a record: the webhook route logs it on the line the webhook-refused
// alarm counts and goes on with the delivery. The write also goes on past a record that the
// stream's leader lists and cannot read, then answers bus.ErrUnreadableSubject before any bound
// refusal. Any other failed write is the error at once, with the records read before it:
// the webhook route logs those it changed, answers the delivery as it answers a failed attributed
// write, and publishes no envelope. The delivery's CI copy is stored before the write.
func (s *Store) RecordHeld(ctx context.Context, observation contracts.CIObservation) ([]HeldRecord, error) {
	apply := s.applyCheckRun
	if observation.CheckName == "" {
		apply = s.applySuite
	}
	return s.recordHeldObservation(ctx, observation, apply)
}

// RecordListedSuiteHeld is RecordHeld for a check suite that a listing of its commit gave. It keeps
// the run count that a record already holds for the same completion (applyListedSuite), which a
// webhook or a read of that one suite corrects through RecordHeld.
func (s *Store) RecordListedSuiteHeld(ctx context.Context, suite contracts.CIObservation) ([]HeldRecord, error) {
	return s.recordHeldObservation(ctx, suite, s.applyListedSuite)
}

func (s *Store) recordHeldObservation(ctx context.Context, observation contracts.CIObservation, apply func(*State, contracts.CIObservation) (bool, Decision)) ([]HeldRecord, error) {
	return s.recordHeldRecords(ctx, observation.Owner, observation.Repo, observation.SHA, "", observation.Repository, func(head contracts.CIHead) func(*State) (bool, Decision) {
		held := observation
		held.Owner, held.Repo, held.Number = head.Owner, head.Repo, head.Number
		return func(st *State) (bool, Decision) { return apply(st, held) }
	})
}

// RecordStatusHeld folds observation, the commit status of a `status` delivery, which names no
// pull request (contracts.GithubStatusEventObservation), into every record the store already
// holds of its commit, as RecordHeld folds a check run, and answers each applicable record.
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
func (s *Store) RecordStatusHeld(ctx context.Context, observation contracts.StatusObservation) ([]HeldRecord, error) {
	if observation.Context == "" {
		return nil, fmt.Errorf("cistore: commit status in state %q of %s/%s@%s has no context, which keys a status",
			observation.State, observation.Owner, observation.Repo, observation.SHA)
	}
	if !contracts.TerminalStatusState(observation.State) || observation.NoBranchHead {
		return nil, nil
	}
	return s.recordHeldRecords(ctx, observation.Owner, observation.Repo, observation.SHA, observation.Context, observation.Repository, func(contracts.CIHead) func(*State) (bool, Decision) {
		return func(st *State) (bool, Decision) {
			_, held := st.Statuses[observation.Context]
			if !s.applyStatus(st, observation) {
				return false, DecisionRepeat
			}
			if held {
				return true, DecisionTransition
			}
			return true, DecisionNew
		}
	})
}

func (s *Store) recordHeldRecords(ctx context.Context, owner, repo, sha, status string, repository contracts.RepositoryIDs, write func(head contracts.CIHead) func(*State) (bool, Decision)) ([]HeldRecord, error) {
	heads, unread, err := s.headsOfCommit(ctx, owner, repo, sha)
	if err != nil {
		return nil, err
	}
	records := make([]HeldRecord, 0, len(heads))
	var refused error
	for _, head := range heads {
		mutate := write(head)
		pending := &pendingMutation{status: status, heldOnly: true, done: make(chan combineOutcome, 1)}
		pending.mutate = identified(repository, s.marked(byHeld, func(st *State) bool {
			applied, decided := mutate(st)
			pending.decision = decided
			return applied
		}))
		changed, err := s.updateWith(ctx, head.Owner, head.Repo, head.Number, sha, pending)
		if errors.Is(err, contracts.ErrCIRecordBound) {
			refused = withRefusal(refused, err)
			continue
		}
		if errors.Is(err, bus.ErrUnreadableSubject) {
			unread = cmp.Or(unread, err)
			continue
		}
		if err != nil {
			return records, err
		}
		if changed || pending.decision == DecisionRepeat {
			records = append(records, HeldRecord{CIHead: head, Decision: pending.decision, Changed: changed})
		}
	}
	return records, heldAnswer(unread, refused)
}

// HeldRecord is what RecordHeld, RecordSuiteEventHeld or RecordStatusHeld made of one record:
// its head, semantic decision and whether the completed operation wrote the record.
type HeldRecord struct {
	contracts.CIHead
	Decision Decision
	Changed  bool
}

// UnreadBesideRefusal is the answer of a write onto each held record of a commit where one record cannot be
// read and another refused the write past its bound. To every caller it is the unread error, so that the
// delivery comes again. Refused is the refusal, which nothing else says until then.
type UnreadBesideRefusal struct{ Unread, Refused error }

func (e *UnreadBesideRefusal) Error() string { return e.Unread.Error() }

func (e *UnreadBesideRefusal) Unwrap() error { return e.Unread }

func heldAnswer(unread, refused error) error {
	if unread == nil || refused == nil {
		return cmp.Or(unread, refused)
	}
	return &UnreadBesideRefusal{Unread: unread, Refused: refused}
}

func withRefusal(refused, err error) error {
	if refused == nil {
		return err
	}
	return fmt.Errorf("%w; %w", refused, err)
}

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

func (s *Store) applyCheckRun(st *State, observation contracts.CIObservation) (changed bool, decision Decision) {
	if st.Checks == nil {
		st.Checks = map[string]Check{}
	}
	key := observation.CheckName
	rows := rowRuns(*st, key)
	current, held := st.Checks[key]
	id := checkRunID(observation.CheckRunID)
	if observation.AppID == "" && id != 0 {
		if current.CheckRunID == id {
			observation.AppID = current.AppID
		} else {
			for app, run := range st.ChecksByApp[key] {
				if run.CheckRunID == id {
					observation.AppID = app
					break
				}
			}
		}
	}
	defer func() {
		if !changed {
			return
		}
		if st.reconcileCIAppRuns(key, current, s.ownCheckApp(key)) {
			st.LastEventAt = s.clock.Now().UnixMilli()
			rearm(st)
			st.unverify()
			if decision == DecisionRepeat {
				decision = DecisionTransition
			}
		}
		st.keepLost(key, rows)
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
		next = next.placedBy(current)
	} else {
		next.MergeWindow, next.MergeBot = s.mergeWindowRun(observation), s.mergeBotRun(observation)
	}
	incoming := next
	if held {
		kept, keptDecision := false, DecisionRepeat
		switch {
		case checkRunIDIsOlder(observation.CheckRunID, uint64(current.CheckRunID)):
			run := next
			for i, row := range rows {
				if row.CheckRunID == run.CheckRunID && st.keepRows(key, rows[i:i+1]) {
					kept, keptDecision = true, DecisionTransition
				}
			}
			if applied, decided := st.keepRun(key, run); applied {
				kept = true
				if decided == DecisionTransition {
					keptDecision = decided
				}
			}
			stored := st.Runs[key][slices.IndexFunc(st.Runs[key], func(row Check) bool { return row.CheckRunID == run.CheckRunID })]
			older := current.Concluded
			if !concludes(current) && (older.CheckRunID == stored.CheckRunID || concludes(stored) && stored.CheckRunID > older.CheckRunID) {
				older = st.newestResultBefore(key, current.CheckRunID)
			}
			if older == current.Concluded {
				folded := current
				foldBeforeCIOKEnd(key, &folded, run)
				if folded == current {
					return kept, keptDecision
				}
				st.Checks[key] = folded
				st.LastEventAt = s.clock.Now().UnixMilli()
				rearm(st)
				st.unverify()
				folded.BeforeCIOKEnd.StartedAt = current.BeforeCIOKEnd.StartedAt
				if folded == current {
					return true, keptDecision
				}
				return true, DecisionTransition
			}
			next = current
			next.Concluded = older
		case observation.CheckRunID == uint64(current.CheckRunID):
			if !observationMayReplace(observation.ObservedAt, current.ObservedAt, observation.Status, current.Status) {
				placed := current.placedBy(next)
				st.Checks[key] = placed
				return placed != current, DecisionRepeat
			}
			next.Concluded = current.Concluded
			if concludes(current) {
				next.Concluded = st.newestResultBefore(key, current.CheckRunID)
			}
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
			return kept, keptDecision
		}
		named := current
		named.AppID, named.SuiteID, named.StartedAt, named.CompletedAt, named.RunAttempt = next.AppID, next.SuiteID, next.StartedAt, next.CompletedAt, next.RunAttempt
		named.Concluded.URL, named.Concluded.ObservedAt = next.Concluded.URL, next.Concluded.ObservedAt
		if named == next {
			st.Checks[key] = next
			return true, keptDecision
		}
	}
	st.Checks[key] = next
	st.LastEventAt = s.clock.Now().UnixMilli()
	decision = DecisionNew
	if held {
		decision = DecisionTransition
	}
	if next.MergeBot && (!held || current.MergeBot) {
		return true, decision
	}
	if next.MergeWindow && (!held || current.MergeWindow) {
		if st.SettledEmitted {
			rearm(st)
		}
		return true, decision
	}
	rearm(st)
	st.unverify()
	return true, decision
}

func (check Check) placedBy(copied Check) Check {
	check.AppID = cmp.Or(check.AppID, copied.AppID)
	check.SuiteID = cmp.Or(check.SuiteID, copied.SuiteID)
	check.URL = cmp.Or(check.URL, copied.URL)
	check.RunAttempt = cmp.Or(check.RunAttempt, copied.RunAttempt)
	if _, begun := startOf(&copied); begun {
		check.StartedAt = cmp.Or(check.StartedAt, copied.StartedAt)
	}
	return check
}

func (st *State) keepRun(key string, run Check) (bool, Decision) {
	run.Concluded = ConcludedRun{}
	runs := st.Runs[key]
	i, found := slices.BinarySearchFunc(runs, run.CheckRunID, func(held Check, id checkRunID) int {
		return cmp.Compare(held.CheckRunID, id)
	})
	if found {
		held := runs[i]
		kept := held.placedBy(run)
		if observationMayReplace(run.ObservedAt, held.ObservedAt, run.Status, held.Status) {
			kept = run.placedBy(held)
		}
		kept.MergeWindow, kept.MergeBot = run.MergeWindow || held.MergeWindow, run.MergeBot || held.MergeBot
		if kept == held {
			return false, DecisionRepeat
		}
		runs[i] = kept
		named := held.placedBy(kept)
		named.AppID, named.SuiteID, named.StartedAt, named.CompletedAt, named.RunAttempt = kept.AppID, kept.SuiteID, kept.StartedAt, kept.CompletedAt, kept.RunAttempt
		named.BeforeCIOKEnd = kept.BeforeCIOKEnd
		if named == kept {
			return true, DecisionRepeat
		}
		return true, DecisionTransition
	}
	if st.Runs == nil {
		st.Runs = map[string][]Check{}
	}
	st.Runs[key] = slices.Insert(runs, i, run)
	return true, DecisionTransition
}

func (st *State) keepLost(name string, rows []Check) {
	left := rowRuns(*st, name)
	var lost []Check
	for _, run := range rows {
		if !slices.ContainsFunc(left, func(row Check) bool {
			return row.CheckRunID == run.CheckRunID && !newerResult(run, row) && (row.AppID != "" || run.AppID == "") && (row.URL != "" || run.URL == "")
		}) {
			lost = append(lost, run)
		}
	}
	st.keepRows(name, lost)
}

func (st *State) keepRows(name string, rows []Check) bool {
	changed := false
	for _, run := range rows {
		if held, listed := st.listed(run.CheckRunID); !listed || newerResult(run, held) {
			if kept, _ := st.keepRun(name, run); kept {
				changed = true
			}
		}
	}
	return changed
}

func (s *Store) ownCheckApp(name string) string {
	switch name {
	case checknames.MergeWindowCheck:
		return s.mergeWindowApp
	case checknames.MergeBotCheck:
		return s.mergeBotApp
	default:
		return ""
	}
}

func (st *State) reconcileCIAppRuns(name string, before Check, ownApp string) bool {
	if name != checknames.MergeWindowCheck && name != checknames.MergeBotCheck {
		return st.reconcileLegacyApps(name, before)
	}
	primary := st.Checks[name]
	runs := st.ChecksByApp[name]
	changed := false
	for app, run := range runs {
		if app == ownApp || app == primary.AppID || run.CheckRunID == primary.CheckRunID {
			delete(runs, app)
			changed = true
		}
	}
	if before.AppID != ownApp && !before.MergeWindow && !before.MergeBot {
		changed = st.keepLegacyApp(name, before.AppID, before.appRun()) || changed
	}
	for _, run := range st.Runs[name] {
		if run.AppID != ownApp && !run.MergeWindow && !run.MergeBot {
			changed = st.keepLegacyApp(name, run.AppID, run.appRun()) || changed
		}
	}
	if len(st.ChecksByApp[name]) == 0 {
		delete(st.ChecksByApp, name)
	}
	return changed
}

func concludes(c Check) bool {
	return c.CheckRunID > 0 && c.Status == "completed" && !cievidence.Conclusion(c.Conclusion).RanNothing() && classify(c) != catRunning
}

func (c Check) concludedRun() ConcludedRun {
	return ConcludedRun{CheckRunID: c.CheckRunID, Conclusion: c.Conclusion, URL: c.URL, ObservedAt: c.ObservedAt}
}

func checkStart(c Check) time.Time {
	if started, err := time.Parse(time.RFC3339, c.StartedAt); err == nil {
		return started
	}
	observed, _ := time.Parse(time.RFC3339, c.ObservedAt)
	return observed
}

func provesCIOK(name string, c Check) bool {
	return contracts.NamesCIOK(name) && contracts.CIOKRunProves(checkStart(c))
}

func beforeCIOKEndRun(name string, c Check) CIOKRun {
	if c.CheckRunID == 0 || c.Status != "completed" || !provesCIOK(name, c) {
		return CIOKRun{}
	}
	return CIOKRun{ConcludedRun: c.concludedRun(), StartedAt: c.StartedAt}
}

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

func beforeCIOKEndOrder(a, b CIOKRun) int {
	return cmp.Or(
		cmp.Compare(a.CheckRunID, b.CheckRunID),
		observedOrder(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.URL, b.URL),
		strings.Compare(a.ObservedAt, b.ObservedAt),
		strings.Compare(a.StartedAt, b.StartedAt))
}

func (st *State) newestResultBefore(name string, id checkRunID) ConcludedRun {
	for _, run := range slices.Backward(st.Runs[name]) {
		if run.CheckRunID < id && concludes(run) {
			return run.concludedRun()
		}
	}
	return ConcludedRun{}
}

func (s *Store) mergeBotRun(observation contracts.CIObservation) bool {
	return s.mergeBotApp != "" && observation.CheckName == checknames.MergeBotCheck && observation.AppID == s.mergeBotApp
}

func (s *Store) mergeWindowRun(observation contracts.CIObservation) bool {
	return s.mergeWindowApp != "" && observation.CheckName == checknames.MergeWindowCheck && observation.AppID == s.mergeWindowApp
}

// RecordSuite folds a check_suite observation of a webhook into the per-commit state, waiting for
// it no longer than ctx allows (update), but for the pending job attempts of a record that it may
// have created (RecordWait), and sets the record's webhook mark (marked). It answers what the
// record's rules decided (applySuite), or the error of a write that failed, as Record does.
func (s *Store) RecordSuite(ctx context.Context, observation contracts.CIObservation) (Decision, error) {
	var decision Decision
	_, err := s.update(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, "", identified(observation.Repository, s.marked(byWebhook, func(st *State) bool {
		applied, decided := s.applySuite(st, observation)
		decision = decided
		return applied
	})))
	if err != nil {
		return "", err
	}
	return decision, nil
}

func (s *Store) applyListedSuite(st *State, suite contracts.CIObservation) (bool, Decision) {
	if held := st.Suites[suite.SuiteID]; held.LatestRuns != 0 && sameInstant(held.ObservedAt, suite.ObservedAt) {
		suite.SuiteLatestRuns, suite.SuiteNoRuns = 0, false
	}
	return s.applySuite(st, suite)
}

func (s *Store) applySuite(st *State, observation contracts.CIObservation) (bool, Decision) {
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
	if observation.SuiteNoRuns {
		next.LatestRuns = countedNoRuns
	}
	if awaitsApproval(next) {
		next.Status = approvalWaitStatus
	}
	attemptOfSuite(st, &next)
	decision := DecisionNew
	if current, ok := st.Suites[observation.SuiteID]; ok {
		if !observationMayReplace(observation.ObservedAt, current.ObservedAt, observation.Status, reportedStatus(current)) {
			return false, DecisionRepeat
		}
		keepSuiteCounts(&next, current)
		if current == next {
			return false, DecisionRepeat
		}
		relisted := current
		relisted.NoPullRequest, relisted.LatestRuns, relisted.CompletedAttempt = next.NoPullRequest, next.LatestRuns, next.CompletedAttempt
		if relisted == next {
			st.Suites[observation.SuiteID] = next
			return true, DecisionRepeat
		}
		decision = DecisionTransition
	}
	st.Suites[observation.SuiteID] = next
	rearm(st)
	st.unverify()
	st.LastEventAt = s.clock.Now().UnixMilli()
	return true, decision
}

// RecordSuiteEvent folds what a workflow_run delivery says of its check suite into the head's
// record (applySuiteEvent), waiting for it no longer than ctx allows (update), but for the pending
// job attempts of a record that it may have created (RecordWait), and sets the record's webhook
// mark (marked). Its decision excludes writes of that mark or repository identity.
func (s *Store) RecordSuiteEvent(ctx context.Context, observation contracts.SuiteEventObservation) (Decision, error) {
	pending := &pendingMutation{done: make(chan combineOutcome, 1)}
	pending.mutate = identified(observation.Repository, s.marked(byWebhook, func(st *State) bool {
		applied, decision := applySuiteEvent(st, observation)
		pending.decision = decision
		return applied
	}))
	if _, err := s.updateWith(ctx, observation.Owner, observation.Repo, observation.Number, observation.SHA, pending); err != nil {
		return "", err
	}
	return pending.decision, nil
}

func applySuiteEvent(st *State, observation contracts.SuiteEventObservation) (bool, Decision) {
	if observation.SuiteID == "" || observation.Event == "" {
		return false, ""
	}
	held, exists := st.SuiteFacts[observation.SuiteID]
	next := SuiteFacts{
		Name:     cmp.Or(cutPath(observation.Name), held.Name),
		Path:     cmp.Or(held.Path, cutPath(observation.Path)),
		Event:    cmp.Or(held.Event, observation.Event),
		RunID:    cmp.Or(held.RunID, observation.RunID),
		Attempts: held.Attempts,
	}
	if observation.Attempt > 0 {
		next.Attempts = withAttempt(held.Attempts, Attempt{Number: observation.Attempt, StartedAt: observation.RunStartedAt, EndedAt: observation.RunEndedAt})
	}
	if !held.Listed && next.Name == held.Name && next.Path == held.Path && next.Event == held.Event && next.RunID == held.RunID && slices.Equal(next.Attempts, held.Attempts) {
		return false, DecisionRepeat
	}
	if st.SuiteFacts == nil {
		st.SuiteFacts = map[string]SuiteFacts{}
	}
	st.SuiteFacts[observation.SuiteID] = next
	if exists {
		return true, DecisionTransition
	}
	return true, DecisionNew
}

func withAttempt(attempts []Attempt, attempt Attempt) []Attempt {
	i, found := slices.BinarySearchFunc(attempts, attempt.Number, func(held Attempt, number int) int {
		return cmp.Compare(held.Number, number)
	})
	if found {
		next := Attempt{Number: attempt.Number, StartedAt: cmp.Or(attempts[i].StartedAt, attempt.StartedAt), EndedAt: earliest(attempts[i].EndedAt, attempt.EndedAt)}
		if next == attempts[i] {
			return attempts
		}
		known := slices.Clone(attempts)
		known[i] = next
		return known
	}
	added := slices.Insert(slices.Clip(attempts), i, attempt)
	return added[max(len(added)-maxSuiteAttempts, 0):]
}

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
		st.unverify()
		st.LastEventAt = now
	}
	return true
}

func statusMayReplace(incoming, stored Status) bool {
	if !observationMayReplace(incoming.CreatedAt, stored.CreatedAt, "completed", "completed") {
		return false
	}
	return observedOrder(incoming.CreatedAt, stored.CreatedAt) != 0 || statusIDOrder(incoming.ID, stored.ID) >= 0
}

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
// any holds. The identity is that of the record whose key sorts first, and the repository's ids
// that record's, else the first other record's that holds them. The rest of a record is
// about settling that one record (its claim, generation, emitted settlements and stored verifications)
// and stays out, as do ExpiresAt and LastExpiresAt, which a read sets on what it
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
		RepositoryID: first.RepositoryID, RepositoryNodeID: first.RepositoryNodeID,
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
		if merged.RepositoryID == "" {
			merged.RepositoryID, merged.RepositoryNodeID = st.RepositoryID, st.RepositoryNodeID
		}
	}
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
				if appRunOrder(run, merged.ChecksByApp[name][app]) > 0 {
					merged.keepLegacyApp(name, app, run)
				}
			}
		}
	}
	for name := range merged.Runs {
		merged.reconcileCIAppRuns(name, Check{}, "")
	}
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

func mergeFacts(a, b SuiteFacts) SuiteFacts {
	merged := SuiteFacts{
		Name:     eitherText(a.Name, b.Name),
		Path:     eitherText(a.Path, b.Path),
		Event:    eitherText(a.Event, b.Event),
		RunID:    eitherText(a.RunID, b.RunID),
		Attempts: mergeAttempts(a.Attempts, b.Attempts),
	}
	merged.Listed = (a.Listed || b.Listed) && !merged.Known()
	return merged
}

func eitherText(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return min(a, b)
}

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
			attempt := Attempt{Number: a[0].Number, StartedAt: earliest(a[0].StartedAt, b[0].StartedAt), EndedAt: earliest(a[0].EndedAt, b[0].EndedAt)}
			merged, a, b = append(merged, attempt), a[1:], b[1:]
		}
	}
	return merged[max(len(merged)-maxSuiteAttempts, 0):]
}

func earliest(a, b string) string {
	if a == "" || b != "" && cmp.Or(observedOrder(b, a), strings.Compare(b, a)) < 0 {
		return b
	}
	return a
}

func identityOrder(a, b State) int {
	return cmp.Or(
		strings.Compare(Key(a.Owner, a.Repo, a.Number, a.SHA), Key(b.Owner, b.Repo, b.Number, b.SHA)),
		strings.Compare(a.Owner, b.Owner), strings.Compare(a.Repo, b.Repo),
		strings.Compare(a.Number, b.Number), strings.Compare(a.SHA, b.SHA))
}

func checkOrder(a, b Check) int {
	return cmp.Or(
		cmp.Compare(a.CheckRunID, b.CheckRunID),
		progressOrder(a, b),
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
		boolOrder(a.MergeBot, b.MergeBot),
		cmp.Compare(a.RunAttempt, b.RunAttempt))
}

func appRunOrder(a, b AppRun) int {
	if order := cmp.Compare(a.CheckRunID, b.CheckRunID); order != 0 {
		return order
	}
	return cmp.Or(
		observedOrder(a.ObservedAt, b.ObservedAt),
		cmp.Compare(CheckRunProgressRank(a.Status), CheckRunProgressRank(b.Status)),
		concludedOrder(a.Conclusion, b.Conclusion),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.Status, b.Status),
		strings.Compare(a.ObservedAt, b.ObservedAt))
}

func suiteOrder(a, b Suite) int {
	return cmp.Or(
		observedOrder(a.ObservedAt, b.ObservedAt),
		cmp.Compare(CheckRunProgressRank(reportedStatus(a)), CheckRunProgressRank(reportedStatus(b))),
		concludedOrder(a.Conclusion, b.Conclusion),
		strings.Compare(a.Conclusion, b.Conclusion),
		strings.Compare(a.Status, b.Status),
		strings.Compare(a.ObservedAt, b.ObservedAt),
		cmp.Compare(a.CompletedAttempt, b.CompletedAttempt),
		boolOrder(a.LatestRuns != 0, b.LatestRuns != 0),
		cmp.Compare(a.LatestRuns, b.LatestRuns),
		strings.Compare(a.AppID, b.AppID),
		boolOrder(a.NoPullRequest, b.NoPullRequest))
}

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

func sameInstant(a, b string) bool {
	at, aErr := time.Parse(time.RFC3339, a)
	bt, bErr := time.Parse(time.RFC3339, b)
	return a == b || (aErr == nil && bErr == nil && at.Equal(bt))
}

// CheckRunProgressRank orders REST and GraphQL check-run states without regard
// to case. Completed is furthest along, then in progress, then queued. Other
// states do not prove progress past queued.
func CheckRunProgressRank(status string) int {
	switch {
	case strings.EqualFold(status, "completed"):
		return 3
	case strings.EqualFold(status, "in_progress"):
		return 2
	case strings.EqualFold(status, "queued"):
		return 1
	}
	return 0
}

func concludedOrder(a, b string) int {
	return boolOrder(a != "", b != "")
}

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
// read answers: when the first of them leaves the bucket (ExpiresAt) and when the last does
// (LastExpiresAt), both zero where the bucket has no MaxAge. Once an overflowed key expires, a key
// beside it answers alone.
type OverflowError struct {
	Owner, Repo, Number, SHA string
	ExpiresAt, LastExpiresAt time.Time
}

func (e *OverflowError) Error() string {
	return fmt.Sprintf("cistore: a CI record of %s/%s#%s at %s overflowed, so the listener never settles it and no read mends it",
		e.Owner, e.Repo, e.Number, e.SHA)
}

// Unwrap is ErrRecordOverflowed, which errors.Is finds.
func (e *OverflowError) Unwrap() error {
	return ErrRecordOverflowed
}

func casBackoff(attempt int) time.Duration {
	base := time.Millisecond << attempt
	if base <= 0 || base > recordBackoffCap {
		base = recordBackoffCap
	}
	return time.Duration(rand.Int64N(int64(base) + 1))
}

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

func (s *Store) casRecord(ctx context.Context, kv bus.KeyValue, key string, update func(key string, value []byte, last uint64) (uint64, error), apply func(st *State) (ok bool, err error)) (State, uint64, bool, error) {
	deadline := s.clock.Now().Add(recordBudget)
	fromLeader := false
	for attempt := 0; ; attempt++ {
		var entry nats.KeyValueEntry
		var err error
		if fromLeader {
			entry, err = kv.GetListedFromLeader(ctx, key)
		} else {
			entry, err = kv.Get(key)
			eventline.APIError("Store.casRecord", "DIRECT.GET", err)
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
		var refused error
		if len(buf) > max(maxRecordBytes, len(entry.Value())) {
			past := fmt.Errorf("%w: %w", contracts.ErrCIRecordBound, recordRefusal(key, len(buf)))
			var stored State
			if err := json.Unmarshal(entry.Value(), &stored); err != nil {
				return State{}, 0, false, err
			}
			if stored.Overflowed {
				return State{}, 0, false, past
			}
			if !state.Overflowed {
				state, refused = stored, past
			}
			if buf, err = encodeOverflowed(&state); err != nil {
				return State{}, 0, false, err
			}
		}
		s.testHooks.beforeSwap(key)
		revision, err := update(key, buf, entry.Revision())
		if err == nil && refused != nil {
			s.logger.Error("ci record refused a settlement's mark past its bound",
				slog.String("owner", state.Owner),
				slog.String("repo", state.Repo),
				slog.String("number", state.Number),
				slog.String("sha", state.SHA),
				slog.String("error", refused.Error()))
			return State{}, 0, false, refused
		}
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
// state. It applies due to the durable record, not the cache snapshot.
func (s *Store) ClaimSettlement(key, expectedHash string, expectedGeneration uint64, now int64, debounce time.Duration) (State, bool, error) {
	state, claimed, err := s.casState(key, func(state *State) (bool, error) {
		if state.Claim != nil || state.Generation != expectedGeneration {
			return false, nil
		}
		current := cachedOf(*state, 0, s.verdictApp)
		if current.Hash() != expectedHash || !due(current, now, debounce) {
			return false, nil
		}
		state.Claim = &SettlementClaim{
			Hash:       expectedHash,
			Generation: expectedGeneration,
			ClaimedAt:  s.clock.Now().UnixMilli(),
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
// settle (publishable); and it answers the record it read, which is the record the settlement
// is built from, so what is published is what the check authorized, and a record that lost its run
// census after the claim (State.RunsWhole) is reported as incomplete. Every publication needs that
// readiness: an overflow writes the record as it stood, marked Overflowed (atBounds), and a run of
// the merge window's own is left out of the snapshot (Hash), so neither moves the snapshot or the
// Generation (applyCheckRun), and the claim alone would still authorize a record that overflowed
// after it was taken, or one holding a run that has not concluded, the window's own among them.
// The read is the stream leader's (bus.KeyValue.GetFromLeader): a copy of a replicated
// bucket that has not applied a reclaim, or a re-arm that replaced the claimed snapshot, would
// answer that the claim still holds, and the listener would publish a snapshot it no longer has the
// right to. generation and hash are the claim's, as its holder knows them, never the read record's
// own.
//
// The read is the stream leader's (bus.KeyValue.GetFromLeader): a copy of a replicated
// bucket that has not applied a reclaim, or a re-arm that replaced the claimed snapshot, would
// answer that the claim still holds, and the listener would publish a snapshot it no longer has the
// right to. generation, hash and claimedAt are the claim's, as its holder wrote them
// (ClaimSettlement), never the read record's own.
//
// Generation, not the snapshot, carries record changes: rearm moves it at the first record change
// but a merge window run while a claim of that generation is held, not at later changes after that
// claim was invalidated. A record whose statuses change and return to what they were is refused,
// though it hashes as it did.
//
// A webhook the listener fails to write after this read, and a run GitHub creates after it, come
// after the settlement: their observation re-arms the record when it lands, and the head settles
// again, superseding this one. A merge window run that lands after this read and before the
// settlement is marked re-arms the record at the mark (MarkSettled).
func (s *Store) ClaimStillHeld(key string, generation uint64, hash string, claimedAt int64) (State, bool, error) {
	entry, err := s.kv().GetFromLeader(context.Background(), key)
	if err != nil {
		return State{}, false, err
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		return State{}, false, err
	}
	held := !state.SettledEmitted &&
		state.Generation == generation &&
		state.Claim.sameHolder(generation, claimedAt) &&
		state.Claim.Hash == hash &&
		publishable(state, s.verdictApp) &&
		state.Hash() == hash
	return state, held, nil
}

// ReclaimSettlement releases a claim from a replica that died before publish:
// a claim of an older generation than the record's, and a claim of the record's
// own generation whose life has run out, its ClaimedAt before staleBefore, which
// the caller reads from its configured debounce and the claim's kind
// (claimWindow). It moves the record's Generation, so the record's next claim is
// a new episode and the earlier holder's own read refuses it (ClaimStillHeld).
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

// ReleaseClaim clears the claim of generation that its caller wrote at claimedAt, after a failed
// publication. Another holder's claim has another generation or ClaimedAt, so a delayed release
// leaves that claim unchanged.
func (s *Store) ReleaseClaim(key string, generation uint64, claimedAt int64) (bool, error) {
	_, released, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(generation, claimedAt) {
			return false, nil
		}
		state.Claim = nil
		bumpGeneration(state)
		return true, nil
	})
	return released, err
}

// MarkSettled records a successfully published claim only while the durable claim still matches
// published's claim generation and ClaimedAt. If published has no claim, or the durable claim
// belongs to another holder, it leaves the record unchanged. An observation that re-armed the
// record without replacing its holder keeps its newer snapshot unsettled, but does not erase the
// fact that the obsolete snapshot emitted. published is the record the settlement was built from
// (ClaimStillHeld's read), whose Generation is the claim's. A SettledHash of another snapshot is
// cleared: a Dispatch of an earlier release reads it as the snapshot that was verified. A
// merge-window run that arrived after the authorization read moved no generation, so the mark
// re-arms the record to include that run in another settlement.
func (s *Store) MarkSettled(key string, published State) (bool, error) {
	generation := published.Generation
	if published.Claim == nil || published.Claim.Generation != generation {
		return false, nil
	}
	window := s.mergeWindowHash(published)
	_, marked, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(generation, published.Claim.ClaimedAt) {
			return false, nil
		}
		state.EmittedCount++
		if state.Generation == generation && state.Claim.Hash == state.Hash() {
			state.SettledEmitted = true
			if state.resettles(state.Claim.Hash) {
				state.verifiedAt(state.Claim.Hash)
			} else {
				state.unverify()
			}
			if s.mergeWindowHash(*state) != window {
				rearm(state)
			}
		}
		state.Claim = nil
		return true, nil
	})
	return marked, err
}

func (s *Store) mergeRun(run Check) bool {
	return run.MergeWindow || run.MergeBot || run.AppID != "" && run.AppID == s.ownCheckApp(run.Name)
}

func (s *Store) mergeWindowResult(current []projectedRun) windowResult {
	var newest windowResult
	for _, run := range current {
		if run.Name == checknames.MergeWindowCheck && s.mergeRun(*run.Check) && run.CheckRunID >= newest.id {
			newest = windowResult{id: run.CheckRunID, status: run.Status, conclusion: run.Conclusion}
		}
	}
	return newest
}

func (s *Store) mergeWindowHash(st State) string {
	result := s.mergeWindowResult(currentRuns(st))
	if result == (windowResult{}) {
		return ""
	}
	digest := sha256.Sum256(fmt.Appendf(nil, "%d %q %q", result.id, result.status, result.conclusion))
	return hex.EncodeToString(digest[:])
}

type windowResult struct {
	id                 checkRunID
	status, conclusion string
}

func (s *Store) refuseSettlement(key string, published State) error {
	claim, window := published.Claim, s.mergeWindowHash(published)
	_, _, err := s.casState(key, func(state *State) (bool, error) {
		if !state.Claim.sameHolder(claim.Generation, claim.ClaimedAt) {
			return false, nil
		}
		if state.Generation == claim.Generation && s.mergeWindowHash(*state) == window {
			state.RefusedHash = claim.Hash
		}
		state.Claim = nil
		bumpGeneration(state)
		return true, nil
	})
	return err
}

const approvalWaitStatus = "waiting"

func awaitsApproval(suite Suite) bool {
	actions := contracts.GithubSuiteCanHold(suite.AppID)
	return actions && suite.Status == "completed" && suite.Conclusion == "action_required" && suite.NoPullRequest
}

func reportedStatus(s Suite) string {
	if s.Status == approvalWaitStatus && s.Conclusion == "action_required" {
		return "completed"
	}
	return s.Status
}

func suiteHolds(suite Suite) bool {
	if suite.Status == "completed" {
		return awaitsApproval(suite)
	}
	return contracts.GithubSuiteCanHold(suite.AppID)
}

// Package api serves the Go daemon's HTTP surface and owns the wire shape of its state.
//
// The shape here is designed from the LEGION-208 spec's Issue record, not ported from the
// TypeScript daemon's `packages/contracts/src/legion-daemon-api.ts` (which still carries the
// tossed worker queue and the Dispatch/GitHub mirror). Go is the source of truth for the wire:
// `packages/contracts/src/legion-api.ts` mirrors these types as zod objects, which strip a key
// they do not name on the answer side, and is held to them by the golden fixture in
// `packages/contracts/fixtures/daemon-api/`.
package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/controller"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Unrecorded is what this route reads for an issue the workflow does not record, where an
// operator's claim exists and an issue does not (LEGION-272), and the phase a state event names for
// such an issue: stateevent.Unrecorded, the one source of the word for both wire shapes.
const Unrecorded = stateevent.Unrecorded

// State is the daemon's own facts, and nothing another system owns (spec: State and store).
type State struct {
	Daemon                DaemonInfo              `json:"daemon"`
	Contract              *ContractView           `json:"contract,omitempty"`
	Admission             Admission               `json:"admission"`
	Issues                map[string]Issue        `json:"issues"`
	PendingStatusWrites   []PendingStatusWrite    `json:"pendingStatusWrites"`
	HeldOutboxRows        []HeldOutboxRow         `json:"heldOutboxRows"`
	StrandedClaims        []StrandedClaim         `json:"strandedClaims"`
	WakesWaiting          []WakeWaiting           `json:"wakesWaiting"`
	ClaimsToRefresh       int                     `json:"claimsToRefresh"`
	Paused                *PausedView             `json:"paused,omitempty"`
	LastPause             *PauseView              `json:"lastPause,omitempty"`
	ControllerLocator     *ControllerLocator      `json:"controllerLocator,omitempty"`
	AgentSecretsLogin     *AgentSecretsLoginView  `json:"agentSecretsLogin,omitempty"`
	DispatchCredential    *DispatchCredentialView `json:"dispatchCredential,omitempty"`
	Capabilities          []CapabilityState       `json:"capabilities"`
	Repositories          RepositoriesView        `json:"repositories"`
	Settings              Settings                `json:"settings"`
	Consumers             []ConsumerLagView       `json:"consumers"`
	LowestPluginContract  *int                    `json:"lowestPluginContract,omitempty"`
	IntakeGiveUps         IntakeGiveUpsView       `json:"intakeGiveUps"`
	ProjectRelease        *ProjectReleaseResponse `json:"projectRelease,omitempty"`
	wakesWaitingHidden    bool
	claimsToRefreshHidden bool
	intakeGiveUpsHidden   bool
}

// ClaimsToRefreshField is the name ClaimsToRefresh carries on the wire, read from here by the
// tests of its contract band, which look for the key rather than repeating the string: whether
// the key is on the wire at all is what the band is read by, since the reader below it refuses
// the key when it is 0 as surely as when it names a number (server's withoutClaimsToRefresh).
const ClaimsToRefreshField = "claimsToRefresh"

// ConsumerLagView is one durable consumer's lag as the state shows it (intake.ConsumerLag): its
// name; how many messages wait for it (Waiting); the stream time of the oldest and its age in whole
// seconds at the read, both null when nothing waits or when that message could not be read; when
// the daemon last handled one of its messages, null before the first; whether it is stalled,
// messages waiting and none handled for 60 seconds; and Unavailable, what NATS did not answer or
// refused, absent when every read answered.
type ConsumerLagView struct {
	Name             string     `json:"name"`
	Waiting          uint64     `json:"waiting"`
	OldestAt         *time.Time `json:"oldestAt"`
	OldestAgeSeconds *int64     `json:"oldestAgeSeconds"`
	LastHandledAt    *time.Time `json:"lastHandledAt"`
	Stalled          bool       `json:"stalled"`
	Unavailable      string     `json:"unavailable,omitempty"`
}

// ConsumerLagViewsOf is lags as the state shows them, consumer for consumer; no lags is an empty
// list.
func ConsumerLagViewsOf(lags []intake.ConsumerLag) []ConsumerLagView {
	views := make([]ConsumerLagView, len(lags))
	for i, lag := range lags {
		view := ConsumerLagView{Name: lag.Name, Waiting: lag.Waiting, Stalled: lag.Stalled, Unavailable: lag.Unavailable}
		if !lag.OldestAt.IsZero() {
			oldestAt, age := lag.OldestAt, int64(lag.OldestAge/time.Second)
			view.OldestAt, view.OldestAgeSeconds = &oldestAt, &age
		}
		if !lag.LastHandledAt.IsZero() {
			handledAt := lag.LastHandledAt
			view.LastHandledAt = &handledAt
		}
		views[i] = view
	}
	return views
}

// IntakeGiveUpsView is the intake's open give-ups as the state shows them (record.IntakeGiveUps):
// Consumers, each consumer with an open give-up, by name, with how many it has and the newest
// stream sequence among them; and Newest, the newest open give-ups, latest given up first, as many
// as the projection lists (projection's stateNewestGiveUps), so a reader of the state finds the id
// of a record to replay or discard and the consumer and sequence of a bulk one.
type IntakeGiveUpsView struct {
	Consumers []IntakeGiveUpCountView `json:"consumers"`
	Newest    []IntakeGiveUpView      `json:"newest"`
}

// IntakeGiveUpCountView is one consumer's open give-ups: how many, and the newest stream sequence
// among them, which a bulk replay or discard of all of them names as its `throughSeq`.
type IntakeGiveUpCountView struct {
	Name      string `json:"name"`
	Open      int    `json:"open"`
	NewestSeq uint64 `json:"newestSeq"`
}

// IntakeGiveUpView is one open give-up as the state lists it, without the message's headers and
// payload, which the record keeps whole: its record id, the consumer that delivered it, its
// subject as the store keeps text (storetext.Text: each NUL and each run of bytes that is no UTF-8
// shown as U+FFFD, where the record keeps the publisher's bytes), stream sequence and stored
// time, the fact's event id (null for a message that did not decode), how many deliveries
// JetStream made of it, when the intake gave it up and why (record.IntakeGiveUpReason), and the
// start of its last error, cut where the projection cuts it (projection's stateGiveUpErrorRunes).
type IntakeGiveUpView struct {
	ID         int64                     `json:"id"`
	Consumer   string                    `json:"consumer"`
	Subject    string                    `json:"subject"`
	StreamSeq  uint64                    `json:"streamSeq"`
	StoredAt   time.Time                 `json:"storedAt"`
	EventID    *string                   `json:"eventId"`
	Deliveries int                       `json:"deliveries"`
	GaveUpAt   time.Time                 `json:"gaveUpAt"`
	Reason     record.IntakeGiveUpReason `json:"reason"`
	LastError  string                    `json:"lastError"`
}

// MarshalJSON keeps `consumers` and `newest` arrays on the wire: a nil Go slice is `null`, which
// the plugin's reader refuses, and a daemon with no give-up open writes both empty.
func (v IntakeGiveUpsView) MarshalJSON() ([]byte, error) {
	type wire IntakeGiveUpsView
	out := wire(v)
	if out.Consumers == nil {
		out.Consumers = []IntakeGiveUpCountView{}
	}
	if out.Newest == nil {
		out.Newest = []IntakeGiveUpView{}
	}
	return json.Marshal(out)
}

// RepositoriesView is the repositories the daemon works in, as legion state reports them
// (INFRA-4401 A6): Live, one entry for each repository the project's live records name — the
// records of the state's own read, so the list and the issues beside it come from one snapshot —
// WithoutWebhookApp, each of those that Dispatch's webhook App is not known to be installed on,
// with why, and Caches, the repository caches of repositories no live record names, each kept until
// its RetainedUntil (contract 32). All three are never null on the wire, Live sorted by each
// repository's lowercased <owner>/<name>, WithoutWebhookApp in Live's order and Caches as the
// runtime lists them. A repository is served once GitHub answered that both role Apps are installed
// on it, whatever names it, so no entry is reported as a project's default or as refused for want
// of a listing in Dispatch.
//
// WithoutWebhookApp is the block's one report of Dispatch's webhook App, and no Live entry carries
// a copy of it. It keeps the shape contract 152 gave it for every caller: an operator's `legion
// state` states no contract and asks from no pod, so the route serves it this block whatever
// binary it is, and a `legion state` of 152 reads its webhook App lines from this list alone. A
// body without the key, as a daemon before contract 43 serves, decodes nil.
//
// narrowed is set on the copy the state route serves a caller below shaping.go's
// repositoriesLiveContract (api's withoutRepositoriesLive). A plugin from 152 to 189 reads the
// block with the schema of contract 152, which requires `owners`, `mapped`, `refused` and
// `withoutWebhookApp` beside `caches` and knows no `live`, and one below 152 with an earlier schema
// that requires them too, so it would refuse the whole state for the block this contract writes,
// which lacks the first three. A plugin from 193 on reads every key of the block as optional
// (main's #3659), and it is served the older block all the same. MarshalJSON writes that one body
// in the shape contract 152 gave the block, from these same entries (at152), rather than this
// block with keys taken out, since no part of it is a block that schema parses.
//
// appsHidden is set on the copy the route serves a caller below shaping.go's
// repositoryAppsContract (api's withoutRepositoryApps): the strict reader at 46 and 48 knows no
// `apps` on an entry of `mapped` or `refused` and refuses the whole body for it, so at152 leaves
// the key off every entry of that older block. Every such caller is below repositoriesLiveContract
// too, so the flag is read by at152 alone, and the block this contract writes carries `apps`
// wherever an entry holds it.
type RepositoriesView struct {
	Live              []LiveRepositoryView `json:"live"`
	WithoutWebhookApp []WebhookAppGapView  `json:"withoutWebhookApp"`
	Caches            []CacheView          `json:"caches"`
	narrowed          bool
	appsHidden        bool
}

// LiveRepositoryView is one repository a live record names: Repo, the name the records keep it
// under (GitHub's spelling, as the record holds it); ServedAs, the other name of its configured
// pair (`repository_renames`) where the rename rule serves it under that one, absent otherwise;
// and, from what GitHub last answered for the name it is served under, Apps, each role App's
// installation on it, absent until GitHub answered both reads; ReadError, why GitHub's last read
// did not name it — a refusal such as a 404, or a read that did not answer — absent once a read
// named it; and, under the Kubernetes runtime, Cache, its repository cache once the runtime has
// made one (absent before, and under tmux). What Dispatch answered of its webhook App is in the
// block's WithoutWebhookApp alone.
type LiveRepositoryView struct {
	Repo      string                `json:"repo"`
	ServedAs  string                `json:"servedAs,omitempty"`
	Apps      *AppInstallationsView `json:"apps,omitempty"`
	ReadError string                `json:"readError,omitempty"`
	Cache     *CacheView            `json:"cache,omitempty"`
}

// NotInstalled is the sentence naming each role App GitHub answered is not installed on the name r
// is served under (servedName), in the words the daemon refuses an admission with
// (appauth.NotInstalledOn): "the review App is not installed on acme/gadgets", or both Apps named
// in one sentence. It is "" while GitHub has not answered both reads, and where it answered both
// installed.
func (r LiveRepositoryView) NotInstalled() string {
	if r.Apps == nil {
		return ""
	}
	var missing []appauth.AppRole
	if !r.Apps.Implement {
		missing = append(missing, appauth.Implement)
	}
	if !r.Apps.Review {
		missing = append(missing, appauth.Review)
	}
	if len(missing) == 0 {
		return ""
	}
	return appauth.NotInstalledOn(missing, r.servedName())
}

func (r LiveRepositoryView) servedName() string { return cmp.Or(r.ServedAs, r.Repo) }

// AppInstallationsView is each role App's installation on one repository, which is what decides
// whether a project can work there at all (INFRA-2543 R6): the implement App a worker pushes and
// opens pull requests with, and the review App a reviewer approves with. It is a field rather
// than a sentence a reader must parse out of a reason, because it is the answer an operator and a
// plugin both ask of a repository, and the daemon holds it for every repository it has read.
type AppInstallationsView struct {
	Implement bool `json:"implement"`
	Review    bool `json:"review"`
}

// CacheView is a repository cache as the Kubernetes runtime shows it: its repository and Sandbox;
// its state — starting, cloning, ready, failing with the kubelet's reason, or refused, naming the
// Service of its name that is not its own and why — and, while its pod is Ready behind its own
// Service, its address; from its last health read (the runtime's minute tick) the default
// branch's head, when it last fetched GitHub and the bytes it serves, or why its /healthz could not
// be read; and, for a repository no live record names any more, until when it is kept (contract
// 32).
type CacheView struct {
	Repo          string    `json:"repo"`
	Sandbox       string    `json:"sandbox"`
	State         string    `json:"state"`
	Reason        string    `json:"reason,omitempty"`
	Ready         bool      `json:"ready"`
	Address       string    `json:"address,omitempty"`
	Head          string    `json:"head,omitempty"`
	LastFetchAt   time.Time `json:"lastFetchAt,omitzero"`
	Bytes         int64     `json:"bytes,omitzero"`
	HealthError   string    `json:"healthError,omitempty"`
	RetainedUntil time.Time `json:"retainedUntil,omitzero"`
}

// MarshalJSON keeps the three lists arrays on the wire, and writes the block in contract 152's
// shape on the copy the route narrows for a caller below repositoriesLiveContract (narrowed,
// at152).
func (r RepositoriesView) MarshalJSON() ([]byte, error) {
	if r.narrowed {
		return json.Marshal(r.at152())
	}
	type wire RepositoriesView
	out := wire(r)
	if out.Live == nil {
		out.Live = []LiveRepositoryView{}
	}
	if out.WithoutWebhookApp == nil {
		out.WithoutWebhookApp = []WebhookAppGapView{}
	}
	if out.Caches == nil {
		out.Caches = []CacheView{}
	}
	return json.Marshal(out)
}

type repositoriesAt152 struct {
	Owners            []string                 `json:"owners"`
	Mapped            []servedRepositoryAt152  `json:"mapped"`
	Refused           []refusedRepositoryAt152 `json:"refused"`
	WithoutWebhookApp []WebhookAppGapView      `json:"withoutWebhookApp"`
	Caches            []CacheView              `json:"caches"`
}

type servedRepositoryAt152 struct {
	Repo    string                `json:"repo"`
	Default bool                  `json:"default"`
	Apps    *AppInstallationsView `json:"apps,omitempty"`
	Cache   *CacheView            `json:"cache,omitempty"`
}

type refusedRepositoryAt152 struct {
	Repo   string                `json:"repo"`
	Reason string                `json:"reason"`
	Apps   *AppInstallationsView `json:"apps,omitempty"`
}

// WebhookAppGapView is an entry of `withoutWebhookApp`, in the shape contract 152 gave it and this
// contract keeps: a live repository Dispatch's webhook App is not known to be installed on, under
// the name the records keep it under, with why (not installed, the check failed, or Dispatch does
// not answer the check). The daemon works it all the same.
type WebhookAppGapView struct {
	Repo   string `json:"repo"`
	Reason string `json:"reason"`
}

const notAnsweredAt152 = "GitHub has not answered for it yet"

func (r RepositoriesView) at152() repositoriesAt152 {
	block := repositoriesAt152{
		Owners: []string{}, Mapped: []servedRepositoryAt152{}, Refused: []refusedRepositoryAt152{},
		WithoutWebhookApp: r.WithoutWebhookApp, Caches: r.Caches,
	}
	if block.WithoutWebhookApp == nil {
		block.WithoutWebhookApp = []WebhookAppGapView{}
	}
	if block.Caches == nil {
		block.Caches = []CacheView{}
	}
	for _, repo := range r.Live {
		apps := repo.Apps
		if r.appsHidden {
			apps = nil
		}
		if repo.Apps != nil && repo.Apps.Implement && repo.Apps.Review {
			served := repo.servedName()
			owner, _, _ := strings.Cut(served, "/")
			block.Owners = append(block.Owners, strings.ToLower(owner))
			block.Mapped = append(block.Mapped, servedRepositoryAt152{Repo: served, Apps: apps, Cache: repo.Cache})
			continue
		}
		reason := cmp.Or(repo.ReadError, repo.NotInstalled(), notAnsweredAt152)
		block.Refused = append(block.Refused, refusedRepositoryAt152{Repo: repo.Repo, Reason: reason, Apps: apps})
	}
	slices.Sort(block.Owners)
	block.Owners = slices.Compact(block.Owners)
	slices.SortStableFunc(block.Mapped, func(a, b servedRepositoryAt152) int {
		return cmp.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo))
	})
	return block
}

// CapabilityState is one row of that report. Status is "present", "unchecked", "withheld",
// "decided" or "open" (the probe's own table also prints "missing" and "reported", which never
// reach the state); Detail is the row's evidence whatever the status; Decision is the operator's
// reason on a decided row; ConfigLine is, on an open deployment row, the legion.yaml line that
// records a decision (`capabilities.decided.<name>: "<reason>"`); an open live row has none.
// Source is, on a deployment row, "configuration" (what legion.yaml alone decides), "boot" (what
// boot measured) or "caches" (what the repository caches' last health reads said of their room,
// served without the word to a caller whose stated contract, else its pod's lowest, is below
// cachesSourceContract: withoutUnadmittedCapabilitySources); absent on every other row.
type CapabilityState struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Detail     string `json:"detail"`
	Decision   string `json:"decision,omitempty"`
	ConfigLine string `json:"configLine,omitempty"`
	Source     string `json:"source,omitempty"`
}

// CapabilityStatesOf is report as the state shows it, row for row.
func CapabilityStatesOf(report []capabilities.State) []CapabilityState {
	states := make([]CapabilityState, len(report))
	for i, row := range report {
		states[i] = CapabilityState{Name: string(row.Name), Status: row.Status, Detail: row.Detail, Decision: row.Decision, ConfigLine: row.ConfigLine, Source: string(row.Source)}
	}
	return states
}

// ControllerLocator is the record of the session registered as the project's controller: the
// runtime the daemon runs under, the session, and when it registered. External is true for both
// launches, a wire constant since contract 4: the operator's controller has no process the daemon
// can address, and the daemon's own (`controller: daemon`) is a claim whose process the operator
// routes and the claims list show, as any claim's. The operator's is alive while the Envoy listener
// names that session as the controller role's holder within the liveness window
// (`controller.Prober`).
type ControllerLocator struct {
	Runtime        string    `json:"runtime"`
	External       bool      `json:"external"`
	SessionID      string    `json:"sessionId"`
	RegisteredAt   time.Time `json:"registeredAt"`
	PluginContract int       `json:"pluginContract"`
}

// ControllerLocatorOf is record as the state shows it under the runtime runtimeName names: the
// registered session's external record, or nil while no session holds the current capability.
func ControllerLocatorOf(runtimeName string, record controller.Record) *ControllerLocator {
	if !record.Registered() {
		return nil
	}
	return &ControllerLocator{Runtime: runtimeName, External: true, SessionID: record.Session, RegisteredAt: record.RegisteredAt, PluginContract: record.PluginContract}
}

// AgentSecretsLoginView is the daemon's own agent-secrets token login's current status
// (cipher.Client.LoginStatus): State is one of "none" (no login has finished yet), "issued",
// or "failed" (the latest login won no credential). Never a key, a token, a launcher credential, or
// why a login failed — those live only in the daemon's process memory and its log.
type AgentSecretsLoginView struct {
	State string `json:"state"`
}

// DispatchCredentialView is the daemon's Dispatch credential under dispatch_token_broker, as the
// state shows it: Session, the session of the daemon's own project (`legion-daemon:<project>`,
// dispatch.DaemonSession), which the secrets broker grants a token of and every write of the
// daemon's names, on an issue of any project (dispatch.WritesAs); TransitionLaunches, the
// launches since the daemon's boot that carried the transition token of
// dispatch_token_transition_file, and LastTransitionLaunchAt, when the latest of them was sent,
// null before the first; and LiveLaunchesWithDispatchToken, the live launches whose start carried a
// Dispatch token, whichever daemon started them (sandbox.Runtime.DispatchTokens). A deployment
// removes dispatch_token_transition_file once that count is zero and complete: a pod started before
// the setting holds the shared token while a generation started with it runs. LiveLaunchesComplete
// is whether the count holds the current generation of every claim (sandbox.DispatchTokens'
// Complete): a restarted daemon learns an earlier daemon's generations only as it reads each claim
// it adopted, so the count can read low until this is true. It can be true for a short time while
// a process its claim has let go still holds a token, between a relaunch's start and the earlier
// process's stop or after a daemon stopped in the middle of a launch, until the claim's next launch
// stops it. A pointer, so a caller below the entry that added it is served no key
// (withoutLiveLaunchesComplete). Never a token.
type DispatchCredentialView struct {
	Session                       string     `json:"session"`
	TransitionLaunches            int        `json:"transitionLaunches"`
	LastTransitionLaunchAt        *time.Time `json:"lastTransitionLaunchAt"`
	LiveLaunchesWithDispatchToken int        `json:"liveLaunchesWithDispatchToken"`
	LiveLaunchesComplete          *bool      `json:"liveLaunchesComplete,omitempty"`
}

// MarshalJSON keeps `issues` an object and `pendingStatusWrites`, `heldOutboxRows`,
// `strandedClaims`, `wakesWaiting`, `capabilities` and `consumers` arrays on the wire: a nil Go map
// or slice is `null`, which the plugin's reader refuses. The exceptions are the three keys a
// contract band hides from a caller below it, `wakesWaiting`, `claimsToRefresh` and
// `intakeGiveUps`: such a body carries no key of that name at all, and is marshaled through a
// value whose own field of that name shadows the embedded one. Admission.MarshalJSON hides `trees`
// and `held`, the two keys of its own block a downgrade hides, with `omitzero` on those fields
// instead. The optional keys need none of this: `controllerLocator`, `agentSecretsLogin`, `paused`
// and `lastPause` are pointers with `omitempty`, absent wherever the state holds none, which is
// how a band hides them too (withoutPause).
//
// One shadow type carries the three keys, and its fields are pointers. `omitempty` leaves out a
// nil pointer, and a pointer at a value writes that value whatever it holds: `[]` for the empty
// `wakesWaiting` every other body carries, `0` for the `claimsToRefresh` of a drained lane, two
// empty lists for the `intakeGiveUps` of an intake with none open. A `[]WakeWaiting` field could
// not write the empty array, since an empty slice is what `omitempty` drops, so the pointer is
// what lets one type serve every key — each field set when its key is not hidden and left nil
// when it is — rather than a struct per set of flags. The bands compose, so a caller below
// wakesWaitingContract (53) is below claimsToRefreshContract (73) and intakeGiveUpsContract (228)
// as well and is served none of the three.
//
// A body that hides none of them is marshaled through the embedded value alone. The shadow's own
// fields are declared after the embedded one, so encoding/json writes a key that comes from them
// after every other key of the body, and the fixtures under `packages/contracts/fixtures/daemon-api`
// pin bodies that hide nothing: marshaling those through the shadow would move those keys to the
// end of each pinned body.
func (s State) MarshalJSON() ([]byte, error) {
	type wire State
	out := wire(s)
	if out.Issues == nil {
		out.Issues = map[string]Issue{}
	}
	if out.PendingStatusWrites == nil {
		out.PendingStatusWrites = []PendingStatusWrite{}
	}
	if out.HeldOutboxRows == nil {
		out.HeldOutboxRows = []HeldOutboxRow{}
	}
	if out.StrandedClaims == nil {
		out.StrandedClaims = []StrandedClaim{}
	}
	if out.Capabilities == nil {
		out.Capabilities = []CapabilityState{}
	}
	if out.Consumers == nil {
		out.Consumers = []ConsumerLagView{}
	}
	if out.WakesWaiting == nil {
		out.WakesWaiting = []WakeWaiting{}
	}
	if !s.wakesWaitingHidden && !s.claimsToRefreshHidden && !s.intakeGiveUpsHidden {
		return json.Marshal(out)
	}
	shadow := struct {
		wire
		WakesWaiting    *[]WakeWaiting     `json:"wakesWaiting,omitempty"`
		ClaimsToRefresh *int               `json:"claimsToRefresh,omitempty"`
		IntakeGiveUps   *IntakeGiveUpsView `json:"intakeGiveUps,omitempty"`
	}{wire: out}
	if !s.wakesWaitingHidden {
		shadow.WakesWaiting = &shadow.wire.WakesWaiting
	}
	if !s.claimsToRefreshHidden {
		shadow.ClaimsToRefresh = &shadow.wire.ClaimsToRefresh
	}
	if !s.intakeGiveUpsHidden {
		shadow.IntakeGiveUps = &shadow.wire.IntakeGiveUps
	}
	return json.Marshal(shadow)
}

// DaemonInfo is the running daemon itself: which project it coordinates, the schema its store is
// migrated to, its boot history, and the state event its snapshot reflects.
type DaemonInfo struct {
	Project       string    `json:"project"`
	SchemaVersion int       `json:"schemaVersion"`
	Boots         int       `json:"boots"`
	FirstBootAt   time.Time `json:"firstBootAt"`
	StartedAt     time.Time `json:"startedAt"`
	StateSeq      *int64    `json:"stateSeq,omitempty"`
	StateID       string    `json:"stateId,omitempty"`
	StateRun      string    `json:"stateRun,omitempty"`
}

// ContractView is the mark of the serving-down: the contract this body was built at and the
// contract it was shaped to (`contract`, contract 75). Daemon is DaemonAPIVersion, what this
// binary declares and serves; Caller is the contract the answer was shaped to. From contract 193
// on, Caller is written for every caller. A caller served this daemon's own shape — the
// operator's `legion state --json`, a tmux pane, a pod whose claims record no contract, a
// caller that states this contract or a higher one — is told DaemonAPIVersion, which is the
// contract whose shape it gets. Before 193 the daemon left Caller off for such a caller. Now the
// key is in the record of the daemon's own contract (contract-shapes.json), so that record does
// not change when a later contract lands above it and serves such a caller a body below the
// daemon's own, which carries the key. The two stand beside the daemon's own block rather than
// inside it, because the second number is the caller's and no fact of the daemon.
//
// The mark rides under the contract that decided the record (shaping.go's recordFieldsContract),
// so a caller below that contract is served no `contract` key at all (withoutContractMark): a
// key added to a body served down is exactly what the serving-down exists to prevent, since the
// plugin that body is shaped for reads the state with a strict schema and would refuse the whole
// of it for one key it does not name. Such a caller is told nothing of it here; the daemon's own
// log says it, one line per band (shaping.go's stateNarrowings).
type ContractView struct {
	Daemon int `json:"daemon"`
	Caller int `json:"caller"`
}

type FlowAdmission struct {
	Holds        bool                 `json:"holds"`
	Repositories []record.FlowReading `json:"repositories"`
	Runs         []record.FlowRun     `json:"runs"`
	Entries      []record.FlowEntry   `json:"entries"`
	beforeLimit  bool
}

func (f FlowAdmission) MarshalJSON() ([]byte, error) {
	if !f.beforeLimit {
		type wire FlowAdmission
		if f.Entries == nil {
			f.Entries = []record.FlowEntry{}
		}
		return json.Marshal(wire(f))
	}
	type repository struct {
		Repo      string   `json:"repo"`
		InFlight  int      `json:"inFlight"`
		Delivered int      `json:"delivered"`
		Reasons   []string `json:"reasons"`
	}
	rows := make([]repository, len(f.Repositories))
	for i, r := range f.Repositories {
		rows[i] = repository{r.Repo, r.InFlight, r.Delivered, r.Reasons}
	}
	return json.Marshal(struct {
		Repositories []repository     `json:"repositories"`
		Runs         []record.FlowRun `json:"runs"`
	}{rows, f.Runs})
}

// Admission is the issue cap and the issues under it, in Dispatch rank order. Concurrency is
// capped on issues, never on workers, so there is no worker queue here.
type Admission struct {
	Cap         int                `json:"cap"`
	Flow        *FlowAdmission     `json:"flow,omitempty"`
	P0Holders   *int               `json:"p0Holders,omitempty"`
	P0Bound     *P0BoundView       `json:"p0Bound,omitempty"`
	Active      []string           `json:"active"`
	Waiting     []string           `json:"waiting"`
	Trees       []string           `json:"trees,omitzero"`
	Blocked     []BlockedIssue     `json:"blocked"`
	Held        []HeldIssue        `json:"held,omitzero"`
	Rank        *AdmissionRankView `json:"rank,omitempty"`
	Slots       *SlotsReading      `json:"slots,omitempty"`
	treesHidden bool
	heldHidden  bool
}

// AdmissionRankView is the same rank object the admission pass publishes.
type AdmissionRankView = record.AdmissionRank

// BlockedIssue is one issue of Blocked and the issues it waits on that are not done. It is
// record.BlockedIssue: the state's `blocked` and a tick controller notice's are the same list
// read two ways, and the row is declared once, under both.
type BlockedIssue = record.BlockedIssue

// HeldIssue is one issue of Held: the issue, the one word for why nothing of it runs, and the
// issues that hold it where there are any. It is record.HeldIssue, as BlockedIssue is
// record.BlockedIssue: the state's `admission.held` and the controller tick's notice are the
// same list read two ways, and the row is declared once, under both.
type HeldIssue = record.HeldIssue

// SlotsReading is the state's reading of the slots in use. It is record.SlotsReading, as
// BlockedIssue is record.BlockedIssue: the state's `admission.slots` and a tick controller
// notice's `slots` are one reading read two ways, and it is declared once, under both.
type SlotsReading = record.SlotsReading

// MarshalJSON keeps `active`, `waiting`, `trees`, `blocked` and `held` arrays on the wire, empty
// rather than `null` — except on an admission whose trees are hidden, which carries no `trees`
// key at all, and one whose held list is hidden, which carries no `held`. Those two keys are
// tagged `omitzero`, so a nil slice writes no key and an empty one writes `[]`: a hidden list
// is left nil here and every other list is filled, which is the whole of the rule. The keys
// keep their place in the object, because they are written from the fields they are declared
// on and from nowhere else.
//
// A caller below treeContract is below heldContract too and is served both strips at once; a
// caller served the held strip alone is the reader of a contract between the two. Every golden
// body of this repository is compared byte for byte, so a key written anywhere but on its own
// field would rewrite them all.
func (a Admission) MarshalJSON() ([]byte, error) {
	type wire Admission
	out := wire(a)
	if out.Active == nil {
		out.Active = []string{}
	}
	if out.Waiting == nil {
		out.Waiting = []string{}
	}
	if out.Blocked == nil {
		out.Blocked = []BlockedIssue{}
	}
	if a.treesHidden {
		out.Trees = nil
	} else if out.Trees == nil {
		out.Trees = []string{}
	}
	if a.heldHidden {
		out.Held = nil
	} else if out.Held == nil {
		out.Held = []HeldIssue{}
	}
	return json.Marshal(out)
}

// AdmissionOf serves the block blockers.AdmissionOf builds, field for field, including rank.
// The state route adds `p0Bound` from its own read (P0BoundStateTx). The event does not carry it.
func AdmissionOf(block record.AdmissionBlock) Admission {
	p0Holders := block.P0Holders
	return Admission{Cap: block.Cap, P0Holders: &p0Holders, Active: block.Active, Waiting: block.Waiting,
		Trees: block.Trees, Blocked: block.Blocked, Held: block.Held, Rank: &block.Rank}
}

type Issue struct {
	Key                   string                         `json:"key"`
	Generation            uint64                         `json:"generation"`
	Phase                 phase.Phase                    `json:"phase"`
	StepRole              string                         `json:"stepRole,omitempty"`
	Status                string                         `json:"status"`
	Tree                  string                         `json:"tree,omitempty"`
	Rank                  string                         `json:"rank,omitempty"`
	RootRank              string                         `json:"rootRank,omitempty"`
	TreeRuns              *bool                          `json:"treeRuns,omitempty"`
	Repo                  string                         `json:"repo,omitempty"`
	DefaultBranch         string                         `json:"defaultBranch,omitempty"`
	RepoBefore            string                         `json:"repoBefore,omitempty"`
	RepoCorrectedAt       *time.Time                     `json:"repoCorrectedAt,omitempty"`
	RepoChangePending     string                         `json:"repoChangePending,omitempty"`
	RepoChangeReason      string                         `json:"repoChangeReason,omitempty"`
	HoldReason            string                         `json:"holdReason,omitempty"`
	HeldFrom              string                         `json:"heldFrom,omitempty"`
	LingerUntil           *time.Time                     `json:"lingerUntil,omitempty"`
	Ancestry              []string                       `json:"ancestry,omitempty"`
	Architect             *ClaimView                     `json:"architect,omitempty"`
	Priority              *PriorityView                  `json:"priority,omitempty"`
	ResolvedPriority      *PriorityView                  `json:"resolvedPriority,omitempty"`
	PriorityFrom          string                         `json:"priorityFrom,omitempty"`
	Workers               map[claim.Role]PhaseView       `json:"workers"`
	Claims                map[claim.Token]IssueClaimView `json:"claims,omitempty"`
	PullRequest           *PullRequestView               `json:"pullRequest,omitempty"`
	PullRequests          []SetPullRequestView           `json:"pullRequests,omitempty"`
	DesignGate            *GateView                      `json:"designGate,omitempty"`
	GatedSteps            []GatedStepView                `json:"gatedSteps,omitempty"`
	Slot                  *SlotView                      `json:"slot,omitempty"`
	WaitingLine           *WaitingLineView               `json:"waitingLine,omitempty"`
	Why                   *WhyView                       `json:"why,omitempty"`
	WaitingOn             *WaitingOnView                 `json:"waitingOn,omitempty"`
	Check                 *CheckView                     `json:"check,omitempty"`
	ProductionChecks      []CheckView                    `json:"productionChecks,omitempty"`
	MergeWait             *MergeWaitView                 `json:"mergeWait,omitempty"`
	MemoryGroup           string                         `json:"memoryGroup,omitempty"`
	MemoryDrawMode        string                         `json:"memoryDrawMode,omitempty"`
	MemoryDrawnAt         *time.Time                     `json:"memoryDrawnAt,omitempty"`
	PhaseEntry            int64                          `json:"phaseEntry,omitempty"`
	GivenEntry            int64                          `json:"givenEntry,omitempty"`
	PhaseEntryRole        claim.Role                     `json:"phaseEntryRole,omitempty"`
	EntryQueuedAt         *time.Time                     `json:"entryQueuedAt,omitempty"`
	EntryConfirmedAt      *time.Time                     `json:"entryConfirmedAt,omitempty"`
	ArchitectStalls       []record.ArchitectStallArm     `json:"architectStalls,omitempty"`
	TreeMovedAt           *time.Time                     `json:"treeMovedAt,omitempty"`
	QuietHours            *float64                       `json:"quietHours,omitempty"`
	Assignments           []AssignmentView               `json:"assignments,omitempty"`
	PodHold               *PodHoldView                   `json:"podHold,omitempty"`
	CloseWait             *CloseWaitView                 `json:"closeWait,omitempty"`
	BranchRefused         *BranchRefusedView             `json:"branchRefused,omitempty"`
	ClaimLeft             *ClaimLeftView                 `json:"claimLeft,omitempty"`
	CompletionPhase       phase.Phase                    `json:"completionPhase,omitempty"`
	CompletionRetroReport *bool                          `json:"completionRetroReport,omitempty"`
	Waits                 []*WaitView                    `json:"waits,omitempty"`
	SubmittedReviews      []SubmittedReviewView          `json:"submittedReviews,omitempty"`
	StartWaitsForPod      []StartWaitView                `json:"startWaitsForPod,omitempty"`
	startWaitsHidden      bool
	Tasks                 []TaskView             `json:"tasks,omitempty"`
	PodReleaseRecords     *PodReleaseRecordsView `json:"podReleaseRecords,omitempty"`
}

// TaskView is where a task stands, what its current step waits for, and its own pull request and
// counts. A task whose rejoin or return the verifying of the task that merges holds (a passed task,
// or a running one that waited for its attestation) waits for that verifying: Wait is "verifying"
// and WaitsFor names that task (AgentStepView.Task). A task that has
// not started names no place, and a branch only once one was given to it.
// Needs is empty when it has none. Claim is the token of the claim that works the task's current
// step: the claim its open run names, else the claim its start takes (record.StepRunClaim). It is
// not Agent's where the step is of another role than its agent's own (record.PlaceAgents), and a
// worker finds the task of its own step by it (packages/pi-shared/src/handoff-record.ts, stepCopy).
//
// PhaseEntry, GivenEntry and PhaseEntryRole are the task's own phase entry (contract
// 20261214073354): the entry the role of the task's running step stands on, the entry Claim's
// claim was last given of that role (supervise.Claim.GivenEntryOf), and that role, which is the
// role of the step's open run, else of the step. The entry is the one the start of the open run
// raised (record.Run.Entry), and for the architect, which works the owner's acceptance and runs no
// step of its own, the entry of its own phases row (record.ArchitectRow). The daemon sends the
// work of each task's entry to its own claim (admit's phaseWorkersOf), so a reader tells each
// task's worker holding its work from one the daemon has still to reach. All three are absent for
// a task that is not among the issue's running steps (record.RunningOf): one not started, waiting,
// passed, done, left or stopped, and one whose step still waits (its agent, its join); for a held
// task; and for every task of a held issue, where no work is sent. PhaseEntryRole is present on
// each other running task, with either number absent where it is 0, as api.Issue's are; a caller
// below that contract is served the tasks without the three (withoutPhaseEntryRole).
type TaskView struct {
	ID             string           `json:"id"`
	State          string           `json:"state"`
	Needs          []string         `json:"needs"`
	Kind           string           `json:"kind,omitempty"`
	Phase          string           `json:"phase,omitempty"`
	Branch         string           `json:"branch,omitempty"`
	Position       int              `json:"position,omitempty"`
	Role           string           `json:"role,omitempty"`
	Agent          string           `json:"agent,omitempty"`
	Claim          claim.Token      `json:"claim,omitempty"`
	PhaseEntry     int64            `json:"phaseEntry,omitempty"`
	GivenEntry     int64            `json:"givenEntry,omitempty"`
	PhaseEntryRole claim.Role       `json:"phaseEntryRole,omitempty"`
	HoldReason     string           `json:"holdReason,omitempty"`
	StoppedReason  string           `json:"stoppedReason,omitempty"`
	Wait           string           `json:"wait,omitempty"`
	WaitsFor       *AgentStepView   `json:"waitsFor,omitempty"`
	PullRequest    *PullRequestView `json:"pullRequest,omitempty"`
	MergeWait      *MergeWaitView   `json:"mergeWait,omitempty"`
	Counts         TaskCountsView   `json:"counts"`
}

// AgentStepView names the agent a task waits for and its delivered step, if it has one. For a task
// that waits for a verifying (Wait "verifying") it names no agent, and Task is the task whose
// verifying holds it, the task that merges.
type AgentStepView struct {
	Agent    string `json:"agent,omitempty"`
	Task     string `json:"task,omitempty"`
	Position int    `json:"position,omitempty"`
}

// TaskCountsView holds a task's passes through its steps.
type TaskCountsView struct {
	Pass        int `json:"pass"`
	roundsShown bool
}

// MarshalJSON writes the `rounds` stand-in on the one body that carries it and leaves the key off
// every other, as PhaseView.MarshalJSON does.
func (c TaskCountsView) MarshalJSON() ([]byte, error) {
	type wire TaskCountsView
	if !c.roundsShown {
		return json.Marshal(wire(c))
	}
	return json.Marshal(struct {
		wire
		Rounds int `json:"rounds"`
	}{wire: wire(c), Rounds: roundsStandIn})
}

// BranchRefusedView is a branch row refused for good, as the state shows it (record.BranchRefusal):
// the outbox row, what it wrote (`create` or `move`), the refusal's kind, the row's error as the
// row kept it, and when it was refused.
type BranchRefusedView struct {
	Row    int64              `json:"row"`
	Write  record.BranchWrite `json:"write"`
	Kind   string             `json:"kind"`
	Reason string             `json:"reason"`
	At     time.Time          `json:"at"`
}

// PodHoldView is one pod's standing hold as the state shows it (store.PodHold): Reason, the idle
// rule's own name for what holds the pod (workflow.IdleHold's String, as the daemon's hold
// records and its per-pass log line spell it); FirstAt, the first pass of the streak; At, its
// newest pass, so a reader tells a streak the passes still read from one whose passes stopped,
// since a streak stays standing until the next pass of its pod ends it; and Detail, what that one
// word leaves out (the kinds a background-work hold's session reported), cut to its first
// podHoldDetailChars characters, and absent where the record holds none.
type PodHoldView struct {
	Reason  string    `json:"reason"`
	FirstAt time.Time `json:"firstAt"`
	At      time.Time `json:"at"`
	Detail  string    `json:"detail,omitempty"`
}

const podHoldDetailChars = 200

// PodHoldViewOf is hold as the state shows it, its detail cut to its first podHoldDetailChars
// characters. A character is a rune, so a cut never splits one.
func PodHoldViewOf(hold store.PodHold) *PodHoldView {
	detail, chars := hold.Detail, 0
	for at := range detail {
		if chars == podHoldDetailChars {
			detail = detail[:at]
			break
		}
		chars++
	}
	return &PodHoldView{Reason: hold.Reason, FirstAt: hold.FirstAt, At: hold.At, Detail: detail}
}

// CloseWaitView is what an issue's close waits for, as the state shows it (record.StoredWait):
// since when the issue waits (the merge's time, absent before a merge), each issue beneath it in
// the workflow and each open child Dispatch holds, each pull request of its set that holds the
// close (the pull-requests entry, dispatch://INFRA-5910 D4), each check of its Verification
// document with no pass, its production check where it holds the close, each reported defect, the
// count of the next changes the issue has started, the checks a person must approve and a read of
// the checks that does not count. Each item says since when it stands. An issue in retro or
// merging, or held from either, carries only its reported defects, `nextChanges` and `since` where
// set: nothing else of the close is read before the merge. No plugin code reads a member of it, so
// none is enumerated: each word is the daemon's own, as close-wait.md writes it.
type CloseWaitView struct {
	Since            *time.Time                 `json:"since,omitempty"`
	Beneath          []CloseWaitIssueView       `json:"beneath,omitempty"`
	OpenChildren     []CloseWaitIssueView       `json:"openChildren,omitempty"`
	PullRequests     []CloseWaitPullRequestView `json:"pullRequests,omitempty"`
	Checks           []CloseWaitCheckView       `json:"checks,omitempty"`
	Production       *CloseWaitProductionView   `json:"production,omitempty"`
	ProductionChecks []CloseWaitProductionView  `json:"productionChecks,omitempty"`
	Defects          []CloseWaitDefectView      `json:"defects,omitempty"`
	NextChanges      int                        `json:"nextChanges"`
	Unapproved       *CloseWaitUnapprovedView   `json:"unapproved,omitempty"`
	Unread           *CloseWaitUnreadView       `json:"unread,omitempty"`
}

// CloseWaitIssueView is an issue the close waits for, with its status (record.WaitIssue).
type CloseWaitIssueView struct {
	Key    string    `json:"key"`
	Status string    `json:"status"`
	Since  time.Time `json:"since"`
}

// CloseWaitPullRequestView is a pull request of the issue's set that holds its close: its
// repository and number, as the issue's link names them, why it holds the close (`open`, `unread`,
// `unserved` or `unreadable`, record.PullRequestHold) and since when (record.WaitPullRequest).
type CloseWaitPullRequestView struct {
	Repo   string    `json:"repo"`
	Number int       `json:"number"`
	Hold   string    `json:"hold"`
	Since  time.Time `json:"since"`
}

// CloseWaitCheckView is a check with no pass: its block id, its `when`, and Dispatch's answer and
// reason (record.WaitCheck).
type CloseWaitCheckView struct {
	ID     string    `json:"id"`
	When   string    `json:"when"`
	Answer string    `json:"answer"`
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since"`
}

// CloseWaitProductionView is the production check where it holds the close: its state as the
// close reads it, its generation and merge commit, and its outcome or its next look
// (record.WaitProduction).
type CloseWaitProductionView struct {
	State      string     `json:"state"`
	Generation uint64     `json:"generation"`
	Merge      string     `json:"merge,omitempty"`
	OpenedAt   *time.Time `json:"openedAt,omitempty"`
	Outcome    string     `json:"outcome,omitempty"`
	NextLookAt *time.Time `json:"nextLookAt,omitempty"`
	Since      time.Time  `json:"since"`
}

// CloseWaitDefectView is a reported defect that holds the close: its id as the decimal string of
// the number the stored wait holds (record.WaitReason.ID); its kind, the role that reported it,
// its text, the head it was seen at and the check it names, where it names one
// (record.WaitReason).
type CloseWaitDefectView struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	Role  string    `json:"role,omitempty"`
	Text  string    `json:"text"`
	Head  string    `json:"head,omitempty"`
	Check string    `json:"check,omitempty"`
	Since time.Time `json:"since"`
}

// CloseWaitUnapprovedView names each check changed since the approved Verification document,
// which a person must approve (record.WaitUnapproved).
type CloseWaitUnapprovedView struct {
	Checks []string  `json:"checks,omitempty"`
	Since  time.Time `json:"since"`
}

// CloseWaitUnreadView says the newest read of the checks does not count, and why
// (record.WaitUnread).
type CloseWaitUnreadView struct {
	Cause string    `json:"cause"`
	Since time.Time `json:"since"`
}

// ClaimLeftView is a claim release's entry of why it left the issue's Dispatch claim
// (record.ClaimLeft): Holder, the holder Dispatch named (`<kind>:<id>`), absent where it named none
// (reason `unread`, and a read Dispatch refused); Reason, one word of record.ClaimLeftReasons; and
// At, the executor's clock when its row left the claim, which dates the entry, since a reader takes
// the claim's current holder from Dispatch.
type ClaimLeftView struct {
	Holder string                 `json:"holder,omitempty"`
	Reason record.ClaimLeftReason `json:"reason"`
	At     time.Time              `json:"at"`
}

// ClaimLeftViewOf is left as the state shows it, its time in UTC; nil for no entry.
func ClaimLeftViewOf(left *record.ClaimLeft) *ClaimLeftView {
	if left == nil {
		return nil
	}
	return &ClaimLeftView{Holder: left.Holder, Reason: left.Reason, At: left.At.UTC()}
}

// AssignmentView is one experiment's answer for an issue as the state shows it
// (record.Assignment): the name the project declares the experiment under, the arm the draw gave
// the unit, the mode in force at that draw, the instant of it, and the group the arm set (Plan,
// `owner` or `default`), as the draw recorded it.
//
// Variant and Mode ride the wire whatever they hold, the empty string included, and DrawnAt is
// absent where the row holds none: a hand-over settles a child at no arm for an experiment the
// tree it left held no row for, and that row — an empty variant, an empty mode and no instant —
// is how a reader tells a unit settled at no arm from a unit never drawn, which is no row at all.
// Carried, the record's mark of such a row, is no part of the view: what a reader of the state
// measures is the arm the unit ran under, and a carried row names the arm as a drawn one does.
// Plan is the immutable group drawn, absent where the arm named none. OwnerPlanSelected marks a
// default draw for which a first step selected an owner's plan in any generation of the issue.
type AssignmentView struct {
	Experiment        string     `json:"experiment"`
	Variant           string     `json:"variant"`
	Mode              string     `json:"mode"`
	DrawnAt           *time.Time `json:"drawnAt,omitempty"`
	Plan              string     `json:"plan,omitempty"`
	OwnerPlanSelected bool       `json:"ownerPlanSelected,omitempty"`
}

// WaitingOnView is what a root in awaiting_person waits on from a person: record.WaitingOnView,
// which declares its fields. An answered root then stands in admission's waiting line as well,
// within its band of Dispatch's delivery rank, among the issues whose work came back, oldest
// first, until the pass that resumes it (record.Waiting). The state's `waitingOn` and a state
// event's are the same value read two ways (record.ObservationOf), and the view is declared once,
// under both.
type WaitingOnView = record.WaitingOnView

// PriorityView is a Dispatch priority on this wire, as Dispatch sends one: its number, 0 for P0
// to 3 for P3, or null for none (record.Priority). A field of it is a pointer with `omitempty`,
// so a view that carries the field says null for none, and a body served a caller below the
// contract that added it carries no key at all.
type PriorityView record.Priority

// MarshalJSON writes the priority's number, or null for none (record.Priority.Level).
func (p PriorityView) MarshalJSON() ([]byte, error) {
	return json.Marshal(record.Priority(p).Level())
}

// UnmarshalJSON reads the number back, 0 for P0 to 3 for P3; null reads as none
// (record.DecodePriority).
func (p *PriorityView) UnmarshalJSON(data []byte) error {
	priority, read, err := record.DecodePriority(data)
	if err != nil {
		return err
	}
	if !read {
		return fmt.Errorf("priority %s is no priority Dispatch sends", data)
	}
	*p = PriorityView(priority)
	return nil
}

// IssueClaimView identifies one claim independently of the role it currently holds.
type IssueClaimView struct {
	Role  claim.Role `json:"role"`
	Claim ClaimView  `json:"claim"`
}

// MarshalJSON keeps `workers` an object on the wire for an issue that has no worker yet, and leaves
// `startWaitsForPod` off the copy served a caller below startWaitsForPodContract (startWaitsHidden).
func (i Issue) MarshalJSON() ([]byte, error) {
	type wire Issue
	out := wire(i)
	if out.Workers == nil {
		out.Workers = map[claim.Role]PhaseView{}
	}
	if i.startWaitsHidden {
		out.StartWaitsForPod = nil
	}
	return json.Marshal(out)
}

// ClaimView is one role claim as the record holds it: the session its agent registered as, where
// it is in its life (`supervise.ClaimState`), its locator, and the capability report its session
// sent on a `claims/ready` of its own while it ran (LEGION-663, INFRA-927). The locator is the
// runtime's own nested shape —
// `{"runtime":"tmux","claim":…,"incarnation":…,"tmux":{"window":…,"pane":…}}` or the `sandbox`
// member for a pod — marshalled by the standard library from `runtime.Locator`; the process
// incarnation lives there and in the capability report's `incarnation`, which is the reporting
// process's: a reader compares it with `locator.incarnation` to tell the running process's report
// from a predecessor's. A socket path never appears in the view. A claim with no process (queued,
// suspended, failed, retired) has no locator; a claim whose session has not reported, or whose
// role never reports (the controller), has no capabilities. A claim whose agent has stepped —
// begun a turn, or made a call the daemon's stream saw — carries that step too (StepView), and a
// claim the daemon holds a failure record for carries why it failed (ClaimFailureView).
type ClaimView struct {
	Session            string                 `json:"session"`
	State              string                 `json:"state"`
	Locator            *runtime.Locator       `json:"locator,omitempty"`
	Capabilities       *CapabilityReportView  `json:"capabilities,omitempty"`
	ServingGeneration  uint64                 `json:"servingGeneration,omitempty"`
	PluginContract     int                    `json:"pluginContract"`
	UpdateRound        string                 `json:"updateRound,omitempty"`
	UpdateHead         string                 `json:"updateHead,omitempty"`
	UpdateReasons      string                 `json:"updateReasons,omitempty"`
	UpdateState        UpdateState            `json:"updateState,omitempty"`
	LastTurnStart      *time.Time             `json:"lastTurnStart,omitempty"`
	LastTurnEnd        *time.Time             `json:"lastTurnEnd,omitempty"`
	LastDeathCause     string                 `json:"lastDeathCause,omitempty"`
	LastDeathAt        *time.Time             `json:"lastDeathAt,omitempty"`
	LastStartFailure   string                 `json:"lastStartFailure,omitempty"`
	LastStartFailureAt *time.Time             `json:"lastStartFailureAt,omitempty"`
	LastReady          *time.Time             `json:"lastReady,omitempty"`
	ProviderErrorRun   int                    `json:"providerErrorRun,omitempty"`
	PendingTask        *PendingTaskView       `json:"pendingTask,omitempty"`
	Step               *StepView              `json:"step,omitempty"`
	Wake               *WakeView              `json:"wake,omitempty"`
	Failure            *ClaimFailureView      `json:"failure,omitempty"`
	PendingCause       supervise.FailureCause `json:"pendingCause,omitempty"`
	LeakCheckCause     string                 `json:"leakCheckCause,omitempty"`
	LaunchProfile      string                 `json:"launchProfile,omitempty"`
}

// ClaimFailureView is the failure record a claim carries as a claim view shows it: Cause is the
// one word the site that failed the claim chose (supervise.FailureCause), Detail the sentence
// that site wrote beside it (supervise.Claim.Failure), At the moment it failed and Attempts the
// four counts it failed with (supervise.Budgets), which the limits in `settings` are read
// against. At is absent for a claim whose record carries no moment, which is every failure the
// migration that added the columns backfilled.
//
// A claim carries the record until it is given another run, because that is what clears it: the
// retry clears the cause with the counts it names and the launch of that run clears it again
// (supervise's retry and launchNow). A claim an operator retired after it failed carries it
// still, which is what lets an agent reading a retired claim say why it is there, and a claim
// that never failed carries none of it.
type ClaimFailureView struct {
	Cause    supervise.FailureCause `json:"cause"`
	Detail   string                 `json:"detail"`
	At       *time.Time             `json:"at,omitempty"`
	Attempts BudgetsView            `json:"attempts"`
}

// FailureViewOf is c's failure record as a claim view shows it, and nil for a claim the daemon
// holds no cause and sentence for, so no such claim carries the key. It is keyed on the record
// rather than on the claim's state: the state says where the claim is now, and the record says
// what the daemon last recorded about it, which outlives a retirement.
//
// Both the cause and the sentence are read, because an image rolled back and forward again can
// leave the one without the other. The release before this one clears `failure` at every launch
// and names `failure_cause` and `failed_at` in no statement (its upsert), so a claim it
// relaunched carries a cause and no sentence, and serving that would say a working claim failed.
// Keying on both loses nothing correct: every live `fail` writes a sentence, and the migration
// backfills only the rows that hold one. The one state it cannot tell apart is a claim that
// failed again under the older daemon, which wrote the new sentence and left the cause and the
// moment of the failure before it: the record then reads with an earlier failure's cause beside
// a later failure's sentence, and nothing in the row says so.
func FailureViewOf(c supervise.Claim) *ClaimFailureView {
	if c.FailureCause == "" || c.Failure == "" {
		return nil
	}
	return &ClaimFailureView{
		Cause:    c.FailureCause,
		Detail:   c.Failure,
		At:       instant(c.FailedAt),
		Attempts: BudgetsViewOf(c.Budgets),
	}
}

// PendingTaskView is the task a claim holds as a claim view shows it (supervise.Delivery),
// reduced to the five facts a reader of an agent surface decides on: that one is held, which the
// key's own presence says; Phase, the issue phase it was queued for, empty for a task of no
// phase (an operator's own, an architect's); QueuedAt, when it was queued; and SendFailures with
// LastSendError, how many sends of it came back without reaching a turn and the error the last
// of them failed with, each absent for a task no send has failed for.
//
// The task's own text is never here. The operator routes serve it whole (DeliveryView), and what
// an agent decides on is that a worker holds a task and has held it since a moment it can read,
// not the prose another seat was sent: a sibling's task text on this surface would be a second
// copy of the workflow's own words, served to every reader of the state.
type PendingTaskView struct {
	Phase         phase.Phase `json:"phase,omitempty"`
	QueuedAt      time.Time   `json:"queuedAt"`
	SendFailures  int         `json:"sendFailures,omitempty"`
	LastSendError string      `json:"lastSendError,omitempty"`
}

// PendingTaskViewOf is d as a claim view shows it, and nil for a claim holding no task, so no
// such claim carries the key.
func PendingTaskViewOf(d *supervise.Delivery) *PendingTaskView {
	if d == nil {
		return nil
	}
	return &PendingTaskView{
		Phase:         d.Phase,
		QueuedAt:      d.QueuedAt,
		SendFailures:  d.SendFailures,
		LastSendError: d.LastSendError,
	}
}

// ClaimViewOf is c as every agent surface shows it: the one place a claim record becomes the
// view `read_record` and `read_state` carry, so what those surfaces serve of a claim is decided
// here and nowhere else (ClaimRecordFields names the decision for each field of the record). The
// capability report is not of the claim — it is what the claim's session last reported — so its
// caller sets it beside this.
func ClaimViewOf(c supervise.Claim) ClaimView {
	return ClaimView{
		Session:            c.Session,
		State:              string(c.State),
		Locator:            c.Locator,
		ServingGeneration:  c.ServingGeneration,
		PluginContract:     c.PluginContract,
		UpdateRound:        c.UpdateRound,
		UpdateHead:         c.UpdateHead,
		UpdateReasons:      c.UpdateReasons,
		ProviderErrorRun:   c.ProviderErrorRun,
		LaunchProfile:      c.LaunchProfile,
		PendingTask:        PendingTaskViewOf(c.Pending),
		Step:               StepViewOf(c.Step),
		LastTurnStart:      instant(c.LastTurnStart),
		LastTurnEnd:        instant(c.LastTurnEnd),
		LastReady:          instant(c.LastReady),
		LastDeathCause:     c.LastDeathCause,
		LastDeathAt:        instant(c.LastDeathAt),
		LastStartFailure:   c.LastStartFailure,
		LastStartFailureAt: instant(c.LastStartFailureAt),
		Failure:            FailureViewOf(c),
		PendingCause:       c.PendingCause,
		LeakCheckCause:     c.LeakCheckCause,
	}
}

// StepView is the claim's step record as a claim view shows it (supervise.StepRecord): when the
// daemon last saw the claim's agent step, when the turn that step belongs to began, and the call
// the agent is in. It is what says a worker mid-turn is still moving, so the stall backstop and
// an operator read the same record.
//
// The call's arguments are never here: their length and an eight-byte fingerprint of them stand
// for them, because a shell command routinely holds a credential and this record reaches every
// surface an operator reads (supervise.StepRecord). Every field is absent where the record holds
// nothing for it: a claim whose turn has begun and whose agent has called nothing carries
// `turnStartedAt` alone; a call still open carries `startedAt` and no `endedAt`, which is the
// shape a stalled turn leaves behind; `argsBytes` and `argsHash` are absent for a call the
// daemon saw no arguments of.
type StepView struct {
	At            *time.Time `json:"at,omitempty"`
	TurnStartedAt *time.Time `json:"turnStartedAt,omitempty"`
	Tool          string     `json:"tool,omitempty"`
	CallID        string     `json:"callId,omitempty"`
	ArgsBytes     int        `json:"argsBytes,omitempty"`
	ArgsHash      string     `json:"argsHash,omitempty"`
	StartedAt     *time.Time `json:"startedAt,omitempty"`
	EndedAt       *time.Time `json:"endedAt,omitempty"`
}

// StepViewOf is step as a claim view shows it, and nil for the zero record — a claim whose agent
// has neither begun a turn nor made a call the daemon saw — so no such claim carries the key.
func StepViewOf(step supervise.StepRecord) *StepView {
	if step == (supervise.StepRecord{}) {
		return nil
	}
	return &StepView{
		At:            instant(step.At),
		TurnStartedAt: instant(step.TurnStartedAt),
		Tool:          step.Tool,
		CallID:        step.CallID,
		ArgsBytes:     step.ArgsBytes,
		ArgsHash:      step.ArgsHash,
		StartedAt:     instant(step.StartedAt),
		EndedAt:       instant(step.EndedAt),
	}
}

// CapabilityReportView is one session's capability report as the state shows it: when the session
// measured, the incarnation of the process that reported, the live rows it proved (OK) and the
// rows it did not, each with the fact its check found (Open). OK and Open are never null.
type CapabilityReportView struct {
	MeasuredAt  time.Time       `json:"measuredAt"`
	Incarnation string          `json:"incarnation"`
	OK          []string        `json:"ok"`
	Open        []CapabilityGap `json:"open"`
}

// CapabilityGap is one live row a session's check failed, with the fact the check found.
type CapabilityGap struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// CapabilityReportViewOf is report as the state shows it: its rows partitioned into the names that
// passed and the gaps that did not, each side in the report's (Table) order.
func CapabilityReportViewOf(report capabilities.Report) *CapabilityReportView {
	view := &CapabilityReportView{
		MeasuredAt:  report.MeasuredAt,
		Incarnation: report.Locator.Incarnation,
		OK:          []string{},
		Open:        []CapabilityGap{},
	}
	for _, row := range report.Rows {
		if row.OK {
			view.OK = append(view.OK, string(row.Name))
		} else {
			view.Open = append(view.Open, CapabilityGap{Name: string(row.Name), Detail: row.Detail})
		}
	}
	return view
}

// StartWaitView is one start that waits for its issue's pod (Issue.StartWaitsForPod): the role of the
// start's step and the token of the claim it acts on, which the outbox starts when the pod is
// replaced (record.SuperviseRequest.ClaimOf). The role alone does not name it, since a second agent of the role
// names its own claim (ClaimNameInIssue says why).
//
// asRole is set on each entry of the copy the state route serves a caller below startWaitTokenContract
// (withoutStartWaitTokens): that caller reads the list as the roles of the starts, a list of
// strings, and MarshalJSON writes such an entry as its role alone.
type StartWaitView struct {
	Role   claim.Role  `json:"role"`
	Token  claim.Token `json:"token"`
	asRole bool
}

// MarshalJSON writes the entry as an object of its role and its token, and as its role alone on the
// copy served a caller below startWaitTokenContract (asRole).
func (v StartWaitView) MarshalJSON() ([]byte, error) {
	if v.asRole {
		return json.Marshal(v.Role)
	}
	type wire StartWaitView
	return json.Marshal(wire(v))
}

// UnmarshalJSON reads an entry in either shape a daemon serves it: the object of its role and its
// token, and the role alone, read as the start of that role with no token. A daemon below
// startWaitTokenContract, such as the release before it after a rollback, serves the role alone, and
// `legion state` decodes that daemon's whole state into State, so an entry read only as an object
// would fail the whole decode.
func (v *StartWaitView) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var role claim.Role
		if err := json.Unmarshal(data, &role); err != nil {
			return err
		}
		*v = StartWaitView{Role: role}
		return nil
	}
	type wire StartWaitView
	return json.Unmarshal(data, (*wire)(v))
}

// PhaseView is one phase worker's claim, the handoff of its current phase — the commit its
// completion reported, the Dispatch handoff record it named — and the two counts the phase
// carries: the passes it has made through its stretch of the workflow, which every backward move
// counts one of, and the counts of the moves back, by kind, that made those passes.
type PhaseView struct {
	Claim         ClaimView          `json:"claim"`
	HandoffCommit string             `json:"handoffCommit,omitempty"`
	HandoffRecord *HandoffRecordView `json:"handoffRecord,omitempty"`
	Pass          int                `json:"pass"`
	BackwardMoves map[string]int     `json:"backwardMoves,omitempty"`
	passHidden    bool
	roundsShown   bool
}

// MarshalJSON leaves `pass` off the one body whose reader knows no such key, and writes it on
// every other, exactly as CheckView.MarshalJSON leaves off `role`: that body is marshalled
// through a value whose own zero `pass` field, being `omitempty`, shadows the embedded one and so
// is written by nothing. The shadowing field is the whole mechanism, and the embedded `pass` is
// left as the phase counted it. It writes the `rounds` stand-in on the body of a caller below
// noRoundCountContract alone (roundsShown).
func (p PhaseView) MarshalJSON() ([]byte, error) {
	type wire PhaseView
	out := wire(p)
	var rounds *int
	if p.roundsShown {
		standIn := roundsStandIn
		rounds = &standIn
	}
	if p.passHidden {
		return json.Marshal(struct {
			wire
			Pass   int  `json:"pass,omitempty"`
			Rounds *int `json:"rounds,omitempty"`
		}{wire: out, Rounds: rounds})
	}
	return json.Marshal(struct {
		wire
		Rounds *int `json:"rounds,omitempty"`
	}{wire: out, Rounds: rounds})
}

// HandoffRecordView is the Dispatch handoff record a worker's completion of its current
// file-backed phase named: the record's id, and its version among its phase's records, which
// `dispatch handoff-read --issue <KEY> --phase <word> --version <n>` reads.
type HandoffRecordView struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

// PullRequestView is a pull request of the issue as the daemon observes it from GitHub: on the
// issue the task's own pull request, else the newest open one of its set (Issue.PullRequest), and
// under Issue.PullRequests each pull request of that set.
// ReviewDecision is the latest review round's decision for this pull
// request (changes_requested or approved), the one the workflow ends the round on when the
// reviewer completes: for the issue's own pull request, its task's own (record.Store.PullRequestsOf),
// the decision on the reviewer's row; for a pull request the issue links that is not its own, the
// decision it holds itself (record.PullRequest.ReviewDecision, dispatch://INFRA-5910 D6); and none
// for another pull request on its task's branch that the issue does not link, which no round
// reviews. It stays until a newer deciding review replaces it, GitHub dismisses that review (but a
// request for changes while the step waits for attestation, below), a push leaves a linked pull
// request's decision on other code than its head, the next round opens, or a new generation clears
// it. A push or a reopen that brings the pull request to the head of a review submitted on it,
// which a review copied from another pull request at the head it left held back, puts that review's
// decision in its place, none for a review GitHub dismissed. While a step waits for attestation, a
// dismissed approval goes at once, and a dismissed request for changes stays so the reviewer's
// handoff can still be recorded, until the step leaves that wait. A request for changes can stay
// through implementing and testing, and an approval through retro and later phases.
// State is whether the pull request is open, merged, or closed unmerged, always one of the three:
// a merged issue waits in verifying for the checks of its goal and for the issues beneath it, a
// root for the rest of its tree (workflow's closeMerged), so an operator reads the merge here
// rather than guessing at it.
// MergeState is GitHub's own merge state for the head, in GitHub's lowercase spelling, as the
// daemon's last read of the pull request found it (record.PullRequest.MergeState); absent until
// that read has run. It is what says whether GitHub would merge the head now ("clean") or holds
// it on a check or a review the repository requires ("blocked").
// No CI verdict is shown: a CI result moves no issue, so the daemon keeps none
// (dispatch://INFRA-714/spec R1), and GitHub's own merge state is what says whether a check the
// repository requires holds the head.
type PullRequestView struct {
	Repo             string `json:"repo"`
	Number           int    `json:"number"`
	Head             string `json:"head"`
	State            string `json:"state"`
	MergeState       string `json:"mergeState,omitempty"`
	ReviewDecision   string `json:"reviewDecision,omitempty"`
	fixAttemptsShown bool
}

// MarshalJSON writes `fixAttempts` on the bodies that carry its stand-in, and leaves the key off
// every other, which is how State.MarshalJSON leaves off `wakesWaiting` and `claimsToRefresh`:
// the key is written by a field of the outer value rather than by one of the view, so no body
// this contract writes can carry it. The outer value holds one pointer per stand-in, filled
// where the view's flag is set and nil elsewhere, so a later stand-in is one more pointer and
// one more flag.
func (p PullRequestView) MarshalJSON() ([]byte, error) {
	type wire PullRequestView
	out := struct {
		wire
		FixAttempts *int `json:"fixAttempts,omitempty"`
	}{wire: wire(p)}
	if p.fixAttemptsShown {
		standIn := fixAttemptsStandIn
		out.FixAttempts = &standIn
	}
	return json.Marshal(out)
}

// SetPullRequestView is one pull request of the issue's set as Issue.PullRequests serves it: the
// PullRequestView every pull request of the state is, and two keys of the set's own. Task is the
// task of the issue's plan whose branch the pull request is on in the issue's repository
// (record.PullRequest.Task), its own pull request or another of it, and absent for a pull request
// the issue links that is on no task's branch and for each pull request of an issue with no plan
// rows. Linked is whether the issue links the pull request in Dispatch (record.PullRequest.Linked).
type SetPullRequestView struct {
	PullRequestView
	Task   string `json:"task,omitempty"`
	Linked bool   `json:"linked"`
}

// MarshalJSON writes the keys of the PullRequestView and the two of the set beside them, which the
// embedded view's own MarshalJSON, promoted, would leave off. It writes no `fixAttempts`: a caller
// below the contract that took that key off the view is below the entry that added
// `pullRequests` too, and is served no pull request of the set (withoutPullRequests).
func (p SetPullRequestView) MarshalJSON() ([]byte, error) {
	type wire PullRequestView
	return json.Marshal(struct {
		wire
		Task   string `json:"task,omitempty"`
		Linked bool   `json:"linked"`
	}{wire: wire(p.PullRequestView), Task: p.Task, Linked: p.Linked})
}

// GateView is the design gate: the spec document, the version Dispatch currently holds, and the
// version a human approved. ApprovedVersion is nil until someone approves one. With a Dispatch that
// sends no digest verdict the gate is open exactly when it equals CurrentVersion; with one that
// does, the gate can stand open with ApprovedVersion below CurrentVersion, where Dispatch reports
// that approval current for the latest version (dispatch://INFRA-6065, R1 and R5), so a reader of
// whether the gate is open reads the step's status in GatedSteps, not these two numbers. A spec
// step that stands open on an ancestor's approval (dispatch://INFRA-3320, R1) holds the version its
// root registered there, which no person approved: the step's entry in GatedSteps reads
// `open_on_basis` and names that approval.
type GateView struct {
	ArtifactID      string `json:"artifactId"`
	CurrentVersion  int    `json:"currentVersion"`
	ApprovedVersion *int   `json:"approvedVersion"`
}

// GatedStepStatus is where one step of a tree's design gate (record.TreeSteps) stands, as the
// issue's gate records say it: the six answers a record can give.
type GatedStepStatus string

const (
	// GatedStepUnregistered is a step the deployment gates that the issue holds no gate record
	// for: its architect has registered no document for that step, and the step holds the tree's
	// work until it does.
	GatedStepUnregistered GatedStepStatus = "unregistered"
	// GatedStepWaiting is a registered step whose current document version no person has reviewed:
	// the approval or the changes request it records, if any, is of a version below the current
	// one, which a newer version of the document left behind, and no digest verdict of Dispatch
	// reports that approval current for it. It waits on a person.
	GatedStepWaiting GatedStepStatus = "waiting"
	// GatedStepApproved is a step whose approval by a person stands for its current document
	// version, which lets the tree's work past the step: an approval of that version, or, with a
	// Dispatch that sends a digest verdict, an approval of an older version (ApprovedVersion below
	// CurrentVersion) that Dispatch reports current for it (dispatch://INFRA-6065, R1 and R5). It is
	// the standing the daemon last told (record.ToldStanding), so a step whose newer version owes
	// Dispatch's digest keeps the word until the digest settles it.
	GatedStepApproved GatedStepStatus = "approved"
	// GatedStepChangesRequested is a step whose reviewer asked for changes at its current document
	// version, which the architect was told of; ChangesReason carries the reason the reviewer gave.
	GatedStepChangesRequested GatedStepStatus = "changes_requested"
	// GatedStepOpenOnBasis is a step that stands open on an ancestor's approval
	// (record.DesignGate.OnBasis): its root's architect registered the current version of the
	// root's document on a person's approval of the ancestor's document, which Basis names, and
	// no person approved the root's own version. It lets the tree's work past the step as an
	// approval does, and is no person's approval of the root.
	GatedStepOpenOnBasis GatedStepStatus = "open_on_basis"
	// GatedStepPendingOnBasis is a step that waits, closed, on an ancestor's open approval request
	// (record.DesignGate.PendingOnBasis), which Basis names with its ask id: the person's approval
	// of that version opens the step, and the step asks for no approval of the root's own.
	GatedStepPendingOnBasis GatedStepStatus = "pending_on_basis"
)

// GatedStepView is one step of a tree's design gate (record.TreeSteps) as its root stands in it:
// the step, the document its architect registered for the step, that document's current version,
// the version a person approved, where the step stands and, for a step whose reviewer asked for
// changes, the reason they gave. A step nobody has registered carries no document, no version and
// no approval. A step `approved` can carry an ApprovedVersion below its CurrentVersion, where
// Dispatch reports that approval current for the current version (GatedStepApproved). A step open
// on an ancestor's approval carries the root's version registered as its ApprovedVersion, which the
// planner reads as the version its tree works from, and Basis beside it says that no person
// approved that version; a step pending on an ancestor's request carries the version a person
// approved of the root's own document, if any, and Basis names the request.
type GatedStepView struct {
	Step            record.DesignStep `json:"step"`
	ArtifactID      string            `json:"artifactId,omitempty"`
	CurrentVersion  int               `json:"currentVersion,omitempty"`
	ApprovedVersion *int              `json:"approvedVersion"`
	Status          GatedStepStatus   `json:"status"`
	ChangesReason   string            `json:"changesReason,omitempty"`
	Basis           *GatedStepBasis   `json:"basis,omitempty"`
}

// GatedStepBasis is the ancestor's approval a step stands open on, or the ancestor's open approval
// request it waits on (record.GateBasis): the ancestor issue, its document and a version of it. For
// an approval, Version is the ancestor's latest version when the root registered, whose approval by
// a person Dispatch reported standing then: the version that person approved, or, with a Dispatch
// that sends a digest verdict, a later one Dispatch reported that approval current for
// (dispatch://INFRA-6065, R5), so it names no version a person approved; who gave the approval as
// Dispatch names an actor and Dispatch's time of it, where Dispatch gave one, ride beside it. For a
// request, Version is the version the request asks a person to approve, beside its ask id. It is
// present only on a step whose status is GatedStepOpenOnBasis or GatedStepPendingOnBasis.
type GatedStepBasis struct {
	Issue      string     `json:"issue"`
	ArtifactID string     `json:"artifactId"`
	Version    int        `json:"version"`
	Approver   string     `json:"approver,omitempty"`
	ApprovedAt *time.Time `json:"approvedAt,omitempty"`
	AskID      string     `json:"askId,omitempty"`
}

func gatedStepBasisOf(basis record.GateBasis) *GatedStepBasis {
	view := &GatedStepBasis{Issue: basis.Issue, ArtifactID: basis.ArtifactID, Version: basis.Version, Approver: basis.Approver,
		ApprovedAt: instant(basis.Approval.At)}
	if basis.Pending != nil {
		view.AskID = basis.Pending.Ask
	}
	return view
}

// GatedStepViewsOf is steps, the design-gate steps one tree is gated on (record.TreeSteps), as
// its root stands in them: gates are that issue's gate rows by step (record.Store.GatesOf), and
// the answer is one entry for each step, in the order steps names them, never nil.
//
// The entries are the tree's steps and not the issue's rows. A row of a step the deployment no
// longer gates stays in the record — a deployment that gates that step again reads its true
// state — and appears in no entry here, because it holds no work: every reader of the gate asks
// the tree's steps (classify.DesignGatesOpen). A criteria row the architect registered beside a
// deployment that gates spec and not criteria is one of the tree's steps, because it holds the
// work, so the caller passes record.TreeSteps' answer and the row is an entry. A step with no row
// is the other direction, and is answered unregistered: it holds the tree's work, so a reader must
// see it.
//
// A step on an ancestor's basis is read before the person's review, so a step a basis opened is
// never answered `approved`, the word for a person's approval, and a step waiting on the
// ancestor's request never `waiting`, which would send its architect to ask a person for an
// approval of its own (dispatch://INFRA-3320, R2).
//
// A step reads open by the standing the daemon last told (record.ToldStanding), the standing its
// architect and its tree were told, rather than by the rule the work it holds reads
// (record.GateOpen): with a Dispatch that sends a digest verdict, a newer version that owes its
// digest holds the work while the told standing stays as it was, so the step keeps the word it
// was last told, `approved` or `open_on_basis`, until the digest settles it (dispatch://INFRA-6065,
// R3). With a Dispatch that sends none the two are one rule.
func GatedStepViewsOf(steps []record.DesignStep, gates map[record.DesignStep]record.DesignGate) []GatedStepView {
	views := make([]GatedStepView, 0, len(steps))
	for _, step := range steps {
		gate, registered := gates[step]
		if !registered {
			views = append(views, GatedStepView{Step: step, Status: GatedStepUnregistered})
			continue
		}
		view := GatedStepView{
			Step:            step,
			ArtifactID:      gate.ArtifactID,
			CurrentVersion:  gate.LatestVersion,
			ApprovedVersion: gate.ApprovedVersion,
			Status:          GatedStepWaiting,
		}
		switch {
		case gate.PendingOnBasis():
			view.Status, view.Basis = GatedStepPendingOnBasis, gatedStepBasisOf(*gate.Basis)
		case gate.OnBasis() && record.ToldStanding(gate):
			view.Status, view.Basis = GatedStepOpenOnBasis, gatedStepBasisOf(*gate.Basis)
		case record.ToldStanding(gate):
			view.Status = GatedStepApproved
		case gate.ToldChangesVersion != nil && *gate.ToldChangesVersion == gate.LatestVersion:
			view.Status, view.ChangesReason = GatedStepChangesRequested, gate.ToldChangesReason
		}
		views = append(views, view)
	}
	return views
}

// SlotView is the admission slot the issue occupies and when it took it, and what the issue is
// doing with it: its holder state (record.HolderState, the word `admission.slots` counts it
// under) and when it entered that state, absent where the record holds no such time.
type SlotView struct {
	Index      int        `json:"index"`
	AdmittedAt time.Time  `json:"admittedAt"`
	State      string     `json:"state,omitempty"`
	Since      *time.Time `json:"since,omitempty"`
}

// WaitingLineField is the name `waitingLine` carries on the wire, read from here by a test that
// looks for the field rather than repeating the string.
const WaitingLineField = "waitingLine"

// MergeWaitField is the name `mergeWait` carries on the wire, read from here by the tests that
// look for the field rather than repeating the string.
const MergeWaitField = "mergeWait"

// WaitingLineView is the issue's place in `admission.waiting`, where 1 is first in the line,
// and the length of that list at this read, beside the waiting line's own fields for a program
// that acts on the line rather than reading Reason: which part the issue waits in and why
// (record.LinePart and record.LineKind), whether it already holds an admission slot, and
// when its work came back or its own board rank and tree key if it has not started. For a member
// the last decision ranks, current or not, PartPlace and PartLength count within the same band
// and part.
// The view says where the issue stands. `admission.blocked` names what holds it.
//
// Every field beside Place and Length is omitempty, for two readers at once: a member carries
// the fields of its own part alone, so a returned member's body names no rank and a starting
// member's no `since`; and the strip that serves a caller below the contract these fields
// arrive in empties them from a view it still serves Place and Length on, which must leave no
// field of theirs on the wire.
type WaitingLineView struct {
	Place      int           `json:"place"`
	Length     int           `json:"length"`
	Part       string        `json:"part,omitempty"`
	Kind       string        `json:"kind,omitempty"`
	PartPlace  int           `json:"partPlace,omitempty"`
	PartLength int           `json:"partLength,omitempty"`
	HoldsSlot  *bool         `json:"holdsSlot,omitempty"`
	Since      *time.Time    `json:"since,omitempty"`
	OwnRank    string        `json:"ownRank,omitempty"`
	RootKey    string        `json:"rootKey,omitempty"`
	Priority   *PriorityView `json:"priority,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	WaitingOn  string        `json:"waitingOn,omitempty"`

	LegacyRootRank string `json:"-"`
	showRootRank   bool
}

// MarshalJSON restores rootRank only for callers that predate its removal.
func (v WaitingLineView) MarshalJSON() ([]byte, error) {
	type wire WaitingLineView
	if !v.showRootRank {
		return json.Marshal(wire(v))
	}
	return json.Marshal(struct {
		wire
		RootRank string `json:"rootRank,omitempty"`
	}{wire(v), v.LegacyRootRank})
}

// WhyView is one rendered answer for an issue that is not working now: State, one of the four
// words below, and Reason, the sentence that says why. The projection reads the four states in
// one order over the facts the pass already holds and renders the sentence of whichever holds
// the issue (projection's whyStates), so an issue carries one answer and never two.
type WhyView struct {
	State  WhyState `json:"state"`
	Reason string   `json:"reason"`
}

// WhyState is the word WhyView.State carries, a closed set a reader branches on, so it is a type
// of its own as GatedStepStatus is: a word no daemon writes cannot be put in the field by
// mistake. A word added to it is a change of the wire that the daemon's own contract number
// covers (version.go), since a reader before it parses the four with a strict enum.
type WhyState string

// The four states WhyView.State carries: the issue's claim has stopped (WhyClaimStopped); it waits
// (WhyWaiting): in the admission line, as a merged issue in verifying whose close waits, or as an
// issue of `admission.active` whose next change's start waits for the head of the merge that
// change starts from, the newest merge of the run in the issue's own repository; something holds
// it where it stands (WhyBlocked); or it stands in neither the line nor the work at all
// (WhyUnlisted).
const (
	WhyClaimStopped WhyState = "claim_stopped"
	WhyWaiting      WhyState = "waiting"
	WhyBlocked      WhyState = "blocked"
	WhyUnlisted     WhyState = "unlisted"
)

// TreeMovedAtField and QuietHoursField are the names `treeMovedAt` and `quietHours` carry on the
// wire, read from here by the tests that look for the fields rather than repeating the strings.
// The two are named together because they are served and stripped together: a reader that holds
// one without the other holds half a measure.
const (
	TreeMovedAtField = "treeMovedAt"
	QuietHoursField  = "quietHours"
)

// CheckView is an issue's open production check as the state shows it: the repository, pull
// request and merge commit the check looks for in production (MergeCommit is empty for a pull
// request merged before the daemon recorded merge commits), when it opened, the role that works
// it (Role, the one the check recorded from the project's `production_check` when it opened), how
// many looks that role has taken and whether the latest is still open, what woke the latest look
// (LastWake, absent before the first look wakes), when the next look is due (NextWakeAt), and
// whether the last look has started.
//
// NextWakeAt is the next look's time, whichever names it: the moment the checking agent named for
// itself on a pending report, the retry of a look nobody reported, or — where neither stands —
// the check's own bound, the moment its last look starts. The bound stays readable without a
// field of its own: NextWakeAt is the bound whenever no agent's time is set, OpenedAt is here,
// and `production_check_hours` is in the state's settings.
type CheckView struct {
	Repo        string         `json:"repo"`
	PullRequest int            `json:"pullRequest"`
	MergeCommit string         `json:"mergeCommit"`
	OpenedAt    time.Time      `json:"openedAt"`
	Role        string         `json:"role"`
	Looks       int            `json:"looks"`
	LookOpen    bool           `json:"lookOpen"`
	LastWake    *CheckWakeView `json:"lastWake,omitempty"`
	NextWakeAt  time.Time      `json:"nextWakeAt"`
	Last        bool           `json:"last"`
	roleHidden  bool
}

// MarshalJSON leaves `role` off the one body whose reader knows no such key, and writes it on
// every other, as State.MarshalJSON leaves off `wakesWaiting`: that body is marshalled through a
// value whose own empty `role` field, being `omitempty`, shadows the embedded one and so is
// written by nothing. The shadowing field is the whole mechanism, and the embedded `role`
// is left as the check records it: a second way to the same end would leave a reader free to
// delete the one that works. shaped_answers_test.go reads the key off the wire for a caller
// below the contract (wantStandIns), which fails if it ever comes back.
func (c CheckView) MarshalJSON() ([]byte, error) {
	type wire CheckView
	out := wire(c)
	if c.roleHidden {
		return json.Marshal(struct {
			wire
			Role string `json:"role,omitempty"`
		}{wire: out})
	}
	return json.Marshal(out)
}

// CheckWakeView is what woke a production check's latest look: Kind names the cause (`merge` for
// the look the close opens, `check wake` for one the checking agent's own wake_at or the retry of
// a look nobody reported starts, and `bound` for the last look; a check whose look was woken
// before the daemon stopped reading production can hold one of the causes that are gone), Detail
// the cause's own detail — for `check wake`, the summary the agent's report gave or the retry's
// own words — and At when.
type CheckWakeView struct {
	Kind   string    `json:"kind"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}

// MergeWaitView is what an issue's review round waits on from GitHub. It is present only while
// the round waits on GitHub's merge state for the pull request's head, which is one rule the
// daemon reads everywhere (classify.RoundWaitsOnMergeState, over the issue, its reviewer's row
// and its open pull request): a reviewer's approval stands on the head the pull request is at,
// and the merge state the record holds for that head is not one the issue may advance on. The
// engine reads that same rule to decide whether to read GitHub for the round, so the object is
// on the view exactly for the rounds the daemon is reading for.
//
// It stands for the round waiting for a first answer and for the stuck round alike — both wait on
// GitHub's next answer about the same head — and ToldHead with ToldState say what the architect and
// the reviewer were last told of for it. The reading it is here for is the approval that stands for
// days while GitHub holds the head on a state the issue may not advance on: the merge state alone
// is on the pull request's view, but not when it was read, nor what the round's own wait is.
type MergeWaitView struct {
	WaitsOn       string     `json:"waitsOn"`
	MergeState    string     `json:"mergeState,omitempty"`
	StateReadAt   *time.Time `json:"stateReadAt,omitempty"`
	HeadUpdatedAt *time.Time `json:"headUpdatedAt,omitempty"`
	CheckRuns     int        `json:"checkRuns"`
	ToldHead      string     `json:"toldHead,omitempty"`
	ToldState     string     `json:"toldState,omitempty"`
}

// PendingStatusWrite is a Dispatch-status effect the outbox has not finished, due now or backing off
// after a failed attempt: NextAt is the earliest it can run, and Attempts and LastError say why it
// is still pending. An issue's writes run in the order they were made, so a write waits behind an
// older unfinished one for the same issue, which is listed too; the list runs oldest first, so it
// shows each issue's writes in that order. The payload is intentionally opaque at this boundary:
// the workflow owns its exact effect shape.
type PendingStatusWrite struct {
	Issue     string          `json:"issue"`
	Payload   json.RawMessage `json:"payload"`
	Attempts  int             `json:"attempts"`
	NextAt    time.Time       `json:"nextAt"`
	LastError string          `json:"lastError,omitempty"`
}

// HeldOutboxRow is a due lifecycle effect its issue's lifecycle lane cannot run yet, because
// another lifecycle row of the issue is running: the lane runs an issue's lifecycle rows one at a
// time, in the order they were queued, so a start, a suspend or a workspace removal waits while an
// earlier one of its issue is under a live lease. WaitedSeconds counts from the moment the row
// became due (its next_at), so a retried row's earlier backoffs are not counted as waiting on its
// sibling; WaitsOn is the id of the running row — or, for a role's start fenced behind its issue's
// branch row, that branch row while it runs.
type HeldOutboxRow struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	Issue         string `json:"issue"`
	WaitedSeconds int64  `json:"waitedSeconds"`
	WaitsOn       int64  `json:"waitsOn"`
}

// StrandedClaim is one claim nothing will wake — a worker of its issue's phase, or its tree's
// architect, in a tree that runs — named by its issue, its role and its state; the issue's own
// entry under `issues` carries the rest. Its state, its role and who suspended it say the move
// that brings it back (Move), and that suspender is no field of it: every plugin parses this
// body with the schema of the contract it was built at, and a session whose plugin predates
// INFRA-1048 refuses the whole state over a key it does not know — a daemon that relaunches no
// stale session (spec R10) would break every such pod the moment a claim is stranded. A plugin
// built after it strips the key instead, which loses the field rather than the state, and the
// drift gate in packages/contracts names it at the next golden write. It is served on the
// operator claim routes, which no plugin calls (OperatorClaim.SuspendedBy), so a reader hands
// Move the suspender it holds: the daemon's own boot the claim's (SuspendersOf), `legion state`
// the operator claim list's.
type StrandedClaim struct {
	Issue string     `json:"issue"`
	Role  claim.Role `json:"role"`
	State string     `json:"state"`
}

// Suspenders is who suspended each claim, by the key its issue and role make: the fact a
// stranded claim's move turns on, which the state body does not carry.
type Suspenders map[string]string

// SuspendersOf is who suspended each suspended claim of stranded, as the daemon's own boot reads
// it from the claims themselves. A failed claim carries no suspension.
func SuspendersOf(stranded []supervise.Claim) Suspenders {
	by := make(Suspenders, len(stranded))
	for _, c := range stranded {
		if c.State == supervise.StateSuspended {
			by[strandedKey(c.Issue, c.Role)] = string(c.SuspendedBy)
		}
	}
	return by
}

// SuspendersOfOperatorClaims is who suspended each claim of the operator claim list, the one
// surface that serves it (OperatorClaim.SuspendedBy): how a reader off the daemon, `legion
// state`, names the move of a stranded claim.
func SuspendersOfOperatorClaims(claims []OperatorClaim) Suspenders {
	by := make(Suspenders, len(claims))
	for _, c := range claims {
		by[strandedKey(c.Issue, c.Role)] = c.SuspendedBy
	}
	return by
}

// Of is who suspended c, "" when nobody did or when this lookup does not name it.
func (s Suspenders) Of(c StrandedClaim) string {
	return s[strandedKey(c.Issue, c.Role)]
}

func strandedKey(issue string, role claim.Role) string {
	return issue + " " + string(role)
}

// StrandedMove is the move that brings a stranded claim back (StrandedClaim.Move). Its value is the
// key the boot's `claims nothing will wake` log line lists the claim under.
type StrandedMove string

const (
	StrandedResume           StrandedMove = "resume"
	StrandedSuspendedWorkers StrandedMove = "suspendedWorkers"
	StrandedReleasedNoResume StrandedMove = "releasedNoResume"
	StrandedRetry            StrandedMove = "retry"
	StrandedWorkflowStart    StrandedMove = "needsWorkflowStart"
)

// StrandedMoves is every move, in the order the boot's log line and `legion state` list them.
func StrandedMoves() []StrandedMove {
	return []StrandedMove{StrandedResume, StrandedSuspendedWorkers, StrandedReleasedNoResume, StrandedRetry, StrandedWorkflowStart}
}

// Move is the move that brings c back, given who suspended it (Suspenders.Of, "" for a claim
// nobody suspended or whose suspender the caller cannot read): the one statement of it that the
// boot's log line and `legion state` both group by:
//
//   - StrandedReleasedNoResume, a claim whose idle pod the daemon released and whose wake never
//     brought it back (workflow.Stranded's ten-minute rule): the pod and its disk are gone, so
//     the move is the operator's reading of why the replacement pod never took a turn, not a
//     resume of the claim — a released claim resumes on its next delivery, and the wake that
//     should have resumed it has already been taken.
//   - StrandedResume, a suspended architect: the operator's resume (`legion claims resume`), which
//     a catch-up follows.
//   - StrandedSuspendedWorkers, a suspended phase worker: the move its claim's suspendedBy calls
//     for (the operator claim view): the boot's start once it is marked the daemon's when it was
//     suspended before 0038, the operator's resume when an operator suspended it and it kept its
//     task or its phase start waits, otherwise the operator's delivery of its phase's resume task.
//   - StrandedRetry, a failed architect: the operator's retry (`legion claims retry`), which
//     relaunches its session with fresh budgets, or a new one once supervise's
//     Machine.forgetSession has dropped it, and a catch-up follows.
//   - StrandedWorkflowStart, a failed phase worker: the retry of its held phase — its architect's
//     retry_or_escalate, or the operator's retry (`legion claims retry`, which applies the same
//     retry) — since a failed claim ignores resume and deliver.
//   - StrandedWorkflowStart, a retired claim, whatever its role: its machine ignores resume and
//     deliver, and the operator's retry (`legion claims retry`) reaches its agent as it reaches a
//     failed one (supervise's askedRetry), but the move named is a workflow start. A start of
//     its phase sends it the retry the daemon's own start executor makes of a retired claim, so
//     the move is the act that queues such a start: the architect's retry_or_escalate of a held
//     phase, a transition into the phase, or the tree's close and re-admission for an architect,
//     whose tree's admission is the only workflow start of it.
//
// The retired case is read before every other, because a claim released and then retired keeps
// `suspendedBy: released` on its row and SuspendersOfOperatorClaims copies that value whatever the
// state: read as released, it would name a pod coming back from a wake, and nothing is coming
// back. For the same reason the released case asks for the suspended state itself rather than for
// anything that has not failed.
//
// No move names a claim the project release stopped: workflow.Stranded never lists one, since
// the daemon's next boot starts it, and a resume the operator asked for before that boot would be
// refused while the release holds every start.
func (c StrandedClaim) Move(suspendedBy string) StrandedMove {
	state := supervise.ClaimState(c.State)
	switch {
	case state == supervise.StateRetired:
		return StrandedWorkflowStart
	case state == supervise.StateSuspended && suspendedBy == string(supervise.SuspendedByReleased):
		return StrandedReleasedNoResume
	case state == supervise.StateFailed && c.Role == claim.RoleArchitect:
		return StrandedRetry
	case state == supervise.StateFailed:
		return StrandedWorkflowStart
	case c.Role == claim.RoleArchitect:
		return StrandedResume
	default:
		return StrandedSuspendedWorkers
	}
}

// StrandedClaimsOf is stranded as the state shows it, claim for claim.
func StrandedClaimsOf(stranded []supervise.Claim) []StrandedClaim {
	claims := make([]StrandedClaim, len(stranded))
	for i, c := range stranded {
		claims[i] = StrandedClaim{Issue: c.Issue, Role: c.Role, State: string(c.State)}
	}
	return claims
}

// StrandedByMove is each stranded claim named `<issue> <role>`, grouped by its Move under
// suspended, each group in stranded's order; every move has a group, empty when no claim takes
// it.
func StrandedByMove(stranded []StrandedClaim, suspended Suspenders) map[StrandedMove][]string {
	grouped := make(map[StrandedMove][]string, len(StrandedMoves()))
	for _, move := range StrandedMoves() {
		grouped[move] = []string{}
	}
	for _, c := range stranded {
		move := c.Move(suspended.Of(c))
		grouped[move] = append(grouped[move], strandedKey(c.Issue, c.Role))
	}
	return grouped
}

// ClaimName is a claim of issue on role whose token is token as `legion state`'s pause line names it
// (cmd/legion's pausedSummary, its one caller): the issue, then the claim as a line that has named
// the issue already names it (ClaimNameInIssue). The boot's line and the stranded summary name a
// claim by its issue and role alone (StrandedByMove, which carries no token).
func ClaimName(issue string, role claim.Role, token claim.Token) string {
	return issue + " " + ClaimNameInIssue(role, token)
}

// ClaimNameInIssue is a claim on role whose token is token as a line that has named the claim's issue
// already names it, the rule `legion state`'s pause line and the `why` at claim_stopped name a claim
// by: `<role>` where the token's agent is the role (and for a token no agent spells), and
// `<role> (claim <token>)` for every other claim — the agent of another role's name that holds the
// role for a step, or a second agent of the role such as `implementer-2`. It reads the token's agent
// alone (claim.Token.Cut), never the issue; the token is what `legion claims` takes.
func ClaimNameInIssue(role claim.Role, token claim.Token) string {
	if _, agent, ok := token.Cut(); ok && string(agent) != string(role) {
		return string(role) + " (claim " + string(token) + ")"
	}
	return string(role)
}

// WakeWaiting is one wake the daemon's pacing holds until its turn, as the state names it
// (State.WakesWaiting): the claim it will wake, that claim's issue and role, what kind of wake it
// is, and the pacing's estimate, at the read, of the moment it lets the wake out, as its queues
// stand. A waiting wake holds a place in a queue and no moment of its own. A change to the queues
// or to the pace can move that moment earlier or later, so two reads can name two moments: for
// example, a wake ahead of it in its own queue that leaves moves it earlier, and a wake that joins
// and is let out ahead of it moves it later. The kinds are the three lanes the daemon paces,
// declared once where the machines take their places (supervise.WakeKind) and each named on the
// wire as the line that wake writes names it (supervise's wakeRan, the outbox's):
//
//   - `launch`, a role process the daemon is about to start, held by the claim's machine;
//   - `plugin-refresh`, the relaunch of a process whose plugin speaks an earlier contract than
//     this daemon's, held by the claim's machine too;
//   - `catch-up`, the notice a start writes to an architect already running in place of a launch,
//     which waits on its own outbox row rather than in a machine.
//
// A launch the daemon holds out of the pacing because its claim's launches failed
// launch_failure_limit times within the hour (supervise.WakeLaunchHeld) is no wake of these: it
// holds no place and takes no turn, so the state lists none (PacedWakes), and its claim's view
// names it, due at the moment the hold ends (WakeView).
//
// The project controller's own claim is exempt from the pacing and never waits, so it never
// appears. A wake over a claim whose process still runs appears like any other: it is a wake the
// queue holds, whatever the claim does meanwhile.
type WakeWaiting struct {
	Claim claim.Token        `json:"claim"`
	Issue string             `json:"issue"`
	Role  claim.Role         `json:"role"`
	Kind  supervise.WakeKind `json:"kind"`
	DueAt time.Time          `json:"dueAt"`
}

// WakesWaitingOf is every wake a claim waits on, from both of the places one can wait, in claim
// order: held are the wakes the daemon's machines hold in memory, each as its machine last
// published it (supervise.Machine.WaitingWake) — the launches and the refresh relaunches the
// pacing holds, and the launches held out of it for their claims' failed launches — and queued
// are the wakes that wait on a durable row, which the caller composes from the store — today the
// paced catch-ups (daemon's pacedCatchUps). The two are merged here rather than at either source
// so that one read of the state is one ordered list, whichever lane is holding a wave back: an
// operator or a controller asking whether a wave is still running must not have to know which
// lane each wake of it is in. Each claim's view names its own claim's wake from this list
// (ClaimWakes), and the state's `wakesWaiting` is the part of it the pacing holds (PacedWakes).
//
// The machines are read as the operator's claim listing and the capability report read theirs: a
// reader of every claim never waits on the decision in flight, and reading the wake from the
// published view rather than from a claim's stored state leaves what every other reader of that
// state makes of it untouched. Outside a wave nothing waits, so nothing is allocated while both
// sides are empty; the state's own marshalling is what keeps the empty list an array on the wire
// (State.MarshalJSON). The sort is stable, so two wakes of one claim — a row and a machine's, or
// two rows — keep the order their sources gave them.
func WakesWaitingOf(held []supervise.WaitingWake, queued []WakeWaiting) []WakeWaiting {
	var wakes []WakeWaiting
	for _, w := range held {
		wakes = append(wakes, WakeWaiting{Claim: w.Claim, Issue: w.Issue, Role: w.Role, Kind: w.Kind, DueAt: w.At})
	}
	wakes = append(wakes, queued...)
	slices.SortStableFunc(wakes, func(a, b WakeWaiting) int { return cmp.Compare(a.Claim, b.Claim) })
	return wakes
}

// PacedWakes is wakes less every launch the daemon holds out of the pacing for its claim's failed
// launches (supervise.WakeLaunchHeld): the state's `wakesWaiting`, every wake the pacing holds
// until its turn. A held launch takes no turn and waits for a moment of its own, the hold's end, so
// a role that fails at every start would keep the list from ever emptying, and an empty list is
// what says a wave has gone out; its claim's view names it instead (ClaimWakes). wakes is answered
// as it stands where it holds no held launch, which is every moment outside a hold, so nothing is
// allocated then.
func PacedWakes(wakes []WakeWaiting) []WakeWaiting {
	heldOut := func(w WakeWaiting) bool { return w.Kind == supervise.WakeLaunchHeld }
	if !slices.ContainsFunc(wakes, heldOut) {
		return wakes
	}
	return slices.DeleteFunc(slices.Clone(wakes), heldOut)
}

// ObservedState is the observed view of the state route, the body of
// `GET /legion/v1/state?view=observed` (stateSeqContract's entry): what Dispatch reads of a daemon
// and nothing more. Daemon, Settings and Admission are the full state's own blocks, read in the
// same kind of repeatable-read snapshot: the same DaemonInfo, stateSeq, stateId and stateRun
// included, the same settings, and the same admission block, unfiltered and in the same order, but
// for one key: `slots`, the slots reading (Admission.Slots), which only the full state serves,
// since it is for `legion state` alone and reading it costs the holders' claims and the stranded
// judgement. Issues lists every issue the full state lists, and each carries only the members
// Dispatch observes (ObservedIssue). The route serves it at the caller's contract (shaping.go's
// observedFor).
type ObservedState struct {
	Daemon    DaemonInfo               `json:"daemon"`
	Settings  Settings                 `json:"settings"`
	Admission Admission                `json:"admission"`
	Issues    map[string]ObservedIssue `json:"issues"`
}

// MarshalJSON keeps `issues` an object on the wire for a state that lists no issue.
func (s ObservedState) MarshalJSON() ([]byte, error) {
	type wire ObservedState
	out := wire(s)
	if out.Issues == nil {
		out.Issues = map[string]ObservedIssue{}
	}
	return json.Marshal(out)
}

// ObservedIssue is one issue of the observed view: the members of the full view's issue (Issue) that
// Dispatch observes, each spelled and valued as the full view spells and values it. Tree, Slot,
// WaitingOn, StepRole and Architect are absent where the full view leaves them absent.
// Generation is absent where the issue has no run, and Workers is absent where the full view's
// `workers` is empty.
type ObservedIssue struct {
	Key        string                        `json:"key"`
	Generation uint64                        `json:"generation,omitempty"`
	Phase      phase.Phase                   `json:"phase"`
	StepRole   string                        `json:"stepRole,omitempty"`
	Tree       string                        `json:"tree,omitempty"`
	Slot       *ObservedSlot                 `json:"slot,omitempty"`
	WaitingOn  *WaitingOnView                `json:"waitingOn,omitempty"`
	Architect  *ObservedClaim                `json:"architect,omitempty"`
	Workers    map[claim.Role]ObservedWorker `json:"workers,omitempty"`
}

// ObservedSlot is the admission slot of an issue as the observed view shows it: its index (the full
// view's SlotView.Index) and nothing else.
type ObservedSlot struct {
	Index int `json:"index"`
}

// ObservedClaim is a claim as the observed view shows it: the state of the full view's claim
// (ClaimView.State) and nothing else.
type ObservedClaim struct {
	State string `json:"state"`
}

// ObservedWorker is one entry of an observed issue's `workers`: the claim of the full view's entry
// (PhaseView.Claim), as the observed view shows a claim.
type ObservedWorker struct {
	Claim ObservedClaim `json:"claim"`
}

func observedOf(state State) ObservedState {
	admission := state.Admission
	admission.Slots = nil
	observed := ObservedState{Daemon: state.Daemon, Settings: state.Settings, Admission: admission,
		Issues: make(map[string]ObservedIssue, len(state.Issues))}
	for key, issue := range state.Issues {
		view := ObservedIssue{Key: issue.Key, Generation: issue.Generation, Phase: issue.Phase, StepRole: issue.StepRole, Tree: issue.Tree, WaitingOn: issue.WaitingOn}
		if issue.Slot != nil {
			view.Slot = &ObservedSlot{Index: issue.Slot.Index}
		}
		if issue.Architect != nil {
			view.Architect = &ObservedClaim{State: issue.Architect.State}
		}
		if len(issue.Workers) > 0 {
			view.Workers = make(map[claim.Role]ObservedWorker, len(issue.Workers))
			for role, worker := range issue.Workers {
				view.Workers[role] = ObservedWorker{Claim: ObservedClaim{State: worker.Claim.State}}
			}
		}
		observed.Issues[key] = view
	}
	return observed
}

// WakeView is the wake one claim waits on, as that claim's view names it (ClaimView.Wake): what
// kind of wake it is and when it runs. For a wake the pacing holds that is the pacing's estimate,
// at the read, of the moment it lets the wake out (WakeWaiting says how that moment moves), and
// the claim, its issue and its role are the view's own, so the entry here is the rest of the
// state's own `wakesWaiting` row (WakeWaiting) and reports the same wake. For a launch held out of
// the pacing for the claim's failed launches, kind `launch-held`, it is the moment the hold ends,
// and no row of `wakesWaiting` names it (PacedWakes). A claim view that carries this and whose
// state is `queued` or `suspended` is a process the daemon has still to start, which is the
// reading a reader of `updateState` alone cannot reach.
type WakeView struct {
	Kind  supervise.WakeKind `json:"kind"`
	DueAt time.Time          `json:"dueAt"`
}

// ClaimWakes is the wake each claim's view carries, by claim, read from the one list of every wake
// a claim waits on (WakesWaitingOf): both lanes of the pacing, so a claim view answers the same
// wake its row under `wakesWaiting` answers, whichever lane holds it, and a launch held out of the
// pacing, which no row names (PacedWakes).
//
// One claim can hold two wakes — a machine's and a row's, or two rows — and the first of them in
// that list is the one its view carries. WakesWaitingOf sorts by claim and leaves the order of
// one claim's wakes as its sources gave it, so the machine's wake comes before a row's. Nothing
// is allocated where no wake waits, which is every moment outside a wave.
func ClaimWakes(wakes []WakeWaiting) map[claim.Token]WakeView {
	if len(wakes) == 0 {
		return nil
	}
	views := make(map[claim.Token]WakeView, len(wakes))
	for _, wake := range wakes {
		if _, held := views[wake.Claim]; held {
			continue
		}
		views[wake.Claim] = WakeView{Kind: wake.Kind, DueAt: wake.DueAt}
	}
	return views
}

// StateSource maps the daemon's durable and live facts through the transaction the state route
// owns. It does not commit it: the route can refuse one failed projection without publishing a
// partial snapshot. State answers the project's claims beside the state, the ones it read through
// that transaction to build the claim views, so the route decides what the caller's plugin reads
// (shaping.go's stateFor) from the claims of the snapshot it serves, rather than reading the
// table a second time at another moment.
//
// ObservedState answers, through the same transaction, the part of the state that the observed
// view reads (observedOf), and reads only what that part needs (internal/projection's Observe says
// what it reads and what it leaves empty). The route serves the observed view of that State
// (shaping.go's observedFor). It answers the project's claims beside it for the same reason as
// State, so the view is cut to the caller's contract from the claims of the snapshot it serves.
//
// Record answers, through the same kind of transaction, the state one issue's record route serves
// key's entry out of (issueRecordRoute), built from only the claims that entry needs, so the entry
// equals key's entry in State. The claims it answers beside it are the ones that place caller, the
// pod of a caller that states no contract (its pod's issue's claims, or the controller's claim),
// read in the same transaction; caller nil answers none.
//
// Claim answers, through the record's transaction, the stored claim of token in this daemon's
// project in any state, and false where the project holds none: the claim a record request names
// (`?claim=<token>`), whose completion metadata the record route reads in the same snapshot as the
// record (issueRecordRoute). It places no caller.
type StateSource interface {
	State(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error)
	ObservedState(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error)
	Record(ctx context.Context, tx pgx.Tx, key string, caller *runtime.CallerPod) (State, []supervise.Claim, error)
	Claim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error)
}

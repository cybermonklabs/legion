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

const Unrecorded = stateevent.Unrecorded

type State struct {
	Daemon               DaemonInfo              `json:"daemon"`
	Contract             *ContractView           `json:"contract,omitempty"`
	Admission            Admission               `json:"admission"`
	Issues               map[string]Issue        `json:"issues"`
	PendingStatusWrites  []PendingStatusWrite    `json:"pendingStatusWrites"`
	HeldOutboxRows       []HeldOutboxRow         `json:"heldOutboxRows"`
	WakesWaiting         []WakeWaiting           `json:"wakesWaiting"`
	ClaimsToRefresh      int                     `json:"claimsToRefresh"`
	Paused               *PausedView             `json:"paused,omitempty"`
	LastPause            *PauseView              `json:"lastPause,omitempty"`
	ControllerLocator    *ControllerLocator      `json:"controllerLocator,omitempty"`
	AgentSecretsLogin    *AgentSecretsLoginView  `json:"agentSecretsLogin,omitempty"`
	DispatchCredential   *DispatchCredentialView `json:"dispatchCredential,omitempty"`
	Capabilities         []CapabilityState       `json:"capabilities"`
	Repositories         RepositoriesView        `json:"repositories"`
	Settings             Settings                `json:"settings"`
	Consumers            []ConsumerLagView       `json:"consumers"`
	LowestPluginContract *int                    `json:"lowestPluginContract,omitempty"`
	IntakeGiveUps        IntakeGiveUpsView       `json:"intakeGiveUps"`
	ProjectRelease       *ProjectReleaseResponse `json:"projectRelease,omitempty"`
	KeptVolumes          *KeptVolumesView        `json:"keptVolumes,omitempty"`
	intakeGiveUpsHidden  bool
}

const ClaimsToRefreshField = "claimsToRefresh"

// KeptVolumesView is the project's issue Sandboxes that own a kept volume claim, read from the
// daemon's Sandbox store, against runtime.kubernetes.sandbox.microvm.keep_volume_limit (Limit
// absent: no limit), and how many times this daemon process refused a kept volume because the
// count was at the limit: a new issue Sandbox made with a pod-owned disk, or a wait of a launch
// under codex_issues.
type KeptVolumesView struct {
	Claims   int   `json:"claims"`
	Limit    *int  `json:"limit,omitempty"`
	Refusals int64 `json:"refusals"`
}

type ConsumerLagView struct {
	Name             string     `json:"name"`
	Waiting          uint64     `json:"waiting"`
	OldestAt         *time.Time `json:"oldestAt"`
	OldestAgeSeconds *int64     `json:"oldestAgeSeconds"`
	LastHandledAt    *time.Time `json:"lastHandledAt"`
	Stalled          bool       `json:"stalled"`
	Unavailable      string     `json:"unavailable,omitempty"`
}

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

type IntakeGiveUpsView struct {
	Consumers []IntakeGiveUpCountView `json:"consumers"`
	Newest    []IntakeGiveUpView      `json:"newest"`
}

type IntakeGiveUpCountView struct {
	Name      string `json:"name"`
	Open      int    `json:"open"`
	NewestSeq uint64 `json:"newestSeq"`
}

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

type RepositoriesView struct {
	Live              []LiveRepositoryView `json:"live"`
	WithoutWebhookApp []WebhookAppGapView  `json:"withoutWebhookApp"`
	Caches            []CacheView          `json:"caches"`
	narrowed          bool
}

type LiveRepositoryView struct {
	Repo      string                `json:"repo"`
	ServedAs  string                `json:"servedAs,omitempty"`
	Apps      *AppInstallationsView `json:"apps,omitempty"`
	ReadError string                `json:"readError,omitempty"`
	Cache     *CacheView            `json:"cache,omitempty"`
}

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

type AppInstallationsView struct {
	Implement bool `json:"implement"`
	Review    bool `json:"review"`
}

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

type CapabilityState struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Detail     string `json:"detail"`
	Decision   string `json:"decision,omitempty"`
	ConfigLine string `json:"configLine,omitempty"`
	Source     string `json:"source,omitempty"`
}

func CapabilityStatesOf(report []capabilities.State) []CapabilityState {
	states := make([]CapabilityState, len(report))
	for i, row := range report {
		states[i] = CapabilityState{Name: string(row.Name), Status: row.Status, Detail: row.Detail, Decision: row.Decision, ConfigLine: row.ConfigLine, Source: string(row.Source)}
	}
	return states
}

type ControllerLocator struct {
	Runtime        string    `json:"runtime"`
	External       bool      `json:"external"`
	SessionID      string    `json:"sessionId"`
	RegisteredAt   time.Time `json:"registeredAt"`
	PluginContract int       `json:"pluginContract"`
}

func ControllerLocatorOf(runtimeName string, record controller.Record) *ControllerLocator {
	if !record.Registered() {
		return nil
	}
	return &ControllerLocator{Runtime: runtimeName, External: true, SessionID: record.Session, RegisteredAt: record.RegisteredAt, PluginContract: record.PluginContract}
}

type AgentSecretsLoginView struct {
	State string `json:"state"`
}

type DispatchCredentialView struct {
	Session                       string     `json:"session"`
	TransitionLaunches            int        `json:"transitionLaunches"`
	LastTransitionLaunchAt        *time.Time `json:"lastTransitionLaunchAt"`
	LiveLaunchesWithDispatchToken int        `json:"liveLaunchesWithDispatchToken"`
	LiveLaunchesComplete          *bool      `json:"liveLaunchesComplete,omitempty"`
}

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
	if out.Capabilities == nil {
		out.Capabilities = []CapabilityState{}
	}
	if out.Consumers == nil {
		out.Consumers = []ConsumerLagView{}
	}
	if out.WakesWaiting == nil {
		out.WakesWaiting = []WakeWaiting{}
	}
	if !s.intakeGiveUpsHidden {
		return json.Marshal(out)
	}
	return json.Marshal(struct {
		wire
		IntakeGiveUps *IntakeGiveUpsView `json:"intakeGiveUps,omitempty"`
	}{wire: out})
}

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

type ContractView struct {
	Daemon int `json:"daemon"`
	Caller int `json:"caller"`
}

type FlowAdmission struct {
	Repositories []record.FlowReading `json:"repositories"`
	Runs         []record.FlowRun     `json:"runs"`
}
type Admission struct {
	Cap       int                `json:"cap"`
	Flow      *FlowAdmission     `json:"flow,omitempty"`
	P0Holders *int               `json:"p0Holders,omitempty"`
	P0Bound   *P0BoundView       `json:"p0Bound,omitempty"`
	Active    []string           `json:"active"`
	Waiting   []string           `json:"waiting"`
	Trees     []string           `json:"trees"`
	Blocked   []BlockedIssue     `json:"blocked"`
	Held      []HeldIssue        `json:"held"`
	Rank      *AdmissionRankView `json:"rank,omitempty"`
	Slots     *SlotsReading      `json:"slots,omitempty"`
}

type AdmissionRankView = record.AdmissionRank

type BlockedIssue = record.BlockedIssue

type HeldIssue = record.HeldIssue

type SlotsReading = record.SlotsReading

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
	if out.Trees == nil {
		out.Trees = []string{}
	}
	if out.Held == nil {
		out.Held = []HeldIssue{}
	}
	return json.Marshal(out)
}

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
	TreeMovedAt           *time.Time                     `json:"treeMovedAt,omitempty"`
	QuietHours            *float64                       `json:"quietHours,omitempty"`
	Assignments           []AssignmentView               `json:"assignments,omitempty"`
	PodHold               *PodHoldView                   `json:"podHold,omitempty"`
	CloseWait             *CloseWaitView                 `json:"closeWait,omitempty"`
	Goal                  *GoalView                      `json:"goal,omitempty"`
	BranchRefused         *BranchRefusedView             `json:"branchRefused,omitempty"`
	ClaimLeft             *ClaimLeftView                 `json:"claimLeft,omitempty"`
	CompletionPhase       phase.Phase                    `json:"completionPhase,omitempty"`
	CompletionRetroReport *bool                          `json:"completionRetroReport,omitempty"`
	Waits                 []*WaitView                    `json:"waits,omitempty"`
	SubmittedReviews      []SubmittedReviewView          `json:"submittedReviews,omitempty"`
	StartWaitsForPod      []StartWaitView                `json:"startWaitsForPod,omitempty"`
	startWaitsHidden      bool
	Tasks                 []TaskView `json:"tasks,omitempty"`
	Plan                  *PlanView  `json:"plan,omitempty"`
	// NoPlanSelected is set by the goal view alone, on an issue imported into Dispatch's task
	// workflow for which Dispatch selects no plan: the issue has no plan and no task, and no default
	// task runs for it (readNativeGoalPlans).
	NoPlanSelected bool `json:"noPlanSelected,omitempty"`

	branchRefusedForCaller bool
	pullRequestsForCaller  bool
	taskWorkflowImported   bool
}

// MarkTaskWorkflowImported records that the daemon imported the issue into Dispatch's task workflow,
// so Dispatch holds the issue's plan and tasks and the daemon's own rows of them are the copy the
// import read. The answer does not carry it; the goal view reads it to take the issue's plan and
// tasks from Dispatch where it would otherwise keep the daemon's own (readNativeGoalPlans).
func (i *Issue) MarkTaskWorkflowImported() {
	i.taskWorkflowImported = true
}

type PlanView struct {
	Document string `json:"document,omitempty"`
	Version  int    `json:"version"`
	Source   string `json:"source"`
}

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
	WorkerState    string           `json:"workerState,omitempty"`
	WorkerInTurn   *bool            `json:"workerInTurn,omitempty"`
	LastMovedAt    *time.Time       `json:"lastMovedAt,omitempty"`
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

type AgentStepView struct {
	Agent    string `json:"agent,omitempty"`
	Task     string `json:"task,omitempty"`
	Position int    `json:"position,omitempty"`
}

type TaskCountsView struct {
	Pass        int `json:"pass"`
	roundsShown bool
}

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

type BranchRefusedView struct {
	Row    int64     `json:"row"`
	Write  string    `json:"write"`
	Kind   string    `json:"kind"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

type PodHoldView struct {
	Reason  string    `json:"reason"`
	FirstAt time.Time `json:"firstAt"`
	At      time.Time `json:"at"`
	Detail  string    `json:"detail,omitempty"`
}

const podHoldDetailChars = 200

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

type GoalView struct {
	OpenedAt    time.Time `json:"openedAt"`
	NextCheckAt time.Time `json:"nextCheckAt"`
}

type CloseWaitView struct {
	Since            *time.Time                 `json:"since,omitempty"`
	Beneath          []CloseWaitIssueView       `json:"beneath,omitempty"`
	OpenChildren     []CloseWaitIssueView       `json:"openChildren,omitempty"`
	PullRequests     []CloseWaitPullRequestView `json:"pullRequests,omitempty"`
	InFlight         []CloseWaitHeadView        `json:"inFlight,omitempty"`
	Checks           []CloseWaitCheckView       `json:"checks,omitempty"`
	Production       *CloseWaitProductionView   `json:"production,omitempty"`
	ProductionChecks []CloseWaitProductionView  `json:"productionChecks,omitempty"`
	Defects          []CloseWaitDefectView      `json:"defects,omitempty"`
	NextChanges      int                        `json:"nextChanges"`
	Unapproved       *CloseWaitUnapprovedView   `json:"unapproved,omitempty"`
	Unread           *CloseWaitUnreadView       `json:"unread,omitempty"`
}

type closeWaitInFlight struct {
	InFlight []CloseWaitHeadView `json:"inFlight"`
}

type CloseWaitIssueView struct {
	Key    string    `json:"key"`
	Status string    `json:"status"`
	Since  time.Time `json:"since"`
}

type CloseWaitPullRequestView struct {
	Repo   string    `json:"repo"`
	Number int       `json:"number"`
	Hold   string    `json:"hold"`
	Since  time.Time `json:"since"`
}

// CloseWaitHeadView carries a supplied close-wait entry for a task head held by an open pull request.
// The API serves this history as supplied. Dispatch owns the evidence used to decide an issue's close.
type CloseWaitHeadView struct {
	Task  string    `json:"task,omitempty"`
	Head  string    `json:"head"`
	Since time.Time `json:"since"`
}

type CloseWaitCheckView struct {
	ID     string    `json:"id"`
	When   string    `json:"when"`
	Answer string    `json:"answer"`
	Reason string    `json:"reason,omitempty"`
	Since  time.Time `json:"since"`
}

type CloseWaitProductionView struct {
	State      string     `json:"state"`
	Generation uint64     `json:"generation"`
	Merge      string     `json:"merge,omitempty"`
	OpenedAt   *time.Time `json:"openedAt,omitempty"`
	Outcome    string     `json:"outcome,omitempty"`
	NextLookAt *time.Time `json:"nextLookAt,omitempty"`
	Since      time.Time  `json:"since"`
}

type CloseWaitDefectView struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	Role  string    `json:"role,omitempty"`
	Text  string    `json:"text"`
	Head  string    `json:"head,omitempty"`
	Check string    `json:"check,omitempty"`
	Since time.Time `json:"since"`
}

type CloseWaitUnapprovedView struct {
	Checks []string  `json:"checks,omitempty"`
	Since  time.Time `json:"since"`
}

type CloseWaitUnreadView struct {
	Cause string    `json:"cause"`
	Since time.Time `json:"since"`
}

type ClaimLeftView struct {
	Holder string                 `json:"holder,omitempty"`
	Reason record.ClaimLeftReason `json:"reason"`
	At     time.Time              `json:"at"`
}

func ClaimLeftViewOf(left *record.ClaimLeft) *ClaimLeftView {
	if left == nil {
		return nil
	}
	return &ClaimLeftView{Holder: left.Holder, Reason: left.Reason, At: left.At.UTC()}
}

type AssignmentView struct {
	Experiment        string     `json:"experiment"`
	Variant           string     `json:"variant"`
	Mode              string     `json:"mode"`
	DrawnAt           *time.Time `json:"drawnAt,omitempty"`
	Plan              string     `json:"plan,omitempty"`
	OwnerPlanSelected bool       `json:"ownerPlanSelected,omitempty"`
}

type WaitingOnView = record.WaitingOnView

type PriorityView record.Priority

func (p PriorityView) MarshalJSON() ([]byte, error) {
	return json.Marshal(record.Priority(p).Level())
}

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

type IssueClaimView struct {
	Role  claim.Role `json:"role"`
	Claim ClaimView  `json:"claim"`
}

func (i Issue) MarshalJSON() ([]byte, error) {
	type wire Issue
	out := wire(i)
	if out.Workers == nil {
		out.Workers = map[claim.Role]PhaseView{}
	}
	if i.startWaitsHidden {
		out.StartWaitsForPod = nil
	}
	if !i.branchRefusedForCaller {
		out.BranchRefused = nil
	}
	if !i.pullRequestsForCaller {
		out.PullRequest, out.PullRequests, out.MergeWait, out.CloseWait, out.SubmittedReviews = nil, nil, nil, nil, nil
		if len(out.Tasks) > 0 {
			out.Tasks = slices.Clone(out.Tasks)
			for place := range out.Tasks {
				out.Tasks[place].PullRequest, out.Tasks[place].MergeWait = nil, nil
			}
		}
		if i.CloseWait != nil && len(i.CloseWait.InFlight) > 0 {
			return json.Marshal(struct {
				wire
				CloseWait closeWaitInFlight `json:"closeWait"`
			}{wire: out, CloseWait: closeWaitInFlight{InFlight: i.CloseWait.InFlight}})
		}
	}
	return json.Marshal(out)
}

type ClaimView struct {
	Session               string `json:"session"`
	State                 string `json:"state"`
	InTurn                *bool  `json:"inTurn,omitempty"`
	stored                supervise.ClaimState
	Locator               *runtime.Locator           `json:"locator,omitempty"`
	Capabilities          *CapabilityReportView      `json:"capabilities,omitempty"`
	ServingGeneration     uint64                     `json:"servingGeneration,omitempty"`
	PluginContract        int                        `json:"pluginContract"`
	UpdateRound           string                     `json:"updateRound,omitempty"`
	UpdateHead            string                     `json:"updateHead,omitempty"`
	UpdateReasons         string                     `json:"updateReasons,omitempty"`
	UpdateState           UpdateState                `json:"updateState,omitempty"`
	LastTurnStart         *time.Time                 `json:"lastTurnStart,omitempty"`
	LastTurnEnd           *time.Time                 `json:"lastTurnEnd,omitempty"`
	LastDeathCause        string                     `json:"lastDeathCause,omitempty"`
	LastDeathAt           *time.Time                 `json:"lastDeathAt,omitempty"`
	LastStartFailure      string                     `json:"lastStartFailure,omitempty"`
	LastStartFailureAt    *time.Time                 `json:"lastStartFailureAt,omitempty"`
	InfrastructureFailure *InfrastructureFailureView `json:"infrastructureFailure,omitempty"`
	LastReady             *time.Time                 `json:"lastReady,omitempty"`
	ProviderErrorRun      int                        `json:"providerErrorRun,omitempty"`
	PendingTask           *PendingTaskView           `json:"pendingTask,omitempty"`
	Step                  *StepView                  `json:"step,omitempty"`
	Wake                  *WakeView                  `json:"wake,omitempty"`
	Failure               *ClaimFailureView          `json:"failure,omitempty"`
	PendingCause          supervise.FailureCause     `json:"pendingCause,omitempty"`
	LeakCheckCause        string                     `json:"leakCheckCause,omitempty"`
	LaunchProfile         string                     `json:"launchProfile,omitempty"`
	RegistrationDeadline  *time.Time                 `json:"registrationDeadline,omitempty"`
	LaunchFailures        *int                       `json:"launchFailures,omitempty"`
	LaunchFailureLimit    int                        `json:"launchFailureLimit,omitempty"`
}

type InfrastructureFailureView struct {
	Stage    string    `json:"stage"`
	Boundary string    `json:"boundary"`
	Class    string    `json:"class"`
	Code     string    `json:"code"`
	Cause    string    `json:"cause"`
	Detail   string    `json:"detail"`
	At       time.Time `json:"at"`
}

func infrastructureFailureViewOf(f *supervise.InfrastructureFailure) *InfrastructureFailureView {
	if f == nil {
		return nil
	}
	return &InfrastructureFailureView{Stage: string(f.Stage), Boundary: string(f.Boundary),
		Class: f.Class, Code: f.Code, Cause: string(f.Cause), Detail: f.Detail, At: f.At}
}

type ClaimFailureView struct {
	Cause    supervise.FailureCause `json:"cause"`
	Detail   string                 `json:"detail"`
	At       *time.Time             `json:"at,omitempty"`
	Attempts BudgetsView            `json:"attempts"`
}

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

type PendingTaskView struct {
	Phase         phase.Phase `json:"phase,omitempty"`
	QueuedAt      time.Time   `json:"queuedAt"`
	SendFailures  int         `json:"sendFailures,omitempty"`
	LastSendError string      `json:"lastSendError,omitempty"`
}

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

func ClaimViewOf(c supervise.Claim) ClaimView {
	return ClaimView{
		Session:               c.Session,
		State:                 string(ClaimWordOf(c.State)),
		InTurn:                new(InTurn(c.State)),
		stored:                c.State,
		Locator:               c.Locator,
		ServingGeneration:     c.ServingGeneration,
		PluginContract:        c.PluginContract,
		UpdateRound:           c.UpdateWireRound(),
		UpdateHead:            c.UpdateHead,
		UpdateReasons:         c.UpdateReasons,
		ProviderErrorRun:      c.ProviderErrorRun,
		LaunchProfile:         c.LaunchProfile,
		PendingTask:           PendingTaskViewOf(c.Pending),
		Step:                  StepViewOf(c.Step),
		LastTurnStart:         instant(c.LastTurnStart),
		LastTurnEnd:           instant(c.LastTurnEnd),
		LastReady:             instant(c.LastReady),
		LastDeathCause:        c.LastDeathCause,
		LastDeathAt:           instant(c.LastDeathAt),
		LastStartFailure:      c.LastStartFailure,
		LastStartFailureAt:    instant(c.LastStartFailureAt),
		InfrastructureFailure: infrastructureFailureViewOf(c.InfrastructureFailure),
		Failure:               FailureViewOf(c),
		PendingCause:          c.PendingCause,
		LeakCheckCause:        c.LeakCheckCause,
	}
}

type ClaimWord string

const (
	ClaimQueued        ClaimWord = "queued"
	ClaimStarting      ClaimWord = "starting"
	ClaimRunning       ClaimWord = "running"
	ClaimFailedToStart ClaimWord = "failed to start"
	ClaimExhausted     ClaimWord = "exhausted"
)

func ClaimWordOf(state supervise.ClaimState) ClaimWord {
	switch state {
	case supervise.StateQueued:
		return ClaimQueued
	case supervise.StateLaunching, supervise.StateShimConnected, supervise.StateRegistered:
		return ClaimStarting
	case supervise.StateReady, supervise.StateWorking, supervise.StateIdle:
		return ClaimRunning
	case supervise.StateFailed:
		return ClaimFailedToStart
	case supervise.StateExhausted:
		return ClaimExhausted
	default:
		panic(fmt.Sprintf("api: the claim state %q has no claim word", state))
	}
}

func InTurn(state supervise.ClaimState) bool { return state == supervise.StateWorking }

func (v ClaimView) WithRegistration(c *supervise.Claim, watch supervise.RegistrationWatch) ClaimView {
	if c == nil || c.Locator == nil || c.Token != watch.Claim || c.Locator.Incarnation != watch.Incarnation ||
		v.Locator == nil || v.Locator.Claim != c.Token || v.Locator.Incarnation != watch.Incarnation {
		return v
	}
	deadline, failures := watch.Deadline.UTC(), c.Budgets.LaunchFailures
	v.RegistrationDeadline, v.LaunchFailures, v.LaunchFailureLimit = &deadline, &failures, watch.LaunchFailureLimit
	return v
}

func WithRegistrations(state State, claims []supervise.Claim, watches []supervise.RegistrationWatch) State {
	if len(watches) == 0 {
		return state
	}
	type armed struct {
		watch  supervise.RegistrationWatch
		stored *supervise.Claim
	}
	watched := make(map[claim.Token]armed, len(watches))
	for _, watch := range watches {
		watched[watch.Claim] = armed{watch: watch}
	}
	found := false
	for i := range claims {
		if at, ok := watched[claims[i].Token]; ok {
			at.stored = &claims[i]
			watched[claims[i].Token] = at
			found = true
		}
	}
	if !found {
		return state
	}
	overlay := func(view ClaimView) ClaimView {
		if view.Locator == nil {
			return view
		}
		if at, ok := watched[view.Locator.Claim]; ok {
			return view.WithRegistration(at.stored, at.watch)
		}
		return view
	}
	for key, issue := range state.Issues {
		moved := false
		if issue.Architect != nil {
			if view := overlay(*issue.Architect); view != *issue.Architect {
				issue.Architect, moved = &view, true
			}
		}
		for role, worker := range issue.Workers {
			if view := overlay(worker.Claim); view != worker.Claim {
				worker.Claim = view
				issue.Workers[role], moved = worker, true
			}
		}
		for token, entry := range issue.Claims {
			if view := overlay(entry.Claim); view != entry.Claim {
				entry.Claim = view
				issue.Claims[token], moved = entry, true
			}
		}
		if moved {
			state.Issues[key] = issue
		}
	}
	return state
}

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

type CapabilityReportView struct {
	MeasuredAt  time.Time       `json:"measuredAt"`
	Incarnation string          `json:"incarnation"`
	OK          []string        `json:"ok"`
	Open        []CapabilityGap `json:"open"`
}

type CapabilityGap struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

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

type StartWaitView struct {
	Role   claim.Role  `json:"role"`
	Token  claim.Token `json:"token"`
	asRole bool
}

func (v StartWaitView) MarshalJSON() ([]byte, error) {
	if v.asRole {
		return json.Marshal(v.Role)
	}
	type wire StartWaitView
	return json.Marshal(wire(v))
}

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

type PhaseView struct {
	Claim         ClaimView          `json:"claim"`
	HandoffCommit string             `json:"handoffCommit,omitempty"`
	HandoffRecord *HandoffRecordView `json:"handoffRecord,omitempty"`
	Pass          int                `json:"pass"`
	BackwardMoves map[string]int     `json:"backwardMoves,omitempty"`
	roundsShown   bool
}

func (p PhaseView) MarshalJSON() ([]byte, error) {
	type wire PhaseView
	var rounds *int
	if p.roundsShown {
		standIn := roundsStandIn
		rounds = &standIn
	}
	return json.Marshal(struct {
		wire
		Rounds *int `json:"rounds,omitempty"`
	}{wire: wire(p), Rounds: rounds})
}

type HandoffRecordView struct {
	ID      string `json:"id"`
	Version int    `json:"version"`
}

type PullRequestView struct {
	Repo           string `json:"repo"`
	Number         int    `json:"number"`
	Head           string `json:"head"`
	State          string `json:"state"`
	MergeState     string `json:"mergeState,omitempty"`
	ReviewDecision string `json:"reviewDecision,omitempty"`
}

type SetPullRequestView struct {
	PullRequestView
	Task   string `json:"task,omitempty"`
	Linked bool   `json:"linked"`
}

type GateView struct {
	ArtifactID      string `json:"artifactId"`
	CurrentVersion  int    `json:"currentVersion"`
	ApprovedVersion *int   `json:"approvedVersion"`
}

type GatedStepStatus string

const (
	GatedStepUnregistered     GatedStepStatus = "unregistered"
	GatedStepWaiting          GatedStepStatus = "waiting"
	GatedStepApproved         GatedStepStatus = "approved"
	GatedStepChangesRequested GatedStepStatus = "changes_requested"
	GatedStepOpenOnBasis      GatedStepStatus = "open_on_basis"
	GatedStepPendingOnBasis   GatedStepStatus = "pending_on_basis"
)

type GatedStepView struct {
	Step            record.DesignStep `json:"step"`
	ArtifactID      string            `json:"artifactId,omitempty"`
	CurrentVersion  int               `json:"currentVersion,omitempty"`
	ApprovedVersion *int              `json:"approvedVersion"`
	Status          GatedStepStatus   `json:"status"`
	ChangesReason   string            `json:"changesReason,omitempty"`
	Basis           *GatedStepBasis   `json:"basis,omitempty"`
}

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

type SlotView struct {
	Index      int        `json:"index"`
	AdmittedAt time.Time  `json:"admittedAt"`
	State      string     `json:"state,omitempty"`
	Since      *time.Time `json:"since,omitempty"`
}

const WaitingLineField = "waitingLine"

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

type WhyView struct {
	State  WhyState `json:"state"`
	Reason string   `json:"reason"`
}

type WhyState string

const (
	WhyWaiting  WhyState = "waiting"
	WhyBlocked  WhyState = "blocked"
	WhyUnlisted WhyState = "unlisted"
)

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
}

type CheckWakeView struct {
	Kind   string    `json:"kind"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}

type MergeWaitView struct {
	WaitsOn       string     `json:"waitsOn"`
	MergeState    string     `json:"mergeState,omitempty"`
	StateReadAt   *time.Time `json:"stateReadAt,omitempty"`
	HeadUpdatedAt *time.Time `json:"headUpdatedAt,omitempty"`
	CheckRuns     int        `json:"checkRuns"`
	ToldHead      string     `json:"toldHead,omitempty"`
	ToldState     string     `json:"toldState,omitempty"`
}

type PendingStatusWrite struct {
	Issue     string          `json:"issue"`
	Payload   json.RawMessage `json:"payload"`
	Attempts  int             `json:"attempts"`
	NextAt    time.Time       `json:"nextAt"`
	LastError string          `json:"lastError,omitempty"`
}

type HeldOutboxRow struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	Issue         string `json:"issue"`
	WaitedSeconds int64  `json:"waitedSeconds"`
	WaitsOn       int64  `json:"waitsOn"`
}

func ClaimName(issue string, role claim.Role, token claim.Token) string {
	return issue + " " + ClaimNameInIssue(role, token)
}

func ClaimNameInIssue(role claim.Role, token claim.Token) string {
	if _, agent, ok := token.Cut(); ok && string(agent) != string(role) {
		return string(role) + " (claim " + string(token) + ")"
	}
	return string(role)
}

type WakeWaiting struct {
	Claim claim.Token        `json:"claim"`
	Issue string             `json:"issue"`
	Role  claim.Role         `json:"role"`
	Kind  supervise.WakeKind `json:"kind"`
	DueAt time.Time          `json:"dueAt"`
}

func WakesWaitingOf(held []supervise.WaitingWake, queued []WakeWaiting) []WakeWaiting {
	var wakes []WakeWaiting
	for _, w := range held {
		wakes = append(wakes, WakeWaiting{Claim: w.Claim, Issue: w.Issue, Role: w.Role, Kind: w.Kind, DueAt: w.At})
	}
	wakes = append(wakes, queued...)
	slices.SortStableFunc(wakes, func(a, b WakeWaiting) int { return cmp.Compare(a.Claim, b.Claim) })
	return wakes
}

func PacedWakes(wakes []WakeWaiting) []WakeWaiting {
	heldOut := func(w WakeWaiting) bool { return w.Kind == supervise.WakeLaunchHeld }
	if !slices.ContainsFunc(wakes, heldOut) {
		return wakes
	}
	return slices.DeleteFunc(slices.Clone(wakes), heldOut)
}

type ObservedState struct {
	Daemon    DaemonInfo               `json:"daemon"`
	Settings  Settings                 `json:"settings"`
	Admission Admission                `json:"admission"`
	Issues    map[string]ObservedIssue `json:"issues"`
}

func (s ObservedState) MarshalJSON() ([]byte, error) {
	type wire ObservedState
	out := wire(s)
	if out.Issues == nil {
		out.Issues = map[string]ObservedIssue{}
	}
	return json.Marshal(out)
}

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

type ObservedSlot struct {
	Index int `json:"index"`
}

type ObservedClaim struct {
	State  string `json:"state"`
	InTurn *bool  `json:"inTurn,omitempty"`
}

func observedClaimOf(view ClaimView) ObservedClaim {
	return ObservedClaim{State: view.State, InTurn: view.InTurn}
}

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
			view.Architect = new(observedClaimOf(*issue.Architect))
		}
		if len(issue.Workers) > 0 {
			view.Workers = make(map[claim.Role]ObservedWorker, len(issue.Workers))
			for role, worker := range issue.Workers {
				view.Workers[role] = ObservedWorker{Claim: observedClaimOf(worker.Claim)}
			}
		}
		observed.Issues[key] = view
	}
	return observed
}

type WakeView struct {
	Kind  supervise.WakeKind `json:"kind"`
	DueAt time.Time          `json:"dueAt"`
}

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

type StateSource interface {
	State(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error)
	ObservedState(ctx context.Context, tx pgx.Tx) (State, error)
	Record(ctx context.Context, tx pgx.Tx, key string) (State, error)
	Claim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.Claim, bool, error)
}

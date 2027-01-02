package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type Runtime interface {
	Spawn(ctx context.Context, spec SpawnSpec) (Locator, error)
	Resume(ctx context.Context, prev *Locator, spec SpawnSpec) (Locator, error)
	Stop(ctx context.Context, loc Locator) error
	Release(ctx context.Context, k Known) error
	Probe(ctx context.Context, loc Locator) (Observation, error)
	Observe(ctx context.Context) (<-chan Observation, error)
	ReconcileOrphans(ctx context.Context, known []Known, grace time.Duration) error
	ProvisionsWorkspaces() bool
	ProvisionBound() time.Duration
	LaunchBound() time.Duration
	PodDrift(ctx context.Context, k Known) (DriftReasons, error)
	PodRepository(ctx context.Context, k Known) (string, error)
	ReplacePod(ctx context.Context, k Known, due func(context.Context) error) error
	CleanupTree(ctx context.Context, tree string) error
}

type Freezer interface {
	Freeze(ctx context.Context, loc Locator) error
	Thaw(ctx context.Context, loc Locator) error
}

type TaskProcessFinder interface {
	FindTaskProcess(context.Context, claim.Token, uint64) (Locator, bool, error)
}

type TaskProcessAbsenceVerifier interface {
	TaskProcessFinder
	TaskProcessMissProvesAbsence() bool
}

type PreparedTaskPodReader interface {
	ReadPreparedTaskStart(context.Context, Locator) (found, absent bool, err error)
	ReadLegacyTaskStart(context.Context, claim.Token) (absent bool, err error)
}

// RepositoryCacheNotifier passes a GitHub push notice to the repository's cache, which
// then fetches instead of waiting for its backstop. An empty branch means the repository
// itself changed: a rename, a transfer or a new default branch.
type RepositoryCacheNotifier interface {
	NoteRepositoryChange(repo ghrepo.Repository, branch string)
}

type MissingCheckout interface {
	error
	CheckoutMismatchRevision() string
}

// SessionAdopter can verify a session before the claim records it and return an action to run after the record is durable.
type SessionAdopter interface {
	PrepareSessionAdoption(context.Context, SessionAdoption) (func(context.Context) error, error)
}

// SessionAdoption names the recorded launch and the session it asks the claim to adopt.
type SessionAdoption struct {
	Locator             Locator
	Backend             Backend
	Generation          uint64
	Session             string
	SessionFile         string
	PreviousSessionFile string
}

type RepositoryCacheSweeper interface {
	SweepRepositoryCaches(ctx context.Context) error
}

type RepositoryCacheGate interface {
	IssueRepositoryCacheWait(issue string, repo ghrepo.Repository) error
	CheckIssueRepositoryCache(ctx context.Context, issue string, repo ghrepo.Repository) error
}

// ActorDeleter is a runtime that deletes an issue's actor and its volume on the operator's word that
// the issue's work is rescued (`legion actor delete --issue KEY --rescued`). It deletes nothing while
// the actor holds a saved report with no final answer, or a saved request it cannot read, and
// returns *ActorHeldError then. It checks and deletes one actor, named by its UID, so a new actor of
// the issue that starts between the check and the delete stays. An issue with no actor and no
// volume returns an error that wraps ErrNoActor. A second call finishes a delete that stopped
// halfway, with the actor gone and its volume left.
type ActorDeleter interface {
	DeleteRescuedIssueActor(ctx context.Context, issue string) error
}

// ErrNoActor is the refusal of DeleteRescuedIssueActor for an issue that has no actor and no volume
// of one, as for a key that was typed wrong.
var ErrNoActor = errors.New("the issue has no actor")

// ActorHeldError is the refusal of DeleteRescuedIssueActor: the issue's actor keeps its volume. Keys
// are its saved reports with no final answer, Unread the saved requests it could not read, and
// Reason why the list could not be read at all (the actor is not running, or its link is down), or
// empty.
type ActorHeldError struct {
	Issue  string
	Keys   []string
	Unread []string
	Reason string
}

func (e *ActorHeldError) Error() string {
	var held []string
	if len(e.Keys) > 0 {
		held = append(held, "saved reports with no final answer: "+strings.Join(e.Keys, ", "))
	}
	if len(e.Unread) > 0 {
		held = append(held, "saved requests it cannot read: "+strings.Join(e.Unread, ", "))
	}
	if e.Reason != "" {
		held = append(held, e.Reason)
	}
	if len(held) == 0 {
		held = append(held, "no reason given")
	}
	return fmt.Sprintf("issue %s's actor keeps its volume: %s", e.Issue, strings.Join(held, "; "))
}

var ErrSessionFileMissing = errors.New("the recorded session file is missing")

var ErrSessionStore = errors.New("the session store could not be asked")

var ErrProjectReleased = errors.New("the project release holds every pod of the project until the daemon's next boot")

var ErrScopedVolumeIncompatible = errors.New("the configured disk cannot reuse its existing claim")

// ErrEvictionRefused is Kubernetes refusing the eviction of a pod that is still there, by a
// disruption budget or by the daemon's permission. The pod stands, and a later try asks again for
// the same pod UID.
var ErrEvictionRefused = errors.New("kubernetes refused the eviction of the pod")

var ErrPreviousTreeInUse = errors.New("another tree holds the issue's Sandbox")

var ErrLaunchOfLeftTree = errors.New("the launch names a tree its issue has left")

// IssueHome is read from one snapshot of the store: Tree is the tree the issue's Sandbox belongs to ("" for none),
// TreeLive and OwnTreeLive say whether Tree and the tree of the issue's own key are live, TreeWaits says whether
// Tree's root waits for its slot to open its tree again, and RunsElsewhere names a claim of the issue that may
// still run outside Tree.
type IssueHome struct {
	Tree          string
	TreeLive      bool
	OwnTreeLive   bool
	TreeWaits     bool
	RunsElsewhere string
}

var ErrSiblingInUse = errors.New("the live pod still has a running generation")

var ErrAwaitingPodRound = errors.New("the launch waits for its pod's update round")

var ErrHarnessUnconfirmed = errors.New("the serving launcher did not confirm the outcome of the client replacement")

// ErrFreshHarnessRefused means the launcher confirmed both the retirement
// and an unsuccessful fresh start, with no child or held session remaining.
var ErrFreshHarnessRefused = errors.New("the launcher confirmed the fresh client failed to start")

type AwaitingPodRound struct {
	Pod    Locator
	Reason string
	// ForReports says that the pod only keeps unsent reports: once they have an answer, the next start replaces
	// the pod itself, without an update round.
	ForReports bool
}

func (e *AwaitingPodRound) Error() string { return ErrAwaitingPodRound.Error() + ": " + e.Reason }

func (e *AwaitingPodRound) Unwrap() error { return ErrAwaitingPodRound }

// HarnessPreflighter selects and prepares a replacement while the earlier generation is registered.
// A non-nil cleanup releases a preparation the start did not consume.
type HarnessPreflighter interface {
	PrepareHarnessStart(ctx context.Context, previous Locator, generation uint64, backend func(context.Context) (Backend, error)) (apply func(context.Context) context.Context, cleanup func(), err error)
}

type HarnessStartPreserved struct {
	Previous Locator
	Cause    error
}

func (e *HarnessStartPreserved) Error() string { return e.Cause.Error() }
func (e *HarnessStartPreserved) Unwrap() error { return e.Cause }

type HarnessStartRecovery struct {
	Cause            error
	Claim            claim.Token
	PodUID           string
	LauncherID       string
	FailedGeneration uint64
	Receipt          shimwire.LauncherHarnessRecovery
	Credential       [32]byte
	Revoked          context.Context
	PriorCommand     string
	PriorPreparation string
}

func (e *HarnessStartRecovery) Error() string { return e.Cause.Error() }
func (e *HarnessStartRecovery) Unwrap() error { return e.Cause }

// AdmissionMutex shares one exclusion point between existing synchronous
// users and callers whose authority is bounded by a deadline.
type AdmissionMutex struct {
	once sync.Once
	held chan struct{}
}

func (g *AdmissionMutex) LockContext(ctx context.Context) bool {
	g.once.Do(func() { g.held = make(chan struct{}, 1) })
	select {
	case <-ctx.Done():
		return false
	case g.held <- struct{}{}:
		if ctx.Err() != nil {
			g.Unlock()
			return false
		}
		return true
	}
}

func (g *AdmissionMutex) Lock()   { g.LockContext(context.Background()) }
func (g *AdmissionMutex) Unlock() { <-g.held }

func (g *AdmissionMutex) TryLock() bool {
	g.once.Do(func() { g.held = make(chan struct{}, 1) })
	select {
	case g.held <- struct{}{}:
		return true
	default:
		return false
	}
}

// A HelloPermit belongs to one authenticated socket. An incumbent has no
// launcher lease, so its admission ends with the socket or a change of owner.
type HelloPermit struct {
	Claim        claim.Token
	Generation   uint64
	Incumbent    bool
	transition   AdmissionMutex
	launcher     atomic.Pointer[<-chan struct{}]
	owner        atomic.Pointer[string]
	Disconnect   context.CancelFunc
	Open         func(func()) bool
	Publish      func() bool
	Revoked      context.Context
	Admit        func(func() bool) bool
	AdmitContext func(context.Context, func() bool) bool
	Paired       func()
}

// PinOwner binds a pending launch at its first admission. Established
// connections are pinned when the boot token is resolved.
func (p *HelloPermit) PinOwner(revision string) bool {
	if p == nil {
		return true
	}
	if p.owner.CompareAndSwap(nil, &revision) {
		return true
	}
	return *p.owner.Load() == revision
}

// MoveOwnerAndPublish and Use take the same lock. A hello cannot acknowledge
// one revision and validate installation against a half-published successor.
func (p *HelloPermit) MoveOwnerAndPublish(before, after string, publish func()) {
	if p == nil {
		return
	}
	p.transition.Lock()
	defer p.transition.Unlock()
	if old := p.owner.Load(); old != nil && *old == before {
		p.owner.Store(&after)
		publish()
		if p.Paired != nil {
			p.Paired()
		}
	}
}

// AlignOpening catches a publication that completed before registration
// exposed this permit. The caller holds the matching committed claim row.
func (p *HelloPermit) AlignOpening(ctx context.Context, before, after string) bool {
	if !p.transition.LockContext(ctx) {
		return false
	}
	defer p.transition.Unlock()
	if p.Owns(before) {
		p.owner.Store(&after)
	}
	return p.Owns(after)
}

// PinLauncher publishes the late observation before subscribing to its
// asynchronous callback. The registry can inspect cancellation without
// entering admission while it holds the listener lock.
func (p *HelloPermit) PinLauncher(revoked context.Context) {
	done := revoked.Done()
	p.launcher.Store(&done)
}

func (p *HelloPermit) Displaced() bool {
	if p == nil {
		return false
	}
	if p.Revoked != nil && p.Revoked.Err() != nil {
		return true
	}
	observed := p.launcher.Load()
	if observed == nil {
		return false
	}
	select {
	case <-*observed:
		return true
	default:
		return false
	}
}

func (p *HelloPermit) Owns(revision string) bool {
	if p == nil {
		return false
	}
	old := p.owner.Load()
	return old != nil && *old == revision
}

// Retire closes this connection only. Repeating it cannot affect a redial.
func (p *HelloPermit) Retire() {
	if p != nil && p.Disconnect != nil {
		p.transition.Lock()
		defer p.transition.Unlock()
		p.Disconnect()
	}
}

type socketPermitKey struct{}

func WithHelloPermit(ctx context.Context, p *HelloPermit) context.Context {
	return context.WithValue(ctx, socketPermitKey{}, p)
}

func HelloPermitFrom(ctx context.Context) *HelloPermit {
	p, _ := ctx.Value(socketPermitKey{}).(*HelloPermit)
	return p
}

var ErrSecretFrameWritten = errors.New("complete secret frame preceded the release error")

type secretWriteKey struct{}

// WithSecretWrite supplies the committed-row check for one secret request.
// The callback holds the row only for the final bounded emission.
func WithSecretWrite(ctx context.Context, guard func(context.Context, func() error) error) context.Context {
	return context.WithValue(ctx, secretWriteKey{}, guard)
}

func WriteSecret(ctx context.Context, p *HelloPermit, emit func() error) error {
	guard, _ := ctx.Value(secretWriteKey{}).(func(context.Context, func() error) error)
	if p == nil || p != HelloPermitFrom(ctx) || guard == nil {
		return ErrTokenRefused
	}
	return guard(ctx, func() error {
		var result error
		if !p.UseContext(ctx, p.Claim, p.Generation, func() {
			if ctx.Err() != nil {
				result = context.Cause(ctx)
				return
			}
			result = emit()
		}) {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			return ErrTokenRefused
		}
		return result
	})
}

func (p *HelloPermit) Use(owner claim.Token, generation uint64, apply func()) bool {
	return p.UseContext(context.Background(), owner, generation, apply)
}

func (p *HelloPermit) UseContext(ctx context.Context, owner claim.Token, generation uint64, apply func()) bool {
	if p == nil {
		apply()
		return true
	}
	if p.Claim != owner || p.Generation != generation || p.Admit == nil || p.Revoked == nil {
		return false
	}
	if !p.transition.LockContext(ctx) {
		return false
	}
	defer p.transition.Unlock()
	use := func() bool {
		if ctx.Err() != nil || p.Revoked.Err() != nil {
			return false
		}
		apply()
		return true
	}
	if p.AdmitContext != nil {
		return p.AdmitContext(ctx, use)
	}
	return p.Admit(use)
}

func (p *HelloPermit) Current() bool {
	return p == nil || p.Use(p.Claim, p.Generation, func() {})
}

type harnessBootKey struct{}

// The sender owns the provisional connection through the exact grant. On a
// successful reply the supervisor takes it through the locator transaction.
type HarnessBoot struct {
	Valid        func(context.Context) bool
	Revoked      context.Context
	Admit        func(func() bool) bool
	AdmitContext func(context.Context, func() bool) bool
	Promoted     func() bool
	Finish       func(committed bool)
}

func WithHarnessBoot(ctx context.Context, allow func(HarnessBoot) func()) context.Context {
	return context.WithValue(ctx, harnessBootKey{}, allow)
}

func HarnessBootFrom(ctx context.Context) func(HarnessBoot) func() {
	allow, _ := ctx.Value(harnessBootKey{}).(func(HarnessBoot) func())
	return allow
}

// HarnessPredecessor binds a held attempt to the exact refusal that owns
// its executable. It contains no boot token or registration authority.
type HarnessPredecessor struct {
	Command     string
	Preparation string
	Generation  uint64
	Receipt     shimwire.LauncherHarnessRecovery
}

// HarnessHandoff locates a prepared command. No field is a bearer or a
// credential accepted by the boot registry.
type HarnessHandoff struct {
	Target       Locator
	Command      string
	Launcher     string
	Credential   [32]byte
	Agent        bool
	Conversation string
	Commitment   []byte
	Preparation  string
	Previous     *Locator
	Session      string
	SessionFile  string
	Fresh        bool
	Held         bool
	RetryOf      *HarnessPredecessor `json:",omitempty"`
}

// A zero observation or a revoked observation never authorizes an action.
// A terminal report has no live child and cannot authorize a boot.
type HarnessObservation struct {
	Valid        func() bool
	Revoked      context.Context
	Admit        func(func() bool) bool
	AdmitContext func(context.Context, func() bool) bool
	Terminal     bool
	Unsent       bool
	Recovery     *HarnessStartRecovery
	Fresh        bool
}

func (o HarnessObservation) Current() bool {
	return o.Valid != nil && o.Revoked != nil && o.Revoked.Err() == nil && o.Valid()
}

// HarnessStarts observes a real installed child that has not completed its
// readiness handshake. This evidence never identifies a serving owner.
type HarnessStarts interface {
	WatchStartingHarness(HarnessHandoff) HarnessObservation
}

type GenerationWatcher interface {
	WatchGeneration(Locator) HarnessObservation
}

type HarnessOwners interface {
	HarnessOwner(HarnessHandoff) func() bool
	WatchHarness(HarnessHandoff) HarnessObservation
	ServingGeneration(Locator) bool
}

type handoffKey struct{}

func WithHarnessHandoff(ctx context.Context, stage func(HarnessHandoff) error) context.Context {
	return context.WithValue(ctx, handoffKey{}, stage)
}

func HarnessHandoffFrom(ctx context.Context) func(HarnessHandoff) error {
	stage, _ := ctx.Value(handoffKey{}).(func(HarnessHandoff) error)
	return stage
}

type harnessCredentialKey struct{}

// WithHarnessCredential keeps the serving token valid until its launcher
// confirms the old process has stopped. The new shim must not dial before then.
func WithHarnessCredential(ctx context.Context, publish func(context.Context) error) context.Context {
	return context.WithValue(ctx, harnessCredentialKey{}, publish)
}

func HarnessCredentialFrom(ctx context.Context) func(context.Context) error {
	publish, _ := ctx.Value(harnessCredentialKey{}).(func(context.Context) error)
	return publish
}

// ErrHarnessRetirementChanged means the stop evidence for this particular
// challenge was revoked. A newer stop needs its own challenge.
var ErrHarnessRetirementChanged = fmt.Errorf("%w: retirement report changed", ErrHarnessUnconfirmed)

type harnessRetirementKey struct{}

// WithHarnessRetirement carries a nonblocking validity check through the
// credential callback and its claim transaction. No launcher lock spans I/O.
func WithHarnessRetirement(ctx context.Context, valid func() bool) context.Context {
	return context.WithValue(ctx, harnessRetirementKey{}, valid)
}

func HarnessRetirementFrom(ctx context.Context) func() bool {
	valid, _ := ctx.Value(harnessRetirementKey{}).(func() bool)
	return valid
}

func CheckHarnessRetirement(ctx context.Context) error {
	if valid := HarnessRetirementFrom(ctx); valid != nil && (ctx.Err() != nil || !valid()) {
		return ErrHarnessRetirementChanged
	}
	return nil
}

type harnessRecoveryKey struct{}

func WithHarnessRecovery(ctx context.Context, recovery *HarnessStartRecovery) context.Context {
	return context.WithValue(ctx, harnessRecoveryKey{}, recovery)
}

func HarnessRecoveryFrom(ctx context.Context) *HarnessStartRecovery {
	recovery, _ := ctx.Value(harnessRecoveryKey{}).(*HarnessStartRecovery)
	return recovery
}

var ErrSessionLookupUnavailable = errors.New("the pod's launcher cannot look a session up by its id")

var ErrResumeDirectoryUnknown = errors.New("the pod cannot show that its Oh My Pi takes --resume-in-cwd")

const BreakingDrift = "[breaks the pod] "

const CredentialRefreshCaller = "credential_refresh"

const OrphanSweepCaller = "orphan_sweep"

func Breaks(reason string) bool { return strings.HasPrefix(reason, BreakingDrift) }

func RoundReasons(reasons []string) string {
	ordered := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		if Breaks(reason) {
			ordered = append(ordered, reason)
		}
	}
	for _, reason := range reasons {
		if !Breaks(reason) {
			ordered = append(ordered, reason)
		}
	}
	return strings.Join(ordered, ", ")
}

// TakenPod is a launch's own replacement of a live pod or of a kept volume, which the daemon
// records before the runtime acts (`pod_replacements`).
type TakenPod struct {
	Operation  string
	Claim      claim.Token
	Issue      string
	PodUID     string
	Repository string
	Why        string
	Act        RecordedAct
	WithPod    bool
}

type LaunchTakes func(ctx context.Context, taken TakenPod) error

type LaunchTook func(ctx context.Context, taken TakenPod)

type Takes string

const (
	TakesPod    Takes = "pod"
	TakesVolume Takes = "volume"
)

type RecordedAct struct {
	Takes  Takes
	Target string
}

func PodAct(pod string) RecordedAct { return RecordedAct{Takes: TakesPod, Target: pod} }

func VolumeAct(sandbox string) RecordedAct { return RecordedAct{Takes: TakesVolume, Target: sandbox} }

type ActState int

const (
	ActUncertain ActState = iota
	ActNotMade
	ActMade
)

type ActReader interface {
	ReadAct(ctx context.Context, issue string, act RecordedAct, decide func(context.Context, ActState) error) error
}

var ErrTurnBusy = errors.New("another holds the pod's launch turn")

type ActRead func(ctx context.Context, act RecordedAct) (ActState, error)

var ErrPodGone = errors.New("the pod the locator records is not there")

// PodFailure is one failed start of an issue's pod, one try of an update whose old pod did not go (Update), or
// one pod whose launcher stopped answering (Frozen), which the daemon then ends. A failure of one agent in a
// pod that runs is none. Claim is the agent whose start failed, and empty for a frozen pod and an update. WaitedIn
// is the UID of the pod in which the start waited for its launcher: when that pod is found frozen too, both are one
// failure. Round is the round of the issue's tries in which the start began. Only the daemon knows it, so a runtime
// leaves it 0, and a failure without one belongs to the round in which it is recorded.
type PodFailure struct {
	Issue             string
	Claim             claim.Token
	Pod, PodUID, Node string
	Created           time.Time
	WaitedIn          string
	Round             int64
	Frozen, Update    bool
	At                time.Time
	Cause             string
}

// ErrPodFailed is a start that failed because of the issue's pod. The daemon counts it for the pod, so the
// agent is not charged for it.
var ErrPodFailed = errors.New("the pod of the issue failed")

type IssuePodReader interface {
	IssuePod(issue string) (pod string, read bool)
}

// IssuePodProcessState describes the Pod with a requested UID.
type IssuePodProcessState uint8

const (
	IssuePodProcessUnread IssuePodProcessState = iota
	IssuePodProcessAvailable
	IssuePodProcessUnavailable
	IssuePodProcessAbsent
)

type MemoryKillReportWaiter interface {
	WaitMemoryKillReports()
}

var ErrAwaitsPodUpdate = errors.New("the issue's pod was built without a slot or role this launch needs, and only its update round or its release replaces it")

func AwaitsPodUpdate(pod Locator, issue, lacks string) error {
	uid := ""
	if pod.Sandbox != nil {
		uid = pod.Sandbox.PodUID
	}
	return fmt.Errorf("%w: %w", ErrAwaitsPodUpdate, &AwaitingPodRound{
		Pod:    pod,
		Reason: fmt.Sprintf("the pod %s of %s, built without %s", uid, issue, lacks),
	})
}

type PodLack struct {
	Slot bool
	Role bool
}

func (l PodLack) Any() bool { return l.Slot || l.Role }

func (l PodLack) Names(slot claim.Agent, role claim.Role) string {
	if claim.Role(slot) == role {
		if l.Role {
			return string(role)
		}
		return ""
	}
	switch {
	case l.Slot && l.Role:
		return string(slot) + ", the slot of the claim's agent, and " + string(role) + ", the role of its step"
	case l.Role:
		return string(role) + ", the role of its step"
	case l.Slot:
		return string(slot) + ", the slot of the claim's agent"
	}
	return ""
}

func PodLacks(lacks func(name claim.Role) bool, slot claim.Agent, role claim.Role) PodLack {
	l := PodLack{Role: lacks(role)}
	if OtherSlot(slot, role) {
		l.Slot = lacks(claim.Role(slot))
	}
	return l
}

type IssuePodRoles interface {
	PodLacks(issue string, slot claim.Agent, role claim.Role) (pod string, lack PodLack)
}

// IssuePodPrograms names the live pod of the claim's issue whose launcher takes no run of an agent program: it does
// not run the program, or it gives the reports of its agent to the daemon, which takes none.
// The pod keeps the launcher that it was made with, so the claim can start that program only in a later pod.
// A pod whose launcher is not connected is not named, as after each restart of the daemon: its programs are
// unknown, and a role that runs a program there already would lose its conversation in a start without it.
// The start waits for that launcher, and then refuses a program that is missing with ErrProgramMissing.
type IssuePodPrograms interface {
	PodLacksProgram(token claim.Token, program string) (pod string, lacks bool)
}

// IssuePodSlots names the slots of the issue's live pod, its free places (claim.PodPlace) too, or the slots that
// the pod that is being made gets. While a launch builds that pod and its slots are not known yet, it names none
// and answers building: the launch may have read the issue's agents before the newest plan. Otherwise it names
// none where the issue has no live pod, and the next launch reads the agents anew.
type IssuePodSlots interface {
	IssuePodSlots(issue string) (slots []claim.Agent, building bool)
}

type PlanSlotsDrift interface {
	PodSlotsDrift(ctx context.Context, issue, podUID string) (DriftReasons, error)
}

type WorkerImageReader interface {
	WorkerImageReference(issue string) (image string, found bool)
}

type IssuePodReviewCommits interface {
	PodLacksReviewCommits(issue string, role claim.Role) (pod string, reason DriftReason, lacks bool)
}

// IssuePodSHA256ReviewHeads names the issue's live pod where its role-init cannot prepare a review
// of a SHA-256 repository's head, so a review launch at such a head waits for its round.
type IssuePodSHA256ReviewHeads interface {
	PodLacksSHA256ReviewHeads(issue string) (pod string, reason DriftReason, lacks bool)
}

type IssuePodMergedHeads interface {
	PodLacksMergedHeads(issue string) (pod string, lacks bool)
}

func JudgedRole(planned bool, slot claim.Agent, role claim.Role) claim.Role {
	if planned && OtherSlot(slot, role) {
		return claim.Role(slot)
	}
	return role
}

func JudgedLack(lack PodLack, judged, role claim.Role) PodLack {
	if judged != role {
		return PodLack{Slot: lack.Role}
	}
	return lack
}

func OtherSlot(slot claim.Agent, role claim.Role) bool {
	return slot != "" && claim.Role(slot) != role
}

type IssuePodDriftReader interface {
	IssuePodDrift(ctx context.Context, issue, podUID string, roles []claim.Role) (DriftReasons, error)
}

type IssuePodReplacer interface {
	ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) error
}

// IssuePodDeleter ends the pod that an issue has now, whatever its agents do, and answers its name. end says why,
// for the record of each agent in it. The name is empty when the issue has no pod, or its pod is ending already.
// The error is ErrTurnBusy while a start or another end holds the pod.
type IssuePodDeleter interface {
	DeleteIssuePod(ctx context.Context, issue, end string) (pod string, err error)
}

// UnsentReportReader reads what the launchers of a pod said of the reports that wait on its disk.
type UnsentReportReader interface {
	UnsentReports(issue, podUID string) UnsentReports
}

// UnsentReports counts the saved reports without a final answer that end with the disk of a pod. Unknown
// has one reason for each launcher whose reports are not in Count. It is empty again UnknownReportsBound after the
// last moment at which a launcher of the pod could still tell.
type UnsentReports struct {
	Count   int
	Unknown []string
}

// Keeps says why the pod must stay for its reports, or nothing.
func (u UnsentReports) Keeps(podUID string) string {
	switch {
	case u.Count > 0:
		return fmt.Sprintf("the pod %s holds %d unsent reports", podUID, u.Count)
	case len(u.Unknown) > 0:
		return fmt.Sprintf("it is not known if the pod %s holds unsent reports: %s", podUID, strings.Join(u.Unknown, "; "))
	}
	return ""
}

// UnknownReportsBound is how long a pod stays, or an ended launch stays open, for reports that nobody knows of: where
// no launcher can tell of them any more, where a start needs another pod, and while the launcher of an ended process
// is away.
const UnknownReportsBound = 5 * time.Minute

// UnansweredReportReader reads what the launcher of an ended process said of the reports that the process left
// and that Dispatch has not answered. known is false while that launcher can still tell and has not.
type UnansweredReportReader interface {
	UnansweredReports(loc Locator) (count int, known bool)
}

type LaunchSessionNamer interface {
	LaunchSession(loc Locator) (session string, named bool)
}

type PaneDataDirsNamer interface {
	PaneDataDirs(token claim.Token, backend Backend) []string
}

type PaneUserHelloChecker interface {
	CheckPaneUserHello(token claim.Token) error
}

type LaunchConfirmer interface {
	ConfirmLaunch(ctx context.Context, loc Locator) error
}

var ErrLaunchRecordMovedOn = errors.New("the launch record names another generation, or none")

type IssueSuspender interface {
	SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
		settle ...func(context.Context, ActRead) error) error
}

// IssueSuspenderWithReceipt binds cleanup to the Sandbox the outbox row authorized.
type IssueSuspenderWithReceipt interface {
	IssueSuspender
	SuspendIssueWithReceipt(ctx context.Context, issue, tree string, receipt IssueSuspensionReceipt, authorize func(context.Context) (bool, error),
		settle ...func(context.Context, ActRead) error) (resumed bool, err error)
}

type IssueSuspensionReceipt struct {
	Key               string
	SandboxUID        string
	SandboxGeneration int64
	BindSandbox       func(ctx context.Context, uid string, generation int64) error
	Reauthorize       func(context.Context) (bool, error)
}

var ErrSandboxChanged = errors.New("the Sandbox changed before cleanup")

type IssueVolumeReader interface {
	IssueKeepsVolume(issue string, since time.Time) bool
}

// IssueVolumeRecoveryReader reads whether the old volume is kept and whether the current configuration can reuse it.
type IssueVolumeRecoveryReader interface {
	IssueVolumeRecovery(issue string, since time.Time) IssueVolumeRecovery
}

// IssueVolumeRecovery describes the volume that predates the update round.
type IssueVolumeRecovery struct {
	Kept      bool
	BlockedBy string
}

type GatewayClassWriter interface {
	WriteGatewayClass(ctx context.Context, target GatewayClassTarget) (GatewayClassWrite, error)
	SetGatewayClassBoot(bootID int64) error
	GatewayClassDifferences(ctx context.Context) ([]GatewayClassTarget, error)
}

type GatewayClassTarget struct {
	Issue      string
	Controller bool
	Sandbox    string
	SandboxUID string
}

func (t GatewayClassTarget) Validate() error {
	named := 0
	for _, set := range []bool{t.Issue != "", t.Controller, t.Sandbox != ""} {
		if set {
			named++
		}
	}
	if named != 1 {
		return fmt.Errorf("a gateway-class target names %d of an issue (%q), the controller (%t) and a Sandbox (%q), want exactly one",
			named, t.Issue, t.Controller, t.Sandbox)
	}
	return nil
}

type GatewayClassOutcome int

const (
	GatewayClassWritten GatewayClassOutcome = iota + 1
	GatewayClassNothingToWrite
	GatewayClassGone
	GatewayClassRefused
	GatewayClassUnpinned
)

func (o GatewayClassOutcome) String() string {
	switch o {
	case GatewayClassWritten:
		return "written"
	case GatewayClassNothingToWrite:
		return "nothing to write"
	case GatewayClassGone:
		return "gone"
	case GatewayClassRefused:
		return "refused"
	case GatewayClassUnpinned:
		return "unpinned"
	}
	return fmt.Sprintf("GatewayClassOutcome(%d)", int(o))
}

type GatewayClassWrite struct {
	Outcome    GatewayClassOutcome
	SandboxUID string
}

type ProjectPods interface {
	IssueSuspender
	ProjectSandboxes(ctx context.Context) ([]ProjectSandbox, error)
	ProjectSandboxesFromAPI(ctx context.Context) ([]ProjectSandbox, error)
	DeleteProjectSandbox(ctx context.Context, name string) error
	ReleaseProjectController(ctx context.Context, token claim.Token) error
}

type ProjectSandboxKind string

const (
	ProjectSandboxIssue      ProjectSandboxKind = "issue"
	ProjectSandboxController ProjectSandboxKind = "controller"
	ProjectSandboxCache      ProjectSandboxKind = "cache"
	ProjectSandboxProbe      ProjectSandboxKind = "probe"
	ProjectSandboxUnknown    ProjectSandboxKind = "unknown"
)

type ProjectSandbox struct {
	Name            string
	Kind            ProjectSandboxKind
	Issue           string
	Tree            string
	PodUID          string
	ConfiguredImage bool
}

type workspaceReadBudgetKey struct{}

func WithWorkspaceReadBudget(ctx context.Context, budget time.Duration) context.Context {
	return context.WithValue(ctx, workspaceReadBudgetKey{}, budget)
}

func WorkspaceReadBudget(ctx context.Context, defaultBudget time.Duration) time.Duration {
	if budget, ok := ctx.Value(workspaceReadBudgetKey{}).(time.Duration); ok {
		return max(budget, defaultBudget)
	}
	return defaultBudget
}

type WorkspaceWorkReader interface {
	WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (WorkspaceWork, error)
}

type PodWorkspaceReader interface {
	PodWorkspaceWork(ctx context.Context, issue string, mergedHeads []string) (WorkspaceWork, error)
}

var ErrShimCannotReadWorkspace = errors.New("the role's shim cannot read the workspace")

var ErrNoWorkspaceReader = errors.New("no reader in the issue's pod can read its workspace")

type NoWorkspaceReaderError struct {
	Issue       string
	PodUID      string
	Evidence    []string
	ShimRefused bool
}

func (e *NoWorkspaceReaderError) Error() string {
	return fmt.Sprintf("read %s's workspace: %v: pod %s: %s", e.Issue, ErrNoWorkspaceReader, e.PodUID, strings.Join(e.Evidence, "; "))
}

func (e *NoWorkspaceReaderError) Is(target error) bool { return target == ErrNoWorkspaceReader }

type WorkspaceWork struct {
	Head          string
	Changed       bool
	Commits       []string
	Count         int
	PodUID        string
	MergedHeads   []string
	OriginHeld    []string
	SideHeadsRead bool
}

func (w WorkspaceWork) HoldsWork() bool { return w.Changed || w.Count > 0 }

func ReadAttrs(by string, allHeads bool, pod string, work WorkspaceWork, err error) []any {
	scope := shimwire.ReadScope(allHeads)
	if err != nil {
		return []any{"workspaceRead", "failed", "workspaceReadBy", by, "workspaceReadScope", scope, "workspaceReadPod", pod,
			"workspaceReadError", err.Error()}
	}
	found := "found no work"
	if work.HoldsWork() {
		found = "found work"
	}
	return []any{"workspaceRead", found, "workspaceReadBy", by, "workspaceReadScope", scope, "workspaceReadPod", pod,
		"workspaceHead", work.Head, "workspaceChanged", work.Changed, "workspaceCommits", work.Commits, "workspaceCommitCount", work.Count,
		"workspaceMergedHeads", work.MergedHeads, "workspaceOriginHeld", work.OriginHeld}
}

var ErrWorkspaceSideHeadsNotRead = errors.New("workspace reader did not affirm that its read counted side heads")

func WorkspaceWorkOf(answer shimwire.WorkspaceWorkResult) (work WorkspaceWork, refused string, err error) {
	if err := answer.Validate(); err != nil {
		return WorkspaceWork{}, "", err
	}
	if !answer.OK {
		return WorkspaceWork{}, answer.Error, nil
	}
	if !answer.SideHeads && !answer.AllHeads && !answer.Changed && answer.Count == 0 {
		return WorkspaceWork{}, "", ErrWorkspaceSideHeadsNotRead
	}
	return WorkspaceWork{Head: answer.Head, Changed: answer.Changed, Commits: answer.Commits, Count: answer.Count,
		SideHeadsRead: answer.SideHeads || answer.AllHeads}, "", nil
}

type KeptPodStart func(ctx context.Context, issue, podUID string, keptSince time.Time) error

type KeptPodUnrecorded struct {
	PodUID    string
	KeptSince time.Time
	Err       error
}

func (e KeptPodUnrecorded) Error() string {
	return fmt.Sprintf("pod %s of the kept volume made %s could not be recorded for the issue's update round, so no role starts in it: %v",
		e.PodUID, e.KeptSince.UTC().Format(time.RFC3339), e.Err)
}

func (e KeptPodUnrecorded) Unwrap() error { return e.Err }

type MemoryGuardKilled func(ctx context.Context, issue string, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error

type ControllerMemoryGuardKilled func(ctx context.Context, token claim.Token, podUID string, report shimwire.LauncherMemoryKill) error

type VolumeReported func(ctx context.Context, issue, podUID string, report shimwire.LauncherVolumeReport) error

type RoundPodEnds func(ctx context.Context, token claim.Token, podUID string, repo ghrepo.Repository) (bool, error)

func RegistrationDeadline(boot time.Duration, intervals int, grace time.Duration) time.Duration {
	return boot*time.Duration(intervals) + grace
}

type Known struct {
	Claim      claim.Token
	Locator    *Locator
	Backend    Backend
	Generation uint64
}

func (k Known) Validate() error {
	if k.Claim == "" {
		return errors.New("known claim: no claim token")
	}
	if k.Locator == nil {
		return nil
	}
	if err := k.Locator.Validate(); err != nil {
		return fmt.Errorf("known claim %s: %w", k.Claim, err)
	}
	if k.Locator.Claim != k.Claim {
		return fmt.Errorf("known claim %s: its locator is claim %s's process", k.Claim, k.Locator.Claim)
	}
	return nil
}

type TaskScopeTracker interface {
	TrackTaskScope(context.Context, Locator, uint64) error
}

type TaskScopeEndReader interface {
	TaskScopeEnd(context.Context, Locator, uint64) (bool, error)
}

type NativeTaskScopeEndReader interface {
	NativeIssuePod(context.Context, string) (string, error)
	NativeTaskScopeEnd(context.Context, Locator, uint64, *time.Time) (bool, error)
}

type TaskScopeStopper interface {
	// StopTaskScope returns nil only with proof that the exact generation's process scope has ended.
	// Sending a stop signal or losing contact with the process is not proof.
	StopTaskScope(context.Context, Locator, uint64) error
}

var ErrTaskPodHeld = errors.New("the task's selected team pod or role slot is unavailable")

var ErrTaskPreparation = errors.New("the task process was held before starting")

type TaskPodPlacement interface {
	TaskPodPlacement(context.Context, string, claim.Agent, claim.Role) (string, PodLack, error)
}

type TaskGitHubRole struct {
	App     string
	Profile string
}

// OrderProcessStart registers one physical launch. A revoke result of true
// proves the backend cannot create the process. Otherwise a stop waits for finish.
type OrderProcessStart func(ctx context.Context, issue string, revoke func(context.Context) (bool, error)) (FinishProcessStart, error)

// FinishProcessStart reports a known outcome with nil. An unanswered launch
// supplies the operation that must succeed before a stop or replacement.
type FinishProcessStart func(unresolved func(context.Context) error)

var ErrProcessStartStopped = errors.New("the issue stopped before process creation")

// ErrReportsWait says that the launcher starts no run yet, because Dispatch has not answered a report that the
// run before saved. Only the login of that run can send it, and the next run ends that login.
var ErrReportsWait = wait.New("the start waits for the answer to a report of the run before")

// ErrPreparedCheckoutNeedsScopeProof marks a prepared Start whose checkout failed and whose scope may still run.
var ErrPreparedCheckoutNeedsScopeProof = errors.New("the prepared task start could not open its checkout and needs scope-end proof")

// ErrProgramMissing says that the launcher of the pod takes no run of the agent program of the start.
var ErrProgramMissing = wait.New("the pod's launcher is too old to run the agent program of this start")

var ErrNoProcessStarted = errors.New("the launch returned before it started a process")

type noProcessStarted struct{ error }

func (e noProcessStarted) Unwrap() error { return e.error }

func (e noProcessStarted) Is(target error) bool { return target == ErrNoProcessStarted }

func NoProcessStarted(err error) error {
	if err == nil || errors.Is(err, ErrNoProcessStarted) {
		return err
	}
	return noProcessStarted{err}
}

// TaskWorktree names a local working copy and the revision from which to create it.
type TaskWorktree struct {
	Name     string
	Revision string
}

type SpawnSpec struct {
	TaskRepositoryCredential *TaskGitHubRole
	TaskWorktree             *TaskWorktree `json:",omitempty"`
	TaskPodUID               string
	PrepareTaskPodStart      func(context.Context, Locator) error `json:"-"`
	CheckProcessStart        func(context.Context) error          `json:"-"`
	OrderProcessStart        OrderProcessStart                    `json:"-"`
	WaitForPodRound          bool

	TaskScope       bool
	Claim           claim.Token
	Project         string
	Tree            string
	Issue           string
	KeepIssueVolume bool
	Role            claim.Role
	RoleType        string
	// ServesAs is the built-in role whose program and skills a role of a plan or a repository takes. It is
	// empty for a built-in role, and for a role of a plan or a repository that the worker shim runs.
	ServesAs      claim.Role
	Generation    uint64
	BootToken     string
	Env           map[string]string
	Secrets       map[string]string
	Prompt        PromptParts
	Repository    ghrepo.Repository
	DefaultBranch string
	// CurrentRepository is GitHub's current name for Repository when Repository is a configured rename's old name:
	// an issue's record holds it while the runtime keeps the issue's checkout under that name, and a task's placement
	// holds it while Dispatch still names it. Telemetry names this one; the workspace stays under Repository.
	CurrentRepository  ghrepo.Repository
	ResumeSessionFile  string
	ResumeSessionID    string
	ResumeSession      string
	ResumeByAgent      bool
	Plugins            *PluginInstall
	InPlaceOfResume    bool
	Variants           []Variant
	IssueTrailer       string
	Backend            Backend
	ReviewHead         string
	ReviewBase         string
	ReviewBaseRef      string
	ReviewComparison   string
	ReviewCheckoutOnly bool
	// ReviewTask is the classification of a native task. A nil value uses the phase role.
	ReviewTask   *bool
	Model        string
	MergedHeads  []string
	PlanRole     bool
	PhaseCommits PhaseCommits

	AgentProgram string

	CodexFreshGeneration uint64
	CodexHomeGeneration  uint64
}

// ReviewsRecordedCommits reports whether the launch needs review worker capabilities.
func (s SpawnSpec) ReviewsRecordedCommits() bool {
	if s.ReviewTask != nil {
		return *s.ReviewTask
	}
	return s.PhaseCommits.Known && plan.ReviewWorker(s.Role, s.PhaseCommits.Commits)
}

type PhaseCommits struct {
	Known   bool
	Commits bool
}

const OhMyPiDefaultModel = "@default"

func (s SpawnSpec) OhMyPiModel() string {
	if s.Model != "" {
		return s.Model
	}
	return OhMyPiDefaultModel
}

func (s SpawnSpec) OwnConfigFiles(byRole map[claim.Role][]string) []string {
	if s.PlanRole || s.Backend == BackendCodex {
		return nil
	}
	return byRole[s.Role]
}

const RoleProfileVariable = "LEGION_ROLE_PROFILE"

const LegacyRoleProfile = "legacy"

const RebuiltRoleProfile = "rebuilt"

func (s SpawnSpec) RoleProfile() string {
	if profile := s.Env[RoleProfileVariable]; profile != "" {
		return profile
	}
	return LegacyRoleProfile
}

const RoleTypeVariable = "LEGION_ROLE_TYPE"
const GeneratedRetroVariable = "LEGION_GENERATED_RETRO"

type Variant struct {
	Experiment       string
	Name             string
	ConfigFiles      []string
	ConfigFilesField string
	MemoryBlock      bool
	Roles            []claim.Role
}

func (variant Variant) Reaches(role claim.Role) bool {
	return variant.Roles == nil || slices.Contains(variant.Roles, role)
}

func VariantOverlays(variants []Variant) []string {
	var files []string
	for _, variant := range variants {
		files = append(files, variant.ConfigFiles...)
	}
	return files
}

type RoleOverlayValue struct {
	Variant *Variant
	Files   []string
}

func RoleOverlayValues(role claim.Role, own []string, variants []Variant) []RoleOverlayValue {
	var values []RoleOverlayValue
	if role != claim.RoleController {
		for i, variant := range variants {
			if len(variant.ConfigFiles) > 0 && variant.Reaches(role) {
				values = append(values, RoleOverlayValue{Variant: &variants[i], Files: slices.Concat(own, variant.ConfigFiles)})
			}
		}
	}
	if len(values) == 0 {
		values = []RoleOverlayValue{{Files: own}}
	}
	read := make(map[string]struct{}, len(values))
	distinct := values[:0]
	for _, value := range values {
		joined := strings.Join(value.Files, ":")
		if _, done := read[joined]; done || len(value.Files) == 0 {
			continue
		}
		read[joined] = struct{}{}
		distinct = append(distinct, value)
	}
	return distinct
}

type PluginInstall struct {
	PiLegion, PiEnvoy string
	Contract          int
}

const PluginScope = "@sjawhar"

const (
	PiLegionPackage = PluginScope + "/pi-legion"
	PiEnvoyPackage  = PluginScope + "/pi-envoy"
)

type PromptParts struct {
	RolePromptPaths            []string
	RepositoryRole             string
	Addressing                 string
	PlanGuidancePath           string
	DeploymentInstructionsPath string
	VariantInstructions        []VariantInstruction
}

type VariantInstruction struct {
	Experiment string
	Arm        string
	Path       string
	LiveTrial  bool
}

type ObservationKind string

const (
	Alive              ObservationKind = "alive"
	Gone               ObservationKind = "gone"
	NotRecordedProcess ObservationKind = "not_recorded_process"
	Uncertain          ObservationKind = "uncertain"
	StaleAddress       ObservationKind = "stale_address"
)

type PodEndReading string

const (
	PodEndNotOurs PodEndReading = "pod_end_not_ours"
	PodEndOurs    PodEndReading = "pod_end_ours"
)

type DeathCauseKind string

const (
	DeathMemoryLimit     DeathCauseKind = "memory_limit"
	DeathMemoryRequest   DeathCauseKind = "memory_request"
	DeathDiskLimit       DeathCauseKind = "disk_limit"
	DeathDiskRequest     DeathCauseKind = "disk_request"
	DeathMissingCheckout DeathCauseKind = "checkout_mismatch"
	// DeathPodFroze is the end of a pod whose launcher did not answer. The daemon counts it for the pod.
	DeathPodFroze DeathCauseKind = "pod_froze"
)

type DeathCause struct {
	Kind                DeathCauseKind
	Limit               int64
	Container           string
	Use, Request        int64
	TestDatabaseCounted bool
}

type Observation struct {
	Locator     Locator
	Kind        ObservationKind
	At          time.Time
	Detail      string
	Displaced   bool
	AfterTurn   bool
	OutOfMemory bool
	EndReading  PodEndReading
	Cause       DeathCause
	PodEnd      string
}

const PodEndRunes = 400

func PodEnd(reason, message string) string {
	if reason == "" {
		return ""
	}
	end := reason
	if message != "" {
		end += ": " + message
	}
	return redact.Runes(end, PodEndRunes)
}

type GitIdentity struct {
	Name  string
	Email string
}

func (id GitIdentity) Env() map[string]string {
	return map[string]string{
		"JJ_USER": id.Name, "JJ_EMAIL": id.Email,
		"GIT_AUTHOR_NAME": id.Name, "GIT_AUTHOR_EMAIL": id.Email,
		"GIT_COMMITTER_NAME": id.Name, "GIT_COMMITTER_EMAIL": id.Email,
	}
}

const RoleIdentitiesVariable = "LEGION_ROLE_IDENTITIES"

type roleIdentity struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func RoleIdentities(identities map[claim.Role]GitIdentity) string {
	table := make(map[claim.Role]roleIdentity, len(identities))
	for role, id := range identities {
		table[role] = roleIdentity(id)
	}
	encoded, _ := json.Marshal(table)
	return string(encoded)
}

func ReadRoleIdentities(value string) (map[claim.Role]GitIdentity, string) {
	if value == "" {
		return nil, "empty"
	}
	var read map[string]*roleIdentity
	if err := json.Unmarshal([]byte(value), &read); err != nil || read == nil {
		return nil, "not a JSON object of each role's name and email"
	}
	table := map[claim.Role]GitIdentity{}
	for _, name := range slices.Sorted(maps.Keys(read)) {
		role, identity := claim.Role(name), read[name]
		switch {
		case !claim.IsRole(role):
			return nil, fmt.Sprintf("a table with %q, which is no role", name)
		case identity == nil || identity.Name == "":
			return nil, "a table with an empty name for " + name
		case identity.Email == "":
			return nil, "a table with an empty email for " + name
		case strings.ContainsAny(identity.Name, "\r\n"):
			return nil, "a table with a line break in the name of " + name
		case strings.ContainsAny(identity.Email, "\r\n"):
			return nil, "a table with a line break in the email of " + name
		}
		table[role] = GitIdentity(*identity)
	}
	return table, ""
}

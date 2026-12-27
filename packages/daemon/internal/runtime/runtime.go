package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	ReplacePod(ctx context.Context, k Known, due func(context.Context) error) (RoundMark, error)
	CleanupTree(ctx context.Context, tree string) error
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

var ErrSessionFileMissing = errors.New("the recorded session file is missing")

var ErrSessionStore = errors.New("the session store could not be asked")

var ErrProjectReleased = errors.New("the project release holds every pod of the project until the daemon's next boot")

var ErrPreviousTreeInUse = errors.New("the issue's previous tree still holds its Sandbox")

var ErrAwaitingPodRound = errors.New("the launch waits for its pod's update round")

type AwaitingPodRound struct {
	Pod    Locator
	Reason string
}

func (e *AwaitingPodRound) Error() string { return ErrAwaitingPodRound.Error() + ": " + e.Reason }

func (e *AwaitingPodRound) Is(target error) bool { return target == ErrAwaitingPodRound }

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

type TakenPod struct {
	Operation  string
	Claim      claim.Token
	Issue      string
	PodUID     string
	Repository string
	Why        string
	Act        RecordedAct
	WithPod    bool
	Work       WorkspaceWork
	Err        error
}

func (t TakenPod) Tells() bool { return t.Err != nil || t.Work.HoldsWork() }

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

// ErrPodDecided is answered for the pod a round or a launch decided to replace and that stands
// until the next launch into its Sandbox evicts it. The decision is the act: no reader may read
// that pod as gone, no drift of it opens a round, and each member's pod replacement hold stands.
var ErrPodDecided = errors.New("the daemon decided to replace the pod, which stands until the next launch evicts it")

type IssuePodReader interface {
	IssuePod(issue string) (pod string, read bool)
}

type MemoryKillReportWaiter interface {
	WaitMemoryKillReports()
}

type CallerPod struct {
	UID        string
	Issue      string
	Controller bool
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
// of a SHA-256 repository's 64-digit head, so a review launch at such a head waits for its round.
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
	ReplaceIssuePod(ctx context.Context, issue, podUID string, due func(context.Context) error) (RoundMark, error)
}

// CheckedIssuePodReplacer records an update round's decision over the issue's pod podUID names,
// under that pod's launch turn, as IssuePodReplacer does, but lets apply decide inside the turn
// whether and when the decision is written: apply calls mark at most once, and the mark lands
// before apply returns, so a transaction apply holds stays open around it.
// mark reads the recorded pod again, live, before it writes. Where that pod is no longer the
// Sandbox's, because it went or another instance stands, mark writes nothing and answers an error
// wrapping ErrPodGone, and a call whose apply returns that error answers no RoundMark (the zero
// value) with it.
type CheckedIssuePodReplacer interface {
	ReplaceCheckedIssuePod(ctx context.Context, issue, podUID string, op RoundOperation,
		apply func(ctx context.Context, mark func() error, replay bool) error) (RoundMark, error)
}

// RoundOperation names the caller's operation, which a round's mark carries beside the pod uid, so
// that a retry of that operation can tell its own mark from another's: a caller whose own commit is
// lost after the mark landed calls again with the same operation and replays its own decision.
// A call that names the pod of a mark its own operation made runs apply with replay true, under the
// pod's launch turn; that apply's mark writes nothing, answers nil, and the call answers Marked,
// because the mark stands. Any other mark over that pod, one another operation made, one made with
// no operation, or a launch's own decision, answers AlreadyMarked and runs no apply. An empty
// operation records none, so nothing replays it, and the call behaves exactly as IssuePodReplacer
// does: it reads a round's own mark alone, so a pod that a launch decided, named by displaced-pod
// only, still reaches apply. A caller that names an operation reads every other decision over that
// pod as foreign, a launch's own included.
type RoundOperation string

// ErrMarkSpent is the answer of a round's mark called a second time, or after its apply returned;
// such a call writes nothing.
var ErrMarkSpent = errors.New("the round's mark was already written, or its apply returned")

// RoundMark is which branch an update round's replacement took. Only Marked wrote the round's
// decision, or replayed one its own operation had written. AlreadyMarked and PodGone ran no
// caller's callback and wrote nothing; Declined ran it,
// and it wrote nothing. A replacement that fails before its mark answers no RoundMark (the zero
// value) with its error, its mark's own ErrPodGone included, and one that fails after its mark
// (its roles' stop, or the caller's apply) answers Marked with that error.
type RoundMark int

const (
	// Marked: the caller's callback ran, and the Sandbox records the round's decision over the
	// recorded pod.
	Marked RoundMark = iota + 1
	// AlreadyMarked: the Sandbox already records a decision over the recorded pod that the caller's
	// own operation did not make, so no callback ran and nothing was written; the roles still
	// running in the pod were asked to stop.
	AlreadyMarked
	// PodGone: the recorded pod is not the Sandbox's (no Sandbox, a Suspended one, or another
	// instance stands), so no callback ran and nothing was written.
	PodGone
	// Declined: the caller's apply returned without calling its mark, so nothing was written and no
	// role was stopped.
	Declined
)

func (m RoundMark) String() string {
	switch m {
	case Marked:
		return "marked"
	case AlreadyMarked:
		return "already_marked"
	case PodGone:
		return "pod_gone"
	case Declined:
		return "declined"
	}
	return "none"
}

// PodIdentity is one instance of an issue's pod: its name, and the UID the caller recorded when it
// selected that instance. The UID is never read again from the live pod.
type PodIdentity struct {
	Name string
	UID  string
}

// EvictOutcome is the API server's answer to an eviction of one recorded pod instance. No outcome
// wrote to any pod other than that instance.
type EvictOutcome int

const (
	// Evicted: the recorded instance is ending; its successor is built from the Sandbox's template.
	Evicted EvictOutcome = iota + 1
	// Replaced: the pod of that name is another instance, and nothing was written. The caller reads
	// again and decides again; it never retries with the other instance's UID in the same decision.
	Replaced
	// Absent: no pod of that name exists, and nothing was written. The caller reads again.
	Absent
	// BudgetRefused: a disruption budget refused the eviction, and nothing was written. The caller
	// holds and retries within the same bounded decision.
	BudgetRefused
)

func (o EvictOutcome) String() string {
	switch o {
	case Evicted:
		return "evicted"
	case Replaced:
		return "replaced"
	case Absent:
		return "absent"
	case BudgetRefused:
		return "budget_refused"
	}
	return "unknown"
}

var ErrNoPodIdentity = errors.New("the eviction names no recorded pod instance")

// IssuePodEvicter ends one recorded instance of an issue's pod with a policy/v1 eviction whose UID
// precondition is that instance's, so the API server refuses it for any other instance. The caller
// holds the pod's launch turn from the selection of the instance through the call.
type IssuePodEvicter interface {
	EvictIssuePod(ctx context.Context, issue string, pod PodIdentity) (EvictOutcome, error)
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

type IssueVolumeReader interface {
	IssueKeepsVolume(issue string, since time.Time) bool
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
	PodWorkspaceReader
	ProjectSandboxes(ctx context.Context) ([]ProjectSandbox, error)
	ProjectSandboxesFromAPI(ctx context.Context) ([]ProjectSandbox, error)
	ReadUnpushed(ctx context.Context, read UnpushedRead, token claim.Token) (UnpushedWork, error)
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

type SpawnSpec struct {
	Claim             claim.Token
	Project           string
	Tree              string
	Issue             string
	Role              claim.Role
	Generation        uint64
	BootToken         string
	Env               map[string]string
	Secrets           map[string]string
	Prompt            PromptParts
	Repository        ghrepo.Repository
	DefaultBranch     string
	ResumeSessionFile string
	ResumeSessionID   string
	ResumeSession     string
	ResumeByAgent     bool
	Plugins           *PluginInstall
	InPlaceOfResume   bool
	Variants          []Variant
	IssueTrailer      string
	Backend           Backend
	ReviewHead        string
	ReviewBase        string
	Model             string
	MergedHeads       []string
	PlanRole          bool
	PhaseCommits      PhaseCommits

	CodexFreshGeneration uint64
	CodexHomeGeneration  uint64
	// RoundFence is the decision this launch's caller read before it started, and the only one the
	// launch may carry out. A nil fence is an unguarded start, exactly as before this field.
	RoundFence *RoundFence
}

// RoundFence is the round mark a launch's caller owns. The launch re-reads the Sandbox under the
// pod's launch turn, before it writes a template or asks for an eviction, and goes on only over
// that mark: with both fields set, the Sandbox's round mark must name PodUID and carry Operation,
// so another operation's mark, a mark over another pod, and a launch's own decision over another
// pod each stop it; a pod that is gone whose round mark still names it with that operation is the
// caller's own replacement, and the launch goes on and judges what stands. With both fields empty,
// the caller saw no decision, so the launch goes on only while the Sandbox records none. One field
// set and the other empty is a caller's mistake, answered at once as an error, with no wait and
// nothing written. A fence that does not hold is answered with *AwaitingPodRound, which the
// supervisor waits on and retries, and nothing is written.
type RoundFence struct {
	PodUID    string
	Operation RoundOperation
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
	if s.PlanRole {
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
	DeathMemoryLimit   DeathCauseKind = "memory_limit"
	DeathMemoryRequest DeathCauseKind = "memory_request"
	DeathDiskLimit     DeathCauseKind = "disk_limit"
	DeathDiskRequest   DeathCauseKind = "disk_request"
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

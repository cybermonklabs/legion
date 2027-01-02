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
	PodRepository(ctx context.Context, k Known) (string, error)
	CleanupTree(ctx context.Context, tree string) error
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

// ActorDeleter is a runtime that deletes an issue's actor and its volume on the operator's word that
// the issue's work is rescued (`legion actor delete --issue KEY --rescued`). It deletes nothing while
// the actor holds a saved report with no final answer, or a saved request it cannot read, and
// returns *ActorHeldError then. It checks and deletes one actor, named by its UID, so a new actor of
// the issue that starts between the check and the delete stays. An issue with no actor returns an
// error that wraps ErrNoActor. A second call finishes a delete that stopped halfway, which leaves
// the actor in DELETING, perhaps with its volume.
type ActorDeleter interface {
	DeleteRescuedIssueActor(ctx context.Context, issue string) error
}

// ErrNoActor is the refusal of DeleteRescuedIssueActor for an issue that has no actor and no volume
// of one, as for a key that was typed wrong. IssueSleeper answers it too, for a key or an actor that no
// live owner record names: the quiet decision then drops the actor.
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

var ErrSessionLookupUnavailable = errors.New("the pod's launcher cannot look a session up by its id")

var ErrResumeDirectoryUnknown = errors.New("the pod cannot show that its Oh My Pi takes --resume-in-cwd")

const CredentialRefreshCaller = "credential_refresh"

const OrphanSweepCaller = "orphan_sweep"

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

type WorkerImageReader interface {
	WorkerImageReference(issue string) (image string, found bool)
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
		settle ...func(context.Context) error) error
}

var ErrSandboxChanged = errors.New("the Sandbox changed before cleanup")

type IssueVolumeReader interface {
	IssueKeepsVolume(issue string, since time.Time) bool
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

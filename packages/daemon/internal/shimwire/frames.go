package shimwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const (
	TypeHello                        = "hello"
	TypeHelloAck                     = "hello_ack"
	TypeNegotiateProtocol            = "negotiate_protocol"
	TypePrompt                       = "prompt"
	TypeResponse                     = "response"
	TypeGetState                     = "get_state"
	TypeHandoff                      = "handoff"
	TypeAgentStart                   = "agent_start"
	TypeAgentEnd                     = "agent_end"
	TypeToolExecutionStart           = "tool_execution_start"
	TypeToolExecutionEnd             = "tool_execution_end"
	TypePromptResult                 = "prompt_result"
	TypeShutdown                     = "shutdown"
	TypeRPCChunk                     = "rpc_chunk"
	TypeHello2                       = "hello2"
	TypeAgentSecretsEnrollment       = "agent-secrets-enrollment"
	TypeAgentSecretsEnrollmentResult = "agent-secrets-enrollment-result"
	TypeAgentSecretsToken            = "agent-secrets-token"
	TypeAgentSecretsTokenResult      = "agent-secrets-token-result"
	TypeLauncherHello                = "launcher_hello"
	TypeLauncherHelloAck             = "launcher_hello_ack"
	TypeLauncherState                = "launcher_state"
	TypeLauncherStart                = "launcher_start"
	TypeLauncherStartResult          = "launcher_start_result"
	TypeLauncherStop                 = "launcher_stop"
	TypeLauncherStopResult           = "launcher_stop_result"
	TypeLauncherRestored             = "launcher_restored"
	TypeReadUnpushed                 = "read-unpushed"
	TypeReadUnpushedResult           = "read-unpushed-result"
	TypeWorkspaceWork                = "workspace-work"
	TypeWorkspaceWorkResult          = "workspace-work-result"
	TypeLauncherMemoryKill           = "launcher_memory_kill"
	TypeLauncherVolumeReport         = "launcher_volume_report"
	TypeLauncherLeakCheck            = "launcher_leak_check"
	TypeLauncherLeakCheckResult      = "launcher_leak_check_result"
	TypeLauncherAdopt                = "launcher_adopt"
	TypeLauncherAdoptResult          = "launcher_adopt_result"
	TypeLauncherRefreshGitHub        = "launcher_refresh_github"
	TypeLauncherRefreshGitHubResult  = "launcher_refresh_github_result"
	TypeLauncherSavedList            = "launcher_saved_list"
	TypeLauncherSavedListResult      = "launcher_saved_list_result"
	TypeLauncherDrain                = "launcher_drain"
	TypeLauncherDrainTaken           = "launcher_drain_taken"
	TypeLauncherEndChildren          = "launcher_end_children"
	TypeLauncherChildrenEnded        = "launcher_children_ended"
	TypeLauncherChildrenEndedTaken   = "launcher_children_ended_taken"
	TypeTurnEndAck                   = "turn_end_ack"
)

const SyntheticModel = "<synthetic>"

const (
	MaxFrameBytes       = 1 << 20
	ChunkPayloadBytes   = 256 << 10
	MaxReassembledBytes = 64 << 20
	MaxHelloBytes       = 4096
)

var (
	ErrNotAFrame      = errors.New("shimwire: line is not a JSON object")
	ErrMalformedFrame = errors.New("shimwire: malformed frame")
)

type Frame interface {
	FrameType() string
}

type Hello struct {
	BootToken string `json:"bootToken"`
}

type AgentSecretsHello struct {
	Thumbprint string `json:"thumbprint"`
	PodToken   string `json:"podToken"`
}

type Hello2 struct {
	BootToken    string             `json:"bootToken"`
	AgentSecrets *AgentSecretsHello `json:"agentSecrets,omitempty"`
	ModelTotals  bool               `json:"modelTotals,omitempty"`
	// TurnEnds says the shim numbers each agent_end (turnEnd) and, after this hello, sends again
	// each end the daemon did not acknowledge. A shim from before numbered turn ends omits it.
	TurnEnds bool `json:"turnEnds,omitempty"`
}

// AgentSecretsEnrollment asks for the enrolment to be written. Generation names the run it belongs to,
// and a launcher refuses one that is not its present run. A daemon that speaks to a shim omits it.
type AgentSecretsEnrollment struct {
	ID           string `json:"id"`
	EnrollmentID string `json:"enrollmentId"`
	Generation   uint64 `json:"generation,omitempty"`
}

type AgentSecretsEnrollmentResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// AgentSecretsToken asks for the pod's projected token. Generation reads as in AgentSecretsEnrollment.
type AgentSecretsToken struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation,omitempty"`
}

type AgentSecretsTokenResult struct {
	ID       string `json:"id"`
	OK       bool   `json:"ok"`
	PodToken string `json:"podToken,omitempty"`
	Error    string `json:"error,omitempty"`
}

// LauncherHello opens a launcher's connection to the daemon. With Actor, it opens the actor link of
// `legion launcher --actor`, PID 1 of an Agent Substrate actor: it names no role, Sandbox is the
// actor's name, PodUID the actor's UID, and Token the actor token for the launcher audience. The
// daemon answers it with launcher_adopt, which names the roles the actor runs; each of those roles
// then says hello on a connection of its own with an actor token in place of a launcher token of
// its own. ActivationUID is, on the actor link, the activation that Agent Substrate wrote to the
// actor's SystemInfo directory, or empty when the launcher cannot read it: the daemon gates each
// adoption and start on it, and takes it as proof of which activation runs.
type LauncherHello struct {
	Token              string   `json:"token"`
	Sandbox            string   `json:"sandbox"`
	Role               string   `json:"role"`
	PodUID             string   `json:"podUid"`
	LauncherID         string   `json:"launcherId"`
	LeakCheckTag       string   `json:"leakCheckTag,omitempty"`
	LeakCheckInstalled bool     `json:"leakCheckInstalled,omitempty"`
	ResumesBySession   bool     `json:"resumesBySession,omitempty"`
	ReadsWorkspace     bool     `json:"readsWorkspace,omitempty"`
	TaskWorktrees      bool     `json:"taskWorktrees,omitempty"`
	CredentialWait     bool     `json:"credentialWait,omitempty"`
	ActsAfterGiveUp    bool     `json:"actsAfterGiveUp,omitempty"`
	Pool               bool     `json:"pool,omitempty"`
	NestedFiles        bool     `json:"nestedFiles,omitempty"`
	Actor              bool     `json:"actor,omitempty"`
	AgentPrograms      []string `json:"agentPrograms,omitempty"`
	ActivationUID      string   `json:"activationUid,omitempty"`
	// Orders names the orders of the controller that this launcher takes, such as
	// LauncherOrderCompact. The daemon sends no other one, because an unknown frame ends the connection.
	Orders []string `json:"orders,omitempty"`
	// SendsReports says that this launcher sends the reports and the waits that its agent saves to Dispatch
	// itself, and tells UnansweredReports in its state. A launcher from v41.31.0 to v49.2.0 names the programs of
	// AgentPrograms too, but it gives each report to the daemon in a LauncherSavedReport, which the daemon no
	// longer takes. launcherconn.Session.TakesAgentRun reads it, so that a start gate can ask it before a start
	// through ACP (LauncherStart.Agent).
	SendsReports bool `json:"sendsReports,omitempty"`
	// DispatchTaskStart says that the image of this launcher has the command `dispatch task start`, by which an
	// agent of a start through ACP gets its task: the daemon tells it no other way. The images of v54.2.0 to
	// v57.0.0 do not have it, although their launchers say SendsReports. launcherconn.Session.TakesAgentRun reads it.
	DispatchTaskStart bool `json:"dispatchTaskStart,omitempty"`
}

// LauncherAdopt binds a warm pod to Issue and hands its launcher what the issue's pod would
// otherwise have from Secret volumes: Provision, the files of the pod's store-token directory
// (the git cache's token and CA, which the vws sidecar and workspace-init read), by file name,
// and for each role the pod runs its launcher token and its gh files, each gh file by its path
// under the role's gh directory with `/` between its elements. InitArgv and InitEnv are the
// `legion workspace-init provision` command the launcher runs once, as its child, before it
// serves any role, and its whole environment; Workspace is the issue's workspace, which the
// launcher reads in place of its working directory (the launcher's --workspace).
//
// The daemon sends it again on the same connection whenever the issue's secrets change: a
// launcher already adopted for Issue writes the files anew and runs no provision again once one
// succeeded, and one adopted for another issue refuses it, writing nothing. Every member is the
// daemon's, so Validate's refusals are bugs of the daemon's, which the refusal names.
//
// Actor marks the adoption of an actor's launcher (LauncherHello.Actor), which the daemon sends on
// the actor link. Its roles take their names from it rather than from the launcher's command line,
// and carry no launcher token, since each role says hello with the actor token. It may carry no
// provision file, and a controller actor's adoption, whose one role is the controller, may name no
// repository, default branch or provision command: such an actor provisions no workspace.
type LauncherAdopt struct {
	ID            string                       `json:"id"`
	Issue         string                       `json:"issue"`
	Repo          string                       `json:"repo"`
	DefaultBranch string                       `json:"defaultBranch"`
	Workspace     string                       `json:"workspace"`
	InitArgv      []string                     `json:"initArgv"`
	InitEnv       []string                     `json:"initEnv"`
	Provision     map[string]string            `json:"provision"`
	Roles         map[string]LauncherAdoptRole `json:"roles"`
	Actor         bool                         `json:"actor,omitempty"`
	// CipherTokenURL is an actor's cipher token route, the https origin that answers the actor
	// token for Cipher's audience: the actor's launcher keeps that token where each role's login
	// reads a pod's projected token. Only an actor's adoption names it.
	CipherTokenURL string `json:"cipherTokenUrl,omitempty"`
}

// LauncherAdoptRole is one role's part of LauncherAdopt: the launcher token its own connection
// to the daemon says hello with, and its gh files.
type LauncherAdoptRole struct {
	LauncherToken string            `json:"launcherToken"`
	GH            map[string]string `json:"gh,omitempty"`
}

// LauncherAdoptResult answers LauncherAdopt of the same ID: OK once every file is written and
// the workspace provisioned, else Error, which names a file or a step and never a secret's bytes.
// Issue is the issue the launcher is adopted for after the frame, empty while it is adopted for
// none.
type LauncherAdoptResult struct {
	ID    string `json:"id"`
	Issue string `json:"issue,omitempty"`
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
}

type LauncherRefreshGitHub struct {
	ID string            `json:"id"`
	GH map[string]string `json:"gh"`
}

type LauncherRefreshGitHubResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
}

// LauncherHelloAck answers LauncherHello. With ActorFrames, the daemon takes launcher_drain on an
// actor link and may send launcher_saved_list there, which the launcher answers with
// launcher_saved_list_result. A launcher sends no launcher_drain without it, because an unknown
// frame ends the connection.
type LauncherHelloAck struct {
	MemoryGuard *LauncherMemoryGuard `json:"memoryGuard,omitempty"`
	VolumeTrim  *LauncherVolumeTrim  `json:"volumeTrim,omitempty"`
	KernelKills bool                 `json:"kernelKills,omitempty"`
	AgentKills  bool                 `json:"agentKills,omitempty"`
	// AgentRuns says that this daemon takes launcher_turn_ended. A launcher does not send it without that,
	// because an unknown frame ends the connection.
	AgentRuns   bool `json:"agentRuns,omitempty"`
	ActorFrames bool `json:"actorFrames,omitempty"`
}

// LauncherSavedList asks an actor's launcher, on its actor link, for the saved reports of its roles
// that have no final answer: in each role's XDG_STATE_HOME, `/legion/scratch/state/<slot>` on the
// actor's volume, each `agent/saved/<key>.json` that is a saved report and has no
// `<key>.answer.json` beside it. The launcher answers launcher_saved_list_result of the same ID on
// that connection, at any time after its hello, before an adoption too. A warm pod's launcher takes
// no launcher_saved_list: it ends the connection.
type LauncherSavedList struct {
	ID string `json:"id"`
}

// LauncherSavedHold is one saved report with no final answer: the slot of the role whose agent run
// saved it, its key (the request's file name less `.json`), and the clock at its save.
type LauncherSavedHold struct {
	Slot    string    `json:"slot"`
	Key     string    `json:"key"`
	SavedAt time.Time `json:"savedAt"`
}

// MaxSavedListEntries bounds each list of launcher_saved_list_result, so that a result fits a
// frame. A launcher that finds more sends the first of them and an Error that counts the rest:
// any hold, unread file or error keeps the actor and its volume.
const MaxSavedListEntries = 512

// LauncherSavedListResult answers LauncherSavedList of the same ID. Holds are the saved reports
// with no final answer, by slot and key. Unread names, as a path relative to
// `/legion/scratch/state` (as `tester/agent/saved/x.json`), each request file the launcher could
// not read or decode, or that is no regular file, and each slot that is a symbolic link (as
// `tester`), which counts as a hold, since it may be one.
// Error says why the list is incomplete: a directory the launcher could not read, or the entries
// past MaxSavedListEntries, which it counts.
type LauncherSavedListResult struct {
	ID     string              `json:"id"`
	Holds  []LauncherSavedHold `json:"holds,omitempty"`
	Unread []string            `json:"unread,omitempty"`
	Error  string              `json:"error,omitempty"`
}

// LauncherDrainSIGTERM is the reason of the drain an actor's launcher sends when it gets SIGTERM,
// which Agent Substrate sends PID 1 when it drains or ends the actor's worker.
const LauncherDrainSIGTERM = "sigterm"

// LauncherDrain is an actor's launcher telling its owner, on the actor link, that the actor is about
// to lose its worker, so that the owner can save the actor before it goes. The launcher keeps every
// role running. ID names this notice: the launcher keeps it, and sends it again on each new actor
// connection, until its daemon answers launcher_drain_taken of the same ID, so a daemon that ends
// before it records the notice does not lose it. Reason is one lowercase word, such as
// LauncherDrainSIGTERM. ActiveTurns counts the roles whose agent run, which the launcher runs for an
// agent program such as claude-code, has a turn running when the notice is written: a notice sent
// again counts again. A role whose program the launcher does not run as an agent run is not
// counted, since the launcher cannot see its turns.
type LauncherDrain struct {
	ID          string `json:"id"`
	Reason      string `json:"reason"`
	ActiveTurns int    `json:"activeTurns"`
	// ActivationUID is the actor's activation the SIGTERM came in, or empty when the launcher
	// could not read it. The launcher never sends a notice in another activation.
	ActivationUID string `json:"activationUid,omitempty"`
	// Signaled is when the launcher got the SIGTERM, by its own clock, or zero when the notice has
	// another reason. A notice sent again keeps it.
	Signaled time.Time `json:"signaled,omitzero"`
}

// LauncherDrainTaken is the daemon's answer to LauncherDrain of the same ID, on the same actor link:
// the daemon has recorded the notice, so the launcher forgets it.
type LauncherDrainTaken struct {
	ID string `json:"id"`
}

// LauncherEndChildren is the daemon's request, on an actor link, that PID 1 of the activation
// ActivationUID end every other process of the actor and then exit. The owner sends it while it
// confirms, for a recovery, that this activation stopped, and starts the actor again on an answer
// that says they ended. PID 1 answers launcher_children_ended of the same ID, and of another
// activation ends nothing.
type LauncherEndChildren struct {
	ID            string `json:"id"`
	ActivationUID string `json:"activationUid"`
}

// LauncherChildrenEnded answers LauncherEndChildren of the same ID. ActivationUID is the activation
// that PID 1 read when it answered. Ended says that PID 1 of the request's activation sent SIGKILL
// to every other process of its PID namespace, reaped them until /proc named no process but
// itself, and synced the filesystems. PID 1 then starts nothing, answers each later
// launcher_end_children of that activation the same way, on this or a later connection, and exits
// once the daemon answers launcher_children_ended_taken of that activation; the exit of a PID
// namespace's first process ends any process left in it. Error says why it did not, with Ended
// false: another activation, a launcher that is not PID 1, or processes that stayed.
type LauncherChildrenEnded struct {
	ID            string `json:"id"`
	ActivationUID string `json:"activationUid,omitempty"`
	Ended         bool   `json:"ended"`
	Error         string `json:"error,omitempty"`
}

// LauncherChildrenEndedTaken is the daemon's receipt of a LauncherChildrenEnded whose Ended is
// true, of the same ID and activation: the daemon has recorded the stop that the answer confirms,
// so PID 1 of that activation exits.
type LauncherChildrenEndedTaken struct {
	ID            string `json:"id"`
	ActivationUID string `json:"activationUid"`
}

type LauncherMemoryGuard struct {
	ActPercent           int `json:"actPercent"`
	FloorPercent         int `json:"floorPercent"`
	WaitSeconds          int `json:"waitSeconds"`
	IntervalMilliseconds int `json:"intervalMilliseconds"`
}

const (
	MemoryGuardActMin      = 50
	MemoryGuardActMax      = 95
	MemoryGuardFloorMin    = 1
	MemoryGuardFloorMax    = 50
	MemoryGuardWaitMin     = 1
	MemoryGuardWaitMax     = 60
	MemoryGuardIntervalMin = 50
	MemoryGuardIntervalMax = 5000

	MemoryGuardIssueActDefault = 75
	MemoryGuardFloorDefault    = 10
	MemoryGuardWaitDefault     = 5
	MemoryGuardIntervalDefault = 100

	MemoryGuardControllerActDefault  = 85
	MemoryGuardControllerWaitDefault = 1
	MemoryGuardConfigActMax          = 90

	MemoryGuardIssueEarlierActDefault = 85
)

type LauncherMemoryKill struct {
	Guard        string          `json:"guard"`
	Sequence     uint64          `json:"sequence"`
	PID          int             `json:"pid"`
	Executable   string          `json:"executable"`
	SizeBytes    uint64          `json:"sizeBytes"`
	ReadingBytes uint64          `json:"readingBytes"`
	CounterBytes uint64          `json:"counterBytes"`
	LimitBytes   uint64          `json:"limitBytes"`
	At           time.Time       `json:"at"`
	Cause        MemoryKillCause `json:"cause,omitempty"`
}

type MemoryKillCause string

const (
	MemoryKillCauseGuard           MemoryKillCause = ""
	MemoryKillCauseGuardAgent      MemoryKillCause = "guard-agent"
	MemoryKillCauseKernel          MemoryKillCause = "kernel"
	MemoryKillCauseKernelProtected MemoryKillCause = "kernel-protected"
)

const MemoryKillExecutableBytes = 256

type LauncherVolumeTrim struct {
	HighPercent     int `json:"highPercent"`
	LowPercent      int `json:"lowPercent"`
	MinAgeMinutes   int `json:"minAgeMinutes"`
	IntervalSeconds int `json:"intervalSeconds"`
}

const (
	VolumeMarkMin     = 1
	VolumeMarkMax     = 99
	VolumeMinAgeMin   = 1
	VolumeMinAgeMax   = 7 * 24 * 60
	VolumeIntervalMin = 1
	VolumeIntervalMax = 3600
)

type LauncherVolumeSize struct {
	Path          string `json:"path"`
	Bytes         int64  `json:"bytes"`
	BytesOverHour int64  `json:"bytesOverHour"`
	BytesOverDay  int64  `json:"bytesOverDay"`
	Refused       string `json:"refused,omitempty"`
	Refusals      int    `json:"refusals,omitempty"`
}

type LauncherVolumeMissing struct {
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
}

const (
	VolumeEpisodeFirst    = "first"
	VolumeEpisodeRecovery = "recovery"
	VolumeEpisodeRise     = "rise"
)

// LauncherVolumeReport: The size walk measures the directories that hold what a sweep can free
// first (`/legion/scratch/tmp`, `/legion/go/build`, `/legion/scratch/cache` and
// `/legion/scratch/bun`, from `ReclaimableRoots`), and only then lists `/legion` and measures the
// rest in the order of their names. The walk has one minute. One of those four that first appears
// during the walk is measured before the rest, once the listing of its parent finds it: one made
// after its parent was listed can be missed. Each path gets an equal share of the time that is
// left: that time divided by the number of paths that are not measured whole yet, where all that
// `/legion` still has to be listed for count as one. The listing of `/legion` rests too when its
// share is over, and the paths that rest go on before it does. So time that one path does not use
// goes to the others. A path that is not measured whole when its share is over rests, and the walk
// goes on with the next. When the walk has been at every path, it goes on with the ones that rest,
// each where it stopped and again with equal shares, until each is whole or the minute is over:
// first the ones that hold what a sweep can free, and then the others. No more than fifty paths
// rest at once, and each further one is cut short at the end of its share. So a volume that the
// walk can measure in one minute is measured whole, unless more than fifty of its paths need more
// than their share. Beside a path that is too large, a path that a sweep can free can be cut short
// too when it needs more than about half of the minute, because the other paths get their shares
// first. A path that is cut short is told as at least the bytes counted until then, with `what was
// left when its time was over` as the read that the walk could not make. Where it measured more
// than fifty, it keeps the ones that a sweep can free, then the ones that were cut short, then the
// largest of the others as it goes, fifty in all, still in the order it measured them, and counts
// the rest, and the report carries those fifty and that count (`walkResult.keep`,
// `packages/daemon/internal/launcher/volumewalk.go`).
//
// Only a walk that its one-minute budget or the container's stop ended before it reached every path
// is told as cut, and each target a walk measured none of, and `/legion` or a child of it where the
// walk did not list one in full — a directory it could not open or list or a file whose lstat was
// refused, named with the read the kernel refused and its answer (`openat: permission denied`) and
// never as a size, or, of a cut walk, one that it never began or a directory whose other contents
// it did not list — is named as such; the trimmer's own line for that walk says the same facts.
//
// The launcher bounds what one report carries — how many sizes, how many names it could not measure,
// how many refused `/proc` reads and how many recovered faults, with each path, reason and stack cut
// in runes — and the report and the notice say how many entries that bound left out. The daemon holds
// every report to the same caps on those four lists — 50 sizes, 50 unmeasured names, 25 refused
// `/proc` reads and 3 faults (VolumeReportSizes and the three beside it) — and refuses a report that
// holds more entries in any of them, whatever sent it (Validate).
type LauncherVolumeReport struct {
	Trimmer             string                  `json:"trimmer"`
	Episode             int                     `json:"episode"`
	RaisedBy            string                  `json:"raisedBy"`
	UsedBytes           int64                   `json:"usedBytes"`
	FreeBytes           int64                   `json:"freeBytes"`
	FreedBytes          int64                   `json:"freedBytes"`
	StopReason          string                  `json:"stopReason"`
	RefusedReads        []string                `json:"refusedReads,omitempty"`
	RefusedReadsOmitted int                     `json:"refusedReadsOmitted,omitempty"`
	Sizes               []LauncherVolumeSize    `json:"sizes"`
	SizesOmitted        int                     `json:"sizesOmitted,omitempty"`
	SizesAt             time.Time               `json:"sizesAt"`
	SizesPartial        bool                    `json:"sizesPartial,omitempty"`
	SizesMissing        []LauncherVolumeMissing `json:"sizesMissing,omitempty"`
	SizesMissingOmitted int                     `json:"sizesMissingOmitted,omitempty"`
	Faults              []string                `json:"faults,omitempty"`
	FaultsOmitted       int                     `json:"faultsOmitted,omitempty"`
	SwitchedOff         bool                    `json:"switchedOff,omitempty"`
}

const (
	VolumeReportSizes        = 50
	VolumeReportSizesMissing = 50
	VolumeReportRefusedReads = 25
	VolumeReportFaults       = 3
)

// LauncherChild is the agent that a launcher runs. LauncherWork names work of the launcher itself in any of its
// slots, as the admission answer does (a command that it runs for a role, or reports that an earlier run left),
// and is empty when there is none; the launcher sends its state again each time it changes. A launcher from before
// this field leaves it out.
type LauncherChild struct {
	Generation   uint64             `json:"generation"`
	PID          int                `json:"pid"`
	Agent        *LauncherAgent     `json:"agent,omitempty"`
	AgentSecrets *AgentSecretsHello `json:"agentSecrets,omitempty"`
	LauncherWork string             `json:"launcherWork,omitempty"`
}

type LauncherExit struct {
	Generation uint64 `json:"generation"`
	Code       int    `json:"code"`
	Signal     string `json:"signal,omitempty"`
	ScopeEnded bool   `json:"scopeEnded,omitempty"`
}

const LauncherExitSetupFailed = -2
const LauncherExitMissingCheckout = -3

// LauncherState is what the launcher says of its child. UnsentReports counts the reports that the agent
// saved and that have no final answer, and UnsentReportsUnknown is true when the launcher could not list them.
// UnansweredReports counts those of them about which Dispatch has not said anything yet.
type LauncherState struct {
	Child                *LauncherChild `json:"child,omitempty"`
	LastExit             *LauncherExit  `json:"lastExit,omitempty"`
	UnsentReports        int            `json:"unsentReports,omitempty"`
	UnansweredReports    int            `json:"unansweredReports,omitempty"`
	UnsentReportsUnknown bool           `json:"unsentReportsUnknown,omitempty"`

	LateReports []LauncherLateReport `json:"lateReports,omitempty"`
}

// LauncherLateReport is a report that the launcher still sends and that has no final answer 30 minutes after the
// agent saved it. Why is what came of the last try.
type LauncherLateReport struct {
	Key     string    `json:"key"`
	Issue   string    `json:"issue"`
	Attempt string    `json:"attempt"`
	Launch  uint64    `json:"launch"`
	SavedAt time.Time `json:"savedAt"`
	Why     string    `json:"why"`
}

type LauncherStart struct {
	ID               string                    `json:"id"`
	Generation       uint64                    `json:"generation"`
	Claim            string                    `json:"claim,omitempty"`
	TaskScope        bool                      `json:"taskScope,omitempty"`
	Argv             []string                  `json:"argv"`
	Env              []string                  `json:"env"`
	Files            map[string]string         `json:"files,omitempty"`
	ResumeFile       string                    `json:"resumeFile,omitempty"`
	ResumeSessionID  string                    `json:"resumeSessionId,omitempty"`
	ResumeSession    string                    `json:"resumeSession,omitempty"`
	AgentExecutable  string                    `json:"agentExecutable,omitempty"`
	GitHubCredential *LauncherGitHubCredential `json:"gitHubCredential,omitempty"`
	Agent            *LauncherAgentOrder       `json:"agent,omitempty"`
}

type LauncherGitHubCredential struct {
	HostsFile   string `json:"hostsFile"`
	TokenDigest string `json:"tokenDigest"`
	WaitMs      int    `json:"waitMs"`
}

func GenerationDir(generation uint64) string { return "g" + strconv.FormatUint(generation, 10) }

const DispatchTokenBrokerVariable = "DISPATCH_TOKEN_BROKER"

type SessionRefusal string

const (
	SessionGone             SessionRefusal = "gone"
	SessionStoreUnreachable SessionRefusal = "store-unreachable"
)

func (r SessionRefusal) Error() string {
	switch r {
	case SessionGone:
		return "the session table holds no such session"
	case SessionStoreUnreachable:
		return "the session store could not be asked"
	}
	return string(r)
}

type LauncherStartResult struct {
	ID                  string         `json:"id"`
	OK                  bool           `json:"ok"`
	RunningGeneration   uint64         `json:"runningGeneration,omitempty"`
	Error               string         `json:"error,omitempty"`
	Session             SessionRefusal `json:"session,omitempty"`
	CheckoutUnavailable bool           `json:"checkoutUnavailable,omitempty"`

	// WaitsFor says which report of the run before has no answer of Dispatch yet. The order was not wrong, and
	// the daemon gives it again.
	WaitsFor string `json:"waitsFor,omitempty"`
}

type LauncherStop struct {
	ProveScope bool   `json:"proveScope,omitempty"`
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	GraceMs    int    `json:"graceMs"`
}

type LauncherStopResult struct {
	ScopeEnded bool   `json:"scopeEnded,omitempty"`
	ID         string `json:"id"`
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
}

// HelloAck answers a shim's hello. TurnEndAcks says the daemon acknowledges each numbered
// turn end with a TurnEndAck, so the shim sends every turn end it holds unacknowledged again
// on this connection; an older daemon's hello_ack says nothing, and the shim sends none again.
type HelloAck struct {
	RecordTaskScopeEnd bool `json:"recordTaskScopeEnd,omitempty"`
	TurnEndAcks        bool `json:"turnEndAcks,omitempty"`
}

type NegotiateProtocol struct {
	ID              string `json:"id"`
	ProtocolVersion int    `json:"protocolVersion"`
}

type Prompt struct {
	ID         string            `json:"id"`
	DeliveryID string            `json:"deliveryId"`
	Message    string            `json:"message"`
	TaskLaunch *claim.TaskLaunch `json:"taskLaunch,omitempty"`
}

type Response struct {
	ID      string          `json:"id"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error,omitempty"`
	Code    string          `json:"code,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

const CodeSessionBusy = "session_busy"

type StateData struct {
	IsStreaming *bool `json:"isStreaming"`
}

type GetState struct {
	ID string `json:"id"`
}

type Handoff struct {
	ID                 string `json:"id"`
	CustomInstructions string `json:"customInstructions"`
}

type AgentStart struct {
	DeliveryID string `json:"deliveryId,omitempty"`
}

// AgentEnd is the end of a turn, or from the agent also an end it goes on from, which Continues
// tells apart by the agent's own IsTerminal and Yielded; the shim sends the daemon only the end of
// a turn, without the two. TurnEnd is the shim's number of it, counted from 1 in each shim
// process, which the daemon acknowledges with a TurnEndAck once it has recorded the end; it is 0
// from a shim that numbers no turn end.
type AgentEnd struct {
	TurnEnd    uint64 `json:"turnEnd,omitempty"`
	IsTerminal *bool  `json:"isTerminal,omitempty"`
	Yielded    *bool  `json:"yielded,omitempty"`
}

// Continues reports whether the agent goes on with its own work after this end, as it does for a
// retry or a switch to another model, so the end is no turn's. An agent that waits for a
// background job, or has queued input to read, has yielded: that end is its turn's, although
// isTerminal is false. An agent that sends no isTerminal ends its turn with each agent_end.
func (f AgentEnd) Continues() bool {
	return f.IsTerminal != nil && !*f.IsTerminal && (f.Yielded == nil || !*f.Yielded)
}

// TurnEndAck tells the shim that the daemon has recorded every turn end numbered TurnEnd or
// lower, so the shim no longer holds them to send again.
type TurnEndAck struct {
	TurnEnd uint64 `json:"turnEnd"`
}

const (
	PromptStatusCompleted = "completed"
	PromptStatusAborted   = "aborted"
)

type PromptResult struct {
	ID           string       `json:"id"`
	AgentInvoked bool         `json:"agentInvoked"`
	Status       string       `json:"status,omitempty"`
	Error        *PromptError `json:"error,omitempty"`
	TurnSequence uint64       `json:"turnSequence,omitempty"`
}

type PromptError struct {
	Message    string `json:"message"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Retryable  bool   `json:"retryable"`
	Code       string `json:"code,omitempty"`
}

func (f PromptResult) Reason() string {
	if f.Error == nil {
		return ""
	}
	return f.Error.Message
}

type ToolExecutionStart struct {
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	Intent     string          `json:"intent"`
}

type ToolExecutionEnd struct {
	ToolCallID string `json:"toolCallId"`
	ToolName   string `json:"toolName"`
	IsError    bool   `json:"isError"`
}

type Shutdown struct{}

type WorkspaceWork struct {
	ID          string   `json:"id"`
	Issue       string   `json:"issue"`
	TimeoutMs   int      `json:"timeoutMs"`
	AllHeads    bool     `json:"allHeads,omitempty"`
	MergedHeads []string `json:"mergedHeads,omitempty"`
}

const MaxWorkspaceWorkMergedHeads = 100

const MaxWorkspaceWorkCommits = 20

type WorkspaceWorkResult struct {
	ID        string   `json:"id"`
	OK        bool     `json:"ok"`
	Error     string   `json:"error,omitempty"`
	Head      string   `json:"head,omitempty"`
	Changed   bool     `json:"changed"`
	Commits   []string `json:"commits,omitempty"`
	Count     int      `json:"count"`
	AllHeads  bool     `json:"allHeads,omitempty"`
	SideHeads bool     `json:"sideHeads,omitempty"`
}

type LauncherRestored struct {
	ID      string `json:"id"`
	Release int64  `json:"release,omitempty"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

const MaxReadUnpushedSessions = 256

type ReadUnpushed struct {
	ID          string   `json:"id"`
	Issue       string   `json:"issue"`
	Merged      bool     `json:"merged"`
	Sessions    []string `json:"sessions,omitempty"`
	MergedHeads []string `json:"mergedHeads,omitempty"`
	TimeoutMs   int      `json:"timeoutMs"`
}

type ReadUnpushedResult struct {
	ID                 string `json:"id"`
	OK                 bool   `json:"ok"`
	Commits            int    `json:"commits"`
	WorkingCopyChanged bool   `json:"workingCopyChanged"`
	Error              string `json:"error,omitempty"`
}

type LauncherLeakCheck struct {
	ID      string `json:"id"`
	Index   int    `json:"index"`
	Count   int    `json:"count"`
	Tag     string `json:"tag"`
	SHA256  string `json:"sha256"`
	Payload []byte `json:"payload"`
}

type LauncherLeakCheckResult struct {
	ID        string `json:"id"`
	Index     int    `json:"index"`
	OK        bool   `json:"ok"`
	Installed bool   `json:"installed,omitempty"`
	Error     string `json:"error,omitempty"`
}

type RPCChunk struct {
	ChunkID    string `json:"chunkId"`
	Index      int    `json:"index"`
	Count      int    `json:"count"`
	ByteLength int    `json:"byteLength"`
	Data       string `json:"data"`
}

type Raw struct {
	Type string
	JSON json.RawMessage
}

func (Hello) FrameType() string                        { return TypeHello }
func (HelloAck) FrameType() string                     { return TypeHelloAck }
func (NegotiateProtocol) FrameType() string            { return TypeNegotiateProtocol }
func (Prompt) FrameType() string                       { return TypePrompt }
func (Response) FrameType() string                     { return TypeResponse }
func (GetState) FrameType() string                     { return TypeGetState }
func (Handoff) FrameType() string                      { return TypeHandoff }
func (AgentStart) FrameType() string                   { return TypeAgentStart }
func (AgentEnd) FrameType() string                     { return TypeAgentEnd }
func (ToolExecutionStart) FrameType() string           { return TypeToolExecutionStart }
func (ToolExecutionEnd) FrameType() string             { return TypeToolExecutionEnd }
func (PromptResult) FrameType() string                 { return TypePromptResult }
func (Shutdown) FrameType() string                     { return TypeShutdown }
func (RPCChunk) FrameType() string                     { return TypeRPCChunk }
func (r Raw) FrameType() string                        { return r.Type }
func (Hello2) FrameType() string                       { return TypeHello2 }
func (AgentSecretsEnrollment) FrameType() string       { return TypeAgentSecretsEnrollment }
func (AgentSecretsEnrollmentResult) FrameType() string { return TypeAgentSecretsEnrollmentResult }
func (AgentSecretsToken) FrameType() string            { return TypeAgentSecretsToken }
func (AgentSecretsTokenResult) FrameType() string      { return TypeAgentSecretsTokenResult }
func (LauncherHello) FrameType() string                { return TypeLauncherHello }
func (LauncherHelloAck) FrameType() string             { return TypeLauncherHelloAck }
func (LauncherState) FrameType() string                { return TypeLauncherState }
func (LauncherStart) FrameType() string                { return TypeLauncherStart }
func (LauncherStartResult) FrameType() string          { return TypeLauncherStartResult }
func (LauncherStop) FrameType() string                 { return TypeLauncherStop }
func (LauncherStopResult) FrameType() string           { return TypeLauncherStopResult }
func (WorkspaceWork) FrameType() string                { return TypeWorkspaceWork }
func (WorkspaceWorkResult) FrameType() string          { return TypeWorkspaceWorkResult }
func (LauncherRestored) FrameType() string             { return TypeLauncherRestored }
func (ReadUnpushed) FrameType() string                 { return TypeReadUnpushed }
func (ReadUnpushedResult) FrameType() string           { return TypeReadUnpushedResult }
func (LauncherMemoryKill) FrameType() string           { return TypeLauncherMemoryKill }
func (LauncherVolumeReport) FrameType() string         { return TypeLauncherVolumeReport }
func (LauncherLeakCheck) FrameType() string            { return TypeLauncherLeakCheck }
func (LauncherLeakCheckResult) FrameType() string      { return TypeLauncherLeakCheckResult }
func (LauncherAdopt) FrameType() string                { return TypeLauncherAdopt }
func (LauncherAdoptResult) FrameType() string          { return TypeLauncherAdoptResult }
func (LauncherRefreshGitHub) FrameType() string        { return TypeLauncherRefreshGitHub }
func (LauncherRefreshGitHubResult) FrameType() string  { return TypeLauncherRefreshGitHubResult }
func (LauncherSavedList) FrameType() string            { return TypeLauncherSavedList }
func (LauncherSavedListResult) FrameType() string      { return TypeLauncherSavedListResult }
func (LauncherDrain) FrameType() string                { return TypeLauncherDrain }
func (LauncherDrainTaken) FrameType() string           { return TypeLauncherDrainTaken }
func (LauncherEndChildren) FrameType() string          { return TypeLauncherEndChildren }
func (LauncherChildrenEnded) FrameType() string        { return TypeLauncherChildrenEnded }
func (LauncherChildrenEndedTaken) FrameType() string   { return TypeLauncherChildrenEndedTaken }
func (ModelTotals) FrameType() string                  { return TypeModelTotals }
func (ModelTotalsResult) FrameType() string            { return TypeModelTotalsResult }
func (ModelTotalsFinal) FrameType() string             { return TypeModelTotalsFinal }
func (LegionSetModel) FrameType() string               { return TypeLegionSetModel }
func (TurnEndAck) FrameType() string                   { return TypeTurnEndAck }

func (f Hello) MarshalJSON() ([]byte, error) {
	type plain Hello
	return marshalFrame(TypeHello, plain(f))
}

func (f HelloAck) MarshalJSON() ([]byte, error) {
	type plain HelloAck
	return marshalFrame(TypeHelloAck, plain(f))
}

func (f NegotiateProtocol) MarshalJSON() ([]byte, error) {
	type plain NegotiateProtocol
	return marshalFrame(TypeNegotiateProtocol, plain(f))
}

func (f Prompt) MarshalJSON() ([]byte, error) {
	type plain Prompt
	return marshalFrame(TypePrompt, plain(f))
}

func (f Response) MarshalJSON() ([]byte, error) {
	type plain Response
	return marshalFrame(TypeResponse, plain(f))
}

func (f GetState) MarshalJSON() ([]byte, error) {
	type plain GetState
	return marshalFrame(TypeGetState, plain(f))
}

func (f Handoff) MarshalJSON() ([]byte, error) {
	type plain Handoff
	return marshalFrame(TypeHandoff, plain(f))
}

func (f AgentStart) MarshalJSON() ([]byte, error) {
	type plain AgentStart
	return marshalFrame(TypeAgentStart, plain(f))
}

func (f AgentEnd) MarshalJSON() ([]byte, error) {
	type plain AgentEnd
	return marshalFrame(TypeAgentEnd, plain(f))
}

func (f TurnEndAck) MarshalJSON() ([]byte, error) {
	type plain TurnEndAck
	return marshalFrame(TypeTurnEndAck, plain(f))
}

func (f ToolExecutionStart) MarshalJSON() ([]byte, error) {
	type plain ToolExecutionStart
	return marshalFrame(TypeToolExecutionStart, plain(f))
}

func (f ToolExecutionEnd) MarshalJSON() ([]byte, error) {
	type plain ToolExecutionEnd
	return marshalFrame(TypeToolExecutionEnd, plain(f))
}

func (f PromptResult) MarshalJSON() ([]byte, error) {
	type plain PromptResult
	return marshalFrame(TypePromptResult, plain(f))
}

func (Shutdown) MarshalJSON() ([]byte, error) { return marshalFrame(TypeShutdown, struct{}{}) }

func (f RPCChunk) MarshalJSON() ([]byte, error) {
	type plain RPCChunk
	return marshalFrame(TypeRPCChunk, plain(f))
}

func (r Raw) MarshalJSON() ([]byte, error) { return r.JSON, nil }

func (f Hello2) MarshalJSON() ([]byte, error) {
	type plain Hello2
	return marshalFrame(TypeHello2, plain(f))
}

func (f AgentSecretsEnrollment) MarshalJSON() ([]byte, error) {
	type plain AgentSecretsEnrollment
	return marshalFrame(TypeAgentSecretsEnrollment, plain(f))
}

func (f AgentSecretsEnrollmentResult) MarshalJSON() ([]byte, error) {
	type plain AgentSecretsEnrollmentResult
	return marshalFrame(TypeAgentSecretsEnrollmentResult, plain(f))
}

func (f AgentSecretsToken) MarshalJSON() ([]byte, error) {
	type plain AgentSecretsToken
	return marshalFrame(TypeAgentSecretsToken, plain(f))
}

func (f AgentSecretsTokenResult) MarshalJSON() ([]byte, error) {
	type plain AgentSecretsTokenResult
	return marshalFrame(TypeAgentSecretsTokenResult, plain(f))
}

func (f LauncherHello) MarshalJSON() ([]byte, error) {
	type plain LauncherHello
	return marshalFrame(TypeLauncherHello, plain(f))
}

func (f LauncherHelloAck) MarshalJSON() ([]byte, error) {
	type plain LauncherHelloAck
	return marshalFrame(TypeLauncherHelloAck, plain(f))
}

func (f LauncherState) MarshalJSON() ([]byte, error) {
	type plain LauncherState
	return marshalFrame(TypeLauncherState, plain(f))
}

func (f LauncherStart) MarshalJSON() ([]byte, error) {
	type plain LauncherStart
	return marshalFrame(TypeLauncherStart, plain(f))
}

func (f LauncherStartResult) MarshalJSON() ([]byte, error) {
	type plain LauncherStartResult
	return marshalFrame(TypeLauncherStartResult, plain(f))
}

func (f LauncherStop) MarshalJSON() ([]byte, error) {
	type plain LauncherStop
	return marshalFrame(TypeLauncherStop, plain(f))
}

func (f LauncherStopResult) MarshalJSON() ([]byte, error) {
	type plain LauncherStopResult
	return marshalFrame(TypeLauncherStopResult, plain(f))
}

func (f WorkspaceWork) MarshalJSON() ([]byte, error) {
	type plain WorkspaceWork
	return marshalFrame(TypeWorkspaceWork, plain(f))
}

func (f WorkspaceWorkResult) MarshalJSON() ([]byte, error) {
	type plain WorkspaceWorkResult
	return marshalFrame(TypeWorkspaceWorkResult, plain(f))
}

func (f LauncherRestored) MarshalJSON() ([]byte, error) {
	type plain LauncherRestored
	return marshalFrame(TypeLauncherRestored, plain(f))
}

func (f ReadUnpushed) MarshalJSON() ([]byte, error) {
	type plain ReadUnpushed
	return marshalFrame(TypeReadUnpushed, plain(f))
}

func (f ReadUnpushedResult) MarshalJSON() ([]byte, error) {
	type plain ReadUnpushedResult
	return marshalFrame(TypeReadUnpushedResult, plain(f))
}

func (f LauncherMemoryKill) MarshalJSON() ([]byte, error) {
	type plain LauncherMemoryKill
	return marshalFrame(TypeLauncherMemoryKill, plain(f))
}

func (f LauncherVolumeReport) MarshalJSON() ([]byte, error) {
	type plain LauncherVolumeReport
	out := plain(f)
	if out.Sizes == nil {
		out.Sizes = []LauncherVolumeSize{}
	}
	return marshalFrame(TypeLauncherVolumeReport, out)
}

func (f LauncherLeakCheck) MarshalJSON() ([]byte, error) {
	type plain LauncherLeakCheck
	return marshalFrame(TypeLauncherLeakCheck, plain(f))
}

func (f LauncherLeakCheckResult) MarshalJSON() ([]byte, error) {
	type plain LauncherLeakCheckResult
	return marshalFrame(TypeLauncherLeakCheckResult, plain(f))
}

func (f LauncherAdopt) MarshalJSON() ([]byte, error) {
	type plain LauncherAdopt
	return marshalFrame(TypeLauncherAdopt, plain(f))
}

func (f LauncherAdoptResult) MarshalJSON() ([]byte, error) {
	type plain LauncherAdoptResult
	return marshalFrame(TypeLauncherAdoptResult, plain(f))
}

func (f LauncherRefreshGitHub) MarshalJSON() ([]byte, error) {
	type plain LauncherRefreshGitHub
	return marshalFrame(TypeLauncherRefreshGitHub, plain(f))
}

func (f LauncherRefreshGitHubResult) MarshalJSON() ([]byte, error) {
	type plain LauncherRefreshGitHubResult
	return marshalFrame(TypeLauncherRefreshGitHubResult, plain(f))
}

func (f LauncherSavedList) MarshalJSON() ([]byte, error) {
	type plain LauncherSavedList
	return marshalFrame(TypeLauncherSavedList, plain(f))
}

func (f LauncherSavedListResult) MarshalJSON() ([]byte, error) {
	type plain LauncherSavedListResult
	return marshalFrame(TypeLauncherSavedListResult, plain(f))
}

func (f LauncherDrain) MarshalJSON() ([]byte, error) {
	type plain LauncherDrain
	return marshalFrame(TypeLauncherDrain, plain(f))
}

func (f LauncherDrainTaken) MarshalJSON() ([]byte, error) {
	type plain LauncherDrainTaken
	return marshalFrame(TypeLauncherDrainTaken, plain(f))
}

func (f LauncherDrainTaken) Validate() error {
	if f.ID == "" {
		return fmt.Errorf("%w: launcher_drain_taken carries no id", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherEndChildren) MarshalJSON() ([]byte, error) {
	type plain LauncherEndChildren
	return marshalFrame(TypeLauncherEndChildren, plain(f))
}

func (f LauncherEndChildren) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_end_children carries no id", ErrMalformedFrame)
	case !plainName(f.ActivationUID):
		return fmt.Errorf("%w: launcher_end_children names activation %q, which is no activation UID", ErrMalformedFrame, redact.Runes(f.ActivationUID, 80))
	}
	return nil
}

func (f LauncherChildrenEnded) MarshalJSON() ([]byte, error) {
	type plain LauncherChildrenEnded
	return marshalFrame(TypeLauncherChildrenEnded, plain(f))
}

func (f LauncherChildrenEnded) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_children_ended carries no id", ErrMalformedFrame)
	case f.Ended && !plainName(f.ActivationUID):
		return fmt.Errorf("%w: launcher_children_ended says the children ended and names no activation", ErrMalformedFrame)
	case f.Ended && f.Error != "":
		return fmt.Errorf("%w: launcher_children_ended says the children ended and gives an error", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherChildrenEndedTaken) MarshalJSON() ([]byte, error) {
	type plain LauncherChildrenEndedTaken
	return marshalFrame(TypeLauncherChildrenEndedTaken, plain(f))
}

func (f LauncherChildrenEndedTaken) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_children_ended_taken carries no id", ErrMalformedFrame)
	case !plainName(f.ActivationUID):
		return fmt.Errorf("%w: launcher_children_ended_taken names activation %q, which is no activation UID", ErrMalformedFrame, redact.Runes(f.ActivationUID, 80))
	}
	return nil
}

func (f LauncherSavedList) Validate() error {
	if f.ID == "" {
		return fmt.Errorf("%w: launcher_saved_list carries no id", ErrMalformedFrame)
	}
	return nil
}

// Validate refuses a result with no id, a list longer than MaxSavedListEntries, a hold whose slot
// is not a role's directory name (a plain path element not starting with `.`), whose key is not a
// plain file name or whose save time is missing, and an unread entry that names nothing.
func (f LauncherSavedListResult) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_saved_list_result carries no id", ErrMalformedFrame)
	case len(f.Holds) > MaxSavedListEntries:
		return fmt.Errorf("%w: launcher_saved_list_result holds %d entries, limit %d", ErrMalformedFrame, len(f.Holds), MaxSavedListEntries)
	case len(f.Unread) > MaxSavedListEntries:
		return fmt.Errorf("%w: launcher_saved_list_result names %d unread files, limit %d", ErrMalformedFrame, len(f.Unread), MaxSavedListEntries)
	}
	for i, hold := range f.Holds {
		switch {
		case !plainName(hold.Slot) || strings.HasPrefix(hold.Slot, "."):
			return fmt.Errorf("%w: launcher_saved_list_result hold %d names slot %q, which is no role's directory", ErrMalformedFrame, i, redact.Runes(hold.Slot, 80))
		case !plainName(hold.Key):
			return fmt.Errorf("%w: launcher_saved_list_result hold %d key %q is not a plain file name", ErrMalformedFrame, i, redact.Runes(hold.Key, 80))
		case hold.SavedAt.IsZero():
			return fmt.Errorf("%w: launcher_saved_list_result hold %d carries no savedAt", ErrMalformedFrame, i)
		}
	}
	for i, file := range f.Unread {
		if file == "" {
			return fmt.Errorf("%w: launcher_saved_list_result unread entry %d names no file", ErrMalformedFrame, i)
		}
	}
	return nil
}

var launcherDrainReasonShape = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func (f LauncherDrain) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_drain carries no id", ErrMalformedFrame)
	case !launcherDrainReasonShape.MatchString(f.Reason):
		return fmt.Errorf("%w: launcher_drain reason %q is not one lowercase word", ErrMalformedFrame, redact.Runes(f.Reason, 40))
	case f.ActiveTurns < 0:
		return fmt.Errorf("%w: launcher_drain counts %d active turns", ErrMalformedFrame, f.ActiveTurns)
	case f.ActivationUID != "" && !plainName(f.ActivationUID):
		return fmt.Errorf("%w: launcher_drain activation %q is not one path name", ErrMalformedFrame, redact.Runes(f.ActivationUID, 80))
	}
	return nil
}

func (f Hello) Validate() error {
	if f.BootToken == "" {
		return fmt.Errorf("%w: hello carries no bootToken", ErrMalformedFrame)
	}
	return nil
}

func (f Handoff) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: handoff carries no id", ErrMalformedFrame)
	case f.CustomInstructions == "":
		return fmt.Errorf("%w: handoff carries no customInstructions", ErrMalformedFrame)
	}
	return nil
}

func (f ReadUnpushed) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: read-unpushed carries no id", ErrMalformedFrame)
	case !claim.IsIssueKey(f.Issue):
		return fmt.Errorf("%w: read-unpushed issue %q is not an issue key", ErrMalformedFrame, f.Issue)
	case f.TimeoutMs <= 0:
		return fmt.Errorf("%w: read-unpushed timeoutMs is %d", ErrMalformedFrame, f.TimeoutMs)
	case len(f.Sessions) > MaxReadUnpushedSessions:
		return fmt.Errorf("%w: read-unpushed names %d sessions, limit %d", ErrMalformedFrame, len(f.Sessions), MaxReadUnpushedSessions)
	}
	for _, session := range f.Sessions {
		if !claim.SessionIDRule.MatchString(session) {
			return fmt.Errorf("%w: read-unpushed session %q is not a session id", ErrMalformedFrame, session)
		}
	}
	return validateWorkspaceMergedHeads("read-unpushed", f.MergedHeads)
}

func (f ReadUnpushedResult) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: read-unpushed-result carries no id", ErrMalformedFrame)
	case f.Commits < 0:
		return fmt.Errorf("%w: read-unpushed-result counts %d commits", ErrMalformedFrame, f.Commits)
	case !f.OK && f.Error == "":
		return fmt.Errorf("%w: read-unpushed-result refuses without a reason", ErrMalformedFrame)
	case !f.OK && (f.Commits != 0 || f.WorkingCopyChanged):
		return fmt.Errorf("%w: read-unpushed-result refuses and still counts unpushed work", ErrMalformedFrame)
	}
	return nil
}

func (f WorkspaceWork) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: workspace-work carries no id", ErrMalformedFrame)
	case !claim.IsIssueKey(f.Issue):
		return fmt.Errorf("%w: workspace-work issue %q is not an issue key", ErrMalformedFrame, f.Issue)
	case f.TimeoutMs <= 0:
		return fmt.Errorf("%w: workspace-work timeoutMs is %d", ErrMalformedFrame, f.TimeoutMs)
	}
	return validateWorkspaceMergedHeads("workspace-work", f.MergedHeads)
}

func validateWorkspaceMergedHeads(kind string, heads []string) error {
	if len(heads) > MaxWorkspaceWorkMergedHeads {
		return fmt.Errorf("%w: %s carries %d merged heads, limit %d", ErrMalformedFrame, kind, len(heads), MaxWorkspaceWorkMergedHeads)
	}
	for i, head := range heads {
		if !commitid.Valid(head) {
			return fmt.Errorf("%w: %s mergedHeads %d, %q, is not a commit id", ErrMalformedFrame, kind, i, cutForError(head))
		}
	}
	return nil
}

func (f WorkspaceWorkResult) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: workspace-work-result carries no id", ErrMalformedFrame)
	case !f.OK && f.Error == "":
		return fmt.Errorf("%w: workspace-work-result refuses without a reason", ErrMalformedFrame)
	case !f.OK && (f.Changed || f.Count != 0 || len(f.Commits) != 0):
		return fmt.Errorf("%w: workspace-work-result refuses and still reports work", ErrMalformedFrame)
	case f.OK && f.Head == "":
		return fmt.Errorf("%w: workspace-work-result carries no head", ErrMalformedFrame)
	case f.Head != "" && !commitid.Valid(f.Head):
		return fmt.Errorf("%w: workspace-work-result head %q is not a commit id", ErrMalformedFrame, cutForError(f.Head))
	case len(f.Commits) > MaxWorkspaceWorkCommits:
		return fmt.Errorf("%w: workspace-work-result lists %d commits, limit %d", ErrMalformedFrame, len(f.Commits), MaxWorkspaceWorkCommits)
	case f.Count < len(f.Commits):
		return fmt.Errorf("%w: workspace-work-result counts %d commits and lists %d", ErrMalformedFrame, f.Count, len(f.Commits))
	}
	for i, commit := range f.Commits {
		if !commitid.Valid(commit) {
			return fmt.Errorf("%w: workspace-work-result commit %d, %q, is not a commit id", ErrMalformedFrame, i, cutForError(commit))
		}
	}
	return nil
}

func cutForError(value string) string {
	limit, _ := commitid.HexLength(commitid.SHA256)
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "…"
}

var digestShape = regexp.MustCompile(`^[0-9a-f]{64}$`)

const LauncherSlicePayloadBytes = 256 << 10

const MaxLauncherSequenceBytes = 64 << 20

const LeakCheckTagPattern = `^leak-check-v[1-9][0-9]*$`

var leakCheckTagShape = regexp.MustCompile(LeakCheckTagPattern)

func ValidLeakCheckTag(tag string) bool { return leakCheckTagShape.MatchString(tag) }

const maxLauncherSlices = MaxLauncherSequenceBytes / LauncherSlicePayloadBytes

func (f LauncherLeakCheck) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_leak_check carries no id", ErrMalformedFrame)
	case f.Count <= 0:
		return fmt.Errorf("%w: launcher_leak_check count is %d", ErrMalformedFrame, f.Count)
	case f.Count > maxLauncherSlices:
		return fmt.Errorf("%w: launcher_leak_check count is %d, which could pass the %d bytes a sequence carries",
			ErrMalformedFrame, f.Count, MaxLauncherSequenceBytes)
	case f.Index < 0 || f.Index >= f.Count:
		return fmt.Errorf("%w: launcher_leak_check index %d of %d", ErrMalformedFrame, f.Index, f.Count)
	case !ValidLeakCheckTag(f.Tag):
		return fmt.Errorf("%w: launcher_leak_check tag %q is not of the shape %s", ErrMalformedFrame, f.Tag, LeakCheckTagPattern)
	case len(f.Payload) == 0:
		return fmt.Errorf("%w: launcher_leak_check %d carries no payload", ErrMalformedFrame, f.Index)
	case len(f.Payload) > LauncherSlicePayloadBytes:
		return fmt.Errorf("%w: launcher_leak_check payload is %d bytes, limit %d", ErrMalformedFrame, len(f.Payload), LauncherSlicePayloadBytes)
	case !digestShape.MatchString(f.SHA256):
		return fmt.Errorf("%w: launcher_leak_check sha256 %q is not a hex SHA-256", ErrMalformedFrame, f.SHA256)
	}
	return nil
}

func (f LauncherLeakCheckResult) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_leak_check_result carries no id", ErrMalformedFrame)
	case f.Index < 0:
		return fmt.Errorf("%w: launcher_leak_check_result index is %d", ErrMalformedFrame, f.Index)
	case !f.OK && f.Error == "":
		return fmt.Errorf("%w: launcher_leak_check_result refuses without a cause", ErrMalformedFrame)
	case !f.OK && f.Installed:
		return fmt.Errorf("%w: launcher_leak_check_result refuses an install it says it made", ErrMalformedFrame)
	}
	return nil
}

func SplitLeakCheck(tag string, body []byte) ([]LauncherLeakCheck, error) {
	switch {
	case !ValidLeakCheckTag(tag):
		return nil, fmt.Errorf("%w: a launcher_leak_check sequence of the tag %q, which is not of the shape %s",
			ErrMalformedFrame, tag, LeakCheckTagPattern)
	case len(body) == 0:
		return nil, fmt.Errorf("%w: a launcher_leak_check sequence of %s carries no body", ErrMalformedFrame, tag)
	case len(body) > MaxLauncherSequenceBytes:
		return nil, fmt.Errorf("%w: a leak check body of %d bytes is over the %d a launcher_leak_check sequence carries",
			ErrMalformedFrame, len(body), MaxLauncherSequenceBytes)
	}
	digest := SequenceDigest(body)
	id := "leak-check-" + tag + "-" + digest[:12]
	count := (len(body) + LauncherSlicePayloadBytes - 1) / LauncherSlicePayloadBytes
	frames := make([]LauncherLeakCheck, 0, count)
	for payload := range slices.Chunk(body, LauncherSlicePayloadBytes) {
		frames = append(frames, LauncherLeakCheck{
			ID: id, Index: len(frames), Count: count, Tag: tag,
			SHA256: digest, Payload: payload,
		})
	}
	return frames, nil
}

func SequenceDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func GitHubTokenDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

var thumbprintShape = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func (f Hello2) Validate() error {
	if f.BootToken == "" {
		return fmt.Errorf("%w: hello2 carries no bootToken", ErrMalformedFrame)
	}
	return validateAgentSecrets("hello2", f.AgentSecrets)
}

// Validate reads the login of a child, which the daemon acts on. The rest of a state is a report.
func (f LauncherState) Validate() error {
	if f.Child == nil {
		return nil
	}
	return validateAgentSecrets("launcher_state child", f.Child.AgentSecrets)
}

func validateAgentSecrets(kind string, id *AgentSecretsHello) error {
	switch {
	case id == nil:
		return nil
	case id.Thumbprint == "":
		return fmt.Errorf("%w: %s agentSecrets carries no thumbprint", ErrMalformedFrame, kind)
	case !thumbprintShape.MatchString(id.Thumbprint):
		return fmt.Errorf("%w: %s agentSecrets thumbprint is not a base64url SHA-256", ErrMalformedFrame, kind)
	case id.PodToken == "":
		return fmt.Errorf("%w: %s agentSecrets carries no podToken", ErrMalformedFrame, kind)
	case strings.Count(id.PodToken, ".") != 2:
		return fmt.Errorf("%w: %s agentSecrets podToken is not a JWT", ErrMalformedFrame, kind)
	}
	return nil
}

func (f LauncherHello) Validate() error {
	switch {
	case f.Token == "":
		return fmt.Errorf("%w: launcher_hello carries no token", ErrMalformedFrame)
	case f.Sandbox == "":
		return fmt.Errorf("%w: launcher_hello carries no sandbox", ErrMalformedFrame)
	case f.Role == "" && !f.Pool && !f.Actor:
		return fmt.Errorf("%w: launcher_hello carries no role", ErrMalformedFrame)
	case f.Role != "" && f.Pool:
		return fmt.Errorf("%w: a pool launcher_hello names role %q", ErrMalformedFrame, f.Role)
	case f.Role != "" && f.Actor:
		return fmt.Errorf("%w: an actor launcher_hello names role %q: each role says hello on a connection of its own", ErrMalformedFrame, f.Role)
	case f.Actor && f.Pool:
		return fmt.Errorf("%w: a launcher_hello is both an actor's and a warm pod's", ErrMalformedFrame)
	case f.PodUID == "":
		return fmt.Errorf("%w: launcher_hello carries no podUid", ErrMalformedFrame)
	case f.LauncherID == "":
		return fmt.Errorf("%w: launcher_hello carries no launcherId", ErrMalformedFrame)
	case f.LeakCheckInstalled && f.LeakCheckTag == "":
		return fmt.Errorf("%w: launcher_hello says a leak check is installed and names no leakCheckTag", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherStart) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_start carries no id", ErrMalformedFrame)
	case f.Generation == 0:
		return fmt.Errorf("%w: launcher_start carries no generation", ErrMalformedFrame)
	case len(f.Argv) == 0:
		return fmt.Errorf("%w: launcher_start carries no argv", ErrMalformedFrame)
	case strings.ContainsAny(f.Claim, "/\x00"):
		return fmt.Errorf("%w: launcher_start claim %q is not a single path element", ErrMalformedFrame, f.Claim)
	}
	for name := range f.Files {
		if name == "." || strings.ContainsRune(name, 0) || !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name {
			return fmt.Errorf("%w: launcher_start file name %q is no path under the generation's directory", ErrMalformedFrame, name)
		}
	}
	if credential := f.GitHubCredential; credential != nil {
		if credential.WaitMs <= 0 {
			return fmt.Errorf("%w: launcher_start gitHubCredential waitMs is %d", ErrMalformedFrame, credential.WaitMs)
		}
		hostsFile := credential.HostsFile
		if !filepath.IsLocal(filepath.FromSlash(hostsFile)) || path.Clean(hostsFile) != hostsFile || path.Base(hostsFile) != "hosts.yml" {
			return fmt.Errorf("%w: launcher_start gitHubCredential hostsFile %q is no hosts.yml under the role's gh directory", ErrMalformedFrame, hostsFile)
		}
	}
	if f.ResumeSession != "" {
		if f.ResumeFile != "" {
			return fmt.Errorf("%w: launcher_start names both resumeFile and resumeSession", ErrMalformedFrame)
		}
		if strings.ContainsAny(f.ResumeSession, "/\x00") {
			return fmt.Errorf("%w: launcher_start resumeSession %q is not a single path element", ErrMalformedFrame, f.ResumeSession)
		}
		resume := "--resume=" + f.ResumeSession
		held := 0
		for _, arg := range f.Argv {
			if arg == resume {
				held++
			}
		}
		if held != 1 {
			return fmt.Errorf("%w: launcher_start argv holds %s %d times, want it exactly once for resumeSession", ErrMalformedFrame, resume, held)
		}
	}
	return f.validateAgent()
}

// Validate refuses an adoption the launcher cannot act on before it writes anything: one with no
// id, issue, repository, default branch, provision command or role; a workspace that is not an
// absolute clean path; a provision file name that is not a plain file name; a role name that is
// not a plain path element or starts with `.`, where the pod keeps directories that are no
// role's; a role with no launcher token; and a gh path that is empty, absolute, climbs out of the
// role's gh directory or is not in its clean form (path.Clean).
//
// An actor's adoption (Actor) differs in three rules: it may carry no provision file; a role that
// carries a launcher token is refused, since every role says hello with the actor token; and an
// adoption whose one role is the controller may name no repository, and then names no default
// branch and no provision command either, since there is no workspace to provision.
func (f LauncherAdopt) Validate() error {
	bare := f.Actor && f.Repo == ""
	switch {
	case bare && !f.controllerOnly():
		return fmt.Errorf("%w: an actor's launcher_adopt carries no repo, which only a controller actor's adoption may leave out", ErrMalformedFrame)
	case f.Repo == "" && !bare:
		return fmt.Errorf("%w: launcher_adopt carries no repo", ErrMalformedFrame)
	case bare && (f.DefaultBranch != "" || len(f.InitArgv) != 0):
		return fmt.Errorf("%w: an actor's launcher_adopt carries no repo and still names a defaultBranch or an initArgv", ErrMalformedFrame)
	case f.DefaultBranch == "" && !bare:
		return fmt.Errorf("%w: launcher_adopt carries no defaultBranch", ErrMalformedFrame)
	case !filepath.IsAbs(f.Workspace) || filepath.Clean(f.Workspace) != f.Workspace:
		return fmt.Errorf("%w: launcher_adopt workspace %q is not an absolute clean path", ErrMalformedFrame, f.Workspace)
	case len(f.InitArgv) == 0 && !bare:
		return fmt.Errorf("%w: launcher_adopt carries no initArgv", ErrMalformedFrame)
	case len(f.Provision) == 0 && !f.Actor:
		return fmt.Errorf("%w: launcher_adopt carries no provision file", ErrMalformedFrame)
	case f.CipherTokenURL != "" && !f.Actor:
		return fmt.Errorf("%w: a warm pod's launcher_adopt names a cipherTokenUrl, which only an actor's adoption names", ErrMalformedFrame)
	case f.CipherTokenURL != "" && !httpsOrigin(f.CipherTokenURL):
		return fmt.Errorf("%w: launcher_adopt cipherTokenUrl %q is not an https origin", ErrMalformedFrame, f.CipherTokenURL)
	}
	for name := range f.Provision {
		if !plainName(name) {
			return fmt.Errorf("%w: launcher_adopt provision file name %q is not a plain file name", ErrMalformedFrame, name)
		}
	}
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_adopt carries no id", ErrMalformedFrame)
	case f.Issue == "":
		return fmt.Errorf("%w: launcher_adopt carries no issue", ErrMalformedFrame)
	case len(f.Roles) == 0:
		return fmt.Errorf("%w: launcher_adopt carries no role", ErrMalformedFrame)
	}
	for role, files := range f.Roles {
		if !plainName(role) || strings.HasPrefix(role, ".") {
			return fmt.Errorf("%w: launcher_adopt role %q is not a plain path element", ErrMalformedFrame, role)
		}
		if files.LauncherToken == "" && !f.Actor {
			return fmt.Errorf("%w: launcher_adopt role %s carries no launcherToken", ErrMalformedFrame, role)
		}
		if files.LauncherToken != "" && f.Actor {
			return fmt.Errorf("%w: an actor's launcher_adopt role %s carries a launcherToken: each role says hello with the actor token", ErrMalformedFrame, role)
		}
		for name := range files.GH {
			if strings.ContainsRune(name, 0) || !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name {
				return fmt.Errorf("%w: launcher_adopt role %s gh path %q is no file under its gh directory", ErrMalformedFrame, role, name)
			}
		}
	}
	return nil
}

func (f LauncherAdopt) controllerOnly() bool {
	_, controller := f.Roles[string(claim.RoleController)]
	return len(f.Roles) == 1 && controller
}

// plainName is whether name is one path element: not empty, not `.` or `..`, and holding no `/`
// and no NUL.
// httpsOrigin says whether origin is https://<host>[:port], with no user, path, trailing slash,
// query or fragment.
func httpsOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Path == "" && u.RawPath == "" &&
		u.Opaque == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && !strings.Contains(origin, "#")
}

func plainName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\x00")
}

func (f LauncherStop) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_stop carries no id", ErrMalformedFrame)
	case f.Generation == 0:
		return fmt.Errorf("%w: launcher_stop carries no generation", ErrMalformedFrame)
	case f.GraceMs <= 0:
		return fmt.Errorf("%w: launcher_stop graceMs is %d", ErrMalformedFrame, f.GraceMs)
	}
	return nil
}

func (g LauncherMemoryGuard) Validate() error {
	for _, member := range []struct {
		name          string
		value, lo, hi int
	}{
		{"actPercent", g.ActPercent, MemoryGuardActMin, MemoryGuardActMax},
		{"floorPercent", g.FloorPercent, MemoryGuardFloorMin, MemoryGuardFloorMax},
		{"waitSeconds", g.WaitSeconds, MemoryGuardWaitMin, MemoryGuardWaitMax},
		{"intervalMilliseconds", g.IntervalMilliseconds, MemoryGuardIntervalMin, MemoryGuardIntervalMax},
	} {
		if member.value < member.lo || member.value > member.hi {
			return fmt.Errorf("%w: launcher_hello_ack memoryGuard.%s is %d, not between %d and %d",
				ErrMalformedFrame, member.name, member.value, member.lo, member.hi)
		}
	}
	return nil
}

func (f LauncherMemoryKill) Validate() error {
	switch {
	case f.Guard == "":
		return fmt.Errorf("%w: launcher_memory_kill carries no guard", ErrMalformedFrame)
	case f.Sequence < 1:
		return fmt.Errorf("%w: launcher_memory_kill sequence is %d", ErrMalformedFrame, f.Sequence)
	case f.PID <= 0:
		return fmt.Errorf("%w: launcher_memory_kill pid is %d", ErrMalformedFrame, f.PID)
	case f.LimitBytes == 0:
		return fmt.Errorf("%w: launcher_memory_kill carries no limitBytes", ErrMalformedFrame)
	case len(f.Executable) > MemoryKillExecutableBytes:
		return fmt.Errorf("%w: launcher_memory_kill executable is %d bytes, limit %d", ErrMalformedFrame, len(f.Executable), MemoryKillExecutableBytes)
	case f.Cause != MemoryKillCauseGuard && f.Cause != MemoryKillCauseGuardAgent && f.Cause != MemoryKillCauseKernel &&
		f.Cause != MemoryKillCauseKernelProtected:
		return fmt.Errorf("%w: launcher_memory_kill cause is %q, not %q, %q, %q or none",
			ErrMalformedFrame, f.Cause, MemoryKillCauseGuardAgent, MemoryKillCauseKernel, MemoryKillCauseKernelProtected)
	}
	return nil
}

func (f LauncherVolumeReport) Validate() error {
	switch {
	case f.Trimmer == "":
		return fmt.Errorf("%w: launcher_volume_report carries no trimmer", ErrMalformedFrame)
	case f.Episode < 1:
		return fmt.Errorf("%w: launcher_volume_report episode is %d", ErrMalformedFrame, f.Episode)
	}
	for _, list := range []struct {
		name      string
		held, cap int
	}{
		{"sizes", len(f.Sizes), VolumeReportSizes},
		{"sizesMissing", len(f.SizesMissing), VolumeReportSizesMissing},
		{"refusedReads", len(f.RefusedReads), VolumeReportRefusedReads},
		{"faults", len(f.Faults), VolumeReportFaults},
	} {
		if list.held > list.cap {
			return fmt.Errorf("%w: launcher_volume_report %s holds %d entries, past the %d a report may hold", ErrMalformedFrame, list.name, list.held, list.cap)
		}
	}
	return nil
}

func (f AgentSecretsEnrollment) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: agent-secrets-enrollment carries no id", ErrMalformedFrame)
	case f.EnrollmentID == "":
		return fmt.Errorf("%w: agent-secrets-enrollment carries no enrollmentId", ErrMalformedFrame)
	}
	return nil
}

func (f AgentSecretsToken) Validate() error {
	if f.ID == "" {
		return fmt.Errorf("%w: agent-secrets-token carries no id", ErrMalformedFrame)
	}
	return nil
}

func Decode(line []byte) (Frame, error) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: %q", ErrNotAFrame, redact.Runes(string(line), 80))
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(trimmed, &head); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotAFrame, err)
	}
	switch head.Type {
	case TypeHello:
		return decodeInto[Hello](trimmed)
	case TypeHelloAck:
		return decodeInto[HelloAck](trimmed)
	case TypeNegotiateProtocol:
		return decodeInto[NegotiateProtocol](trimmed)
	case TypePrompt:
		return decodeInto[Prompt](trimmed)
	case TypeResponse:
		return decodeInto[Response](trimmed)
	case TypeGetState:
		return decodeInto[GetState](trimmed)
	case TypeHandoff:
		return decodeInto[Handoff](trimmed)
	case TypeAgentStart:
		return decodeInto[AgentStart](trimmed)
	case TypeAgentEnd:
		return decodeInto[AgentEnd](trimmed)
	case TypeToolExecutionStart:
		return decodeInto[ToolExecutionStart](trimmed)
	case TypeToolExecutionEnd:
		return decodeInto[ToolExecutionEnd](trimmed)
	case TypePromptResult:
		return decodeInto[PromptResult](trimmed)
	case TypeShutdown:
		return Shutdown{}, nil
	case TypeRPCChunk:
		return decodeInto[RPCChunk](trimmed)
	case TypeHello2:
		return decodeInto[Hello2](trimmed)
	case TypeAgentSecretsEnrollment:
		return decodeInto[AgentSecretsEnrollment](trimmed)
	case TypeAgentSecretsEnrollmentResult:
		return decodeInto[AgentSecretsEnrollmentResult](trimmed)
	case TypeAgentSecretsToken:
		return decodeInto[AgentSecretsToken](trimmed)
	case TypeAgentSecretsTokenResult:
		return decodeInto[AgentSecretsTokenResult](trimmed)
	case TypeLauncherHello:
		return decodeInto[LauncherHello](trimmed)
	case TypeLauncherHelloAck:
		return decodeInto[LauncherHelloAck](trimmed)
	case TypeLauncherState:
		return decodeInto[LauncherState](trimmed)
	case TypeLauncherStart:
		return decodeInto[LauncherStart](trimmed)
	case TypeLauncherStartResult:
		return decodeInto[LauncherStartResult](trimmed)
	case TypeLauncherStop:
		return decodeInto[LauncherStop](trimmed)
	case TypeLauncherStopResult:
		return decodeInto[LauncherStopResult](trimmed)
	case TypeWorkspaceWork:
		return decodeInto[WorkspaceWork](trimmed)
	case TypeWorkspaceWorkResult:
		return decodeInto[WorkspaceWorkResult](trimmed)
	case TypeLauncherRestored:
		return decodeInto[LauncherRestored](trimmed)
	case TypeReadUnpushed:
		return decodeInto[ReadUnpushed](trimmed)
	case TypeReadUnpushedResult:
		return decodeInto[ReadUnpushedResult](trimmed)
	case TypeLauncherMemoryKill:
		return decodeInto[LauncherMemoryKill](trimmed)
	case TypeLauncherVolumeReport:
		return decodeInto[LauncherVolumeReport](trimmed)
	case TypeLauncherLeakCheck:
		return decodeInto[LauncherLeakCheck](trimmed)
	case TypeLauncherLeakCheckResult:
		return decodeInto[LauncherLeakCheckResult](trimmed)
	case TypeLauncherAdopt:
		return decodeInto[LauncherAdopt](trimmed)
	case TypeLauncherAdoptResult:
		return decodeInto[LauncherAdoptResult](trimmed)
	case TypeLauncherRefreshGitHub:
		return decodeInto[LauncherRefreshGitHub](trimmed)
	case TypeLauncherRefreshGitHubResult:
		return decodeInto[LauncherRefreshGitHubResult](trimmed)
	case TypeLauncherSavedList:
		return decodeInto[LauncherSavedList](trimmed)
	case TypeLauncherSavedListResult:
		return decodeInto[LauncherSavedListResult](trimmed)
	case TypeLauncherDrain:
		return decodeInto[LauncherDrain](trimmed)
	case TypeLauncherDrainTaken:
		return decodeInto[LauncherDrainTaken](trimmed)
	case TypeLauncherEndChildren:
		return decodeInto[LauncherEndChildren](trimmed)
	case TypeLauncherChildrenEnded:
		return decodeInto[LauncherChildrenEnded](trimmed)
	case TypeLauncherChildrenEndedTaken:
		return decodeInto[LauncherChildrenEndedTaken](trimmed)
	case TypeModelTotals:
		return decodeInto[ModelTotals](trimmed)
	case TypeModelTotalsResult:
		return decodeInto[ModelTotalsResult](trimmed)
	case TypeModelTotalsFinal:
		return decodeInto[ModelTotalsFinal](trimmed)
	case TypeLegionSetModel:
		return decodeInto[LegionSetModel](trimmed)
	case TypeTurnEndAck:
		return decodeInto[TurnEndAck](trimmed)
	case TypeLauncherTurnEnded:
		return decodeInto[LauncherTurnEnded](trimmed)
	case TypeLauncherTurnEndedAnswer:
		return decodeInto[LauncherTurnEndedAnswer](trimmed)
	case TypeLauncherSavedReport:
		return decodeInto[LauncherSavedReport](trimmed)
	case TypeLauncherSavedReportAnswer:
		return decodeInto[LauncherSavedReportAnswer](trimmed)
	case TypeLauncherCancelTurn:
		return decodeInto[LauncherCancelTurn](trimmed)
	case TypeLauncherCancelTurnAnswer:
		return decodeInto[LauncherCancelTurnAnswer](trimmed)
	case TypeLauncherCompact:
		return decodeInto[LauncherCompact](trimmed)
	case TypeLauncherCompactAnswer:
		return decodeInto[LauncherCompactAnswer](trimmed)
	case TypeLauncherAdmission:
		return decodeInto[LauncherAdmission](trimmed)
	case TypeLauncherAdmissionAnswer:
		return decodeInto[LauncherAdmissionAnswer](trimmed)
	default:
		return Raw{Type: head.Type, JSON: bytes.Clone(trimmed)}, nil
	}
}

func decodeInto[T Frame](line []byte) (Frame, error) {
	var frame T
	if err := json.Unmarshal(line, &frame); err != nil {
		return nil, fmt.Errorf("decode the %s frame: %w", frame.FrameType(), err)
	}
	return frame, nil
}

func marshalFrame(frameType string, fields any) ([]byte, error) {
	rest, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	head := `{"type":"` + frameType + `"`
	if len(rest) == len("{}") {
		return []byte(head + "}"), nil
	}
	out := make([]byte, 0, len(head)+len(rest))
	out = append(out, head...)
	out = append(out, ',')
	return append(out, rest[1:]...), nil
}

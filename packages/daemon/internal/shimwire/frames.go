package shimwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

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
}

type AgentSecretsEnrollment struct {
	ID           string `json:"id"`
	EnrollmentID string `json:"enrollmentId"`
}

type AgentSecretsEnrollmentResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type AgentSecretsToken struct {
	ID string `json:"id"`
}

type AgentSecretsTokenResult struct {
	ID       string `json:"id"`
	OK       bool   `json:"ok"`
	PodToken string `json:"podToken,omitempty"`
	Error    string `json:"error,omitempty"`
}

type LauncherHello struct {
	Token              string `json:"token"`
	Sandbox            string `json:"sandbox"`
	Role               string `json:"role"`
	PodUID             string `json:"podUid"`
	LauncherID         string `json:"launcherId"`
	LeakCheckTag       string `json:"leakCheckTag,omitempty"`
	LeakCheckInstalled bool   `json:"leakCheckInstalled,omitempty"`
	ResumesBySession   bool   `json:"resumesBySession,omitempty"`
	ReadsWorkspace     bool   `json:"readsWorkspace,omitempty"`
	CredentialWait     bool   `json:"credentialWait,omitempty"`
	ActsAfterGiveUp    bool   `json:"actsAfterGiveUp,omitempty"`
	Pool               bool   `json:"pool,omitempty"`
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

type LauncherHelloAck struct {
	MemoryGuard *LauncherMemoryGuard `json:"memoryGuard,omitempty"`
	VolumeTrim  *LauncherVolumeTrim  `json:"volumeTrim,omitempty"`
	KernelKills bool                 `json:"kernelKills,omitempty"`
	AgentKills  bool                 `json:"agentKills,omitempty"`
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

type LauncherChild struct {
	Generation uint64 `json:"generation"`
	PID        int    `json:"pid"`
}

type LauncherExit struct {
	Generation uint64 `json:"generation"`
	Code       int    `json:"code"`
	Signal     string `json:"signal,omitempty"`
}

const LauncherExitSetupFailed = -2

type LauncherState struct {
	Child    *LauncherChild `json:"child,omitempty"`
	LastExit *LauncherExit  `json:"lastExit,omitempty"`
}

type LauncherStart struct {
	ID               string                    `json:"id"`
	Generation       uint64                    `json:"generation"`
	Argv             []string                  `json:"argv"`
	Env              []string                  `json:"env"`
	Files            map[string]string         `json:"files,omitempty"`
	ResumeFile       string                    `json:"resumeFile,omitempty"`
	ResumeSession    string                    `json:"resumeSession,omitempty"`
	AgentExecutable  string                    `json:"agentExecutable,omitempty"`
	GitHubCredential *LauncherGitHubCredential `json:"gitHubCredential,omitempty"`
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
	ID                string         `json:"id"`
	OK                bool           `json:"ok"`
	RunningGeneration uint64         `json:"runningGeneration,omitempty"`
	Error             string         `json:"error,omitempty"`
	Session           SessionRefusal `json:"session,omitempty"`
}

type LauncherStop struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	GraceMs    int    `json:"graceMs"`
}

type LauncherStopResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type HelloAck struct{}

type NegotiateProtocol struct {
	ID              string `json:"id"`
	ProtocolVersion int    `json:"protocolVersion"`
}

// Prompt is Oh My Pi's `prompt` RPC command. The daemon never sends one: a task reaches the agent
// as an Envoy card. The shim forwards it to the harness unchanged, as any frame it does not answer
// itself, and the tmux runtime's stand-in Oh My Pi reads it as its test's way to start a turn
// (runtime/tmux/testdata/omp-standin.go).
type Prompt struct {
	ID      string `json:"id"`
	Message string `json:"message"`
}

type Response struct {
	ID      string          `json:"id"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error,omitempty"`
	Code    string          `json:"code,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// StartupHold is reported by the Claude Code bridge during its bounded initialize wait.
// An answer that omits it, such as Oh My Pi's, is not holding for startup.
type StateData struct {
	IsStreaming *bool `json:"isStreaming"`
	StartupHold bool  `json:"startupHold,omitempty"`
}

// GetState asks the worker whether a turn is running or initialization holds deliveries.
type GetState struct {
	ID string `json:"id"`
}

type Handoff struct {
	ID                 string `json:"id"`
	CustomInstructions string `json:"customInstructions"`
}

// AgentStart is OMP beginning a turn. It names nothing: which task a turn reads is the Envoy card
// the agent takes in it.
type AgentStart struct{}

// AgentEnd is OMP finishing a run of the agent. Its real form carries the whole transcript, which
// is why it is the frame that arrives chunked. IsTerminal and AwaitingAsyncWork are Oh My Pi's
// word on whether the run is the last of its turn (omp://rpc.md, agent_end): IsTerminal false
// means a continuation or an async delivery remains, and AwaitingAsyncWork true says the only
// thing that remains is a background job's result. The Claude Code bridge writes neither, since
// each of its runs is a turn.
type AgentEnd struct {
	IsTerminal        *bool `json:"isTerminal,omitempty"`
	AwaitingAsyncWork *bool `json:"awaitingAsyncWork,omitempty"`
}

// Terminal is whether the run that ended is the last of its turn. Only a run that leaves a
// continuation queued — a message or an Envoy card it took too late to read — is followed by the
// next run of the same turn. A run that waits only on background work has finished its turn's
// input: the job's result, if it ever comes, starts a turn of the agent's own, and a job that
// never wakes the agent leaves no next run at all.
func (f AgentEnd) Terminal() bool {
	return f.IsTerminal == nil || *f.IsTerminal || (f.AwaitingAsyncWork != nil && *f.AwaitingAsyncWork)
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
func (ModelTotals) FrameType() string                  { return TypeModelTotals }
func (ModelTotalsResult) FrameType() string            { return TypeModelTotalsResult }
func (ModelTotalsFinal) FrameType() string             { return TypeModelTotalsFinal }
func (LegionSetModel) FrameType() string               { return TypeLegionSetModel }

func (f Hello) MarshalJSON() ([]byte, error) {
	type plain Hello
	return marshalFrame(TypeHello, plain(f))
}

func (HelloAck) MarshalJSON() ([]byte, error) { return marshalFrame(TypeHelloAck, struct{}{}) }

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

func (AgentStart) MarshalJSON() ([]byte, error) { return marshalFrame(TypeAgentStart, struct{}{}) }

func (f AgentEnd) MarshalJSON() ([]byte, error) {
	type plain AgentEnd
	return marshalFrame(TypeAgentEnd, plain(f))
}

func (f ToolExecutionStart) MarshalJSON() ([]byte, error) {
	type plain ToolExecutionStart
	return marshalFrame(TypeToolExecutionStart, plain(f))
}

func (f ToolExecutionEnd) MarshalJSON() ([]byte, error) {
	type plain ToolExecutionEnd
	return marshalFrame(TypeToolExecutionEnd, plain(f))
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
		if !commitIDShape.MatchString(head) {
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
	case f.OK && f.Head == "":
		return fmt.Errorf("%w: workspace-work-result carries no head", ErrMalformedFrame)
	case f.Head != "" && !commitIDShape.MatchString(f.Head):
		return fmt.Errorf("%w: workspace-work-result head %q is not a commit id", ErrMalformedFrame, cutForError(f.Head))
	case len(f.Commits) > MaxWorkspaceWorkCommits:
		return fmt.Errorf("%w: workspace-work-result lists %d commits, limit %d", ErrMalformedFrame, len(f.Commits), MaxWorkspaceWorkCommits)
	case f.Count < len(f.Commits):
		return fmt.Errorf("%w: workspace-work-result counts %d commits and lists %d", ErrMalformedFrame, f.Count, len(f.Commits))
	}
	for i, commit := range f.Commits {
		if !commitIDShape.MatchString(commit) {
			return fmt.Errorf("%w: workspace-work-result commit %d, %q, is not a commit id", ErrMalformedFrame, i, cutForError(commit))
		}
	}
	return nil
}

var commitIDShape = regexp.MustCompile(`^[0-9a-f]{40}$`)

func cutForError(value string) string {
	if len(value) <= 64 {
		return value
	}
	return value[:64] + "…"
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
	if f.AgentSecrets == nil {
		return nil
	}
	switch id := f.AgentSecrets; {
	case id.Thumbprint == "":
		return fmt.Errorf("%w: hello2 agentSecrets carries no thumbprint", ErrMalformedFrame)
	case !thumbprintShape.MatchString(id.Thumbprint):
		return fmt.Errorf("%w: hello2 agentSecrets thumbprint is not a base64url SHA-256", ErrMalformedFrame)
	case id.PodToken == "":
		return fmt.Errorf("%w: hello2 agentSecrets carries no podToken", ErrMalformedFrame)
	case strings.Count(id.PodToken, ".") != 2:
		return fmt.Errorf("%w: hello2 agentSecrets podToken is not a JWT", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherHello) Validate() error {
	switch {
	case f.Token == "":
		return fmt.Errorf("%w: launcher_hello carries no token", ErrMalformedFrame)
	case f.Sandbox == "":
		return fmt.Errorf("%w: launcher_hello carries no sandbox", ErrMalformedFrame)
	case f.Role == "" && !f.Pool:
		return fmt.Errorf("%w: launcher_hello carries no role", ErrMalformedFrame)
	case f.Role != "" && f.Pool:
		return fmt.Errorf("%w: a pool launcher_hello names role %q", ErrMalformedFrame, f.Role)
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
	}
	for name := range f.Files {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
			return fmt.Errorf("%w: launcher_start file name %q is not a plain file name", ErrMalformedFrame, name)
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
	return nil
}

// Validate refuses an adoption the launcher cannot act on before it writes anything: one with no
// id, issue, repository, default branch, provision command or role; a workspace that is not an
// absolute clean path; a provision file name that is not a plain file name; a role name that is
// not a plain path element or starts with `.`, where the pod keeps directories that are no
// role's; a role with no launcher token; and a gh path that is empty, absolute, climbs out of the
// role's gh directory or is not in its clean form (path.Clean).
func (f LauncherAdopt) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_adopt carries no id", ErrMalformedFrame)
	case f.Issue == "":
		return fmt.Errorf("%w: launcher_adopt carries no issue", ErrMalformedFrame)
	case f.Repo == "":
		return fmt.Errorf("%w: launcher_adopt carries no repo", ErrMalformedFrame)
	case f.DefaultBranch == "":
		return fmt.Errorf("%w: launcher_adopt carries no defaultBranch", ErrMalformedFrame)
	case !filepath.IsAbs(f.Workspace) || filepath.Clean(f.Workspace) != f.Workspace:
		return fmt.Errorf("%w: launcher_adopt workspace %q is not an absolute clean path", ErrMalformedFrame, f.Workspace)
	case len(f.InitArgv) == 0:
		return fmt.Errorf("%w: launcher_adopt carries no initArgv", ErrMalformedFrame)
	case len(f.Provision) == 0:
		return fmt.Errorf("%w: launcher_adopt carries no provision file", ErrMalformedFrame)
	case len(f.Roles) == 0:
		return fmt.Errorf("%w: launcher_adopt carries no role", ErrMalformedFrame)
	}
	for name := range f.Provision {
		if !plainName(name) {
			return fmt.Errorf("%w: launcher_adopt provision file name %q is not a plain file name", ErrMalformedFrame, name)
		}
	}
	for role, files := range f.Roles {
		if !plainName(role) || strings.HasPrefix(role, ".") {
			return fmt.Errorf("%w: launcher_adopt role %q is not a plain path element", ErrMalformedFrame, role)
		}
		if files.LauncherToken == "" {
			return fmt.Errorf("%w: launcher_adopt role %s carries no launcherToken", ErrMalformedFrame, role)
		}
		for name := range files.GH {
			if strings.ContainsRune(name, 0) || !filepath.IsLocal(filepath.FromSlash(name)) || path.Clean(name) != name {
				return fmt.Errorf("%w: launcher_adopt role %s gh path %q is no file under its gh directory", ErrMalformedFrame, role, name)
			}
		}
	}
	return nil
}

// plainName is whether name is one path element: not empty, not `.` or `..`, and holding no `/`
// and no NUL.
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
		Type              string          `json:"type"`
		IsTerminal        json.RawMessage `json:"isTerminal"`
		AwaitingAsyncWork json.RawMessage `json:"awaitingAsyncWork"`
	}
	if err := json.Unmarshal(trimmed, &head); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotAFrame, err)
	}
	switch head.Type {
	case TypeHello:
		return decodeInto[Hello](trimmed)
	case TypeHelloAck:
		return HelloAck{}, nil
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
		return AgentStart{}, nil
	case TypeAgentEnd:
		var end AgentEnd
		if len(head.IsTerminal) > 0 {
			if err := json.Unmarshal(head.IsTerminal, &end.IsTerminal); err != nil {
				return nil, fmt.Errorf("%w: agent_end's isTerminal: %w", ErrMalformedFrame, err)
			}
		}
		if len(head.AwaitingAsyncWork) > 0 {
			if err := json.Unmarshal(head.AwaitingAsyncWork, &end.AwaitingAsyncWork); err != nil {
				return nil, fmt.Errorf("%w: agent_end's awaitingAsyncWork: %w", ErrMalformedFrame, err)
			}
		}
		return end, nil
	case TypeToolExecutionStart:
		return decodeInto[ToolExecutionStart](trimmed)
	case TypeToolExecutionEnd:
		return decodeInto[ToolExecutionEnd](trimmed)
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
	case TypeModelTotals:
		return decodeInto[ModelTotals](trimmed)
	case TypeModelTotalsResult:
		return decodeInto[ModelTotalsResult](trimmed)
	case TypeModelTotalsFinal:
		return decodeInto[ModelTotalsFinal](trimmed)
	case TypeLegionSetModel:
		return decodeInto[LegionSetModel](trimmed)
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

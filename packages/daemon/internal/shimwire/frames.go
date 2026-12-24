package shimwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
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
	TypePromptResult                 = "prompt_result"
	TypeShutdown                     = "shutdown"
	TypeRPCChunk                     = "rpc_chunk"
	TypeHello2                       = "hello2"
	TypeAgentSecretsEnrollment       = "agent-secrets-enrollment"
	TypeAgentSecretsEnrollmentResult = "agent-secrets-enrollment-result"
	TypeAgentSecretsToken            = "agent-secrets-token"
	TypeAgentSecretsTokenResult      = "agent-secrets-token-result"
	TypeActorBootstrap               = "actor_bootstrap"
	TypeActorBootstrapAck            = "actor_bootstrap_ack"
	TypeLauncherHello                = "launcher_hello"
	TypeLauncherHelloAck             = "launcher_hello_ack"
	TypeLauncherState                = "launcher_state"
	TypeLauncherStart                = "launcher_start"
	TypeLauncherStartResult          = "launcher_start_result"
	TypeLauncherStop                 = "launcher_stop"
	TypeLauncherStopResult           = "launcher_stop_result"
	TypeLauncherAdmission            = "launcher_admission"
	TypeLauncherAdmissionResult      = "launcher_admission_result"
	TypeLauncherFreeze               = "launcher_freeze"
	TypeLauncherThaw                 = "launcher_thaw"
	TypeLauncherRestart              = "launcher_restart"
	TypeLauncherTransitionResult     = "launcher_transition_result"
	TypeLauncherNonce                = "launcher_nonce"
	TypeLauncherNonceResult          = "launcher_nonce_result"
	TypeLauncherRoleKey              = "launcher_role_key"
	TypeLauncherRoleKeyResult        = "launcher_role_key_result"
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
	Proof              string `json:"proof,omitempty"`
	Sandbox            string `json:"sandbox"`
	Role               string `json:"role"`
	PodUID             string `json:"podUid"`
	LauncherID         string `json:"launcherId"`
	Build              string `json:"build,omitempty"`
	LeakCheckTag       string `json:"leakCheckTag,omitempty"`
	LeakCheckInstalled bool   `json:"leakCheckInstalled,omitempty"`
	ResumesBySession   bool   `json:"resumesBySession,omitempty"`
	ReadsWorkspace     bool   `json:"readsWorkspace,omitempty"`
	CredentialWait     bool   `json:"credentialWait,omitempty"`
	ActsAfterGiveUp    bool   `json:"actsAfterGiveUp,omitempty"`
	Pool               bool   `json:"pool,omitempty"`
	Freezes            bool   `json:"freezes,omitempty"`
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

type ActorBootstrap struct {
	ActorUID   string `json:"actor_uid"`
	StartToken string `json:"start_token"`
	Thumbprint string `json:"thumbprint"`
}

type ActorBootstrapAck struct {
	BindingID          string `json:"binding_id"`
	LauncherGeneration int64  `json:"launcher_generation"`
}

func (f ActorBootstrap) Validate() error {
	var decoded [32]byte
	if f.ActorUID == "" || len(f.ActorUID) > 128 {
		return ErrMalformedFrame
	}
	for _, value := range [...]string{f.StartToken, f.Thumbprint} {
		if len(value) != base64.RawURLEncoding.EncodedLen(len(decoded)) {
			return ErrMalformedFrame
		}
		if n, err := base64.RawURLEncoding.Strict().Decode(decoded[:], []byte(value)); err != nil || n != len(decoded) {
			return ErrMalformedFrame
		}
	}
	return nil
}

type LauncherHelloAck struct {
	StoreDiagnostics bool `json:"storeDiagnostics,omitempty"`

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
	Child    *LauncherChild  `json:"child,omitempty"`
	LastExit *LauncherExit   `json:"lastExit,omitempty"`
	Health   *LauncherHealth `json:"health,omitempty"`
}

type LauncherHealth struct {
	TransitionID string `json:"transitionId,omitempty"`
	Frozen       bool   `json:"frozen,omitempty"`
	Drains       uint64 `json:"drains,omitempty"`
}

type LauncherAdmission struct {
	TransitionID    string `json:"transitionId"`
	Closed          bool   `json:"closed"`
	ReleasePresence bool   `json:"releasePresence,omitempty"`
}

type LauncherAdmissionResult struct {
	TransitionID     string `json:"transitionId"`
	Closed           bool   `json:"closed"`
	Turn             bool   `json:"turn"`
	Background       bool   `json:"background"`
	PresenceReleased bool   `json:"presenceReleased,omitempty"`
	Error            string `json:"error,omitempty"`
}

type WorkerAdmission struct {
	Sequence uint64            `json:"sequence"`
	Request  LauncherAdmission `json:"request"`
}

type WorkerAdmissionResult struct {
	Sequence  uint64                  `json:"sequence"`
	Result    LauncherAdmissionResult `json:"result"`
	IdleProcs map[int]uint64          `json:"idleProcs,omitempty"`
}

type LauncherFreeze struct {
	TransitionID string `json:"transitionId"`
}

type LauncherThaw struct {
	TransitionID string `json:"transitionId"`
}

type LauncherRestart struct {
	TransitionID string `json:"transitionId"`
}

type LauncherTransitionResult struct {
	TransitionID string `json:"transitionId"`
	Command      string `json:"command"`
	Error        string `json:"error,omitempty"`
}

type LauncherNonce struct {
	ID    string  `json:"id"`
	Value *string `json:"value,omitempty"`
}

type LauncherNonceResult struct {
	ID    string `json:"id"`
	Value string `json:"value,omitempty"`
	Error string `json:"error,omitempty"`
}

type LauncherRoleKey struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
}

type LauncherRoleKeyResult struct {
	ID         string `json:"id"`
	Thumbprint string `json:"thumbprint,omitempty"`
	Error      string `json:"error,omitempty"`
}

type LauncherActorBinding struct {
	ID         string `json:"id"`
	Owner      string `json:"owner"`
	Session    string `json:"session"`
	Generation int64  `json:"generation"`
}

func (LauncherAdmission) FrameType() string        { return TypeLauncherAdmission }
func (LauncherAdmissionResult) FrameType() string  { return TypeLauncherAdmissionResult }
func (LauncherFreeze) FrameType() string           { return TypeLauncherFreeze }
func (LauncherThaw) FrameType() string             { return TypeLauncherThaw }
func (LauncherRestart) FrameType() string          { return TypeLauncherRestart }
func (LauncherTransitionResult) FrameType() string { return TypeLauncherTransitionResult }
func (LauncherNonce) FrameType() string            { return TypeLauncherNonce }
func (LauncherNonceResult) FrameType() string      { return TypeLauncherNonceResult }
func (LauncherRoleKey) FrameType() string          { return TypeLauncherRoleKey }
func (LauncherRoleKeyResult) FrameType() string    { return TypeLauncherRoleKeyResult }

func (f LauncherRoleKey) MarshalJSON() ([]byte, error) {
	type plain LauncherRoleKey
	return marshalFrame(f.FrameType(), plain(f))
}

func (f LauncherRoleKeyResult) MarshalJSON() ([]byte, error) {
	type plain LauncherRoleKeyResult
	return marshalFrame(f.FrameType(), plain(f))
}

func (f LauncherAdmission) MarshalJSON() ([]byte, error) {
	type plain LauncherAdmission
	return marshalFrame(f.FrameType(), plain(f))
}
func (f LauncherAdmissionResult) MarshalJSON() ([]byte, error) {
	type plain LauncherAdmissionResult
	return marshalFrame(f.FrameType(), plain(f))
}
func (f LauncherFreeze) MarshalJSON() ([]byte, error) {
	type plain LauncherFreeze
	return marshalFrame(f.FrameType(), plain(f))
}
func (f LauncherThaw) MarshalJSON() ([]byte, error) {
	type plain LauncherThaw
	return marshalFrame(f.FrameType(), plain(f))
}
func (f LauncherRestart) MarshalJSON() ([]byte, error) {
	type plain LauncherRestart
	return marshalFrame(f.FrameType(), plain(f))
}
func (f LauncherTransitionResult) MarshalJSON() ([]byte, error) {
	type plain LauncherTransitionResult
	return marshalFrame(f.FrameType(), plain(f))
}
func (f LauncherNonce) MarshalJSON() ([]byte, error) {
	type plain LauncherNonce
	return marshalFrame(f.FrameType(), plain(f))
}
func (f LauncherNonceResult) MarshalJSON() ([]byte, error) {
	type plain LauncherNonceResult
	return marshalFrame(f.FrameType(), plain(f))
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
	ActorBinding     *LauncherActorBinding     `json:"actorBinding,omitempty"`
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

type Prompt struct {
	ID         string `json:"id"`
	DeliveryID string `json:"deliveryId"`
	Message    string `json:"message"`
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

type AgentEnd struct{}

const PromptStatusCompleted = "completed"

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
	Controller  bool     `json:"controller,omitempty"`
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
func (ActorBootstrap) FrameType() string               { return TypeActorBootstrap }
func (ActorBootstrapAck) FrameType() string            { return TypeActorBootstrapAck }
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

func (f AgentStart) MarshalJSON() ([]byte, error) {
	type plain AgentStart
	return marshalFrame(TypeAgentStart, plain(f))
}

func (AgentEnd) MarshalJSON() ([]byte, error) { return marshalFrame(TypeAgentEnd, struct{}{}) }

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

func (f ActorBootstrap) MarshalJSON() ([]byte, error) {
	type plain ActorBootstrap
	return marshalFrame(TypeActorBootstrap, plain(f))
}

func (f ActorBootstrapAck) MarshalJSON() ([]byte, error) {
	type plain ActorBootstrapAck
	return marshalFrame(TypeActorBootstrapAck, plain(f))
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
	case f.Controller && (f.Issue != "" || !f.AllHeads || len(f.MergedHeads) != 0):
		return fmt.Errorf("%w: controller work read requires all heads and no issue or merged heads", ErrMalformedFrame)
	case !f.Controller && !claim.IsIssueKey(f.Issue):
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
		Type string `json:"type"`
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
		return decodeInto[AgentStart](trimmed)
	case TypeAgentEnd:
		return AgentEnd{}, nil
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
	case TypeActorBootstrap:
		return decodeInto[ActorBootstrap](trimmed)
	case TypeActorBootstrapAck:
		return decodeInto[ActorBootstrapAck](trimmed)
	case TypeLauncherHello:
		return decodeInto[LauncherHello](trimmed)
	case TypeLauncherHelloAck:
		return decodeInto[LauncherHelloAck](trimmed)
	case TypeLauncherState:
		return decodeInto[LauncherState](trimmed)
	case TypeLauncherProbe:
		return decodeInto[LauncherProbe](trimmed)
	case TypeLauncherProbeResult:
		return decodeInto[LauncherProbeResult](trimmed)
	case TypeLauncherEndChildren:
		return decodeInto[LauncherEndChildren](trimmed)
	case TypeLauncherChildrenEnded:
		return decodeInto[LauncherChildrenEnded](trimmed)
	case TypeLauncherStart:
		return decodeInto[LauncherStart](trimmed)
	case TypeLauncherStartResult:
		return decodeInto[LauncherStartResult](trimmed)
	case TypeLauncherStop:
		return decodeInto[LauncherStop](trimmed)
	case TypeLauncherStopResult:
		return decodeInto[LauncherStopResult](trimmed)
	case TypeLauncherAdmission:
		return decodeInto[LauncherAdmission](trimmed)
	case TypeLauncherAdmissionResult:
		return decodeInto[LauncherAdmissionResult](trimmed)
	case TypeLauncherFreeze:
		return decodeInto[LauncherFreeze](trimmed)
	case TypeLauncherThaw:
		return decodeInto[LauncherThaw](trimmed)
	case TypeLauncherRestart:
		return decodeInto[LauncherRestart](trimmed)
	case TypeLauncherTransitionResult:
		return decodeInto[LauncherTransitionResult](trimmed)
	case TypeLauncherNonce:
		return decodeInto[LauncherNonce](trimmed)
	case TypeLauncherNonceResult:
		return decodeInto[LauncherNonceResult](trimmed)
	case TypeLauncherRoleKey:
		return decodeInto[LauncherRoleKey](trimmed)
	case TypeLauncherRoleKeyResult:
		return decodeInto[LauncherRoleKeyResult](trimmed)
	case TypeActorStoreCheck:
		return decodeInto[ActorStoreCheck](trimmed)
	case TypeActorRoleRebind:
		return decodeInto[ActorRoleRebind](trimmed)
	case TypeActorDiagnosticResult:
		return decodeInto[ActorDiagnosticResult](trimmed)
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

package event

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/google/uuid"
)

// Input is the body of KindInput. DeliveryID is unique within a session: the log keeps the first
// input of each and answers a repeat with that input's seq.
type Input struct {
	DeliveryID    string `json:"delivery_id"`
	Source        Source `json:"source"`
	Wake          bool   `json:"wake"`
	Items         []Item `json:"items"`
	SourceCall    string `json:"source_call,omitempty"`
	SettledBy     int64  `json:"settled_by,omitempty"`
	ReceivedAfter *int64 `json:"received_after,omitempty"`
}

// Source is where an input came from.
type Source string

const (
	SourceACP              Source = "acp"
	SourceEnvoy            Source = "envoy"
	SourceDispatch         Source = "dispatch"
	SourceChildResult      Source = "child_result"
	SourceChildQuarantined Source = "child_quarantined"
	// SourceParent is the task a parent's driver gives its child.
	SourceParent Source = "parent"
)

// TurnStarted is the body of KindTurnStarted.
type TurnStarted struct {
	Turn      int     `json:"turn"`
	InputSeqs []int64 `json:"input_seqs"`
}

// ModelReply is the body of KindModelReply: one complete reply. Model is the model the driver
// asked for, ServedModel the one the provider says served it. Its raw provider output is the
// event's Raw. ReplayScope binds opaque history to the route that received it.
type ModelReply struct {
	Turn        int    `json:"turn"`
	Step        int    `json:"step"`
	Provider    string `json:"provider"`
	API         string `json:"api"`
	Model       string `json:"model"`
	ServedModel string `json:"served_model"`
	APIVersion  string `json:"api_version"`
	ReplayScope string `json:"replay_scope,omitempty"`
	ReplayHead  string `json:"replay_head,omitempty"`
	Items       []Item `json:"items"`
	Usage       Usage  `json:"usage"`
	Finish      string `json:"finish"`
	Fault       *Fault `json:"fault,omitempty"`
	RequestSeq  int64  `json:"request_seq"`
	AttemptID   string `json:"attempt_id,omitempty"`
}

// Usage is what a model call consumed, with agentloop.Usage's fields.
type Usage struct {
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheWrite int     `json:"cache_write"`
	CacheRead  int     `json:"cache_read"`
	Reasoning  int     `json:"reasoning"`
	CostUSD    float64 `json:"cost_usd"`
	Metered    bool    `json:"metered"`
	Estimated  bool    `json:"estimated,omitempty"`
}

// ModelCharge records priced usage from one model attempt without storing its rejected reply.
type ModelCharge struct {
	Turn      int    `json:"turn"`
	Step      int    `json:"step"`
	AttemptID string `json:"attempt_id"`
	Usage     Usage  `json:"usage"`
}

// Fault is a provider's failure of a model call.
type Fault struct {
	Detail         string         `json:"detail"`
	Status         int            `json:"status"`
	RetryAfterMS   int64          `json:"retry_after_ms"`
	HistoryRefusal HistoryRefusal `json:"history_refusal,omitempty"`
}

// HistoryRefusal records what the provider rejected, so another driver does not repeat it.
type HistoryRefusal string

const (
	HistoryRefusedOpaque HistoryRefusal = "opaque"
	HistoryRefusedPlain  HistoryRefusal = "plain"
)

// ToolPlanned is the body of KindToolPlanned: the call as the model wrote it, recorded before it
// runs. EndsTurn marks a call whose result ends the turn once every result of its step is in.
type ToolPlanned struct {
	Turn       int             `json:"turn"`
	CallID     string          `json:"call_id"`
	Name       string          `json:"name"`
	Args       json.RawMessage `json:"args"`
	Placement  Placement       `json:"placement"`
	DeadlineMS int64           `json:"deadline_ms"`
	EndsTurn   bool            `json:"ends_turn,omitempty"`
}

// Placement is where a tool runs.
type Placement string

const (
	PlacementExecutor Placement = "executor"
	PlacementDriver   Placement = "driver"
)

// ToolStarted records a start before the tool runs. Executor authors must name their live
// registration and the claimed workspace; a driver starting a compiled tool only names the call.
type ToolStarted struct {
	CallID              string     `json:"call_id"`
	ExecutorID          string     `json:"executor_id"`
	AttemptID           *uuid.UUID `json:"attempt_id,omitempty"`
	PID                 int        `json:"pid"`
	PGID                int        `json:"pgid"`
	WorkspaceDir        string     `json:"workspace_dir,omitempty"`
	ExecutorIncarnation string     `json:"executor_incarnation,omitempty"`
	CgroupID            uint64     `json:"cgroup_id,omitempty"`
	Generation          int64      `json:"generation"`
	Namespace           bool       `json:"namespace,omitempty"`
}

// ToolResult is the body of KindToolResult. OutputRef names the output chunks [From, To) that
// hold the call's exact output, or as much of it as the log keeps.
type ToolResult struct {
	CallID    string         `json:"call_id"`
	Status    ResultStatus   `json:"status"`
	Result    CallToolResult `json:"result"`
	OutputRef *OutputRef     `json:"output_ref,omitempty"`
	ExitCode  *int           `json:"exit_code,omitempty"`
	RunNS     int64          `json:"run_ns,omitempty"`
	Refused   bool           `json:"refused,omitempty"`
}

// ResultStatus is how a call ended. StatusNotStarted is the executor's, for a tool that never ran:
// its executor ended, or a kill came, before the tool was released. StatusMayHaveRun is the
// driver's, for a call no executor record accounts for.
type ResultStatus string

const (
	StatusOK         ResultStatus = "ok"
	StatusError      ResultStatus = "error"
	StatusCancelled  ResultStatus = "cancelled"
	StatusTimeout    ResultStatus = "timeout"
	StatusNotStarted ResultStatus = "not_started"
	StatusMayHaveRun ResultStatus = "may_have_run"
)

// OutputRef is a range of output chunk numbers, From included and To excluded. Omitted counts the
// bytes of the call's output after chunk To-1 that the log does not hold: the executor keeps at
// most its cap of one call's output as chunks, and the result's text shows the model the output's
// end and says how much the log left out.
type OutputRef struct {
	From    int   `json:"from"`
	To      int   `json:"to"`
	Omitted int64 `json:"omitted,omitempty"`
}

// OutputChunk is the body of KindOutputChunk: chunk N (from 0) of a call's output, whose exact
// bytes are the event's Raw.
type OutputChunk struct {
	CallID string `json:"call_id"`
	N      int    `json:"n"`
}

// CancelRequested is the body of KindCancelRequested. It names no turn: the driver applies it to
// the turn running when it reads it. Like an input, it is kept once per delivery id.
type CancelRequested struct {
	DeliveryID string `json:"delivery_id"`
}

// CompactionFailed is the body of KindCompactionFailed, written once when no method of Order
// produced a checkpoint: each method's attempt, what they spent together, and why it ended.
// Every compact_requested ends in a checkpoint or one of these.
type CompactionFailed struct {
	Order             []Method  `json:"order"`
	Attempts          []Attempt `json:"attempts"`
	Usage             Usage     `json:"usage"`
	Reason            string    `json:"reason"`
	HistoryRefusalSeq int64     `json:"history_refusal_seq,omitempty"`
	RequestSeq        int64     `json:"request_seq,omitempty"`
}

// ReasonNothingToCompact is a compaction_failed's reason when the core finds no exchange boundary
// after the newest checkpoint.
const ReasonNothingToCompact = "nothing_to_compact"

const ReasonStopping = "stopping"

// ReasonInterrupted retires a compaction a takeover ended. The new worker writes it with no
// request, because nobody waits for its answer.
const ReasonInterrupted = "interrupted"

// HistoryRecoveryNotice accompanies a checkpoint that replaces a refused window.
const HistoryRecoveryNotice = "The provider refused the previous context window. The harness compacted it before this request. Earlier history may be summarized or shortened; the original remains in the session log."

// Attempt is one compaction method that fell through, why, and what it spent.
type Attempt struct {
	Method Method `json:"method"`
	Reason string `json:"reason"`
	Usage  Usage  `json:"usage"`
}

// CompactRequested is the body of KindCompactRequested: a client asks for a compaction by Method,
// empty for the agent definition's order. Like an input, it is kept once per delivery id.
type CompactRequested struct {
	DeliveryID string `json:"delivery_id"`
	Method     Method `json:"method"`
}

type Incarnation struct {
	ExecutorID  string    `json:"executor_id"`
	Incarnation uuid.UUID `json:"incarnation"`
}

type LaunchReserved struct {
	AttemptID uuid.UUID `json:"attempt_id"`
	Incarnation
	Generation int64  `json:"generation"`
	LaunchKind string `json:"launch_kind"`
	CallID     string `json:"call_id,omitempty"`
	CgroupID   uint64 `json:"cgroup_id,omitempty"`
}

type StopRequested struct {
	DeliveryID       string      `json:"delivery_id"`
	Reason           string      `json:"reason"`
	ReleaseWorkspace bool        `json:"release_workspace,omitempty"`
	Origins          []uuid.UUID `json:"origins,omitempty"`
	MigratedCut      int64       `json:"migrated_cut,omitempty"`
}

type ChildAsked struct {
	Child           uuid.UUID `json:"child"`
	ChildRequestSeq int64     `json:"child_request_seq"`
}

type StopChildren struct {
	RequestSeq int64        `json:"request_seq"`
	Children   []ChildAsked `json:"children"`
}

type StopComplete struct {
	RequestSeq       int64   `json:"request_seq"`
	DeliveryID       string  `json:"delivery_id"`
	SettledInputSeqs []int64 `json:"settled_input_seqs"`
	Migrated         bool    `json:"migrated,omitempty"`
}

type ChildStopped struct {
	Child            uuid.UUID `json:"child"`
	ChildRequestSeq  int64     `json:"child_request_seq"`
	ChildCompleteSeq int64     `json:"child_complete_seq"`
}

type HoldSet struct {
	Origins []uuid.UUID `json:"origins"`
}

type HoldReleased struct {
	Origin uuid.UUID `json:"origin"`
}

type ProcessesEnded struct {
	Incarnation
	Generation int64  `json:"generation"`
	Cutoff     int64  `json:"cutoff"`
	Scope      string `json:"scope,omitempty"`
	CgroupID   uint64 `json:"cgroup_id,omitempty"`
	RequestSeq int64  `json:"request_seq,omitempty"`
	// DrainID names the challenge a drained observation answers. Evidence taken after a
	// retirement drains the session's fork rights carries it; older evidence has none.
	DrainID *uuid.UUID `json:"drain_id,omitempty"`
}

type ProcessesLost struct {
	Incarnation
	Generation int64  `json:"generation"`
	Reason     string `json:"reason"`
}

type CgroupRetired struct {
	Incarnation
	CgroupID   uint64 `json:"cgroup_id"`
	RequestSeq int64  `json:"request_seq"`
	Cutoff     int64  `json:"cutoff"`
}

// EvidenceSettled is written by the log alone, once every obligation of the session on one
// executor incarnation through CoveredThrough is discharged. It is the one record that ends the
// session's wait on that incarnation; a ticketed processes_ended or a no-fork close never does.
type EvidenceSettled struct {
	Incarnation
	CoveredThrough int64         `json:"covered_through"`
	Basis          EvidenceBasis `json:"basis"`
}

// EvidenceBasis is the widest scope among the evidence an EvidenceSettled rests on.
type EvidenceBasis string

const (
	// BasisGenerations: no covered generation was lost; each ended by its own report or close.
	BasisGenerations EvidenceBasis = "generations"
	// BasisSessionCgroup: a lost generation is covered by the session cgroup's evidence.
	BasisSessionCgroup EvidenceBasis = "session_cgroup"
)

// Valid reports whether b is one of the bases above.
func (b EvidenceBasis) Valid() bool {
	return b == BasisGenerations || b == BasisSessionCgroup
}

type EvidenceAsked struct {
	RequestSeq int64         `json:"request_seq"`
	Unresolved []Incarnation `json:"unresolved"`
}

type CallsFenced struct {
	FenceID int64  `json:"fence_id"`
	Method  string `json:"method"`
	Incarnation
}

// WorkspaceSet is the body of KindWorkspaceSet: the session's workspace from now on, nil for none.
// Like an input, it is kept once per delivery id.
type WorkspaceSet struct {
	DeliveryID string          `json:"delivery_id"`
	Workspace  *WorkspaceRef   `json:"workspace"`
	Reason     WorkspaceReason `json:"reason"`
}

// WorkspaceReason is why a session's workspace changed.
type WorkspaceReason string

const (
	WorkspaceRelease WorkspaceReason = "release"
	WorkspacePause   WorkspaceReason = "pause"
)

// WorkspaceRef names the workspace a session's tools run in: the executor beside it and the
// directory there. A session with no workspace gets only driver-placed tools.
type WorkspaceRef struct {
	ExecutorID string `json:"executor_id"`
	Dir        string `json:"dir"`
}

// CancelApplied is the body of KindCancelApplied: the driver stopped Turn and killed its running
// calls. A missing "code" key reads as CodeCancelled. Go omits the key when Code is empty.
type CancelApplied struct {
	Turn   int      `json:"turn"`
	Killed []string `json:"killed"`
	Code   TurnCode `json:"code,omitempty"`
}

func (c *CancelApplied) UnmarshalJSON(data []byte) error {
	type plain CancelApplied
	read := plain{Code: CodeCancelled}
	if err := json.Unmarshal(data, &read); err != nil {
		return err
	}
	*c = CancelApplied(read)
	return nil
}

// TurnEnded is the body of KindTurnEnded. InputSeqs is every input the turn took: those of its
// turn_started and those that joined it. EndedBy is the call whose result ended the turn, if one
// did.
type TurnEnded struct {
	Turn      int      `json:"turn"`
	Code      TurnCode `json:"code"`
	Model     string   `json:"model"`
	Usage     Usage    `json:"usage"`
	InputSeqs []int64  `json:"input_seqs"`
	EndedBy   string   `json:"ended_by,omitempty"`
}

// TurnCode is how a turn ended.
type TurnCode string

const (
	CodeDone            TurnCode = "done"
	CodeCancelled       TurnCode = "cancelled"
	CodeCostLimit       TurnCode = "cost_limit"
	CodeContextOverflow TurnCode = "context_overflow"
	CodeOutputLimit     TurnCode = "output_limit"
	CodeStepLimit       TurnCode = "step_limit"
	CodeModelRefused    TurnCode = "model_refused"
	CodeProviderError   TurnCode = "provider_error"
	CodeRefusedLoop     TurnCode = "refused_loop"
	CodeHistoryRefused  TurnCode = "history_refused"
)

var turnCodes = []TurnCode{
	CodeDone, CodeCancelled, CodeCostLimit, CodeContextOverflow, CodeModelRefused, CodeProviderError,
	CodeRefusedLoop, CodeOutputLimit, CodeStepLimit, CodeHistoryRefused,
}

// TurnCodes are the codes a turn_ended may carry, in a copy of the caller's own.
func TurnCodes() []TurnCode { return slices.Clone(turnCodes) }

// Valid reports whether a turn_ended may carry c.
func (c TurnCode) Valid() bool { return slices.Contains(turnCodes, c) }

// Checkpoint is the body of KindCheckpoint. CoreState is the core codec's encoding of the core's
// State at CoversToSeq in layout CoreStateVersion (0, the first layout, when the key is absent),
// WindowItems are the items that open the next context window, and
// WindowHead is the system prompt and tools that window's requests start with, fixed for the
// window so a definition or skill file changed mid-window leaves the prompt cache whole. Provider
// names the provider call that wrote a remote compaction, whose item is the event's Raw.
type Checkpoint struct {
	Method            Method           `json:"method"`
	CoversToSeq       int64            `json:"covers_to_seq"`
	CoreStateVersion  int              `json:"core_state_version"`
	CoreState         []byte           `json:"core_state"`
	WindowHead        *WindowHead      `json:"window_head,omitempty"`
	WindowItems       []Item           `json:"window_items"`
	Provider          *ProviderRef     `json:"provider,omitempty"`
	Attempts          []Attempt        `json:"attempts,omitempty"`
	Turn              *CheckpointTurn  `json:"turn,omitempty"`
	Totals            CheckpointTotals `json:"totals"`
	Usage             Usage            `json:"usage"`
	HistoryRefusalSeq int64            `json:"history_refusal_seq,omitempty"`
	RequestSeq        int64            `json:"request_seq,omitempty"`
}

// WindowHead is the head of a context window's requests: its system prompt, its tools, and the
// hex SHA-256 of the JSON of both, which reqctx computes.
type WindowHead struct {
	SystemPrompt    string     `json:"system_prompt"`
	Tools           []ToolSpec `json:"tools"`
	Models          []string   `json:"models,omitempty"`
	Compaction      []Method   `json:"compaction,omitempty"`
	WorkspaceAtOpen bool       `json:"workspace_at_open,omitempty"`
	WorkspaceTools  []string   `json:"workspace_tools,omitempty"`
	Digest          string     `json:"digest"`
}

// ToolSpec is one tool as a model request names it.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

// CheckpointTurn is a checkpoint's turn: its number, the model that served it and what it spent.
type CheckpointTurn struct {
	Turn         int           `json:"turn"`
	Model        string        `json:"model"`
	Usage        Usage         `json:"usage"`
	Refusal      RefusalStreak `json:"refusal,omitzero"`
	FinalMessage []Item        `json:"final_message,omitempty"`
}

type RefusalStreak struct {
	Fingerprint [32]byte `json:"fingerprint"`
	Count       int      `json:"count"`
}

// CheckpointTotals are a session's sums up to a checkpoint: tokens, cost and the files it changed.
type CheckpointTotals struct {
	Tokens       int64    `json:"tokens"`
	CostUSD      float64  `json:"cost_usd"`
	ChangedFiles []string `json:"changed_files"`
}

// ProviderRef is the provider call a remote compaction came from, so its item is replayed only
// to the same API kind and model.
type ProviderRef struct {
	Provider    string   `json:"provider"`
	API         string   `json:"api"`
	ModelID     string   `json:"model_id"`
	ServedModel string   `json:"served_model"`
	APIVersion  string   `json:"api_version"`
	Betas       []string `json:"betas"`
}

// Method is how a checkpoint was written: MethodOpen once at a session's start (covering seq 0),
// else the compaction method that wrote it.
type Method string

const (
	MethodOpen        Method = "open"
	MethodShake       Method = "shake"
	MethodSoft        Method = "soft"
	MethodRemote      Method = "remote"
	MethodSnapcompact Method = "snapcompact"
	MethodHandoff     Method = "handoff"
	MethodNewWindow   Method = "new_window"
)

// DocRevision is the body of KindDocRevision: the whole new text of a session's document.
type DocRevision struct {
	Doc  string `json:"doc"`
	Text string `json:"text"`
}

// DocNotes is the working-memory document.
const DocNotes = "notes"

// Summary reports what a stretch of work cost and changed.
type Summary struct {
	Model        string   `json:"model"`
	Tokens       int64    `json:"tokens"`
	DurationMS   int64    `json:"duration_ms"`
	ChangedFiles []string `json:"changed_files"`
}

func ChildResultDeliveryID(child uuid.UUID, callID string) string {
	return "child-result:" + child.String() + ":" + callID
}

func StopTreeDeliveryID(parent uuid.UUID, parentRequestSeq int64) string {
	return "stop:" + parent.String() + ":" + strconv.FormatInt(parentRequestSeq, 10)
}

func StopReleaseDeliveryID(requestSeq int64) string {
	return "stop-release:" + strconv.FormatInt(requestSeq, 10)
}

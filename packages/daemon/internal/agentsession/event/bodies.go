package event

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Input is the body of KindInput. DeliveryID is unique within a session: the log keeps the first
// input of each and answers a repeat with that input's seq.
type Input struct {
	DeliveryID         string          `json:"delivery_id"`
	Source             Source          `json:"source"`
	Wake               bool            `json:"wake"`
	Items              []Item          `json:"items"`
	Prompt             bool            `json:"prompt,omitempty"`
	OriginalDeliveryID string          `json:"original_delivery_id,omitempty"`
	ChildEnd           *ChildEndRef    `json:"child_end,omitempty"`
	InheritedHooks     json.RawMessage `json:"inherited_hooks,omitempty"`
}

// ChildEndRef identifies the child and the event in its parent's log that started it.
type ChildEndRef struct {
	Child     uuid.UUID `json:"child"`
	ParentSeq int64     `json:"parent_seq"`
}

// Source is where an input came from.
type Source string

const (
	SourceACP              Source = "acp"
	SourceEnvoy            Source = "envoy"
	SourceDispatch         Source = "dispatch"
	SourceChildEnd         Source = "child_end"
	SourceChildQuarantined Source = "child_quarantined"
	// SourceParent is the task a parent's driver gives its child.
	SourceParent Source = "parent"
)

// TurnStarted is the body of KindTurnStarted.
type TurnStarted struct {
	Turn             int     `json:"turn"`
	InputSeqs        []int64 `json:"input_seqs"`
	BudgetBlocked    bool    `json:"budget_blocked,omitempty"`
	TimeLimitSeconds int     `json:"time_limit_seconds,omitempty"`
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
}

// Usage is what a model call consumed, with agentloop.Usage's fields.
type Usage struct {
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheWrite int     `json:"cache_write"`
	CacheRead  int     `json:"cache_read"`
	Reasoning  int     `json:"reasoning"`
	WebSearch  int     `json:"web_search,omitempty"`
	CostUSD    float64 `json:"cost_usd"`
	Metered    bool    `json:"metered"`
	Estimated  bool    `json:"estimated,omitempty"`
}

// Add combines the counts and cost of two model attempts.
func (u Usage) Add(other Usage) Usage {
	return Usage{
		Input: u.Input + other.Input, Output: u.Output + other.Output, CacheWrite: u.CacheWrite + other.CacheWrite,
		CacheRead: u.CacheRead + other.CacheRead, Reasoning: u.Reasoning + other.Reasoning, CostUSD: u.CostUSD + other.CostUSD,
		WebSearch: u.WebSearch + other.WebSearch,
		Metered:   u.Metered || other.Metered, Estimated: u.Estimated || other.Estimated,
	}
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
	CallID              string `json:"call_id"`
	ExecutorID          string `json:"executor_id"`
	PID                 int    `json:"pid,omitempty"`
	PGID                int    `json:"pgid,omitempty"`
	WorkspaceDir        string `json:"workspace_dir,omitempty"`
	ExecutorIncarnation string `json:"executor_incarnation,omitempty"`
	Namespace           bool   `json:"namespace,omitempty"`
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

type OutputPreview struct {
	Head, Tail string
	Omitted    int
}

// HookRan records a hook's outcome before the driver acts on it.
type HookRan struct {
	HookID      string     `json:"hook_id"`
	Source      HookSource `json:"source"`
	Event       string     `json:"event"`
	Matcher     string     `json:"matcher"`
	CallID      string     `json:"call_id,omitempty"`
	Turn        int        `json:"turn"`
	TriggerSeq  int64      `json:"trigger_seq,omitempty"`
	Subject     string     `json:"subject,omitempty"`
	Placement   Placement  `json:"placement"`
	Status      string     `json:"status"`
	Verdict     string     `json:"verdict"`
	Reason      string     `json:"reason,omitempty"`
	Context     string     `json:"context,omitempty"`
	ExitCode    int        `json:"exit_code"`
	DurationMS  int64      `json:"duration_ms"`
	Stdout      string     `json:"stdout"`
	StderrTail  string     `json:"stderr_tail"`
	InputSHA256 string     `json:"input_sha256"`
	Ignored     []string   `json:"ignored,omitempty"`
}

type HookSource struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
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
// A manual request's result names its sequence, not merely its position in the log.
type CompactionFailed struct {
	Order    []Method  `json:"order"`
	Attempts []Attempt `json:"attempts"`
	Usage    Usage     `json:"usage"`
	Reason   string    `json:"reason"`
	// RequestSeq is zero for an automatic or legacy result.
	RequestSeq int64 `json:"request_seq,omitempty"`
	// HistoryRefusalSeq identifies the refused model reply this failed repair was for. The turn the
	// failure stops ends history_refused, not context_overflow.
	HistoryRefusalSeq int64 `json:"history_refusal_seq,omitempty"`
}

// ReasonCompactionNotStarted marks a queued manual request cancelled before the core ran it.
const ReasonCompactionNotStarted = "the compaction was cancelled before it started"

// ReasonNothingToCompact is a compaction_failed's reason when the core finds no exchange boundary
// after the newest checkpoint.
const ReasonNothingToCompact = "nothing_to_compact"

// HistoryRecoveryNotice accompanies a checkpoint that replaces a refused window.
const HistoryRecoveryNotice = "The provider refused the previous context window. The harness compacted it before this request. Earlier history may be summarized or shortened; the original remains in the session log."

// Attempt records a compaction method's outcome and model spend.
type Attempt struct {
	Method      Method `json:"method"`
	Outcome     string `json:"outcome,omitempty"`
	Detail      string `json:"detail,omitempty"`
	TokensAfter int    `json:"tokens_after,omitempty"`
	Usage       *Usage `json:"usage,omitempty"`
}

// CompactRequested is the body of KindCompactRequested: a client asks for a compaction by Method,
// empty for the agent definition's order. Like an input, it is kept once per delivery id.
type CompactRequested struct {
	DeliveryID string `json:"delivery_id"`
	Method     Method `json:"method"`
}

// CloseRequested is the body of KindCloseRequested: a client, or a closing parent's driver, asks
// the session to end. Like an input, it is kept once per delivery id.
type CloseRequested struct {
	DeliveryID string `json:"delivery_id"`
	Reason     string `json:"reason"`
}

// RewindRequested names a point and the head the requester saw. The head makes retries idempotent.
type RewindRequested struct {
	ToSeq   int64 `json:"to_seq"`
	HeadSeq int64 `json:"head_seq"`
}

// WorkspaceSet is the body of KindWorkspaceSet: the session's workspace from now on, nil for none.
// A client's request is kept once per delivery id. The fork's driver records its own worktree under the lease.
type WorkspaceSet struct {
	DeliveryID string          `json:"delivery_id"`
	Workspace  *WorkspaceRef   `json:"workspace"`
	Reason     WorkspaceReason `json:"reason"`
	Detail     string          `json:"detail,omitempty"`
}

// WorkspaceReason is why a session's workspace changed.
type WorkspaceReason string

const (
	WorkspaceRelease            WorkspaceReason = "release"
	WorkspacePause              WorkspaceReason = "pause"
	WorkspaceForkWorktree       WorkspaceReason = "fork_worktree"
	WorkspaceForkWorktreeFailed WorkspaceReason = "fork_worktree_failed"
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
	Limit  string   `json:"limit,omitempty"`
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
	Limit     string   `json:"limit,omitempty"`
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
	// CodeClosed ends a session that a close request ended: session_ended's code, never a turn's.
	CodeClosed TurnCode = "closed"
)

var turnCodes = []TurnCode{
	CodeDone, CodeCancelled, CodeCostLimit, CodeContextOverflow, CodeModelRefused, CodeProviderError,
	CodeRefusedLoop, CodeOutputLimit, CodeStepLimit, CodeHistoryRefused,
}

// TurnCodes are the codes a turn_ended may carry, in a copy of the caller's own.
func TurnCodes() []TurnCode { return slices.Clone(turnCodes) }

// Valid reports whether a turn_ended may carry c: closed, a session's code, and an empty code may
// not.
func (c TurnCode) Valid() bool { return slices.Contains(turnCodes, c) }

// Checkpoint is the body of KindCheckpoint. CoreState is the core codec's encoding of the core's
// State at CoversToSeq in layout CoreStateVersion (0, the first layout, when the key is absent),
// WindowItems are the items that open the next context window, and
// WindowHead is the system prompt and tools that window's requests start with, fixed for the
// window so a definition or skill file changed mid-window leaves the prompt cache whole. Provider
// names the provider call that wrote a remote compaction, whose item is the event's Raw.
type Checkpoint struct {
	Method           Method            `json:"method"`
	CoversToSeq      int64             `json:"covers_to_seq"`
	CoreStateVersion int               `json:"core_state_version"`
	CoreState        []byte            `json:"core_state"`
	WindowHead       *WindowHead       `json:"window_head,omitempty"`
	Definition       *WindowDefinition `json:"definition,omitempty"`
	InheritedHooks   json.RawMessage   `json:"inherited_hooks,omitempty"`
	WindowItems      []Item            `json:"window_items"`
	Provider         *ProviderRef      `json:"provider,omitempty"`
	Fork             *ForkRef          `json:"fork,omitempty"`
	Rewind           *RewindRef        `json:"rewind,omitempty"`
	AfterItems       []Item            `json:"after_items,omitempty"`
	OpensWith        Method            `json:"opens_with,omitempty"`
	Frames           int               `json:"frames,omitempty"`
	FrameSources     []FrameSource     `json:"frame_sources,omitempty"`
	TokensBefore     int               `json:"tokens_before,omitempty"`
	TokensAfter      int               `json:"tokens_after,omitempty"`
	Attempts         []Attempt         `json:"attempts,omitempty"`
	Turn             *CheckpointTurn   `json:"turn,omitempty"`
	Totals           CheckpointTotals  `json:"totals"`
	Usage            *Usage            `json:"usage,omitempty"`
	// RequestSeq is zero for an automatic or legacy checkpoint.
	RequestSeq int64 `json:"request_seq,omitempty"`
	// HistoryRefusalSeq identifies the refused model reply that prompted this checkpoint.
	HistoryRefusalSeq int64 `json:"history_refusal_seq,omitempty"`
	// OverflowRetry identifies the step the automatic checkpoint was written to retry.
	OverflowRetry *CompactionRetry `json:"overflow_retry,omitempty"`
	// ChildEnd retains a completed child's notice until it can be published to its parent.
	ChildEnd *SessionEnded `json:"child_end,omitempty"`
}

type CompactionRetry struct {
	Turn int64 `json:"turn"`
	Step int64 `json:"step"`
}

// WindowDefinition identifies the stored bytes that authorize a deployment window.
type WindowDefinition struct {
	Origin string `json:"origin"`
	Digest string `json:"digest"`
}

// RemoteItem reports whether the checkpoint opens with a remote compaction item in the event's Raw.
func (c Checkpoint) RemoteItem() bool { return c.Method == MethodRemote || c.OpensWith == MethodRemote }

// FrameSource describes the retained range of an opening's copied frame references.
type FrameSource struct {
	Session  uuid.UUID `json:"session"`
	Seq      int64     `json:"seq"`
	CoversTo int64     `json:"covers_to"`
	Frames   int       `json:"frames"`
}

// ForkRef names the event a fork continues from.
type ForkRef struct {
	Session      uuid.UUID         `json:"session"`
	Seq          int64             `json:"seq"`
	WorktreeBase *WorkspaceBinding `json:"worktree_base,omitempty"`
}

// WorkspaceBinding names the source attachment admitted for an explore worktree.
// Revision is the source's last workspace_set event, or zero for its initial attachment.
type WorkspaceBinding struct {
	Workspace WorkspaceRef `json:"workspace"`
	Revision  int64        `json:"revision"`
}

// RewindRef records the cut, the children to close and the wake inputs it replaces.
type RewindRef struct {
	ToSeq          int64       `json:"to_seq"`
	RequestSeq     int64       `json:"request_seq"`
	ClosedChildren []uuid.UUID `json:"closed_children"`
	ClearedInputs  []int64     `json:"cleared_inputs"`
	Reappended     []int64     `json:"reappended,omitempty"`
}

// WindowHead is the head of a context window's requests: its system prompt, its tools, and the
// hex SHA-256 of the JSON of both, which reqctx computes.
type WindowHead struct {
	SystemPrompt string     `json:"system_prompt"`
	Tools        []ToolSpec `json:"tools"`
	// Models are resolved selectors for this window, not role aliases. Compaction is the
	// same definition's next-window policy. Tools holds authority before workspace checks.
	Models          []string          `json:"models,omitempty"`
	Compaction      []Method          `json:"compaction,omitempty"`
	WorkspaceAtOpen bool              `json:"workspace_at_open,omitempty"`
	WorkspaceTools  []string          `json:"workspace_tools,omitempty"`
	Digest          string            `json:"digest"`
	MCPServers      []MCPServerStatus `json:"mcp_servers,omitempty"`
}

// ToolSpec is one tool as a model request names it.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	MCP         *MCPTool        `json:"mcp,omitempty"`
}

// MCPTool retains the server's original names without putting its credentials in a checkpoint.
type MCPTool struct {
	Server    string    `json:"server"`
	Tool      string    `json:"tool"`
	Placement Placement `json:"placement"`
	Source    string    `json:"source"`
}

type MCPServerStatus struct {
	Server    string    `json:"server"`
	Placement Placement `json:"placement"`
	Protocol  string    `json:"protocol,omitempty"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	Omitted   []string  `json:"omitted,omitempty"`
}

// CheckpointTurn is a checkpoint's turn: its number, the model that served it and what it spent.
type CheckpointTurn struct {
	Turn     int           `json:"turn"`
	Model    string        `json:"model"`
	Provider string        `json:"provider,omitempty"`
	API      string        `json:"api,omitempty"`
	ModelID  string        `json:"model_id,omitempty"`
	Usage    Usage         `json:"usage"`
	Refusal  RefusalStreak `json:"refusal,omitzero"`
	Deadline time.Time     `json:"deadline,omitzero"`
	Limit    string        `json:"limit,omitempty"`
	// FinalMessage is the last assistant message a child answered with during the turn.
	FinalMessage  []Item `json:"final_message,omitempty"`
	BudgetBlocked bool   `json:"budget_blocked,omitempty"`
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
// to the same provider, API kind, requested model and, when recorded, route scope.
type ProviderRef struct {
	Provider    string   `json:"provider"`
	API         string   `json:"api"`
	ModelID     string   `json:"model_id"`
	ServedModel string   `json:"served_model"`
	APIVersion  string   `json:"api_version"`
	Betas       []string `json:"betas"`
	ReplayScope string   `json:"replay_scope,omitempty"`
}

// Method identifies how a checkpoint's window opened. MethodOpen also records the first usable
// definition after setup recovers, without advancing coverage.
type Method string

const (
	MethodOpen        Method = "open"
	MethodShake       Method = "shake"
	MethodSoft        Method = "soft"
	MethodRemote      Method = "remote"
	MethodSnapcompact Method = "snapcompact"
	MethodHandoff     Method = "handoff"
	MethodNewWindow   Method = "new_window"
	MethodFork        Method = "fork"
	MethodRewind      Method = "rewind"
)

// DocRevision is the body of KindDocRevision: the whole new text of a session's document.
type DocRevision struct {
	Doc  string `json:"doc"`
	Text string `json:"text"`
}

// DocNotes is the working-memory document.
const DocNotes = "notes"

// SessionEnded is the body of KindSessionEnded.
type SessionEnded struct {
	Code           TurnCode `json:"code"`
	FinalMessage   []Item   `json:"final_message"`
	Summary        Summary  `json:"summary"`
	RefusedRewinds []int64  `json:"refused_rewinds,omitempty"`
}

// Summary is a session's end as recorded facts.
type Summary struct {
	Model        string   `json:"model"`
	Tokens       int64    `json:"tokens"`
	DurationMS   int64    `json:"duration_ms"`
	ChangedFiles []string `json:"changed_files"`
}

// ChildEndPublished is the body of KindChildEndPublished, in a child's log: its end reached the
// parent's log as the input DeliveryID.
type ChildEndPublished struct {
	Parent     uuid.UUID `json:"parent"`
	DeliveryID string    `json:"delivery_id"`
}

const ChildEndDeliveryPrefix = "child-end:"

// ChildEndDeliveryID is the delivery id of the input that carries child's end to its parent.
func ChildEndDeliveryID(child uuid.UUID) string { return ChildEndDeliveryPrefix + child.String() }

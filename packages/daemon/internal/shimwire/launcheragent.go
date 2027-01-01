package shimwire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	TypeLauncherStartTask       = "launcher_start_task"
	TypeLauncherStartTaskAnswer = "launcher_start_task_answer"
	TypeLauncherTurnEnded       = "launcher_turn_ended"
	TypeLauncherTurnEndedAnswer = "launcher_turn_ended_answer"

	TypeLauncherSavedReport       = "launcher_saved_report"
	TypeLauncherSavedReportAnswer = "launcher_saved_report_answer"

	TypeLauncherMayGoOn       = "launcher_may_go_on"
	TypeLauncherMayGoOnAnswer = "launcher_may_go_on_answer"

	TypeLauncherCancelTurn       = "launcher_cancel_turn"
	TypeLauncherCancelTurnAnswer = "launcher_cancel_turn_answer"
	TypeLauncherCompact          = "launcher_compact"
	TypeLauncherCompactAnswer    = "launcher_compact_answer"
)

// The programs of a run that the launcher speaks to itself: Claude Code and Codex, each behind its
// adapter. LauncherHello.AgentPrograms names them, and LauncherAgentOrder.Program carries one.
const (
	AgentProgramClaudeCode = "claude-code"
	AgentProgramCodex      = "codex"
)

// The orders that LauncherHello.Orders names: LauncherCancelTurn, LauncherCompact, and a
// LauncherCancelTurn that has a Call.
const (
	LauncherOrderCancelTurn = "cancel-turn"
	LauncherOrderCompact    = "compact"
	LauncherOrderCancelCall = "cancel-call"
)

// LauncherExitConversationUnknown is the code of a run whose program did not know the conversation of
// its order. The launcher then ends the program, and opens no other conversation in its place.
const LauncherExitConversationUnknown = -4

// LauncherAgentOrder orders one run of an agent whose program the launcher speaks to itself. The
// command that starts the program is the start's argv.
//
// Conversation is what the launcher last told the daemon in LauncherAgent. Only the program knows what
// it means. Empty orders a new conversation, whatever the launcher has on its disk.
//
// Executable is the program behind an adapter. ProviderEnvDir is the directory of the pod's provider
// keys, one file for each variable, which the launcher puts into the program's environment; it is
// empty in a pod that mounts none. NewTries is how many times in a row the launcher tries again
// after a model error.
//
// Beside are the commands of programs that run beside the agent and join it as ACP clients (package
// legionacp). They run outside the role's namespaces, start again when they end, and end with the run.
//
// CallLimits says when a call of the agent is overdue. The launcher then names it in LauncherAgent.
type LauncherAgentOrder struct {
	Program        string               `json:"program"`
	Issue          string               `json:"issue,omitempty"`
	Role           string               `json:"role"`
	RoleType       string               `json:"roleType"`
	Directory      string               `json:"directory"`
	Conversation   string               `json:"conversation,omitempty"`
	Executable     string               `json:"executable,omitempty"`
	Model          string               `json:"model,omitempty"`
	RoleTextFile   string               `json:"roleTextFile,omitempty"`
	PluginDirs     []string             `json:"pluginDirs,omitempty"`
	ToolServers    []LauncherToolServer `json:"toolServers,omitempty"`
	SkillInstaller string               `json:"skillInstaller,omitempty"`
	ProviderEnvDir string               `json:"providerEnvDir,omitempty"`
	NewTries       int                  `json:"newTries,omitempty"`
	Beside         [][]string           `json:"beside,omitempty"`
	CallLimits     LauncherCallLimits   `json:"callLimits,omitzero"`
}

// LauncherCallLimits is how long a tool call, a tool call that waits for a subagent or a job, and a call
// of the model may take. A call without a limit is never overdue.
type LauncherCallLimits struct {
	ToolSeconds  int `json:"toolSeconds,omitempty"`
	WaitSeconds  int `json:"waitSeconds,omitempty"`
	ModelSeconds int `json:"modelSeconds,omitempty"`
}

type LauncherToolServer struct {
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// LauncherAgent is the open conversation of a run. Turn is the open turn, and is empty when none runs.
//
// WantsTask says that the agent's last question for a task that went to the daemon got no may-start. The
// daemon then tells it again when a task waits, also a task whose text it read before. A launcher from
// before this field leaves it out, and that says the same as false: no question is open.
//
// Overdue is the call of the open turn that has lasted longer than its limit. It is empty again when
// the call ends.
type LauncherAgent struct {
	Session      string               `json:"session"`
	Conversation string               `json:"conversation"`
	Turn         string               `json:"turn,omitempty"`
	WantsTask    bool                 `json:"wantsTask,omitempty"`
	Overdue      *LauncherOverdueCall `json:"overdue,omitempty"`

	Unsaved *LauncherUnsaved `json:"unsaved,omitempty"`
}

// LauncherModelCall is the ID and the name of a LauncherOverdueCall that is a call of the model.
const LauncherModelCall = "model"

type LauncherOverdueCall struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Title        string    `json:"title,omitempty"`
	Since        time.Time `json:"since"`
	LimitSeconds int       `json:"limitSeconds"`
}

type LauncherUnsaved struct {
	Since time.Time `json:"since"`
	Error string    `json:"error"`
}

type LauncherTaskLaunch struct {
	claim.TaskLaunch
	BindingID string `json:"bindingId"`
}

// LauncherStartTask asks whether the agent of Session may start its task.
type LauncherStartTask struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Session    string `json:"session"`
}

type StartTaskState string

const (
	StartTaskMayStart StartTaskState = "may-start"
	StartTaskWait     StartTaskState = "wait"
	StartTaskNone     StartTaskState = "none"
)

type LauncherStartTaskAnswer struct {
	ID     string              `json:"id"`
	State  StartTaskState      `json:"state"`
	Launch *LauncherTaskLaunch `json:"launch,omitempty"`
	Reason string              `json:"reason,omitempty"`
}

// LauncherTurnEnded tells the end of a turn. Generation and Session are the ones in which the turn ran.
// The launcher sends it again until a LauncherTurnEndedAnswer without an Error comes.
type LauncherTurnEnded struct {
	ID         string          `json:"id"`
	Generation uint64          `json:"generation"`
	Session    string          `json:"session"`
	End        LauncherTurnEnd `json:"end"`
}

// LauncherTurnEnd is a saved end. Number counts the ends of the session from 1. Launch is the one that
// the agent had, and Saved has the keys of the reports and waits that it saved in the turn. NextTry is
// when the launcher tries again by itself, which it does only after a failed turn that saved nothing.
// LastTry says that a failed turn that saved nothing used up the launcher's new tries after a model
// error: the launcher does not try again by itself.
type LauncherTurnEnd struct {
	Turn    string                 `json:"turn"`
	Number  uint64                 `json:"number"`
	Reason  launcherwire.EndReason `json:"reason"`
	At      time.Time              `json:"at"`
	Launch  *LauncherTaskLaunch    `json:"launch,omitempty"`
	Saved   []string               `json:"saved,omitempty"`
	Model   string                 `json:"model,omitempty"`
	CostUSD float64                `json:"costUsd,omitempty"`
	Error   *LauncherTurnError     `json:"error,omitempty"`
	NextTry time.Time              `json:"nextTry,omitzero"`
	LastTry bool                   `json:"lastTry,omitempty"`
}

// LauncherTurnError is why a turn failed. Code is empty when the agent program names none.
type LauncherTurnError struct {
	Code      string    `json:"code"`
	Message   string    `json:"message"`
	Retryable *bool     `json:"retryable,omitempty"`
	RetryAt   time.Time `json:"retryAt,omitzero"`
}

// LauncherTurnEndedAnswer comes when the daemon has saved the end and what follows from it, or with an
// Error when it has saved nothing.
type LauncherTurnEndedAnswer struct {
	ID    string `json:"id"`
	Error string `json:"error,omitempty"`
}

// LauncherSavedReport gives the daemon a report that an agent saved and that has no final answer yet.
// Request is the saved file, a launcherwire.SavedReport, and a Writer writes its characters as they
// are: an escape could make the largest file longer than MaxFrameBytes. For a file that cannot be read,
// Request is an UnreadableReport, and for a refusal that the agent's own command got it is a
// RefusedReport. The launcher sends it again until a LauncherSavedReportAnswer without an Error comes.
type LauncherSavedReport struct {
	ID         string          `json:"id"`
	Generation uint64          `json:"generation"`
	Request    json.RawMessage `json:"request"`
}

// UnreadableReport stands in the place of a saved report whose file cannot be read. File is its path,
// and Error says why.
type UnreadableReport struct {
	File  string `json:"file"`
	Error string `json:"error"`
}

const unreadableKind = "unreadable"

func (u UnreadableReport) MarshalJSON() ([]byte, error) {
	type plain UnreadableReport
	return json.Marshal(struct {
		Kind string `json:"kind"`
		plain
	}{unreadableKind, plain(u)})
}

// ReadUnreadableReport returns false for a request that is a saved file.
func ReadUnreadableReport(request json.RawMessage) (UnreadableReport, bool) {
	var read struct {
		Kind string
		UnreadableReport
	}
	err := json.Unmarshal(request, &read)
	return read.UnreadableReport, err == nil && read.Kind == unreadableKind
}

// RefusedReport stands in the place of a saved report that was refused to the agent's own command. The
// daemon tells the architect and sends nothing to Dispatch, where the answer can be another one by now.
// Report has an empty body.
type RefusedReport struct {
	Report launcherwire.SavedReport `json:"report"`
	Status int                      `json:"status"`
	Answer string                   `json:"answer"`
}

const refusedKind = "refused"

func (r RefusedReport) MarshalJSON() ([]byte, error) {
	type plain RefusedReport
	return json.Marshal(struct {
		Kind string `json:"kind"`
		plain
	}{refusedKind, plain(r)})
}

// ReadRefusedReport returns false for a request that is a saved file.
func ReadRefusedReport(request json.RawMessage) (RefusedReport, bool) {
	var read struct {
		Kind string
		RefusedReport
	}
	err := json.Unmarshal(request, &read)
	return read.RefusedReport, err == nil && read.Kind == refusedKind
}

// LostToACorrection reports whether Dispatch refused a saved report because another report of its
// launch, with other facts, holds that launch's submission. The other report may count, or it may
// have come after its launch was over and count for nothing; only its own answer tells which.
func LostToACorrection(status int, body string) bool {
	var said struct{ Code, Error string }
	return status == http.StatusConflict && json.Unmarshal([]byte(body), &said) == nil &&
		said.Code == "RUN_REPORT_CONFLICT" && said.Error == "this submission already holds different report facts"
}

// LauncherSavedReportAnswer is the final answer to a saved report: the status and the body that
// Dispatch gave, or the daemon's own refusal in the same form. Without a final answer it comes with an
// Error, which says why.
type LauncherSavedReportAnswer struct {
	ID     string `json:"id"`
	Status int    `json:"status,omitempty"`
	Body   string `json:"body,omitempty"`
	Error  string `json:"error,omitempty"`
}

// LauncherMayGoOn asks whether the agent may go on after Order cancelled Turn for its overdue Call. The
// launcher starts no new turn for the cancelled one before the answer.
type LauncherMayGoOn struct {
	ID         string              `json:"id"`
	Generation uint64              `json:"generation"`
	Session    string              `json:"session"`
	Turn       string              `json:"turn"`
	Order      string              `json:"order"`
	Call       LauncherOverdueCall `json:"call"`
}

// LauncherMayGoOnAnswer has one of its three fields. Refusal says why the agent may not go on. After an
// Error the launcher asks again.
type LauncherMayGoOnAnswer struct {
	ID      string `json:"id"`
	GoOn    bool   `json:"goOn,omitempty"`
	Refusal string `json:"refusal,omitempty"`
	Error   string `json:"error,omitempty"`
}

// LauncherCancelTurn orders the end of Turn, the open turn that the controller saw, and of no other.
// The end of the turn comes as a LauncherTurnEnded with the reason stopped.
//
// With a Call it orders the end of Turn only while this call of it is overdue. The turn then ends as
// interrupted, and the launcher asks with a LauncherMayGoOn whether the agent goes on.
type LauncherCancelTurn struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Session    string `json:"session"`
	Turn       string `json:"turn"`
	Call       string `json:"call,omitempty"`
}

// LauncherCancelTurnAnswer has either Cancelled or an Error. Cancelled is false when the turn, or the
// call of the order, had ended already.
type LauncherCancelTurnAnswer struct {
	ID        string              `json:"id"`
	Cancelled *bool               `json:"cancelled,omitempty"`
	Error     *LauncherOrderError `json:"error,omitempty"`
}

// LauncherCompact orders a compaction of the conversation of Session. Instructions say what the summary
// must keep.
type LauncherCompact struct {
	ID           string `json:"id"`
	Generation   uint64 `json:"generation"`
	Session      string `json:"session"`
	Instructions string `json:"instructions"`
}

// LauncherCompactAnswer has either Compacted or an Error. When Compacted is false, Reason says why.
type LauncherCompactAnswer struct {
	ID        string              `json:"id"`
	Compacted *bool               `json:"compacted,omitempty"`
	Reason    string              `json:"reason,omitempty"`
	Error     *LauncherOrderError `json:"error,omitempty"`
}

type LauncherOrderError struct {
	Code    LauncherOrderErrorCode `json:"code"`
	Message string                 `json:"message"`
}

func (e *LauncherOrderError) Error() string { return e.Message }

type LauncherOrderErrorCode string

// OrderStale says that the generation or the session of the order is not the present one, and that
// nothing changed. OrderBusy says that a turn runs, and a compaction needs an agent that is idle.
// OrderNotKnown says that the program did not confirm a cancel in time, so the turn may still run.
const (
	OrderStale    LauncherOrderErrorCode = "stale"
	OrderBusy     LauncherOrderErrorCode = "busy"
	OrderNotKnown LauncherOrderErrorCode = "not-known"
)

func (LauncherMayGoOn) FrameType() string       { return TypeLauncherMayGoOn }
func (LauncherMayGoOnAnswer) FrameType() string { return TypeLauncherMayGoOnAnswer }

func (f LauncherMayGoOn) MarshalJSON() ([]byte, error) {
	type plain LauncherMayGoOn
	return marshalFrame(TypeLauncherMayGoOn, plain(f))
}

func (f LauncherMayGoOnAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherMayGoOnAnswer
	return marshalFrame(TypeLauncherMayGoOnAnswer, plain(f))
}

func (LauncherCancelTurn) FrameType() string       { return TypeLauncherCancelTurn }
func (LauncherCancelTurnAnswer) FrameType() string { return TypeLauncherCancelTurnAnswer }
func (LauncherCompact) FrameType() string          { return TypeLauncherCompact }
func (LauncherCompactAnswer) FrameType() string    { return TypeLauncherCompactAnswer }

func (f LauncherCancelTurn) MarshalJSON() ([]byte, error) {
	type plain LauncherCancelTurn
	return marshalFrame(TypeLauncherCancelTurn, plain(f))
}

func (f LauncherCancelTurnAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherCancelTurnAnswer
	return marshalFrame(TypeLauncherCancelTurnAnswer, plain(f))
}

func (f LauncherCompact) MarshalJSON() ([]byte, error) {
	type plain LauncherCompact
	return marshalFrame(TypeLauncherCompact, plain(f))
}

func (f LauncherCompactAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherCompactAnswer
	return marshalFrame(TypeLauncherCompactAnswer, plain(f))
}

func (LauncherSavedReport) FrameType() string       { return TypeLauncherSavedReport }
func (LauncherSavedReportAnswer) FrameType() string { return TypeLauncherSavedReportAnswer }

func (f LauncherSavedReport) MarshalJSON() ([]byte, error) {
	return f.line()
}

func (f LauncherSavedReport) line() ([]byte, error) {
	if !json.Valid(f.Request) {
		return nil, fmt.Errorf("%w: launcher_saved_report carries a request that is no JSON", ErrMalformedFrame)
	}
	head, err := marshalFrame(TypeLauncherSavedReport, struct {
		ID         string `json:"id"`
		Generation uint64 `json:"generation"`
	}{f.ID, f.Generation})
	if err != nil {
		return nil, err
	}
	line := append(bytes.TrimSuffix(head, []byte("}")), `,"request":`...)
	line = append(line, bytes.ReplaceAll(f.Request, []byte("\n"), []byte(" "))...)
	return append(line, '}'), nil
}

func (f LauncherSavedReportAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherSavedReportAnswer
	return marshalFrame(TypeLauncherSavedReportAnswer, plain(f))
}

func (LauncherStartTask) FrameType() string       { return TypeLauncherStartTask }
func (LauncherStartTaskAnswer) FrameType() string { return TypeLauncherStartTaskAnswer }
func (LauncherTurnEnded) FrameType() string       { return TypeLauncherTurnEnded }
func (LauncherTurnEndedAnswer) FrameType() string { return TypeLauncherTurnEndedAnswer }

func (f LauncherStartTask) MarshalJSON() ([]byte, error) {
	type plain LauncherStartTask
	return marshalFrame(TypeLauncherStartTask, plain(f))
}

func (f LauncherStartTaskAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherStartTaskAnswer
	return marshalFrame(TypeLauncherStartTaskAnswer, plain(f))
}

func (f LauncherTurnEnded) MarshalJSON() ([]byte, error) {
	type plain LauncherTurnEnded
	return marshalFrame(TypeLauncherTurnEnded, plain(f))
}

func (f LauncherTurnEndedAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherTurnEndedAnswer
	return marshalFrame(TypeLauncherTurnEndedAnswer, plain(f))
}

func (f LauncherStart) validateAgent() error {
	malformed := func(what string) error {
		return fmt.Errorf("%w: launcher_start agent %s", ErrMalformedFrame, what)
	}
	switch order := f.Agent; {
	case order == nil:
		return nil
	case f.ResumeFile != "":
		return malformed("comes with a resumeFile")
	case f.ResumeSession != "":
		return malformed("comes with a resumeSession")
	case f.AgentExecutable != "":
		return malformed("comes with an agentExecutable")
	case order.Program == "":
		return malformed("carries no program")
	case order.Role == "":
		return malformed("carries no role")
	case order.RoleType == "":
		return malformed("carries no roleType")
	case !filepath.IsAbs(order.Directory):
		return malformed(fmt.Sprintf("directory %q is not an absolute path", order.Directory))
	case order.ProviderEnvDir != "" && !filepath.IsAbs(order.ProviderEnvDir):
		return malformed(fmt.Sprintf("providerEnvDir %q is not an absolute path", order.ProviderEnvDir))
	case order.NewTries < 0:
		return malformed(fmt.Sprintf("newTries is %d", order.NewTries))
	case min(order.CallLimits.ToolSeconds, order.CallLimits.WaitSeconds, order.CallLimits.ModelSeconds) < 0:
		return malformed(fmt.Sprintf("callLimits is %+v", order.CallLimits))
	case slices.ContainsFunc(order.Beside, func(argv []string) bool { return len(argv) == 0 }):
		return malformed("names a program in beside without a command")
	}
	return nil
}

func (f LauncherStartTask) Validate() error {
	return validateAgentRequest(TypeLauncherStartTask, f.ID, f.Generation, f.Session)
}

func (f LauncherTurnEnded) Validate() error {
	if err := validateAgentRequest(TypeLauncherTurnEnded, f.ID, f.Generation, f.Session); err != nil {
		return err
	}
	switch end := f.End; {
	case end.Turn == "":
		return fmt.Errorf("%w: launcher_turn_ended carries no turn", ErrMalformedFrame)
	case end.Number == 0:
		return fmt.Errorf("%w: launcher_turn_ended carries no number", ErrMalformedFrame)
	case end.Reason != launcherwire.EndReasonCompleted && end.Reason != launcherwire.EndReasonStopped &&
		end.Reason != launcherwire.EndReasonFailed && end.Reason != launcherwire.EndReasonInterrupted:
		return fmt.Errorf("%w: launcher_turn_ended reason is %q", ErrMalformedFrame, end.Reason)
	case end.At.IsZero():
		return fmt.Errorf("%w: launcher_turn_ended carries no at", ErrMalformedFrame)
	case end.Error != nil && end.Reason != launcherwire.EndReasonFailed:
		return fmt.Errorf("%w: launcher_turn_ended carries an error for a turn that ended as %s", ErrMalformedFrame, end.Reason)
	case !end.NextTry.IsZero() && (end.Reason != launcherwire.EndReasonFailed || len(end.Saved) != 0):
		return fmt.Errorf("%w: launcher_turn_ended carries a nextTry for a turn that ended as %s with %d saved", ErrMalformedFrame, end.Reason, len(end.Saved))
	case end.LastTry && (end.Reason != launcherwire.EndReasonFailed || len(end.Saved) != 0 || !end.NextTry.IsZero()):
		return fmt.Errorf("%w: launcher_turn_ended carries a lastTry for a turn that ended as %s with %d saved and a nextTry set %t",
			ErrMalformedFrame, end.Reason, len(end.Saved), !end.NextTry.IsZero())
	case end.Launch != nil && !end.Launch.whole():
		return fmt.Errorf("%w: launcher_turn_ended carries a launch that lacks a field", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherStartTaskAnswer) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_start_task_answer carries no id", ErrMalformedFrame)
	case f.State != StartTaskMayStart && f.State != StartTaskWait && f.State != StartTaskNone:
		return fmt.Errorf("%w: launcher_start_task_answer state is %q", ErrMalformedFrame, f.State)
	case f.State == StartTaskMayStart && (f.Launch == nil || !f.Launch.whole()):
		return fmt.Errorf("%w: launcher_start_task_answer may-start carries no whole launch", ErrMalformedFrame)
	case f.State != StartTaskMayStart && f.Launch != nil:
		return fmt.Errorf("%w: launcher_start_task_answer %s carries a launch", ErrMalformedFrame, f.State)
	case f.State == StartTaskWait && f.Reason == "":
		return fmt.Errorf("%w: launcher_start_task_answer wait carries no reason", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherSavedReport) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_saved_report carries no id", ErrMalformedFrame)
	case f.Generation == 0:
		return fmt.Errorf("%w: launcher_saved_report carries no generation", ErrMalformedFrame)
	case len(f.Request) == 0:
		return fmt.Errorf("%w: launcher_saved_report carries no request", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherSavedReportAnswer) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_saved_report_answer carries no id", ErrMalformedFrame)
	case (f.Status == 0) == (f.Error == ""):
		return fmt.Errorf("%w: launcher_saved_report_answer status is %d with the error %q, want one of them", ErrMalformedFrame, f.Status, f.Error)
	}
	return nil
}

func (f LauncherMayGoOn) Validate() error {
	if err := validateAgentRequest(TypeLauncherMayGoOn, f.ID, f.Generation, f.Session); err != nil {
		return err
	}
	switch {
	case f.Turn == "":
		return fmt.Errorf("%w: launcher_may_go_on carries no turn", ErrMalformedFrame)
	case f.Call.ID == "" || f.Call.Name == "":
		return fmt.Errorf("%w: launcher_may_go_on carries no whole call", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherMayGoOnAnswer) Validate() error {
	if f.ID == "" {
		return fmt.Errorf("%w: launcher_may_go_on_answer carries no id", ErrMalformedFrame)
	}
	given := 0
	for _, has := range []bool{f.GoOn, f.Refusal != "", f.Error != ""} {
		if has {
			given++
		}
	}
	if given != 1 {
		return fmt.Errorf("%w: launcher_may_go_on_answer carries %d of goOn, refusal and error, want one", ErrMalformedFrame, given)
	}
	return nil
}

func (f LauncherCancelTurn) Validate() error {
	if err := validateAgentRequest(TypeLauncherCancelTurn, f.ID, f.Generation, f.Session); err != nil {
		return err
	}
	if f.Turn == "" {
		return fmt.Errorf("%w: launcher_cancel_turn carries no turn", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherCompact) Validate() error {
	if err := validateAgentRequest(TypeLauncherCompact, f.ID, f.Generation, f.Session); err != nil {
		return err
	}
	if f.Instructions == "" {
		return fmt.Errorf("%w: launcher_compact carries no instructions", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherCancelTurnAnswer) Validate() error {
	return validateOrderAnswer(TypeLauncherCancelTurnAnswer, f.ID, "cancelled", f.Cancelled, f.Error)
}

func (f LauncherCompactAnswer) Validate() error {
	if err := validateOrderAnswer(TypeLauncherCompactAnswer, f.ID, "compacted", f.Compacted, f.Error); err != nil {
		return err
	}
	if f.Compacted != nil && !*f.Compacted && f.Reason == "" {
		return fmt.Errorf("%w: launcher_compact_answer compacted nothing and carries no reason", ErrMalformedFrame)
	}
	return nil
}

func validateOrderAnswer(kind, id, field string, outcome *bool, failure *LauncherOrderError) error {
	switch {
	case id == "":
		return fmt.Errorf("%w: %s carries no id", ErrMalformedFrame, kind)
	case (outcome == nil) == (failure == nil):
		return fmt.Errorf("%w: %s wants either %s or an error", ErrMalformedFrame, kind, field)
	case failure != nil && failure.Code != OrderStale && failure.Code != OrderBusy && failure.Code != OrderNotKnown:
		return fmt.Errorf("%w: %s error code is %q", ErrMalformedFrame, kind, failure.Code)
	}
	return nil
}

func (l LauncherTaskLaunch) whole() bool {
	return l.Issue != "" && l.Task != "" && l.Attempt != "" && l.Launch != 0 && l.BindingID != ""
}

func validateAgentRequest(kind, id string, generation uint64, session string) error {
	switch {
	case id == "":
		return fmt.Errorf("%w: %s carries no id", ErrMalformedFrame, kind)
	case generation == 0:
		return fmt.Errorf("%w: %s carries no generation", ErrMalformedFrame, kind)
	case session == "":
		return fmt.Errorf("%w: %s carries no session", ErrMalformedFrame, kind)
	}
	return nil
}

package shimwire

import (
	"bytes"
	"encoding/json"
	"fmt"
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
)

// The programs of a run that the launcher speaks to itself: Claude Code and Codex, each behind its
// adapter. LauncherHello.AgentPrograms names them, and LauncherAgentOrder.Program carries one.
const (
	AgentProgramClaudeCode = "claude-code"
	AgentProgramCodex      = "codex"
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
}

type LauncherToolServer struct {
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// LauncherAgent is the open conversation of a run. Turn is the open turn, and is empty when none runs.
type LauncherAgent struct {
	Session      string `json:"session"`
	Conversation string `json:"conversation"`
	Turn         string `json:"turn,omitempty"`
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
// are: an escape could make the largest file longer than MaxFrameBytes. The launcher sends it again
// until a LauncherSavedReportAnswer without an Error comes.
type LauncherSavedReport struct {
	ID         string          `json:"id"`
	Generation uint64          `json:"generation"`
	Request    json.RawMessage `json:"request"`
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

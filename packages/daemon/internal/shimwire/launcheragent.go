package shimwire

import (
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
	TypeLauncherTurnEnded       = "launcher_turn_ended"
	TypeLauncherTurnEndedAnswer = "launcher_turn_ended_answer"

	TypeLauncherSavedReport       = "launcher_saved_report"
	TypeLauncherSavedReportAnswer = "launcher_saved_report_answer"

	TypeLauncherCancelTurn       = "launcher_cancel_turn"
	TypeLauncherCancelTurnAnswer = "launcher_cancel_turn_answer"
	TypeLauncherCompact          = "launcher_compact"
	TypeLauncherCompactAnswer    = "launcher_compact_answer"

	TypeLauncherAdmission       = "launcher_admission"
	TypeLauncherAdmissionAnswer = "launcher_admission_answer"

	TypeLauncherTaskWaits       = "launcher_task_waits"
	TypeLauncherTaskWaitsAnswer = "launcher_task_waits_answer"
)

// The programs of a run that the launcher speaks to itself: Claude Code and Codex, each behind its
// adapter, and Oh My Pi. LauncherHello.AgentPrograms names them, and LauncherAgentOrder.Program carries
// one.
const (
	AgentProgramClaudeCode = "claude-code"
	AgentProgramCodex      = "codex"
	AgentProgramOhMyPi     = "oh-my-pi"
)

// The orders of the controller, as LauncherHello.Orders names them: LauncherCancelTurn, LauncherCompact,
// LauncherAdmission and LauncherTaskWaits.
const (
	LauncherOrderCancelTurn = "cancel-turn"
	LauncherOrderCompact    = "compact"
	LauncherOrderAdmission  = "admission"
	LauncherOrderTaskWaits  = "task-waits"
)

// LauncherExitConversationUnknown is the code of a run whose program did not know the conversation of
// its order. The launcher then ends the program, and opens no other conversation in its place.
const LauncherExitConversationUnknown = -4

// LauncherReconnectCap is the longest pause of a launcher between two tries to reach the daemon. A daemon that
// starts can take the silence of a launcher as an answer only after it.
const LauncherReconnectCap = 30 * time.Second

// LauncherAgentOrder orders one run of an agent whose program the launcher speaks to itself. The
// command that starts the program is the start's argv.
//
// Conversation is what the launcher last told the daemon in LauncherAgent. Only the program knows what
// it means. Empty orders a new conversation, whatever the launcher has on its disk.
//
// Executable is the program behind an adapter. Oh My Pi has no adapter: there it is Oh My Pi's own file, by which the
// launcher knows its process, and an order for Oh My Pi must name it. ProviderEnvDir is the directory of the pod's provider
// keys, one file for each variable, which the launcher puts into the program's environment; it is
// empty in a pod that mounts none. NewTries is how many times in a row the launcher tries again
// after a model error.
//
// CutTurn says that the agent owes a turn: a turn of it asked the model, and the daemon has not heard that it ended or
// that somebody stopped it or its work. The launcher goes on with that turn when its journal does not know the
// conversation, as on a new disk. An older launcher ignores it.
//
// Effort is how much the model thinks, in the program's own words, and is empty for the program's own
// choice. ModelGateway is where the program reaches its model, for a program that takes it from the order.
//
// Beside are the commands of programs that run beside the agent and join it as ACP clients (package
// legionacp). They run outside the role's namespaces, start again when they end, and end with the run.
//
// CallLimits says when the launcher cancels a turn because of a call in it that has not ended.
type LauncherAgentOrder struct {
	Program        string                `json:"program"`
	Issue          string                `json:"issue,omitempty"`
	Role           string                `json:"role"`
	RoleType       string                `json:"roleType"`
	Directory      string                `json:"directory"`
	Conversation   string                `json:"conversation,omitempty"`
	Executable     string                `json:"executable,omitempty"`
	Model          string                `json:"model,omitempty"`
	Effort         string                `json:"effort,omitempty"`
	ModelGateway   *LauncherModelGateway `json:"modelGateway,omitempty"`
	RoleTextFile   string                `json:"roleTextFile,omitempty"`
	PluginDirs     []string              `json:"pluginDirs,omitempty"`
	ToolServers    []LauncherToolServer  `json:"toolServers,omitempty"`
	SkillInstaller string                `json:"skillInstaller,omitempty"`
	ProviderEnvDir string                `json:"providerEnvDir,omitempty"`
	NewTries       int                   `json:"newTries,omitempty"`
	CutTurn        bool                  `json:"cutTurn,omitempty"`
	Beside         [][]string            `json:"beside,omitempty"`
	CallLimits     LauncherCallLimits    `json:"callLimits,omitzero"`
}

// LauncherCallLimits is how long a tool call, a tool call that waits for a subagent or a job, and a call
// of the model may take. A kind of call without a limit is never cancelled.
type LauncherCallLimits struct {
	ToolSeconds  int `json:"toolSeconds,omitempty"`
	WaitSeconds  int `json:"waitSeconds,omitempty"`
	ModelSeconds int `json:"modelSeconds,omitempty"`
}

// LauncherModelGateway is a server of models at URL. The program gets its key from one of two files, which
// the order names as the role sees them. TokenFile holds the key, which can change while the program runs.
// CommandFile holds a shell command that prints the key: it is one of the start's private files, and the
// program runs it again while it runs.
type LauncherModelGateway struct {
	URL         string `json:"url"`
	TokenFile   string `json:"tokenFile,omitempty"`
	CommandFile string `json:"commandFile,omitempty"`
}

type LauncherToolServer struct {
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// LauncherAgent is the open conversation of a run. Turn is the open turn, and is empty when none runs. Compacting
// says that this turn is a compaction of the conversation, in which the agent does no work. A launcher from
// before this field leaves it out.
//
// Unasked says that the agent program has not asked the model in this turn yet, so the agent has heard nothing of it. The
// launcher says the state again, without it, at the first request. A command that Claude Code answers itself, such as
// /context, never gets there. A launcher from before this field leaves it out, and so does one whose program cannot say when
// it asks: each turn then counts as one that asks from its start.
//
// Stopped says that somebody stopped this turn and that it has not ended yet. The launcher says the state again with it
// at the stop. When the process and its disk end before the turn does, the daemon then asks for no work of that turn. A
// launcher from before this field leaves it out.
//
// LastUnasked is the last turn that the launcher told a daemon as Unasked or Compacting, in any state before this one. A
// daemon that restarted learns from it which turn without work the daemon before it had heard of last. A launcher from
// before this field leaves it out.
//
// EndsUnsent says that the launcher holds the end of a turn that the daemon has not confirmed, which
// waits for Dispatch's final answer to a report that the turn saved or for the daemon itself. The
// launcher keeps such a report on the pod's disk, so the pod must stay until the end is sent. A
// daemon that restarted knows of no such end until it reads this. A launcher from before this field
// leaves it out.
type LauncherAgent struct {
	Session      string `json:"session"`
	Conversation string `json:"conversation"`
	Turn         string `json:"turn,omitempty"`
	EndsUnsent   bool   `json:"endsUnsent,omitempty"`
	Compacting   bool   `json:"compacting,omitempty"`
	Unasked      bool   `json:"unasked,omitempty"`
	Stopped      bool   `json:"stopped,omitempty"`
	LastUnasked  string `json:"lastUnasked,omitempty"`

	Unsaved *LauncherUnsaved `json:"unsaved,omitempty"`
}

// LauncherModelCall is the name of a LauncherOverdueCall that is a call of the model.
const LauncherModelCall = "model"

// LauncherOverdueCall has no title of the call, which can be a whole command line. See LauncherOverdueEvidence.
type LauncherOverdueCall struct {
	Name         string    `json:"name"`
	Since        time.Time `json:"since"`
	LimitSeconds int       `json:"limitSeconds"`
}

// LauncherUnsaved is the `unsaved` member of a LauncherAgent.
//
// For an agent whose program the launcher runs itself (a role in `acp_roles`), the issue's architect
// hears when its conversation stays unsaved. When each pass of one minute left new lines of the
// conversation unsaved, the launcher puts `unsaved` into the agent's state, with the time of the first
// failure and the error of the last one. The daemon then queues one `message-refused` notice for the
// architect. The same failure is told once, also after a restart of the daemon, and an agent causes at
// most one such notice an hour. A conversation whose row another writer moved counts as unsaved until
// the generation ends, and one that a newer generation keeps does not. Where the database cannot be
// reached but the agent wrote nothing new since a save, nothing is unsaved and nobody is told. Before
// the first save of a start, a conversation that the start did not restore from its saved row counts
// as unsaved even when the agent wrote nothing. For one that it restored, a readable transcript with
// the saved row's length and the time of change that the restore read does not by itself count as
// unsaved.
type LauncherUnsaved struct {
	Since time.Time `json:"since"`
	Error string    `json:"error"`
}

type LauncherTaskLaunch struct {
	claim.TaskLaunch
	BindingID string `json:"bindingId"`
}

// LauncherTurnEnded tells the end of a turn. Generation and Session are the ones in which the turn ran.
// The launcher sends it again until a LauncherTurnEndedAnswer without an Error comes.
type LauncherTurnEnded struct {
	ID         string          `json:"id"`
	Generation uint64          `json:"generation"`
	Session    string          `json:"session"`
	End        LauncherTurnEnd `json:"end"`

	Evidence *LauncherOverdueEvidence `json:"evidence,omitempty"`
}

// LauncherOverdueEvidence is what the launcher saw of the call in End.Overdue before it cancelled the call. Arguments and
// the commands of the processes can hold a secret. So they stand beside the end, which the daemon saves, and only the
// notice to the architect gives them: no log and no saved end does. Processes has the agent first, More counts those
// that it leaves out, and Unread says why nobody knows them.
type LauncherOverdueEvidence struct {
	Arguments string            `json:"arguments,omitempty"`
	Processes []LauncherProcess `json:"processes,omitempty"`
	More      int               `json:"more,omitempty"`
	Unread    string            `json:"unread,omitempty"`
}

// LauncherProcess is one process of the agent. Call is the tool call that its environment names.
type LauncherProcess struct {
	PID       int       `json:"pid"`
	Parent    int       `json:"parent"`
	Command   string    `json:"command"`
	Since     time.Time `json:"since"`
	State     string    `json:"state"`
	CPUMillis int64     `json:"cpuMillis"`
	Call      string    `json:"call,omitempty"`
}

// LauncherTurnEnd is a saved end. Number counts the ends of the session from 1. Launches are those that
// the agent worked on, and Saved has the keys of the reports and waits that it saved in the turn. A launch of
// which the launcher has only a report has no Task. Silent is the launch that the agent left open without a report
// or a wait, although the launcher had asked it. Its Attempt is empty when the launcher knows only that the
// agent did not start the task that waits for it. NextTry is
// when the launcher tries again by itself, which it does only after a failed turn that saved nothing.
// LastTry says that the launcher does not try again by itself after a failed turn that saved nothing: the turn
// used up the new tries after a model error, or its error is one that no new try clears, such as a bad request
// or a refusal of the content by the model.
// Compaction says that the turn was a compaction of the
// conversation, in which the agent did no work. Unasked says that the turn was no work of the agent because the program asked
// the model nothing in it. The end of a turn that a person stopped never says so. A launcher from before this field leaves it
// out. Overdue is the call for which the launcher cancelled the turn. It starts a new turn that names the call.
type LauncherTurnEnd struct {
	Turn     string                 `json:"turn"`
	Number   uint64                 `json:"number"`
	Reason   launcherwire.EndReason `json:"reason"`
	At       time.Time              `json:"at"`
	Launches []LauncherTaskLaunch   `json:"launches,omitempty"`
	Silent   *claim.TaskLaunch      `json:"silent,omitempty"`
	Saved    []string               `json:"saved,omitempty"`
	Model    string                 `json:"model,omitempty"`
	CostUSD  float64                `json:"costUsd,omitempty"`
	Error    *LauncherTurnError     `json:"error,omitempty"`
	NextTry  time.Time              `json:"nextTry,omitzero"`
	LastTry  bool                   `json:"lastTry,omitempty"`

	Compaction bool                 `json:"compaction,omitempty"`
	Unasked    bool                 `json:"unasked,omitempty"`
	Overdue    *LauncherOverdueCall `json:"overdue,omitempty"`
}

// Settles says that the launcher owes the agent nothing more for the turn: the turn asked the model, and it completed, was
// stopped, or failed with no new try to come.
func (e LauncherTurnEnd) Settles() bool {
	return !e.Unasked && !e.Compaction && e.Overdue == nil && e.NextTry.IsZero() && e.Reason != launcherwire.EndReasonInterrupted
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

// LauncherSavedReport is how a launcher from v41.31.0 to v49.2.0 gives the daemon a report that its agent saved,
// and it waits for a LauncherSavedReportAnswer. It sends one only when the daemon's acknowledgement says
// AgentRuns and an agent ran through ACP under its role. Request is the saved file, or the launcher's note about
// a file that it cannot read or about a report that Dispatch refused to the agent's own command. A later launcher
// sends each report to Dispatch itself (LauncherHello.SendsReports), and the daemon takes none.
type LauncherSavedReport struct {
	ID         string          `json:"id"`
	Generation uint64          `json:"generation"`
	Request    json.RawMessage `json:"request"`
}

// LauncherSavedReportAnswer with an Error tells the launcher that the report has no final answer. The launcher
// keeps the report on its disk and sends it again later.
type LauncherSavedReportAnswer struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// LostToACorrection reports whether Dispatch refused a saved report because another report of its
// launch, with other facts, holds that launch's submission. The other report may count, or it may
// have come after its launch was over and count for nothing; only its own answer tells which.
func LostToACorrection(status int, body string) bool {
	var said struct{ Code, Error string }
	return status == http.StatusConflict && json.Unmarshal([]byte(body), &said) == nil &&
		said.Code == "RUN_REPORT_CONFLICT" && said.Error == "this submission already holds different report facts"
}

// LauncherCancelTurn orders the end of Turn, the open turn that the controller saw, and of no other.
// The end of the turn comes as a LauncherTurnEnded with the reason stopped.
type LauncherCancelTurn struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Session    string `json:"session"`
	Turn       string `json:"turn"`
}

// LauncherCancelTurnAnswer has either Cancelled or an Error. Cancelled is false when the turn had ended
// already.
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

// LauncherTaskWaits says that Envoy took the daemon's notice that Launch waits for the agent of Session. The
// agent's own Envoy plugin can deliver that notice, so the launcher does not always see it. It treats the
// launch as one that it heard of itself: a turn that the agent ends by itself without a start of that launch
// gets one question about it, and the next such turn names it as silent.
type LauncherTaskWaits struct {
	ID         string             `json:"id"`
	Generation uint64             `json:"generation"`
	Session    string             `json:"session"`
	Launch     LauncherTaskLaunch `json:"launch"`
}

// LauncherTaskWaitsAnswer has either Heard or an Error.
type LauncherTaskWaitsAnswer struct {
	ID    string              `json:"id"`
	Heard *bool               `json:"heard,omitempty"`
	Error *LauncherOrderError `json:"error,omitempty"`
}

// LauncherAdmission orders the agent's runner of Generation to close or open its turn admission, or
// asks for it. Legion's daemon closes it before it suspends the actor, and opens it after the resume or
// when it calls the suspend off. While it is closed the agent starts no turn and takes no new message;
// a turn that runs runs on, and a stop still ends it. The order names no session: admission is the
// runner's, whatever conversation it has open. The launcher answers the admission orders of a
// connection one at a time and in the order that they came, beside its other commands, which do not wait
// for them. An order without an ID gets no answer.
type LauncherAdmission struct {
	ID         string      `json:"id"`
	Generation uint64      `json:"generation"`
	Op         AdmissionOp `json:"op"`
}

type AdmissionOp string

// AdmissionOpClose and AdmissionOpOpen change the gate, and AdmissionOpStatus only reads it. Each is
// answered with the status after it. A close and an open can be repeated.
const (
	AdmissionOpClose  AdmissionOp = "close"
	AdmissionOpOpen   AdmissionOp = "open"
	AdmissionOpStatus AdmissionOp = "status"
)

// LauncherAdmissionAnswer has exactly one of Status, Unsupported and Error. Unsupported says that the
// launcher runs no agent run for the generation (the old way, or a shim), so it cannot close admission,
// and the daemon must not take that for an open gate with nothing in it. The code of Error is OrderStale,
// OrderNotKnown or OrderMalformed, never OrderBusy: a busy agent still takes an admission order.
type LauncherAdmissionAnswer struct {
	ID          string                   `json:"id"`
	Status      *LauncherAdmissionStatus `json:"status,omitempty"`
	Unsupported bool                     `json:"unsupported,omitempty"`
	Error       *LauncherOrderError      `json:"error,omitempty"`
}

// LauncherAdmissionStatus is the turn admission of the runner, and what the agent has to do. TurnOpen says
// that a turn runs or waits for the journal, also one that the program started by itself, which the launcher
// can stop but not refuse. JobsRunning says that a background job of the program runs, also one of Claude Code;
// for Claude Code a job that ended counts until the model has its result, as agentrun.Admission says. ResultWaiting
// says that the end of a job, or what the agent has to read about a cancelled call, waits to go into the
// conversation; the jobs that a person's stop ended do not count, a result that waits after a person's stop counts for
// now, and a result that only the program has stops counting once the model has read what the runner told of its job,
// as agentrun.Admission says. WorkOwed says that a new try, or interrupted or cancelled work, waits.
// InputSinceClose says that since the close something asked for a turn: a new message, the end of a job that
// goes in as its result, the death of the program, a new try, interrupted or cancelled work, a compaction, or
// a turn of the program's own.
type LauncherAdmissionStatus struct {
	Closed          bool `json:"closed"`
	TurnOpen        bool `json:"turnOpen"`
	JobsRunning     bool `json:"jobsRunning"`
	ResultWaiting   bool `json:"resultWaiting"`
	WorkOwed        bool `json:"workOwed"`
	InputSinceClose bool `json:"inputSinceClose"`
}

type LauncherOrderError struct {
	Code    LauncherOrderErrorCode `json:"code"`
	Message string                 `json:"message"`
}

func (e *LauncherOrderError) Error() string { return e.Message }

type LauncherOrderErrorCode string

// OrderStale says that the generation or the session of the order is not the present one, or that the
// agent of the generation has ended, and that nothing changed. OrderBusy says that a turn runs, and a
// compaction needs an agent that is idle; a compaction is busy too while turn admission is closed.
// OrderNotKnown says that the program did not confirm a cancel in time, so the turn may still run, or
// that the agent of the generation has not opened its conversation yet, so that it cannot take an
// admission order and nothing changed. OrderMalformed answers only LauncherAdmission: the order breaks
// the protocol, and nothing changed.
const (
	OrderStale     LauncherOrderErrorCode = "stale"
	OrderBusy      LauncherOrderErrorCode = "busy"
	OrderNotKnown  LauncherOrderErrorCode = "not-known"
	OrderMalformed LauncherOrderErrorCode = "malformed"
)

func (LauncherCancelTurn) FrameType() string       { return TypeLauncherCancelTurn }
func (LauncherCancelTurnAnswer) FrameType() string { return TypeLauncherCancelTurnAnswer }
func (LauncherCompact) FrameType() string          { return TypeLauncherCompact }
func (LauncherCompactAnswer) FrameType() string    { return TypeLauncherCompactAnswer }
func (LauncherAdmission) FrameType() string        { return TypeLauncherAdmission }
func (LauncherAdmissionAnswer) FrameType() string  { return TypeLauncherAdmissionAnswer }
func (LauncherTaskWaits) FrameType() string        { return TypeLauncherTaskWaits }
func (LauncherTaskWaitsAnswer) FrameType() string  { return TypeLauncherTaskWaitsAnswer }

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

func (f LauncherAdmission) MarshalJSON() ([]byte, error) {
	type plain LauncherAdmission
	return marshalFrame(TypeLauncherAdmission, plain(f))
}

func (f LauncherAdmissionAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherAdmissionAnswer
	return marshalFrame(TypeLauncherAdmissionAnswer, plain(f))
}

func (f LauncherTaskWaits) MarshalJSON() ([]byte, error) {
	type plain LauncherTaskWaits
	return marshalFrame(TypeLauncherTaskWaits, plain(f))
}

func (f LauncherTaskWaitsAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherTaskWaitsAnswer
	return marshalFrame(TypeLauncherTaskWaitsAnswer, plain(f))
}

func (LauncherTurnEnded) FrameType() string       { return TypeLauncherTurnEnded }
func (LauncherTurnEndedAnswer) FrameType() string { return TypeLauncherTurnEndedAnswer }

func (LauncherSavedReport) FrameType() string       { return TypeLauncherSavedReport }
func (LauncherSavedReportAnswer) FrameType() string { return TypeLauncherSavedReportAnswer }

func (f LauncherSavedReport) MarshalJSON() ([]byte, error) {
	type plain LauncherSavedReport
	return marshalFrame(TypeLauncherSavedReport, plain(f))
}

func (f LauncherSavedReportAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherSavedReportAnswer
	return marshalFrame(TypeLauncherSavedReportAnswer, plain(f))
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
	case order.ModelGateway != nil && (order.ModelGateway.TokenFile == "") == (order.ModelGateway.CommandFile == ""):
		return malformed("modelGateway carries not exactly one of tokenFile and commandFile")
	case order.NewTries < 0:
		return malformed(fmt.Sprintf("newTries is %d", order.NewTries))
	case min(order.CallLimits.ToolSeconds, order.CallLimits.WaitSeconds, order.CallLimits.ModelSeconds) < 0:
		return malformed(fmt.Sprintf("callLimits is %+v", order.CallLimits))
	case slices.ContainsFunc(order.Beside, func(argv []string) bool { return len(argv) == 0 }):
		return malformed("names a program in beside without a command")
	}
	return nil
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
	case slices.ContainsFunc(end.Launches, func(launch LauncherTaskLaunch) bool { return !launch.whole() }):
		return fmt.Errorf("%w: launcher_turn_ended has one in launches that lacks a field", ErrMalformedFrame)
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

func (f LauncherAdmission) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_admission carries no id", ErrMalformedFrame)
	case f.Generation == 0:
		return fmt.Errorf("%w: launcher_admission carries no generation", ErrMalformedFrame)
	case f.Op != AdmissionOpClose && f.Op != AdmissionOpOpen && f.Op != AdmissionOpStatus:
		return fmt.Errorf("%w: launcher_admission op is %q", ErrMalformedFrame, f.Op)
	}
	return nil
}

func (f LauncherAdmissionAnswer) Validate() error {
	outcomes := 0
	for _, given := range []bool{f.Status != nil, f.Unsupported, f.Error != nil} {
		if given {
			outcomes++
		}
	}
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_admission_answer carries no id", ErrMalformedFrame)
	case outcomes != 1:
		return fmt.Errorf("%w: launcher_admission_answer wants exactly one of status, unsupported and an error", ErrMalformedFrame)
	case f.Error != nil && f.Error.Code != OrderStale && f.Error.Code != OrderNotKnown && f.Error.Code != OrderMalformed:
		return fmt.Errorf("%w: launcher_admission_answer error code is %q", ErrMalformedFrame, f.Error.Code)
	}
	return nil
}

func (f LauncherTaskWaits) Validate() error {
	if err := validateAgentRequest(TypeLauncherTaskWaits, f.ID, f.Generation, f.Session); err != nil {
		return err
	}
	if !f.Launch.whole() {
		return fmt.Errorf("%w: launcher_task_waits has a launch that lacks a field", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherTaskWaitsAnswer) Validate() error {
	return validateOrderAnswer(TypeLauncherTaskWaitsAnswer, f.ID, "heard", f.Heard, f.Error)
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
	return l.Issue != "" && l.Attempt != "" && l.Launch != 0 && l.BindingID != ""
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

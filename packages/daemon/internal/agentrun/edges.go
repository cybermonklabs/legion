package agentrun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

var (
	// ErrConversationGone says that the program does not know the conversation of Settings. The
	// runner opens no new conversation in its place.
	ErrConversationGone = errors.New("the program does not hold the agent's conversation")
	// ErrProgramEnded says that the program ended without an order.
	ErrProgramEnded = errors.New("the agent program ended")
	// ErrNoFurtherTurn says that the program can run no further turn.
	ErrNoFurtherTurn = errors.New("it can run no further turn")
	// ErrNoMessageID says that the adapter before the program does not keep the runner's ID of a message, so
	// nobody could tell which messages the program has. The runner then sends it nothing.
	ErrNoMessageID = errors.New("the adapter does not say that it keeps the ID of a message (" + legionacp.KeyMessageID +
		"), so no message goes to it: the image must change it with change-acp-adapter.sh")
	// ErrNotYet says that Dispatch or its login service answered a report, and that a later try can get another
	// answer. The next run of the agent does not wait for that.
	ErrNotYet = errors.New("the answer is not final yet")
	// ErrNoLogin says that the login of the run that saved a report is not there. Once that run has ended, it
	// never comes back.
	ErrNoLogin = errors.New("the login of the run that saved it is not there")
	// ErrEndUnknown is the error of Host.Run for a command of which the host cannot say that it has ended.
	ErrEndUnknown = errors.New("it is not known that the command has ended")
)

// Agent says which agent the runner runs. Issue is empty for the controller. The ID of the agent's
// session is not here: it is the ID of the conversation, which the program chooses.
type Agent struct {
	Issue string
	Role  string
}

// Settings are what the runner must know of one run of an agent, beside its program.
//
// Run is the key of this run of the program, and differs from that of each other run. The same key
// again, after the launcher ended, goes on with the same run. Conversation is the conversation that
// the run goes on with, as Daemon.Changed told it. When it is empty, the runner opens a new one,
// whatever the journal has. NewWorkspace is when the workspace was made, if that was after the last line
// of Conversation, and is zero otherwise. The runner says it to the agent once, before its next prompt.
//
// Directory is the directory that the agent works in. Environment is the whole environment of the one
// command that the runner itself starts: SkillInstaller, the path of activate-role, which installs the
// skills of RoleType before each start of the program. It is empty where the program has them without it.
//
// NewTries is how many times in a row the runner tries again after a model error. Limits say when the
// runner cancels a turn because of a call in it that has not ended.
//
// LoginMade is when the login of this run was made. A report that was saved before is of an earlier run.
// Nobody sends it any more: it counts only for the launch that made it, and only that run could send it.
// A wait names its launch itself, and nobody sends it once the agent has another launch or none.
//
// Socket is the path of the agent's socket, of at most 107 bytes, in a directory that exists. Clients is
// that of the socket on which more ACP clients join (package acphub), with the same limits. A process
// that can open it can act for any person, so the caller puts it where the agent cannot see it. When it is
// empty, no client can join.
// Journal is the directory of the agent's journal, and Saved the one of its saved requests. Both
// live as long as the conversation, and the parent of each exists and can be read.
// Writers gives the file in which the runner keeps who wrote each message of a conversation, and the
// runner makes its directory. The caller puts it where it lives as long as the conversation, also in
// another pod; when Writers is nil, that file lies beside Journal.
type Settings struct {
	Agent          Agent
	Run            string
	Conversation   string
	NewWorkspace   time.Time
	CutTurn        bool
	Directory      string
	Environment    []string
	SkillInstaller string
	RoleType       string
	NewTries       int
	Limits         CallLimits
	LoginMade      time.Time
	Socket         string
	Clients        string
	Journal        string
	Saved          string
	Writers        func(conversation string) string
	Log            *slog.Logger
	Work           func(line string)
}

// CallLimits are the times after which a call that has not ended is overdue: Tool for a tool call, Wait
// for a tool call that waits for a subagent or a background job, and Model for a call of the model. A
// call for which the limit is zero is never overdue.
type CallLimits struct {
	Tool  time.Duration
	Wait  time.Duration
	Model time.Duration
}

// Command is a command with its whole environment. Output gets the standard output of Host.Run's command,
// and is nil when only the error matters. The error output can have words of the host too. A command with
// InHome sees and changes the home of the agent program that runs. Another one can have a home of its own.
type Command struct {
	Argv        []string
	Environment []string
	Directory   string
	Output      io.Writer
	InHome      bool
}

// ExitError is the error of Host.Run for a command that ended by itself with a Code other than 0. The
// Code is 128 and the number of the signal when a signal ended the command.
type ExitError struct {
	Code int
	Err  error
}

// Error is the text of Err.
func (e *ExitError) Error() string { return e.Err.Error() }

// Unwrap gives Err.
func (e *ExitError) Unwrap() error { return e.Err }

// Host is the program that holds the runner: the launcher in a pod, or the one in a pane. It knows
// how a process starts there, and as whom.
//
// Start starts the agent program and returns when it runs. Its context bounds the start, and not
// the program. The error output of the program is the host's.
//
// Run runs a command to its end, as a process of the agent, and its error says what the command wrote.
// When the command is over, Run ends each process that it left. When the context ends, Run ends the
// command and returns the context's error. The runner calls it also before the program starts, and after
// Process.End.
type Host interface {
	Start(ctx context.Context, command Command) (Process, error)
	Run(ctx context.Context, command Command) error
}

// Process is the agent program that runs. Read reads its output and Write writes its input. Close
// closes both, and ends a Read that is under way.
//
// Wait returns when the first process of the program has ended, and says how. The runner calls it
// once.
//
// End kills each process that the program started, also one that outlived the first process. It
// returns nil only when none is left, and can come again.
type Process interface {
	io.ReadWriteCloser
	Wait() error
	End(ctx context.Context) error
}

// State is the conversation that is open and the turn that runs. Turn is empty when none runs, and Compacting says
// that it is a compaction. Unasked says that the program has not asked the model in this turn yet, and the state comes again
// at the first request. EndsUnsent says that the journal holds the end of a turn that the daemon has not
// confirmed: a planned replacement of the pod waits for it.
type State struct {
	Conversation string
	Turn         string
	EndsUnsent   bool
	Compacting   bool
	Unasked      bool
	Stopped      bool
}

// Daemon is the agent's daemon. A call can fail at any time, also for hours, and the runner then
// makes it again. So the daemon can get the same call twice. When the context ends, a call returns
// at once.
//
// TurnEnded returns nil when the daemon has saved the end and what follows from it. The runner sends
// the oldest end first, and the next one only after that. An end comes only when each report and wait
// that its turn saved has its final answer. Three kinds of them hold no end back: one for which Send returned
// ErrNotYet, a wait that is over, and a file that cannot be read. Their keys stand in the end.
// An end has the keys that are there when its turn is over, without those of the turns that were over
// before. When such a file is gone later, its key stays in the end and holds nothing back.
// A report or a wait that came while no turn ran counts for the next turn, and when that turn fails, it
// gets no new try.
//
// Opened gives the orders that the agent takes. It comes once, before the first Changed.
//
// Changed tells each change of the state, one at a time and in order. The first call comes when the
// conversation is open, and says that the agent has started. Changed waits for nothing.
type Daemon interface {
	TurnEnded(ctx context.Context, end journal.End) error
	Opened(orders Orders)
	Changed(state State)
}

// Dispatch takes the reports and waits that the agent saved, with the login of the run that saved them. The daemon
// has no part in it.
//
// Send makes the request of the file with this key. It returns the final answer, and an error while there is
// none. The error is ErrNotYet when a later try can get another answer, and ErrNoLogin when there is no login
// to send it with. After each other error nobody has decided on the request. The runner sends it again until there
// is a final answer or the wait is over. It asks for no task before each report has its final answer.
type Dispatch interface {
	Send(ctx context.Context, key string, request launcherwire.SavedRequest) (status int, body string, err error)
}

// Program is an agent program: how it starts, and what its messages mean. Nothing else in this
// package knows a program. One value serves one run of the program, because it can remember what the
// program said earlier. The runner calls Update, Nested, Call, Extension, Ending and Background one at a
// time.
//
// Skills gives the skill installer's name for the program, and the directory from which the program
// reads the skills of its role. Command gives the command that starts the program.
//
// Open opens this conversation, or a new one when it is empty. The program sends the updates of the
// conversation again, and has sent all of them when Open returns. When the program does not know the
// conversation, the error is ErrConversationGone.
//
// Ask sends a request that changes nothing, also after a client changed a setting, and that the program
// itself must answer, also during a turn. An adapter that stands before the program cannot answer it alone,
// so Ask of a program that hangs does not return. When the adapter answers that the program behind it has
// ended, Ask returns an ErrNoFurtherTurn, and the runner ends the program.
//
// Withholds names the program's commands that no client may use, each with the reason that the client
// gets. A message that begins with one never goes in, and the clients do not see the command.
//
// PlanSetting names the program's setting whose value "plan" is its plan mode. No client can choose that
// value or sees it offered, because no tool of an agent of Legion leaves the plan mode.
//
// Takes says whether the program gives a block of this kind to the model. The runner puts a text in
// the place of each other block.
//
// Asks says whether the program tells, with Signal.Asked, when it asks the model. Each turn of a program that cannot
// tell counts as asking the model from its start.
//
// Keeps says whether the program keeps a message that it took during a turn, when the turn ends before the
// model read it, and gives it to the model with the next prompt. The runner does not give it such a message again
// while the program lives, and starts no command of the program while it keeps one. Unless a stop holds the message, the
// runner sends that prompt itself, with none of the message's words. When the program ends before the conversation shows
// the message, the runner gives it to the next program, with its words.
//
// Update and Extension read one message of the program. Ending says how a turn ended: with the
// program's answer to the prompt, or with the error of the prompt. For a turn that the program
// started itself, both are zero. The runner calls it once for each Signal.Result, in the same order,
// and once for a prompt whose answer came without a result. The reason stopped says that the turn was
// cancelled, and the runner knows whether a person did it. The reason interrupted says that the
// program can run no further turn, although its first process may still run: the runner then ends it.
//
// Nested says whether an update belongs to a subagent, and not to the conversation itself.
//
// Call says what an update tells of the tool call that it is about.
//
// Capabilities are what the runner tells the program it can do, when it connects. The runner itself adds that
// it reads compactions.
//
// Background gives the ID and the Name of each background job that runs. When the program dies, the runner tells the
// agent which jobs these were. A job that started in the turn that runs can be missing until that turn ends. One
// that has ended still runs here until its end is told: a program that begins a turn with the result itself drops it
// with the Signal of that turn, and for the others a Signal has it in Ended. Until then such a job can have Blocks,
// its result. A program that tells the agent itself gives none. A job that runs again, such as a subagent with a
// further task, has another ID: the journal knows for days what it told of the first.
//
// Busy says that a background job of the program runs that Background does not give, such as one of a program that
// tells the agent itself, or that such a job ended and the program has not yet taken up its end in a turn of its
// own. Turn admission counts it as a job that runs.
//
// Shows looks in the conversation, as the program keeps it on the disk, for the message that the runner sent
// under these IDs, a new one for each try (legionacp.KeyMessageID). It gives the zero Shown when none of them
// is there. Size says how many blocks of such a row a message is. Joins says that the program makes one text of all
// the texts of a request, with an empty line between two and no white space at its ends, and puts the pictures behind
// it. It also says that the program sends a message again under another ID, with the one under which the runner sent it
// in the _meta of the update (legionacp.KeyMessageID).
//
// Place says where the model can see a message there, whoever put it there, and gives the zero Place when it
// cannot. Shows and Place can come at any time, also several at once.
type Program interface {
	Skills() (host, directory string)
	Command() Command
	Capabilities() acp.ClientCapabilities
	Open(ctx context.Context, conn *acpclient.Conn, conversation string) (*acpclient.Session, error)
	Ask(ctx context.Context, conn *acpclient.Conn, session *acpclient.Session) error
	Withholds() map[string]string
	PlanSetting() acp.SessionConfigId
	Takes(block acp.ContentBlock) bool
	Asks() bool
	Keeps() bool
	Joins() bool
	Update(update acpclient.Update) Signal
	Nested(update acpclient.Update) bool
	Call(update acpclient.Update) ToolCall
	Background() []Job
	Busy() bool
	Extension(method string, params json.RawMessage) Signal
	Ending(response acp.PromptResponse, err error) journal.Ending
	Shows(conversation string, sent []string) (Shown, error)
	Size(blocks []acp.ContentBlock) int
	Place(conversation string, sought Sought) (Place, error)
}

// Settler is a Program that can answer a prompt before it has written the turn into its conversation.
// Settle returns once the program has written what it did before the call. The runner calls it after
// each answer to a prompt, outside its locks and before Ending, and calls Ending also when Settle fails.
type Settler interface {
	Settle(ctx context.Context) error
}

// Renamer is a Program that sends a message again under another ID than the one under which the runner sent it, and
// that can leave the runner's ID out of the update. SentAt reads the conversation, as the program keeps it on the disk,
// and gives the runner's IDs of the messages that stand there, each under the cursor that the program names behind the
// message (legionacp.UpdateCursor). The runner asks no more than once while the program sends a conversation again, and
// only when such a cursor comes behind a message without the runner's ID.
type Renamer interface {
	SentAt(conversation string) (map[string]string, error)
}

// Dater is a Program that sends its conversation again and leaves out when each message, thought and tool call came.
// Times reads that in the conversation, as the program keeps it on the disk. The runner asks once in each start, at the
// first line that the program sends again.
type Dater interface {
	Times(conversation string) (Times, error)
}

// Compacter is a Program that shows a compaction only in its conversation, and sends no update of it.
// Compacted says whether the turn of the last Ending compacted the conversation.
type Compacter interface {
	Compacted() bool
}

// Unanswerer is a Program that leaves a tool call without an answer out of the conversation that it sends again. Unanswered
// gives those of the last turn, as the program keeps the conversation on the disk. The runner calls it before Open, when
// that turn was interrupted.
type Unanswerer interface {
	Unanswered(conversation string) ([]journal.Call, error)
}

// Forker is a Program whose conversation can be copied for a side question. Fork gives a copy that can
// change nothing: no tool of it writes, and it reaches no tool server of the agent. When the program
// answers with a copy that can do more, Fork deletes that and returns an error. A Program without Fork
// offers no side question, and neither does one whose Forks is false for what it said at its start of
// session/fork, or for nil.
type Forker interface {
	Forks(offered *acp.SessionForkCapabilities) bool
	Fork(ctx context.Context, session *acpclient.Session) (*acpclient.Session, acp.UnstableForkSessionResponse, error)
}

// ToolCall is what one update tells of a tool call. A zero field says nothing, and what an earlier update
// said still holds.
//
// Name is the name of the tool. Waits says that the call waits for a subagent or a background job.
// Deadline is the time after which the program itself ends the call. Beside says that the program gives
// the model an answer soon, also while the call is still open.
type ToolCall struct {
	Name     string
	Waits    bool
	Deadline time.Duration
	Beside   bool
}

// Signal is what a message of the program says about its turns. Most messages say nothing.
//
// Running says that the program began to work, and Idle that it stopped. Text, thoughts and tool calls say nothing of
// the turn, since the adapter also sends the text of a result once more after it. Asked says that the program asks the
// model in the turn that runs: it requests, retries a request or compacts. Only a request to the model is work, and
// the journal saves the first one of each turn. A program that cannot tell never says it: see Program.Asks.
// Took is the ID that the program gave to a prompt: when it takes that prompt, and again with the result that answers
// it. From then on the program has the prompt in its memory for as long as it lives, also when the conversation on the
// disk does not show it, so the runner never gives it the same prompt again. Result says that the program gave the
// result of the turn that runs. It ends a turn that the program started itself. The turn of a prompt ends with the
// program's answer, and what comes between the two belongs to that turn. What the program says of a turn after that,
// unless it is idle, begins a turn of the program. A stop can end a turn before its result comes: when Took named the
// prompt before that end, the result belongs to that turn, and changes and begins nothing.
//
// Ended are background jobs of the agent that ended, where the program starts no turn for them itself. Died
// says that the program behind the adapter died and starts again, without the results that only it had and
// the jobs that ran, which Lost names. A Signal with one of the two says nothing of the turn.
//
// Update holds the params of a session/update that the clients get beside those of the program: what the
// program says in a message of its own that its adapter does not make an update of.
type Signal struct {
	Running bool
	Idle    bool
	Asked   bool
	Took    string
	Result  bool
	Ended   []Job
	Died    bool
	Lost    []Job
	Update  json.RawMessage
}

func (s Signal) says() bool {
	return s.Running || s.Idle || s.Took != "" || s.Result || s.ofJobs()
}

func (s Signal) ofJobs() bool { return s.Died || len(s.Ended) > 0 }

// Job is the end of a background job. ID is one that no other end in the conversation has, and Name says
// which job it is, such as "command `make`". Blocks are its result, which the runner gives to the model like
// a message: a turn that runs takes it, and else it starts one.
//
// Untold stands in the place of Blocks where the program itself brings the result to the model. It gives what
// the model must hear all the same, and nothing when the model has the result. The runner calls it when no
// turn runs, and one can start meanwhile, and when the program died. It says the text once, and asks again
// after each later turn.
//
// A Quiet job is one that was cancelled. When a person's stop or the cancel of an overdue call did that, the
// runner says so before the next prompt, and starts no turn: one text that begins with StoppedNote goes into
// the first block of that prompt. When neither ended the turn, the model itself ended the job, and hears nothing.
type Job struct {
	ID     string
	Name   string
	Blocks []acp.ContentBlock
	Untold func() []acp.ContentBlock
	Quiet  bool
}

// Each of these begins what the model gets before its next prompt: about a job that a stop ended, and about a
// workspace that was made anew.
const (
	StoppedNote      = "The stop ended your background "
	NewWorkspaceNote = "Your workspace was made anew at "
)

// Shown is a message of the runner that a conversation shows. ID is the one under which the runner sent it, and
// Message the one by which the runner knows it when the program sends the conversation again. A program can write several
// messages into one row. Blocks is the size of the row, counted as Size counts, or 0 when nobody can tell which
// blocks are whose. After gives the IDs of the messages that follow this one in the row, in their order. Read says
// that the model answered a request that had it. The answer to a request that was sent before is none, and neither are
// the summary of a compaction, the row of a failure and a person's stop.
type Shown struct {
	ID      string
	Message string
	Blocks  int
	After   []string
	Read    bool
}

// Sought is what Place looks for: the row with this ID, or without one a row that holds exactly these Blocks and
// came after Since, in another millisecond, because a conversation keeps no shorter time.
type Sought struct {
	ID     string
	Blocks []acp.ContentBlock
	Since  time.Time
}

// At says whether a message of this time came after Since.
func (s Sought) At(message time.Time) bool {
	return message.Truncate(time.Millisecond).After(s.Since.Truncate(time.Millisecond))
}

// Place is where a conversation shows a message: the ID of its row, and how many messages came into the
// conversation after it.
type Place struct {
	Row   string
	Later int
}

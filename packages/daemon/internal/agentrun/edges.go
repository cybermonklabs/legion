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
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

var (
	// ErrConversationGone says that the program does not hold the conversation that the journal
	// names. The runner opens no new conversation in its place.
	ErrConversationGone = errors.New("the program does not hold the agent's conversation")
	// ErrProgramEnded says that the program ended without an order.
	ErrProgramEnded = errors.New("the agent program ended")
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
// again, after the launcher ended, goes on with the same run. Launch is the launch of a task that
// this run is for, and is zero when the daemon named none: the runner drops the journal's launch
// when it is another one.
//
// Directory is the directory that the agent works in. Environment is the whole environment of the
// two commands that the runner itself starts: SkillInstaller, the path of activate-role, which
// installs the skills of RoleType before each start of the program, and Dispatch, the path of the
// dispatch command, which sends a saved report again.
//
// NewTries is how many times in a row the runner tries again after a model error.
//
// Socket is the path of the agent's socket, of at most 107 bytes, in a directory that exists.
// Journal is the directory of the agent's journal, and Saved the one of its saved requests. Both
// live as long as the conversation, and the parent of each exists.
type Settings struct {
	Agent          Agent
	Run            string
	Launch         journal.Launch
	Directory      string
	Environment    []string
	SkillInstaller string
	RoleType       string
	Dispatch       string
	NewTries       int
	Socket         string
	Journal        string
	Saved          string
	Log            *slog.Logger
}

// Command is a command with its whole environment.
type Command struct {
	Argv        []string
	Environment []string
	Directory   string
}

// Host is the program that holds the runner: the launcher in a pod, or the one in a pane. It knows
// how a process starts there, and as whom.
//
// Start starts the agent program and returns when it runs. Its context bounds the start, and not
// the program. The error output of the program is the host's.
//
// Run runs a command to its end, and its error says what the command wrote. When the context ends,
// Run ends the command and returns. The runner calls it also before the program starts, and after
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

// StartAnswer is the daemon's answer to an agent that asks for its task. With a Launch, the agent
// may start that one. Without it, Wait says in one sentence why the agent must wait. When both are
// empty, no task waits for the agent.
type StartAnswer struct {
	Launch journal.Launch
	Wait   string
}

// State is the conversation that is open and the turn that runs. Turn is empty when none runs.
type State struct {
	Conversation string
	Turn         string
}

// Daemon is the agent's daemon. A call can fail at any time, also for hours, and the runner then
// makes it again. So the daemon can get the same call twice. When the context ends, a call returns
// at once.
//
// StartTask asks whether the agent may start its task.
//
// TurnEnded returns nil when the daemon has saved the end and what follows from it. The runner sends
// the oldest end first, and the next one only after that.
//
// DeclareWait passes a saved wait on. It returns Dispatch's final answer, and an error while there
// is none.
//
// Changed tells each change of the state, one at a time and in order. The first call comes when the
// conversation is open, and says that the agent has started. Changed waits for nothing.
type Daemon interface {
	StartTask(ctx context.Context) (StartAnswer, error)
	TurnEnded(ctx context.Context, end journal.End) error
	DeclareWait(ctx context.Context, wait launcherwire.SavedWait) (status int, body string, err error)
	Changed(state State)
}

// Program is an agent program: how it starts, and what its messages mean. Nothing else in this
// package knows a program. One value serves one run of the program, because it can remember what the
// program said earlier. The runner calls Update, Extension and Ending one at a time.
//
// Skills gives the skill installer's name for the program, and the directory from which the program
// reads the skills of its role. Command gives the command that starts the program.
//
// Open opens the conversation with this ID, or a new one when the ID is empty. With history, the
// program sends the updates of the conversation again. When the program does not hold the
// conversation, the error is ErrConversationGone.
//
// Takes says whether the program gives a block of this kind to the model. The runner puts a text in
// the place of each other block. Compact gives the prompt that compacts the conversation.
//
// Update and Extension read one message of the program. Ending says how a turn ended: with the
// program's answer to the prompt, or with the error of the prompt. For a turn that the program
// started itself, both are zero. The reason stopped says that the turn was cancelled, and the runner
// knows whether a person did it. The reason interrupted says that the program can run no further
// turn, although its first process may still run: the runner then ends it.
//
// Shows says whether the conversation, as the program keeps it on the disk, shows what is sought.
type Program interface {
	Skills() (host, directory string)
	Command() Command
	Open(ctx context.Context, conn *acpclient.Conn, conversation string, history bool) (*acpclient.Session, error)
	Takes(block acp.ContentBlock) bool
	Compact() []acp.ContentBlock
	Update(update acpclient.Update) Signal
	Extension(method string, params json.RawMessage) Signal
	Ending(response acp.PromptResponse, err error) journal.Ending
	Shows(conversation string, sought Sought) (bool, error)
}

// Signal is what a message of the program says about its turns. Most messages say nothing.
//
// Running says that the program began to work, and Idle that it stopped. Working says that the
// message is a piece of work, which no idle program sends. Took is the ID that the program gave to a
// prompt, when it takes that prompt.
type Signal struct {
	Running bool
	Idle    bool
	Working bool
	Took    string
}

// Sought is what the runner looks for in a conversation, among all that came at Since or later. With
// an ID, it is the prompt that the program took under this ID. With Blocks, it is a message with
// this content, whoever put it there. With neither, it is any prompt of the runner.
type Sought struct {
	ID     string
	Blocks []acp.ContentBlock
	Since  time.Time
}

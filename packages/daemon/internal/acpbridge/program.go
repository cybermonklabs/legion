// Package acpbridge runs one agent program under the worker's shim through the Agent Client
// Protocol. It takes the plugin's messages, starts and steers turns, and reports each turn to the
// daemon. What differs between Claude Code, Codex and Oh My Pi is behind Program: this package has
// no rule of any one of them.
package acpbridge

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
)

// Program is one agent program.
type Program interface {
	// Open readies one launch, before the program starts. env is what the start script left.
	Open(ctx context.Context, env []string, dir string) (Launch, error)
}

// Launch is one start of a program.
type Launch interface {
	Adapter() Adapter
	Capabilities() acp.ClientCapabilities
	// Session opens the launch's session on c. A program whose session is there already resumes it,
	// and a resume that fails is an error: it never becomes a new session.
	Session(ctx context.Context, c *acpclient.Conn) (*acpclient.Session, error)
	// Turns runs the turns of that session. adapter is the adapter's process ID.
	Turns(log *slog.Logger, adapter int, host Host) (Turns, error)
	// Close is called last, after the agent itself has ended and not only its adapter.
	Close() error
}

// Adapter is the process that speaks ACP on its standard input and output. It gets a process group
// of its own.
type Adapter struct {
	Argv  []string
	Env   []string
	Dir   string
	Files []*os.File // inherited, from descriptor 3 on
}

// Host is what a program tells the bridge while a turn runs. Its methods return at once, so
// Turns.Update and Turns.Extension can call them.
type Host interface {
	// TurnBegan and TurnEnded are for a turn that nobody prompted. A program that never starts a
	// turn by itself calls neither.
	TurnBegan()
	TurnEnded(Turn)
	// Took says that the agent is seen to have taken these messages. Who sent one waits for that,
	// and a turn can last hours, so a program that can see it during the turn says it then. What
	// it does not say here, Turn.Taken says at the end. Both can name the same message.
	Took(ids ...string)
	// Answered is one answer of a model, and SetModel the model that the session is set to. Both
	// are for the daemon's record of the models, and a program that cannot tell calls neither.
	Answered(provider, model string)
	SetModel(provider, model string)
	// UsedTool is one tool call, once its arguments are whole. The daemon compares the arguments of
	// calls to see an agent that repeats itself, so a call without them would look like the last.
	UsedTool(id, name string, args json.RawMessage)
}

// Turns runs the turns of one session. The bridge never calls Session.Prompt or Session.Steer
// itself, because a steer can still be asked when its turn ends, and only the one who asked both
// can then say what became of the message. The bridge stops a turn with Session.Cancel.
type Turns interface {
	// Update and Extension get what the agent sent, one at a time and in its order.
	Update(acpclient.Update)
	Extension(method string, params json.RawMessage)

	// Prompt starts a turn with m and returns when the turn has ended. An error means that no turn
	// ran and that m did not enter the conversation.
	Prompt(ctx context.Context, s *acpclient.Session, m Message) (Turn, error)
	// Steer puts m into the running turn. An error means that m did not enter the conversation:
	// the client answered ErrIdle, ErrSteerRefused or ErrNoSteering. In every other case Steer
	// answers nil, also where the client does not know, and the turn's Turn says what became of m.
	Steer(ctx context.Context, s *acpclient.Session, m Message) error
	// Compact compacts the conversation with runtime.CompactInstructions.
	Compact(ctx context.Context, s *acpclient.Session) error

	// Due is a turn that the bridge must start by itself, with its text. The bridge asks after each
	// update, and every two seconds while Running names anything.
	Due() (text string, due bool)
	// Running is the kinds of background work that run, for the activity report.
	Running() []string
}

// Message is one message for the agent.
type Message struct {
	// ID names the message to the one who sent it. Two messages can have the same text.
	ID     string
	Blocks []acp.ContentBlock
	// Dir is the working copy that the message's turn runs in, and empty for where the session is.
	// It comes only from the daemon's answer for a task, never from a message or a text. A program
	// that cannot move its session does not read it.
	Dir string
}

// Turn is how a turn ended.
type Turn struct {
	Text      string       // the agent's last message
	Failure   *TurnFailure // nil where the turn went well
	Cancelled bool         // Session.Cancel ended the turn
	Usage     []Usage      // one for each model
	Taken     []string     // the IDs of the messages that the agent is seen to have taken
	Left      []Message    // the messages that did not enter the conversation: send them again
	Lost      bool         // the agent died: end the adapter, and let the daemon launch again
}

// TurnFailure is why a turn failed. Its JSON names are those of the daemon and of the role's
// process.
type TurnFailure struct {
	Message    string `json:"message"`
	HTTPStatus int    `json:"httpStatus,omitempty"` // of the model's answer, where the program says it
	Code       string `json:"code,omitempty"`       // the program's own name for the failure
}

// Usage is what one turn used on one model, over all its calls. InputTokens are the ones read
// outside the cache.
type Usage struct {
	Model             string
	InputTokens       int64
	CachedInputTokens int64
	CacheWriteTokens  int64
	OutputTokens      int64
	ReasoningTokens   int64
	CostUSD           float64 // 0 where the program does not say it
}

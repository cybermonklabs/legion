// Package journal keeps on the disk what the launcher must still know about one agent after the
// launcher, the agent program or the machine ended.
//
// The launcher is the ACP client of the agent program. ACP is the protocol between a client and an
// agent program, and one turn is one prompt and its answer. The launcher starts each turn. After a
// restart it reads here which turn was open, which ends of turns the daemon has not confirmed, what
// it owes to each message, and which work it must take up again.
//
// One agent has one journal, in a directory of its own. Open takes a lock on a second file there, and
// refuses at once, with ErrInUse, a journal that is open already. The lock ends with Close, and with
// the process, however it ends. No program that the process started keeps it. Where the file system
// has no locks, Open works without one, Locked says so, and nothing keeps a second process away.
//
// The lock keeps two launchers apart in one pod. It does not reach a launcher in another pod with the
// same volume: the daemon waits until the old pod is gone before the volume is used again.
//
// The journal is one file. Each change writes all of it: to a temporary name in the same directory,
// which is synced and renamed, and then the directory is synced. A method that changes the journal
// returns nil only after its change is on the disk. When the save fails, it returns the error, and
// the journal answers as before the call. ErrNotSynced alone means that the change is made and only the
// last step failed. A process that is killed during a save leaves the state before the change or the
// state after it.
//
// The journal holds IDs, times, the model, the cost and the error of a turn, the titles of the tool
// calls that an interrupted turn left without an answer, and the names of the background jobs whose end
// the conversation does not show yet. Such a title or name can be a whole command line, with all that it
// holds, as in the conversation's own file. The journal holds the words of a message only from Steer on and only
// until the conversation shows it, for a program that has it nowhere but in its memory. It holds no other text of
// a message, no prompt, no task and no result of a job.
package journal

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
)

var (
	// ErrInUse refuses to open a journal that is open already.
	ErrInUse = errors.New("the journal is open already, in this process or in another one")
	// ErrTurnOpen refuses to start a turn while another one is open.
	ErrTurnOpen = errors.New("a turn is open")
	// ErrNotOpen refuses a change of a turn that is not the open one.
	ErrNotOpen = errors.New("the turn is not open")
	// ErrNoConversation refuses to start a turn before the conversation is recorded.
	ErrNoConversation = errors.New("no conversation is recorded")
	// ErrStarted refuses to start a turn for a message that has its proof.
	ErrStarted = errors.New("the message already had its turn, or a model read it")
	// ErrOtherMessage refuses to mark a message as shown when the turn was not started for it.
	ErrOtherMessage = errors.New("the turn was not started for this message")
	// ErrUnknownTurn refuses to confirm the end of a turn that the journal does not have.
	ErrUnknownTurn = errors.New("the journal has no end of this turn")
	// ErrNoNewTry says that a turn saved a report or a wait, so its end is recorded without the new
	// try that the caller asked for.
	ErrNoNewTry = errors.New("no new try after a turn that saved a report or a wait")
	// ErrNotSynced says that a change is on the disk and in the journal, and that only the last step of
	// its save failed, the sync of the directory. The method gives its answer beside this error, and the
	// caller does not repeat the change. The end of the process does not undo it. Until a later change
	// returns nil, a crash of the machine still can.
	ErrNotSynced = errors.New("the change is on the disk, and only the sync of its directory failed")
)

const forAPerson = "if the next start is refused too, a person has to put the agent's own file or directory back at that path, or remove what is there; without it the agent does not know what it has answered, and can do that work again"

// Refusal adds forAPerson to err when what lies at the path is the cause: a wrong kind of file, or
// content that cannot be read as what it should be. Any other error of the system, such as a full
// disk, stays as it is, because the file at the path can be good.
func Refusal(err error) error {
	var system syscall.Errno
	if errors.As(err, &system) && system != syscall.ENOTDIR && system != syscall.EISDIR {
		return err
	}
	return fmt.Errorf("%w; %s", err, forAPerson)
}

// Conversation is the conversation of the agent, and the directory that it works in. New says that a
// launcher with this journal began it, with nothing of another conversation in it.
type Conversation struct {
	ID        string `json:"id"`
	Directory string `json:"cwd"`
	New       bool   `json:"new,omitempty"`
}

// Launch is a launch of a task. Issue is the issue of the task, Task its key in the plan of that issue, and
// Number counts the starts of the agent for the attempt from 1. Task and BindingID are empty where the launcher
// does not know them.
type Launch struct {
	Issue     string `json:"issue"`
	Task      string `json:"task,omitempty"`
	Attempt   string `json:"attempt"`
	Number    uint64 `json:"launch"`
	BindingID string `json:"binding_id,omitempty"`
}

// Kind says what a turn is.
type Kind string

const (
	// KindWork is a turn that the launcher started with a prompt.
	KindWork Kind = "work"
	// KindPointing is a KindWork turn that points to each unread message, and BeginTurn gives and saves it as KindWork.
	KindPointing Kind = "pointing"
	// KindCompact is a compaction of the conversation. The launcher does not try it again.
	KindCompact Kind = "compact"
	// KindProgram is a turn that the agent program started itself.
	KindProgram Kind = "program"
)

// Turn is the open turn. Conversation and Run are the ones that the agent had when it started.
// Message is the ID that Envoy gave the message that the turn was started for, and is empty for a
// turn without one. Stopped says that a person stopped the turn, and Settled that it was there when
// an earlier turn was stopped. Overdue is the call for which the launcher cancels the turn, and is nil when it cancels
// none. Calls are the calls without an answer at that cancel. Busy has the messages that the launcher answered busy for
// during the turn.
// Unasked says that the program has not asked the model in the turn yet: only a request to the model is work. Asked
// records the first request. A launcher of an earlier release never sets Unasked, so each of its turns counts as asked.
type Turn struct {
	ID           string    `json:"id"`
	Conversation string    `json:"conversation"`
	Run          string    `json:"run,omitempty"`
	Started      time.Time `json:"started"`
	Kind         Kind      `json:"kind"`
	Message      string    `json:"message,omitempty"`
	Stopped      bool      `json:"stopped,omitempty"`
	Settled      bool      `json:"settled,omitempty"`
	Overdue      *Overdue  `json:"overdue,omitempty"`
	Calls        []Call    `json:"calls,omitempty"`
	Busy         []string  `json:"busy,omitempty"`
	Unasked      bool      `json:"unasked,omitempty"`
}

// ModelCall is the ID and the name of an Overdue that is a call of the model.
const ModelCall = "model"

// Overdue is a call that did not end within its limit. ID and Title are the ones of the tool call, and
// Name is the name of its tool. A call of the model has ModelCall for both, and no title. Limit is the
// one that the call had.
type Overdue struct {
	ID        string        `json:"id,omitempty"`
	Name      string        `json:"name"`
	Title     string        `json:"title,omitempty"`
	Since     time.Time     `json:"since"`
	Limit     time.Duration `json:"limit"`
	Arguments string        `json:"arguments,omitempty"`
	Tree      *ProcessTree  `json:"tree,omitempty"`
}

// ProcessTree has the agent's processes, the agent first, as they were before the launcher cancelled a call. More counts
// those that Processes leaves out, and Unread says why nobody knows them. Nothing changes a tree after it is read.
type ProcessTree struct {
	Processes []Process `json:"processes,omitempty"`
	More      int       `json:"more,omitempty"`
	Unread    string    `json:"unread,omitempty"`
}

// Process is one process of a ProcessTree. Call is the tool call that its environment names.
type Process struct {
	PID     int           `json:"pid"`
	Parent  int           `json:"parent"`
	Command string        `json:"command"`
	Since   time.Time     `json:"since"`
	State   string        `json:"state"`
	CPU     time.Duration `json:"cpu"`
	Call    string        `json:"call,omitempty"`
}

// TurnError is the error of a failed turn. Retryable is nil when the program did not say whether a
// new try can help, and RetryAt is zero when it named no time for one.
type TurnError struct {
	Code      string    `json:"code,omitempty"`
	Message   string    `json:"message,omitempty"`
	Retryable *bool     `json:"retryable,omitempty"`
	RetryAt   time.Time `json:"retry_at,omitzero"`
}

// CodeContextOverflow and CodeModelRefused are the codes of the errors after which no turn starts by
// itself: the conversation is too long for the model, and the model refuses to answer.
const (
	CodeContextOverflow = "context_overflow"
	CodeModelRefused    = "model_refused"
)

// Retryable says whether the same request can succeed later, when the model's API answered it with this
// HTTP status. It is nil for a refused login, which a person can repair at any time.
func Retryable(status int) *bool {
	switch {
	case status == http.StatusRequestTimeout, status == http.StatusConflict, status == http.StatusTooManyRequests, status >= http.StatusInternalServerError:
		return new(true)
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return nil
	default:
		return new(false)
	}
}

// Ending is what the launcher knows of how a turn ended. CostUSD is the cost of this turn alone, and
// is zero when the program gave none. NextTry is when the launcher tries again after a failed turn,
// and is zero when it does not. LastTry says that the launcher does not try again by itself, because the
// failure used up the new tries after a model error or is one that no new try clears, such as a refusal of
// the content by the model. NextTry and LastTry count only for a turn that ends as failed. Command says
// that the message of the turn was a command of the program: a failed command is a failed compaction, so
// work that failed before it keeps its own new try.
//
// Launches are those that the agent worked on in the turn: the one that it has, and the ones of the reports that it
// saved. Silent is the one that the agent left open without a report or a wait, although the launcher had asked
// it. It has no attempt when the launcher knows only that the agent did not start the task that waits for it. Question
// is the message that asks the agent about the open launch in its next turn, and About is that launch, if it is known.
type Ending struct {
	Reason  launcherwire.EndReason `json:"reason"`
	Model   string                 `json:"model,omitempty"`
	CostUSD float64                `json:"cost_usd,omitempty"`
	Error   TurnError              `json:"error,omitzero"`
	NextTry time.Time              `json:"next_try,omitzero"`
	LastTry bool                   `json:"last_try,omitempty"`
	Command bool                   `json:"command,omitempty"`

	Launches []Launch `json:"launches,omitempty"`
	Silent   *Launch  `json:"silent,omitempty"`
	Question string   `json:"question,omitempty"`
	About    Launch   `json:"about,omitzero"`
}

func (e Ending) halts() bool {
	return e.Reason == launcherwire.EndReasonStopped || e.Error.Code == CodeContextOverflow || e.Error.Code == CodeModelRefused
}

// Call is a tool call of the agent program, by its ID and its title. A title can be a whole command
// line.
type Call struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Debt is the work that the launcher owes. End is the end of the turn that it takes up again: it goes
// on with a turn that was interrupted, and tries a failed one again when Retry says so. Calls are the
// tool calls without an answer that EndTurn got with an interrupted end: the last 20 of them, with
// each title cut at 200 characters.
type Debt struct {
	End   End    `json:"end"`
	Calls []Call `json:"calls,omitempty"`
}

// Cancelled is a message of the launcher's own, which tells the agent of a turn that was cancelled for an overdue
// call. Message is its ID. Calls are all tool calls without an answer at the cancel, cut as in a Debt.
type Cancelled struct {
	Message string  `json:"message"`
	Overdue Overdue `json:"overdue"`
	Calls   []Call  `json:"calls,omitempty"`
}

const (
	keptCalls = 20
	keptTitle = 200
)

func cut(calls []Call) []Call {
	if len(calls) == 0 {
		return nil
	}
	calls = slices.Clone(calls[max(0, len(calls)-keptCalls):])
	for i := range calls {
		calls[i].Title = short(calls[i].Title)
	}
	return calls
}

func short(title string) string {
	if title := []rune(title); len(title) > keptTitle {
		return string(title[:keptTitle])
	}
	return title
}

// Choice is a setting that a client chose. The program forgets it at its end. Request is what the program got.
// Without a Setting it is the mode of session/set_mode.
type Choice struct {
	Setting string          `json:"setting,omitempty"`
	Request json.RawMessage `json:"request"`
}

// Held is a background job of the agent whose end the conversation does not show yet. The journal keeps no
// result of it: after a restart, the launcher can only say that the result may be lost. Name is cut at 200
// characters. HeldWorkspace is no job: its Name is what the agent still has to hear, such as of its new workspace.
type Held struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	State HeldState `json:"state"`
}

// HeldState is where a held job stands.
type HeldState string

const (
	// HeldRuns is a job that runs on after its turn.
	HeldRuns HeldState = "runs"
	// HeldCut is a job that ran when the agent program died.
	HeldCut HeldState = "cut"
	// HeldEnded is a job that ended, and the launcher has its result.
	HeldEnded HeldState = "ended"
	// HeldUntold is a job that ended, and only the memory of the agent program has its result.
	HeldUntold HeldState = "untold"
	// HeldStopped is a job that a person's stop ended, so that it has no result.
	HeldStopped HeldState = "stopped"
	// HeldWorkspace is a workspace that was made anew after the last line of the conversation, or what a take-back left
	// unsaid of a job.
	HeldWorkspace HeldState = "workspace"
)

// Told is what a message of the launcher's own said, which the agent does not know any more when the message is taken
// back. Prompt is the message that it went in with, if any: after a new start the clients know only one of two that went
// in with the same prompt. The journal keeps the last 100 of them.
type Told struct {
	Message string `json:"message"`
	Prompt  string `json:"prompt,omitempty"`
	Jobs    []Held `json:"jobs"`
}

// In is whether it is taken back with these messages.
func (t Told) In(messages []string) bool {
	return slices.Contains(messages, t.Message) || slices.Contains(messages, t.Prompt)
}

const mostTold = 100

// End is the recorded end of a turn. Conversation and Run are the ones of the turn, also when the
// agent has another conversation or run now. Number counts the ends of that conversation from 1. Saved
// has the keys of the reports and waits that no earlier end has. Compaction says that the turn was a
// compaction, and is false in an end that a launcher saved before the journal kept this. Confirmed
// says that the daemon has confirmed the end. Unasked is the one of the turn when it ended. Overdue is the call for
// which the launcher cancelled the turn and then starts a new one, so a compaction has none.
type End struct {
	Turn         string `json:"turn"`
	Number       uint64 `json:"number"`
	Conversation string `json:"conversation"`
	Run          string `json:"run,omitempty"`
	Ending
	At    time.Time `json:"at"`
	Saved []string  `json:"saved,omitempty"`

	Compaction bool     `json:"compaction,omitempty"`
	Confirmed  bool     `json:"confirmed,omitempty"`
	Unasked    bool     `json:"unasked,omitempty"`
	Overdue    *Overdue `json:"overdue,omitempty"`
}

// Work says whether the end is one of work of the agent: the program asked the model in the turn, or a person stopped
// the turn, since a stop wins.
func (e End) Work() bool { return !e.Unasked || e.Reason == launcherwire.EndReasonStopped }

// Retry is what the launcher knows of its new tries after a model error. Failures is how many turns
// failed since one completed or was stopped. Due is when the next try is due, and is zero when the
// launcher does not try again. A turn that the program started itself and that completed counts only
// while the launcher owes nothing. So does a compaction that completed, and any other compaction
// counts for nothing.
type Retry struct {
	Failures int       `json:"failures"`
	Due      time.Time `json:"due,omitzero"`
}

// MessageState is what the launcher owes to a message.
type MessageState string

const (
	// MessageUnknown is a message that the journal does not know.
	MessageUnknown MessageState = ""
	// MessageOwed is a message that still gets a turn: the launcher started one for it or answered
	// busy, and there is no proof yet.
	MessageOwed MessageState = "owed"
	// MessageStarted is a message with a proof. It stays so, also after a person stops the turn.
	MessageStarted MessageState = "started"
	// MessageStopped is a message that a person's stop holds back until a later turn of the launcher asks the model.
	MessageStopped MessageState = "stopped"
)

// Message is what the journal knows of a message. For a started message, Turn is the turn of the
// proof. For another one, it is the last turn that was started for the message, if there was one. Sent are
// the IDs under which the message went to the program, one for each try and the newest last, and
// Conversation is the one that the last try went into. Dropped says that no turn starts for it by itself:
// a person stopped a turn, or one ended with CodeContextOverflow or CodeModelRefused, and no turn completed
// since, or its own turn failed and gets no new try. Went is when the message went to the program first, and
// Actor is who sent it: a message whose turn completed keeps both, because the conversation can show it later
// than the end.
//
// Unread says of a started message that it went into a turn that ran, and that the model answered no request yet
// that had it. The other fields are only of messages of clients. Alone says that a turn ended without a
// proof of the message that went into it, so it goes in again only as a prompt. Lost is how many turns of
// its own the program or the launcher did not survive. TakenBack is a started message that TakeBack got.
type Message struct {
	State        MessageState
	Turn         string
	Actor        string
	Proof        launcherwire.Proof
	Sent         []string
	Conversation string
	Dropped      bool
	Unread       bool
	Alone        bool
	Lost         int
	Went         time.Time
	TakenBack    bool
}

// Journal is the journal of one agent. Its methods are safe for goroutines, and each one checks and
// changes the journal in one step.
type Journal struct {
	path string
	dir  *os.File
	now  func() time.Time
	disk disk

	mu     sync.Mutex
	lock   *os.File
	closed bool
	state  state
	data   []byte
	saved  bool
}

// Open opens the journal in the directory dir, and makes the directory when it is absent. Its parent
// must exist and be readable: Open syncs the parent each time, because an earlier Open may have made
// the directory and ended before that sync. A directory without a journal gives an empty one. A file
// that Open cannot read, or that has another version, is an error that names the file. A journal that
// is open already is refused with ErrInUse. Open removes what a killed save left behind. now gives the
// times that the journal records.
func Open(dir string, now func() time.Time) (*Journal, error) {
	return open(dir, now, syscall.Flock, (*os.File).Sync)
}

func open(dir string, now func() time.Time, flock func(fd, how int) error, fsync func(*os.File) error) (*Journal, error) {
	if dir != "" {
		dir = filepath.Clean(dir)
	}
	j := &Journal{
		path: filepath.Join(dir, fileName),
		now:  now,
		disk: disk{create: createPrivate, sync: fsync, rename: renameIn},
	}
	if err := j.load(dir, flock); err != nil {
		err = fmt.Errorf("open the journal %s: %w", j.path, errors.Join(err, j.Close()))
		if errors.Is(err, ErrInUse) || errors.Is(err, errOtherVersion) {
			return nil, err
		}
		return nil, Refusal(err)
	}
	return j, nil
}

// Close waits for a save that runs and gives the lock back, so that the journal can be opened again, in
// this process or in another one. After it, each change is refused with os.ErrClosed, and the journal
// still answers from what it had. A second Close does nothing.
func (j *Journal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	held, dir := j.lock, j.dir
	j.lock, j.dir, j.closed = nil, nil, true
	var err error
	if dir != nil {
		err = dir.Close()
	}
	if held == nil {
		return err
	}
	return errors.Join(syscall.Flock(int(held.Fd()), syscall.LOCK_UN), held.Close(), err)
}

// Locked says whether the journal holds its lock. An open journal without one lies on a file system
// that has no locks, and only the caller keeps a second process away from it. True says nothing about
// another pod.
func (j *Journal) Locked() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.lock != nil
}

// Run returns the key of the run that the journal is in, or of the last one.
func (j *Journal) Run() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state.Run
}

// Conversation gives the recorded conversation, or false when there is none.
func (j *Journal) Conversation() (Conversation, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state.Conversation, j.state.Conversation != Conversation{}
}

// SetConversation records the conversation that the agent is in now. An open turn keeps the
// conversation that it started in. Another conversation drops what Hold and Choose recorded. A message about a cancelled
// call stays as it is, for the time when its conversation is back.
func (j *Journal) SetConversation(conversation Conversation) error {
	return j.change(func(s *state, _ time.Time) error {
		s.goesInto(conversation)
		return nil
	})
}

// CutOff opens a conversation whose earlier turn was interrupted together with the disk of its journal, and owes that
// turn. The end of that turn is in no list of ends: the one who says that it was cut off knows that end already.
func (j *Journal) CutOff(conversation Conversation) error {
	return j.change(func(s *state, now time.Time) error {
		s.goesInto(conversation)
		s.Owed = &Debt{End: End{Turn: uuid.NewString(), Conversation: conversation.ID, At: now, Confirmed: true,
			Ending: Ending{Reason: launcherwire.EndReasonInterrupted}}}
		return nil
	})
}

// Choose records a setting that a client chose, in the place of an earlier choice of the same setting.
func (j *Journal) Choose(choice Choice) error {
	return j.change(func(s *state, _ time.Time) error {
		earlier := func(c Choice) bool { return c.Setting == choice.Setting }
		s.Choices = append(slices.DeleteFunc(s.Choices, earlier), choice)
		return nil
	})
}

// Choices gives what Choose recorded in this conversation, the last one last.
func (j *Journal) Choices() []Choice {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.state.Choices)
}

// Hold records these jobs, each in the place of one with the same ID.
func (j *Journal) Hold(jobs ...Held) error {
	return j.change(func(s *state, _ time.Time) error {
		s.hold(jobs)
		return nil
	})
}

// Runs records that these jobs run on, and that no other one does. A job whose end Hold recorded does not
// run, also when the caller's list is older than that end.
func (j *Journal) Runs(jobs []Held) error {
	return j.change(func(s *state, _ time.Time) error {
		s.Held = slices.DeleteFunc(s.Held, func(held Held) bool {
			return held.State == HeldRuns && !slices.ContainsFunc(jobs, held.is)
		})
		s.hold(slices.DeleteFunc(slices.Clone(jobs), func(job Held) bool {
			i := slices.IndexFunc(s.Held, job.is)
			return i >= 0 && s.Held[i].State != HeldRuns
		}))
		return nil
	})
}

func (h Held) is(other Held) bool { return h.ID == other.ID }

func (s *state) hold(jobs []Held) {
	for _, job := range jobs {
		job.Name = short(job.Name)
		if i := slices.IndexFunc(s.Held, job.is); i >= 0 {
			s.Held[i] = job
		} else {
			s.Held = append(s.Held, job)
		}
	}
}

// Release drops the jobs with these IDs.
func (j *Journal) Release(ids ...string) error {
	return j.change(func(s *state, _ time.Time) error {
		s.Held = slices.DeleteFunc(s.Held, func(held Held) bool { return slices.Contains(ids, held.ID) })
		return nil
	})
}

// Tell is Release for the jobs that the agent was told of. Told then gives them until the message is taken back.
func (j *Journal) Tell(told Told) error {
	told.Jobs = slices.Clone(told.Jobs)
	for i := range told.Jobs {
		told.Jobs[i].Name = short(told.Jobs[i].Name)
	}
	return j.change(func(s *state, _ time.Time) error {
		s.Held = slices.DeleteFunc(s.Held, func(held Held) bool { return slices.ContainsFunc(told.Jobs, held.is) })
		s.Told = append(slices.DeleteFunc(s.Told, func(other Told) bool { return other.Message == told.Message }), told)
		s.Told = s.Told[max(0, len(s.Told)-mostTold):]
		return nil
	})
}

// Told gives what the messages of the launcher's own said.
func (j *Journal) Told() []Told {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.state.Told)
}

// Held gives the jobs that Hold and Runs recorded and Release did not drop, the oldest first.
func (j *Journal) Held() []Held {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.state.Held)
}

// Save writes what the disk did not take yet. It does nothing when the last save succeeded.
func (j *Journal) Save() error {
	return j.change(func(*state, time.Time) error { return nil })
}

// NewRun records, before the agent program starts, that a new run of it begins. run is the caller's
// key for the run, and the key of the present run changes nothing. The confirmed ends of the earlier
// runs go, except the end that LastWork gives, the one that LastTry gives and the newest end of the present
// conversation, which the launcher tells to a client that follows it. An open turn stays open: the caller reads
// it first, and ends it as interrupted. What Keep recorded goes, also when the key is the present one: the program
// that had the messages is gone.
func (j *Journal) NewRun(run string) error {
	return j.change(func(s *state, now time.Time) error {
		for id, m := range s.Messages {
			m.Kept = false
			s.Messages[id] = m
		}
		if s.Run == run {
			return nil
		}
		s.Run = run
		newest := s.newest()
		s.Ends = slices.DeleteFunc(s.Ends, func(end End) bool {
			return end.Confirmed && !slices.Contains(newest, end.Turn)
		})
		maps.DeleteFunc(s.Messages, func(_ string, m entry) bool { return !m.Own && m.old(now) })
		return nil
	})
}

// OpenTurn gives the open turn, or false when none is open. A turn that is open when the launcher
// starts was interrupted.
func (j *Journal) OpenTurn() (Turn, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.state.Open == nil {
		return Turn{}, false
	}
	open := *j.state.Open
	open.Busy, open.Calls, open.Overdue = slices.Clone(open.Busy), slices.Clone(open.Calls), open.Overdue.copied()
	return open, true
}

// BeginTurn records a new open turn before the launcher starts it, with an ID that no other turn
// has. message is the ID of the Envoy message that the turn is for, or empty. The message goes in under the
// ID of the turn. From then on it is owed, until Shown or Read gives its proof. actor is who sent the message, and
// blocks is how many blocks it has. An empty one keeps the actor or the number from before. The good end of the turn
// proves the message of a client, as Shown does.
// asked says that the turn asks the model from its start, as each turn does of a program that cannot say when it asks:
// BeginTurn then does at once what Asked does. Otherwise the turn is Unasked, and each message that a stop holds back
// stays so, until Asked.
// A KindPointing turn is from then on the one that an unread message gets, and none of them gets another such turn,
// unless the program or the launcher dies in this one. A message that had its own already keeps that one. For a
// message about a cancelled call, its own turn is that turn too.
// BeginTurn refuses a message that has its proof with ErrStarted, also while a turn is open. While one
// is open, it refuses each other turn with ErrTurnOpen.
func (j *Journal) BeginTurn(kind Kind, message, actor string, blocks int, client, asked bool) (Turn, error) {
	var begun Turn
	points := kind == KindPointing
	if points {
		kind = KindWork
	}
	err := j.change(func(s *state, now time.Time) error {
		switch {
		case message != "" && s.Messages[message].Proof != "":
			return ErrStarted
		case s.Open != nil:
			return ErrTurnOpen
		case s.Conversation == Conversation{}:
			return ErrNoConversation
		}
		begun = Turn{ID: uuid.NewString(), Conversation: s.Conversation.ID, Run: s.Run, Started: now, Kind: kind, Message: message, Unasked: !asked}
		s.Open = &begun
		if asked {
			s.works(kind)
		}
		for id, m := range s.Messages {
			if points && s.unread(m) && m.Pointed == "" {
				m.Pointed = begun.ID
			}
			s.Messages[id] = m
		}
		if message != "" {
			m := s.Messages[message]
			next := entry{Turn: begun.ID, Sent: append(m.Sent, begun.ID), Conversation: begun.Conversation, Actor: cmp.Or(actor, m.Actor), Blocks: cmp.Or(blocks, m.Blocks), Client: client || m.Client, Deferred: m.Deferred, Own: m.Own, Words: m.Words, Alone: m.Alone, Lost: m.Lost, Since: cmp.Or(m.Since, now), Went: m.went(now), At: now}
			if m.Cancelled != nil {
				next.Cancelled, next.Inside, next.Pointed = m.Cancelled, true, begun.ID
			}
			s.Messages[message] = next
		}
		return nil
	})
	if !onDisk(err) {
		return Turn{}, err
	}
	return begun, err
}

// Asked records that the program asked the model in the open turn. Only a request to the model is work, and from the
// first one on the turn is no longer Unasked. Each message that an earlier stop holds back is owed again then, unless
// a person stopped this turn, or the program started it itself, because it can be what is left of the stopped work.
// EndTurn reads the same fact, also after a restart.
func (j *Journal) Asked(turn string) error {
	return j.change(func(s *state, _ time.Time) error {
		if s.Open == nil || s.Open.ID != turn {
			return ErrNotOpen
		}
		if !s.Open.Unasked {
			return nil
		}
		s.Open.Unasked = false
		if !s.Open.Stopped {
			s.works(s.Open.Kind)
		}
		return nil
	})
}

// Steer saves that the client's message of this actor, with this number of blocks, goes into the turn that
// runs, before the program gets it, and gives the new ID under which it goes in. A message that a stop holds
// stays held until a turn completes. words is the message itself, for a program that has it only in its memory until
// the conversation shows it, and empty for each other one. Words gives it back.
func (j *Journal) Steer(message, actor string, blocks int, words json.RawMessage) (string, error) {
	sent := uuid.NewString()
	err := j.change(func(s *state, now time.Time) error {
		m := s.Messages[message]
		switch {
		case m.Proof != "":
			return ErrStarted
		case s.Open == nil:
			return ErrNotOpen
		}
		s.Messages[message] = entry{Turn: s.Open.ID, Sent: append(m.Sent, sent), Conversation: s.Open.Conversation, Actor: cmp.Or(actor, m.Actor), Blocks: blocks, Client: true, Dropped: m.Dropped, Inside: true, Words: words, Lost: m.Lost, Since: cmp.Or(m.Since, now), Went: m.went(now), At: now}
		return nil
	})
	return sent, err
}

// Words is a message that Steer saved with its words.
type Words struct {
	Message string
	Said    json.RawMessage
}

// Words gives each message that Steer saved with its words and that has no proof yet, in the order in which they went in.
// A turn of its own changes nothing here. Forget and another conversation take a message out.
func (j *Journal) Words() []Words {
	j.mu.Lock()
	defer j.mu.Unlock()
	var said []Words
	for id, m := range j.state.Messages {
		if m.Words != nil && m.Proof == "" {
			said = append(said, Words{Message: id, Said: slices.Clone(m.Words)})
		}
	}
	slices.SortFunc(said, func(a, b Words) int {
		return cmp.Or(j.state.Messages[a.Message].Went.Compare(j.state.Messages[b.Message].Went), strings.Compare(a.Message, b.Message))
	})
	return said
}

// Forget records that the launcher does not give this message to the model again by itself.
func (j *Journal) Forget(message string) error {
	return j.change(func(s *state, _ time.Time) error {
		if m, known := s.Messages[message]; known {
			m.Words = nil
			s.Messages[message] = m
		}
		return nil
	})
}

// Blocks gives how many blocks the message has that went in under this ID, or 0 when the journal knows none.
func (j *Journal) Blocks(sent string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, m := range j.state.Messages {
		if slices.Contains(m.Sent, sent) {
			return m.Blocks
		}
	}
	return 0
}

// Unproven gives the messages that went into this conversation and have no proof.
func (j *Journal) Unproven(conversation string) (messages []string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for id, m := range j.state.Messages {
		if m.Proof == "" && len(m.Sent) > 0 && m.Conversation == conversation {
			messages = append(messages, id)
		}
	}
	return messages
}

// Into saves that the end of a job of this actor, with this number of blocks, goes into the turn that runs, before the
// program gets it, and gives the new ID under which it goes in. When Shown gives its proof, it is unread. Until then a
// stop does not hold it. While it had no turn of its own, Message says that it is unknown, and only where to find it.
func (j *Journal) Into(turn, job, actor string, blocks int) (string, error) {
	sent := uuid.NewString()
	err := j.change(func(s *state, now time.Time) error {
		m := s.Messages[job]
		switch {
		case m.Proof != "":
			return ErrStarted
		case s.Open == nil || s.Open.ID != turn:
			return ErrNotOpen
		}
		m.Actor = cmp.Or(actor, m.Actor)
		m.Turn, m.Sent, m.Conversation, m.Blocks, m.Inside, m.Pointed, m.At = turn, append(m.Sent, sent), s.Open.Conversation, blocks, true, "", now
		s.Messages[job] = m
		return nil
	})
	return sent, err
}

// NotIn records that the end of a job surely did not get into the conversation in the turn that Into has saved.
func (j *Journal) NotIn(job string) error {
	return j.change(func(s *state, _ time.Time) error {
		m := s.Messages[job]
		switch {
		case !m.into():
		case m.Went.IsZero() && m.Cancelled == nil:
			delete(s.Messages, job)
		default:
			m.Sent, m.Inside = m.Sent[:len(m.Sent)-1], false
			s.Messages[job] = m
		}
		return nil
	})
}

// Unfound gives the messages and the ends of jobs that went into a turn that ran, and that have no proof yet. NotIn and
// another conversation take one out. It also gives each message of a known writer of which only the end of its own turn
// is the proof: nobody may have found its place in the conversation, so that place may be without its writer.
func (j *Journal) Unfound() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var messages []string
	for id, m := range j.state.Messages {
		if m.Inside && m.Proof == "" || m.Proof != "" && m.Actor != "" {
			messages = append(messages, id)
		}
	}
	return messages
}

// Keep records that the program still has a message that went into a turn that is over, and gives it to the model with
// the next prompt. The conversation does not show the message, and Unread gives it all the same, until the next run.
func (j *Journal) Keep(message string) error {
	return j.change(func(s *state, _ time.Time) error {
		if m := s.Messages[message]; m.Inside && m.Proof == "" {
			m.Kept = true
			s.Messages[message] = m
		}
		return nil
	})
}

// Unread gives the messages of which Message says that they are unread, and those that Keep recorded. Only Seen and
// another conversation change that, and for one that Keep recorded and that has no proof, the next run. due says whether
// a turn is to start by itself that points to them: one of them had no such turn yet, and Halted does not hold it back.
func (j *Journal) Unread() (messages []string, due bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for id, m := range j.state.Messages {
		if j.state.unread(m) {
			messages, due = append(messages, id), due || m.Pointed == ""
		}
	}
	return messages, due && !j.state.Halted
}

// Halted says whether a turn ended with a person's stop, a full context or a refusal of the model, and since then no turn
// of a prompt that asked the model ended in another way, and no turn that asked the model was cancelled for an overdue
// call. A compaction, a turn that the program started itself and a turn that asked the model nothing, such as a command
// that the program answers itself, change nothing else: Claude Code can write a note about a dead job in one, and ask the
// model nothing. No turn for an unread message, for a lost job or for one about a cancelled call starts by itself then.
func (j *Journal) Halted() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state.Halted
}

// Seen records that the model answered a request that had the message.
func (j *Journal) Seen(message string) error {
	return j.change(func(s *state, _ time.Time) error {
		if m, known := s.Messages[message]; known {
			m.Inside, m.Cancelled = false, nil
			s.Messages[message] = m
		}
		return nil
	})
}

// Cancelled gives each message about a cancelled call that waits in the present conversation, the oldest first.
// EndTurn writes it, in one save with the end of the cancelled turn. It waits until the conversation shows it or its own
// turn completes, and again when the conversation is compacted before the model answered a request that had it.
func (j *Journal) Cancelled() []Cancelled {
	j.mu.Lock()
	defer j.mu.Unlock()
	var waiting []entry
	for _, m := range j.state.Messages {
		if m.Cancelled != nil && m.Proof == "" && m.Conversation == j.state.Conversation.ID {
			waiting = append(waiting, m)
		}
	}
	slices.SortFunc(waiting, func(a, b entry) int { return a.Since.Compare(b.Since) })
	var cancelled []Cancelled
	for _, m := range waiting {
		cancelled = append(cancelled, Cancelled{Message: m.Cancelled.Message, Overdue: m.Cancelled.Overdue, Calls: slices.Clone(m.Cancelled.Calls)})
	}
	return cancelled
}

// Shown records that the conversation shows the message that turn was started for. Together with the
// turn, that is the proof that the message has started. The turn can have ended before: after a
// restart, the launcher can find the message in the conversation. Shown refuses each other message
// with ErrOtherMessage.
func (j *Journal) Shown(turn, message string) error {
	return j.change(func(s *state, now time.Time) error {
		if m := s.Messages[message]; m.Turn == "" || m.Turn != turn {
			return ErrOtherMessage
		}
		s.prove(message, launcherwire.ProofTurn, turn, now)
		return nil
	})
}

// Read records that a model request of turn contained the message. That is a proof for each message,
// also for one that the journal does not know yet. A message keeps its first proof.
func (j *Journal) Read(turn, message string) error {
	return j.change(func(s *state, now time.Time) error {
		s.prove(message, launcherwire.ProofRead, turn, now)
		return nil
	})
}

// TakeBack records that these messages, the last ones of the conversation, are out of it again and never
// come in again. Each one counts as started, also one that the journal does not know. The launcher then
// owes nothing for a turn, because the last one went with them, and of the jobs that ended it holds only
// unsaid and each one whose message stays in the conversation.
func (j *Journal) TakeBack(messages []string, unsaid ...Held) error {
	return j.change(func(s *state, now time.Time) error {
		for _, message := range messages {
			s.prove(message, launcherwire.ProofTurn, cmp.Or(s.Messages[message].Turn, message), now)
			m := s.Messages[message]
			m.TakenBack, m.Inside, m.At = true, false, now
			s.Messages[message] = m
		}
		s.Held = slices.DeleteFunc(s.Held, func(held Held) bool {
			m := s.Messages[held.ID]
			return held.State != HeldRuns && (m.Proof == "" || m.TakenBack)
		})
		s.hold(unsaid)
		s.Told = slices.DeleteFunc(s.Told, func(told Told) bool { return told.In(messages) })
		s.Owed, s.Retry, s.Taking = nil, Retry{}, nil
		return nil
	})
}

// Take records that the launcher now asks the program to take these messages back, before it knows
// whether the program does. TakeBack ends that, and so does Take without messages.
func (j *Journal) Take(messages ...string) error {
	return j.change(func(s *state, _ time.Time) error {
		s.Taking = messages
		return nil
	})
}

// Taking gives the messages of the last Take that nothing ended.
func (j *Journal) Taking() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.state.Taking)
}

// WaitsSince gives the start of the turn that was open, or that was started for the message, when the
// launcher first recorded a message that has no proof yet. No earlier part of the conversation can
// show that message. It returns false for a message with a proof and for one that the journal does not
// know.
//
// A conversation keeps whole milliseconds. So the launcher answers for the message only in a later one,
// and what a plugin writes there after the answer is later than this time.
func (j *Journal) WaitsSince(message string) (time.Time, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	m := j.state.Messages[message]
	return m.Since, !m.Since.IsZero()
}

// Busy records that the launcher answers busy for the message, and gives the ID of the open turn for
// that answer. With no open turn it returns ErrNotOpen, and the launcher can start one.
func (j *Journal) Busy(message string) (string, error) {
	var open string
	err := j.change(func(s *state, now time.Time) error {
		if s.Open == nil {
			return ErrNotOpen
		}
		open = s.Open.ID
		s.Open.Busy = with(s.Open.Busy, message)
		if m := s.Messages[message]; m.Proof == "" {
			m.Deferred, m.Since, m.At = true, cmp.Or(m.Since, s.Open.Started), now
			s.Messages[message] = m
		}
		return nil
	})
	if !onDisk(err) {
		return "", err
	}
	return open, err
}

// Owe records a message of the launcher's own, which waits for a turn however long that takes. Its writer is
// the actor. A message that the journal knows stays as it is.
func (j *Journal) Owe(message, actor string) error {
	return j.change(func(s *state, now time.Time) error {
		if _, known := s.Messages[message]; !known {
			s.Messages[message] = entry{Actor: actor, Deferred: true, Own: true, Since: now, At: now}
		}
		return nil
	})
}

// Stop records that a person stopped the open turn, before the launcher sends the stop to the
// program. It holds back the message that the turn was started for, and each one that the launcher
// answered busy for or that an earlier stop held back, also when a turn of its own was interrupted
// since, unless the message has its proof. The same stop again changes nothing, so a message that
// came after the first one is not held back. Each message without a proof counts as dropped from then on.
func (j *Journal) Stop(turn string) error {
	return j.change(func(s *state, now time.Time) error {
		if s.Open == nil || s.Open.ID != turn {
			return ErrNotOpen
		}
		if s.Open.Stopped {
			return nil
		}
		s.Open.Stopped = true
		s.drop(true)
		for id, m := range s.Messages {
			if m.Proof == "" && !m.into() && (m.Turn == turn || m.Deferred) {
				m.Deferred, m.Stopped, m.At = true, true, now
				s.Messages[id] = m
			}
		}
		return nil
	})
}

// Settle records that the open turn was there when an earlier turn was stopped. It holds back no message.
func (j *Journal) Settle(turn string) error {
	return j.change(func(s *state, _ time.Time) error {
		if s.Open == nil || s.Open.ID != turn {
			return ErrNotOpen
		}
		s.Open.Settled = true
		return nil
	})
}

// Cancel records that the launcher cancels the open turn for a call that did not end, before it sends
// the cancel to the program. The first call counts. Nobody stopped the turn, so no message is held back,
// and a stop that a person saved before or after it counts more.
func (j *Journal) Cancel(turn string, call Overdue, open ...Call) error {
	call.Title = short(call.Title)
	return j.change(func(s *state, _ time.Time) error {
		if s.Open == nil || s.Open.ID != turn {
			return ErrNotOpen
		}
		if s.Open.Overdue == nil {
			s.Open.Overdue, s.Open.Calls = &call, cut(open)
		}
		return nil
	})
}

func (o *Overdue) copied() *Overdue {
	if o == nil {
		return nil
	}
	call := *o
	return &call
}

// EndTurn closes the open turn and adds its end, in one save. A turn with a saved stop ends as stopped, whatever
// reason the caller gives. So does one that Settle recorded, unless it completed: that was before the stop, so it frees
// no message that the stop holds. A turn that completed or was stopped clears the count
// of failed tries, a failed one adds to it, and an interrupted one leaves it.
//
// The same save changes what the launcher owes. An interrupted turn is owed, with the calls that had
// no answer, and so is a failed one with a new try. The debt ends when a turn that the launcher started
// completes or fails, when any turn is stopped or ends with CodeContextOverflow or CodeModelRefused, and
// with an end that has the key of a report or a wait. A turn that the program started itself settles
// nothing otherwise: the debt outlasts its end, and when it fails too, only the time of the new try
// changes. While Halted holds, such a turn is never owed, gets no new try and counts as no failed one. An interrupted
// turn that was cancelled for an overdue call is not owed: the message that Cancelled then gives takes up its work.
//
// None of this holds for a compaction, which has no work of the agent in it. It is never owed, and it
// settles a debt only with the key of a report or a wait, or with one of those two codes. It clears the
// count when it completed and nothing is owed, and otherwise leaves the count and the time of the new
// try as they were.
//
// Only a request to the model is work. The end of a turn that is still Unasked, and that a person did not stop, lifts
// no stop: Halted and each message that a stop holds stay as they are, also when the launcher cancelled the turn for an
// overdue call. When it completed or was interrupted, it settles
// no debt either, except with the key of a report or a wait, nothing is owed for it, and it counts as no try. So a death
// in a command that the program answers itself asks for no new try after a stop. When it failed, it is a failed turn
// like each other one. LastWork passes over such an end.
//
// Only an end that failed carries the error, the new try and the last try: EndTurn drops them from
// each other end, because the line to the daemon refuses them there.
//
// keys are the keys of all reports and waits whose files are there now. The end gets those that no
// earlier end got, and in the same save the journal keeps keys as the ones that it has given. So a key
// is in one end only, also after the journal has dropped that end, and a key that came between two
// turns is in the next end. The journal forgets a key that is not in keys. So a caller that cannot list
// the files does not end the turn.
//
// After a turn whose end has such a key there is no new try, and it is no last try either: the
// answer to that report or wait decides what follows. When ending asks for a new try, EndTurn records
// the end without it, and returns that end with ErrNoNewTry.
func (j *Journal) EndTurn(turn string, ending Ending, keys []string, calls ...Call) (End, error) {
	var end End
	var refused error
	err := j.change(func(s *state, now time.Time) error {
		if s.Open == nil || s.Open.ID != turn {
			return ErrNotOpen
		}
		open := s.Open
		if open.Stopped || open.Settled && ending.Reason != launcherwire.EndReasonCompleted {
			ending.Reason = launcherwire.EndReasonStopped
		}
		if ending.Reason != launcherwire.EndReasonFailed {
			ending.Error, ending.NextTry, ending.LastTry = TurnError{}, time.Time{}, false
		}
		if s.rests(open.Kind) {
			ending.NextTry = time.Time{}
		}
		var saved []string
		for _, key := range keys {
			if !slices.Contains(s.Given, key) {
				saved = append(saved, key)
			}
		}
		s.Given = slices.Clone(keys)
		if len(saved) > 0 {
			ending.LastTry = false
		}
		if !ending.NextTry.IsZero() && len(saved) > 0 {
			ending.NextTry = time.Time{}
			refused = ErrNoNewTry
		}
		number := s.Ended[open.Conversation] + 1
		s.Ended[open.Conversation] = number
		end = End{Turn: turn, Number: number, Conversation: open.Conversation, Run: open.Run, Ending: ending,
			At: now, Saved: saved, Compaction: open.Kind == KindCompact, Unasked: open.Unasked}
		if ending.Reason == launcherwire.EndReasonInterrupted && open.Kind != KindCompact {
			end.Overdue = open.Overdue
		}
		if open.Overdue != nil {
			calls = open.Calls
		}
		s.Ends = append(s.Ends, end)
		work := end.Work()
		switch {
		case ending.Reason == launcherwire.EndReasonCompleted:
			if !open.Settled && work {
				s.drop(false)
			}
		case ending.Error.Code == CodeContextOverflow, ending.Error.Code == CodeModelRefused:
			s.drop(true)
			s.Owed = nil
		case ending.Reason == launcherwire.EndReasonFailed && ending.NextTry.IsZero():
			if m, known := s.Messages[open.Message]; known {
				m.Dropped = true
				s.Messages[open.Message] = m
			}
		}
		s.ended(*open, ending.Reason, now)
		if end.Overdue != nil {
			s.tell(open.Conversation, Cancelled{Message: "cancelled-call/" + turn, Overdue: *end.Overdue, Calls: cut(calls)}, now)
		}
		switch {
		case work || ending.Reason == launcherwire.EndReasonFailed:
			s.owe(open.Kind, end, calls)
		case len(saved) > 0:
			s.Owed, s.Retry = nil, Retry{}
		}
		if open.Kind == KindWork && work || ending.halts() || end.Overdue != nil && work {
			s.Halted = ending.halts()
		}
		s.Open = nil
		return nil
	})
	if !onDisk(err) {
		return End{}, err
	}
	return end, errors.Join(refused, err)
}

// Owed gives what the launcher owes in the present conversation, or false when it owes nothing there.
func (j *Journal) Owed() (Debt, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	debt := j.state.Owed
	if debt == nil || debt.End.Conversation != j.state.Conversation.ID {
		return Debt{}, false
	}
	return debt.copied(), true
}

func (d Debt) copied() Debt {
	return Debt{End: copied([]End{d.End})[0], Calls: slices.Clone(d.Calls)}
}

// Given says whether an end already got the key of this report or wait, also after the journal has
// dropped that end. When a file is deleted before an end got its key, no end gets it.
func (j *Journal) Given(key string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Contains(j.state.Given, key)
}

// WorkedSince says whether the agent has worked since the turn whose end has the key of this report or wait: the turn
// that is open has asked the model, or a later end is one of Work. A compaction is no work. It is false for a key that
// no end has yet. When the journal has dropped the end with the key, only the open turn can say that it is true.
func (j *Journal) WorkedSince(key string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !slices.Contains(j.state.Given, key) {
		return false
	}
	if open := j.state.Open; open != nil && !open.Unasked && open.Kind != KindCompact {
		return true
	}
	saved := slices.IndexFunc(j.state.Ends, func(end End) bool { return slices.Contains(end.Saved, key) })
	return saved >= 0 && slices.ContainsFunc(j.state.Ends[saved+1:], func(end End) bool { return end.Work() && !end.Compaction })
}

// Confirm records that the daemon has confirmed the end of turn, and can come again. The journal
// keeps at most 1,000 confirmed ends. The oldest go first, but not the newest end of the present
// conversation and the one that LastWork gives, which are among the 1,000. Confirm returns ErrUnknownTurn for a
// turn that has not ended, and for one whose confirmed end the journal has dropped.
func (j *Journal) Confirm(turn string) error {
	return j.change(func(s *state, _ time.Time) error {
		i := slices.IndexFunc(s.Ends, func(end End) bool { return end.Turn == turn })
		if i < 0 {
			return ErrUnknownTurn
		}
		s.Ends[i].Confirmed = true
		surplus := -confirmedEnds
		for _, end := range s.Ends {
			if end.Confirmed {
				surplus++
			}
		}
		newest := s.newest()
		s.Ends = slices.DeleteFunc(s.Ends, func(end End) bool {
			if !end.Confirmed || surplus <= 0 || slices.Contains(newest, end.Turn) {
				return false
			}
			surplus--
			return true
		})
		return nil
	})
}

// Unconfirmed gives the ends that the daemon has not confirmed, oldest first. The journal never
// drops one of them.
func (j *Journal) Unconfirmed() []End {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.DeleteFunc(copied(j.state.Ends), func(end End) bool { return end.Confirmed })
}

// LastEnd gives the end of the newest turn of the present conversation, or false when that
// conversation has no end or the journal has dropped the newest one.
func (j *Journal) LastEnd() (End, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	end, known := j.state.lastEnd()
	return copied([]End{end})[0], known
}

// LastWork gives the newest end of the present conversation that is work of the agent, or false when there is none: the
// program asked the model in its turn, or a person stopped it. So after a stop and then /context, it is the end of the
// stopped turn. The journal keeps this end as it keeps the newest one.
func (j *Journal) LastWork() (End, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	end, known := j.state.lastWork()
	return copied([]End{end})[0], known
}

// LastTry gives the newest end of the present conversation that asked the model or failed, or false when there is none:
// the end that the count of failed tries in Retry belongs to. A turn that asked the model nothing and did not fail, such
// as /usage between two tries, is not one, and neither is a failed command or compaction, which raises no count. The
// journal keeps this end as it keeps the newest one.
func (j *Journal) LastTry() (End, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	end, known := j.state.lastTry()
	return copied([]End{end})[0], known
}

// End is the end of that turn, while the journal keeps it.
func (j *Journal) End(turn string) (End, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	i := slices.IndexFunc(j.state.Ends, func(end End) bool { return end.Turn == turn })
	if i < 0 {
		return End{}, false
	}
	return copied(j.state.Ends[i : i+1])[0], true
}

// EndsAfter gives the ends of the present conversation after the end of turn, oldest first. known is
// false when the journal does not have the end of turn, when that end is one of an earlier
// conversation, or when the journal has dropped a later end: the gap of the launcher's contract.
func (j *Journal) EndsAfter(turn string) (later []End, known bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	conversation := j.state.Conversation.ID
	i := slices.IndexFunc(j.state.Ends, func(end End) bool { return end.Turn == turn })
	if i < 0 || j.state.Ends[i].Conversation != conversation {
		return nil, false
	}
	for _, end := range j.state.Ends[i+1:] {
		if end.Conversation == conversation {
			later = append(later, end)
		}
	}
	if j.state.Ended[conversation]-j.state.Ends[i].Number != uint64(len(later)) {
		return nil, false
	}
	return copied(later), true
}

// Message gives what the journal knows of the message with this ID.
func (j *Journal) Message(id string) Message {
	j.mu.Lock()
	defer j.mu.Unlock()
	m, known := j.state.Messages[id]
	message := Message{State: MessageOwed, Turn: m.Turn, Actor: m.Actor, Sent: slices.Clone(m.Sent), Conversation: m.Conversation, Went: m.Went}
	switch {
	case !known:
		return Message{}
	case m.Proof != "":
		message.State, message.Turn, message.Proof, message.Unread, message.TakenBack = MessageStarted, m.ProofTurn, m.Proof, m.Inside, m.TakenBack
		return message
	case m.into() && m.Went.IsZero():
		message.State, message.Went = MessageUnknown, m.At
		return message
	case m.Stopped:
		message.State = MessageStopped
	}
	message.Dropped, message.Alone, message.Lost = m.Dropped, m.Alone, m.Lost
	return message
}

// Retry gives the failed tries in a row and the next one, or false when there are none.
func (j *Journal) Retry() (Retry, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state.Retry, j.state.Retry.Failures > 0
}

func copied(ends []End) []End {
	ends = slices.Clone(ends)
	for i := range ends {
		ends[i].Saved, ends[i].Launches = slices.Clone(ends[i].Saved), slices.Clone(ends[i].Launches)
		ends[i].Overdue = ends[i].Overdue.copied()
		if retryable := ends[i].Error.Retryable; retryable != nil {
			value := *retryable
			ends[i].Error.Retryable = &value
		}
		if ends[i].Silent != nil {
			ends[i].Silent = new(*ends[i].Silent)
		}
	}
	return ends
}

func with(list []string, item string) []string {
	if slices.Contains(list, item) {
		return list
	}
	return append(list, item)
}

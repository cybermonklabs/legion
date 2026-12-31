// Package agentrun runs one agent program over ACP, the protocol between a client and an agent
// program. One turn is one prompt and its answer.
//
// The runner is the program's client. It opens the agent's conversation, starts and stops its turns,
// answers the Envoy plugin and the dispatch command on one Unix socket (package launcherwire), and
// tells the daemon how each turn ended. The launcher, the program, the daemon and the network can
// each end at any moment. What must survive that is in the agent's journal and in the directory of
// its saved requests, and the runner saves it there before it acts on it.
//
// A stop ends the turn that it names and no other, with one exception: ACP's session/cancel names the
// conversation and not the turn, so when the named turn ends by itself in the same instant and the
// program then starts a turn of its own, the stop can end that one, which then ends as completed and is
// not continued.
//
// The runner knows no pod, no pane and no connection to the daemon: the caller brings a Host and a
// Daemon. What differs between agent programs is in one Program each, such as package claudecode.
package agentrun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	retryDelay   = 5 * time.Second
	killTimeout  = 10 * time.Second
	closeTimeout = 10 * time.Second
)

// Run runs the agent until ctx or the program ends, and returns when no process of the program is
// left. It returns nil after the end of ctx, which is the order to end the agent. It returns
// ErrProgramEnded when the program ended by itself, and does not start it again. Each other error is
// from before the first call of Daemon.Changed: the agent did not start. It is journal.ErrInUse when
// another launcher runs this agent. That one keeps its socket and its program.
//
// When the program ended by itself, Run returns only after each report that the agent saved has its
// final answer, however long that takes: the next agent would do the work of such a report again. The
// end of ctx also ends that wait, because Dispatch must not hold back an order to end the agent.
//
// When the journal could not be saved in time, the error also says of how many turns it lacks the end,
// and Run returns that error after the end of ctx too. The next run ends the turn whose start is in the
// journal as interrupted, and knows nothing of the others.
//
// Before Run, the caller has ended every process of the program from an earlier run. One that still
// lives can write its prompt into the conversation after the runner has looked for it, and then the
// message of that prompt is there twice.
//
// The socket listens before the program starts, and answers not-open until the conversation is open.
func Run(ctx context.Context, settings Settings, program Program, host Host, daemon Daemon) error {
	return run(ctx, settings, program, host, daemon, func() (net.Listener, error) {
		if err := os.Remove(settings.Socket); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove the old socket: %w", err)
		}
		listener, err := net.Listen("unix", settings.Socket)
		if err != nil {
			return nil, fmt.Errorf("listen for the agent: %w", err)
		}
		return listener, nil
	}, time.Now)
}

// SendSaved gives the daemon the reports that an agent left on the disk when it ended, again until each has
// its final answer, and the ends of its turns, again until the daemon has taken each. It needs only Journal,
// Saved and Log of the settings, and daemon gets the run that the agent was in. The journal has one owner, so
// no Run of the same agent may go on beside it.
func SendSaved(ctx context.Context, settings Settings, daemon func(run string) (Daemon, error)) error {
	kept, closeJournal, err := openJournal(settings, time.Now)
	if err != nil {
		return err
	}
	defer closeJournal()
	r := newRunner(settings, kept)
	owes := func() bool { return r.owesReport() || len(kept.Unconfirmed()) > 0 }
	if !owes() {
		return nil
	}
	if r.daemon, err = daemon(kept.Run()); err != nil {
		return err
	}
	r.tellReports(ctx, owes)
	return ctx.Err()
}

func openJournal(settings Settings, now func() time.Time) (kept *journal.Journal, closeJournal func(), err error) {
	if kept, err = journal.Open(settings.Journal, now); err != nil {
		return nil, nil, err
	}
	if !kept.Locked() {
		settings.Log.Warn("the file system has no locks, so nothing keeps a second launcher away from the journal", "journal", settings.Journal)
	}
	return kept, func() {
		if err := kept.Close(); err != nil {
			settings.Log.Error("the journal did not close", "error", err)
		}
	}, nil
}

func newRunner(settings Settings, kept *journal.Journal) *runner {
	return &runner{
		settings: settings,
		log:      settings.Log,
		journal:  kept,
		changed:  make(chan struct{}),
		unshown:  make(map[string]*turn),
		untaken:  make(map[string]bool),
		passed:   make(map[string]bool),
		gotAt:    make(map[string]time.Time),
		poked:    make(chan struct{}, 1),
		lost:     make(chan error, 1),
	}
}

func run(ctx context.Context, settings Settings, program Program, host Host, daemon Daemon, listen func() (net.Listener, error), now func() time.Time) error {
	kept, closeJournal, err := openJournal(settings, now)
	if err != nil {
		return err
	}
	defer closeJournal()
	listener, err := listen()
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	if err := os.Mkdir(settings.Saved, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("make the directory of the saved requests: %w", err)
	}
	if err := syncDirectory(filepath.Dir(settings.Saved)); err != nil {
		return fmt.Errorf("sync the directory above the saved requests: %w", err)
	}
	r := newRunner(settings, kept)
	r.program, r.host, r.daemon = program, host, daemon
	err = r.run(ctx, listener)
	return errors.Join(err, r.unsaved())
}

type runner struct {
	settings Settings
	program  Program
	host     Host
	daemon   Daemon
	log      *slog.Logger
	journal  *journal.Journal
	life     context.Context
	poked    chan struct{}
	lost     chan error
	prompts  sync.WaitGroup
	watchers sync.WaitGroup

	reading sync.Mutex
	sending sync.Mutex
	telling sync.Mutex

	mu           sync.Mutex
	changed      chan struct{}
	conversation string
	session      *acpclient.Session
	calls        calls
	owed         string
	closing      bool
	turn         *turn
	queue        []*turn
	work         *turn
	unread       []*turn
	deaf         bool
	failed       *turn
	ended        []journal.End
	lostWork     bool
	unshown      map[string]*turn
	untaken      map[string]bool
	passed       map[string]bool
	gotAt        map[string]time.Time
}

func (r *runner) run(ctx context.Context, listener net.Listener) error {
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	r.life = life
	defer r.watchers.Wait()
	var work sync.WaitGroup
	defer work.Wait()
	defer func() { _ = listener.Close() }()
	defer end()

	if err := r.recover(ctx); err != nil {
		return err
	}
	telling, stopTelling := context.WithCancel(life)
	defer stopTelling()
	work.Go(func() { r.tell(telling) })
	work.Go(func() { r.serve(life, listener) })
	work.Go(func() { r.tryAgain(life) })
	work.Go(func() { r.tellRefusals(life) })
	work.Go(func() { r.keep(life) })

	process, conn, exited, err := r.start(ctx)
	ran := err == nil
	if ran {
		err = r.watch(ctx, conn, exited)
	}

	r.mu.Lock()
	r.closing = true
	r.notify()
	r.mu.Unlock()
	if process != nil {
		r.kill(process)
	}
	if conn != nil {
		_ = conn.Close()
	}
	stopTelling()
	time.AfterFunc(closeTimeout, end)
	r.prompts.Wait()
	r.interrupt()
	r.caughtUp(life)
	r.tellOnce(life)
	if ran {
		r.tellReports(ctx, r.owesReport)
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (r *runner) tellReports(ctx context.Context, owes func() bool) {
	for failures := 1; owes(); failures++ {
		if backoff.Sleep(ctx, backoff.Wait(retryDelay, failures)) != nil {
			return
		}
		r.tellOnce(ctx)
		r.telling.Lock()
		r.passRefusalsOn(ctx)
		r.telling.Unlock()
	}
}

func (r *runner) owesReport() bool {
	r.telling.Lock()
	defer r.telling.Unlock()
	requests, all := r.savedRequests()
	counts := counted(requests)
	return !all || slices.ContainsFunc(requests, func(saved savedRequest) bool {
		_, wait := saved.request.(launcherwire.SavedWait)
		return !wait && !saved.answered || r.unheard(saved, counts)
	})
}

func (r *runner) recover(ctx context.Context) error {
	debt, _ := r.journal.Owed()
	for _, open := range debt.Calls {
		r.calls = append(r.calls, call{id: acp.ToolCallId(open.ID), title: open.Title, owed: true})
	}
	if open, found := r.journal.OpenTurn(); found {
		r.turn = &turn{
			id:           open.ID,
			conversation: open.Conversation,
			kind:         open.Kind,
			message:      open.Message,
			started:      open.Started,
			shown:        r.journal.Message(open.Message).State == journal.MessageStarted,
			ending:       &journal.Ending{Reason: launcherwire.EndReasonInterrupted},
			done:         make(chan struct{}),
		}
		r.catchUp(ctx)
	}
	debt, _ = r.journal.Owed()
	if debt.End.Reason == launcherwire.EndReasonInterrupted && debt.End.Conversation == r.settings.Conversation {
		r.owed = debt.End.Turn
	} else {
		r.calls = nil
	}
	r.lostWork = r.journal.LostWork(r.settings.Conversation)
	if err := r.failure(r.journal.ClearLaunch()); err != nil {
		return err
	}
	if made := r.settings.NewWorkspace; !made.IsZero() {
		if err := r.failure(r.journal.SetWorkspace(r.settings.Conversation, made)); err != nil {
			return err
		}
	}
	return r.failure(r.journal.NewRun(r.settings.Run))
}

func (r *runner) owes() bool {
	debt, owed := r.journal.Owed()
	return owed && debt.End.Turn == r.owed
}

func (r *runner) failure(err error) error {
	if !errors.Is(err, journal.ErrNotSynced) {
		return err
	}
	r.log.Error("a change of the journal counts, and only the sync of its directory failed", "error", err)
	return nil
}

func (r *runner) start(ctx context.Context) (Process, *acpclient.Conn, <-chan error, error) {
	kind, directory := r.program.Skills()
	if err := r.host.Run(ctx, Command{
		Argv:        []string{r.settings.SkillInstaller, "--role", r.settings.RoleType, "--host", kind, "--target", directory},
		Environment: r.settings.Environment,
		Directory:   r.settings.Directory,
	}); err != nil {
		return nil, nil, nil, fmt.Errorf("install the skills of the role: %w", err)
	}
	process, err := r.host.Start(ctx, r.program.Command())
	if err != nil {
		return nil, nil, nil, fmt.Errorf("start the agent program: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- process.Wait() }()

	conn, err := acpclient.Connect(ctx, process, acpclient.Options{
		Client:       acp.Implementation{Name: "legion", Version: "1"},
		Capabilities: acp.ClientCapabilities{Session: &acp.ClientSessionCapabilities{Compaction: &acp.CompactionCapabilities{}}},
		Handler:      handler{r},
		Log:          r.log,
	})
	if err != nil {
		return process, nil, exited, fmt.Errorf("connect to the agent program: %w", err)
	}
	return process, conn, exited, r.open(ctx, conn)
}

func (r *runner) open(ctx context.Context, conn *acpclient.Conn) error {
	session, err := r.program.Open(ctx, conn, r.settings.Conversation, r.owes())
	if err != nil {
		return fmt.Errorf("open the conversation %q: %w", r.settings.Conversation, err)
	}
	opened := journal.Conversation{ID: string(session.ID()), Directory: r.settings.Directory}
	if known, _ := r.journal.Conversation(); opened != known {
		if err := r.failure(r.journal.SetConversation(opened)); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.session, r.conversation = session, opened.ID
	r.daemon.Opened(r)
	for i := range r.calls {
		r.calls[i].owed = r.owes()
	}
	if !r.owes() || !r.free() {
		r.announce()
	}
	return r.goOn()
}

func (r *runner) goOn() error {
	if r.session == nil || r.closing || !r.free() {
		return nil
	}
	if r.owes() {
		return r.begin(journal.KindWork, "", interruptedPrompt(r.calls.open(), r.hasTask()))
	}
	if _, owed := r.journal.Owed(); r.lostWork && !owed {
		return r.begin(journal.KindWork, "", lostWorkPrompt(r.hasTask()))
	}
	return nil
}

func (r *runner) hasTask() bool { return r.settings.Agent.Issue != "" }

func (r *runner) watch(ctx context.Context, conn *acpclient.Conn, exited <-chan error) error {
	select {
	case <-ctx.Done():
		return nil
	case <-conn.Done():
		return fmt.Errorf("%w: %w", ErrProgramEnded, conn.Err())
	case err := <-r.lost:
		return fmt.Errorf("%w: %w", ErrProgramEnded, err)
	case err := <-exited:
		if err != nil {
			return fmt.Errorf("%w: %w", ErrProgramEnded, err)
		}
		return ErrProgramEnded
	}
}

func (r *runner) gone(reason error) {
	select {
	case r.lost <- cmp.Or(reason, errors.New("it no longer holds the conversation")):
	default:
	}
}

func (r *runner) kill(process Process) {
	for failures := 1; ; failures++ {
		attempt, done := context.WithTimeout(r.life, killTimeout)
		err := process.End(attempt)
		done()
		if err == nil {
			break
		}
		r.log.Error("a process of the agent program is still there", "error", err)
		_ = backoff.Sleep(r.life, backoff.Wait(time.Second, failures))
	}
	if err := process.Close(); err != nil {
		r.log.Debug("close the pipes of the agent program", "error", err)
	}
}

func (r *runner) notify() {
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *runner) announce() {
	r.notify()
	if r.conversation == "" {
		return
	}
	state := State{Conversation: r.conversation}
	if r.turn != nil {
		state.Turn = r.turn.id
	}
	if last, found := r.journal.LastEnd(); found {
		state.Ended = last.Turn
	}
	r.daemon.Changed(state)
}

func (r *runner) current() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conversation
}

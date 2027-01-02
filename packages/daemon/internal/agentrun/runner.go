// Package agentrun runs one agent program over ACP, the protocol between a client and an agent
// program. One turn is one prompt and its answer.
//
// The runner is the program's client. It opens the agent's conversation, starts and stops its turns,
// answers the Envoy plugin and the dispatch command on one Unix socket (package launcherwire), and
// tells the daemon how each turn ended. More ACP clients join the conversation on a socket of their
// own (package acphub). The launcher, the program, the daemon and the network can
// each end at any moment. What must survive that is in the agent's journal and in the directory of
// its saved requests, and the runner saves it there before it acts on it.
//
// A stop ends the turn that it names, and all that the program had or waited to do at that moment. ACP's
// session/cancel names the conversation and not the turn, so when the program starts a turn of its own in
// the same instant, the stop can cut off that one too.
//
// The runner knows no pod, no pane and no connection to the daemon: the caller brings a Host and a
// Daemon. What differs between agent programs is in one Program each, such as package claudecode.
package agentrun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

const (
	retryDelay   = 5 * time.Second
	killTimeout  = 20 * time.Second // more than the launcher gives a program to end by itself
	drainTimeout = 2 * time.Second
	closeTimeout = 10 * time.Second
	savedTimeout = 4 * time.Second
	leaveTimeout = 5 * time.Second

	commandTry = time.Minute
)

// Run runs the agent until ctx or the program ends, and returns when no process of the program is
// left. It returns nil after the end of ctx, which is the order to end the agent. It returns
// ErrProgramEnded when the program ended by itself, and does not start it again. Each other error is
// from before the first call of Daemon.Changed: the agent did not start. It is journal.ErrInUse when
// another launcher runs this agent. That one keeps its socket and its program.
//
// When the program ended by itself, Run returns only after Dispatch has answered each report that the agent
// saved, however long that takes: the next agent would do the work of such a report again. The end of ctx
// also ends that wait, because Dispatch must not hold back an order to end the agent.
//
// When the journal could not be saved in time, the error also says of how many turns it lacks the end,
// and Run returns that error after the end of ctx too. The next run ends the turn whose start is in the
// journal as interrupted, and knows nothing of the others.
//
// Before Run, the caller has ended every process of the program from an earlier run. One that still
// lives can write its prompt into the conversation after the runner has looked for it, and then the
// message of that prompt is there twice.
//
// The agent's socket listens before the program starts, and answers not-open until the conversation is
// open. The socket of the clients also listens then, and answers when the conversation is open. Both
// files stay after Run: the caller removes the agent's with the directory of the start, and the next Run
// replaces the clients'.
func Run(ctx context.Context, settings Settings, program Program, host Host, daemon Daemon, dispatch Dispatch) error {
	return run(ctx, settings, program, host, daemon, dispatch, func(socket string) (net.Listener, error) {
		if err := rolefile.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("remove the old socket: %w", err)
		}
		listener, err := net.Listen("unix", socket)
		if err != nil {
			return nil, fmt.Errorf("listen for the agent and its clients: %w", err)
		}
		listener.(*net.UnixListener).SetUnlinkOnClose(false)
		return listener, nil
	}, time.Now)
}

// SendSaved sends the reports and waits that an agent left on the disk when it ended, again until each has its
// final answer or its login is gone, or the wait is over. It gives the daemon the ends of its turns, again until
// it has taken each. It needs only Journal, Saved, LoginMade and Log of the settings, and daemon gets the run that
// the agent was in. The journal has one owner, so no Run of the same agent may go on beside it.
func SendSaved(ctx context.Context, settings Settings, daemon func(run string) (Daemon, error), dispatch Dispatch) error {
	kept, closeJournal, err := openJournal(settings, time.Now)
	r := newRunner(settings, kept)
	r.dispatch, r.closing = dispatch, true
	r.programEnded.Store(true)
	owes := func() bool { return r.waits(savedRequest.unsent) || len(kept.Unconfirmed()) > 0 }
	if err == nil {
		defer closeJournal()
		if !owes() {
			return nil
		}
		r.daemon, err = daemon(kept.Run())
	}
	if err != nil { // The disk can refuse the journal a write, or have lost it. The reports do not need it.
		r.forwardSaved(ctx, false)
		again(ctx, func() bool { return r.waits(savedRequest.unsent) }, func() { r.forwardSaved(ctx, false) })
		return err
	}
	r.tellOnce(ctx)
	again(ctx, owes, func() { r.tellOnce(ctx) })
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
		steps:    1,
		unshown:  make(map[string]*turn),
		inserted: make(map[string]bool),
		gave:     make(map[string]*turn),
		messages: make(map[string]*message),
		late:     make(map[string]bool),
		copies:   make(map[string]*acpclient.Session),
		writers:  make(map[part]written),
		texts:    make(map[string]written),
		saved:    make(map[string]bool),
		gotAt:    make(map[string]time.Time),
		newest:   make(map[string]uint64),
		poked:    make(chan struct{}, 1),
		lost:     make(chan error, 1),
	}
}

func run(ctx context.Context, settings Settings, program Program, host Host, daemon Daemon, dispatch Dispatch, listen func(socket string) (net.Listener, error), now func() time.Time) error {
	kept, closeJournal, err := openJournal(settings, now)
	if err != nil {
		return err
	}
	defer closeJournal()
	listener, err := listen(settings.Socket)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	var clients net.Listener = nobody{}
	if settings.Clients != "" {
		if clients, err = listen(settings.Clients); err != nil {
			return err
		}
	}
	defer func() { _ = clients.Close() }()
	if err := makeSaved(settings.Saved); err != nil {
		return err
	}
	r := newRunner(settings, kept)
	r.program, r.host, r.daemon, r.dispatch = program, host, daemon, dispatch
	r.readWriters()
	if err := r.readShells(); err != nil {
		return fmt.Errorf("read which shell commands ran: %w", err)
	}
	if taking := kept.Taking(); len(taking) > 0 {
		r.items = r.unsaidAfter(taking)
		if err := r.takeBack(taking); err != nil {
			return fmt.Errorf("save which messages were being taken back: %w", err)
		}
		r.items = nil
	}
	if err := r.completeProofs(); err != nil {
		return err
	}
	if err := r.cutTurn(); err != nil {
		return err
	}
	if err := r.newWorkspace(); err != nil {
		return err
	}
	r.hub = acphub.New(filepath.Dir(settings.Journal), asked{r}, settings.Log)
	if held, known := kept.Conversation(); known && held.ID == settings.Conversation {
		r.findEarlier()
		r.items = r.heldItems()
	}
	err = r.run(ctx, listener, clients)
	return errors.Join(err, r.unsaved())
}

type runner struct {
	settings Settings
	program  Program
	host     Host
	daemon   Daemon
	dispatch Dispatch
	log      *slog.Logger
	journal  *journal.Journal
	hub      *acphub.Hub
	life     context.Context
	poked    chan struct{}
	lost     chan error
	prompts  sync.WaitGroup
	watchers sync.WaitGroup

	reading sync.Mutex
	sending sync.Mutex
	telling sync.Mutex
	setting sync.Mutex

	tries sync.Map

	mu           sync.Mutex
	changed      chan struct{}
	conversation string
	session      *acpclient.Session
	calls        calls
	moved        time.Time
	owed         string
	anew         bool
	reopened     bool
	left         journal.Launch // the one that the earlier run left open
	waiting      []journal.Launch
	newest       map[string]uint64 // the newest launch of each attempt
	endsUnsent   bool
	programEnded atomic.Bool // A second closing, which needs no lock.
	closing      bool
	gate         gate
	turn         *turn
	steps        int
	queue        []*turn
	work         *turn
	unread       []*turn
	deaf         bool
	steering     int
	rewinding    bool
	failed       *turn
	ended        []journal.End
	unshown      map[string]*turn
	writers      map[part]written
	texts        map[string]written
	saved        map[string]bool
	played       part
	unnamed      []acpclient.Update // one message of the saved conversation, until the next update says which one it is
	sentAt       map[string]string  // what Renamer.SentAt gave, which only the program's updates read
	items        []*item
	inserted     map[string]bool
	commands     map[string]bool
	messages     map[string]*message
	late         map[string]bool // the messages of the program's queue that came into the conversation after their turn
	copies       map[string]*acpclient.Session
	shells       []*shellRun
	shell        *shellRun
	serving      context.Context
	running      []journal.Held
	listed       []journal.Held
	cancelled    []journal.Held
	cut          []journal.Held
	dead         bool
	gotAt        map[string]time.Time
	gave         map[string]*turn
	halted       bool
}

func (r *runner) run(ctx context.Context, listener, clients net.Listener) error {
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	r.life = life
	var closing context.CancelFunc
	r.serving, closing = context.WithCancel(life)
	defer closing()
	defer r.watchers.Wait()
	var work sync.WaitGroup
	defer work.Wait()
	defer func() { _ = listener.Close() }()
	defer func() { _ = clients.Close() }()
	defer end()
	left := make(chan struct{})
	work.Go(func() {
		defer close(left)
		r.hub.Serve(life, clients)
	})

	if err := r.recover(ctx); err != nil {
		return err
	}
	r.takeUp()
	telling, stopTelling := context.WithCancel(life)
	defer stopTelling()
	work.Go(func() { r.tell(telling) })
	work.Go(func() { r.serve(life, listener) })
	work.Go(func() { r.tryAgain(life) })
	work.Go(func() { r.insert(life) })
	work.Go(func() { r.readUnread(life) })
	work.Go(func() { r.tellRefusals(life) })
	work.Go(func() { r.keep(life) })
	work.Go(func() { r.watchCalls(life) })

	process, conn, exited, err := r.start(ctx)
	ran := err == nil
	if ran {
		work.Go(func() { r.ask(conn, r.session) })
		err = r.watch(ctx, conn, exited)
	}

	r.mu.Lock()
	r.closing = true
	r.programEnded.Store(true)
	r.notify()
	r.mu.Unlock()
	closing()
	if process != nil {
		r.kill(process, conn)
	}
	if conn != nil {
		_ = conn.Close()
	}
	stopTelling()
	time.AfterFunc(closeTimeout, end)
	r.prompts.Wait()
	r.interrupt()
	saved, stopWaiting := context.WithTimeout(life, savedTimeout)
	defer stopWaiting()
	r.caughtUp(saved)
	r.letGo(ctx, clients)
	leave := time.After(leaveTimeout)
	r.caughtUp(life)
	r.tellOnce(life)
	if ran {
		again(ctx, func() bool { return r.waits(savedRequest.undecided) }, func() { r.tellOnce(ctx) })
	}
	select {
	case <-left:
	case <-leave:
	}
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (r *runner) letGo(ctx context.Context, clients net.Listener) {
	reason := legionacp.EndedProgram
	if ctx.Err() != nil {
		reason = legionacp.EndedStopped
	}
	r.hub.Close(reason)
	_ = clients.Close()
}

func again(ctx context.Context, owes func() bool, try func()) {
	for failures := 1; owes(); failures++ {
		if backoff.Sleep(ctx, backoff.Wait(retryDelay, failures)) != nil {
			return
		}
		try()
	}
}

func (r *runner) waits(is func(savedRequest) bool) bool {
	r.telling.Lock()
	defer r.telling.Unlock()
	requests, all := r.savedRequests()
	return !all || slices.ContainsFunc(requests, is)
}

func (r *runner) recover(ctx context.Context) error {
	debt, _ := r.journal.Owed()
	r.calls = owedCalls(debt.Calls)
	if open, found := r.journal.OpenTurn(); found {
		r.turn = &turn{
			id:           open.ID,
			conversation: open.Conversation,
			kind:         open.Kind,
			message:      open.Message,
			started:      open.Started,
			shown:        r.journal.Message(open.Message).State == journal.MessageStarted,
			ending:       &journal.Ending{Reason: launcherwire.EndReasonInterrupted},
			told:         true,
			done:         make(chan struct{}),
		}
		r.catchUp(ctx)
	}
	stopped := r.settings.Stopped != nil && r.settings.Stopped(r.journal.Run())
	if stopped {
		if err := r.failure(r.journal.StopWork()); err != nil {
			return err
		}
		r.items = slices.DeleteFunc(r.items, func(it *item) bool { return it.cancelled || r.asksLater(it) })
		r.anew, r.waiting = false, nil
	}
	debt, _ = r.journal.Owed()
	if debt.End.Reason == launcherwire.EndReasonInterrupted && debt.End.Conversation == r.settings.Conversation {
		r.owed, r.calls = debt.End.Turn, owedCalls(debt.Calls)
	} else {
		r.calls = nil
	}
	if state, err := r.taskState(); err != nil {
		r.log.Error("nobody knows which task the earlier run left", "file", launcherwire.TaskFile, "error", err)
	} else if task, started := taskLaunch(state); started && !stopped {
		r.anew, r.left, r.newest[task.Attempt] = true, task, max(task.Number, r.newest[task.Attempt])
	}
	if err := rolefile.Remove(filepath.Join(r.settings.Saved, launcherwire.TaskFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the task of the earlier start: %w", err)
	}
	return r.failure(r.journal.NewRun(r.settings.Run))
}

func (r *runner) interrupted() bool {
	debt, owed := r.journal.Owed()
	return owed && debt.End.Turn == r.owed
}

func (r *runner) owes() bool { return r.interrupted() || r.cancelledWaits() }

func (r *runner) failure(err error) error {
	if !errors.Is(err, journal.ErrNotSynced) {
		return err
	}
	r.log.Error("a change of the journal counts, and only the sync of its directory failed", "error", err)
	return nil
}

func (r *runner) start(ctx context.Context) (Process, *acpclient.Conn, <-chan error, error) {
	if r.settings.SkillInstaller != "" {
		kind, directory := r.program.Skills()
		if err := r.host.Run(ctx, Command{
			Argv:        []string{r.settings.SkillInstaller, "--role", r.settings.RoleType, "--host", kind, "--target", directory},
			Environment: r.settings.Environment,
			Directory:   r.settings.Directory,
		}); err != nil {
			return nil, nil, nil, fmt.Errorf("install the skills of the role: %w", err)
		}
	}
	process, err := r.host.Start(ctx, r.program.Command())
	if err != nil {
		return nil, nil, nil, fmt.Errorf("start the agent program: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- process.Wait() }()

	capabilities := r.program.Capabilities()
	capabilities.Session = &acp.ClientSessionCapabilities{Compaction: &acp.CompactionCapabilities{}}
	conn, err := acpclient.Connect(ctx, process, acpclient.Options{
		Client:       acp.Implementation{Name: "legion", Version: "1"},
		Capabilities: capabilities,
		Cursors:      true,
		Handler:      handler{r},
		Log:          r.log,
	})
	if err != nil {
		return process, nil, exited, fmt.Errorf("connect to the agent program: %w", err)
	}
	if agent := conn.Agent(); string(agent.Meta[legionacp.KeyMessageID]) != "true" {
		about := cmp.Or(agent.AgentInfo, &acp.Implementation{Name: "the adapter"})
		return process, conn, exited, fmt.Errorf("%s %s: %w", about.Name, about.Version, ErrNoMessageID)
	}
	return process, conn, exited, r.open(ctx, conn)
}

func (r *runner) open(ctx context.Context, conn *acpclient.Conn) error {
	r.findWriters(r.settings.Conversation)
	leftOut := r.leftOut()
	session, err := r.program.Open(ctx, conn, r.settings.Conversation)
	if err != nil {
		return fmt.Errorf("open the conversation %q: %w", r.settings.Conversation, err)
	}
	opened := journal.Conversation{ID: string(session.ID()), Directory: r.settings.Directory}
	known, _ := r.journal.Conversation()
	opened.New = r.settings.Conversation == "" || known.New && known.ID == opened.ID
	if opened != known {
		if err := r.failure(r.journal.SetConversation(opened)); err != nil {
			return err
		}
	}
	if err := r.chooseAgain(ctx, session); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.playUnnamed("")
	r.session, r.conversation, r.reopened = session, opened.ID, true
	r.addCancelled()
	r.daemon.Opened(r)
	r.hub.Open(opened.ID, r.agent(conn), r.withoutPlan(session.ConfigOptions()), sourcesOf(opened))
	r.loseShells()
	switch {
	case r.interrupted():
		r.calls.add(leftOut)
		for i := range r.calls {
			r.calls[i].owed = true
		}
	case r.work == nil || r.work.resulted:
		r.calls = nil
	}
	if !r.owes() || !r.free() {
		r.announce()
	}
	return r.goOn()
}

func (r *runner) leftOut() []journal.Call {
	program, keeps := r.program.(Unanswerer)
	r.mu.Lock()
	interrupted := r.interrupted()
	r.mu.Unlock()
	if !keeps || !interrupted {
		return nil
	}
	open, err := program.Unanswered(r.settings.Conversation)
	if err != nil {
		r.log.Error("nobody can read which tool calls of the interrupted turn have no answer", "error", err)
	}
	return open
}

func (r *runner) goOn() error {
	if r.session == nil || r.closing || !r.free() || !r.owes() {
		return nil
	}
	taskAgain := r.hasTask() && (r.reopened || r.interrupted())
	prompt := goOnPrompt(taskAgain)
	if r.interrupted() {
		prompt = interruptedPrompt(r.calls.open(), taskAgain)
	}
	r.anew = r.anew || taskAgain
	err := r.begin(journal.KindWork, "", prompt)
	if errors.Is(err, ErrAdmissionClosed) {
		return nil
	}
	return err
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

func (r *runner) kill(process Process, conn *acpclient.Conn) {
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
	if conn != nil {
		select {
		case <-conn.Drained():
		case <-time.After(drainTimeout):
			r.log.Warn("the output of the agent program did not end with it, so its last lines can be missing")
		}
	}
	if err := process.Close(); err != nil {
		r.log.Debug("close the pipes of the agent program", "error", err)
	}
}

func (r *runner) notify() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// announce tells the daemon the state of the run. It is called with mu held.
func (r *runner) announce() {
	r.notify()
	if r.conversation == "" {
		return
	}
	r.endsUnsent = len(r.journal.Unconfirmed()) > 0
	state := State{Conversation: r.conversation, EndsUnsent: r.endsUnsent}
	if r.turn != nil {
		open, _ := r.journal.OpenTurn()
		state.Turn, state.Compacting, state.Unasked = r.turn.id, r.turn.kind == journal.KindCompact, open.Unasked
		state.Stopped = r.turn.stopped
	}
	_, owed := r.journal.Owed()
	asks := r.turn != nil && !state.Compacting && !state.Unasked && (r.turn.kind != journal.KindProgram || !r.journal.Halted())
	state.OwesTurn = !state.Stopped && (asks || owed || r.cancelledWaits())
	r.daemon.Changed(state)
}

func (r *runner) current() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conversation
}

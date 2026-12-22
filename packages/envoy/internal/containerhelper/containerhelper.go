// Package containerhelper is the lifecycle an image helper command serves: Go's net/rpc, in JSON
// (net/rpc/jsonrpc), over the process's standard input and output, which are the test binary's
// pipes to it. Its one service, Helper, has three methods:
//
//	Helper.Start(args) reply
//	Helper.Act(args) reply
//	Helper.Stop(id) bool
//
// Start runs args with the Starter Run was given, Act does args' action to what a start ran and
// still runs, with the Actor RunActing was given (a server of it stopped, killed or started
// again), and Stop removes what one start ran. When the process's standard input ends, because
// the test binary closed it or ended, or when the process is signalled, Run removes everything a
// start ran, that of starts still running then among it once they end, and answers a non-zero
// exit code if a removal failed. A reply it can no longer write, its test binary gone, does not
// stop that.
//
// A test binary that starts itself again cannot link testcontainers-go, whose package init each
// start would pay (.github/scripts/testcontainers_links.py), so an image helper command links it
// instead and the test binary calls the command. This package imports no testcontainers, so the
// packages of the commands' arguments (internal/testnats/cmd/natsimage/helper,
// internal/eventstoreimage/helper), which the test binaries import, link none either. Each
// command gives Run its arguments' and reply's types and the Starter that runs its containers.
package containerhelper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// Args is what one start runs: LogPath is the file its output goes to, "" for none, and What
// names what it runs, for the errors of its start.
type Args interface {
	LogPath() string
	What() string
}

// Reply is what one start ran: StartID is the id Helper.Stop takes.
type Reply interface {
	StartID() string
}

// Starter runs args, its output going to log (nil where args name no log file), and answers the
// reply and the removal of what it ran; on an error it has removed whatever it started.
type Starter[A Args, R Reply] func(ctx context.Context, args A, log *os.File) (R, func() error, error)

// Actor does args' action to what a start ran and still runs, and answers the reply. It starts
// nothing Stop or the end of the process would have to remove beyond what that start ran.
type Actor[A Args, R Reply] func(ctx context.Context, args A) (R, error)

// Run serves Helper, starting with start, over this process's standard input and output until the
// input ends or the process is signalled, then removes everything a start ran, and answers the
// exit code. command names the command in what it writes to standard error. Its Act refuses.
func Run[A Args, R Reply](command string, start Starter[A, R]) int {
	return run(command, start, nil, nil)
}

// RunActing is Run whose Act does its args' action with act.
func RunActing[A Args, R Reply](command string, start Starter[A, R], act Actor[A, R]) int {
	return run(command, start, act, nil)
}

// run is Run, acting with act where it is not nil, and calling closed, when it is not nil, once
// the removal has begun: Start and Act refuse from then on.
func run[A Args, R Reply](command string, start Starter[A, R], act Actor[A, R], closed func()) int {
	// A reply written after the test binary died goes to a pipe with no reader. Unignored, that
	// write kills this process with SIGPIPE before removeAll runs, and with no reaper nothing
	// removes its containers; ignored, the write fails with EPIPE and removeAll still runs.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	h := &Helper[A, R]{ctx: ctx, start: start, act: act, closedHook: closed, running: map[string]*running{}}
	server := rpc.NewServer()
	// The service's name is Helper whatever its arguments' types: RegisterName, since Register
	// would name it after the instantiated type.
	if err := server.RegisterName("Helper", h); err != nil {
		fmt.Fprintf(os.Stderr, "%s: register the service: %v\n", command, err)
		return 1
	}
	served := make(chan struct{})
	go func() {
		server.ServeCodec(jsonrpc.NewServerCodec(stdio{}))
		close(served)
	}()
	select {
	case <-served:
	case <-ctx.Done():
	}
	if err := h.removeAll(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		return 1
	}
	return 0
}

// stdio is this process's standard input and output as the one connection net/rpc serves.
type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error                { return errors.Join(os.Stdin.Close(), os.Stdout.Close()) }

var _ io.ReadWriteCloser = stdio{}

// Helper is the service: what this process's starts ran, which removeAll ends. A start's run stays
// in running until its removal succeeds, so one whose removal failed at Stop is removed again by
// removeAll when the process ends: with no reaper, nothing else would remove it. Once removeAll has
// begun (closed), a Start and an Act refuse, and one already running puts its run in running, or
// ends its action, before removeAll, which waits for those (starting), removes what running holds.
type Helper[A Args, R Reply] struct {
	ctx        context.Context
	start      Starter[A, R]
	act        Actor[A, R]
	closedHook func()

	mu       sync.Mutex
	running  map[string]*running
	closed   bool
	starting sync.WaitGroup
}

// running is what one start ran, its removal, and the file its output goes to (nil for none),
// which closes once the removal succeeds. mu orders a Stop and removeAll that remove it at once,
// so it is removed once.
type running struct {
	terminate func() error
	log       *os.File

	mu      sync.Mutex
	removed bool
}

// Start runs args and answers once it runs. Everything a start ran goes into running, a start that
// ends after the removal began among it, so removeAll's drain, which waits for such starts, removes
// it and answers its failure: there is one path that removes what this process started.
func (h *Helper[A, R]) Start(args A, reply *R) error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return errors.New("the helper is ending, so it starts nothing")
	}
	h.starting.Add(1)
	h.mu.Unlock()
	defer h.starting.Done()
	var log *os.File
	if path := args.LogPath(); path != "" {
		var err error
		if log, err = os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
			return fmt.Errorf("open the log of %s: %w", args.What(), err)
		}
	}
	started, terminate, err := h.start(h.ctx, args, log)
	if err != nil {
		if log != nil {
			err = errors.Join(err, log.Close())
		}
		return err
	}
	id := started.StartID()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.running[id] = &running{terminate: terminate, log: log}
	if h.closed {
		return fmt.Errorf("the helper ended while %s %s started, so it removes it as it ends", args.What(), id)
	}
	*reply = started
	return nil
}

// Act does args' action to what a start ran and still runs, and answers once it is done. A helper
// Run serves, given no Actor, refuses every action.
func (h *Helper[A, R]) Act(args A, reply *R) error {
	if h.act == nil {
		return fmt.Errorf("this helper does no action, so it does not act on %s", args.What())
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return errors.New("the helper is ending, so it acts on nothing")
	}
	h.starting.Add(1)
	h.mu.Unlock()
	defer h.starting.Done()
	acted, err := h.act(h.ctx, args)
	if err != nil {
		return err
	}
	*reply = acted
	return nil
}

// Stop removes what the start that answered id ran. It forgets it only once the removal succeeds.
func (h *Helper[A, R]) Stop(id string, removed *bool) error {
	h.mu.Lock()
	r, ok := h.running[id]
	h.mu.Unlock()
	if !ok {
		return fmt.Errorf("nothing this process started runs as %s", id)
	}
	if err := r.remove(); err != nil {
		return fmt.Errorf("remove %s: %w", id, err)
	}
	h.forget(id, r)
	*removed = true
	return nil
}

// removeAll removes everything this process started and still runs, what failed its removal before
// among it, and forgets each it removed. It first closes the helper and waits for the starts still
// running, each of which puts its run in running, so a start that ends after this one began leaves
// nothing that this removal does not remove or name.
func (h *Helper[A, R]) removeAll() error {
	h.mu.Lock()
	h.closed = true
	h.mu.Unlock()
	if h.closedHook != nil {
		h.closedHook()
	}
	h.starting.Wait()
	h.mu.Lock()
	all := maps.Clone(h.running)
	h.mu.Unlock()
	errs := make(chan error, len(all))
	var removing sync.WaitGroup
	for id, r := range all {
		removing.Go(func() {
			if err := r.remove(); err != nil {
				errs <- fmt.Errorf("remove %s: %w", id, err)
				return
			}
			h.forget(id, r)
		})
	}
	removing.Wait()
	close(errs)
	var joined []error
	for err := range errs {
		joined = append(joined, err)
	}
	return errors.Join(joined...)
}

// forget drops id from running, if it still names r.
func (h *Helper[A, R]) forget(id string, r *running) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running[id] == r {
		delete(h.running, id)
	}
}

// remove removes r's run and then closes its log, if it has one, once: after a removal that
// succeeded it does nothing, and after one that failed it tries the removal again.
func (r *running) remove() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.removed {
		return nil
	}
	if err := r.terminate(); err != nil {
		return err
	}
	r.removed = true
	if r.log == nil {
		return nil
	}
	return r.log.Close()
}

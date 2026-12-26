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

type Args interface {
	LogPath() string
	What() string
}

type Reply interface {
	StartID() string
}

type Starter[A Args, R Reply] func(ctx context.Context, args A, log *os.File) (R, func() error, error)

type Actor[A Args, R Reply] func(ctx context.Context, args A) (R, error)

func Run[A Args, R Reply](command string, start Starter[A, R]) int {
	return run(command, start, nil, nil)
}

func RunActing[A Args, R Reply](command string, start Starter[A, R], act Actor[A, R]) int {
	return run(command, start, act, nil)
}

func run[A Args, R Reply](command string, start Starter[A, R], act Actor[A, R], closed func()) int {
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	h := &Helper[A, R]{ctx: ctx, start: start, act: act, closedHook: closed, running: map[string]*running{}}
	server := rpc.NewServer()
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

type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error                { return errors.Join(os.Stdin.Close(), os.Stdout.Close()) }

var _ io.ReadWriteCloser = stdio{}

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

type running struct {
	terminate func() error
	log       *os.File

	mu      sync.Mutex
	removed bool
}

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

func (h *Helper[A, R]) forget(id string, r *running) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.running[id] == r {
		delete(h.running, id)
	}
}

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

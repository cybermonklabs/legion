package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files"
)

type allocationObservers struct {
	bin          string
	running      map[string]*allocationObserver
	recheckEvery time.Duration
}

type allocationObserver struct {
	cancel   context.CancelFunc
	done     chan struct{}
	ready    chan error
	deadline time.Time
}

func newAllocationObservers(bin string) *allocationObservers {
	return &allocationObservers{bin: bin, running: make(map[string]*allocationObserver), recheckEvery: defaultReconcileInterval}
}

func (o *allocationObservers) submit(ctx context.Context, request workerRequest, deadline time.Time, recheck, beforeSubmit func(context.Context) error) (workerReply, error) {
	operationDeadline := time.Now().Add(nativeWorkerCallTimeout)
	if deadline.Before(operationDeadline) {
		operationDeadline = deadline
	}
	operation, endOperation := context.WithDeadline(ctx, operationDeadline)
	defer endOperation()
	if err := operation.Err(); err != nil {
		return workerReply{}, err
	}
	if _, exists := o.running[request.AttemptID]; exists {
		return workerReply{}, errors.New("the original allocation observer has already started")
	}
	observerSocket, submitSocket, err := allocationSocketPair()
	if err != nil {
		return workerReply{}, err
	}
	defer observerSocket.Close()
	defer submitSocket.Close()

	observer, payload, err := o.start(ctx, request, deadline, observerSocket)
	if err != nil {
		return workerReply{}, err
	}
	_ = observerSocket.Close()
	keep := false
	defer func() {
		if !keep {
			observer.cancel()
		}
	}()
	recheckTimer := time.NewTicker(o.recheckEvery)
	defer recheckTimer.Stop()
	for {
		select {
		case <-operation.Done():
			return workerReply{}, operation.Err()
		case <-observer.done:
			return workerReply{}, errors.New("allocation observer exited before watch readiness")
		case <-recheckTimer.C:
			if err := recheck(operation); err != nil {
				return workerReply{}, err
			}
		case err := <-observer.ready:
			if err != nil {
				return workerReply{}, err
			}
			if err := beforeSubmit(operation); err != nil {
				return workerReply{}, err
			}
			// Only the live watcher may issue CREATE.
			keep = true
			return runNativeWorker(operation, o.bin, "submit", payload, submitSocket)
		}
	}
}

func (o *allocationObservers) resumeCapture(ctx context.Context, request workerRequest, deadline time.Time) error {
	if previous := o.running[request.AttemptID]; previous != nil {
		select {
		case <-previous.done:
			delete(o.running, request.AttemptID)
		default:
			return nil
		}
	}
	observer, _, err := o.start(ctx, request, deadline, nil)
	if err != nil {
		return err
	}
	go func() {
		select {
		case <-observer.done:
		case err := <-observer.ready:
			if err != nil {
				observer.cancel()
			}
		}
	}()
	return nil
}

func (o *allocationObservers) start(ctx context.Context, request workerRequest, deadline time.Time, socket *os.File) (*allocationObserver, []byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	now := time.Now()
	for id, observer := range o.running {
		if now.Before(observer.deadline) {
			continue
		}
		select {
		case <-observer.done:
			delete(o.running, id)
		default:
		}
	}
	payload, err := json.Marshal(request)
	if err != nil || len(payload) > maxWireBytes {
		return nil, nil, errors.New("invalid worker request envelope")
	}
	var envelope struct {
		Request json.RawMessage `json:"request"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return nil, nil, err
	}
	verb, state := "capture-logs", "capture_ready"
	if socket != nil {
		verb, state = "watch-allocations", "watch_ready"
	}
	// Stop at the reporting cutoff even when reconciliation is idle.
	watchCtx, stop := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	started := false
	defer func() {
		if !started {
			stop()
		}
	}()
	watcher := exec.CommandContext(watchCtx, o.bin, verb)
	if socket != nil {
		watcher.ExtraFiles = []*os.File{socket}
	}
	watcher.Stderr = os.Stderr
	stdin, err := watcher.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	// EOF starts shutdown. The existing worker call timeout bounds reaping within the reporting reserve.
	watcher.Cancel = stdin.Close
	watcher.WaitDelay = nativeWorkerCallTimeout
	stdout, childOutput, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, nil, err
	}
	defer childOutput.Close()
	watcher.Stdout = childOutput
	if err := watcher.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, nil, err
	}
	started = true
	observer := &allocationObserver{cancel: stop, done: make(chan struct{}), ready: make(chan error, 1), deadline: deadline}
	o.running[request.AttemptID] = observer
	go func() {
		_ = watcher.Wait()
		// Cancellation can race the child's readiness write. Keep its reader through reap.
		_ = stdout.Close()
		stop()
		close(observer.done)
	}()
	go func() {
		if _, err := stdin.Write(append(payload, '\n')); err != nil {
			observer.ready <- err
			return
		}
		observer.ready <- readAllocationReadiness(stdout, request.AttemptID, files.SHA256(envelope.Request), state)
	}()
	return observer, payload, nil
}

func readAllocationReadiness(input io.Reader, attemptID, requestSHA, state string) error {
	reader := bufio.NewReaderSize(input, maxWireBytes)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return errors.New("allocation observer did not send one bounded readiness line")
	}
	var ready struct {
		AttemptID     string `json:"attempt_id"`
		RequestSHA256 string `json:"request_sha256"`
		State         string `json:"state"`
	}
	if err := json.Unmarshal(line, &ready); err != nil || ready.State != state ||
		ready.AttemptID != attemptID || ready.RequestSHA256 != requestSHA {
		return errors.New("allocation observer readiness does not bind the original request")
	}
	return nil
}

func allocationSocketPair() (*os.File, *os.File, error) {
	syscall.ForkLock.Lock()
	defer syscall.ForkLock.Unlock()
	fd, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	syscall.CloseOnExec(fd[0])
	syscall.CloseOnExec(fd[1])
	return os.NewFile(uintptr(fd[0]), "allocation-observer"), os.NewFile(uintptr(fd[1]), "allocation-submit"), nil
}

func (o *allocationObservers) stop(attemptID string) {
	if observer := o.running[attemptID]; observer != nil {
		observer.cancel()
	}
}

func (o *allocationObservers) close() {
	for id := range o.running {
		o.stop(id)
	}
	for _, observer := range o.running {
		<-observer.done
	}
}

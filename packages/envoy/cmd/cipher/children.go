package main

import (
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/procgroup"
)

const childWaitDelay = time.Second

var runningChildren = struct {
	sync.Mutex
	pids map[int]bool
}{pids: map[int]bool{}}

var formWatchesSignals atomic.Int32

const (
	childStarted = "started"
	childWaited  = "waited"
)

var onChildStep = func(step string) {}

func runChild(cmd *exec.Cmd) error {
	procgroup.Prepare(cmd)
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = childWaitDelay
	}
	stop := watchSignalsWhileChildRuns()
	defer stop()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	runningChildren.Lock()
	if err := cmd.Start(); err != nil {
		runningChildren.Unlock()
		return err
	}
	pid := cmd.Process.Pid
	onChildStep(childStarted)
	runningChildren.pids[pid] = true
	runningChildren.Unlock()
	err := cmd.Wait()
	onChildStep(childWaited)
	procgroup.KillLeft(pid)
	runningChildren.Lock()
	delete(runningChildren.pids, pid)
	runningChildren.Unlock()
	return err
}

func killRunningChildren() {
	runningChildren.Lock()
	for pid := range runningChildren.pids {
		procgroup.Kill(pid)
	}
}

func watchSignalsWhileChildRuns() (stop func()) {
	if formWatchesSignals.Load() > 0 {
		return func() {}
	}
	var watched []os.Signal
	for _, sig := range createSignals {
		if !signal.Ignored(sig) {
			watched = append(watched, sig)
		}
	}
	if len(watched) == 0 {
		return func() {}
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, watched...)
	end := func(sig os.Signal) {
		promptBusy.Lock()
		exitBySignal(sig)
	}
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		select {
		case sig := <-signals:
			end(sig)
		case <-done:
			close(exited)
		}
	}()
	return func() {
		close(done)
		<-exited
		signal.Stop(signals)
		select {
		case sig := <-signals:
			end(sig)
		default:
		}
	}
}

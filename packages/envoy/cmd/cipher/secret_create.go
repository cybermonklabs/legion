package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

var promptBusy sync.Mutex

var createSignals = []os.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM}

var onSecondSignal func(sig os.Signal)

var (
	cleanupBegun = make(chan struct{})
	beginCleanup = sync.OnceFunc(func() { close(cleanupBegun) })
)

func watchCreateSignals() (stop func()) {
	var watched []os.Signal
	for _, sig := range createSignals {
		if !signal.Ignored(sig) {
			watched = append(watched, sig)
		}
	}
	if len(watched) == 0 {
		return func() {}
	}
	signals := make(chan os.Signal, len(watched))
	signal.Notify(signals, watched...)
	formWatchesSignals.Add(1)
	done, exited := make(chan struct{}), make(chan struct{})
	go func() {
		select {
		case sig := <-signals:
			go endByCaughtSignal(sig)
		case <-done:
			close(exited)
			return
		}
		second := <-signals
		<-cleanupBegun
		endAtOnce(second)
	}()
	return sync.OnceFunc(func() {
		close(done)
		<-exited
		formWatchesSignals.Add(-1)
		signal.Stop(signals)
		select {
		case sig := <-signals:
			endByCaughtSignal(sig)
		default:
		}
	})
}

func endByCaughtSignal(sig os.Signal) {
	promptBusy.Lock()
	endBySignal(sig)
}

func endBySignal(sig os.Signal) {
	if cleanup := onSignalDeath; cleanup != nil {
		beginCleanup()
		cleanup()
	}
	exitBySignal(sig)
}

func endAtOnce(sig os.Signal) {
	if say := onSecondSignal; say != nil {
		say(sig)
	}
	exitBySignal(sig)
}

func exitBySignal(sig os.Signal) {
	killRunningChildren()
	signal.Reset(sig)
	if raiseSignal(sig) {
		time.Sleep(time.Second)
	}
	os.Exit(signalExitCode(sig))
}

func signalExitCode(sig os.Signal) int {
	switch sig {
	case syscall.SIGHUP:
		return exitHangup
	case syscall.SIGTERM:
		return exitTerminated
	case syscall.SIGQUIT:
		return exitQuit
	default:
		return exitInterrupted
	}
}

func signalNoun(sig os.Signal) string {
	switch sig {
	case syscall.SIGHUP:
		return "hang-up"
	case syscall.SIGINT:
		return "interrupt"
	case syscall.SIGQUIT:
		return "quit"
	case syscall.SIGTERM:
		return "termination"
	}
	return sig.String()
}

type pendingCreate struct {
	s              *secretSession
	form, name     string
	secretType     string
	owner, tier    string
	stdout, stderr io.Writer
	created        secretstore.Create

	mu        sync.Mutex
	begun     bool
	stored    bool
	discarded bool
	failure   error
}

func runCreate(p *pendingCreate, readValue func(deadline time.Time) (string, error)) int {
	end := p.watch()
	defer end()
	asked := promptClock.Now()
	if err := p.begin(); err != nil {
		end()
		return secretFailIn(p.stderr, p.form, p.s, err)
	}
	var deadline time.Time
	if p.created.MadeBeforeValue() {
		deadline = asked.Add(valueReadWindow)
	}
	value, err := readValue(deadline)
	if err == nil {
		err = p.store(value)
	}
	if err != nil {
		err = p.abandon(err)
	}
	end()
	if err != nil {
		return secretFailIn(p.stderr, p.form, p.s, err)
	}
	p.sayStored()
	noteEdgeSpaces(p.stderr, p.form, p.name, value)
	return rereadValue(p.s, p.stdout, p.stderr, p.form, p.name, p.secretType)
}

func (p *pendingCreate) sayStored() {
	if policy.ActsAsGitHubApp(p.secretType) {
		fmt.Fprintf(p.stdout, "created %s in %s; use agent-secrets policy propose to set its access\n", p.name, p.s.storeName())
		return
	}
	fmt.Fprintf(p.stdout, "created %s in %s (owner=%s, tier=%s)\n", p.name, p.s.storeName(), p.owner, p.tier)
}

func (p *pendingCreate) watch() (end func()) {
	onSignalDeath, onSecondSignal = p.interrupted, p.endingAtOnce
	stop := watchCreateSignals()
	return sync.OnceFunc(func() {
		stop()
		onSignalDeath, onSecondSignal = nil, nil
	})
}

func (p *pendingCreate) begin() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.discarded {
		return fmt.Errorf("the create of %s was interrupted before it began", p.name)
	}
	p.begun = true
	outcome, err := p.created.Begin(p.s.ctx)
	if err != nil {
		p.discarded, p.failure = true, err
		p.rereadOutcome(outcome)
	}
	return err
}

func (p *pendingCreate) store(value string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.discarded {
		return fmt.Errorf("the secret %s was discarded before its value was stored", p.name)
	}
	err := p.created.Store(p.s.ctx, value)
	p.stored, p.failure = err == nil, err
	return err
}

func (p *pendingCreate) abandon(err error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.abandonLocked(err)
}

func (p *pendingCreate) abandonLocked(err error) error {
	if p.discarded {
		if p.failure != nil {
			return p.failure
		}
		return err
	}
	p.discarded = true
	outcome, left := p.created.Discard(p.s.ctx)
	p.rereadOutcome(outcome)
	switch {
	case left != nil && err != nil:
		p.failure = fmt.Errorf("%v; %v", p.s.refusedAs(err), p.s.refusedAs(left))
	case left != nil:
		p.failure = left
	case outcome == secretstore.DeletedEmpty && err != nil:
		stated := fmt.Errorf("%v; %s", p.s.refusedAs(err), p.created.Unsettled())
		if errors.As(err, new(usageErr)) {
			stated = usageErr{stated}
		}
		p.failure = stated
	case outcome == secretstore.DeletedEmpty:
		p.failure = errors.New(p.created.Unsettled())
	default:
		p.failure = err
	}
	return p.failure
}

func (p *pendingCreate) interrupted() {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case !p.begun:
		p.discarded = true
		return
	case p.stored:
		p.sayStored()
		rereadAfter(p.s, p.stdout, p.stderr, p.form, p.name, true, nil)
		return
	}
	if failure := p.abandonLocked(p.failure); failure != nil {
		secretFailIn(p.stderr, p.form, p.s, failure)
	}
}

func (p *pendingCreate) endingAtOnce(sig os.Signal) {
	fmt.Fprintf(p.stderr, "agent-secrets %s: a second signal (%s) ends the create before the first one's cleanup is done: %s\n", p.form, signalNoun(sig), p.created.Unsettled())
}

func (p *pendingCreate) rereadOutcome(outcome secretstore.DiscardOutcome) {
	switch outcome {
	case secretstore.DeletedEmpty:
		_, _, _ = p.s.askReread(context.WithoutCancel(p.s.ctx), p.name)
	case secretstore.KeptMayHoldValue:
		rereadAfter(p.s, p.stdout, p.stderr, p.form, p.name, true, nil)
	}
}

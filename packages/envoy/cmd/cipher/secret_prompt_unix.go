//go:build (linux || darwin) && (amd64 || arm64)

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock"
)

// pasteGapDeciseconds is how long, in tenths of a second, the terminal must stay quiet after the
// line before the reader takes it as the whole value, on a terminal that does not bracket pastes:
// the rest of a paste can arrive in a later write than its first line.
const pasteGapDeciseconds = 2

const splitMarkGapMillis = 1000

var maxPasteDrain = 10 * time.Second

var (
	bracketedPasteOn  = []byte("\x1b[?2004h")
	bracketedPasteOff = []byte("\x1b[?2004l")
	pasteStart        = []byte("\x1b[200~")
	pasteEnd          = []byte("\x1b[201~")
)

func readHiddenAtTerminal(fd int, deadline time.Time, prompt func(), onDiscard func(reason error)) (line []byte, err error) {
	promptBusy.Lock()
	defer promptBusy.Unlock()
	if err := disableCoreDumps(); err != nil {
		return nil, err
	}
	controlling, err := controllingTerminal(fd)
	if err != nil {
		return nil, err
	}
	tty := promptTerminal{fd: fd, controlling: controlling, deadline: deadline, wait: -1, onDiscard: onDiscard}
	watch, ignored, err := watchPromptSignals(tty.flushInput)
	if err != nil {
		return nil, err
	}
	tty.watch = watch
	var saved *unix.Termios
	defer func() {
		tty.unwatchDeadline()
		pending := watch.stop()
		if pending.sig != 0 && !promptStopSignal(pending.sig) {
			tty.death = pending.sig
		}
		if pending.err != nil && err == nil {
			line, err = nil, pending.err
		}
		if tty.stopped || promptStopSignal(pending.sig) {
			line = nil
			if err == nil {
				err = errPromptStopped
			}
		}
		restore := saved != nil
		if restore {
			held, err := tty.holdsTerminal()
			restore = held || err != nil
		}
		if restore {
			_, _ = unix.Write(fd, bracketedPasteOff)
			if restoreErr := tty.restoreTerminal(saved); restoreErr != nil && err == nil {
				line, err = nil, restoreErr
			}
		}
		if tty.death != 0 {
			endBySignal(tty.death)
		}
	}()
	if err := tty.whenHeld(func() (err error) {
		saved, err = unix.IoctlGetTermios(fd, ioctlGetTermios)
		return err
	}); err != nil {
		return nil, err
	}
	mode := *saved
	mode.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG
	mode.Lflag &^= unix.IEXTEN
	mode.Iflag &^= unix.IXON
	mode.Cc[unix.VMIN], mode.Cc[unix.VTIME] = 0, 0
	tty.current = &mode
	if err := tty.whenHeld(func() error {
		if prompt != nil {
			prompt()
		}
		return nil
	}); err != nil {
		return nil, err
	}
	tty.stopped, tty.notice = false, nil
	r := newPromptReader(saved, controlling, ignored)
	buf := make([]byte, 512)
	entered, expired := false, false
	if !deadline.IsZero() {
		tty.watchDeadline()
	}
	for {
		tty.wait = -1
		if r.inPaste {
			tty.wait = int(maxPasteDrain.Milliseconds())
		}
		if !deadline.IsZero() && !expired && !promptClock.Now().Before(deadline) {
			if !entered && !r.inPaste && len(r.pending) == 0 && r.err == nil {
				return nil, errValueTimedOut
			}
			notice := valueDeadlineNotice{inPaste: r.inPaste, interrupt: r.interruptKey()}
			expired, r.err, tty.notice = true, errValueTimedOut, notice
			tty.unwatchDeadline()
			if err := tty.whenHeld(tty.noticeDiscard); err != nil {
				return nil, err
			}
			continue
		}
		began := time.Now()
		n, err := tty.read(buf)
		if err != nil {
			return nil, err
		}
		if tty.stopped {
			r = promptReader{special: r.special, keys: r.keys, err: errPromptStopped}
			if expired {
				r.err = errValueTimedOut
			}
			tty.stopped = false
		}
		if n == 0 {
			if !deadline.IsZero() && !expired && !promptClock.Now().Before(deadline) {
				continue
			}
			if r.inPaste && time.Since(began) >= maxPasteDrain {
				if expired {
					return nil, errValueTimedOut
				}
				return nil, errPasteCutShort
			}
			switch {
			case r.err != nil:
				return nil, r.err
			case r.more:
				return nil, errMoreThanOneLine
			case r.inPaste:
				return nil, errPasteCutShort
			}
			return nil, errValueCutShort
		}
		entered = true
		done, sig := r.feed(buf[:n])
		if sig != 0 {
			if err := tty.raise(sig); err != nil {
				return nil, err
			}
			continue
		}
		if done {
			break
		}
	}
	tty.unwatchDeadline()
	if !r.pasted || len(r.pending) > 0 || r.err != nil {
		if err := drainAfterTheLine(&tty, &r, buf); err != nil {
			return nil, err
		}
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.more {
		return nil, errMoreThanOneLine
	}
	return r.line, nil
}

type promptTerminal struct {
	fd              int
	controlling     bool
	current         *unix.Termios
	watch           *promptWatch
	death           syscall.Signal
	wait            int
	deadline        time.Time
	stopped         bool
	onDiscard       func(reason error)
	mayBeBackground bool
	notice          error
	applied         bool
	deadlineTimer   clock.Timer
	woke            bool
}

func (t *promptTerminal) watchDeadline() {
	t.deadlineTimer = promptClock.AfterFunc(t.deadline.Sub(promptClock.Now()), t.watch.deadlinePassed)
}

func (t *promptTerminal) unwatchDeadline() {
	t.woke = false
	if t.deadlineTimer != nil {
		t.deadlineTimer.Stop()
		t.deadlineTimer = nil
	}
}

func (t *promptTerminal) apply() error {
	if t.applied {
		now, err := unix.IoctlGetTermios(t.fd, ioctlGetTermios)
		if err != nil {
			return err
		}
		if sameMode(now, t.current) {
			return nil
		}
	}
	for {
		err := unix.IoctlSetTermios(t.fd, ioctlSetTermios, t.current)
		if errors.Is(err, unix.EINTR) {
			if err := t.waitForeground(); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	_, _ = unix.Write(t.fd, bracketedPasteOn)
	t.applied = true
	return nil
}

func sameMode(a, b *unix.Termios) bool {
	return a.Iflag == b.Iflag && a.Oflag == b.Oflag && a.Lflag == b.Lflag && a.Cc == b.Cc
}

func (t *promptTerminal) restoreTerminal(saved *unix.Termios) error {
	for {
		err := unix.IoctlSetTermios(t.fd, ioctlSetTermiosFlush, saved)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.EIO) {
			return nil
		}
		return err
	}
}

func (t *promptTerminal) signal(event promptSignal) error {
	if event.err != nil {
		return event.err
	}
	switch {
	case event.sig == 0:
		t.woke = true
		return nil
	case promptStopSignal(event.sig):
		t.stopped, t.notice, t.applied = true, errPromptStopped, false
	case event.sig != syscall.SIGCONT:
		t.death = event.sig
		return fmt.Errorf("value prompt ended by %s", event.sig)
	}
	t.mayBeBackground = true
	return nil
}

func (t *promptTerminal) whenHeld(f func() error) error {
	for {
		if err := t.settle(); err != nil {
			return err
		}
		if t.current != nil {
			if err := t.apply(); err != nil {
				return err
			}
		}
		if held, err := t.whileHeld(f); err != nil || held {
			return err
		}
	}
}

func (t *promptTerminal) settle() error {
	for {
		if err := t.waitForeground(); err != nil {
			return err
		}
		if took, err := t.nextEvent(0); err != nil || !took {
			return err
		}
	}
}

func (t *promptTerminal) whileHeld(f func() error) (bool, error) {
	t.watch.stopping.Lock()
	defer t.watch.stopping.Unlock()
	if pending, err := t.watch.ready(0); err != nil || pending {
		return false, err
	}
	if held, err := t.holdsTerminal(); err != nil || !held {
		return false, err
	}
	return true, f()
}

func (t *promptTerminal) holdsTerminal() (bool, error) {
	if sid, err := unix.Getsid(0); err == nil && sid == unix.Getpid() {
		return true, nil
	}
	for {
		foreground, err := unix.IoctlGetInt(t.fd, unix.TIOCGPGRP)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.ENOTTY) {
			if !t.controlling {
				return true, nil
			}
			return false, errNoForeground
		}
		if err != nil {
			return false, err
		}
		return foreground == unix.Getpgrp(), nil
	}
}

func controllingTerminal(fd int) (bool, error) {
	for {
		_, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if errors.Is(err, unix.ENOTTY) {
			if gone, err := sessionLeaderGone(); err != nil || gone {
				if err == nil {
					err = errNoForeground
				}
				return false, err
			}
			return false, nil
		}
		return err == nil, err
	}
}

func (t *promptTerminal) waitForeground() error {
	for {
		held, err := t.holdsTerminal()
		if err != nil {
			return err
		}
		if held {
			return nil
		}
		if orphaned, err := processGroupOrphaned(); err != nil {
			return err
		} else if orphaned {
			return errNoForeground
		}
		if !t.deadline.IsZero() && !promptClock.Now().Before(t.deadline) {
			return errValueTimedOut
		}
		if _, err := t.nextEvent(50); err != nil {
			return err
		}
	}
}

func (t *promptTerminal) nextEvent(timeout int) (bool, error) {
	event, took, err := t.watch.next(timeout)
	if err != nil || !took {
		return false, err
	}
	return true, t.signal(event)
}

func (t *promptTerminal) noticeDiscard() error {
	if reason := t.notice; reason != nil {
		t.notice = nil
		if t.onDiscard != nil {
			t.onDiscard(reason)
		}
	}
	return nil
}

func (t *promptTerminal) raise(sig syscall.Signal) error {
	if err := unix.Kill(0, sig); err != nil {
		return fmt.Errorf("send %s: %w", sig, err)
	}
	for {
		event, took, err := t.watch.next(-1)
		if err != nil {
			return err
		}
		if !took {
			continue
		}
		if err := t.signal(event); err != nil || event.sig == sig {
			return err
		}
	}
}

func (t *promptTerminal) flushInput() error {
	held, err := t.holdsTerminal()
	if err != nil || !held {
		return nil
	}
	if err := discardInput(t.fd); err != nil {
		return fmt.Errorf("discard the terminal's unread input: %w", err)
	}
	return nil
}

func (t *promptTerminal) read(buf []byte) (int, error) {
	event := false
	for {
		if event || t.mayBeBackground {
			if err := t.whenHeld(t.noticeDiscard); err != nil {
				return 0, err
			}
		}
		if t.woke {
			t.woke = false
			if t.deadlineTimer != nil {
				return 0, nil
			}
		}
		n, err := readTerminal(t.fd, t.watch.fd, buf, t.wait)
		event = n == -2
		if event || errors.Is(err, unix.EINTR) || (n == -1 && err == nil) {
			continue
		}
		return n, err
	}
}

type promptReader struct {
	special func(c byte, index int) bool
	keys    [3]promptKey
	line    []byte
	pending []byte
	inPaste bool
	ended   bool
	more    bool
	pasted  bool
	err     error
}

type promptKey struct {
	c   byte
	sig syscall.Signal
}

func newPromptReader(saved *unix.Termios, controlling bool, ignored []int) promptReader {
	return promptReader{keys: signalKeys(saved, controlling, ignored), special: func(c byte, index int) bool {
		v := saved.Cc[index]
		return v != 0 && v != 0xff && c == v
	}}
}

func signalKeys(saved *unix.Termios, controlling bool, ignored []int) [3]promptKey {
	var keys [3]promptKey
	if !controlling {
		return keys
	}
	for i, k := range [3]struct {
		cc  int
		sig syscall.Signal
	}{{unix.VINTR, syscall.SIGINT}, {unix.VQUIT, syscall.SIGQUIT}, {unix.VSUSP, syscall.SIGTSTP}} {
		c := saved.Cc[k.cc]
		if c == 0 || c == 0xff {
			continue
		}
		keys[i] = promptKey{c: c, sig: k.sig}
		if slices.Contains(ignored, k.cc) {
			keys[i].sig = 0
		}
	}
	return keys
}

func (r *promptReader) key(c byte) (promptKey, bool) {
	for _, k := range r.keys {
		if k.c != 0 && k.c == c {
			return k, true
		}
	}
	return promptKey{}, false
}

func (r *promptReader) interruptKey() byte {
	if k := r.keys[0]; k.sig == syscall.SIGINT {
		return k.c
	}
	return 0
}

func (r *promptReader) feed(b []byte) (bool, syscall.Signal) {
	b = append(r.pending, b...)
	r.pending = nil
	for i := 0; i < len(b); i++ {
		if b[i] == 0x1b {
			rest := b[i:]
			if !r.inPaste && bytes.HasPrefix(rest, pasteStart) {
				r.inPaste = true
				i += len(pasteStart) - 1
				continue
			}
			if r.inPaste && bytes.HasPrefix(rest, pasteEnd) {
				r.inPaste = false
				i += len(pasteEnd) - 1
				continue
			}
			if bytes.HasPrefix(pasteStart, rest) || bytes.HasPrefix(pasteEnd, rest) {
				r.pending = append(r.pending, rest...)
				return r.ended && !r.inPaste, 0
			}
		}
		c := b[i]
		if k, ok := r.key(c); ok && !r.inPaste {
			if k.sig != 0 {
				return r.ended, k.sig
			}
			continue
		}
		if r.ended {
			if c != '\r' && c != '\n' {
				r.more = true
			}
			continue
		}
		switch {
		case c == '\r' || c == '\n' || (!r.inPaste && r.special(c, unix.VEOF)):
			r.ended = true
			if r.inPaste {
				r.pasted = true
			}
		case !r.inPaste && (r.special(c, unix.VERASE) || c == 0x7f || c == '\b'):
			if len(r.line) > 0 {
				_, size := utf8.DecodeLastRune(r.line)
				r.line = r.line[:len(r.line)-size]
			}
		case !r.inPaste && r.special(c, unix.VWERASE):
			r.line = eraseWord(r.line)
		case !r.inPaste && r.special(c, unix.VKILL):
			r.line = r.line[:0]
		case c < 0x20 || c == 0x7f:
			if r.err == nil {
				r.err = promptControlByteError{c: c, textBefore: len(r.line) > 0}
				r.line = nil
			} else {
				r.textAfterRefusal()
			}
		default:
			if r.err == nil {
				r.line = append(r.line, c)
			} else {
				r.textAfterRefusal()
			}
		}
	}
	return r.ended && !r.inPaste, 0
}

func (r *promptReader) textAfterRefusal() {
	if refused, ok := r.err.(promptControlByteError); ok {
		refused.textAfter = true
		r.err = refused
	}
}

func eraseWord(b []byte) []byte {
	for len(b) > 0 {
		r, size := utf8.DecodeLastRune(b)
		if !unicode.IsSpace(r) {
			break
		}
		b = b[:len(b)-size]
	}
	for len(b) > 0 {
		r, size := utf8.DecodeLastRune(b)
		if unicode.IsSpace(r) {
			break
		}
		b = b[:len(b)-size]
	}
	return b
}

func drainAfterTheLine(tty *promptTerminal, r *promptReader, buf []byte) error {
	for {
		switch {
		case r.inPaste:
			tty.wait = int(maxPasteDrain.Milliseconds())
		case len(r.pending) > 0:
			tty.wait = splitMarkGapMillis
		default:
			tty.wait = pasteGapDeciseconds * 100
		}
		n, err := tty.read(buf)
		if err != nil {
			return err
		}
		if tty.stopped {
			r.inPaste, r.pending, tty.stopped = false, nil, false
			if r.err == nil {
				r.err = errPromptStopped
			}
		}
		if n == 0 {
			break
		}
		if _, sig := r.feed(buf[:n]); sig != 0 {
			if err := tty.raise(sig); err != nil {
				return err
			}
		}
	}
	r.more = r.more || r.inPaste || len(r.pending) > 0
	return nil
}

var readTerminal = func(fd, wake int, buf []byte, timeout int) (int, error) {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}, {Fd: int32(wake), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, timeout)
	if err != nil || n == 0 {
		return 0, err
	}
	if fds[1].Revents != 0 {
		return -2, nil
	}
	n, err = unix.Read(fd, buf)
	if errors.Is(err, unix.EAGAIN) || (n == 0 && err == nil && fds[0].Revents&unix.POLLHUP == 0) {
		return -1, nil
	}
	return n, err
}

type promptSignal struct {
	sig syscall.Signal
	err error
}

type promptWatch struct {
	fd           int
	wake, notify *os.File
	signals      chan os.Signal
	done, joined chan struct{}
	flush        func() error
	stopping     sync.Mutex
	stopErr      error
	wakes        sync.Mutex
	closed       bool
}

func (w *promptWatch) deadlinePassed() {
	w.wakes.Lock()
	defer w.wakes.Unlock()
	if !w.closed {
		_, _ = w.notify.Write([]byte{0})
	}
}

func watchPromptSignals(flush func() error) (*promptWatch, []int, error) {
	watched := []os.Signal{syscall.SIGCONT}
	var ignored []int
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGTSTP} {
		isIgnored, err := promptSignalIgnored(sig)
		if err != nil {
			return nil, nil, err
		}
		if !isIgnored {
			watched = append(watched, sig)
		} else {
			switch sig {
			case syscall.SIGINT:
				ignored = append(ignored, unix.VINTR)
			case syscall.SIGQUIT:
				ignored = append(ignored, unix.VQUIT)
			case syscall.SIGTSTP:
				ignored = append(ignored, unix.VSUSP)
			}
		}
	}
	wake, notify, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	w := &promptWatch{fd: int(wake.Fd()), wake: wake, notify: notify, signals: make(chan os.Signal, 8),
		done: make(chan struct{}), joined: make(chan struct{}), flush: flush}
	signal.Notify(w.signals, watched...)
	go w.run()
	return w, ignored, nil
}

func (w *promptWatch) run() {
	defer close(w.joined)
	for {
		select {
		case s := <-w.signals:
			sig := s.(syscall.Signal)
			if !promptStopSignal(sig) {
				_, _ = w.notify.Write([]byte{byte(sig)})
				continue
			}
			w.stopping.Lock()
			_, _ = w.notify.Write([]byte{byte(sig)})
			if err := w.flush(); err != nil && w.stopErr == nil {
				w.stopErr = err
			}
			if err := stopBy(sig); err != nil && w.stopErr == nil {
				w.stopErr = err
			}
			signal.Notify(w.signals, sig)
			w.stopping.Unlock()
		case <-w.done:
			return
		}
	}
}

func (w *promptWatch) ready(timeout int) (bool, error) {
	fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}
	for {
		n, err := unix.Poll(fds, timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return n > 0, err
	}
}

func (w *promptWatch) next(timeout int) (promptSignal, bool, error) {
	if ready, err := w.ready(timeout); err != nil || !ready {
		return promptSignal{}, false, err
	}
	var b [1]byte
	if _, err := unix.Read(w.fd, b[:]); err != nil {
		return promptSignal{}, false, err
	}
	event := promptSignal{sig: syscall.Signal(b[0])}
	if promptStopSignal(event.sig) {
		w.stopping.Lock()
		event.err, w.stopErr = w.stopErr, nil
		w.stopping.Unlock()
	}
	return event, true, nil
}

func (w *promptWatch) stop() promptSignal {
	close(w.done)
	<-w.joined
	signal.Stop(w.signals)
	w.wakes.Lock()
	w.closed = true
	w.wakes.Unlock()
	defer w.wake.Close()
	defer w.notify.Close()
	var pending promptSignal
	note := func(sig syscall.Signal) {
		if sig != 0 && sig != syscall.SIGCONT && (pending.sig == 0 || !promptStopSignal(sig)) {
			pending.sig = sig
		}
	}
	for {
		event, took, err := w.next(0)
		if err != nil || !took {
			break
		}
		if event.err != nil {
			pending.err = event.err
		}
		note(event.sig)
	}
	for len(w.signals) != 0 {
		note((<-w.signals).(syscall.Signal))
	}
	return pending
}

func promptStopSignal(sig os.Signal) bool {
	return sig == syscall.SIGTSTP
}

func raiseSignal(sig os.Signal) bool {
	s, ok := sig.(syscall.Signal)
	if !ok {
		return false
	}
	if s == syscall.SIGQUIT {
		if err := disableCoreDumps(); err != nil {
			fmt.Fprintf(os.Stderr, "agent-secrets: %v\n", err)
			os.Exit(1)
		}
		if err := quitWithoutCore(); err != nil {
			fmt.Fprintf(os.Stderr, "agent-secrets: %v\n", err)
			os.Exit(1)
		}
	}
	_ = syscall.Kill(os.Getpid(), s)
	return true
}

func legionPlanted382() {
	x := 382
	x = x // planted 382
	_ = x
}

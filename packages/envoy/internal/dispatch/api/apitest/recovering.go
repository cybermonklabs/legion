//go:build testhooks

package apitest

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"
	"testing"
)

// FailOnPanic runs body, a subtest's whole work in the stored-text walk, and fails that subtest
// alone with the panic's value and stack when body panics. A panic left to the testing package runs
// the cleanups of every ancestor (the world's shutdown) while the walk's other subtests still run,
// and the next t.Run of one of them then panics "t.Run called during t.Cleanup", which hides the
// first panic. A body that returns, or ends the subtest by FailNow or SkipNow, passes through.
func FailOnPanic(t *testing.T, body func()) {
	RunRecovering(body, func(text string) { t.Errorf("%s", text) })
}

// RunRecovering runs body and hands failed the text of a panic that stops it: the value and the
// stack. FailNow, SkipNow and runtime.Goexit end the goroutine through it and hand nothing. A
// panic(nil), whose value recover reads as nil under GODEBUG=panicnil=1, is told from them by
// where control goes: recover stops a panic, so only then does stoppedBy return to RunRecovering.
func RunRecovering(body func(), failed func(text string)) {
	if stack := stoppedBy(body, failed); stack != nil {
		failed("panic: <nil>\n" + string(stack))
	}
}

// stoppedBy runs body and hands failed the text of a panic with a value. It returns the stack of a
// panic whose value recover read as nil, and nil when body returned.
func stoppedBy(body func(), failed func(text string)) (nilPanic []byte) {
	returned := false
	defer func() {
		if returned {
			return
		}
		if v := recover(); v != nil {
			failed(fmt.Sprintf("panic: %v\n%s", v, debug.Stack()))
			return
		}
		nilPanic = debug.Stack()
	}()
	body()
	returned = true
	return nil
}

// RecordingT is the testing.TB a goroutine of a case runs a helper with: it records each failure
// the helper reports, in the helper's own words, and ends the goroutine with runtime.Goexit on a
// fatal one, since FailNow must run on the test goroutine. The goroutine runs its work through
// RunRecovering and records a panic as a fatal failure, so a panic does not end the test binary.
// Report, on the test goroutine, then fails the case with each recorded text, once.
type RecordingT struct {
	*testing.T
	mu       sync.Mutex
	failures []string
	fatal    bool
	reported bool
}

// Record keeps one failure; a fatal one makes Report stop the case.
func (r *RecordingT) Record(text string, fatal bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failures = append(r.failures, text)
	r.fatal = r.fatal || fatal
}

func (r *RecordingT) Fail() {
	r.Record("", false)
}

func (r *RecordingT) Error(args ...any) {
	r.Record(fmt.Sprintln(args...), false)
}

func (r *RecordingT) Errorf(format string, args ...any) {
	r.Record(fmt.Sprintf(format, args...), false)
}

func (r *RecordingT) FailNow() {
	r.Record("", true)
	runtime.Goexit()
}

func (r *RecordingT) Fatal(args ...any) {
	r.Record(fmt.Sprintln(args...), true)
	runtime.Goexit()
}

func (r *RecordingT) Fatalf(format string, args ...any) {
	r.Record(fmt.Sprintf(format, args...), true)
	runtime.Goexit()
}

// Report fails the case with each recorded failure, the first time it is called. With stop, a
// fatal one also stops the case; without it, as on the way out of a case another failure stopped,
// each is an error.
func (r *RecordingT) Report(stop bool) {
	r.T.Helper()
	r.mu.Lock()
	failures, fatal, reported := r.failures, r.fatal, r.reported
	r.reported = true
	r.mu.Unlock()
	if reported {
		return
	}
	for _, text := range failures {
		if text == "" {
			r.T.Fail()
			continue
		}
		r.T.Errorf("%s", text)
	}
	if fatal && stop {
		r.T.FailNow()
	}
}

//go:build natslive

package catchup_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
)

// recordedPass is what a test saw of one collection pass: its landing waits, in the order they
// began, and each conditional write it sent, in the order it sent them, at least one of either.
type recordedPass struct {
	replica string
	waits   []passWait
	writes  []passWrite
}

// passWait is one landing wait of a pass (Hooks.CollectorWait): the step of R7 whose code waited, the
// time its context was armed for, when it began, how long it took and whether it timed out.
type passWait struct {
	step     int
	armed    time.Duration
	began    time.Time
	took     time.Duration
	timedOut bool
}

// passWrite is one conditional write of a pass: the subject it wrote, the subject its condition names
// and the sequence it expects there, when it was sent and on which of its client's connections, and
// the latest read of that subject before it that answered that sequence, nil where its client made
// none.
type passWrite struct {
	subject, expects string
	expected         uint64
	sent             time.Time
	conn             uint64
	read             *bus.RecordedRead
}

// waitRule is one of R7's rules on a pass's landing waits.
type waitRule string

const (
	waitsElsewhere     waitRule = "it waits for landing at the third and the fifth step alone"
	waitsOnceAtAStep   waitRule = "it waits for landing at most once at a step"
	stopsAfterATimeout waitRule = "it waits no more after a wait that timed out"
	armsLandingWait    waitRule = "it arms each wait for at most landing_wait"
	readsAfterTheWait  waitRule = "a write after a wait rests on a read made after that wait began"
)

// waitBreach is one way a pass broke rule.
type waitBreach struct {
	rule waitRule
	what string
}

// breaches is each way the pass broke R7's rules on its landing waits, landingWait being
// landing_wait. A write whose client read no message at the sequence it expects rests on an
// acknowledgement the pass took: of its own write of that subject after the wait began, as a hold's
// renewal rests on the hold it put, or else of one from before the wait, which breaks the rule as an
// earlier read does.
func (p recordedPass) breaches(landingWait time.Duration) []waitBreach {
	var found []waitBreach
	breach := func(rule waitRule, format string, args ...any) {
		found = append(found, waitBreach{rule: rule, what: fmt.Sprintf(format, args...)})
	}
	for i, wait := range p.waits {
		before := p.waits[:i]
		switch {
		case wait.step != 3 && wait.step != 5:
			breach(waitsElsewhere, "wait %d at step %d", i+1, wait.step)
		case slices.ContainsFunc(before, func(b passWait) bool { return b.step == wait.step }):
			breach(waitsOnceAtAStep, "wait %d at step %d again", i+1, wait.step)
		}
		if slices.ContainsFunc(before, func(b passWait) bool { return b.timedOut }) {
			breach(stopsAfterATimeout, "wait %d at step %d", i+1, wait.step)
		}
		if wait.armed > landingWait {
			breach(armsLandingWait, "wait %d at step %d armed for %s, past %s", i+1, wait.step, wait.armed, landingWait)
		}
	}
	for i, write := range p.writes {
		for _, wait := range slices.Backward(p.waits) {
			if write.sent.Before(wait.began) {
				continue
			}
			if write.read != nil && write.read.At.Before(wait.began) {
				breach(readsAfterTheWait, "the write of %s at %d rests on the read of %s %s before the wait at step %d began", write.subject, write.expected, write.expects, wait.began.Sub(write.read.At), wait.step)
			} else if write.read == nil && !slices.ContainsFunc(p.writes[:i], func(b passWrite) bool { return b.subject == write.expects && !b.sent.Before(wait.began) }) {
				breach(readsAfterTheWait, "the write of %s at %d rests on no read of %s, and the pass wrote none since the wait at step %d began", write.subject, write.expected, write.expects, wait.step)
			}
			break
		}
	}
	return found
}

func (p recordedPass) String() string {
	var times []time.Time
	for _, wait := range p.waits {
		times = append(times, wait.began)
	}
	for _, write := range p.writes {
		times = append(times, write.sent)
	}
	from := slices.MinFunc(times, time.Time.Compare)
	var text strings.Builder
	fmt.Fprintf(&text, "a pass of replica %s, times from %s", p.replica, from.Format(time.StampMicro))
	for _, wait := range p.waits {
		fmt.Fprintf(&text, "\n\t+%s waited at step %d, armed %s, took %s, timed out %t", wait.began.Sub(from), wait.step, wait.armed, wait.took, wait.timedOut)
	}
	for _, write := range p.writes {
		fmt.Fprintf(&text, "\n\t+%s wrote %s on connection %d where %s is at %d", write.sent.Sub(from), write.subject, write.conn, write.expects, write.expected)
		if write.read != nil {
			fmt.Fprintf(&text, ", read %s before on connection %d", write.sent.Sub(write.read.At), write.read.Conn)
		}
	}
	return text.String()
}

// waitRecorder records the passes of a case's collections (watch) for the judge of R7's wait rules.
// A pass is the one its context names (catchup.CollectionPassOf), so no write that another request
// of the replica sends joins it, and each pass of a run of passes (CollectorForTest.Run), whose
// context names the run, begins at its Hooks.PassEntered.
type waitRecorder struct {
	mu     sync.Mutex
	passes []*recordedPass
	now    map[any]*recordedPass
	// sending is the pass whose write of a subject at a sequence goes out next, which the hook
	// before each conditional write sees with the pass's context and the bus's recorder with the read
	// the write rests on.
	sending map[passSend]any
}

type passSend struct {
	replica, subject string
	expected         uint64
}

func (w *waitRecorder) entered(pass any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.now, pass)
}

// of is the record of the pass that pass names. The caller holds w.mu.
func (w *waitRecorder) of(replica string, pass any) *recordedPass {
	p, ok := w.now[pass]
	if !ok {
		if w.now == nil {
			w.now = map[any]*recordedPass{}
		}
		p = &recordedPass{replica: replica}
		w.now[pass] = p
		w.passes = append(w.passes, p)
	}
	return p
}

// watch has hooks, those of the replica name, record its passes beside what they do already.
func (w *waitRecorder) watch(name string, hooks *catchup.Hooks) {
	entered, waits, writes, dialed := hooks.PassEntered, hooks.CollectorWait, hooks.ConditionalWrite, hooks.ClientDialed
	hooks.PassEntered = func(ctx context.Context) {
		w.entered(catchup.CollectionPassOf(ctx))
		if entered != nil {
			entered(ctx)
		}
	}
	hooks.CollectorWait = func(ctx context.Context, step int, armed time.Duration) func(bool) {
		pass := catchup.CollectionPassOf(ctx)
		began := time.Now()
		ended := func(bool) {}
		if waits != nil {
			ended = waits(ctx, step, armed)
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		p := w.of(name, pass)
		n := len(p.waits)
		p.waits = append(p.waits, passWait{step: step, armed: armed, began: began})
		return func(timedOut bool) {
			w.mu.Lock()
			p.waits[n].took, p.waits[n].timedOut = time.Since(began), timedOut
			w.mu.Unlock()
			ended(timedOut)
		}
	}
	hooks.ConditionalWrite = func(ctx context.Context, kind, subject string, expected uint64) error {
		if writes != nil {
			if err := writes(ctx, kind, subject, expected); err != nil {
				return err
			}
		}
		if pass := catchup.CollectionPassOf(ctx); pass != nil {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.sending == nil {
				w.sending = map[passSend]any{}
			}
			w.sending[passSend{replica: name, subject: subject, expected: expected}] = pass
		}
		return nil
	}
	hooks.ClientDialed = func(client *bus.Client) {
		client.RecordConditionalSendsForTest(func(send bus.ConditionalSend) {
			w.mu.Lock()
			defer w.mu.Unlock()
			key := passSend{replica: name, subject: send.Subject, expected: send.Expected}
			pass, ok := w.sending[key]
			if !ok {
				return
			}
			delete(w.sending, key)
			p := w.of(name, pass)
			p.writes = append(p.writes, passWrite{subject: send.Subject, expects: send.Expects, expected: send.Expected, sent: send.Sent, conn: send.Conn, read: send.Rests})
		})
		if dialed != nil {
			dialed(client)
		}
	}
}

// judge logs each pass recorded, and fails t for each way one of them broke R7's rules on its
// landing waits, on its schedule or off it.
func (w *waitRecorder) judge(t *testing.T, landingWait time.Duration) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, p := range w.passes {
		t.Log(p)
		for _, breach := range p.breaches(landingWait) {
			t.Errorf("a pass of replica %s broke R7's rule that %s: %s", p.replica, breach.rule, breach.what)
		}
	}
}

// steps is the step of each landing wait recorded, pass by pass, in the order they began.
func (w *waitRecorder) steps() []int {
	w.mu.Lock()
	defer w.mu.Unlock()
	var steps []int
	for _, p := range w.passes {
		for _, wait := range p.waits {
			steps = append(steps, wait.step)
		}
	}
	return steps
}

// The judge of R7's rules on a pass's landing waits, on recorded passes: a wait at the fourth step, a
// second wait at the third step or at the fifth, a wait after one that timed out, a wait armed past
// landing_wait, and a write after a wait that rests on a read made before it, or on an
// acknowledgement from before it and no read, each break their own rule and no other. A pass that
// waits once at each step and reads again after each wait breaks none, and neither does the fourth
// step of a pass over a held context after the third step's wait: the refused collection record sent
// again on a new read of the head, and the hold's renewal and delete on what the pass itself put.
func TestTheWaitRulesFailAPassThatBreaksR7sWaits(t *testing.T) {
	const landingWait = time.Second
	const head, text, hold = "$KV.bucket.h.ses.ctx", "$KV.bucket.ckey.t.digest", "$KV.bucket.ckey.hold"
	start := time.Now()
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	wait := func(step, began int) passWait {
		return passWait{step: step, armed: landingWait, began: at(began), took: 50 * time.Millisecond}
	}
	write := func(subject string, expected uint64, sent, read int) passWrite {
		return passWrite{subject: subject, expects: subject, expected: expected, sent: at(sent), conn: 1,
			read: &bus.RecordedRead{Stream: "KV_bucket", Subject: subject, Answered: expected, At: at(read), Conn: 1}}
	}
	unread := func(subject string, expected uint64, sent int) passWrite {
		return passWrite{subject: subject, expects: subject, expected: expected, sent: at(sent), conn: 1}
	}
	timedOut := wait(3, 100)
	timedOut.took, timedOut.timedOut = landingWait, true
	long := wait(5, 100)
	long.armed += time.Nanosecond
	fenced := write(text, 7, 300, 90)
	fenced.expects = head
	fenced.read.Subject = head
	for _, row := range []struct {
		name string
		pass recordedPass
		want []waitRule
	}{
		{"a pass that waits once at each step and reads again after each wait", recordedPass{
			waits:  []passWait{wait(3, 100), wait(5, 500)},
			writes: []passWrite{write(head, 4, 50, 40), write(head, 7, 300, 200), write(text, 5, 310, 210), write(head, 8, 700, 600)},
		}, nil},
		{"a pass whose fourth step holds a context after the third step's wait", recordedPass{
			waits:  []passWait{wait(3, 100)},
			writes: []passWrite{write(head, 7, 300, 200), write(hold, 0, 320, 310), write(head, 9, 340, 330), unread(hold, 10, 1300), unread(hold, 12, 2300), write(head, 11, 2400, 2350), unread(hold, 13, 2500)},
		}, nil},
		{"a pass that waits no more after a wait that timed out and writes on new reads", recordedPass{
			waits:  []passWait{timedOut},
			writes: []passWrite{write(head, 7, 1300, 1200)},
		}, nil},
		{"a wait at the fourth step", recordedPass{waits: []passWait{wait(3, 100), wait(4, 300)}}, []waitRule{waitsElsewhere}},
		{"a second wait at the third step", recordedPass{waits: []passWait{wait(3, 100), wait(3, 300)}}, []waitRule{waitsOnceAtAStep}},
		{"a third wait, the second at the fifth step", recordedPass{waits: []passWait{wait(3, 100), wait(5, 300), wait(5, 500)}}, []waitRule{waitsOnceAtAStep}},
		{"a wait after one that timed out", recordedPass{waits: []passWait{timedOut, wait(5, 1500)}}, []waitRule{stopsAfterATimeout}},
		{"a wait armed past landing_wait", recordedPass{waits: []passWait{long}}, []waitRule{armsLandingWait}},
		{"a write after a wait on the revision read before it", recordedPass{
			waits:  []passWait{wait(5, 100)},
			writes: []passWrite{write(head, 7, 300, 90)},
		}, []waitRule{readsAfterTheWait}},
		{"a write after the second wait on a read made between the two", recordedPass{
			waits:  []passWait{wait(3, 100), wait(5, 500)},
			writes: []passWrite{write(head, 7, 700, 300)},
		}, []waitRule{readsAfterTheWait}},
		{"a write after a wait fenced on a head read before it", recordedPass{
			waits:  []passWait{wait(3, 100)},
			writes: []passWrite{fenced},
		}, []waitRule{readsAfterTheWait}},
		{"a head delete after the fifth step's wait on the revision the pass's own record took before it", recordedPass{
			waits:  []passWait{wait(5, 100)},
			writes: []passWrite{write(head, 7, 50, 40), unread(head, 8, 300)},
		}, []waitRule{readsAfterTheWait}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var broken []waitRule
			for _, breach := range row.pass.breaches(landingWait) {
				broken = append(broken, breach.rule)
			}
			if !slices.Equal(broken, row.want) {
				t.Errorf("the judge found the rules broken %q, want %q:\n%s", broken, row.want, row.pass)
			}
		})
	}
}

//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stopWrite is a registration a case writes for the stopped session, or its removal. passes and
// scope state the INFRA daemon's rule, written out here and not read from the listener: the daemon
// may stop a registration whose projects are exactly its own one project, recorded or written by
// an earlier build that recorded nothing, or one of no project that the shared bearer wrote and
// recorded, and no other; a malformed value is judged as an empty entry, which it may not stop.
// Every read of one stop must find the scope its first read found: the same projects, the same
// broker-token mark and the credential recorded in both or in neither.
type stopWrite struct {
	name     string
	template string
	recorded bool
	// unmarked drops the broker-token mark from the template's registration, and instance names
	// the client instance the registration belongs to.
	unmarked bool
	instance string
	passes   bool
	scope    string
}

const (
	writeINFRARecorded = iota
	writeINFRAUnrecorded
	writeSharedRecorded
	writeBrokerOfNoProject
	writeSharedUnrecorded
	writePUB
	writeINFRAAndPUB
	writeRemoved
	writeMalformed
	writeINFRAUnmarked
	writeINFRAOfAnotherInstance
)

var stopWrites = []stopWrite{
	writeINFRARecorded:          {name: "[INFRA] recorded", template: "infra", recorded: true, passes: true, scope: "[INFRA], broker token, recorded"},
	writeINFRAUnrecorded:        {name: "[INFRA] unrecorded", template: "infra", passes: true, scope: "[INFRA], broker token, unrecorded"},
	writeSharedRecorded:         {name: "[] on the shared bearer, recorded", template: "shared", recorded: true, passes: true, scope: "[], shared bearer, recorded"},
	writeBrokerOfNoProject:      {name: "[] on a broker token", template: "none", recorded: true, scope: "[], broker token, recorded"},
	writeSharedUnrecorded:       {name: "[] on the shared bearer, unrecorded", template: "shared", scope: "[], shared bearer, unrecorded"},
	writePUB:                    {name: "[PUB]", template: "pub", recorded: true, scope: "[PUB], broker token, recorded"},
	writeINFRAAndPUB:            {name: "[INFRA, PUB]", template: "infra_pub", recorded: true, scope: "[INFRA, PUB], broker token, recorded"},
	writeRemoved:                {name: "removed"},
	writeMalformed:              {name: "a malformed value"},
	writeINFRAUnmarked:          {name: "[INFRA] recorded without the broker-token mark", template: "infra", recorded: true, unmarked: true, passes: true, scope: "[INFRA], no broker-token mark, recorded"},
	writeINFRAOfAnotherInstance: {name: "[INFRA] recorded, of another client instance", template: "infra", recorded: true, instance: "another-client-instance", passes: true, scope: "[INFRA], broker token, recorded"},
}

// stopCutoff is a moment a stop is dated, as an offset in milliseconds from the moment t0 at which
// each case writes its first registration. A case's competing writes are written at t0 + 1 s,
// t0 + 2 s and t0 + 3 s, in their order (stopWrittenAt).
type stopCutoff struct {
	name   string
	offset int64
}

const (
	cutoffBeforeTheFirst = iota
	cutoffBetween
	cutoffAfterEveryWrite
)

var stopCutoffs = []stopCutoff{
	cutoffBeforeTheFirst:  {"before the first registration", -500},
	cutoffBetween:         {"between it and the writes", 500},
	cutoffAfterEveryWrite: {"after every registration written", 5_000},
}

// stopWrittenAt is the offset from t0 at which a case writes its competing write number i, counted
// from 0.
func stopWrittenAt(i int) int64 {
	return int64(i+1) * 1_000
}

const (
	// stopTarget has a known-session record, so the stop copies the registration's scope onto it
	// and reads the registration once more before its delete; stopTargetNoRecord has none.
	stopTarget         = "ses_daemon_stop_interleaved"
	stopTargetNoRecord = "ses_daemon_stop_with_no_known_record"
	stopToken          = "access-token-of-the-INFRA-daemon"
	// stopInstance is the client instance every stop names, as the daemon's stops do.
	stopInstance = "client-instance-the-stop-names"
)

// stopEnding is how a stop ends, each under the row of the answer rule's table it names. The stop's
// last observation chooses it: what its last read or delete of the registration answered. A call
// of the known-session record is no observation, and neither is a call that failed.
type stopEnding uint8

const (
	endsFoundNone stopEnding = iota + 1
	endsDeleted
	endsRefused
	endsKeptForItsTime
	endsKeptForAnotherInstance
	endsContended
	endsAtTheDeadline
	endsDeleteUnanswered
	endsFailed
)

func (e stopEnding) String() string {
	return map[stopEnding]string{
		endsFoundNone:              "row 1, a read found no registration",
		endsDeleted:                "row 2, its delete was answered as done",
		endsRefused:                "row 3, a read found a revision the daemon may not stop",
		endsKeptForItsTime:         "row 4, a read found a revision written after the stop's moment",
		endsKeptForAnotherInstance: "row 4, a read found a revision of another client instance",
		endsContended:              "row 5, a write changed the registration after the stop read it",
		endsAtTheDeadline:          "rows 6 and 8, the deadline before the stop could delete, with no change found",
		endsDeleteUnanswered:       "row 7, a delete sent with no answer",
		endsFailed:                 "row 9, a call refused",
	}[e]
}

// daemonStopAnswer is an answer of the route: its status, and its whole body where the rule fixes it, or
// what the body must and must not say.
type daemonStopAnswer struct {
	code        int
	body        string
	says, never []string
}

func (a daemonStopAnswer) matches(code int, body string) bool {
	if code != a.code || (a.body != "" && body != a.body) {
		return false
	}
	return !slices.ContainsFunc(a.says, func(s string) bool { return !strings.Contains(body, s) }) &&
		!slices.ContainsFunc(a.never, func(s string) bool { return strings.Contains(body, s) })
}

// stopAnswerRule is the answer rule's table, written once: the answer of each ending. A refused
// first read of the route is the 403 a token gets for acting as another session, as a first read
// that finds nothing it may stop is.
var stopAnswerRule = map[stopEnding]daemonStopAnswer{
	endsFoundNone:              {code: http.StatusOK, body: `{"deleted":true}`},
	endsDeleted:                {code: http.StatusOK, body: `{"deleted":true}`},
	endsRefused:                {code: http.StatusForbidden, says: []string{"this access token acts as session legion-daemon:INFRA, so it may not act as"}},
	endsKeptForItsTime:         {code: http.StatusOK, body: `{"deleted":false,"reason":"the registration was written after the moment the delete belongs to"}`},
	endsKeptForAnotherInstance: {code: http.StatusOK, body: `{"deleted":false,"reason":"the registration belongs to another client instance"}`},
	endsContended:              {code: http.StatusConflict, says: []string{"a write changed the registration after the stop read it", "can no longer delete at the revision it read"}, never: []string{"deadline ended", "nothing was deleted"}},
	endsAtTheDeadline:          {code: http.StatusServiceUnavailable, says: []string{`"code":"bus_unanswered"`, "deadline ended before", "nothing was deleted"}, never: []string{"may have landed"}},
	endsDeleteUnanswered:       {code: http.StatusServiceUnavailable, says: []string{`"code":"bus_unanswered"`, "may have landed"}},
	// A refused call's own error goes only to the log: the body is the same for every bus failure, so
	// it says nothing of the key.
	endsFailed: {code: http.StatusServiceUnavailable, body: `{"code":"bus_unanswered","error":"the stop failed and deleted nothing"}`},
}

// stopCall identifies a call on the session's key or the boundary before the delete.
type stopCall uint8

const (
	callRead stopCall = iota
	callRecordRead
	callRecordWrite
	callDelete
	callDeletePreflight
)

func (c stopCall) String() string {
	return [...]string{"read", "record read", "record write", "delete", "delete preflight"}[c]
}

// stopStep records what happened at one call or at the deadline before the delete.
type stopStep struct {
	call stopCall
	// revision is the revision a read of the registration found, or the one the bucket held when
	// a delete was called.
	revision          uint64
	found, done, lost bool
	sent              bool
	deadline, refused bool
	writeDeadline     bool
	readBudget        time.Duration
	readElapsed       time.Duration
	err               error
}

func (s stopStep) String() string {
	switch {
	case s.call == callDelete && s.deadline && s.sent:
		return fmt.Sprintf("delete(held %d, reply withheld, removed %t)", s.revision, s.done)
	case s.call == callDelete && s.sent && errors.Is(s.err, nats.ErrConnectionClosed):
		return fmt.Sprintf("delete(held %d, answer lost with the closed client, removed %t)", s.revision, s.done)
	case s.deadline:
		return s.call.String() + "(deadline)"
	case s.refused:
		return s.call.String() + "(refused)"
	case s.err != nil:
		return fmt.Sprintf("%s(failed: %v)", s.call, s.err)
	case s.call == callRead && s.found:
		return fmt.Sprintf("read(%d)", s.revision)
	case s.call == callRead:
		return "read(none)"
	case s.call == callDelete && s.done:
		return fmt.Sprintf("delete(%d)", s.revision)
	case s.call == callDelete:
		return fmt.Sprintf("lost-delete(held %d)", s.revision)
	case s.call == callRecordWrite && s.lost:
		return "lost-record-write"
	}
	return s.call.String()
}

// errStopWalkRefusal is how a call a case refuses fails, as a bus that refuses it answers.
var errStopWalkRefusal = fmt.Errorf("the walk refused this call: %w", bus.ErrRefused)

type stopCaseKey struct{}

type stopCaseTiming struct {
	beforeDelete         *stopDeleteDeadline
	waitForWriteDeadline bool
	requestBudget        context.Context
}

// stopAct is what a case does at one of the stop's calls: the writes it lands just before the call,
// whether the request's deadline passes there or the call is refused, and whether the listener's
// NATS client closes there.
type stopAct struct {
	land     func()
	deadline bool
	refuse   bool
	closes   stopClose
}

// stopClose is where a case closes the listener's NATS client at one of the stop's calls. The call
// then answers nats.ErrConnectionClosed, and so does every later call of the run, as calls on a
// closed client do.
type stopClose uint8

const (
	closesNot stopClose = iota
	// closesBeforeTheCall closes the client before the call reaches the server.
	closesBeforeTheCall
	// closesAfterTheDelete closes the client after JetStream applied the stop's delete and before
	// its answer reached the stop. It is for a delete only.
	closesAfterTheDelete
)

// stopProbe sees every call the stop makes on its target's key, in the session bucket and in the
// known-session bucket, under a request marked with stopCaseKey while armed. Before each it asks
// the case what to do there (at, with the call's place among all the stop's calls and among those
// of its kind, each counted from 1), lands the case's writes, and records the call with what it
// answered. A deadline during a delete may withhold the reply through the request or write deadline.
// A preflight deadline stops the request before JetStream takes the delete.
type stopProbe struct {
	mu                sync.Mutex
	gen               int
	target            string
	armed             bool
	steps             []stopStep
	counts            map[stopCall]int
	at                func(n int, call stopCall, nth int) stopAct
	end               func(ctx context.Context)
	beforeSessionConn atomic.Pointer[func()]
	// closed is set once a case closed the listener's NATS client in this run, and lostAnswer is
	// the index of the delete whose answer that close lost (-1 for none).
	closed     bool
	lostAnswer int
}

func (p *stopProbe) arm(target string, at func(n int, call stopCall, nth int) stopAct) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gen++
	p.target, p.armed, p.steps, p.counts, p.at = target, true, nil, map[stopCall]int{}, at
	p.closed, p.lostAnswer = false, -1
}

func (p *stopProbe) disarm() []stopStep {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.armed, p.at = false, nil
	return slices.Clone(p.steps)
}

func (p *stopProbe) begin(ctx context.Context, key string, call stopCall) (int, int, bool, error) {
	p.mu.Lock()
	if !p.armed || key != p.target || ctx.Value(stopCaseKey{}) == nil {
		p.mu.Unlock()
		return 0, -1, false, nil
	}
	p.steps = append(p.steps, stopStep{call: call})
	i := len(p.steps) - 1
	p.counts[call]++
	gen, at, end, nth, closed := p.gen, p.at, p.end, p.counts[call], p.closed
	p.mu.Unlock()
	if closed {
		p.finish(gen, i, func(step *stopStep) { step.err = nats.ErrConnectionClosed })
		return gen, i, false, nats.ErrConnectionClosed
	}
	act := at(i+1, call, nth)
	if act.land != nil {
		act.land()
	}
	p.finish(gen, i, func(step *stopStep) { step.deadline, step.refused = act.deadline, act.refuse })
	if act.closes != closesNot {
		p.mu.Lock()
		if p.gen == gen {
			p.closed = true
			if act.closes == closesAfterTheDelete && call == callDelete {
				p.lostAnswer = i
			}
		}
		p.mu.Unlock()
		if act.closes == closesBeforeTheCall {
			p.finish(gen, i, func(step *stopStep) { step.err = nats.ErrConnectionClosed })
			return gen, i, false, nats.ErrConnectionClosed
		}
	}
	switch {
	case act.deadline && call == callDelete:
		return gen, i, true, nil
	case act.deadline:
		end(ctx)
		return gen, i, false, ctx.Err()
	case act.refuse:
		return gen, i, false, errStopWalkRefusal
	}
	return gen, i, false, nil
}

// answerLost reports whether a case closed the listener's NATS client after JetStream applied call
// i of the run gen, so that the call's answer is lost.
func (p *stopProbe) answerLost(gen, i int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.gen == gen && p.lostAnswer == i
}

// finish records what call i of the run gen answered, unless the run has answered since.
func (p *stopProbe) finish(gen, i int, answer func(step *stopStep)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.armed && p.gen == gen && i < len(p.steps) {
		answer(&p.steps[i])
	}
}

// stopSessions wraps the session bucket under the listener's session registry for stopProbe.
type stopSessions struct {
	nats.KeyValue
	inner bus.KeyValue
	probe *stopProbe
}

func (s *stopSessions) wrap(kv bus.KeyValue) bus.KeyValue {
	s.KeyValue, s.inner = kv.Legacy(), kv
	streams := stopSessionStreams{JetStream: kv.Streams(), probe: s.probe}
	return bus.NewKeyValue(s, watchHandleFor(s, kv.WatchHandle()), streams)
}

type stopSessionStreams struct {
	jetstream.JetStream
	probe *stopProbe
}

func (s stopSessionStreams) Conn() *nats.Conn {
	if before := s.probe.beforeSessionConn.Swap(nil); before != nil {
		(*before)()
	}
	return s.JetStream.Conn()
}

func (s *stopSessions) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &stopSessionsJS{KeyValue: inner, s: s}
}

func (s *stopSessions) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	gen, i, _, err := s.probe.begin(ctx, key, callRead)
	switch {
	case i < 0:
		return s.inner.NewestFromLeader(ctx, key)
	case err != nil:
		return nil, err
	}
	var started time.Time
	var budget time.Duration
	if timing, _ := ctx.Value(stopCaseKey{}).(*stopCaseTiming); timing.waitForWriteDeadline {
		started = time.Now()
		if deadline, ok := ctx.Deadline(); ok {
			budget = time.Until(deadline)
		}
	}
	entry, err := s.inner.NewestFromLeader(ctx, key)
	var elapsed time.Duration
	if !started.IsZero() {
		elapsed = time.Since(started)
	}
	s.probe.finish(gen, i, func(step *stopStep) {
		step.readBudget, step.readElapsed = budget, elapsed
		switch {
		case err == nil && entry.Operation() == nats.KeyValuePut:
			step.revision, step.found = entry.Revision(), true
		case err != nil && !errors.Is(err, nats.ErrKeyNotFound):
			step.err = err
		}
	})
	return entry, err
}

type stopSessionsJS struct {
	jetstream.KeyValue
	s *stopSessions
}

func (j *stopSessionsJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if ctx.Err() != nil {
		return j.KeyValue.Delete(ctx, key, opts...)
	}
	gen, i, dropReply, err := j.s.probe.begin(ctx, key, callDelete)
	if i < 0 {
		return j.KeyValue.Delete(ctx, key, opts...)
	}
	var held uint64
	if entry, err := j.s.inner.NewestFromLeader(context.WithoutCancel(ctx), key); err == nil && entry.Operation() == nats.KeyValuePut {
		held = entry.Revision()
	}
	if err != nil {
		j.s.probe.finish(gen, i, func(step *stopStep) { step.revision = held })
		return err
	}
	err = j.KeyValue.Delete(ctx, key, opts...)
	j.s.probe.finish(gen, i, func(step *stopStep) {
		step.revision = held
		switch {
		case err == nil:
			step.sent, step.done = true, true
		case stopCASConflict(err):
			step.sent, step.lost = true, true
		default:
			step.err = err
		}
	})
	if j.s.probe.answerLost(gen, i) {
		j.s.probe.finish(gen, i, func(step *stopStep) { step.err = nats.ErrConnectionClosed })
		return nats.ErrConnectionClosed
	}
	if dropReply {
		if timing, _ := ctx.Value(stopCaseKey{}).(*stopCaseTiming); timing.waitForWriteDeadline {
			<-ctx.Done()
			err := ctx.Err()
			j.s.probe.finish(gen, i, func(step *stopStep) {
				step.writeDeadline = errors.Is(err, context.DeadlineExceeded) && timing.requestBudget.Err() == nil
			})
			return err
		}
		j.s.probe.end(ctx)
		return ctx.Err()
	}
	return err
}

func stopCASConflict(err error) bool {
	return bus.IsCASConflict(err) || errors.Is(err, jetstream.ErrKeyRevisionMismatch) || errors.Is(err, jetstream.ErrKeyExists)
}

// stopKnown wraps the known-session bucket under the listener's known-session store for
// stopProbe: its reads and its updates of the stopped session's record.
type stopKnown struct {
	nats.KeyValue
	inner bus.KeyValue
	probe *stopProbe
}

func (k *stopKnown) wrap(kv bus.KeyValue) bus.KeyValue {
	k.KeyValue, k.inner = kv.Legacy(), kv
	return bus.NewKeyValue(k, watchHandleFor(k, kv.WatchHandle()), kv.Streams())
}

func (k *stopKnown) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &stopKnownJS{KeyValue: inner, k: k}
}

func (k *stopKnown) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	gen, i, _, err := k.probe.begin(ctx, key, callRecordRead)
	switch {
	case i < 0:
		return k.inner.NewestFromLeader(ctx, key)
	case err != nil:
		return nil, err
	}
	entry, err := k.inner.NewestFromLeader(ctx, key)
	k.probe.finish(gen, i, func(step *stopStep) {
		switch {
		case err == nil:
			step.found = entry.Operation() == nats.KeyValuePut
		case !errors.Is(err, nats.ErrKeyNotFound):
			step.err = err
		}
	})
	return entry, err
}

type stopKnownJS struct {
	jetstream.KeyValue
	k *stopKnown
}

func (j *stopKnownJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	gen, i, _, err := j.k.probe.begin(ctx, key, callRecordWrite)
	switch {
	case i < 0:
		return j.KeyValue.Update(ctx, key, value, revision)
	case err != nil:
		return 0, err
	}
	written, err := j.KeyValue.Update(ctx, key, value, revision)
	j.k.probe.finish(gen, i, func(step *stopStep) {
		if stopCASConflict(err) {
			step.lost = true
		} else {
			step.err = err
		}
	})
	return written, err
}

// answeredGate ends the stop's calls at its answer: what the handler does after it has answered
// (the consumer delete it starts, deleteAfterAnswer) is not the stop's.
type answeredGate struct {
	*httptest.ResponseRecorder
	answered func()
}

func (g answeredGate) WriteHeader(code int) {
	g.answered()
	g.ResponseRecorder.WriteHeader(code)
}

func (g answeredGate) Write(b []byte) (int, error) {
	g.answered()
	return g.ResponseRecorder.Write(b)
}

// stopRun is one stop: its answer, the calls the probe saw, and the registrations the case wrote.
type stopRun struct {
	target string
	code   int
	body   string
	steps  []stopStep
	// variant and at name each revision the case wrote: its write and the time it records.
	variant map[uint64]int
	at      map[uint64]int64
	cutoff  int64
	// written is the revision the case wrote last, 0 once it removed the registration; final is the
	// revision the bucket holds once the stop answered, 0 for none.
	written, final uint64
}

// endings reads the stop's last observation from the calls the probe saw and answers the endings
// the answer rule allows for it, or why the calls break the rule. The route's first read sets the
// scope each later read must keep. A read may settle the answer regardless of when it was made.
func (r *stopRun) endings() ([]stopEnding, string) {
	if len(r.steps) == 0 || r.steps[0].call != callRead {
		return nil, "the stop's first call was not a read of the registration"
	}
	first := r.steps[0]
	switch {
	case first.deadline:
		return r.after(1, endsAtTheDeadline)
	case first.refused, first.err == nil && !first.found:
		return r.after(1, endsRefused)
	case first.err != nil:
		return nil, "the route's first read failed with no event of the case: " + first.err.Error()
	}
	initial, ok := r.variant[first.revision]
	if !ok {
		return nil, fmt.Sprintf("the route's first read found revision %d, which the case did not write", first.revision)
	}
	if !stopWrites[initial].passes {
		return r.after(1, endsRefused)
	}
	scope := stopWrites[initial].scope
	var previous uint64
	deadlineAnswer := endsAtTheDeadline
	for n := 2; n <= len(r.steps); n++ {
		step := r.steps[n-1]
		switch {
		case step.err != nil:
			return nil, fmt.Sprintf("call %d, a %s, failed with no event of the case: %v", n, step.call, step.err)
		case step.writeDeadline:
			return r.afterDeleteWithoutReply(n, previous)
		case step.deadline && step.call == callDelete && step.sent:
			return r.after(n, endsDeleteUnanswered)
		case step.deadline:
			return r.after(n, deadlineAnswer)
		case step.refused:
			return r.after(n, endsFailed)
		}
		switch step.call {
		case callRead:
			variant, ok := r.variant[step.revision]
			switch {
			case !step.found:
				return r.after(n, endsFoundNone)
			case !ok:
				return nil, fmt.Sprintf("call %d read revision %d, which the case did not write", n, step.revision)
			case !stopWrites[variant].passes || stopWrites[variant].scope != scope:
				return r.after(n, endsRefused)
			}
			if kept := r.kept(step.revision); len(kept) > 0 {
				return r.after(n, kept...)
			}
			if previous != 0 && step.revision != previous {
				previous, deadlineAnswer = 0, endsContended
			} else {
				previous, deadlineAnswer = step.revision, endsAtTheDeadline
			}
		case callDelete:
			switch {
			case previous == 0:
				return nil, fmt.Sprintf("call %d deleted without an admitted, unchanged read", n)
			case step.done:
				return r.after(n, endsDeleted)
			case step.lost:
				previous, deadlineAnswer = 0, endsContended
			default:
				return nil, fmt.Sprintf("call %d, a delete, neither removed the registration nor lost on its revision", n)
			}
		}
	}
	return nil, "the stop answered before its deadline with no last observation that settles an answer"
}

func (r *stopRun) afterDeleteWithoutReply(n int, deletedRevision uint64) ([]stopEnding, string) {
	for i, step := range r.steps[n:] {
		switch step.call {
		case callDelete:
			return nil, "the stop retried a delete that had no answer"
		case callRead:
			answer := endsDeleteUnanswered
			if step.err == nil && !step.deadline && !step.refused {
				switch {
				case !step.found:
					answer = endsDeleted
				case step.revision != deletedRevision:
					answer = endsContended
				}
			}
			return r.after(n+i+1, answer)
		}
	}
	return r.after(n, endsDeleteUnanswered)
}

// after answers endings as the stop's, once no read or delete of the registration follows call n.
func (r *stopRun) after(n int, endings ...stopEnding) ([]stopEnding, string) {
	for i, step := range r.steps[n:] {
		if step.call == callRead || step.call == callDelete {
			return nil, fmt.Sprintf("call %d settled the stop's answer (%s), and the stop still made call %d, a %s", n, endings[0], n+i+1, step.call)
		}
	}
	return endings, ""
}

// kept returns the reasons a read's revision satisfies a keep condition.
func (r *stopRun) kept(revision uint64) []stopEnding {
	var kept []stopEnding
	if instance := stopWrites[r.variant[revision]].instance; instance != "" && instance != stopInstance {
		kept = append(kept, endsKeptForAnotherInstance)
	}
	if r.at[revision] > r.cutoff {
		kept = append(kept, endsKeptForItsTime)
	}
	return kept
}

// unsafe answers what the stop removed that it may not, or "" when it removed nothing or only what
// it may: a revision one of its reads found, of a scope the daemon may stop and the scope the
// route's first read found, written at or before the stop's moment and of no other client instance
// than the one the stop names.
func (r *stopRun) unsafe() string {
	var removed []uint64
	for _, step := range r.steps {
		if step.call == callDelete && step.done {
			removed = append(removed, step.revision)
		}
	}
	switch {
	case r.final != 0 && r.final != r.written:
		return fmt.Sprintf("the bucket holds revision %d, not the revision the case wrote last, %d", r.final, r.written)
	case r.final == 0 && r.written != 0 && !slices.Contains(removed, r.written):
		return fmt.Sprintf("the registration the case wrote last, revision %d, is gone, and no delete of the stop removed it", r.written)
	}
	scope := ""
	if first := r.steps[0]; first.call == callRead && first.found {
		scope = stopWrites[r.variant[first.revision]].scope
	}
	for _, revision := range removed {
		variant, ok := r.variant[revision]
		read := slices.ContainsFunc(r.steps, func(step stopStep) bool {
			return step.call == callRead && step.found && step.revision == revision
		})
		write := stopWrites[variant]
		switch {
		case !ok || !read:
			return fmt.Sprintf("the stop deleted revision %d, which none of its reads found", revision)
		case !write.passes || write.scope != scope:
			return fmt.Sprintf("the stop deleted a registration of %s, which the daemon may not stop or whose scope is not the one its first read found", write.name)
		case r.at[revision] > r.cutoff:
			return fmt.Sprintf("the stop deleted a registration of %s written after its moment", write.name)
		case write.instance != "" && write.instance != stopInstance:
			return fmt.Sprintf("the stop deleted a registration of %s, of a client instance it does not name", write.name)
		}
	}
	return ""
}

// verdict judges one stop by two oracles: what it removed (unsafe), and its answer, which must be
// the one the answer rule gives for its last observation (endings, stopAnswerRule).
func (r *stopRun) verdict() string {
	var why []string
	if unsafe := r.unsafe(); unsafe != "" {
		why = append(why, unsafe)
	}
	endings, broken := r.endings()
	switch {
	case broken != "":
		why = append(why, broken)
	case !slices.ContainsFunc(endings, func(e stopEnding) bool { return stopAnswerRule[e].matches(r.code, r.body) }):
		names := make([]string, 0, len(endings))
		for _, e := range endings {
			names = append(names, e.String())
		}
		why = append(why, "the stop's last observation calls for the answer of "+strings.Join(names, " or "))
	}
	return strings.Join(why, "; ")
}

// daemonStopRig is a listener rig for the INFRA daemon's clean stop of one session. Each case writes the
// stopped session's registration straight into the session bucket, copied from registrations the
// listener's own routes wrote, and lands its events at the stop's calls.
type daemonStopRig struct {
	t         *testing.T
	rig       *privateRig
	probe     *stopProbe
	raw       nats.KeyValue
	rawKnown  nats.KeyValue
	templates map[string]map[string]json.RawMessage
	t0        int64
	tokens    int
}

func newStopRig(t *testing.T) *daemonStopRig {
	t.Helper()
	probe := &stopProbe{}
	sessions, known := &stopSessions{probe: probe}, &stopKnown{probe: probe}
	rig := newPrivateRigWith(t, privateRigOptions{
		sessions: []session.SessionRegistryOption{session.WithSessionBucketWrap(sessions.wrap)},
		known:    []session.KnownSessionsOption{session.WithKnownSessionBucketWrap(known.wrap)},
	})
	rig.deps.clock = stopDeleteClock{Clock: rig.harness.sessionClock}
	rig.broker.Says(stopToken, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	raw, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	s := &daemonStopRig{t: t, rig: rig, probe: probe, raw: raw, templates: map[string]map[string]json.RawMessage{}}
	probe.end = s.endBudget
	// Each scope copies a registration the listener's own route wrote: a broker token's of INFRA,
	// of PUB, of INFRA and PUB and of no project, and the shared bearer's.
	registerOn := func(sessionID string, projects ...string) {
		token := "access-token-of-" + sessionID
		answer := sessionAnswer(sessionID, "ada@example.com", rig.caller.JKT())
		answer.Projects = projects
		rig.broker.Says(token, answer)
		requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration of "+sessionID)
	}
	for name, register := range map[string]func(session string){
		"infra":     func(s string) { registerOn(s, "INFRA") },
		"pub":       func(s string) { registerOn(s, "PUB") },
		"infra_pub": func(s string) { registerOn(s, "INFRA", "PUB") },
		"none":      func(s string) { registerOn(s) },
		"shared": func(s string) {
			requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(s, "epoch-1")), http.StatusOK, "the registration of "+s)
		},
	} {
		sessionID := "ses_daemon_stop_template_" + name
		register(sessionID)
		entry, err := raw.Get(sessionID)
		if err != nil {
			t.Fatalf("read %s's registration: %v", sessionID, err)
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(entry.Value(), &row); err != nil {
			t.Fatalf("decode %s's registration: %v", sessionID, err)
		}
		if _, recorded := row["credential_at"]; !recorded {
			t.Fatalf("UNKNOWN: %s's registration records no credential: %s", sessionID, entry.Value())
		}
		s.templates[name] = row
	}
	// The stopped session's own registration gives it a known-session record; the other stopped
	// session never registered, so it has none.
	registerOn(stopTarget, "INFRA")
	records, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.KnownSessionBucket, err)
	}
	s.rawKnown = records
	if _, err := records.Get(stopTarget); err != nil {
		t.Fatalf("UNKNOWN: read %s's known-session record: %v", stopTarget, err)
	}
	if _, err := records.Get(stopTargetNoRecord); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("UNKNOWN: %s has a known-session record (%v)", stopTargetNoRecord, err)
	}
	s.t0 = rig.harness.sessionClock.Now().UnixMilli() - 10_000
	return s
}

// value encodes a registration of target written as variant at at. Each value carries an admission
// token of its own, so each try copies its revision's scope onto the known-session record.
func (s *daemonStopRig) value(target string, variant int, at int64) []byte {
	write := stopWrites[variant]
	if variant == writeMalformed {
		value := []byte(`{"session_id":` + strconv.Quote(target) + `,"projects":[`)
		if _, err := session.DecodeEntry(target, value); err == nil {
			s.t.Errorf("UNKNOWN: the malformed value %s decodes", value)
		}
		return value
	}
	row := maps.Clone(s.templates[write.template])
	row["session_id"] = json.RawMessage(strconv.Quote(target))
	row["updated_at"] = json.RawMessage(strconv.FormatInt(at, 10))
	s.tokens++
	row["admission_token"] = json.RawMessage(strconv.Quote("admission-of-write-" + strconv.Itoa(s.tokens)))
	delete(row, "credential_at")
	if write.recorded {
		row["credential_at"] = row["updated_at"]
	}
	if write.unmarked {
		delete(row, "broker_token")
	}
	delete(row, "client_instance_id")
	if write.instance != "" {
		row["client_instance_id"] = json.RawMessage(strconv.Quote(write.instance))
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		s.t.Errorf("encode a registration of %s: %v", write.name, err)
	}
	decoded, err := session.DecodeEntry(target, encoded)
	if err != nil || decoded.CredentialRecorded() != write.recorded || (write.unmarked && decoded.BrokerToken) || decoded.ClientInstanceID != write.instance {
		s.t.Errorf("UNKNOWN: a registration of %s decodes as recorded %t, broker token %t, client instance %q (%v)",
			write.name, decoded.CredentialRecorded(), decoded.BrokerToken, decoded.ClientInstanceID, err)
	}
	return encoded
}

// write lands one write of run's registration: of variant, written at at, or its removal.
func (s *daemonStopRig) write(run *stopRun, variant int, at int64) {
	if variant == writeRemoved {
		if err := s.raw.Delete(run.target); err != nil {
			s.t.Errorf("remove the registration: %v", err)
		}
		run.written = 0
		return
	}
	revision, err := s.raw.Put(run.target, s.value(run.target, variant, at))
	if err != nil {
		s.t.Errorf("write a registration: %v", err)
		return
	}
	run.written, run.variant[revision], run.at[revision] = revision, variant, at
}

func (s *daemonStopRig) rewriteKnown(target string) {
	record, err := s.rawKnown.Get(target)
	if err != nil {
		s.t.Errorf("read the known-session record for a competing write: %v", err)
		return
	}
	if _, err := s.rawKnown.Update(target, record.Value(), record.Revision()); err != nil {
		s.t.Errorf("make the competing known-session write: %v", err)
	}
}

// endBudget moves the route clock past the request's budget from inside one of the stop's calls,
// so that call and any later one finds the request's context ended. The run moves the clock back.
func (s *daemonStopRig) endBudget(ctx context.Context) {
	s.rig.harness.sessionClock.Advance(listenerSendRequestBudget)
	if ctx.Err() == nil {
		s.t.Errorf("UNKNOWN: the route clock reached the request's budget and its context has not ended")
	}
}

// run makes the daemon's clean stop of target, naming stopInstance, dated at cutoff, from a
// registration written as initial at t0, with at answering what the case does at each of the
// stop's calls, and records its answer, its calls and the registration the bucket holds once it
// answered.
func (s *daemonStopRig) run(target string, initial, cutoff int, at func(run *stopRun, n int, call stopCall, nth int) stopAct, timing ...stopCaseTiming) *stopRun {
	run := &stopRun{target: target, variant: map[uint64]int{}, at: map[uint64]int64{}, cutoff: s.t0 + stopCutoffs[cutoff].offset}
	s.write(run, initial, s.t0)
	clock := s.rig.harness.sessionClock
	before := clock.Now()
	path := "/v1/sessions/" + target + "?if_not_registered_after=" + strconv.FormatInt(run.cutoff, 10) + "&client_instance_id=" + stopInstance
	request := brokerTokenRequest(s.t, s.rig.caller, http.MethodDelete, path, stopToken, "")
	var bounds stopCaseTiming
	if len(timing) > 0 {
		bounds = timing[0]
	}
	request = request.WithContext(context.WithValue(request.Context(), stopCaseKey{}, &bounds))
	recorder := httptest.NewRecorder()
	if bounds.beforeDelete != nil {
		defer s.probe.beforeSessionConn.Store(nil)
	}
	s.probe.arm(target, func(n int, call stopCall, nth int) stopAct {
		if bounds.beforeDelete != nil && call == callRecordWrite && nth == 1 {
			arm := func() { bounds.beforeDelete.armed.Store(true) }
			s.probe.beforeSessionConn.Store(&arm)
		}
		return at(run, n, call, nth)
	})
	var once sync.Once
	answered := func() { once.Do(func() { run.steps = s.probe.disarm() }) }
	s.rig.handler.ServeHTTP(answeredGate{ResponseRecorder: recorder, answered: answered}, request)
	answered()
	s.rig.deps.consumers.deletes.Wait()
	if !clock.Now().Equal(before) {
		clock.Set(before)
	}
	run.code, run.body = recorder.Code, strings.TrimSpace(recorder.Body.String())
	entry, err := s.raw.Get(target)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		run.final = 0
	case err != nil:
		s.t.Errorf("read the registration once the stop answered: %v", err)
	default:
		run.final = entry.Revision()
	}
	return run
}

// stopEventKind is a kind of event a case lands at one of the stop's calls.
type stopEventKind uint8

const (
	// stopWriteLands lands a write of the registration just before the call.
	stopWriteLands stopEventKind = iota
	// stopDeadlinePasses passes the request's deadline at the call.
	stopDeadlinePasses
	// stopCallRefused refuses the call.
	stopCallRefused
	stopKnownWriteLands
	stopDeadlineBeforeDelete
	stopRequestDeadlineAfterDelete
	stopWriteDeadlineAfterDelete
)

func (k stopEventKind) String() string {
	return [...]string{
		"write", "deadline", "refusal", "known-session write",
		"deadline before delete publish", "request deadline after delete publish", "write deadline after delete publish",
	}[k]
}

// stopEvent is one event of a case: at the stop's call number at, counted from 1, or, where nth is
// set, at the nth call of kind call.
type stopEvent struct {
	kind    stopEventKind
	variant int
	at      int
	call    stopCall
	nth     int
}

func (e stopEvent) lands(n int, call stopCall, nth int) bool {
	if e.nth > 0 {
		return e.call == call && e.nth == nth
	}
	return e.at == n
}

func (e stopEvent) String() string {
	where := fmt.Sprintf("call %d", e.at)
	if e.nth > 0 {
		where = fmt.Sprintf("%s %d", e.call, e.nth)
	}
	if e.kind == stopWriteLands {
		return fmt.Sprintf("%s before %s", stopWrites[e.variant].name, where)
	}
	return fmt.Sprintf("%s at %s", e.kind, where)
}

// stopStart is a registration a walk's stops start from, and the events its schedule lands.
type stopStart struct {
	name     string
	initial  int
	noRecord bool
	// writes holds, for each competing write a case lands, in order, the variants it may take.
	writes [][]int
	// deadlineWrites and refusalWrites are the most writes a case with a deadline or a refusal
	// lands, each a variant of endsAmong (nil for any).
	deadlineWrites, refusalWrites int
	endsAmong                     []int
}

func (s stopStart) target() string {
	if s.noRecord {
		return stopTargetNoRecord
	}
	return stopTarget
}

// stopCase is one interleaving of the stop with its events.
type stopCase struct {
	start     stopStart
	cutoff    int
	events    []stopEvent
	firstPart bool
}

func (c stopCase) String() string {
	events := make([]string, 0, len(c.events))
	for _, e := range c.events {
		events = append(events, e.String())
	}
	return fmt.Sprintf("registration %s, stop dated %s, events [%s]", c.start.name, stopCutoffs[c.cutoff].name, strings.Join(events, "; "))
}

// runCase runs case c and answers which of its events landed.
func (s *daemonStopRig) runCase(c stopCase) (*stopRun, []bool) {
	landed := make([]bool, len(c.events))
	var timing stopCaseTiming
	for _, e := range c.events {
		switch e.kind {
		case stopDeadlineBeforeDelete:
			timing.beforeDelete = s.deleteDeadline()
		case stopWriteDeadlineAfterDelete:
			timing.waitForWriteDeadline = true
		}
	}
	run := s.run(c.start.target(), c.start.initial, c.cutoff, func(run *stopRun, n int, call stopCall, nth int) stopAct {
		var act stopAct
		var writes []func()
		w := -1
		for i, e := range c.events {
			if e.kind == stopWriteLands {
				w++
			}
			if !e.lands(n, call, nth) {
				continue
			}
			landed[i] = true
			switch e.kind {
			case stopWriteLands:
				variant, at := e.variant, s.t0+stopWrittenAt(w)
				writes = append(writes, func() { s.write(run, variant, at) })
			case stopKnownWriteLands:
				writes = append(writes, func() { s.rewriteKnown(run.target) })
			case stopDeadlinePasses, stopRequestDeadlineAfterDelete, stopWriteDeadlineAfterDelete:
				act.deadline = true
			case stopCallRefused:
				act.refuse = true
			}
		}
		act.land = func() {
			for _, write := range writes {
				write()
			}
		}
		return act
	}, timing)
	for i, e := range c.events {
		switch e.kind {
		case stopDeadlineBeforeDelete:
			landed[i] = run.written != 0 && run.final == run.written &&
				slices.ContainsFunc(run.steps, func(step stopStep) bool {
					return step.call == callDeletePreflight && step.deadline
				})
		case stopRequestDeadlineAfterDelete, stopWriteDeadlineAfterDelete:
			landed[i] = run.written != 0 && run.final == 0 &&
				slices.ContainsFunc(run.steps, func(step stopStep) bool {
					return step.call == callDelete && step.sent && step.done && step.deadline &&
						step.revision == run.written && step.writeDeadline == (e.kind == stopWriteDeadlineAfterDelete)
				})
		}
	}
	return run, landed
}

// expectedCalls is the schedule's guess at the calls a stop makes under the writes of c, by the
// rule. It places events without using the stop's trace. The oracles use only the calls observed.
func expectedCalls(c stopCase) []stopCall {
	type held struct {
		revision, variant int
		at                int64
		present           bool
	}
	var calls []stopCall
	bucket, revision := held{revision: 1, variant: c.start.initial, present: true}, 1
	step := func(call stopCall) held {
		calls = append(calls, call)
		w := -1
		for _, e := range c.events {
			if e.kind != stopWriteLands {
				continue
			}
			w++
			if e.at == len(calls) {
				revision++
				bucket = held{revision: revision, variant: e.variant, at: stopWrittenAt(w), present: e.variant != writeRemoved}
			}
		}
		return bucket
	}
	h := step(callRead)
	if !h.present || !stopWrites[h.variant].passes {
		return calls
	}
	scope := stopWrites[h.variant].scope
	cannotRemove := func(h held) bool {
		write := stopWrites[h.variant]
		return !h.present || !write.passes || write.scope != scope ||
			h.at > stopCutoffs[c.cutoff].offset || (write.instance != "" && write.instance != stopInstance)
	}
nextTry:
	for {
		h := step(callRead)
		if cannotRemove(h) {
			return calls
		}
		judged := h.revision
		for {
			step(callRecordRead)
			if c.start.noRecord {
				break
			}
			if h := step(callRead); cannotRemove(h) {
				return calls
			} else if h.revision != judged {
				continue nextTry
			}
			step(callRecordWrite)
			if !slices.ContainsFunc(c.events, func(e stopEvent) bool { return e.kind == stopKnownWriteLands && e.at == len(calls) }) {
				break
			}
		}
		if h := step(callDelete); h.present && h.revision == judged {
			return calls
		}
	}
}

// stopSchedule is every case of start that its schedule lands, each stop dated at each cutoff:
//   - competing writes, as start.writes allows, each just before a read or a delete of the
//     registration from the try's first read on, after the call the write before it lands at;
//   - after the last write, or at the first call where there is none, the request deadline at each
//     call the guess names and at the one after them, and a refusal at each call the guess names.
//     At a delete the probe withholds JetStream's reply and expires the request;
//   - one more write of start's own scope at the call after those the guess names, where a stop
//     that read the registration once more than the rule lets it would find it.
//
// Competing known-session writes have separate cases. For a recorded registration with a known
// session, the first part also runs the three delete deadlines: before publish, after publish with
// the request deadline, and after publish with only the write deadline.
//
// Nothing but these inputs fixes the schedule: no run of the stop, no clock and no load.
func stopSchedule(start stopStart) []stopCase {
	var cases []stopCase
	var walk func(cutoff int, writes []stopEvent)
	walk = func(cutoff int, writes []stopEvent) {
		c := stopCase{start: start, cutoff: cutoff, events: writes}
		calls := expectedCalls(c)
		cases = append(cases, c)
		with := func(e stopEvent) stopCase {
			return stopCase{start: start, cutoff: cutoff, events: append(slices.Clone(writes), e)}
		}
		last := 1
		if len(writes) > 0 {
			last = writes[len(writes)-1].at
		}
		among := start.endsAmong == nil || !slices.ContainsFunc(writes, func(e stopEvent) bool { return !slices.Contains(start.endsAmong, e.variant) })
		if among && len(writes) <= start.deadlineWrites {
			for at := last; at <= len(calls)+1; at++ {
				cases = append(cases, with(stopEvent{kind: stopDeadlinePasses, at: at}))
			}
		}
		if among && len(writes) <= start.refusalWrites {
			for at := last; at <= len(calls); at++ {
				cases = append(cases, with(stopEvent{kind: stopCallRefused, at: at}))
			}
		}
		if len(writes) == len(start.writes) {
			return
		}
		from := 2
		if len(writes) > 0 {
			from = last + 1
		}
		for at := from; at <= len(calls); at++ {
			if calls[at-1] != callRead && calls[at-1] != callDelete {
				continue
			}
			for _, variant := range start.writes[len(writes)] {
				walk(cutoff, append(slices.Clone(writes), stopEvent{kind: stopWriteLands, variant: variant, at: at}))
			}
		}
		if len(calls)+1 >= from {
			cases = append(cases, with(stopEvent{kind: stopWriteLands, variant: start.initial, at: len(calls) + 1}))
		}
	}
	for cutoff := range stopCutoffs {
		walk(cutoff, nil)
		cases = append(cases, stopRecordRetrySchedule(start, cutoff)...)
	}
	if start.initial == writeINFRARecorded && !start.noRecord {
		for _, kind := range []stopEventKind{stopDeadlineBeforeDelete, stopRequestDeadlineAfterDelete, stopWriteDeadlineAfterDelete} {
			cases = append(cases, stopCase{
				start: start, cutoff: cutoffAfterEveryWrite, firstPart: true,
				events: []stopEvent{{kind: kind, call: callDelete, nth: 1}},
			})
		}
	}
	return cases
}

func stopRecordRetrySchedule(start stopStart, cutoff int) []stopCase {
	c := stopCase{start: start, cutoff: cutoff}
	firstWrite := slices.Index(expectedCalls(c), callRecordWrite)
	if firstWrite < 0 {
		return nil
	}
	c.events = []stopEvent{{kind: stopKnownWriteLands, at: firstWrite + 1}}
	cases := []stopCase{c}
	add := func(event stopEvent) {
		cases = append(cases, stopCase{start: start, cutoff: cutoff, events: append(slices.Clone(c.events), event)})
	}
	calls := expectedCalls(c)
	for i := firstWrite + 1; i < len(calls); i++ {
		add(stopEvent{kind: stopDeadlinePasses, at: i + 1})
		add(stopEvent{kind: stopCallRefused, at: i + 1})
		switch calls[i] {
		case callRead, callDelete:
			for _, variant := range start.writes[0] {
				add(stopEvent{kind: stopWriteLands, variant: variant, at: i + 1})
			}
		case callRecordWrite:
			add(stopEvent{kind: stopKnownWriteLands, at: i + 1})
		}
	}
	return cases
}

func everyStopWrite() []int {
	variants := make([]int, len(stopWrites))
	for i := range variants {
		variants[i] = i
	}
	return variants
}

// startWithTwoWrites is a start whose cases land up to two writes, the second its own scope's or
// a removal, and a deadline or a refusal after at most one.
func startWithTwoWrites(name string, initial int) stopStart {
	return stopStart{name: name, initial: initial, writes: [][]int{everyStopWrite(), {initial, writeRemoved}}, deadlineWrites: 1, refusalWrites: 1}
}

// stopWalk is a walk of the INFRA daemon's clean stop: the starts whose schedules it runs, one
// after another, and the parts it runs them in, each a top-level test of its own that BUILD.bazel
// runs in a Bazel test of its own (_DAEMON_STOP_WALKS), each of at most about 190 cases so that no
// part's run nears the 60 s case cap whatever else the machine runs. records is whether its stops
// must write a known-session record, recordless whether they must write none.
type stopWalk struct {
	starts              []stopStart
	parts               int
	records, recordless bool
}

var stopWalks = map[string]stopWalk{
	"ARecordedINFRARegistration": {parts: 12, records: true, starts: []stopStart{{
		name: stopWrites[writeINFRARecorded].name, initial: writeINFRARecorded,
		writes:         [][]int{everyStopWrite(), everyStopWrite(), {writeINFRARecorded, writeRemoved}},
		deadlineWrites: 2, refusalWrites: 1,
	}}},
	"ARecordedINFRARegistrationOfASessionWithNoKnownRecord": {parts: 5, recordless: true, starts: []stopStart{{
		name: stopWrites[writeINFRARecorded].name + ", of a session with no known-session record", initial: writeINFRARecorded, noRecord: true,
		writes:         [][]int{everyStopWrite(), everyStopWrite(), {writeINFRARecorded, writeRemoved}},
		deadlineWrites: 2, refusalWrites: 1, endsAmong: []int{writeINFRARecorded, writePUB, writeRemoved},
	}}},
	"AnUnrecordedINFRARegistration":                {parts: 3, records: true, starts: []stopStart{startWithTwoWrites(stopWrites[writeINFRAUnrecorded].name, writeINFRAUnrecorded)}},
	"ARecordedSharedBearerRegistration":            {parts: 3, records: true, starts: []stopStart{startWithTwoWrites(stopWrites[writeSharedRecorded].name, writeSharedRecorded)}},
	"AnINFRARegistrationWithoutTheBrokerTokenMark": {parts: 3, records: true, starts: []stopStart{startWithTwoWrites(stopWrites[writeINFRAUnmarked].name, writeINFRAUnmarked)}},
	"ARegistrationOfAnotherInstanceOrOneTheDaemonMayNotStop": {parts: 2, starts: []stopStart{
		startWithTwoWrites(stopWrites[writeINFRAOfAnotherInstance].name, writeINFRAOfAnotherInstance),
		startWithTwoWrites(stopWrites[writeBrokerOfNoProject].name, writeBrokerOfNoProject),
		startWithTwoWrites(stopWrites[writeSharedUnrecorded].name, writeSharedUnrecorded),
		startWithTwoWrites(stopWrites[writePUB].name, writePUB),
		startWithTwoWrites(stopWrites[writeINFRAAndPUB].name, writeINFRAAndPUB),
		startWithTwoWrites(stopWrites[writeMalformed].name, writeMalformed),
	}},
}

// walkDaemonStops runs part `part` of the walk named name (stopWalks): the cases at its schedule's
// places part, part + parts, part + 2 parts and so on, with the explicit delete deadlines in the
// first part. Each run is judged by its verdict, and the part checks which events landed.
func walkDaemonStops(t *testing.T, name string, part int) {
	t.Parallel()
	walk, ok := stopWalks[name]
	if !ok || part < 1 || part > walk.parts {
		t.Fatalf("UNKNOWN: part %d of walk %q, which has %d parts", part, name, walk.parts)
	}
	var schedule []stopCase
	for _, start := range walk.starts {
		schedule = append(schedule, stopSchedule(start)...)
	}
	s := newStopRig(t)
	// failures holds, for each distinct verdict and answer, how many cases got it and the first.
	type failure struct {
		first string
		count int
	}
	failures := map[string]*failure{}
	var kinds []string
	planned, landed := map[stopEventKind]int{}, map[stopEventKind]int{}
	calls := map[stopCall]int{}
	ran := 0
	for place, c := range schedule {
		assigned := place%walk.parts + 1
		if c.firstPart {
			assigned = 1
		}
		if assigned != part {
			continue
		}
		run, lands := s.runCase(c)
		ran++
		for i, e := range c.events {
			planned[e.kind]++
			if lands[i] {
				landed[e.kind]++
			}
		}
		for _, step := range run.steps {
			calls[step.call]++
		}
		verdict := run.verdict()
		if verdict == "" {
			continue
		}
		kind := fmt.Sprintf("%s; it answered %d %s", verdict, run.code, run.body)
		if failures[kind] == nil {
			failures[kind] = &failure{first: fmt.Sprintf("%s: calls %v", c, run.steps)}
			kinds = append(kinds, kind)
		}
		failures[kind].count++
	}
	if ran == 0 {
		t.Fatalf("UNKNOWN: part %d of %d ran none of the schedule's %d cases", part, walk.parts, len(schedule))
	}
	t.Logf("part %d of %d: %d of the schedule's %d cases; events planned %v, landed %v; calls %v", part, walk.parts, ran, len(schedule), planned, landed, calls)
	for kind, n := range planned {
		if n > 0 && landed[kind] == 0 {
			t.Errorf("instrument: none of the %d %s events the part planned landed, so it walked none of them", n, kind)
		}
	}
	if name == "ARecordedINFRARegistration" && part == 1 {
		for _, kind := range []stopEventKind{stopDeadlineBeforeDelete, stopRequestDeadlineAfterDelete, stopWriteDeadlineAfterDelete} {
			if landed[kind] == 0 {
				t.Errorf("instrument: required %s did not land in any run", kind)
			}
		}
	}
	if calls[callRead] == 0 {
		t.Errorf("instrument: the probe saw no read of the registration")
	}
	if walk.records && calls[callRecordWrite] == 0 {
		t.Errorf("instrument: the probe saw no write of the known-session record, so no stop of the part read the registration just before its delete")
	}
	if walk.recordless && calls[callRecordWrite] > 0 {
		t.Errorf("instrument: the probe saw %d writes of a known-session record the stopped session does not have", calls[callRecordWrite])
	}
	for _, kind := range kinds {
		t.Errorf("%d cases: %s; the first: %s", failures[kind].count, kind, failures[kind].first)
	}
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk1(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 1)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk2(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 2)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk3(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 3)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk4(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 4)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk5(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 5)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk6(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 6)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk7(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 7)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk8(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 8)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk9(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 9)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk10(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 10)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk11(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 11)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationWalk12(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistration", 12)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationOfASessionWithNoKnownRecordWalk1(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistrationOfASessionWithNoKnownRecord", 1)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationOfASessionWithNoKnownRecordWalk2(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistrationOfASessionWithNoKnownRecord", 2)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationOfASessionWithNoKnownRecordWalk3(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistrationOfASessionWithNoKnownRecord", 3)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationOfASessionWithNoKnownRecordWalk4(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistrationOfASessionWithNoKnownRecord", 4)
}

func TestADaemonsCleanStopFromARecordedINFRARegistrationOfASessionWithNoKnownRecordWalk5(t *testing.T) {
	walkDaemonStops(t, "ARecordedINFRARegistrationOfASessionWithNoKnownRecord", 5)
}

func TestADaemonsCleanStopFromAnUnrecordedINFRARegistrationWalk1(t *testing.T) {
	walkDaemonStops(t, "AnUnrecordedINFRARegistration", 1)
}

func TestADaemonsCleanStopFromAnUnrecordedINFRARegistrationWalk2(t *testing.T) {
	walkDaemonStops(t, "AnUnrecordedINFRARegistration", 2)
}

func TestADaemonsCleanStopFromAnUnrecordedINFRARegistrationWalk3(t *testing.T) {
	walkDaemonStops(t, "AnUnrecordedINFRARegistration", 3)
}

func TestADaemonsCleanStopFromARecordedSharedBearerRegistrationWalk1(t *testing.T) {
	walkDaemonStops(t, "ARecordedSharedBearerRegistration", 1)
}

func TestADaemonsCleanStopFromARecordedSharedBearerRegistrationWalk2(t *testing.T) {
	walkDaemonStops(t, "ARecordedSharedBearerRegistration", 2)
}

func TestADaemonsCleanStopFromARecordedSharedBearerRegistrationWalk3(t *testing.T) {
	walkDaemonStops(t, "ARecordedSharedBearerRegistration", 3)
}

func TestADaemonsCleanStopFromAnINFRARegistrationWithoutTheBrokerTokenMarkWalk1(t *testing.T) {
	walkDaemonStops(t, "AnINFRARegistrationWithoutTheBrokerTokenMark", 1)
}

func TestADaemonsCleanStopFromAnINFRARegistrationWithoutTheBrokerTokenMarkWalk2(t *testing.T) {
	walkDaemonStops(t, "AnINFRARegistrationWithoutTheBrokerTokenMark", 2)
}

func TestADaemonsCleanStopFromAnINFRARegistrationWithoutTheBrokerTokenMarkWalk3(t *testing.T) {
	walkDaemonStops(t, "AnINFRARegistrationWithoutTheBrokerTokenMark", 3)
}

func TestADaemonsCleanStopFromARegistrationOfAnotherInstanceOrOneTheDaemonMayNotStopWalk1(t *testing.T) {
	walkDaemonStops(t, "ARegistrationOfAnotherInstanceOrOneTheDaemonMayNotStop", 1)
}

func TestADaemonsCleanStopFromARegistrationOfAnotherInstanceOrOneTheDaemonMayNotStopWalk2(t *testing.T) {
	walkDaemonStops(t, "ARegistrationOfAnotherInstanceOrOneTheDaemonMayNotStop", 2)
}

func TestADaemonsCleanStopDeadlineBeforeDeleteStarts(t *testing.T) {
	t.Parallel()
	s := newStopRig(t)
	var expired atomic.Bool
	end := func() {
		expired.Store(true)
		s.rig.harness.sessionClock.Advance(listenerSendRequestBudget)
	}
	run := s.run(stopTarget, writeINFRARecorded, cutoffAfterEveryWrite, func(_ *stopRun, _ int, call stopCall, nth int) stopAct {
		if call == callRecordWrite && nth == 1 {
			return stopAct{land: func() { s.probe.beforeSessionConn.Store(&end) }}
		}
		return stopAct{}
	})
	if !expired.Load() || slices.ContainsFunc(run.steps, func(step stopStep) bool { return step.call == callDelete }) || run.final != run.written {
		t.Fatalf("want the deadline before invoking the delete, with the registration unchanged; expired %t, calls %v, final revision %d, written %d", expired.Load(), run.steps, run.final, run.written)
	}
	if !stopAnswerRule[endsAtTheDeadline].matches(run.code, run.body) {
		t.Errorf("the stop answered %d %s before invoking the delete; want the answer of %s", run.code, run.body, endsAtTheDeadline)
	}
}

type stopDeleteClock struct {
	clock.Clock
}

func (c stopDeleteClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	timing, _ := ctx.Value(stopCaseKey{}).(*stopCaseTiming)
	switch {
	case timing == nil:
		return c.Clock.WithTimeout(ctx, d)
	case timing.beforeDelete != nil:
		ctx, cancel := clock.WithShownTimeout(c.Clock, ctx, d)
		timing.beforeDelete.Context = ctx
		return timing.beforeDelete, cancel
	case timing.waitForWriteDeadline:
		bounded, cancel := clock.Real().WithTimeout(ctx, d)
		timing.requestBudget = bounded
		return bounded, cancel
	default:
		return c.Clock.WithTimeout(ctx, d)
	}
}

type stopDeleteDeadline struct {
	context.Context
	t       *testing.T
	expire  func(context.Context)
	armed   atomic.Bool
	checks  atomic.Int32
	once    sync.Once
	release chan struct{}
}

// Err expires the request after BoundedOn and boundedBeside have sampled a live budget.
func (c *stopDeleteDeadline) Err() error {
	err := c.Context.Err()
	switch {
	case err != nil:
		c.once.Do(func() { close(c.release) })
	case c.armed.Load() && c.checks.Add(1) == 2:
		c.expire(c.Context)
	}
	return err
}

// Done holds the waiter until the delete closure observes expiry or starts the bucket write.
func (c *stopDeleteDeadline) Done() <-chan struct{} {
	if c.checks.Load() >= 2 {
		testwait.Receive(c.t, "the delete closure to observe the deadline or prepare the write", c.release)
	}
	return c.Context.Done()
}

// Deadline releases the waiter if the closure has gone as far as preparing the bucket write.
func (c *stopDeleteDeadline) Deadline() (time.Time, bool) {
	if c.checks.Load() >= 2 {
		c.once.Do(func() { close(c.release) })
	}
	return c.Context.Deadline()
}

func (s *daemonStopRig) deleteDeadline() *stopDeleteDeadline {
	deadline := &stopDeleteDeadline{t: s.t, release: make(chan struct{})}
	deadline.expire = func(ctx context.Context) {
		s.probe.mu.Lock()
		s.probe.steps = append(s.probe.steps, stopStep{call: callDeletePreflight, deadline: true})
		s.probe.mu.Unlock()
		s.endBudget(ctx)
	}
	return deadline
}

func TestADaemonsCleanStopDeadlineBeforeDeleteClaim(t *testing.T) {
	t.Parallel()
	s := newStopRig(t)
	deadline := s.deleteDeadline()
	run := s.run(stopTarget, writeINFRARecorded, cutoffAfterEveryWrite, func(_ *stopRun, _ int, _ stopCall, _ int) stopAct {
		return stopAct{}
	}, stopCaseTiming{beforeDelete: deadline})
	if deadline.Context == nil || !errors.Is(deadline.Context.Err(), context.DeadlineExceeded) ||
		!slices.ContainsFunc(run.steps, func(step stopStep) bool { return step.call == callDeletePreflight && step.deadline }) {
		t.Fatalf("UNKNOWN: the deadline did not end at the delete boundary (calls %v)", run.steps)
	}
	if run.written == 0 || run.final != run.written {
		t.Fatalf("the registration was written at revision %d and finished at revision %d", run.written, run.final)
	}
	t.Logf("HTTP %d %s (written %d, final %d)", run.code, run.body, run.written, run.final)
	if verdict := run.verdict(); verdict != "" {
		t.Errorf("%s; the stop answered %d %s (written %d, final %d, calls %v)", verdict, run.code, run.body, run.written, run.final, run.steps)
	}
	if !stopAnswerRule[endsAtTheDeadline].matches(run.code, run.body) {
		t.Errorf("the stop answered %d %s; want the answer of %s", run.code, run.body, endsAtTheDeadline)
	}
}

// A daemon's clean stop whose listener's NATS client closes during the stop's delete answers that
// the delete may have landed, as a stop whose delete gets no answer does: once the stop has started
// its delete, nothing it can observe tells it whether the bus took the delete, and its confirming
// read fails on the closed client. It never answers that the stop failed and deleted nothing. Rows:
// the client closes before the delete reaches the server, so the registration stands; and after
// JetStream applied the delete and before its answer reached the stop, so the registration is gone.
// Controls: the delete ran in each row, and the same stop with no close answers 200
// {"deleted":true}.
func TestADaemonsCleanStopWhoseNATSClientClosesDuringItsDeleteSaysTheDeleteMayHaveLanded(t *testing.T) {
	t.Parallel()
	s := newStopRig(t)
	control := s.run(stopTarget, writeINFRARecorded, cutoffAfterEveryWrite, func(*stopRun, int, stopCall, int) stopAct { return stopAct{} })
	if !stopAnswerRule[endsDeleted].matches(control.code, control.body) || control.final != 0 {
		t.Fatalf("control: the stop with no close answered %d %s and left revision %d; want 200 {\"deleted\":true} and the registration gone",
			control.code, control.body, control.final)
	}
	for _, row := range []struct {
		name   string
		closes stopClose
		landed bool
	}{
		{"before the delete reaches the server", closesBeforeTheCall, false},
		{"after JetStream applied the delete", closesAfterTheDelete, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := s.run(stopTarget, writeINFRARecorded, cutoffAfterEveryWrite, func(_ *stopRun, _ int, call stopCall, _ int) stopAct {
				if call == callDelete {
					return stopAct{closes: row.closes}
				}
				return stopAct{}
			})
			t.Logf("HTTP %d %s (written %d, final %d, calls %v)", run.code, run.body, run.written, run.final, run.steps)
			if !slices.ContainsFunc(run.steps, func(step stopStep) bool { return step.call == callDelete }) {
				t.Fatalf("UNKNOWN: the stop made no delete (calls %v); want the client closed at its delete", run.steps)
			}
			if landed := run.final == 0; landed != row.landed || (!landed && run.final != run.written) {
				t.Fatalf("UNKNOWN: the registration was written at revision %d and finished at revision %d; want it gone %t", run.written, run.final, row.landed)
			}
			if !stopAnswerRule[endsDeleteUnanswered].matches(run.code, run.body) || strings.Contains(run.body, "nothing was deleted") {
				t.Errorf("the stop whose NATS client closed %s answered %d %s; want the answer of %s, never that nothing was deleted",
					row.name, run.code, run.body, endsDeleteUnanswered)
			}
		})
	}
}

func TestADaemonsCleanStopConfirmsDeleteAfterItsWriteDeadline(t *testing.T) {
	t.Parallel()
	s := newStopRig(t)
	run := s.run(stopTarget, writeINFRARecorded, cutoffAfterEveryWrite, func(_ *stopRun, _ int, call stopCall, _ int) stopAct {
		return stopAct{deadline: call == callDelete}
	}, stopCaseTiming{waitForWriteDeadline: true})
	deleted := slices.IndexFunc(run.steps, func(step stopStep) bool {
		return step.call == callDelete && step.done && step.writeDeadline && step.revision == run.written
	})
	if deleted < 0 || run.written == 0 || run.final != 0 {
		t.Fatalf("UNKNOWN: JetStream must delete the registration before the write deadline (written %d, final %d, calls %v)", run.written, run.final, run.steps)
	}
	t.Logf("HTTP %d %s (written %d, final %d)", run.code, run.body, run.written, run.final)
	if verdict := run.verdict(); verdict != "" {
		t.Errorf("%s (calls %v)", verdict, run.steps)
	}
	if !stopAnswerRule[endsDeleted].matches(run.code, run.body) {
		t.Errorf("JetStream removed revision %d and the stop missed the acknowledgement: got %d %s, want 200 {\"deleted\":true}", run.written, run.code, run.body)
	}
	reads := 0
	for _, step := range run.steps[deleted+1:] {
		if step.call != callRead {
			continue
		}
		reads++
		t.Logf("confirmation budget at leader read start %s, leader read elapsed %s", step.readBudget, step.readElapsed)
		if step.readBudget <= 0 || step.readElapsed <= 0 || step.readElapsed >= step.readBudget ||
			step.found || step.err != nil || step.deadline || step.refused {
			t.Errorf("want the leader to confirm the deletion within the remaining request budget, got %v after %s of %s", step, step.readElapsed, step.readBudget)
		}
	}
	if reads != 1 {
		t.Errorf("want one leader read after the write deadline, got %d (calls %v)", reads, run.steps)
	}
}

func TestADaemonsCleanStopFindsAReplacementAfterItsWriteDeadline(t *testing.T) {
	t.Parallel()
	s := newStopRig(t)
	var replacement uint64
	run := s.run(stopTarget, writeINFRARecorded, cutoffAfterEveryWrite, func(run *stopRun, _ int, call stopCall, nth int) stopAct {
		switch {
		case call == callDelete:
			return stopAct{deadline: true}
		case call == callRead && nth == 4:
			return stopAct{land: func() {
				s.write(run, writeINFRARecorded, s.t0+stopWrittenAt(0))
				replacement = run.written
			}}
		}
		return stopAct{}
	}, stopCaseTiming{waitForWriteDeadline: true})
	t.Logf("HTTP %d %s (replacement %d, final %d)", run.code, run.body, replacement, run.final)
	if !stopAnswerRule[endsContended].matches(run.code, run.body) {
		t.Errorf("got %d %s, want the answer of %s", run.code, run.body, endsContended)
	}
	if replacement == 0 || run.final != replacement || !slices.ContainsFunc(run.steps, func(step stopStep) bool {
		return step.call == callRead && step.found && step.revision == replacement
	}) {
		t.Fatalf("UNKNOWN: the confirmation must find the replacement (calls %v)", run.steps)
	}
	if verdict := run.verdict(); verdict != "" {
		t.Errorf("%s (calls %v)", verdict, run.steps)
	}
}

func TestADaemonsCleanStopKeepsARegistrationFoundAtRecheck(t *testing.T) {
	t.Parallel()
	s := newStopRig(t)
	for _, row := range []struct {
		name            string
		variant, cutoff int
		want            stopEnding
	}{
		{"a later registration", writeINFRARecorded, cutoffBetween, endsKeptForItsTime},
		{"another instance", writeINFRAOfAnotherInstance, cutoffAfterEveryWrite, endsKeptForAnotherInstance},
	} {
		t.Run(row.name, func(t *testing.T) {
			var replaced bool
			run := s.run(stopTarget, writeINFRARecorded, row.cutoff, func(run *stopRun, _ int, call stopCall, nth int) stopAct {
				switch {
				case call == callRead && nth == 3:
					return stopAct{land: func() {
						s.write(run, row.variant, s.t0+stopWrittenAt(0))
						replaced = true
					}}
				case call == callRead && nth == 4:
					return stopAct{deadline: true}
				}
				return stopAct{}
			})
			if !replaced || run.final != run.written {
				t.Fatalf("want the replacement still registered; wrote replacement %t, final revision %d, written %d", replaced, run.final, run.written)
			}
			if !stopAnswerRule[row.want].matches(run.code, run.body) {
				t.Errorf("the stop answered %d %s after reading the kept revision at recheck (calls %v); want the answer of %s", run.code, run.body, run.steps, row.want)
			}
		})
	}
}

func TestADaemonsCleanStopWalkExercisesKnownSessionRetry(t *testing.T) {
	t.Parallel()
	start := stopWalks["ARecordedINFRARegistration"].starts[0]
	s := newStopRig(t)
	type position struct {
		kind stopEventKind
		call stopCall
		nth  int
	}
	required := []position{
		{stopKnownWriteLands, callRecordWrite, 1},
		{stopKnownWriteLands, callRecordWrite, 2},
		{stopDeadlinePasses, callRecordRead, 2},
		{stopWriteLands, callRead, 4},
		{stopCallRefused, callRecordWrite, 2},
	}
	seen := map[position]bool{}
	var deletedAfterConflict bool
	for _, c := range stopSchedule(start) {
		if c.cutoff != cutoffAfterEveryWrite || !slices.ContainsFunc(c.events, func(e stopEvent) bool { return e.kind == stopKnownWriteLands }) {
			continue
		}
		run, landed := s.runCase(c)
		if verdict := run.verdict(); verdict != "" {
			t.Errorf("%s: %s; got %d %s (calls %v)", c, verdict, run.code, run.body, run.steps)
		}
		counts := map[stopCall]int{}
		conflict := false
		for i, step := range run.steps {
			if step.call == callDelete {
				deletedAfterConflict = deletedAfterConflict || (conflict && step.done && !step.deadline)
				break
			}
			counts[step.call]++
			if step.call == callRecordWrite && step.lost {
				conflict = true
			}
			for j, event := range c.events {
				if !conflict || !landed[j] || !event.lands(i+1, step.call, counts[step.call]) {
					continue
				}
				if event.kind == stopKnownWriteLands && !step.lost {
					t.Errorf("%s: the competing write at %s %d did not defeat the stop's update", c, step.call, counts[step.call])
					continue
				}
				seen[position{event.kind, step.call, counts[step.call]}] = true
			}
		}
	}
	for _, p := range required {
		if !seen[p] {
			t.Errorf("the walk never landed a %s at %s %d in a stop whose known-session update lost on its revision", p.kind, p.call, p.nth)
		}
	}
	if !deletedAfterConflict {
		t.Error("no stop deleted the registration after its known-session update lost on its revision")
	}
}

func TestADaemonsCleanStopAnswerOracleUsesTheLastObservation(t *testing.T) {
	initial := stopStep{call: callRead, revision: 1, found: true}
	for _, row := range []struct {
		name string
		tail []stopStep
		want stopEnding
	}{
		{"unsent delete at deadline", []stopStep{{call: callDelete, deadline: true}}, endsAtTheDeadline},
		{"recheck finds a later registration", []stopStep{{call: callRead, revision: 2, found: true}}, endsKeptForItsTime},
		{"recheck finds another instance", []stopStep{{call: callRead, revision: 3, found: true}}, endsKeptForAnotherInstance},
	} {
		t.Run(row.name, func(t *testing.T) {
			run := stopRun{
				steps:   append([]stopStep{initial, initial, {call: callRecordRead, found: true}}, row.tail...),
				variant: map[uint64]int{1: writeINFRARecorded, 2: writeINFRARecorded, 3: writeINFRAOfAnotherInstance},
				at:      map[uint64]int64{1: 100, 2: 300, 3: 100},
				cutoff:  200,
			}
			endings, why := run.endings()
			if !slices.Equal(endings, []stopEnding{row.want}) {
				t.Errorf("answer oracle gave %v (%s); want %s", endings, why, row.want)
			}
		})
	}
}

// TestADaemonsCleanStopAnswersByItsLastObservation runs one stop for each row of the answer rule's
// table, and for the cases the diagnosis named that no walk reached before: a session with no
// known-session record, a malformed value or a refused read after the first read, a stop that names
// a client instance, and a registration that differs only by the broker-token mark. Each row lands
// its events at the nth read, record call or delete the probe sees, and its control requires each
// event to land. The walk's oracles judge each run, and the row's answer must be the table's.
// With a known-session record, a try is a read, a read of the record, the read just before the
// delete, the record's write and the delete; with none, a read, the record's read and the delete.
// The route's first read is read 1.
func TestADaemonsCleanStopAnswersByItsLastObservation(t *testing.T) {
	t.Parallel()
	s := newStopRig(t)
	write := func(variant int, call stopCall, nth int) stopEvent {
		return stopEvent{kind: stopWriteLands, variant: variant, call: call, nth: nth}
	}
	deadline := func(call stopCall, nth int) stopEvent {
		return stopEvent{kind: stopDeadlinePasses, call: call, nth: nth}
	}
	refuse := func(call stopCall, nth int) stopEvent {
		return stopEvent{kind: stopCallRefused, call: call, nth: nth}
	}
	for _, row := range []struct {
		name     string
		initial  int
		noRecord bool
		cutoff   int
		events   []stopEvent
		want     stopEnding
	}{
		{"row 1: the third try's read just before its delete finds the registration gone, after two lost deletes", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), write(writeINFRARecorded, callDelete, 2), write(writeRemoved, callRead, 7)}, endsFoundNone},
		{"row 1: the read just before the first delete finds the registration gone", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeRemoved, callRead, 3)}, endsFoundNone},
		{"row 1: after a lost delete, the next try's read finds the registration gone", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), write(writeRemoved, callRead, 4)}, endsFoundNone},
		{"row 2: the stop deletes the registration it read", writeINFRARecorded, false, cutoffAfterEveryWrite, nil, endsDeleted},
		{"row 3: the read just before the delete finds [PUB]", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writePUB, callRead, 3)}, endsRefused},
		{"row 3: the read just before the delete finds a malformed value", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeMalformed, callRead, 3)}, endsRefused},
		{"row 3: after a lost delete, the next try's read finds a malformed value", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), write(writeMalformed, callRead, 4)}, endsRefused},
		{"row 3: the try's read finds the registration without its broker-token mark", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRAUnmarked, callRead, 2)}, endsRefused},
		{"row 3: the read just before the delete finds the registration without its broker-token mark", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRAUnmarked, callRead, 3)}, endsRefused},
		{"the route's first read is refused", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{refuse(callRead, 1)}, endsRefused},
		{"row 4: the registration is of another client instance than the stop names", writeINFRAOfAnotherInstance, false, cutoffAfterEveryWrite, nil, endsKeptForAnotherInstance},
		{"row 4: after a lost delete, the next try's read finds a registration of another client instance", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRAOfAnotherInstance, callDelete, 1)}, endsKeptForAnotherInstance},
		{"row 4: after a lost delete, the next try's read finds a rewrite written after the stop's moment", writeINFRARecorded, false, cutoffBetween,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1)}, endsKeptForItsTime},
		{"row 5: after a lost delete, a removal lands and the deadline passes at the next try's read", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), write(writeRemoved, callRead, 4), deadline(callRead, 4)}, endsContended},
		{"row 5: after a lost delete, [PUB] lands and the deadline passes at the next try's read", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), write(writePUB, callRead, 4), deadline(callRead, 4)}, endsContended},
		{"row 5: after a lost delete, a rewrite lands and the deadline passes at the next try's read", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), write(writeINFRARecorded, callRead, 4), deadline(callRead, 4)}, endsContended},
		{"row 5: the read just before the delete finds a rewrite, and the deadline passes at the next try's read", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callRead, 3), deadline(callRead, 4)}, endsContended},
		{"row 6: the deadline passes at the write of the known-session record", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{deadline(callRecordWrite, 1)}, endsAtTheDeadline},
		{"row 6: after a lost delete and the next try's read, the deadline passes at the known-session record's read", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), deadline(callRecordRead, 2)}, endsAtTheDeadline},
		{"row 7: the first delete lands but the stop gets no reply", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{deadline(callDelete, 1)}, endsDeleteUnanswered},
		{"row 7: after losing one delete, the next lands but the stop gets no reply", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), deadline(callDelete, 2)}, endsDeleteUnanswered},
		{"row 8: the deadline passes at the route's first read", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{deadline(callRead, 1)}, endsAtTheDeadline},
		{"row 8: the deadline passes at the try's first read", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{deadline(callRead, 2)}, endsAtTheDeadline},
		{"row 9: the try's read is refused", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{refuse(callRead, 2)}, endsFailed},
		{"row 9: the read just before the delete is refused", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{refuse(callRead, 3)}, endsFailed},
		{"row 9: after a lost delete, the next try's read is refused", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), refuse(callRead, 4)}, endsFailed},
		{"row 9: the delete is refused", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{refuse(callDelete, 1)}, endsFailed},
		{"row 9: the write of the known-session record is refused", writeINFRARecorded, false, cutoffAfterEveryWrite,
			[]stopEvent{refuse(callRecordWrite, 1)}, endsFailed},
		{"no known-session record, row 2: the try reads and deletes", writeINFRARecorded, true, cutoffAfterEveryWrite, nil, endsDeleted},
		{"no known-session record, row 1: a removal before the delete loses it, and the next try's read finds the registration gone", writeINFRARecorded, true, cutoffAfterEveryWrite,
			[]stopEvent{write(writeRemoved, callDelete, 1)}, endsFoundNone},
		{"no known-session record, row 5: after a lost delete the deadline passes at the next try's read", writeINFRARecorded, true, cutoffAfterEveryWrite,
			[]stopEvent{write(writeINFRARecorded, callDelete, 1), deadline(callRead, 3)}, endsContended},
		{"no known-session record, row 6: the deadline passes at the known-session record's read", writeINFRARecorded, true, cutoffAfterEveryWrite,
			[]stopEvent{deadline(callRecordRead, 1)}, endsAtTheDeadline},
		{"no known-session record, row 7: the delete lands but the stop gets no reply", writeINFRARecorded, true, cutoffAfterEveryWrite,
			[]stopEvent{deadline(callDelete, 1)}, endsDeleteUnanswered},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := stopCase{start: stopStart{name: stopWrites[row.initial].name, initial: row.initial, noRecord: row.noRecord}, cutoff: row.cutoff, events: row.events}
			run, landed := s.runCase(c)
			for i, e := range c.events {
				if !landed[i] {
					t.Fatalf("UNKNOWN: the event %s did not land, so the row tests another case (calls %v)", e, run.steps)
				}
			}
			if row.noRecord && slices.ContainsFunc(run.steps, func(step stopStep) bool { return step.call == callRecordWrite }) {
				t.Fatalf("UNKNOWN: the stop of a session with no known-session record wrote one (calls %v)", run.steps)
			}
			if row.want == endsDeleteUnanswered && (run.final != 0 || !slices.ContainsFunc(run.steps, func(step stopStep) bool {
				return step.call == callDelete && step.deadline && step.sent && step.done
			})) {
				t.Fatalf("want JetStream to apply the delete whose reply the stop misses; final revision %d, calls %v", run.final, run.steps)
			}
			if verdict := run.verdict(); verdict != "" {
				t.Errorf("%s; it answered %d %s (calls %v)", verdict, run.code, run.body, run.steps)
			}
			if !stopAnswerRule[row.want].matches(run.code, run.body) {
				t.Errorf("the stop answered %d %s (calls %v); want the answer of %s", run.code, run.body, run.steps, row.want)
			}
		})
	}
}

// TestADaemonsCleanStopAnswers409WhenItsDeadlineEndsWhileRewritesKeepWinning rewrites the
// registration before every delete until the deadline passes at the next read.
func TestADaemonsCleanStopAnswers409WhenItsDeadlineEndsWhileRewritesKeepWinning(t *testing.T) {
	t.Parallel()
	// rewrites is more lost deletes than any count the stop could stop at short of its deadline: a
	// stop that ends after fewer tries fails this test.
	const rewrites = 64
	s := newStopRig(t)
	lost, ended := 0, false
	run := s.run(stopTarget, writeINFRARecorded, cutoffAfterEveryWrite, func(run *stopRun, _ int, call stopCall, _ int) stopAct {
		switch {
		case call == callDelete && lost < rewrites:
			lost++
			at := s.t0 + int64(lost)
			return stopAct{land: func() { s.write(run, writeINFRARecorded, at) }}
		case call == callRead && lost == rewrites && !ended:
			ended = true
			return stopAct{deadline: true}
		}
		return stopAct{}
	})
	if !ended {
		t.Errorf("the stop answered %d %s after %d lost deletes, before its deadline; want it to try again after each lost delete until the deadline (calls %v)", run.code, run.body, lost, run.steps)
	}
	if verdict := run.verdict(); verdict != "" {
		t.Errorf("%s; it answered %d %s", verdict, run.code, run.body)
	}
	if !stopAnswerRule[endsContended].matches(run.code, run.body) {
		t.Errorf("the stop whose every delete lost to a rewrite until its deadline answered %d %s; want the answer of %s", run.code, run.body, endsContended)
	}
}

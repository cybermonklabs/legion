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
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

// stopScope is a scope a registration of the stopped session can have, as the INFRA daemon's clean
// stop judges it. passes is the rule the stop must apply, written out here and not read from the
// listener: the daemon may stop a registration whose projects are its own one project, recorded or
// written by an earlier build that recorded nothing, or a registration of no project that the
// shared bearer wrote and recorded; it is refused every other scope.
type stopScope struct {
	name     string
	template string
	recorded bool
	passes   bool
}

var daemonStopScopes = []stopScope{
	{"[INFRA] recorded", "infra", true, true},
	{"[INFRA] unrecorded", "infra", false, true},
	{"[] on the shared bearer, recorded", "shared", true, true},
	{"[] on a broker token", "none", true, false},
	{"[] on the shared bearer, unrecorded", "shared", false, false},
	{"[PUB]", "pub", true, false},
}

// removedWrite is the competing write that removes the registration, as another stop does.
var removedWrite = len(daemonStopScopes)

func writeName(variant int) string {
	if variant == removedWrite {
		return "removed"
	}
	return daemonStopScopes[variant].name
}

// stopStep is one read or delete of the stopped session's key that the stop itself made.
type stopStep struct {
	delete bool
	// revision is the revision a read found, or the revision the bucket held when the delete ran.
	revision uint64
	// present is whether a read found a registration, or whether a delete removed one.
	present bool
	err     error
}

func (s stopStep) String() string {
	switch {
	case s.err != nil:
		return fmt.Sprintf("failed(%v)", s.err)
	case s.delete && s.present:
		return fmt.Sprintf("delete(%d)", s.revision)
	case s.delete:
		return fmt.Sprintf("lost-delete(held %d)", s.revision)
	case s.present:
		return fmt.Sprintf("read(%d)", s.revision)
	default:
		return "read(absent)"
	}
}

type stopCaseKey struct{}

// stopSteps wraps the session bucket under the listener's registry. While armed, each leader read
// and each delete of target made under a request marked with stopCaseKey is one of the stop's steps:
// before it runs, before(ctx, n, isDelete) runs with the step's context (n counts the stop's steps
// from 1), so a case can land a competing write at that point, and the step is recorded with what
// it found.
type stopSteps struct {
	nats.KeyValue
	inner  bus.KeyValue
	target string

	mu     sync.Mutex
	armed  bool
	steps  []stopStep
	before func(ctx context.Context, n int, isDelete bool)
}

func (s *stopSteps) wrap(kv bus.KeyValue) bus.KeyValue {
	s.KeyValue, s.inner = kv.Legacy(), kv
	return bus.NewKeyValue(s, watchHandleFor(s, kv.WatchHandle()), kv.Streams())
}

func (s *stopSteps) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &stopStepsJS{KeyValue: inner, s: s}
}

func (s *stopSteps) arm(before func(ctx context.Context, n int, isDelete bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed, s.steps, s.before = true, nil, before
}

func (s *stopSteps) disarm() []stopStep {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed, s.before = false, nil
	return s.steps
}

func (s *stopSteps) own(ctx context.Context, key string, isDelete bool) bool {
	if key != s.target || ctx.Value(stopCaseKey{}) == nil {
		return false
	}
	s.mu.Lock()
	armed, before, n := s.armed, s.before, len(s.steps)+1
	s.mu.Unlock()
	if armed && before != nil {
		before(ctx, n, isDelete)
	}
	return armed
}

func (s *stopSteps) record(step stopStep) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.armed {
		s.steps = append(s.steps, step)
	}
}

func (s *stopSteps) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	own := s.own(ctx, key, false)
	entry, err := s.inner.NewestFromLeader(ctx, key)
	if own {
		step := stopStep{}
		switch {
		case err == nil:
			step.revision, step.present = entry.Revision(), entry.Operation() == nats.KeyValuePut
		case !errors.Is(err, nats.ErrKeyNotFound):
			step.err = err
		}
		s.record(step)
	}
	return entry, err
}

type stopStepsJS struct {
	jetstream.KeyValue
	s *stopSteps
}

func (j *stopStepsJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	own := j.s.own(ctx, key, true)
	var held uint64
	if own {
		if entry, err := j.s.inner.NewestFromLeader(ctx, key); err == nil {
			held = entry.Revision()
		}
	}
	err := j.KeyValue.Delete(ctx, key, opts...)
	if own {
		step := stopStep{delete: true, revision: held, present: err == nil}
		if err != nil && !errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
			step.err = err
		}
		j.s.record(step)
	}
	return err
}

// answeredGate ends the stop's steps at its answer: what the handler does after it has answered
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

type plannedWrite struct{ at, variant int }

type stopCase struct {
	initial int
	cutoff  string
	writes  []plannedWrite
}

func (c stopCase) String() string {
	writes := make([]string, 0, len(c.writes))
	for _, w := range c.writes {
		writes = append(writes, fmt.Sprintf("%s before step %d", writeName(w.variant), w.at))
	}
	return fmt.Sprintf("registration %s, stop dated %s, competing writes [%s]", daemonStopScopes[c.initial].name, c.cutoff, strings.Join(writes, "; "))
}

type stopRun struct {
	code   int
	body   string
	steps  []stopStep
	scope  map[uint64]int
	at     map[uint64]int64
	cutoff int64
	// written is the revision the case wrote last, 0 once it removed the registration; final is the
	// revision the bucket holds once the stop answered, 0 for none.
	written, final uint64
}

const keptForItsTime = `{"deleted":false,"reason":"the registration was written after the moment the delete belongs to"}`

const (
	daemonStopTarget  = "ses_daemon_stop_interleaved"
	daemonStopToken   = "access-token-of-the-INFRA-daemon"
	daemonStopRefusal = "this access token acts as session legion-daemon:INFRA, so it may not act as " + daemonStopTarget
)

// verdict answers what is wrong with one run of the stop, or "" when nothing is. It judges the
// answer by the registration the bucket holds once the stop answered and by the revisions the stop
// read, never by how many deletes it made:
//   - a first read that finds no registration, or a read of a revision that fails the rule or
//     changes the scope the first read found, ends the stop with the binding 403, the bucket still
//     holding what the case wrote last;
//   - a registration left in the bucket that fails the rule or changes the scope is one the stop
//     had to read and refuse;
//   - one left that passes and was written at or before the stop's moment is one it had to delete;
//   - one left that passes and was written after the moment is kept for its time, and it is the
//     revision the stop read last;
//   - no registration left is 200 {"deleted":true}, after the stop's delete of a revision it read,
//     of its moment, or after its last read found the key gone.
//
// Any other answer fails, 409 among them: at most three writes compete, and only the request's
// deadline ends the stop's tries.
func (r stopRun) verdict() string {
	if len(r.steps) == 0 {
		return "fixture: the stop made no read of the key"
	}
	read := map[uint64]bool{}
	refuse, first := !r.steps[0].present, -1
	var lastRead stopStep
	var deleted uint64
	for _, step := range r.steps {
		if step.err != nil {
			return "fixture: a step failed: " + step.err.Error()
		}
		if step.delete {
			if step.present {
				deleted = step.revision
			}
			continue
		}
		lastRead = step
		if !step.present {
			continue
		}
		scope, ok := r.scope[step.revision]
		if !ok {
			return fmt.Sprintf("fixture: the stop read revision %d, which the case did not write", step.revision)
		}
		read[step.revision] = true
		if first < 0 {
			first = scope
		}
		if !daemonStopScopes[scope].passes || scope != first {
			refuse = true
		}
	}
	if refuse {
		if r.code != http.StatusForbidden || !strings.Contains(r.body, daemonStopRefusal) || r.final != r.written {
			return "a read found no registration first, or a scope the stop may not remove, so the answer must be the binding 403 with the bucket still holding what the case wrote last"
		}
		return ""
	}
	if r.final != 0 {
		scope := r.scope[r.final]
		switch {
		case !daemonStopScopes[scope].passes || scope != first:
			return "the bucket ends holding a scope the stop may not remove, which the stop had to read and refuse with the binding 403"
		case r.at[r.final] <= r.cutoff:
			return "the bucket ends holding a registration the stop may remove, written at or before its moment, which the stop had to delete"
		case r.code != http.StatusOK || r.body != keptForItsTime || !lastRead.present || lastRead.revision != r.final:
			return "the bucket ends holding a registration the stop may remove, written after its moment, so the answer must keep it for its time, resting on the revision the stop read last"
		}
		return ""
	}
	switch {
	case r.code != http.StatusOK || r.body != `{"deleted":true}`:
		return `the bucket ends holding no registration, so the answer must be 200 {"deleted":true}`
	case deleted != 0 && (!read[deleted] || r.at[deleted] > r.cutoff):
		return "the stop deleted a revision it did not read, or one written after its moment"
	case deleted == 0 && lastRead.present:
		return "a deleted answer although the stop neither deleted the registration nor found it gone on its last read"
	}
	return ""
}

// readScopes names the scopes the stop's reads found, in order, with a repeat of the one before
// left out.
func (r stopRun) readScopes() string {
	var names []string
	for _, step := range r.steps {
		name := "nothing"
		switch {
		case step.delete:
			continue
		case step.present:
			name = daemonStopScopes[r.scope[step.revision]].name
		}
		if len(names) == 0 || names[len(names)-1] != name {
			names = append(names, name)
		}
	}
	return "[" + strings.Join(names, " -> ") + "]"
}

// daemonStopRig is a listener rig for the INFRA daemon's clean stop of one session,
// daemonStopTarget. Each case writes the target's registration straight into the session bucket,
// copied from registrations the listener's own routes wrote, and lands its competing writes at the
// stop's steps.
type daemonStopRig struct {
	t         *testing.T
	rig       *privateRig
	probe     *stopSteps
	raw       nats.KeyValue
	templates map[string]map[string]json.RawMessage
	t0        int64
	cutoffs   map[string]int64
}

func newDaemonStopRig(t *testing.T) *daemonStopRig {
	t.Helper()
	probe := &stopSteps{target: daemonStopTarget}
	rig := newPrivateRigWith(t, privateRigOptions{sessions: []session.SessionRegistryOption{session.WithSessionBucketWrap(probe.wrap)}})
	rig.broker.Says(daemonStopToken, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	raw, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	s := &daemonStopRig{t: t, rig: rig, probe: probe, raw: raw, templates: map[string]map[string]json.RawMessage{}}
	// Each scope copies a registration the listener's own route wrote: a broker token's of INFRA,
	// of PUB and of no project, and the shared bearer's.
	registerOn := func(sessionID string, projects ...string) {
		token := "access-token-of-" + sessionID
		answer := sessionAnswer(sessionID, "ada@example.com", rig.caller.JKT())
		answer.Projects = projects
		rig.broker.Says(token, answer)
		requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration of "+sessionID)
	}
	for name, register := range map[string]func(session string){
		"infra": func(s string) { registerOn(s, "INFRA") },
		"pub":   func(s string) { registerOn(s, "PUB") },
		"none":  func(s string) { registerOn(s) },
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
			t.Fatalf("control: %s's registration records no credential: %s", sessionID, entry.Value())
		}
		s.templates[name] = row
	}
	// The stopped session's own registration gives it a known-session record, so the stop copies the
	// registration's scope onto it and reads the registration once more before its delete.
	registerOn(daemonStopTarget, "INFRA")
	s.t0 = rig.harness.sessionClock.Now().UnixMilli() - 10_000
	s.cutoffs = map[string]int64{
		"before the first registration":    s.t0 - 500,
		"between it and the writes":        s.t0 + 500,
		"after every registration written": s.t0 + 5_000,
	}
	return s
}

func (s *daemonStopRig) value(scope int, at int64) []byte {
	row := maps.Clone(s.templates[daemonStopScopes[scope].template])
	row["session_id"] = json.RawMessage(strconv.Quote(daemonStopTarget))
	row["updated_at"] = json.RawMessage(strconv.FormatInt(at, 10))
	delete(row, "credential_at")
	if daemonStopScopes[scope].recorded {
		row["credential_at"] = row["updated_at"]
	}
	encoded, err := json.Marshal(row)
	if err != nil {
		s.t.Fatalf("encode a registration of %s: %v", daemonStopScopes[scope].name, err)
	}
	if decoded, err := session.DecodeEntry(daemonStopTarget, encoded); err != nil || decoded.CredentialRecorded() != daemonStopScopes[scope].recorded {
		s.t.Fatalf("control: a registration of %s decodes as recorded %t (%v)", daemonStopScopes[scope].name, decoded.CredentialRecorded(), err)
	}
	return encoded
}

// newRun starts a run of the stop dated cutoff from a registration of scope initial written at t0.
func (s *daemonStopRig) newRun(initial int, cutoff string) *stopRun {
	run := &stopRun{scope: map[uint64]int{}, at: map[uint64]int64{}, cutoff: s.cutoffs[cutoff]}
	s.write(run, initial, s.t0)
	return run
}

// write lands one write of the registration: of the scope variant, written at at, or its removal.
func (s *daemonStopRig) write(run *stopRun, variant int, at int64) {
	if variant == removedWrite {
		if err := s.raw.Delete(daemonStopTarget); err != nil {
			s.t.Fatalf("remove the registration: %v", err)
		}
		run.written = 0
		return
	}
	revision, err := s.raw.Put(daemonStopTarget, s.value(variant, at))
	if err != nil {
		s.t.Fatalf("write a registration of %s: %v", daemonStopScopes[variant].name, err)
	}
	run.scope[revision], run.at[revision], run.written = variant, at, revision
}

// stop makes the daemon's clean stop dated run.cutoff, with before run before each of its steps,
// and records its answer, its steps and the registration the bucket holds once it answered.
func (s *daemonStopRig) stop(run *stopRun, before func(ctx context.Context, n int, isDelete bool)) {
	request := brokerTokenRequest(s.t, s.rig.caller, http.MethodDelete, "/v1/sessions/"+daemonStopTarget+"?if_not_registered_after="+strconv.FormatInt(run.cutoff, 10), daemonStopToken, "")
	request = request.WithContext(context.WithValue(request.Context(), stopCaseKey{}, true))
	recorder := httptest.NewRecorder()
	s.probe.arm(before)
	var once sync.Once
	answered := func() { once.Do(func() { run.steps = s.probe.disarm() }) }
	s.rig.handler.ServeHTTP(answeredGate{ResponseRecorder: recorder, answered: answered}, request)
	answered()
	s.rig.deps.consumers.deletes.Wait()
	run.code, run.body = recorder.Code, strings.TrimSpace(recorder.Body.String())
	entry, err := s.raw.Get(daemonStopTarget)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		run.final = 0
	case err != nil:
		s.t.Fatalf("read the registration once the stop answered: %v", err)
	default:
		run.final = entry.Revision()
	}
}

func (s *daemonStopRig) runCase(c stopCase) *stopRun {
	run := s.newRun(c.initial, c.cutoff)
	s.stop(run, func(_ context.Context, n int, _ bool) {
		for i, w := range c.writes {
			if w.at == n {
				s.write(run, w.variant, s.t0+int64(i+1)*1_000)
			}
		}
	})
	return run
}

// walkDaemonStops runs the INFRA daemon's clean stop of one session, from a registration of the
// scope named initial, under every interleaving of up to three competing writes with the stop's
// own steps (its reads of the registration and its deletes), at each of the rig's cutoffs. Each
// competing write writes a registration of a scope in daemonStopScopes, or removes it, before one of
// the stop's steps, and at most one lands before each step: two writes before the same step leave
// only the second for that step or any later one to find, so a second write there makes no
// interleaving the stop can tell apart. The enumeration is depth-first: a write lands only before a
// step the run without it made, after the step the write before it landed at, so every case is a
// distinct interleaving and none is left out.
func walkDaemonStops(t *testing.T, initialName string) {
	t.Parallel()
	initial := slices.IndexFunc(daemonStopScopes, func(scope stopScope) bool { return scope.name == initialName })
	if initial < 0 {
		t.Fatalf("fixture: no scope named %q", initialName)
	}
	s := newDaemonStopRig(t)
	// failures holds, for each distinct verdict and answer, how many interleavings got it and the
	// first of them.
	type failure struct {
		first string
		count int
	}
	failures := map[string]*failure{}
	var kinds []string
	cases, withThree, mostLost := 0, 0, 0
	var walk func(c stopCase)
	walk = func(c stopCase) {
		run := s.runCase(c)
		cases++
		if len(c.writes) == 3 {
			withThree++
		}
		lost := 0
		for _, step := range run.steps {
			if step.delete && !step.present {
				lost++
			}
		}
		mostLost = max(mostLost, lost)
		if why := run.verdict(); why != "" {
			kind := fmt.Sprintf("%s; it read %s, lost %d deletes and answered %d %s", why, run.readScopes(), lost, run.code, run.body)
			if failures[kind] == nil {
				failures[kind] = &failure{first: fmt.Sprintf("%s: steps %v", c, run.steps)}
				kinds = append(kinds, kind)
			}
			failures[kind].count++
		}
		if len(c.writes) == 3 {
			return
		}
		from := 1
		if len(c.writes) > 0 {
			from = c.writes[len(c.writes)-1].at + 1
		}
		for at := from; at <= len(run.steps); at++ {
			for variant := 0; variant <= removedWrite; variant++ {
				walk(stopCase{initial: c.initial, cutoff: c.cutoff, writes: append(slices.Clone(c.writes), plannedWrite{at, variant})})
			}
		}
	}
	for _, cutoff := range slices.Sorted(maps.Keys(s.cutoffs)) {
		walk(stopCase{initial: initial, cutoff: cutoff})
	}
	t.Logf("%d interleavings, %d with three competing writes; the most deletes one stop lost was %d", cases, withThree, mostLost)
	// A registration the stop may remove can lose all three writes' worth of deletes. One it may not
	// remove is refused at the stop's first read unless a write before that read replaces it, which
	// leaves two writes to win against its deletes.
	wantLost := 3
	if !daemonStopScopes[initial].passes {
		wantLost = 2
	}
	if withThree == 0 || mostLost < wantLost {
		t.Fatalf("control: the enumeration reached %d cases with three writes and at most %d lost deletes in one stop, want three writes reaching a stop that loses %d deletes", withThree, mostLost, wantLost)
	}
	for _, kind := range kinds {
		t.Errorf("%d interleavings: %s; the first: %s", failures[kind].count, kind, failures[kind].first)
	}
}

func TestADaemonsCleanStopFromARecordedINFRARegistration(t *testing.T) {
	walkDaemonStops(t, "[INFRA] recorded")
}

func TestADaemonsCleanStopFromAnUnrecordedINFRARegistration(t *testing.T) {
	walkDaemonStops(t, "[INFRA] unrecorded")
}

func TestADaemonsCleanStopFromARecordedSharedBearerRegistration(t *testing.T) {
	walkDaemonStops(t, "[] on the shared bearer, recorded")
}

func TestADaemonsCleanStopFromABrokerTokenRegistrationOfNoProject(t *testing.T) {
	walkDaemonStops(t, "[] on a broker token")
}

func TestADaemonsCleanStopFromAnUnrecordedSharedBearerRegistration(t *testing.T) {
	walkDaemonStops(t, "[] on the shared bearer, unrecorded")
}

func TestADaemonsCleanStopFromAPUBRegistration(t *testing.T) {
	walkDaemonStops(t, "[PUB]")
}

// TestADaemonsCleanStopThatFindsTheRegistrationGoneAfterTwoLostDeletesAnswersDeleted rewrites the
// registration before each of the stop's first two deletes, and removes it, as another stop does,
// before the third try's second read. That read finds the key gone, so the stop answers 200
// {"deleted":true}.
func TestADaemonsCleanStopThatFindsTheRegistrationGoneAfterTwoLostDeletesAnswersDeleted(t *testing.T) {
	t.Parallel()
	s := newDaemonStopRig(t)
	run := s.newRun(0, "after every registration written")
	deletes, readsAfter := 0, 0
	s.stop(run, func(_ context.Context, _ int, isDelete bool) {
		switch {
		case isDelete && deletes < 2:
			deletes++
			s.write(run, 0, s.t0+int64(deletes))
		case !isDelete && deletes == 2:
			readsAfter++
			if readsAfter == 2 {
				s.write(run, removedWrite, 0)
			}
		}
	})
	if deletes != 2 || readsAfter < 2 {
		t.Fatalf("control: the stop made %d deletes and %d reads after the second; want the removal to land before the third try's second read (steps %v)", deletes, readsAfter, run.steps)
	}
	if why := run.verdict(); why != "" {
		t.Errorf("%s; it read %s and answered %d %s (steps %v)", why, run.readScopes(), run.code, run.body, run.steps)
	}
}

// TestADaemonsCleanStopAnswers409OnlyWhenItsDeadlineEndsWhileRewritesKeepWinning rewrites the
// registration, in the scope the stop may remove, before each delete the stop makes. No count of
// tries ends the stop: it reads, judges and deletes again after each lost delete until the request's
// deadline ends, and only then answers 409, having deleted nothing.
func TestADaemonsCleanStopAnswers409OnlyWhenItsDeadlineEndsWhileRewritesKeepWinning(t *testing.T) {
	t.Parallel()
	// rewrites is more lost deletes than any count the stop could stop at short of its deadline.
	const rewrites = 5
	s := newDaemonStopRig(t)
	run := s.newRun(0, "after every registration written")
	lost, ended := 0, false
	s.stop(run, func(ctx context.Context, _ int, isDelete bool) {
		switch {
		case isDelete:
			lost++
			s.write(run, 0, s.t0+int64(lost))
		case lost == rewrites && !ended:
			ended = true
			s.rig.harness.sessionClock.Advance(listenerSendRequestBudget)
			if ctx.Err() == nil {
				s.t.Fatalf("fixture: the route clock reached the request's budget and its context has not ended")
			}
		}
	})
	if !ended {
		t.Errorf("the stop answered %d %s after %d lost deletes, before its deadline; want it to try again after each lost delete until the deadline (steps %v)", run.code, run.body, lost, run.steps)
	}
	if run.code != http.StatusConflict || !strings.Contains(run.body, "nothing was deleted") {
		t.Errorf("the stop whose every delete lost to a rewrite until its deadline answered %d %s; want 409 saying nothing was deleted", run.code, run.body)
	}
	if lost != rewrites || run.final != run.written {
		t.Errorf("the stop made %d deletes and the bucket holds revision %d; want %d deletes, one after each rewrite and none past the deadline, and the bucket holding the last rewrite, %d", lost, run.final, rewrites, run.written)
	}
}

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
// before it runs, before(n, isDelete) runs (n counts the stop's steps from 1), so a case can land a
// competing write at that point, and the step is recorded with what it found.
type stopSteps struct {
	nats.KeyValue
	inner  bus.KeyValue
	target string

	mu     sync.Mutex
	armed  bool
	steps  []stopStep
	before func(n int, isDelete bool)
}

func (s *stopSteps) wrap(kv bus.KeyValue) bus.KeyValue {
	s.KeyValue, s.inner = kv.Legacy(), kv
	return bus.NewKeyValue(s, watchHandleFor(s, kv.WatchHandle()), kv.Streams())
}

func (s *stopSteps) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &stopStepsJS{KeyValue: inner, s: s}
}

func (s *stopSteps) arm(before func(n int, isDelete bool)) {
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
		before(n, isDelete)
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
}

const keptForItsTime = `{"deleted":false,"reason":"the registration was written after the moment the delete belongs to"}`

// verdict answers what is wrong with one run of the stop, or "" when nothing is: a 200 must follow
// only reads every one of which found a revision whose scope passes the rule and is the scope the
// first read found; a deleted answer must name a revision the stop read or a key it read as absent;
// a kept answer must rest on the revision it read last; any read of a revision that fails the rule
// or changes the scope, and a first read that finds no registration, must give the binding 403 and
// delete nothing.
func (r stopRun) verdict(refusal string) string {
	if len(r.steps) == 0 {
		return "fixture: the stop made no read of the key"
	}
	read := map[uint64]bool{}
	refuse, first := !r.steps[0].present, -1
	deleted := false
	for _, step := range r.steps {
		if step.err != nil {
			return "fixture: a step failed: " + step.err.Error()
		}
		if step.delete {
			deleted = deleted || step.present
			continue
		}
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
		if r.code != http.StatusForbidden || !strings.Contains(r.body, refusal) || deleted {
			return fmt.Sprintf("a read found a scope the stop may not remove, or no registration, so the answer must be the binding 403 with nothing deleted (deleted %t)", deleted)
		}
		return ""
	}
	if r.code != http.StatusOK {
		return "every read passed and at most two writes competed, so the answer must be 200"
	}
	last := r.steps[len(r.steps)-1]
	switch r.body {
	case `{"deleted":true}`:
		removed := last.delete && last.present && read[last.revision] && r.at[last.revision] <= r.cutoff
		absent := !last.delete && !last.present && !deleted
		if !removed && !absent {
			return "a deleted answer must follow the delete of a revision the stop read and dated at or before its moment, or a read of an absent key"
		}
	case keptForItsTime:
		if last.delete || !last.present || r.at[last.revision] <= r.cutoff {
			return "a kept answer must rest on the revision the stop read last, written after its moment"
		}
	default:
		return "a 200 that neither deletes a judged revision nor keeps the last one read for its time"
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

// TestADaemonsCleanStopAnswersOnlyForTheRevisionsItJudged runs the INFRA daemon's clean stop of one
// session under every interleaving of up to two competing writes with the stop's own steps: its
// reads of the registration and its deletes. Each case starts from one registration of a scope in
// daemonStopScopes; each competing write writes a registration of one of those scopes, or removes
// it; a write may land before any step the stop makes, and two writes before the same step land in
// order. The enumeration is depth-first: a write lands only before a step the run without it made,
// so every case is a distinct interleaving and none is left out.
func TestADaemonsCleanStopAnswersOnlyForTheRevisionsItJudged(t *testing.T) {
	t.Parallel()
	const target = "ses_daemon_stop_interleaved"
	const daemon = "access-token-of-the-INFRA-daemon"
	probe := &stopSteps{target: target}
	rig := newPrivateRigWith(t, privateRigOptions{sessions: []session.SessionRegistryOption{session.WithSessionBucketWrap(probe.wrap)}})
	rig.broker.Says(daemon, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	raw, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	// Each scope copies a registration the listener's own route wrote: a broker token's of INFRA,
	// of PUB and of no project, and the shared bearer's.
	registerOn := func(sessionID string, projects ...string) {
		token := "access-token-of-" + sessionID
		answer := sessionAnswer(sessionID, "ada@example.com", rig.caller.JKT())
		answer.Projects = projects
		rig.broker.Says(token, answer)
		requireStatus(t, rig.subscribe(t, token, sessionID), http.StatusOK, "the registration of "+sessionID)
	}
	templates := map[string]map[string]json.RawMessage{}
	for name, register := range map[string]func(session string){
		"infra": func(s string) { registerOn(s, "INFRA") },
		"pub":   func(s string) { registerOn(s, "PUB") },
		"none":  func(s string) { registerOn(s) },
		"shared": func(s string) {
			requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(s, "epoch-1")), http.StatusOK, "the registration of "+s)
		},
	} {
		s := "ses_daemon_stop_template_" + name
		register(s)
		entry, err := raw.Get(s)
		if err != nil {
			t.Fatalf("read %s's registration: %v", s, err)
		}
		var row map[string]json.RawMessage
		if err := json.Unmarshal(entry.Value(), &row); err != nil {
			t.Fatalf("decode %s's registration: %v", s, err)
		}
		if _, recorded := row["credential_at"]; !recorded {
			t.Fatalf("control: %s's registration records no credential: %s", s, entry.Value())
		}
		templates[name] = row
	}
	// The stopped session's own registration gives it a known-session record, so the stop copies the
	// registration's scope onto it and reads the registration once more before its delete.
	registerOn(target, "INFRA")
	t0 := rig.harness.sessionClock.Now().UnixMilli() - 10_000
	cutoffs := map[string]int64{
		"before the first registration":    t0 - 500,
		"between it and the writes":        t0 + 500,
		"after every registration written": t0 + 5_000,
	}
	value := func(scope int, at int64) []byte {
		row := maps.Clone(templates[daemonStopScopes[scope].template])
		row["session_id"] = json.RawMessage(strconv.Quote(target))
		row["updated_at"] = json.RawMessage(strconv.FormatInt(at, 10))
		delete(row, "credential_at")
		if daemonStopScopes[scope].recorded {
			row["credential_at"] = row["updated_at"]
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode a registration of %s: %v", daemonStopScopes[scope].name, err)
		}
		if decoded, err := session.DecodeEntry(target, encoded); err != nil || decoded.CredentialRecorded() != daemonStopScopes[scope].recorded {
			t.Fatalf("control: a registration of %s decodes as recorded %t (%v)", daemonStopScopes[scope].name, decoded.CredentialRecorded(), err)
		}
		return encoded
	}
	refusal := "this access token acts as session legion-daemon:INFRA, so it may not act as " + target
	stop := func(cutoff int64, before func(n int, isDelete bool)) (*httptest.ResponseRecorder, []stopStep) {
		request := brokerTokenRequest(t, rig.caller, http.MethodDelete, "/v1/sessions/"+target+"?if_not_registered_after="+strconv.FormatInt(cutoff, 10), daemon, "")
		request = request.WithContext(context.WithValue(request.Context(), stopCaseKey{}, true))
		recorder := httptest.NewRecorder()
		probe.arm(before)
		var once sync.Once
		var steps []stopStep
		answered := func() { once.Do(func() { steps = probe.disarm() }) }
		rig.handler.ServeHTTP(answeredGate{ResponseRecorder: recorder, answered: answered}, request)
		answered()
		rig.deps.consumers.deletes.Wait()
		return recorder, steps
	}
	put := func(run *stopRun, scope int, at int64) {
		revision, err := raw.Put(target, value(scope, at))
		if err != nil {
			t.Fatalf("write a registration of %s: %v", daemonStopScopes[scope].name, err)
		}
		run.scope[revision], run.at[revision] = scope, at
	}
	runCase := func(c stopCase) stopRun {
		run := stopRun{scope: map[uint64]int{}, at: map[uint64]int64{}, cutoff: cutoffs[c.cutoff]}
		put(&run, c.initial, t0)
		answer, steps := stop(run.cutoff, func(n int, _ bool) {
			for i, w := range c.writes {
				switch {
				case w.at != n:
				case w.variant == removedWrite:
					if err := raw.Delete(target); err != nil {
						t.Fatalf("remove the registration: %v", err)
					}
				default:
					put(&run, w.variant, t0+int64(i+1)*1_000)
				}
			}
		})
		run.code, run.body, run.steps = answer.Code, strings.TrimSpace(answer.Body.String()), steps
		return run
	}

	// failures holds, for each distinct verdict and answer, how many interleavings got it and the
	// first of them.
	type failure struct {
		first string
		count int
	}
	failures := map[string]*failure{}
	var kinds []string
	cases, withTwo, mostLost := 0, 0, 0
	var walk func(c stopCase)
	walk = func(c stopCase) {
		run := runCase(c)
		cases++
		if len(c.writes) == 2 {
			withTwo++
		}
		lost := 0
		for _, step := range run.steps {
			if step.delete && !step.present {
				lost++
			}
		}
		mostLost = max(mostLost, lost)
		if why := run.verdict(refusal); why != "" {
			kind := fmt.Sprintf("%s; it read %s, lost %d deletes and answered %d %s", why, run.readScopes(), lost, run.code, run.body)
			if failures[kind] == nil {
				failures[kind] = &failure{first: fmt.Sprintf("%s: steps %v", c, run.steps)}
				kinds = append(kinds, kind)
			}
			failures[kind].count++
		}
		if len(c.writes) == 2 {
			return
		}
		from := 1
		if len(c.writes) > 0 {
			from = c.writes[len(c.writes)-1].at
		}
		for at := from; at <= len(run.steps); at++ {
			for variant := 0; variant <= removedWrite; variant++ {
				walk(stopCase{initial: c.initial, cutoff: c.cutoff, writes: append(slices.Clone(c.writes), plannedWrite{at, variant})})
			}
		}
	}
	for initial := range daemonStopScopes {
		for _, cutoff := range slices.Sorted(maps.Keys(cutoffs)) {
			walk(stopCase{initial: initial, cutoff: cutoff})
		}
	}
	t.Logf("%d interleavings, %d with two competing writes; the most deletes one stop lost was %d", cases, withTwo, mostLost)
	if withTwo == 0 || mostLost < 2 {
		t.Fatalf("control: the enumeration reached %d cases with two writes and at most %d lost deletes in one stop, want both writes reaching a stop that loses two deletes", withTwo, mostLost)
	}
	for _, kind := range kinds {
		t.Errorf("%d interleavings: %s; the first: %s", failures[kind].count, kind, failures[kind].first)
	}

	t.Run("a registration rewritten before every delete ends the stop with 409 and deletes nothing", func(t *testing.T) {
		run := stopRun{scope: map[uint64]int{}, at: map[uint64]int64{}, cutoff: cutoffs["after every registration written"]}
		put(&run, 0, t0)
		rewrites := 0
		answer, steps := stop(run.cutoff, func(_ int, isDelete bool) {
			if isDelete && rewrites < 50 {
				rewrites++
				put(&run, 0, t0+int64(rewrites))
			}
		})
		body := strings.TrimSpace(answer.Body.String())
		if answer.Code != http.StatusConflict || !strings.Contains(body, "nothing was deleted") {
			t.Errorf("a stop whose every delete lost to a rewrite of the same scope answered %d %s after %d rewrites; want 409 saying nothing was deleted", answer.Code, body, rewrites)
		}
		if rewrites < 2 || rewrites == 50 {
			t.Errorf("the stop made %d deletes before it answered; want it to try again after a lost delete, and to stop trying well before 50", rewrites)
		}
		for _, step := range steps {
			if step.delete && step.present {
				t.Errorf("the stop deleted revision %d although every delete was to lose", step.revision)
			}
		}
	})
}

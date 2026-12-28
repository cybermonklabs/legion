package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func headAt(revision, generation int64) policyrev.Head {
	return policyrev.Head{Revision: revision, ProfileGeneration: generation, ProfileFileDigest: fmt.Sprintf("sha256:f%d", generation),
		ConfigurationDigest: fmt.Sprintf("sha256:c%d", generation), SnapshotDigest: fmt.Sprintf("sha256:s%d", generation)}
}

func candidateAt(generation int64) *policyrev.Candidate {
	head := headAt(1, generation)
	return &policyrev.Candidate{ProfileGeneration: generation, ProfileFileDigest: head.ProfileFileDigest,
		ConfigurationDigest: head.ConfigurationDigest, SnapshotDigest: head.SnapshotDigest, Full: true}
}

// fakePolicy is a live policy and its candidate. afterRead runs once, after the next read of
// either, and switching inside each switch, whose error it is.
type fakePolicy struct {
	mu        sync.Mutex
	served    policyrev.Head
	candidate *policyrev.Candidate
	activated chan struct{}
	afterRead func()
	switching func() error
	sought    atomic.Int64
}

func servingPolicy(served policyrev.Head, candidate *policyrev.Candidate) *fakePolicy {
	activated := make(chan struct{})
	close(activated)
	return &fakePolicy{served: served, candidate: candidate, activated: activated}
}

func (p *fakePolicy) set(served policyrev.Head, candidate *policyrev.Candidate) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.served, p.candidate = served, candidate
}

func (p *fakePolicy) afterNextRead(after func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.afterRead = after
}

func (p *fakePolicy) read() {
	p.mu.Lock()
	after := p.afterRead
	p.afterRead = nil
	p.mu.Unlock()
	if after != nil {
		after()
	}
}

func (p *fakePolicy) Get() *policy.Set {
	defer p.read()
	p.mu.Lock()
	defer p.mu.Unlock()
	return &policy.Set{Head: p.served}
}

func (p *fakePolicy) Activated() <-chan struct{} { return p.activated }

func (p *fakePolicy) CandidateIdentity() (policyrev.Candidate, time.Time, bool) {
	defer p.read()
	return p.PreparedCandidate()
}

func (p *fakePolicy) PreparedCandidate() (policyrev.Candidate, time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.candidate == nil {
		return policyrev.Candidate{}, time.Time{}, false
	}
	return *p.candidate, time.Unix(1, 0), true
}

func (p *fakePolicy) CandidateRequest(request policyrev.ActivationRequest) (policyrev.Candidate, error) {
	candidate, _, held := p.PreparedCandidate()
	switch {
	case !held:
		return policyrev.Candidate{}, policy.ErrNoCandidate
	case !request.Names(candidate):
		return policyrev.Candidate{}, policyrev.ErrActivationRequest
	}
	return candidate, nil
}

func (p *fakePolicy) Prepared(head policyrev.Head) bool {
	candidate, _, held := p.PreparedCandidate()
	return held && head.Exactly(candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest)
}

func (p *fakePolicy) SelectPrepared(_ context.Context, head policyrev.Head) (bool, error) {
	if p.switching != nil {
		if err := p.switching(); err != nil {
			return false, err
		}
	}
	p.set(head, nil)
	return true, nil
}

// SeekHead counts the looks at which the replica had this process seek the head.
func (p *fakePolicy) SeekHead() bool {
	p.sought.Add(1)
	return false
}

// fakeReplicaStore is the database as one process sees it: the head, and the process's own row,
// nil while it has none. inBeat runs once, inside the next beat, before it lands, and inRegister in
// each registration, the first failRegisters of which get no answer. exited is the processes whose
// rows a proof of exit has taken off.
type fakeReplicaStore struct {
	mu                         sync.Mutex
	head                       policyrev.Head
	refused                    error
	row                        *store.PolicyReplica
	registered, beats, deletes int
	failBeats, failDeletes     int
	failRegisters              int
	inBeat                     func(ctx context.Context)
	inRegister                 func()
	addresses                  []store.PolicyAddress
	exited                     []string
}

var errDatabase = errors.New("the database did not answer")

func (s *fakeReplicaStore) do(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// now is the process's row, the zero row where it has none, and how many beats have landed.
func (s *fakeReplicaStore) now() (row store.PolicyReplica, registered bool, beats int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row != nil {
		row = *s.row
	}
	return row, s.row != nil, s.beats
}

func (s *fakeReplicaStore) RegisterPolicyReplica(_ context.Context, r store.PolicyReplica) (policyrev.Head, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.registered++
	if s.inRegister != nil {
		s.inRegister()
	}
	if s.failRegisters > 0 {
		s.failRegisters--
		return policyrev.Head{}, errDatabase
	}
	if s.refused == nil {
		s.row = &r
	}
	return s.head, s.refused
}

func (s *fakeReplicaStore) BeatPolicyReplica(ctx context.Context, r store.PolicyReplica) error {
	s.mu.Lock()
	inBeat := s.inBeat
	s.inBeat = nil
	s.mu.Unlock()
	if inBeat != nil {
		inBeat(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failBeats > 0 {
		s.failBeats--
		return errDatabase
	}
	if s.row == nil {
		return store.ErrReplicaMissing
	}
	s.row = &r
	s.beats++
	return nil
}

func (s *fakeReplicaStore) WithdrawPolicyCandidacy(context.Context, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row != nil {
		writePrepared(s.row, policyrev.Candidate{}, time.Time{})
	}
	return nil
}

func (s *fakeReplicaStore) EndPolicyReplica(context.Context, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletes++
	if s.failDeletes > 0 {
		s.failDeletes--
		return errDatabase
	}
	s.row = nil
	return nil
}

func (s *fakeReplicaStore) RetireExitedReplica(_ context.Context, r store.PolicyReplica) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exited = append(s.exited, r.Process)
	return true, nil
}

func (s *fakeReplicaStore) PolicyIdentity(context.Context) (policyrev.Head, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.head, nil
}

func (s *fakeReplicaStore) ServingSuccessor(context.Context, string, policyrev.Head) (bool, error) {
	return true, nil
}

func (s *fakeReplicaStore) PolicyAddresses(context.Context) ([]store.PolicyAddress, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.addresses, nil
}

// A candidate of a store of its own is listed again only for an activation: while a request waits
// for it, or while two processes hold different listings of it and so can never agree. One that is
// only mounted costs no listing.
func TestACandidateOfItsOwnStoreIsListedAgainOnlyForAnActivation(t *testing.T) {
	t.Parallel()
	mine := candidateAt(2)
	holding := func(live bool, generation int64, snapshot string) []store.PolicyAddress {
		candidate := candidateAt(generation)
		return []store.PolicyAddress{{Serves: "https://b.example", Processes: []store.PolicyReplica{{Process: "b", Live: live,
			PreparedGeneration: generation, PreparedProfileFileDigest: candidate.ProfileFileDigest,
			PreparedConfigurationDigest: candidate.ConfigurationDigest, PreparedSnapshotDigest: snapshot}}}}
	}
	for _, row := range []struct {
		name      string
		waits     bool
		candidate *policyrev.Candidate
		others    []store.PolicyAddress
		want      bool
	}{
		{"only mounted", false, mine, holding(true, 2, mine.SnapshotDigest), false},
		{"a request waits for it", true, mine, holding(true, 2, mine.SnapshotDigest), true},
		{"another process holds another listing of it", false, mine, holding(true, 2, "sha256:other"), true},
		{"a process that has stopped beating holds another listing", false, mine, holding(false, 2, "sha256:other"), false},
		{"another process holds another candidate", false, mine, holding(true, 3, "sha256:other"), false},
		{"another process holds none", false, mine, holding(true, 2, ""), false},
		{"this process holds none", false, nil, holding(true, 2, "sha256:other"), false},
	} {
		r := newPolicyReplica(&fakeReplicaStore{addresses: row.others}, "https://a.example")
		r.policy, r.requests = servingPolicy(headAt(1, 1), row.candidate), &activationRequests{}
		r.requests.waits.Store(row.waits)
		if got := r.wantsListing(t.Context()); got != row.want {
			t.Errorf("%s: a new listing is wanted = %t; want %t", row.name, got, row.want)
		}
	}
}

func TestAProcessRetiresOnlyAnotherOfItsPodThatIsProvedToHaveExited(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		exits  bool
		change func(other *store.PolicyReplica)
		want   bool
	}{
		{name: "it has exited", exits: true, want: true},
		{name: "it runs and does not beat"},
		{name: "its row still beats", exits: true, change: func(other *store.PolicyReplica) { other.Live = true }},
		{name: "it is of another pod", exits: true, change: func(other *store.PolicyReplica) { other.Pod = "pod-b" }},
		{name: "its row names no lock", exits: true, change: func(other *store.PolicyReplica) { other.ExitLock = "" }},
		{name: "its row names another file", exits: true, change: func(other *store.PolicyReplica) { other.ExitLock = "0:0" }},
		{name: "its file is gone", exits: true, change: func(other *store.PolicyReplica) { other.Process = "a-unknown" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			old, err := takeProcessLock(dir, "a-old")
			if err != nil {
				t.Fatal(err)
			}
			other := store.PolicyReplica{Process: "a-old", Pod: "pod-a", ExitLock: old.file}
			if row.change != nil {
				row.change(&other)
			}
			st := &fakeReplicaStore{addresses: []store.PolicyAddress{{Serves: "https://a.example", Processes: []store.PolicyReplica{other}}}}
			r := newPolicyReplica(st, "https://a.example")
			r.row.Pod = "pod-a"
			lock, err := takeProcessLock(dir, r.row.Process)
			if err != nil {
				t.Fatal(err)
			}
			r.hold(lock)
			if row.exits {
				exits(t, old)
			}
			r.retireExited(t.Context())
			if retired := len(st.exited) == 1; retired != row.want {
				t.Fatalf("it took off the rows of %q; want a-old's taken off: %t", st.exited, row.want)
			}
		})
	}
}

func TestARowStopsNamingALockThatIsLost(t *testing.T) {
	t.Parallel()
	st := &fakeReplicaStore{head: headAt(1, 1), row: &store.PolicyReplica{}}
	r := newPolicyReplica(st, "https://a.example")
	lock, err := takeProcessLock(t.TempDir(), r.row.Process)
	if err != nil {
		t.Fatal(err)
	}
	r.hold(lock)
	r.policy, r.live = servingPolicy(headAt(1, 1), nil), true
	for _, want := range []string{lock.file, ""} {
		if _, err := r.write(t.Context(), false, func(*store.PolicyReplica) {}); err != nil {
			t.Fatal(err)
		}
		if row, _, _ := st.now(); row.ExitLock != want {
			t.Fatalf("the beat names the lock %q; want %q", row.ExitLock, want)
		}
		if want != "" {
			exits(t, lock)
		}
	}
}

func TestAStopLeavesTheRowWhileAHandlerRuns(t *testing.T) {
	t.Parallel()
	for _, answering := range []bool{false, true} {
		st := &fakeReplicaStore{head: headAt(1, 1)}
		r, stop := announced(t, st, servingPolicy(headAt(1, 1), nil), time.Hour)
		r.answering.Store(answering)
		stop()
		if _, registered, _ := st.now(); registered != answering {
			t.Errorf("after the stop of a process with a handler running = %t, its row is there: %t; want %t", answering, registered, answering)
		}
	}
}

func candidacyOf(head policyrev.Head) policy.Candidacy {
	return policy.Candidacy{Generation: head.ProfileGeneration, ProfileFile: head.ProfileFileDigest, Configuration: head.ConfigurationDigest, Snapshot: head.SnapshotDigest, Base: head.Revision}
}

// announced is a process that serves current, registered at st, which beats every beat.
func announced(t *testing.T, st *fakeReplicaStore, current *fakePolicy, beat time.Duration) (r *policyReplica, stop func()) {
	t.Helper()
	serving, end := context.WithCancel(t.Context())
	r = newPolicyReplica(st, "https://a.example")
	r.serving, r.policy, r.beat, r.retry = serving, current, beat, time.Millisecond
	stop = func() { end(); r.Ended() }
	if err := r.Announce(t.Context(), candidacyOf(headAt(1, 1))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return r, stop
}

// An activation can commit while a running process has no row, so that process may serve again only
// once it has passed a start's checks. A database that does not answer has refused nothing: the process
// tries again while its requests wait, and ends once the time of a write is over. The control: a beat
// that fails otherwise proves nothing of the row, and changes nothing.
//
// Control of the restored rows: testdata/mutants/cipherd-rejoin-above-the-head.patch, under which a
// process goes on serving a policy that the database no longer has as committed.
func TestAProcessWhoseRowIsGoneServesOnlyOnceItHasRegisteredAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		change        func(*fakeReplicaStore)
		registrations int
		ended         error
		beat          error
	}{
		{name: "it may register", change: func(st *fakeReplicaStore) { st.row = nil }, registrations: 1},
		{name: "its access settings are not those activated", change: func(st *fakeReplicaStore) { st.row, st.refused = nil, policyrev.ErrCandidateAccess },
			registrations: 1, ended: policyrev.ErrCandidateAccess, beat: policyrev.ErrCandidateAccess},
		{name: "the database answers the third registration", change: func(st *fakeReplicaStore) { st.row, st.failRegisters = nil, 2 }, registrations: 3},
		{name: "the database refuses once it answers", change: func(st *fakeReplicaStore) {
			st.row, st.failRegisters, st.refused = nil, 1, policyrev.ErrCandidateAccess
		}, registrations: 2, ended: policyrev.ErrCandidateAccess, beat: policyrev.ErrCandidateAccess},
		{name: "the database answers no registration", change: func(st *fakeReplicaStore) { st.row, st.failRegisters = nil, 100 },
			registrations: 3, ended: errDatabase, beat: errDatabase},
		{name: "the database was restored to before the last activation", change: func(st *fakeReplicaStore) { st.row, st.head = nil, headAt(1, 0) },
			registrations: 1, ended: errHeadNotHeld, beat: errHeadNotHeld},
		{name: "the database was restored to before any policy", change: func(st *fakeReplicaStore) { st.row, st.head = nil, policyrev.Head{} },
			registrations: 1, ended: errHeadNotHeld, beat: errHeadNotHeld},
		{name: "control: the beat did not reach the database", change: func(st *fakeReplicaStore) { st.failBeats = 1 }, beat: errDatabase},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				st := &fakeReplicaStore{head: headAt(1, 1)}
				r, _ := announced(t, st, servingPolicy(headAt(1, 1), nil), time.Hour)
				var ended error
				r.refuse = func(err error) { ended = err }
				// Three tries fit in replicaBeat, the time of a write: at once, and after each pause.
				r.retry = replicaBeat * 2 / 5
				admits := func() bool {
					if !r.admission.TryRLock() {
						return false
					}
					r.admission.RUnlock()
					return true
				}
				registrations, during := 0, false
				st.do(func() {
					row.change(st)
					st.inRegister = func() { registrations++; during = during || admits() }
				})
				if _, err := r.write(t.Context(), false, func(*store.PolicyReplica) {}); !errors.Is(err, row.beat) {
					t.Fatalf("the beat = %v; want %v", err, row.beat)
				}
				if registrations != row.registrations || during {
					t.Errorf("it registered again %d times, and took requests meanwhile: %t; want %d times, and no request", registrations, during, row.registrations)
				}
				if !errors.Is(ended, row.ended) || (ended != nil) != (row.ended != nil) {
					t.Errorf("the process ended for %v; want %v", ended, row.ended)
				}
				if row.ended != nil {
					if admits() {
						t.Error("a process that did not register takes requests")
					}
					st.do(func() {
						if st.deletes != 0 {
							t.Errorf("it deleted its row %d times; want none, since requests it let in may still run", st.deletes)
						}
					})
					return
				}
				served := false
				r.admitting(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true })).
					ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
				if !served {
					t.Error("the process passed no request on")
				}
			})
		})
	}
}

func TestAProcessThatCannotHoldTheHeadNeverServes(t *testing.T) {
	t.Parallel()
	refused := errors.New("check_violation")
	for _, row := range []struct {
		name string
		st   *fakeReplicaStore
		want []string
	}{
		{"the head it registered under is of neither policy", &fakeReplicaStore{head: headAt(9, 3)}, []string{"generation=1", "generation=2", "generation=3"}},
		{"the database refuses its row", &fakeReplicaStore{refused: refused}, []string{refused.Error()}},
	} {
		r := newPolicyReplica(row.st, "https://a.example")
		r.policy = servingPolicy(headAt(1, 1), candidateAt(2))
		err := r.Announce(t.Context(), candidacyOf(headAt(1, 1)))
		if err == nil {
			t.Errorf("%s: Announce answered nil; want the start refused", row.name)
			continue
		}
		for _, want := range row.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: Announce = %v; want it to name %s", row.name, err, want)
			}
		}
		if _, registered, _ := row.st.now(); registered || row.st.registered != 1 || row.st.deletes != 1 {
			t.Errorf("%s: %d registrations, %d deletes, a row left: %t; want one registration, not retried, and its row deleted", row.name, row.st.registered, row.st.deletes, registered)
		}
	}
}

func TestAWaitingProcessOffersItsLoadAsItsCandidate(t *testing.T) {
	t.Parallel()
	st := &fakeReplicaStore{head: headAt(1, 1)}
	r := newPolicyReplica(st, "https://a.example")
	serving, end := context.WithCancel(t.Context())
	r.serving = serving
	r.policy = &fakePolicy{candidate: candidateAt(2), activated: make(chan struct{})}
	t.Cleanup(func() { end(); r.Ended() })
	if err := r.Announce(t.Context(), candidacyOf(headAt(1, 2))); err != nil {
		t.Fatal(err)
	}
	row, _, _ := st.now()
	if row.ProfileGeneration != 2 || row.SnapshotDigest != "" || row.PreparedGeneration != 2 || row.PreparedSnapshotDigest != "sha256:s2" || row.PreparedAt.IsZero() {
		t.Fatalf("the waiting process registered %+v; want generation 2 with no served snapshot, and its load as the candidate", row)
	}
}

func TestARowReadDuringASwitchStillHoldsTheHead(t *testing.T) {
	t.Parallel()
	current := servingPolicy(headAt(1, 1), candidateAt(2))
	current.afterNextRead(func() { current.set(headAt(2, 2), nil) })
	r := newPolicyReplica(&fakeReplicaStore{}, "https://a.example")
	r.policy = current
	r.observe()
	if !holdsHead(r.row, headAt(2, 2)) {
		t.Fatalf("a switch between the row's two reads left %+v, which cannot hold the new head", r.row)
	}
}

func TestNoBeatPutsAWithdrawnCandidateBack(t *testing.T) {
	t.Parallel()
	st, current := &fakeReplicaStore{head: headAt(1, 1)}, servingPolicy(headAt(1, 1), candidateAt(2))
	r, _ := announced(t, st, current, time.Hour)
	if row, _, _ := st.now(); row.PreparedSnapshotDigest != "sha256:s2" {
		t.Fatalf("the process registered %+v; want it to offer its candidate", row)
	}
	read, release := make(chan struct{}), make(chan struct{})
	current.afterNextRead(func() { close(read); <-release })
	beat := func() error {
		_, err := r.write(t.Context(), false, func(*store.PolicyReplica) {})
		return err
	}
	beaten, withdrawn := make(chan error, 1), make(chan error, 1)
	go func() { beaten <- beat() }()
	testwait.Receive(t, "the beat's read of its candidate", read)
	if r.writes.TryLock() {
		r.writes.Unlock()
		close(release)
		t.Fatal("the writes lock was free between a beat's read of its candidate and its write; a withdrawal could end there, and the beat put the candidate back")
	}
	current.set(headAt(1, 1), nil)
	go func() { withdrawn <- r.Withdraw(t.Context()) }()
	close(release)
	if err := testwait.Receive(t, "the held beat", beaten); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the withdrawal", withdrawn); err != nil {
		t.Fatal(err)
	}
	if row, _, _ := st.now(); row.PreparedSnapshotDigest != "" {
		t.Fatalf("once the withdrawal had answered, the row still offers %s", row.PreparedSnapshotDigest)
	}
	if err := beat(); err != nil {
		t.Fatal(err)
	}
	if row, _, _ := st.now(); row.PreparedSnapshotDigest != "" {
		t.Fatalf("the beat after the withdrawal offers %s again", row.PreparedSnapshotDigest)
	}
}

func TestACandidateThisProcessCannotServeYetIsNotOffered(t *testing.T) {
	t.Parallel()
	r := newPolicyReplica(&fakeReplicaStore{}, "https://a.example")
	r.policy = servingPolicy(headAt(1, 1), candidateAt(2))
	ready := false
	r.candidateReady = func() bool { return ready }
	if r.observe(); r.row.ProfileGeneration != 1 || r.row.PreparedSnapshotDigest != "" || !r.row.PreparedAt.IsZero() {
		t.Fatalf("with its candidate's authority not ready the row is %+v; want generation 1 and no candidate", r.row)
	}
	ready = true
	if r.observe(); r.row.PreparedSnapshotDigest != "sha256:s2" {
		t.Fatalf("once it is ready the row is %+v; want it to offer the candidate", r.row)
	}
}

func TestOnlyAProcessThatCannotServeTheHeadLeavesReadiness(t *testing.T) {
	t.Parallel()
	r := newPolicyReplica(&fakeReplicaStore{}, "https://a.example")
	for _, row := range []struct {
		name    string
		current *fakePolicy
		failed  bool
		head    policyrev.Head
		beyond  bool
	}{
		{"it serves the head", servingPolicy(headAt(1, 1), nil), false, headAt(1, 1), false},
		{"it holds the head prepared", servingPolicy(headAt(1, 1), candidateAt(2)), false, headAt(2, 2), false},
		{"it holds the head prepared and could not switch to it", servingPolicy(headAt(1, 1), candidateAt(2)), true, headAt(2, 2), true},
		{"it has switched to the head", servingPolicy(headAt(2, 2), nil), false, headAt(3, 2), false},
		{"it switched after the head was read", servingPolicy(headAt(2, 2), nil), false, headAt(1, 1), false},
		{"it holds neither", servingPolicy(headAt(1, 1), nil), false, headAt(2, 2), true},
		{"it prepared another generation", servingPolicy(headAt(1, 1), candidateAt(3)), false, headAt(2, 2), true},
	} {
		r.policy = row.current
		r.switchFailed.Store(row.failed)
		r.observe()
		if beyond, err := r.headBeyond(t.Context(), r.row, row.head); err != nil || beyond != row.beyond {
			t.Errorf("%s: headBeyond = %t, %v; want %t", row.name, beyond, err, row.beyond)
		}
	}
}

func TestAFailedSwitchCountsUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	current := servingPolicy(headAt(1, 1), candidateAt(2))
	r := newPolicyReplica(&fakeReplicaStore{}, "https://a.example")
	r.policy = current
	current.switching = func() error { return errDatabase }
	if r.adopt(t.Context(), headAt(2, 2)); !r.switchFailed.Load() {
		t.Fatal("a switch that failed is not recorded as failed")
	}
	current.switching = nil
	if r.adopt(t.Context(), headAt(2, 2)); r.switchFailed.Load() || current.Get().Head.Revision != 2 {
		t.Fatalf("after the switch succeeded: failed %t, serving revision %d; want it to serve revision 2", r.switchFailed.Load(), current.Get().Head.Revision)
	}
}

// TestAStartThatCannotSwitchIsNotReady: a start whose last look at the head fails, while another process at
// its address serves that head, is not ready before its first beat. One whose look succeeds is.
//
// Control: testdata/mutants/cipherd-failed-start-is-ready.patch.
func TestAStartThatCannotSwitchIsNotReady(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		failed, ready error
	}{
		{"the look fails", errDatabase, errHeadBeyond},
		{"the look succeeds", nil, nil},
	} {
		r := newPolicyReplica(&fakeReplicaStore{head: headAt(2, 2)}, "https://a.example")
		r.policy = servingPolicy(headAt(1, 1), candidateAt(2))
		r.followAtStart(t.Context(), func(context.Context) error { return row.failed })
		if err := r.Ready(); !errors.Is(err, row.ready) {
			t.Errorf("%s: Ready = %v; want %v", row.name, err, row.ready)
		}
	}
}

// TestEachLookSeeksTheHeadTheProcessOwes: a process that serves asks for another try at the head it owes at
// each look, and one that has not activated yet asks for none.
//
// Control: testdata/mutants/cipherd-no-look-seeks-the-head.patch.
func TestEachLookSeeksTheHeadTheProcessOwes(t *testing.T) {
	t.Parallel()
	serving, staged := servingPolicy(headAt(2, 2), nil), servingPolicy(headAt(2, 2), nil)
	staged.activated = make(chan struct{})
	for _, current := range []*fakePolicy{serving, staged} {
		r := newPolicyReplica(&fakeReplicaStore{}, "https://a.example")
		r.policy = current
		r.adopt(t.Context(), headAt(3, 2))
		r.adopt(t.Context(), headAt(3, 2))
	}
	if served, waited := serving.sought.Load(), staged.sought.Load(); served != 2 || waited != 0 {
		t.Fatalf("two looks sought the head %d times where the process serves and %d where it waits; want 2 and 0", served, waited)
	}
}

func TestASwitchHoldsUpNoBeat(t *testing.T) {
	t.Parallel()
	st, current := &fakeReplicaStore{head: headAt(1, 1)}, servingPolicy(headAt(1, 1), candidateAt(2))
	entered, release := make(chan struct{}, 1), make(chan struct{})
	current.switching = func() error { entered <- struct{}{}; <-release; return nil }
	var released sync.Once
	let := func() { released.Do(func() { close(release) }) }
	r, _ := announced(t, st, current, time.Millisecond)
	t.Cleanup(let)
	st.do(func() { st.head = headAt(2, 2) })
	testwait.Receive(t, "the switch to begin", entered)
	_, _, before := st.now()
	testwait.Eventually(t, "three beats to land while the switch is held", func() bool {
		_, _, beats := st.now()
		return beats >= before+3
	})
	if err := r.Ready(); err != nil {
		t.Errorf("while the switch was held the process was not ready: %v", err)
	}
	let()
	testwait.Eventually(t, "the row to say the process serves generation 2", func() bool {
		row, _, _ := st.now()
		return row.ProfileGeneration == 2 && row.PreparedSnapshotDigest == ""
	})
}

func TestANotificationSwitchesWithNoBeat(t *testing.T) {
	t.Parallel()
	st, current := &fakeReplicaStore{head: headAt(1, 1)}, servingPolicy(headAt(1, 1), candidateAt(2))
	r, _ := announced(t, st, current, time.Hour)
	st.do(func() { st.head = headAt(2, 2) })
	r.wake()
	testwait.Eventually(t, "the woken process to serve generation 2", func() bool {
		row, _, _ := st.now()
		return row.ProfileGeneration == 2
	})
}

func TestTheStopDeletesTheRowAfterTheLastBeat(t *testing.T) {
	t.Parallel()
	st := &fakeReplicaStore{head: headAt(1, 1), failDeletes: 2}
	r, stop := announced(t, st, servingPolicy(headAt(1, 1), nil), time.Millisecond)
	entered, release, cut := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var released sync.Once
	let := func() { released.Do(func() { close(release) }) }
	t.Cleanup(let)
	st.do(func() {
		st.inBeat = func(ctx context.Context) {
			close(entered)
			<-release
			cut <- ctx.Err()
		}
	})
	testwait.Receive(t, "a beat to be under way", entered)
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	testwait.Receive(t, "the end of serving", r.serving.Done())
	st.do(func() {
		if st.deletes != 0 {
			t.Errorf("the row was deleted %d times while a beat was under way, which then puts it back", st.deletes)
		}
	})
	let()
	if err := testwait.Receive(t, "the beat under way", cut); err != nil {
		t.Errorf("the end of serving cut the beat under way: %v", err)
	}
	testwait.Receive(t, "the stop", stopped)
	if _, registered, _ := st.now(); registered || st.deletes != 3 {
		t.Fatalf("after the stop a row is left: %t, in %d deletes; want none left, the third delete having succeeded", registered, st.deletes)
	}
}

func TestTheRowSaysServingUntilTheDrain(t *testing.T) {
	t.Parallel()
	health := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(health.Close)
	st := &fakeReplicaStore{head: headAt(1, 1), failBeats: 2}
	r, _ := announced(t, st, servingPolicy(headAt(1, 1), nil), time.Hour)
	r.HandOver(t.Context(), health.Listener.Addr().String())
	if row, _, _ := st.now(); !row.Serving {
		t.Fatalf("after two failed writes the row is %+v; want it marked serving", row)
	}
	r.Draining(t.Context())
	if row, registered, _ := st.now(); !registered || row.Serving || !row.Draining {
		t.Fatalf("at the drain the row is %+v, registered %t; want it registered, draining and not serving", row, registered)
	}
}

// fakeActivationStore answers whether the request is ready by waiting and snapshot, "" for the
// candidate's own; each activation with the next of answers, nil a receipt, which found says
// another call had written; and each read of a receipt with the next of reads, and then with one.
type fakeActivationStore struct {
	waiting        []string
	snapshot       string
	answers, reads []error
	found          bool
	asked, read    int
}

var errNoReceipt = errors.New("the database holds no receipt of the request")

func fixtureReceipt() policyrev.ActivationReceipt {
	return policyrev.ActivationReceipt{Request: fixtureActivationRequest(), SnapshotDigest: "sha256:s2", Revision: 2,
		Processes: []policyrev.ActivationProcess{{Process: "a-1", Pod: "broker-1", Serves: "https://a.example", SnapshotDigest: "sha256:s2"}}}
}

func (s *fakeActivationStore) PolicyPreparedFor(context.Context, policyrev.ActivationRequest) (bool, string, []string, error) {
	return len(s.waiting) == 0, cmp.Or(s.snapshot, "sha256:s2"), s.waiting, nil
}

func (s *fakeActivationStore) ActivatePolicy(context.Context, policyrev.ActivationRequest, policyrev.Candidate) (policyrev.ActivationReceipt, bool, error) {
	err := s.answers[s.asked]
	s.asked++
	if err != nil {
		return policyrev.ActivationReceipt{}, false, err
	}
	return fixtureReceipt(), !s.found, nil
}

func (s *fakeActivationStore) ReadPolicyActivation(context.Context, string) (policyrev.ActivationReceipt, bool, error) {
	var err error
	if s.read < len(s.reads) {
		err = s.reads[s.read]
	}
	s.read++
	switch {
	case errors.Is(err, errNoReceipt):
		return policyrev.ActivationReceipt{}, false, nil
	case err != nil:
		return policyrev.ActivationReceipt{}, false, err
	}
	return fixtureReceipt(), true, nil
}

func (s *fakeActivationStore) PolicyIdentity(context.Context) (policyrev.Head, error) {
	return headAt(2, 2), nil
}

// convertingCandidate is candidateAt(2) as a candidate that converts the policy store.
func convertingCandidate() *policyrev.Candidate {
	candidate := candidateAt(2)
	candidate.Conversion = &policyrev.PolicyChange{Name: policyrev.AppConversionName}
	return candidate
}

// checkedRequestJSON is activationRequestJSON with checked as its checked_head.
func checkedRequestJSON(t *testing.T, checked string) string {
	t.Helper()
	return identityText(t, withMember(identityObject(t, activationRequestJSON), checkedHeadMember, checked))
}

// Control of the conversion that names no checked head:
// testdata/mutants/cipherd-unchecked-conversion-asked.patch, under which the store is asked.
func TestAnActivationRequestIsActedOnUntilItIsSettled(t *testing.T) {
	t.Parallel()
	request := writeTempFile(t, "request.json", []byte(activationRequestJSON))
	checked := writeTempFile(t, "checked.json", []byte(checkedRequestJSON(t, `{"revision":"1","snapshot_digest":"sha256:s1"}`)))
	for _, row := range []struct {
		name      string
		file      string
		candidate *policyrev.Candidate
		head      policyrev.Head
		answers   []error
		asked     int
		switched  bool
	}{
		{"an absent file", filepath.Join(t.TempDir(), "absent.json"), candidateAt(2), headAt(1, 1), nil, 0, false},
		{"an empty file", writeTempFile(t, "empty.json", nil), candidateAt(2), headAt(1, 1), nil, 0, false},
		{"no candidate", request, nil, headAt(1, 1), nil, 0, false},
		{"another candidate", request, candidateAt(3), headAt(1, 1), nil, 0, false},
		{"a head the request already reached", request, candidateAt(2), headAt(2, 2), nil, 0, false},
		{"causes that pass, then a commit", request, candidateAt(2), headAt(1, 1),
			[]error{policyrev.ErrActivationIncomplete, policyrev.ErrActivationStale, policyrev.ErrHeadMoved, nil}, 4, true},
		{"a superseded request", request, candidateAt(2), headAt(1, 1), []error{policyrev.ErrActivationSuperseded}, 1, false},
		{"a request the store refuses", request, candidateAt(2), headAt(1, 1), []error{policyrev.ErrActivationRequest}, 1, false},
		{"a conversion that names no checked head", request, convertingCandidate(), headAt(1, 1), []error{policyrev.ErrCheckedHead}, 0, false},
		{"a conversion checked over another head than the store's", checked, convertingCandidate(), headAt(1, 1), []error{policyrev.ErrCheckedHead}, 1, false},
		{"a conversion checked over the head", checked, convertingCandidate(), headAt(1, 1), []error{nil}, 1, true},
	} {
		st, current := &fakeActivationStore{answers: row.answers}, servingPolicy(row.head, row.candidate)
		r := newPolicyReplica(&fakeReplicaStore{}, "https://a.example")
		r.policy = current
		requests := newActivationRequests(row.file, st, current, r.adopt)
		for range 6 {
			requests.beat(t.Context(), row.head)
		}
		if st.asked != row.asked {
			t.Errorf("%s: six beats asked for %d activations; want %d", row.name, st.asked, row.asked)
		}
		if switched := current.Get().Head.Revision == 2 && row.head.Revision == 1; switched != row.switched {
			t.Errorf("%s: the process serves revision %d; want it switched: %t", row.name, current.Get().Head.Revision, row.switched)
		}
	}
}

// TestAConversionCheckedAgainIsAskedAgain: a refused conversion is asked for once, and again under the
// same request_id once its request names another checked head.
func TestAConversionCheckedAgainIsAskedAgain(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	file := filepath.Join(t.TempDir(), "request.json")
	st := &fakeActivationStore{answers: []error{policyrev.ErrCheckedHead, nil}}
	requests := newActivationRequests(file, st, servingPolicy(headAt(1, 1), convertingCandidate()), func(context.Context, policyrev.Head) {})
	requests.log = slog.New(slog.NewJSONHandler(&log, nil))
	for _, step := range []struct {
		name, request             string
		refused, asked, committed int
	}{
		{"no checked head", activationRequestJSON, 1, 0, 0},
		{"a head the store refuses", checkedRequestJSON(t, `{"revision":"1","snapshot_digest":"sha256:s1"}`), 2, 1, 0},
		{"the next head", checkedRequestJSON(t, `{"revision":"2","snapshot_digest":"sha256:s2"}`), 2, 2, 1},
	} {
		writeWhole(t, file, step.request)
		for range 3 {
			requests.beat(t.Context(), headAt(1, 1))
		}
		refused, committed := strings.Count(log.String(), policyActivationRefusedMessage), strings.Count(log.String(), policyActivationCommittedMessage)
		if refused != step.refused || st.asked != step.asked || committed != step.committed {
			t.Fatalf("after three beats on a request that names %s: %d refusals, %d activations asked for and %d commits; want %d, %d and %d:\n%s",
				step.name, refused, st.asked, committed, step.refused, step.asked, step.committed, log.String())
		}
	}
}

func TestARequestThatWaitsForAProcessLocksNothing(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	st := &fakeActivationStore{waiting: []string{"https://a.example is not ready", "https://b.example is not ready"},
		answers: []error{policyrev.ErrActivationIncomplete, nil}}
	requests := newActivationRequests(writeTempFile(t, "request.json", []byte(activationRequestJSON)), st,
		servingPolicy(headAt(1, 1), candidateAt(2)), func(context.Context, policyrev.Head) {})
	requests.log = slog.New(slog.NewJSONHandler(&log, nil))
	beats := func(count, asked, committed int, why string) {
		t.Helper()
		for range count {
			requests.beat(t.Context(), headAt(1, 1))
		}
		if said := strings.Count(log.String(), policyActivationCommittedMessage); st.asked != asked || said != committed {
			t.Fatalf("%s: %d activations asked for and %d commits reported; want %d and %d", why, st.asked, said, asked, committed)
		}
	}
	beats(10, 0, 0, "ten beats with two addresses not ready")
	if said := strings.Count(log.String(), policyActivationWaitingMessage); said != 1 || !strings.Contains(log.String(), strings.Join(st.waiting, "; ")) {
		t.Fatalf("ten beats wrote the waiting line %d times; want one that names both addresses:\n%s", said, log.String())
	}
	st.waiting, st.snapshot = nil, "sha256:another"
	beats(1, 0, 0, "every row ready on another snapshot than this process holds")
	st.snapshot = ""
	beats(1, 1, 0, "a process that stops being ready between the two reads")
	beats(1, 2, 1, "every process ready")
	beats(3, 2, 1, "beats after the commit")
}

func TestAnActivationIsReportedOnceByEveryProcessThatFindsIt(t *testing.T) {
	t.Parallel()
	request := writeTempFile(t, "request.json", []byte(activationRequestJSON))
	before, after := headAt(1, 1), headAt(2, 2)
	type reported struct {
		name           string
		answers, reads []error
		found          bool
		heads          []policyrev.Head
		says           []string
	}
	rows := []reported{
		{name: "this process committed it", answers: []error{nil}, heads: []policyrev.Head{before, after, after},
			says: []string{policyActivationCommittedMessage}},
		{name: "another process committed it first", answers: []error{nil}, found: true, heads: []policyrev.Head{before, after, after},
			says: []string{policyActivationFoundMessage}},
		{name: "its answer was lost", answers: []error{errDatabase}, reads: []error{nil}, heads: []policyrev.Head{before, after, after},
			says: []string{policyActivationFoundMessage}},
		{name: "its answer was lost and one read of the receipt failed", answers: []error{errDatabase}, reads: []error{errDatabase, nil},
			heads: []policyrev.Head{before, after, after, after}, says: []string{policyActivationFoundMessage}},
		{name: "its answer was lost and a repeat found the receipt", answers: []error{errDatabase, nil}, found: true,
			heads: []policyrev.Head{before, before, after}, says: []string{policyActivationFoundMessage}},
		{name: "it never asked, as when another process committed and died", reads: []error{nil}, heads: []policyrev.Head{after, after},
			says: []string{policyActivationFoundMessage}},
		{name: "the head has no receipt of the request", reads: []error{errNoReceipt}, heads: []policyrev.Head{after, after},
			says: []string{policyActivationNoReceiptMessage}},
	}
	for _, refusal := range []error{policyrev.ErrActivationIncomplete, policyrev.ErrActivationAddresses, policyrev.ErrActivationStale,
		policyrev.ErrHeadMoved, policyrev.ErrIncomplete} {
		rows = append(rows, reported{name: "refused for now, then committed elsewhere: " + refusal.Error(), answers: []error{fmt.Errorf("%w: for now", refusal)},
			reads: []error{nil}, heads: []policyrev.Head{before, after, after}, says: []string{policyActivationFoundMessage}})
	}
	for _, row := range rows {
		var log bytes.Buffer
		st := &fakeActivationStore{answers: row.answers, reads: row.reads, found: row.found}
		requests := newActivationRequests(request, st, servingPolicy(before, candidateAt(2)), func(context.Context, policyrev.Head) {})
		requests.log = slog.New(slog.NewJSONHandler(&log, nil))
		for _, head := range row.heads {
			requests.beat(t.Context(), head)
		}
		if st.asked != len(row.answers) || st.read != len(row.reads) {
			t.Errorf("%s: %d activations and %d receipt reads; want %d and %d", row.name, st.asked, st.read, len(row.answers), len(row.reads))
		}
		var says []string
		for line := range strings.Lines(log.String()) {
			var fields map[string]any
			if err := json.Unmarshal([]byte(line), &fields); err != nil {
				t.Fatal(err)
			}
			message, _ := fields["msg"].(string)
			switch message {
			case policyActivationNoReceiptMessage:
				says = append(says, message)
				continue
			case policyActivationCommittedMessage, policyActivationFoundMessage:
				says = append(says, message)
			default:
				continue
			}
			for _, name := range []string{"time", "level", "msg"} {
				delete(fields, name)
			}
			if want := map[string]any{
				"request_id": "activate-2-f2-c2", "generation": "2", "profile_file": "sha256:f2", "configuration": "sha256:c2",
				"snapshot": "sha256:s2", "revision": 2.0, "addresses": []any{"https://a.example", "https://b.example"},
				"processes":        []any{map[string]any{"process": "a-1", "pod": "broker-1", "serves": "https://a.example", "snapshot_digest": "sha256:s2"}},
				"apply_repository": "example/deploy", "apply_commit": "0123abcd", "apply_workflow_run": "77", "apply_attempt": "1",
			}; !reflect.DeepEqual(fields, want) {
				t.Errorf("%s: the line %q holds %v; want %v", row.name, message, fields, want)
			}
		}
		if !slices.Equal(says, row.says) {
			t.Errorf("%s: it reported %q; want %q", row.name, says, row.says)
		}
	}
}

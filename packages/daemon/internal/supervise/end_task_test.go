package supervise

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const endTaskText = "carry the phase on"

func readyWithAPhaseTask(t *testing.T, h *harness) string {
	t.Helper()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: endTaskText, Phase: phase.Implementing})
	p := h.claim().Pending
	if p == nil || p.Task != endTaskText {
		t.Fatalf("control: the ready claim holds %+v, want the task of its phase", p)
	}
	return p.ID
}

type harnessPreflightRuntime struct {
	runtime.Runtime
	refusal error
	before  runtime.Locator
	next    uint64
}

func (r *harnessPreflightRuntime) PrepareHarnessStart(_ context.Context, previous runtime.Locator, generation uint64, _ func(context.Context) (runtime.Backend, error)) (func(context.Context) context.Context, func(), error) {
	r.before, r.next = previous, generation
	if r.refusal != nil {
		return nil, nil, r.refusal
	}
	return func(ctx context.Context) context.Context { return ctx }, func() {}, nil
}

func TestProcessKeyRequiresAnAdmittedHello(t *testing.T) {
	h, m, gen := readyEnrollmentMachine(t)
	m.deps.Secrets = nil
	m.deps.Registrar = nil
	hello := StreamHello{Claim: h.token, Generation: gen, AgentSecrets: &AgentSecretsIdentity{Thumbprint: "first"}}
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	hello.Permit = enrollmentPermit(h, gen, expired, true)
	if m.acceptHello(hello) {
		t.Fatal("refused hello was accepted")
	}
	m.publish()
	if m.ProcessKey() != "" {
		t.Fatal("refused hello pinned a process key")
	}
	hello.Permit = enrollmentPermit(h, gen, t.Context(), true)
	if !m.acceptHello(hello) {
		t.Fatal("current hello was rejected")
	}
	m.publish()
	if m.ProcessKey() != "first" {
		t.Fatal("process key depends on enrollment")
	}
	hello.AgentSecrets = &AgentSecretsIdentity{Thumbprint: "replacement"}
	if !m.acceptHello(hello) {
		t.Fatal("repeated hello was rejected")
	}
	m.publish()
	if m.ProcessKey() != "first" {
		t.Fatal("process key changed within one incarnation")
	}
	m.claim.Locator = nil
	m.publish()
	if m.ProcessKey() != "" {
		t.Fatal("process key outlived its locator")
	}
}

func TestRevokedHelloNeverInstallsIdentity(t *testing.T) {
	for _, cut := range []string{"unobserved", "revoked", "replaced", "wrong-generation", "current"} {
		t.Run(cut, func(t *testing.T) {
			m := &Machine{}
			m.deps.Secrets = struct{ Enroller }{}
			m.deps.Registrar = struct{ Registrar }{}
			m.claim.Generation = 3
			m.claim.Locator = &runtime.Locator{Incarnation: "generation"}
			m.claim.BoundHarness = &runtime.HarnessHandoff{}
			m.enrollmentSent = true
			connection, revoke := context.WithCancel(t.Context())
			defer revoke()
			current := true
			permit := &runtime.HelloPermit{Claim: m.claim.Token, Generation: 3, Revoked: connection,
				Admit: func(f func() bool) bool { return current && f() }}
			hello := StreamHello{Claim: m.claim.Token, Generation: 3, Permit: permit,
				AgentSecrets: &AgentSecretsIdentity{Thumbprint: "sample", PodToken: t.Name()}}
			switch cut {
			case "unobserved":
				hello.Permit = nil
			case "revoked":
				revoke()
			case "replaced":
				current = false
			case "wrong-generation":
				permit.Generation++
			}
			accepted := m.acceptHello(hello)
			if cut != "current" {
				if accepted || m.identity != nil || m.helloKey.thumbprint != "" || !m.enrollmentSent {
					t.Fatal("a stale Hello mutated identity state")
				}
				return
			}
			if !accepted || m.identity == nil || m.identity.permit != permit || m.helloKey.thumbprint != "sample" || m.enrollmentSent {
				t.Fatal("live identity missing")
			}
			active, release := permitContext(t.Context(), permit)
			defer release()
			if active.Err() != nil {
				t.Fatal("live enrollment context was canceled")
			}
			m.registration = &podRegistration{incarnation: m.claim.Locator.Incarnation, permit: permit}
			read := m.podToken(m.identity.PodToken)
			revoke()
			if _, err := read(t.Context()); !errors.Is(err, runtime.ErrTokenRefused) {
				t.Fatal("a delayed registrar read outlived the socket")
			}
			select {
			case <-active.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("enrollment did not observe revocation")
			}
			event := PodSessionTaken{Claim: m.claim.Token, Incarnation: m.claim.Locator.Incarnation, registration: m.registration}
			if err := podSessionTaken(m, t.Context(), event); err != nil || m.claim.PodSessionRegistered != "" {
				t.Fatal("delayed registration was accepted after revocation")
			}
		})
	}
}

type cutRegistrationStore struct {
	Store
	cut      context.CancelFunc
	attempts int
}

func (s *cutRegistrationStore) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if c.PodSessionRegistered != "" {
		s.attempts++
		if s.cut != nil {
			s.cut()
		}
		if err := runtime.CheckHarnessRetirement(ctx); err != nil {
			return false, err
		}
	}
	return s.Store.PutClaim(ctx, c)
}

type cutRegistrar struct {
	Registrar
	late  bool
	stops int
}

func (r *cutRegistrar) KeepPodSession(_ context.Context, request PodSession) (func(), error) {
	stop := func() { r.stops++ }
	if r.late {
		return stop, errors.New("scheduled")
	}
	return stop, nil
}

func TestVerifiedTaskWorkerKeyRequiresTheCurrentPermit(t *testing.T) {
	h, m, gen := readyEnrollmentMachine(t)
	life, revoke := context.WithCancel(t.Context())
	defer revoke()
	r := &podRegistration{incarnation: m.claim.Locator.Incarnation, session: m.claim.Session,
		thumbprint: t.Name(), permit: enrollmentPermit(h, gen, life, true), stop: func() {}}
	m.registration = r
	m.claim.PodSessionRegistered = r.incarnation
	old := *r
	taken := PodSessionTaken{Claim: h.token, Incarnation: r.incarnation, registration: &old, expires: h.clock.Now().Add(time.Hour)}
	if err := podSessionTaken(m, h.ctx, taken); err != nil || !r.verifiedUntil.IsZero() || !old.verifiedUntil.IsZero() {
		t.Fatal("an earlier registration renewed the worker key", err)
	}
	taken.registration = r
	if err := podSessionTaken(m, h.ctx, taken); err != nil {
		t.Fatal(err)
	}
	m.publish()
	if m.TaskWorkerKey(m.claim) != r.thumbprint || !r.wakeTask || !r.expires.Equal(taken.expires) {
		t.Fatal("the current registration did not publish its verified key")
	}
	revoke()
	if m.TaskWorkerKey(m.claim) != "" {
		t.Fatal("the published key survived revocation")
	}
	taken.expires = taken.expires.Add(time.Hour)
	if err := podSessionTaken(m, h.ctx, taken); err != nil || !r.verifiedUntil.Equal(r.expires) || !r.expires.Before(taken.expires) {
		t.Fatal("a revoked registration renewed the worker key", err)
	}
	m.publish()
	if m.TaskWorkerKey(m.claim) != "" {
		t.Fatal("the revoked key was published again")
	}
}

func TestRegistrationRevokedAtClaimWrite(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "binding", true: "taken"}[late], func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)
			m := h.m
			gen := h.generation()
			h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
				Incarnation: runtime.SandboxIncarnation("pod", gen),
				Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: gen}}
			loc := m.claim.Locator
			m.claim.PodSessionRegistered = "previous"
			m.helloKey = helloKey{incarnation: loc.Incarnation, thumbprint: "sample"}
			store := &cutRegistrationStore{Store: m.deps.Store}
			registrar := &cutRegistrar{late: late}
			m.deps.Store, m.deps.Registrar = store, registrar
			attempt := func(cut bool) error {
				life, revoke := context.WithCancel(t.Context())
				t.Cleanup(revoke)
				store.cut = nil
				if cut {
					store.cut = revoke
				}
				p := &runtime.HelloPermit{Claim: m.claim.Token, Generation: m.claim.Generation, Revoked: life,
					Admit: func(f func() bool) bool { return life.Err() == nil && f() }}
				m.identity = &heldIdentity{incarnation: loc.Incarnation, permit: p}
				if err := m.ensureRegistered(h.ctx); err != nil || !late {
					return err
				}
				return podSessionTaken(m, h.ctx, PodSessionTaken{Claim: h.token, Incarnation: loc.Incarnation, registration: m.registration})
			}
			if err := attempt(true); !errors.Is(err, runtime.ErrHarnessRetirementChanged) || store.attempts != 1 ||
				m.claim.PodSessionRegistered != "previous" || m.registration != nil || registrar.stops != 1 || m.owedWrite != nil ||
				m.Published().PodSessionRegistered == loc.Incarnation || h.store.load(h.token).PodSessionRegistered == loc.Incarnation {
				t.Fatal("the refused registration survived in memory, the store or a retry")
			}
			if err := attempt(false); err != nil || store.attempts != 2 || m.registration == nil ||
				m.claim.PodSessionRegistered != loc.Incarnation || m.Published().PodSessionRegistered != loc.Incarnation ||
				h.store.load(h.token).PodSessionRegistered != loc.Incarnation {
				t.Fatal("the replacement owner could not register")
			}
			m.stopRegistration()
		})
	}
}

type afterSocketCommit struct {
	Store
	revoke                 context.CancelFunc
	uncertain              bool
	withholdRead           bool
	rollback               bool
	aborted                error
	writes, carried, reads int
}

func (s *afterSocketCommit) complete(over bool, err error) (bool, error) {
	s.writes++
	if err != nil || s.revoke == nil {
		return over, err
	}
	s.revoke()
	s.revoke = nil
	if s.uncertain {
		return false, pg.ErrCommitOutcomeUnknown
	}
	return over, nil
}

func (s *afterSocketCommit) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if s.rollback && s.revoke != nil {
		return s.complete(false, s.aborted)
	}
	return s.complete(s.Store.PutClaim(ctx, c))
}

func (s *afterSocketCommit) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) (bool, error) {
	s.carried++
	if s.rollback && s.revoke != nil {
		return s.complete(false, s.aborted)
	}
	return s.complete(s.Store.PutClaimAndDelivery(ctx, c, d))
}

func (s *afterSocketCommit) ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error) {
	s.reads++
	if !AwaitingClaimCommit(ctx) || s.withholdRead {
		return Claim{}, false, errors.New("outcome not yet readable")
	}
	return s.Store.ReadClaim(ctx, token)
}

func recordTestEnrollment(t *testing.T, h *harness) *EnrollmentReceipt {
	t.Helper()
	var staged EnrollmentReceipt
	h.deps.EnrollmentReceipt = func(ctx context.Context, r EnrollmentReceipt, undo func(context.Context, string) error) error {
		if undo == nil {
			staged = r
		}
		return h.store.recordEnrollment(ctx, r, undo)
	}
	h.m.deps.EnrollmentReceipt = h.deps.EnrollmentReceipt
	return &staged
}

type observedEnrollment struct {
	*fakeEnroller
	observe                 func(context.Context)
	existing, lost, refused bool
}

func (e observedEnrollment) Enroll(ctx context.Context, p PodEnrollment) (EnrollmentResult, error) {
	e.observe(ctx)
	if e.refused {
		return EnrollmentResult{Refused: true}, errors.New("login expired before transport")
	}
	result, err := e.fakeEnroller.Enroll(ctx, p)
	if e.lost {
		return EnrollmentResult{}, context.DeadlineExceeded
	}
	result.Created = !e.existing
	return result, err
}

func forEnrollmentSessions(t *testing.T, check func(*testing.T, bool)) {
	t.Helper()
	t.Run("incumbent", func(t *testing.T) { check(t, false) })
	t.Run("launcher", func(t *testing.T) { check(t, true) })
}

func enrollmentPermit(h *harness, gen uint64, life context.Context, launcher bool) *runtime.HelloPermit {
	if !launcher {
		return nil
	}
	return &runtime.HelloPermit{Claim: h.token, Generation: gen, Revoked: life,
		Admit: func(f func() bool) bool { return life.Err() == nil && f() }}
}

func readyEnrollmentMachine(t *testing.T) (*harness, *Machine, uint64) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateReady)
	m := h.m
	gen := h.generation()
	h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
		Incarnation: runtime.SandboxIncarnation("pod", gen),
		Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: gen}}
	if _, err := h.store.PutClaim(h.ctx, m.stored()); err != nil {
		t.Fatal(err)
	}
	return h, m, gen
}

func checkEnrollmentAdmission(t *testing.T, launcher bool) {
	h, m, gen := readyEnrollmentMachine(t)
	broker := &fakeEnroller{now: h.clock.Now}
	m.deps.Secrets = broker
	staged := recordTestEnrollment(t, h)
	hello := StreamHello{Claim: h.token, Generation: gen, AgentSecrets: testIdentity}
	deny := func() {
		t.Helper()
		if m.acceptHello(hello) || m.identity != nil {
			t.Fatal("an ineligible hello installed an identity")
		}
		if err := m.ensureEnrolled(h.ctx); err != nil || staged.Attempt != "" || len(broker.enrolled()) != 0 {
			t.Fatal("an ineligible hello reached enrollment", err)
		}
	}
	m.claim.BoundHarness = &runtime.HarnessHandoff{}
	deny()
	hello.Permit = enrollmentPermit(h, gen, t.Context(), true)
	hello.Permit.Incumbent = true
	deny()
	m.claim.BoundHarness = nil
	hello.Permit.PinOwner(m.claim.OwnerRevision)
	m.claim.OwnerRevision = "successor"
	deny()
	m.claim.OwnerRevision = ""
	m.claim.Handoff = &runtime.HarnessHandoff{}
	hello.Permit = enrollmentPermit(h, gen, t.Context(), launcher)
	deny()
	m.claim.Handoff = nil
	if launcher {
		hello.Permit = enrollmentPermit(h, gen+1, t.Context(), true)
		deny()
		life, revoke := context.WithCancel(t.Context())
		hello.Permit = enrollmentPermit(h, gen, life, true)
		revoke()
		deny()
	}
}

func checkSuccessfulEnrollment(t *testing.T, launcher bool) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("reuse=%t", existing), func(t *testing.T) {
			h, m, gen := readyEnrollmentMachine(t)
			broker := &fakeEnroller{now: h.clock.Now}
			staged := recordTestEnrollment(t, h)
			calls := 0
			observed := observedEnrollment{fakeEnroller: broker, existing: existing, refused: true, observe: func(ctx context.Context) {
				calls++
				row := h.store.load(h.token)
				if _, ok := ctx.Deadline(); !ok || row.PendingEnrollment == nil || *row.PendingEnrollment != *staged || staged.BrokerID != "" {
					t.Fatal("the broker was reached without the exact stored intent")
				}
			}}
			m.deps.Secrets = observed
			h.conns.Register(h.token, h.conn)
			hello := StreamHello{Claim: h.token, Generation: gen, Permit: enrollmentPermit(h, gen, t.Context(), launcher), AgentSecrets: testIdentity}
			if !m.acceptHello(hello) {
				t.Fatal("the authenticated hello was rejected")
			}
			if err := m.ensureEnrolled(h.ctx); err != nil || calls != 1 || len(broker.enrolled()) != 0 ||
				h.store.load(h.token).PendingEnrollment != nil || !staged.Refused {
				t.Fatal("a pretransport refusal did not release its intent", err)
			}
			firstAttempt := staged.Attempt
			observed.refused = false
			m.deps.Secrets, h.deps.Secrets = observed, observed
			if err := m.ensureEnrolled(h.ctx); err != nil {
				t.Fatal(err)
			}
			attached := h.store.load(h.token)
			if staged.Attempt == firstAttempt || staged.Created == existing || attached.PendingEnrollment != nil ||
				attached.Enrollment == nil || attached.Enrollment.ID != brokerID(t, *staged, attached) || len(h.conn.Enrollments()) != 1 {
				t.Fatal("the new attempt did not commit the exact result")
			}
			h.restart()
			h.conns.Register(h.token, h.conn)
			hello.Permit = enrollmentPermit(h, gen, t.Context(), launcher)
			h.must(hello)
			if ids := h.conn.Enrollments(); len(ids) != 2 || ids[0] != ids[1] || ids[0] != attached.Enrollment.ID ||
				calls != 2 || len(broker.enrolled()) != 1 || broker.revokeCalls() != 0 {
				t.Fatal("reconnect repeated a creation or lost the committed identity")
			}
		})
	}
}

func checkBufferedEnrollmentResult(t *testing.T, launcher bool) {
	for _, cut := range []string{"attached", "recorded", "other-reuse", "other-active", "same-nonce", "other-intent", "session switched"} {
		t.Run(cut, func(t *testing.T) {
			h, m, gen := readyEnrollmentMachine(t)
			life, revoke := context.WithCancel(t.Context())
			defer revoke()
			store := &afterSocketCommit{Store: m.deps.Store, withholdRead: true}
			broker := &fakeEnroller{now: h.clock.Now}
			recordTestEnrollment(t, h)
			m.deps.Store, m.deps.Secrets = store, broker
			save := m.deps.EnrollmentReceipt
			writes := 0
			m.deps.EnrollmentReceipt = func(ctx context.Context, r EnrollmentReceipt, undo func(context.Context, string) error) error {
				if undo == nil && r.BrokerID != "" {
					writes++
					if cut == "recorded" && writes == 1 {
						if err := save(ctx, r, nil); err != nil {
							t.Fatal(err)
						}
					}
					return context.DeadlineExceeded
				}
				return save(ctx, r, undo)
			}
			p := enrollmentPermit(h, gen, life, launcher)
			if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
				t.Fatal("current identity refused")
			}
			if err := m.ensureEnrolled(h.ctx); !errors.Is(err, runtime.ErrHarnessUnconfirmed) ||
				m.retryEnrollmentResult == nil || writes != 2 || len(broker.enrolled()) != 1 {
				t.Fatal("failed to hold the exact result for a bounded retry", err)
			}
			known := *m.retryEnrollmentResult
			row := h.store.load(h.token)
			id := brokerID(t, known, row)
			if cut == "session switched" {
				other := row
				other.Session += "-next"
				if _, err := h.store.PutClaim(h.ctx, StoredClaim(other)); err != nil {
					t.Fatal(err)
				}
				m.deps.EnrollmentReceipt = save
				store.withholdRead = false
				h.advance(m.deps.Timeouts.Probe)
				got := h.store.load(h.token)
				ids := broker.revocations()
				if m.retryEnrollmentResult != nil || m.rereadOwed != "" || got.Session != other.Session || got.PendingEnrollment != nil ||
					len(broker.enrolled()) != 1 || len(ids) != 1 || ids[0] != id || writes != 2 {
					t.Fatal("the new owner did not settle the exact buffered answer")
				}
				h.deps.Secrets = broker
				h.restart()
				if h.claim().Session != other.Session || h.claim().PendingEnrollment != nil || len(broker.enrolled()) != 1 || broker.revokeCalls() != 1 {
					t.Fatal("restart replayed the settled attempt or changed owners")
				}
				return
			}
			switch cut {
			case "attached":
				row.PendingEnrollment = nil
				row.Enrollment = &Enrollment{ID: id, Incarnation: known.Incarnation}
			case "recorded":
				if row.PendingEnrollment == nil || *row.PendingEnrollment != known {
					t.Fatal("the first result write did not commit")
				}
			default:
				other := NewEnrollmentAttempt(row)
				if cut == "same-nonce" {
					other.Attempt = known.Attempt
					m.retryEnrollmentResult.Slot += "-stale"
				}
				if cut != "other-intent" && cut != "same-nonce" {
					other = other.WithResult(EnrollmentResult{ID: "current", Created: cut == "other-active"})
				}
				if cut == "other-active" {
					row.Enrollment = &Enrollment{ID: "current", Incarnation: other.Incarnation}
				}
				row.PendingEnrollment = &other
			}
			if _, err := h.store.PutClaim(h.ctx, StoredClaim(row)); err != nil {
				t.Fatal(err)
			}
			store.withholdRead = false
			reads := store.reads
			h.advance(m.deps.Timeouts.Probe)
			got := h.store.load(h.token)
			if m.retryEnrollmentResult != nil || writes != 2 || len(broker.enrolled()) != 1 ||
				store.reads <= reads || store.reads > reads+2 || len(h.conn.Enrollments()) != 0 {
				t.Fatal("replayed a buffered result against the wrong durable state")
			}
			if cut == "other-intent" || cut == "same-nonce" {
				if m.rereadOwed != socketClaimWrite || got.PendingEnrollment == nil || *got.PendingEnrollment != *row.PendingEnrollment {
					t.Fatal("an unknown attempt lost its durable hold")
				}
			} else if m.rereadOwed != "" || got.PendingEnrollment != nil {
				t.Fatal("the stored answer did not settle in one probe")
			}
			if row.Enrollment != nil && (got.Enrollment == nil || *got.Enrollment != *row.Enrollment ||
				m.Published().Enrollment == nil || *m.Published().Enrollment != *row.Enrollment) {
				t.Fatal("reconciliation lost the committed enrollment")
			}
			if cut == "recorded" {
				if ids := broker.revocations(); len(ids) != 1 || ids[0] != id || broker.revokeCalls() != 1 {
					t.Fatal("only the recorded, unattached creation can be compensated")
				}
			} else if broker.revokeCalls() != 0 {
				t.Fatal("an unrelated or attached identity was revoked")
			}
		})
	}
}

func TestBrokerOutcomeMustProveCreationAcrossRestart(t *testing.T) {
	forEnrollmentSessions(t, checkBrokerOutcomeAcrossRestart)
}

func checkBrokerOutcomeAcrossRestart(t *testing.T, launcher bool) {
	t.Run("admission", func(t *testing.T) { checkEnrollmentAdmission(t, launcher) })
	t.Run("success", func(t *testing.T) { checkSuccessfulEnrollment(t, launcher) })
	t.Run("buffered-result", func(t *testing.T) { checkBufferedEnrollmentResult(t, launcher) })
	for _, cut := range []string{"existing", "lost-reply", "no-login", "write-created", "write-existing", "probe-created", "probe-existing", "intent-reply", "before-receipt", "missing-journal"} {
		t.Run(cut, func(t *testing.T) {
			h, m, gen := readyEnrollmentMachine(t)
			life, revoke := context.WithCancel(t.Context())
			defer revoke()
			store := &afterSocketCommit{Store: m.deps.Store, revoke: revoke, uncertain: true, withholdRead: true, rollback: true}
			broker := &fakeEnroller{now: h.clock.Now}
			if cut != "missing-journal" {
				recordTestEnrollment(t, h)
			}
			wantEnrollments := 1
			if cut == "intent-reply" {
				wantEnrollments = 0
				save := m.deps.EnrollmentReceipt
				writes := 0
				m.deps.EnrollmentReceipt = func(ctx context.Context, r EnrollmentReceipt, undo func(context.Context, string) error) error {
					if _, ok := ctx.Deadline(); !ok || undo != nil {
						t.Fatal("attempt write was unbounded or attempted compensation")
					}
					writes++
					if writes == 1 {
						if err := save(ctx, r, nil); err != nil {
							return err
						}
					} else if writes != 2 || !r.Refused {
						t.Fatal("unbounded intent retry")
					}
					return context.DeadlineExceeded
				}
			}
			if cut == "before-receipt" {
				save := m.deps.EnrollmentReceipt
				m.deps.EnrollmentReceipt = func(ctx context.Context, r EnrollmentReceipt, undo func(context.Context, string) error) error {
					if r.BrokerID != "" {
						return errors.New("result write unavailable")
					}
					return save(ctx, r, undo)
				}
			}
			transient := cut == "write-created" || cut == "write-existing"
			probe := cut == "probe-created" || cut == "probe-existing"
			existing := cut == "existing" || cut == "write-existing" || cut == "probe-existing" || cut == "no-login"
			var firstResult EnrollmentReceipt
			resultWrites := 0
			if transient || probe {
				save := m.deps.EnrollmentReceipt
				m.deps.EnrollmentReceipt = func(ctx context.Context, r EnrollmentReceipt, undo func(context.Context, string) error) error {
					if undo == nil && r.BrokerID != "" {
						if _, ok := ctx.Deadline(); !ok {
							t.Fatal("unbounded result write")
						}
						resultWrites++
						if resultWrites == 1 {
							firstResult = r
						} else if firstResult != r {
							t.Fatal("retried a different broker result")
						}
						if resultWrites == 1 || probe && resultWrites == 2 {
							return context.DeadlineExceeded
						}
					}
					return save(ctx, r, undo)
				}
			}
			observed := observedEnrollment{fakeEnroller: broker, existing: existing, refused: cut == "no-login", lost: cut == "lost-reply", observe: func(ctx context.Context) {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("broker request has no deadline")
				}
				r := h.store.load(h.token).PendingEnrollment
				if r == nil || r.Attempt == "" || r.BrokerID != "" || r.Created {
					t.Fatal("broker request preceded the durable attempt")
				}
			}}
			h.deps.Store, h.deps.Secrets = store, observed
			m.deps.Store, m.deps.Secrets = store, observed
			p := enrollmentPermit(h, gen, life, launcher)
			if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
				t.Fatal("current identity refused")
			}
			if cut == "no-login" {
				if err := m.ensureEnrolled(h.ctx); err != nil || h.store.load(h.token).PendingEnrollment != nil ||
					len(broker.enrolled()) != 0 || broker.revokeCalls() != 0 || m.rereadOwed != "" {
					t.Fatal("pre-transport refusal stranded the durable attempt")
				}
				observed.refused = false
				m.deps.Secrets = observed
				h.deps.Secrets = observed
			}
			if err := m.ensureEnrolled(h.ctx); !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
				t.Fatal("unguarded or unanswered enrollment was accepted")
			}
			if cut == "missing-journal" {
				if len(broker.enrolled()) != 0 {
					t.Fatal("broker was called without a durable attempt")
				}
				return
			}
			if observed.lost {
				// The broker accepted one creation. Reposting a hello and an
				// alive observation cannot turn the missing reply into a retry.
				h.must(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity})
				h.observe(runtime.Alive)
				if m.rereadOwed != socketClaimWrite || len(broker.enrolled()) != 1 || broker.revokeCalls() != 0 {
					t.Fatal("an ambiguous creation was repeated before restart")
				}
			}
			store.withholdRead = false
			if transient || probe {
				if resultWrites != 2 || firstResult.Created == existing || firstResult.Attempt == "" || firstResult.BrokerID == "" {
					t.Fatal("known result was not retried exactly once before readback")
				}
				if probe {
					h.advance(h.m.deps.Timeouts.Probe)
					if resultWrites != 3 || m.retryEnrollmentResult != nil || m.rereadOwed != "" {
						t.Fatal("bounded probe did not settle the known result")
					}
				}
			}
			h.restart()
			row := h.store.load(h.token)
			wantRevokes := 0
			if (transient || probe) && !existing {
				wantRevokes = 1
			}
			if broker.revokeCalls() != wantRevokes || len(broker.enrolled()) != wantEnrollments || row.Enrollment != nil || len(h.conn.Enrollments()) != 0 {
				t.Fatal("restart revoked or delivered an unproved enrollment")
			}
			if existing || transient || probe {
				if row.PendingEnrollment != nil || h.m.rereadOwed != "" {
					t.Fatal("an existing ID was treated as an orphan")
				}
			} else if row.PendingEnrollment == nil || row.PendingEnrollment.BrokerID != "" || h.m.rereadOwed == "" {
				t.Fatal("ambiguous creation was forgotten on restart")
			} else {
				pending := *row.PendingEnrollment
				for range 2 {
					fresh := enrollmentPermit(h, gen, t.Context(), launcher)
					h.must(StreamHello{Claim: h.token, Generation: gen, Permit: fresh, AgentSecrets: testIdentity})
					h.observe(runtime.Alive)
					reads := store.reads
					h.advance(h.m.deps.Timeouts.Probe)
					if store.reads != reads+1 || h.m.rereadOwed != socketClaimWrite || h.m.ensureEnrolled(h.ctx) == nil {
						t.Fatal("unanswered attempt escaped the bounded reread path")
					}
					row = h.store.load(h.token)
					if row.PendingEnrollment == nil || *row.PendingEnrollment != pending || row.Enrollment != nil ||
						len(broker.enrolled()) != wantEnrollments || broker.revokeCalls() != 0 || len(h.conn.Enrollments()) != 0 {
						t.Fatal("an unresolved attempt changed or caused another external effect")
					}
				}
			}
		})
	}
}

func TestRestartSettlesOnlyUncommittedEnrollment(t *testing.T) {
	forEnrollmentSessions(t, checkRestartEnrollment)
}

func checkRestartEnrollment(t *testing.T, launcher bool) {
	for _, abort := range []bool{false, true} {
		t.Run(fmt.Sprintf("abort-%t", abort), func(t *testing.T) {
			h, m, gen := readyEnrollmentMachine(t)
			life, revoke := context.WithCancel(t.Context())
			defer revoke()
			store := &afterSocketCommit{Store: m.deps.Store, revoke: revoke, uncertain: true, withholdRead: true, rollback: abort}
			broker := &fakeEnroller{now: h.clock.Now}
			h.deps.Store, h.deps.Secrets = store, broker
			staged := recordTestEnrollment(t, h)
			m.deps.Store, m.deps.Secrets = store, broker
			p := enrollmentPermit(h, gen, life, launcher)
			if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
				t.Fatal("current identity refused")
			}
			if err := m.ensureEnrolled(h.ctx); !errors.Is(err, pg.ErrCommitOutcomeUnknown) || staged.BrokerID == "" {
				t.Fatal("the write did not cross the staged receipt boundary")
			}
			before := h.store.load(h.token)
			if (before.PendingEnrollment != nil) != abort || (before.Enrollment == nil) != abort || broker.revokeCalls() != 0 {
				t.Fatal("receipt did not agree with the underlying commit")
			}
			store.withholdRead = false
			if abort {
				broker.revokeFails = 1
			}
			h.restart()
			if h.m == m || h.m.identity != nil || h.m.enrollmentSent {
				t.Fatal("restart restored socket authority from metadata")
			}
			if abort {
				if h.store.load(h.token).PendingEnrollment == nil || h.m.rereadOwed == "" {
					t.Fatal("a failed revocation lost its retry")
				}
				h.advance(h.m.deps.Timeouts.Probe)
				ids := broker.revocations()
				if len(ids) != 1 || ids[0] != brokerID(t, *staged, before) || h.store.load(h.token).PendingEnrollment != nil || h.claim().Enrollment != nil {
					t.Fatal("restart did not settle the exact failed enrollment")
				}
			} else if broker.revokeCalls() != 0 || h.claim().Enrollment == nil || h.claim().Enrollment.ID != before.Enrollment.ID {
				t.Fatal("restart revoked or dropped a committed enrollment")
			}
			h.conns.Register(h.token, h.conn)
			fresh := enrollmentPermit(h, gen, t.Context(), launcher)
			h.must(StreamHello{Claim: h.token, Generation: gen, Permit: fresh, AgentSecrets: testIdentity, TurnEnds: true})
			want := 1
			if abort {
				want++
			}
			if len(broker.enrolled()) != want || len(h.conn.Enrollments()) != 1 || h.claim().Enrollment == nil ||
				h.conn.Enrollments()[0] != h.claim().Enrollment.ID {
				t.Fatal("ordinary binding did not use the current enrollment")
			}
		})
	}
}

func brokerID(t *testing.T, receipt EnrollmentReceipt, c Claim) string {
	t.Helper()
	id, _, err := receipt.ForClaim(c)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestHeldTokenRequiresFinalCommittedOwner(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, changed := range []bool{false, true} {
			h, m, gen := readyEnrollmentMachine(t)
			m.deps.Secrets = &fakeEnroller{now: h.clock.Now}
			if bound {
				m.claim.BoundHarness = &runtime.HarnessHandoff{Target: *m.claim.Locator}
			}
			m.owner = ownerOf(m.claim)
			m.publish()
			if _, err := h.store.PutClaim(h.ctx, m.stored()); err != nil {
				t.Fatal(err)
			}
			p := enrollmentPermit(h, gen, t.Context(), true)
			p.Incumbent = !bound
			m.deps.SocketPermit = func(claim.Token) *runtime.HelloPermit { return p }
			if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
				t.Fatal("hello refused")
			}
			var complete func()
			writing := m.ownerWrite(h.ctx)
			checked := false
			m.deps.WithSocketClaim = func(ctx context.Context, token claim.Token, apply func(Claim) error) error {
				checked = true
				row := h.store.load(token)
				if changed {
					next := row
					next.Session += "-next"
					var err error
					complete, err = PrepareClaimOwner(writing, &next, row)
					if err != nil || complete == nil {
						t.Fatal("owner transition", err)
					}
					if _, err := h.store.PutClaim(ctx, next); err != nil {
						t.Fatal(err)
					}
					// The write committed but its cell has not yet been consumed.
					row = h.store.load(token)
				}
				return apply(row)
			}
			held := podToken(h.clock.Now().Add(time.Hour))
			value, err := m.podToken(held)(h.ctx)
			if !checked || changed && (!errors.Is(err, runtime.ErrTokenRefused) || value != "") || !changed && (err != nil || value != held) {
				t.Fatal("held token escaped its owner", bound, changed, err)
			}
			if changed {
				complete()
				m.claim.Session = h.store.load(h.token).Session
				m.checkOwnerWrite(writing, nil)
				if m.identity != nil || m.owner != ownerOf(h.store.load(h.token)) {
					t.Fatal("deferred cell failed to advance the current owner")
				}
			}
		}
	}
}

func TestRegistrarAttemptLosesSelectedOwner(t *testing.T) {
	for _, cut := range []string{"cancel", "replace", "live", "file after copy"} {
		h, m, gen := readyEnrollmentMachine(t)
		m.deps.Secrets = &fakeEnroller{now: h.clock.Now}
		p := enrollmentPermit(h, gen, t.Context(), true)
		m.deps.SocketPermit = func(claim.Token) *runtime.HelloPermit { return p }
		if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
			t.Fatal("missing permit")
		}
		m.owner = ownerOf(m.claim)
		m.publish()
		row := m.Published()
		m.deps.WithSocketClaim = func(_ context.Context, _ claim.Token, use func(Claim) error) error { return use(row) }
		ctx, cancel := context.WithCancel(h.ctx)
		defer cancel()
		held := podToken(h.clock.Now().Add(time.Hour))
		size, release, err := m.registrationAttempt(p, m.podToken(held))(ctx)
		if err != nil || size == 0 || release == nil {
			t.Fatal("selection failed", err)
		}
		if cut == "file after copy" {
			if err := release(ctx, func(value string) error {
				if value != held {
					t.Fatal("wrong selected token")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			next := row
			next.SessionFile += "-changed"
			if _, err := PrepareClaimOwner(WithClaimTransition(ctx, row), &next, row); err != nil || !DirectOwnerSuccessor(row, next) {
				t.Fatal("file movement refused", err)
			}
			changes := 0
			m.registration = &podRegistration{permit: p, session: row.Session, stop: func() {}, ownerChanged: func() {
				if !p.Owns(next.OwnerRevision) || m.Published().OwnerRevision != next.OwnerRevision {
					t.Fatal("keeper notified before publication")
				}
				changes++
			}}
			prior := ownerOf(row)
			row, m.claim, m.owner = next, next, ownerOf(next)
			m.moveSocketOwner(prior, m.owner)
			if changes != 1 {
				t.Fatal("file refresh missed keeper")
			}
		}
		switch cut {
		case "cancel":
			cancel()
		case "replace":
			row.OwnerRevision += "-replacement"
		}
		used := false
		err = release(ctx, func(value string) error {
			used = value == held
			return nil
		})
		if used != (cut == "live") || (err == nil) != used {
			t.Fatal("wrong attempt authorization", cut, err)
		}
	}
}

func TestUncertainTokenPublicationReturnsNoValue(t *testing.T) {
	h, m, gen := readyEnrollmentMachine(t)
	p := enrollmentPermit(h, gen, t.Context(), true)
	p.PinOwner(m.claim.OwnerRevision)
	m.deps.SocketPermit = func(claim.Token) *runtime.HelloPermit { return p }
	entered := false
	m.deps.WithSocketClaim = func(_ context.Context, _ claim.Token, apply func(Claim) error) error {
		if err := apply(m.claim); err != nil {
			return err
		}
		entered = true
		return pg.ErrCommitOutcomeUnknown
	}
	value, err := m.publishToken(h.ctx, m.claim, p, "held")
	if !entered || value != "" || !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatal("an unconfirmed transaction returned a token", err)
	}
}

func TestOwnerMoveKeepsOnlyTheSameSession(t *testing.T) {
	h, m, gen := readyEnrollmentMachine(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deps.Secrets = &fakeEnroller{now: h.clock.Now}
	session := m.claim.Session
	m.claim.Session, m.claim.SessionFile = "", ""
	m.owner = ownerOf(m.claim)
	life, stop := context.WithCancel(t.Context())
	defer stop()
	p := enrollmentPermit(h, gen, life, true)
	p.Incumbent, p.Disconnect = true, stop
	m.deps.SocketPermit = func(claim.Token) *runtime.HelloPermit { return p }
	if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
		t.Fatal("initial launch refused")
	}
	move := func(id, file string) {
		t.Helper()
		prior := m.claim
		ctx := m.ownerWrite(h.ctx)
		m.claim.Session, m.claim.SessionFile = id, file
		row := m.stored()
		commit, err := PrepareClaimOwner(ctx, &row, prior)
		if err != nil || commit == nil {
			t.Fatal("missing owner transition", err)
		}
		commit()
		m.checkOwnerWrite(ctx, nil)
		if prior.OwnerRevision == m.claim.OwnerRevision || !SameClaimOwner(row, m.claim) {
			t.Fatal("owner did not advance")
		}
	}
	move(session, "first")
	move(session, "second")
	if !p.Owns(m.claim.OwnerRevision) || !p.Current() || m.identity == nil || m.identity.permit != p {
		t.Fatal("session file refresh lost the current socket")
	}
	move(session+"-other", "second")
	move(session, "second")
	if p.Current() || m.identity != nil || p.Owns(m.claim.OwnerRevision) {
		t.Fatal("return to the same session revived the original socket")
	}
}

func TestOwnerCompletionCannotOutliveItsWrite(t *testing.T) {
	h, m, gen := readyEnrollmentMachine(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.claim
	m.owner = ownerOf(a)
	m.deps.Secrets = &fakeEnroller{now: h.clock.Now}
	p := enrollmentPermit(h, gen, t.Context(), true)
	if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
		t.Fatal("original hello was refused")
	}
	ctx := m.ownerWrite(h.ctx)
	b := a
	b.Session += "-next"
	late, err := PrepareClaimOwner(ctx, &b, a)
	if err != nil || late == nil {
		t.Fatal("missing first completion", err)
	}
	m.checkOwnerWrite(ctx, pg.ErrCommitOutcomeUnknown)
	if _, err := h.store.PutClaim(h.ctx, StoredClaim(b)); err != nil {
		t.Fatal(err)
	}
	m.settleRefusal(h.ctx)
	if m.claim.OwnerRevision != b.OwnerRevision || m.identity != nil {
		t.Fatal("uncertain save did not adopt the locked successor")
	}
	next := m.ownerWrite(h.ctx)
	c := m.claim
	c.Session += "-last"
	commit, err := PrepareClaimOwner(next, &c, b)
	if err != nil || commit == nil {
		t.Fatal(err)
	}
	m.claim.Session = c.Session
	commit()
	m.checkOwnerWrite(next, nil)
	winner := enrollmentPermit(h, gen, t.Context(), true)
	if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: winner, AgentSecrets: testIdentity}) {
		t.Fatal("current hello was refused")
	}
	finished := make(chan struct{})
	go func() {
		late()
		close(finished)
	}()
	<-finished
	if m.owner != ownerOf(c) || m.claim.OwnerRevision != c.OwnerRevision || m.identity == nil || m.identity.permit != winner || m.claim.acceptsHelloPermit(p) {
		t.Fatal("the delayed completion published an earlier owner")
	}
}

func TestSocketDeliveryRequiresItsCurrentPermit(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprintf("bound=%t", bound), func(t *testing.T) {
			h, m, gen := readyEnrollmentMachine(t)
			if bound {
				m.claim.BoundHarness = &runtime.HarnessHandoff{Target: *m.claim.Locator}
			}
			m.claim.Enrollment = &Enrollment{ID: t.Name(), Incarnation: m.claim.Locator.Incarnation}
			m.deps.Secrets = &fakeEnroller{now: h.clock.Now}
			h.conns.Register(h.token, h.conn)
			old := enrollmentPermit(h, gen, t.Context(), true)
			old.Incumbent = !bound
			old.PinOwner(m.claim.OwnerRevision)
			current := old
			m.deps.SocketPermit = func(claim.Token) *runtime.HelloPermit { return current }
			if _, err := h.store.PutClaim(h.ctx, m.stored()); err != nil {
				t.Fatal(err)
			}
			if err := m.ensureEnrolled(h.ctx); err != nil || len(h.conn.Enrollments()) != 0 {
				t.Fatal("a missing identity authorized delivery", err)
			}
			if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: old}) {
				t.Fatal("legacy client refused")
			}
			if err := m.ensureEnrolled(h.ctx); err != nil || len(h.conn.Enrollments()) != 0 {
				t.Fatal("legacy client received a secret frame", err)
			}
			if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: old, AgentSecrets: testIdentity}) {
				t.Fatal("initial hello refused")
			}
			m.publish()
			refresh := m.podToken(podToken(h.clock.Now().Add(time.Hour)))
			current = enrollmentPermit(h, gen, t.Context(), true)
			current.Incumbent = !bound
			current.PinOwner(m.claim.OwnerRevision)
			if _, err := refresh(h.ctx); !errors.Is(err, runtime.ErrTokenRefused) {
				t.Fatal("a stale registration retained access to the pod token", err)
			}
			if err := m.ensureEnrolled(h.ctx); err != nil || len(h.conn.Enrollments()) != 0 {
				t.Fatal("a different socket received the old identity", err)
			}
			if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: current, AgentSecrets: testIdentity}) {
				t.Fatal("current redial refused")
			}
			if err := m.ensureEnrolled(h.ctx); err != nil || len(h.conn.Enrollments()) != 1 {
				t.Fatal("current socket did not receive the committed enrollment", err)
			}
		})
	}
}

func TestCleanupReadbackWaitsForCompetingAttempt(t *testing.T) {
	h, m, _ := readyEnrollmentMachine(t)
	m.deps.Secrets = &fakeEnroller{now: h.clock.Now}
	recordTestEnrollment(t, h)
	original := NewEnrollmentAttempt(m.claim).WithResult(EnrollmentResult{ID: t.Name()})
	next := NewEnrollmentAttempt(m.claim)
	if err := h.store.recordEnrollment(h.ctx, original.WithResult(EnrollmentResult{}), nil); err != nil {
		t.Fatal(err)
	}
	if err := h.store.recordEnrollment(h.ctx, original, nil); err != nil {
		t.Fatal(err)
	}
	save := m.deps.EnrollmentReceipt
	m.deps.EnrollmentReceipt = func(ctx context.Context, r EnrollmentReceipt, undo func(context.Context, string) error) error {
		if err := save(ctx, r, undo); err != nil {
			return err
		}
		return save(ctx, next, nil)
	}
	_, found, err := m.readSocketOutcome(h.ctx)
	row := h.store.load(h.token)
	if err != nil || found || row.PendingEnrollment == nil || *row.PendingEnrollment != next {
		t.Fatal("a competing attempt escaped the readback barrier", err)
	}
}

func TestDefinitiveEnrollmentAbortRevokesExternalResult(t *testing.T) {
	forEnrollmentSessions(t, checkEnrollmentAbort)
}

func checkEnrollmentAbort(t *testing.T, launcher bool) {
	for _, carried := range []bool{false, true} {
		t.Run(fmt.Sprintf("carried-%t", carried), func(t *testing.T) {
			h := newHarness(t)
			readyWithAPhaseTask(t, h)
			m := h.m
			gen := h.generation()
			h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
				Incarnation: runtime.SandboxIncarnation("pod", gen),
				Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: gen}}
			if _, err := h.store.PutClaim(h.ctx, m.stored()); err != nil {
				t.Fatal(err)
			}
			m.unsaved, m.carryPending = carried, carried
			abort := errors.New("commit confirmed aborted")
			life, revoke := context.WithCancel(t.Context())
			defer revoke()
			store := &afterSocketCommit{Store: m.deps.Store, revoke: revoke, rollback: true, aborted: abort}
			secrets := &fakeEnroller{now: h.clock.Now}
			staged := recordTestEnrollment(t, h)
			m.deps.Store, m.deps.Secrets = store, nulIDEnroller{secrets}
			p := enrollmentPermit(h, gen, life, launcher)
			if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
				t.Fatal("current identity refused")
			}
			if err := m.ensureEnrolled(h.ctx); !errors.Is(err, abort) {
				t.Fatal("confirmed abort was hidden")
			}
			h.settle(m)
			row := h.store.load(h.token)
			ids := secrets.revocations()
			if row.PendingEnrollment != nil || len(ids) != 1 || ids[0] != brokerID(t, *staged, row) {
				t.Fatal("abort did not retire the exact broker result")
			}
			if len(secrets.enrolled()) != 1 || secrets.revokeCalls() != 1 || m.claim.Enrollment != nil ||
				h.store.load(h.token).Enrollment != nil || m.enrollmentSent || m.carryPending != carried || m.owedWrite != nil {
				t.Fatal("confirmed abort leaked an enrollment or settled an uncommitted delivery")
			}
		})
	}
}

func TestQueuedTurnEndRechecksOwnerAtConsumption(t *testing.T) {
	for _, cut := range []string{"legacy", "live", "displaced", "different-generation", "denied", "admitted"} {
		t.Run(cut, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateWorking)
			life, revoke := context.WithCancel(t.Context())
			defer revoke()
			e := StreamTurnEnd{Claim: h.token, Generation: h.generation()}
			if cut != "legacy" {
				e.Permit = &runtime.HelloPermit{Claim: h.token, Generation: h.generation(), Revoked: life,
					Admit: func(f func() bool) bool {
						if cut == "denied" {
							return false
						}
						accepted := f()
						if cut == "admitted" {
							revoke()
						}
						return accepted
					}}
			}
			if cut == "displaced" {
				revoke()
			} else if cut == "different-generation" {
				e.Permit.Generation++
			}
			h.must(e)
			if cut == "admitted" && life.Err() == nil {
				t.Fatal("turn did not cross admission")
			}
			if cut == "displaced" || cut == "different-generation" || cut == "denied" {
				h.wantState(StateWorking)
				h.must(StreamTurnEnd{Claim: h.token})
			}
			h.wantState(StateIdle)
		})
	}
}

func TestReconnectDuringSocketReadback(t *testing.T) {
	forEnrollmentSessions(t, checkSocketReconnect)
}

func checkSocketReconnect(t *testing.T, launcher bool) {
	for _, abort := range []bool{false, true} {
		for _, cut := range []string{"live", "superseded", "no-identity", "revoked", "closed", "changed-boot"} {
			t.Run(fmt.Sprintf("abort-%t/%s", abort, cut), func(t *testing.T) {
				h := newHarness(t)
				h.reach(StateReady)
				m := h.m
				m.deps.ProjectReleaseHolds = func() bool { return true }
				h.must(RequestDeliver{Claim: h.token, Task: endTaskText, Phase: phase.Implementing})
				h.wantPrompts(0)
				id := h.pending().ID
				gen := h.generation()
				h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
					Incarnation: runtime.SandboxIncarnation("pod", gen),
					Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: gen}}
				loc := m.claim.Locator
				m.claim.PodSessionRegistered = "previous"
				if _, err := h.store.PutClaim(h.ctx, m.stored()); err != nil {
					t.Fatal(err)
				}
				old, lose := context.WithCancel(t.Context())
				defer lose()
				store := &afterSocketCommit{Store: m.deps.Store, revoke: lose, uncertain: true, withholdRead: true, rollback: abort}
				secrets := &fakeEnroller{now: h.clock.Now}
				m.deps.Store, m.deps.Secrets = store, secrets
				recordTestEnrollment(t, h)
				hello := func(life context.Context) StreamHello {
					p := enrollmentPermit(h, gen, life, launcher)
					identity := *testIdentity
					return StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: &identity, TurnEnds: true}
				}
				if !m.acceptHello(hello(old)) {
					t.Fatal("initial hello refused")
				}
				if err := m.ensureEnrolled(h.ctx); !errors.Is(err, pg.ErrCommitOutcomeUnknown) || old.Err() == nil || store.reads != 1 {
					t.Fatal("lost commit did not leave a pending read")
				}
				m.deps.ProjectReleaseHolds = nil
				live, drop := context.WithCancel(t.Context())
				defer drop()
				rebound := hello(live)
				if cut == "no-identity" {
					rebound.AgentSecrets = nil
				}
				h.must(rebound)
				if cut == "superseded" {
					drop()
					rebound = hello(t.Context())
					h.must(rebound)
				}
				if rebound.AgentSecrets != nil {
					rebound.AgentSecrets.PodToken = ""
				}
				if m.enrollmentSent || len(secrets.enrolled()) != 1 || store.writes != 1 {
					t.Fatal("reconnected peer acted before readback")
				}
				h.wantPrompts(0)
				switch cut {
				case "revoked":
					drop()
					if !launcher {
						h.must(StreamClosed{Claim: h.token})
					}
				case "closed":
					h.must(StreamClosed{Claim: h.token})
				case "changed-boot":
					c := h.store.load(h.token)
					c.BootTokenHash = HashBootToken(t.Name())
					if _, err := h.store.PutClaim(h.ctx, c); err != nil {
						t.Fatal(err)
					}
				}
				store.withholdRead = false
				h.advance(m.deps.Timeouts.Probe)
				wantRevoke := 0
				if abort {
					wantRevoke = 1
				}
				wantReads := 2 + wantRevoke
				if m.rereadOwed != "" || m.rereadHello != nil || store.reads != wantReads || secrets.revokeCalls() != wantRevoke {
					t.Fatal("readback did not settle exactly once")
				}
				if cut == "no-identity" {
					h.wantPrompts(1)
					if h.pending().ID != id || m.identity == nil || m.identity.permit != rebound.Permit ||
						!m.identity.withoutSecrets || m.enrollmentSent || len(secrets.enrolled()) != 1 || len(h.conn.Enrollments()) != 0 {
						t.Fatal("an identity-free reconnect lost work or reused the previous peer's secrets")
					}
					if err := m.ensureEnrolled(h.ctx); err != nil || m.enrollmentSent || len(h.conn.Enrollments()) != 0 {
						t.Fatal("retry granted secrets without an identity")
					}
					return
				}
				if cut != "live" && cut != "superseded" {
					h.wantPrompts(0)
					if m.enrollmentSent || len(secrets.enrolled()) != 1 || m.identity != nil && m.identity.permit == rebound.Permit {
						t.Fatal("lost or superseded hello was reused")
					}
					return
				}
				want := 1
				if abort {
					want++
				}
				stored := h.store.load(h.token).Enrollment
				if m.identity == nil || m.identity.permit != rebound.Permit || !m.enrollmentSent || len(secrets.enrolled()) != want ||
					stored == nil || m.claim.Enrollment == nil || m.claim.Enrollment.Incarnation != loc.Incarnation || m.claim.Enrollment.ID != stored.ID {
					t.Fatal("one-shot hello did not recover the authorized socket")
				}
				h.wantPrompts(1)
				if h.pending().ID != id {
					t.Fatal("reconnect replaced the pending delivery")
				}
			})
		}
	}
}

func TestSocketLossAfterDurableRegistration(t *testing.T) {
	for _, path := range []string{"binding", "taken", "enrollment"} {
		for _, outcome := range []string{"committed", "unknown", "read-retry", "rollback"} {
			if outcome == "rollback" && path != "enrollment" {
				continue
			}
			for _, carried := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/carried-%t", path, outcome, carried), func(t *testing.T) {
					h := newHarness(t)
					id := readyWithAPhaseTask(t, h)
					m := h.m
					gen := h.generation()
					h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
						Incarnation: runtime.SandboxIncarnation("pod", gen),
						Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: gen}}
					loc := m.claim.Locator
					m.claim.PodSessionRegistered = "previous"
					m.unsaved, m.carryPending = carried, carried
					wantCarried := 0
					if carried {
						wantCarried = 1
					}
					life, revoke := context.WithCancel(t.Context())
					defer revoke()
					store := &afterSocketCommit{Store: m.deps.Store, revoke: revoke, uncertain: outcome != "committed", withholdRead: outcome == "read-retry" || outcome == "rollback", rollback: outcome == "rollback"}
					if _, err := h.store.PutClaim(h.ctx, m.stored()); err != nil {
						t.Fatal(err)
					}
					secrets := &fakeEnroller{now: h.clock.Now}
					m.deps.Store, m.deps.Secrets = store, secrets
					recordTestEnrollment(t, h)
					registrar := &cutRegistrar{late: path == "taken"}
					if path != "enrollment" {
						m.deps.Registrar = registrar
					}
					p := &runtime.HelloPermit{Claim: h.token, Generation: gen, Revoked: life,
						Admit: func(f func() bool) bool { return life.Err() == nil && f() }}
					if !m.acceptHello(StreamHello{Claim: h.token, Generation: gen, Permit: p, AgentSecrets: testIdentity}) {
						t.Fatal("current identity refused")
					}
					read := m.podToken(m.identity.PodToken)
					var err error
					if path == "enrollment" {
						err = m.ensureEnrolled(h.ctx)
					} else {
						err = m.ensureRegistered(h.ctx)
						if path == "taken" && err == nil {
							err = podSessionTaken(m, h.ctx, PodSessionTaken{Claim: h.token, Incarnation: loc.Incarnation, registration: m.registration})
						}
					}
					if !errors.Is(err, runtime.ErrHarnessUnconfirmed) || store.uncertain != errors.Is(err, pg.ErrCommitOutcomeUnknown) ||
						store.writes != 1 || store.carried != wantCarried || p.Current() || m.registration != nil || m.enrollmentSent {
						t.Fatal("commit and socket lifetime were conflated")
					}
					if _, err := read(h.ctx); !errors.Is(err, runtime.ErrTokenRefused) {
						t.Fatal("lost connection kept token access")
					}
					if store.withholdRead {
						if m.rereadOwed == "" || m.putClaim(h.ctx) == nil || m.persist(h.ctx) == nil || m.owedWrite != nil || secrets.revokeCalls() != 0 || store.writes != 1 {
							t.Fatal("stale upsert before durable readback")
						}
						store.withholdRead = false
						h.advance(m.deps.Timeouts.Probe)
						wantReads := 2
						if store.rollback {
							wantReads++
						}
						if store.reads != wantReads || m.rereadOwed != "" {
							t.Fatal("the guarded reread timer did not settle the write")
						}
						h.clock.setNow(m.writesWaitUntil)
					}
					if store.rollback {
						h.settle(m)
						if secrets.revokeCalls() != 1 || h.store.load(h.token).PendingEnrollment != nil || m.claim.Enrollment != nil || m.Published().Enrollment != nil {
							t.Fatal("uncommitted enrollment was not reconciled after rollback")
						}
						if err := m.persist(h.ctx); err != nil || store.writes != 2 || h.store.load(h.token).Enrollment != nil {
							t.Fatal("rolled back enrollment reappeared")
						}
						return
					}
					matches := func(c Claim) bool {
						if path == "enrollment" {
							return c.Enrollment != nil && c.Enrollment.Incarnation == loc.Incarnation && c.Enrollment.ID != ""
						}
						return c.PodSessionRegistered == loc.Incarnation
					}
					if !matches(m.claim) || !matches(m.Published()) || !matches(h.store.load(h.token)) || m.carryPending || m.unsaved ||
						m.rereadOwed != "" || (store.reads != 0) != store.uncertain || secrets.revokeCalls() != 0 ||
						(path == "enrollment") != (len(secrets.enrolled()) == 1) {
						t.Fatal("missing committed state or duplicate side effects")
					}
					if err := m.persist(h.ctx); err != nil || store.writes != 2 || store.carried != wantCarried || !matches(h.store.load(h.token)) || pendingID(h.store.load(h.token).Pending) != id {
						t.Fatal("ordinary upsert erased a committed record or repeated the delivery")
					}
				})
			}
		}
	}
}

func TestARefusedHarnessPreparationLeavesTheRegisteredGenerationUsable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	before := h.claim()
	bad := errors.New("the selected harness could not be fetched")
	rt := &harnessPreflightRuntime{Runtime: h.rt, refusal: bad}
	h.m.deps.Runtime = rt
	starts, resumes, stops := len(h.calls("Spawn")), len(h.calls("Resume")), len(h.calls("Stop"))
	if err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin); !errors.Is(err, bad) {
		t.Fatalf("relaunch with the unavailable executable returned %v", err)
	}
	if rt.before.Incarnation != before.Locator.Incarnation || rt.next != before.Generation+1 {
		t.Fatalf("preflight was given %+v and generation %d, want the replacement of %+v", rt.before, rt.next, before.Locator)
	}
	for _, after := range []Claim{h.claim(), h.store.load(h.token)} {
		if after.State != before.State || after.Generation != before.Generation || after.Locator == nil ||
			after.Locator.Incarnation != before.Locator.Incarnation || string(after.BootTokenHash) != string(before.BootTokenHash) ||
			string(after.CapabilityHash) != string(before.CapabilityHash) || after.Session != before.Session {
			t.Fatalf("the refused candidate changed the serving generation: before %+v, after %+v", before, after)
		}
	}
	h.wantCalls("Spawn", starts)
	h.wantCalls("Resume", resumes)
	h.wantCalls("Stop", stops)
	rt.refusal = nil
	if err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin); err != nil {
		t.Fatalf("relaunch after restoring the executable: %v", err)
	}
	h.wantCalls("Resume", resumes+1)
	h.wantCalls("Stop", stops)
	if after := h.claim(); after.Generation != before.Generation+1 || after.State != StateLaunching {
		t.Fatalf("recovered candidate did not start the next generation: %+v", after)
	}
}

func TestUnconfirmedReplacementWithoutPreflightSnapshotDoesNotStopOrRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	before := h.claim()
	stops, resumes, spawns := len(h.calls("Stop")), len(h.calls("Resume")), len(h.calls("Spawn"))
	h.rt.OnResume = func(context.Context) error { return runtime.ErrHarnessUnconfirmed }
	if err := h.m.launchNow(h.ctx, false, false, false, noEnd); !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
		t.Fatalf("unconfirmed launch returned %v", err)
	}
	h.wantCalls("Stop", stops)
	h.wantCalls("Resume", resumes+1)
	h.wantCalls("Spawn", spawns)
	h.wantState(StateFailed)
	after := h.claim()
	if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Locator != nil {
		t.Fatal("an unconfirmed replacement must not open a blank session or report a live process")
	}
}

func TestUnprovenRetirementKeepsTheRecordedGeneration(t *testing.T) {
	t.Parallel()
	for _, preserved := range []bool{true, false} {
		t.Run(fmt.Sprintf("preserved=%t", preserved), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			generation := h.generation()
			h.m.claim.Locator = &runtime.Locator{
				Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation("pod-uid", generation),
				Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "pod", PodUID: "pod-uid", Container: runtime.IssuePodContainer, Generation: generation},
			}
			before := h.claim()
			h.m.deps.Runtime = &harnessPreflightRuntime{Runtime: h.rt}
			bad := fmt.Errorf("candidate session proof failed: %w", runtime.ErrSessionFileMissing)
			h.rt.OnResume = func(context.Context) error {
				if preserved {
					return &runtime.HarnessStartPreserved{Previous: *before.Locator, Cause: bad}
				}
				return errors.Join(runtime.ErrHarnessUnconfirmed, bad)
			}
			stops := len(h.calls("Stop"))
			err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin)
			if err == nil {
				t.Fatalf("the candidate refusal returned %v", err)
			}
			if !preserved && !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
				t.Fatalf("lost contact must not claim the candidate or previous process is alive: %v", err)
			}
			for _, after := range []Claim{h.claim(), h.store.load(h.token)} {
				if after.Generation != before.Generation || after.State != before.State ||
					after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
					string(after.CapabilityHash) != string(before.CapabilityHash) ||
					string(after.BootTokenHash) != string(before.BootTokenHash) {
					t.Fatalf("the precommit refusal did not preserve the serving registration: before %+v, after %+v", before, after)
				}
			}
			h.wantCalls("Stop", stops)
		})
	}
}

func TestLateHarnessFailureResumesTheSameSessionWithANewBootToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"available", nil},
		{"transcript unavailable", runtime.ErrSessionFileMissing},
		{"credential refused", errors.New("credential refused")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkLateHarnessRecovery(t, tc.err)
		})
	}
}

func checkLateHarnessRecovery(t *testing.T, recoveryFault error) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateIdle)
	gen := h.generation()
	h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
		Incarnation: runtime.SandboxIncarnation("pod", gen),
		Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: gen}}
	if err := h.m.claim.Locator.Validate(); err != nil {
		t.Fatal(err)
	}
	before := h.claim()
	h.m.deps.Runtime = &harnessPreflightRuntime{Runtime: h.rt}
	failure := &runtime.HarnessStartRecovery{
		Cause: runtime.ErrSessionFileMissing, Claim: h.token, PodUID: "pod", LauncherID: "launcher",
		FailedGeneration: gen + 1, Receipt: shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: gen,
			Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}},
	}
	attempts := 0
	h.rt.OnResume = func(ctx context.Context) error {
		attempts++
		if attempts == 1 {
			return failure
		}
		if runtime.HarnessRecoveryFrom(ctx) != failure {
			t.Fatal("the retry lost the executable held by the previous launcher")
		}
		return recoveryFault
	}
	starts, resumes := len(h.calls("Spawn")), len(h.calls("Resume"))
	err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin)
	if !errors.Is(err, recoveryFault) {
		t.Fatal(err)
	}
	h.wantCalls("Spawn", starts)
	h.wantCalls("Resume", resumes+2)
	calls := h.calls("Resume")[resumes:]
	failed, recovered := calls[0].Spec, calls[1].Spec
	if failed.BootToken == recovered.BootToken || recovered.BootToken == "" || recovered.Generation != gen+2 ||
		failed.ResumeSessionFile != recovered.ResumeSessionFile || failed.ResumeSession != recovered.ResumeSession {
		t.Fatal("the recovery reused the failed credentials, changed generation order or abandoned the session")
	}
	for _, after := range []Claim{h.claim(), h.store.load(h.token)} {
		if recoveryFault != nil {
			if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Locator != nil ||
				after.State != StateFailed || len(after.BootTokenHash) != 0 || len(after.CapabilityHash) != 0 {
				t.Fatal("a refused recovery changed the session or left a launch credential active")
			}
			continue
		}
		if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Locator == nil ||
			after.Generation != recovered.Generation || string(after.BootTokenHash) != string(HashBootToken(recovered.BootToken)) {
			t.Fatal("the recorded generation does not resume the serving session with its new credentials")
		}
	}
}

func TestASelectedReplacementWithNoRuntimeStartKeepsTheServingClaim(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"read spec", "hold session"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
				Incarnation: runtime.SandboxIncarnation("pod", h.generation()),
				Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: h.generation()}}
			before := h.claim()
			h.m.deps.Runtime = &harnessPreflightRuntime{Runtime: h.rt}
			broken := errors.New("candidate dependency is unavailable")
			if fault == "read spec" {
				h.specs.err = broken
			} else {
				h.m.heldNames = nil
				h.store.fail("HoldSessions", broken)
			}
			starts, resumes, stops := len(h.calls("Spawn")), len(h.calls("Resume")), len(h.calls("Stop"))
			if err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin); !errors.Is(err, broken) {
				t.Fatalf("relaunch answered %v", err)
			}
			h.wantCalls("Spawn", starts)
			h.wantCalls("Resume", resumes)
			h.wantCalls("Stop", stops)
			for _, after := range []Claim{h.claim(), h.store.load(h.token)} {
				if after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
					after.Generation != before.Generation || after.State != before.State {
					t.Fatalf("serving claim changed after candidate dependency refusal: %+v", after)
				}
			}
		})
	}
}

func TestASelectedClaudeProfileChangeKeepsTheServingSessionUntilItCanEnd(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, runtime.BackendClaude, "old")
	r.reach(StateIdle)
	r.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: r.token,
		Incarnation: runtime.SandboxIncarnation("pod", r.generation()),
		Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: r.generation()}}
	before := r.claim()
	r.m.deps.Runtime = &harnessPreflightRuntime{Runtime: r.rt}
	r.profiles.set("new")
	starts, stops := len(r.calls("Spawn")), len(r.calls("Stop"))
	if err := r.m.launchNow(r.ctx, false, false, false, endStalePlugin); err == nil {
		t.Fatal("changed Claude profile replaced the serving session")
	}
	r.wantCalls("Spawn", starts)
	r.wantCalls("Stop", stops)
	for _, after := range []Claim{r.claim(), r.store.load(r.token)} {
		if after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
			after.Generation != before.Generation || after.State != before.State ||
			after.Session != before.Session || after.SessionFile != before.SessionFile {
			t.Fatalf("session changed before its previous claim naturally released: before %+v after %+v", before, after)
		}
	}
}

func TestEveryEndOfASessionKeepsOrRetiresThePhaseTaskByWhoEndsIt(t *testing.T) {
	t.Parallel()
	ofClaim := func(c Claim, end func(h *harness)) func(t *testing.T) (*harness, string) {
		return func(t *testing.T) (*harness, string) {
			h := newHarnessOf(t, c)
			held := readyWithAPhaseTask(t, h)
			end(h)
			return h, held
		}
	}
	askStop := func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }
	ownExit := func(h *harness) { h.exit() }
	closeTree := func(h *harness) { h.must(RequestTreeClose{Claim: h.token}) }
	daemonEnds := func(h *harness) { h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"}) }
	for _, row := range []struct {
		name string
		end  func(t *testing.T) (*harness, string)
		kept bool
	}{
		{name: "a worker's stop", end: ofClaim(queuedClaim(), askStop), kept: true},
		{name: "a worker's exit", end: ofClaim(queuedClaim(), ownExit), kept: true},
		{name: "the close of a worker's issue", end: ofClaim(queuedClaim(), func(h *harness) { h.must(RequestIssueClose{Claim: h.token}) }), kept: true},
		{name: "the close of a worker's tree", end: ofClaim(queuedClaim(), closeTree), kept: true},
		{name: "the spawn's retire of a claim it did not launch", end: func(t *testing.T) (*harness, string) {
			h := newHarnessOf(t, queuedClaim())
			h.must(RequestDeliver{Claim: h.token, Task: endTaskText, Phase: phase.Implementing})
			p := h.claim().Pending
			if p == nil {
				t.Fatal("control: the queued claim holds no task of its phase")
			}
			h.must(RequestSpawnRetire{Claim: h.token})
			return h, p.ID
		}, kept: true},
		{name: "the root's stop", end: ofClaim(rootClaim(), askStop)},
		{name: "the root's exit", end: ofClaim(rootClaim(), ownExit)},
		{name: "the close of the root's tree", end: ofClaim(rootClaim(), closeTree), kept: true},
		{name: "the operator's close of the root", end: ofClaim(rootClaim(), func(h *harness) { h.must(RequestOperatorClose{Claim: h.token}) }), kept: true},
		{name: "the daemon's end of a worker", end: ofClaim(queuedClaim(), daemonEnds)},
		{name: "the daemon's end of the root", end: ofClaim(rootClaim(), daemonEnds)},
		{name: "the daemon's end over a process a report found gone", end: func(t *testing.T) (*harness, string) {
			h := newHarnessOf(t, queuedClaim())
			held := readyWithAPhaseTask(t, h)
			h.must(StreamTurnStart{Claim: h.token})
			h.store.fail("PutDelivery", errBoom)
			gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
			if err := h.handle(gone); err == nil {
				t.Fatal("control: the death was judged whole, want the take-back the store would not write")
			}
			h.store.fail("PutDelivery", nil)
			if c := h.claim(); c.State != StateWorking || !c.ProcessGone {
				t.Fatalf("control: the claim is %s with ProcessGone %t, want working over a process reported gone", c.State, c.ProcessGone)
			}
			daemonEnds(h)
			return h, held
		}, kept: true},
		{name: "a relaunch the tree's lifecycle refuses", end: func(t *testing.T) (*harness, string) {
			store := &lifecycleStore{}
			h := lifecycleHarness(t, store, queuedClaim())
			held := readyWithAPhaseTask(t, h)
			for range testLimits().PromptFailures - 1 {
				h.advance(testRPC)
				h.observe(runtime.Alive)
			}
			h.m.deps.Runtime = &reservingSuspend{Runtime: h.rt, store: store}
			h.advance(testRPC)
			if lines := h.logs.lines("ending the claim's session for the tree's close"); len(lines) != 1 {
				t.Fatalf("control: the refused relaunch logged %v, want it to end the claim's session once", lines)
			}
			return h, held
		}},
		{name: "a start whose work the issue left", end: func(t *testing.T) (*harness, string) {
			holds := true
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			c := queuedClaim()
			c.Generation, c.Session, c.SessionFile = 1, session, sessionFile
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			storeDown := fmt.Errorf("resume %s: %w: dial tcp: connection refused", testToken, runtime.ErrSessionStore)
			h.rt.OnResume = func(context.Context) error { return storeDown }
			if err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase}); !errors.Is(err, runtime.ErrSessionStore) {
				t.Fatalf("control: the start's resume answered %v, want the store's refusal", err)
			}
			h.must(RequestDeliver{Claim: testToken, Task: endTaskText, Phase: startOfPhase.Phase, Generation: startOfPhase.Generation})
			p := h.claim().Pending
			if p == nil {
				t.Fatal("control: the launching claim holds no task of its phase")
			}
			h.rt.OnResume = nil
			holds = false
			h.advance(sessionStoreRetry)
			if lines := h.logs.lines("ending the claim's session with no process started"); len(lines) != 1 {
				t.Fatalf("control: the retried start logged %v, want it to end the claim's session once", lines)
			}
			return h, p.ID
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, held := row.end(t)

			want := func(when string) {
				t.Helper()
				p := h.claim().Pending
				stored, ok := h.store.delivery(h.token)
				holds := p != nil && p.ID == held
				storedHolds := ok && stored.ID == held
				switch {
				case row.kept && (!holds || !storedHolds):
					t.Errorf("%s the claim holds %+v and its row %+v (stored %t), want both to keep the task %s", when, p, stored, ok, held)
				case !row.kept && (holds || storedHolds):
					t.Errorf("%s the claim holds %+v and its row %+v (stored %t), want the task %s retired", when, p, stored, ok, held)
				}
			}
			h.wantState(StateQueued)
			want("after the end")
			h.restart()
			_ = h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator})
			want("after a restart and the retry that follows it")
		})
	}
}

package store

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type preparedActivityRuntime struct{ *fake.Runtime }

func (r preparedActivityRuntime) PrepareHarnessStart(context.Context, runtime.Locator, uint64, func(context.Context) (runtime.Backend, error)) (func(context.Context) context.Context, func(), error) {
	return func(ctx context.Context) context.Context { return ctx }, func() {}, nil
}

func (r preparedActivityRuntime) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{PhaseCommits: runtime.PhaseCommits{Known: true}}, nil
}

type candidateRuntime struct {
	preparedActivityRuntime
	hash []byte
}

func (r *candidateRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.BootToken != "" {
		r.hash = supervise.HashBootToken(spec.BootToken)
	}
	return r.Runtime.Resume(ctx, prev, spec)
}

// Inject loss of the retirement proof only after the supervisor has entered
// the real store. Distinguish a rolled-back decision from a committed one.
type retirementStore struct {
	supervise.Store
	mode          string
	entered       bool
	committed     bool
	refusedRepair bool
}

func (s *retirementStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.committed && (s.mode == "failed-repair" || s.mode == "unknown-commit") {
		s.refusedRepair = true
		return false, errors.New("repair write refused")
	}
	if c.Generation != 5 || c.State != supervise.StateLaunching || c.Locator != nil {
		return s.Store.PutClaim(ctx, c)
	}
	s.entered = true
	over, err := s.Store.PutClaim(ctx, c)
	s.committed = err == nil
	if s.committed && s.mode == "unknown-commit" {
		return false, pg.ErrCommitOutcomeUnknown
	}
	return over, err
}

func (s *retirementStore) valid() bool {
	switch s.mode {
	case "before publication":
		return false
	case "before commit":
		return !s.entered
	case "after commit", "failed-repair":
		return !s.committed
	default:
		return true
	}
}

func TestEnrollmentReceiptSurvivesRestartWithoutGrantingAccess(t *testing.T) {
	st := migratedStore(t)
	openRunningTree(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const token = podToken
	loc := func(g uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
	}
	prior := loc(4)
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
		Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
		BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
		Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	beforeAttempt := c
	stage := func(created bool) supervise.EnrollmentReceipt {
		t.Helper()
		attempt := supervise.NewEnrollmentAttempt(c)
		if err := st.EnrollmentReceipt(ctx, attempt, nil); err != nil {
			t.Fatal(err)
		}
		// The stale snapshot predates even the broker request.
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		saved, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found || saved.PendingEnrollment == nil || *saved.PendingEnrollment != attempt {
			t.Fatal("ordinary write dropped a pending broker request")
		}
		r := attempt.WithResult(supervise.EnrollmentResult{ID: "broker-id", Created: created})
		if err := st.EnrollmentReceipt(ctx, r, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		return r
	}
	receipt := stage(true)
	stored, ok, err := st.ReadClaim(ctx, token)
	if err != nil || !ok || stored.Enrollment != nil || stored.PendingEnrollment == nil || *stored.PendingEnrollment != receipt {
		t.Fatal("the pending receipt was lost or treated as serving authority")
	}
	calls := 0
	revoke := func(_ context.Context, id string) error {
		calls++
		if id != "broker-id" {
			return errors.New("wrong broker enrollment")
		}
		return nil
	}
	for _, change := range []func(*supervise.EnrollmentReceipt){
		func(r *supervise.EnrollmentReceipt) { r.Slot += "x" },
		func(r *supervise.EnrollmentReceipt) { r.PodUID += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Incarnation += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Generation++ },
		func(r *supervise.EnrollmentReceipt) { r.Session += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Claim += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Attempt += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Created = false },
		func(r *supervise.EnrollmentReceipt) { r.BrokerID += "x" },
		func(r *supervise.EnrollmentReceipt) { r.BrokerID = "!" },
	} {
		wrong := receipt
		change(&wrong)
		if err := st.EnrollmentReceipt(ctx, wrong, revoke); err == nil || calls != 0 {
			t.Fatal("foreign receipt authorized compensation")
		}
	}
	failed := errors.New("broker unavailable")
	if err := st.EnrollmentReceipt(ctx, receipt, func(context.Context, string) error { return failed }); !errors.Is(err, failed) {
		t.Fatal("lost failed compensation")
	}
	stored, ok, err = st.ReadClaim(ctx, token)
	if err != nil || !ok || stored.PendingEnrollment == nil || *stored.PendingEnrollment != receipt {
		t.Fatal("rollback lost the durable obligation")
	}
	if err := st.EnrollmentReceipt(ctx, *stored.PendingEnrollment, revoke); err != nil || calls != 1 {
		t.Fatal("restart could not reconcile the aborted write")
	}
	if err := st.EnrollmentReceipt(ctx, receipt, revoke); err != nil || calls != 1 {
		t.Fatal("an absent receipt caused a second revocation")
	}
	existing := stage(false)
	if err := st.EnrollmentReceipt(ctx, existing, revoke); err != nil || calls != 1 {
		t.Fatal("an existing broker enrollment was revoked")
	}
	receipt = stage(true)
	stale, ok, err := st.ReadClaim(ctx, token)
	if err != nil || !ok || stale.PendingEnrollment == nil {
		t.Fatal("missing restore snapshot")
	}
	c.Enrollment = &supervise.Enrollment{ID: "broker-id", Incarnation: prior.Incarnation}
	guarded := runtime.WithHarnessRetirement(ctx, func() bool { return true })
	if _, err := st.PutClaim(supervise.WithEnrollmentAttachment(guarded, existing), c); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("the wrong attempt could clear a newer receipt")
	}
	if _, err := st.PutClaim(supervise.WithEnrollmentAttachment(guarded, receipt), c); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, stale); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("a stale restore could replace the committed enrollment")
	}
	if _, err := st.PutClaim(ctx, beforeAttempt); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("snapshot from before intent erased the committed attachment")
	}
	wrongRetirement := beforeAttempt
	wrongRetirement.RetiringEnrollment = &supervise.Enrollment{ID: t.Name(), Incarnation: prior.Incarnation}
	if _, err := st.PutClaim(ctx, wrongRetirement); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("retirement of an unrelated enrollment replaced the attachment")
	}
	if err := st.EnrollmentReceipt(ctx, receipt, revoke); err != nil || calls != 1 {
		t.Fatal("stale restart observation revoked the committed ID")
	}
	stored, ok, err = st.ReadClaim(ctx, token)
	if err != nil || !ok || stored.PendingEnrollment != nil || stored.Enrollment == nil || *stored.Enrollment != *c.Enrollment {
		t.Fatal("committed enrollment did not replace the receipt atomically")
	}
	if _, err := st.PutClaim(ctx, stored); err != nil {
		t.Fatal(err)
	}
	active := stored
	supervise.ClearEnrollment(&stored)
	if _, err := st.PutClaim(ctx, stored); err != nil {
		t.Fatal(err)
	}
	if retired, ok, err := st.ReadClaim(ctx, token); err != nil || !ok || retired.Enrollment != nil {
		t.Fatal("explicit retirement failed")
	}
	// The pre-retirement snapshot has no authority to attach its old pair.
	if _, err := st.PutClaim(ctx, active); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("a stale active snapshot reattached a retired enrollment", err)
	}
	cleared, ok, err := st.ReadClaim(ctx, token)
	if err != nil || !ok || cleared.Enrollment != nil || cleared.PendingEnrollment != nil {
		t.Fatal("retirement did not survive stale replay", err)
	}
	if _, err := st.PutClaim(supervise.WithEnrollmentAttachment(guarded, receipt), active); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("a consumed receipt granted another attachment", err)
	}
	incumbent := supervise.NewEnrollmentAttempt(cleared)
	if err := st.EnrollmentReceipt(ctx, incumbent, nil); err != nil {
		t.Fatal(err)
	}
	incumbent = incumbent.WithResult(supervise.EnrollmentResult{ID: active.Enrollment.ID})
	if err := st.EnrollmentReceipt(ctx, incumbent, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(guarded, active); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("a commit guard without the result cannot reattach an enrollment", err)
	}
	legacy := supervise.WithEnrollmentAttachment(guarded, incumbent)
	other := active
	other.Enrollment = &supervise.Enrollment{ID: t.Name(), Incarnation: prior.Incarnation}
	if _, err := st.PutClaim(legacy, other); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("an attachment authorized a different result", err)
	}
	if _, err := st.PutClaim(legacy, active); err != nil {
		t.Fatal(err)
	}
	// Restore has completed its locked read, but registration commits first.
	staleMarker, ok, err := st.readAfterClaimWrite(ctx, token)
	if err != nil || !ok || staleMarker.Enrollment == nil || *staleMarker.Enrollment != *active.Enrollment {
		t.Fatal("legacy attachment was not stored", err)
	}
	registered := staleMarker
	registered.PodSessionRegistered = prior.Incarnation
	if _, err := st.PutClaim(ctx, registered); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("an ordinary snapshot changed the registration", err)
	}
	register := supervise.WithRegistrationWrite(guarded, staleMarker, registered.PodSessionRegistered)
	if _, err := st.PutClaim(register, registered); err != nil {
		t.Fatal(err)
	}
	staleMarker.Start.Generation = staleMarker.Generation
	if retired, changed := supervise.NormalizeClaim(&staleMarker); retired != nil || !changed || staleMarker.Enrollment == nil {
		t.Fatal("the stale normalization did not retain the same enrollment")
	}
	if _, err := st.PutClaim(ctx, supervise.StoredClaim(staleMarker)); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("normalization erased a committed registration", err)
	}
	current, ok, err := st.ReadClaim(ctx, token)
	if err != nil || !ok || current.PodSessionRegistered != prior.Incarnation || current.Enrollment == nil ||
		*current.Enrollment != *active.Enrollment {
		t.Fatal("registration or enrollment changed after stale write", err)
	}
	if _, err := st.PutClaim(ctx, current); err != nil {
		t.Fatal(err)
	}
	generationFour := current
	current.State, current.Generation, current.Locator = supervise.StateLaunching, 5, nil
	current.BootTokenHash, current.CapabilityHash = nil, nil
	current.Enrollment, current.PodSessionRegistered = nil, ""
	if _, err := st.PutClaim(supervise.WithClaimTransition(ctx, generationFour), current); err != nil {
		t.Fatal(err)
	}
	next, ok, err := st.ReadClaim(ctx, token)
	if err != nil || !ok || next.Generation != 5 || next.Enrollment != nil || next.PodSessionRegistered != "" {
		t.Fatal("a fresh generation inherited the old authority", err)
	}
	// Each older snapshot still carries a live locator. Even the one whose
	// enrollment and marker already match the new row must be rejected.
	for _, pair := range []bool{false, true} {
		for _, marker := range []bool{false, true} {
			older := generationFour
			if !pair {
				older.Enrollment = nil
			}
			if !marker {
				older.PodSessionRegistered = ""
			}
			if _, err := st.PutClaim(ctx, older); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
				t.Fatalf("older writer with pair %t and marker %t returned %v", pair, marker, err)
			}
			got, found, err := st.ReadClaim(ctx, token)
			if err != nil || !found || got.Generation != next.Generation || got.State != next.State ||
				got.Locator != nil || got.Enrollment != nil || got.PodSessionRegistered != "" {
				t.Fatal("an older snapshot changed the new generation", err)
			}
		}
	}
	ended := generationFour
	ended.Locator, ended.Enrollment, ended.PodSessionRegistered = nil, nil, ""
	if _, err := st.PutClaim(ctx, ended); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("an older terminal snapshot escaped the locked check", err)
	}
	if _, err := st.PutClaim(ctx, next); err != nil {
		t.Fatal(err)
	}
	if got, found, err := st.ReadClaim(ctx, token); err != nil || !found || got.Generation != 5 ||
		got.Enrollment != nil || got.PodSessionRegistered != "" {
		t.Fatal("the current generation did not survive the replays", err)
	}
}

func TestStoredSessionOwnsEnrollmentAttachment(t *testing.T) {
	st := migratedStore(t)
	openRunningTree(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const token = podToken
	loc := func(g uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
	}
	prior := loc(4)
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
		Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
		BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
		Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	guarded := runtime.WithHarnessRetirement(ctx, func() bool { return true })
	register := supervise.WithRegistrationWrite(guarded, c, prior.Incarnation)
	c.PodSessionRegistered = prior.Incarnation
	if _, err := st.PutClaim(register, c); err != nil {
		t.Fatal(err)
	}
	delivery := supervise.Delivery{ID: t.Name(), Task: "original", Generation: c.Generation, QueuedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if err := st.PutDelivery(ctx, token, delivery); err != nil {
		t.Fatal(err)
	}
	attempt := supervise.NewEnrollmentAttempt(c)
	if err := st.EnrollmentReceipt(ctx, attempt, nil); err != nil {
		t.Fatal(err)
	}
	receipt := attempt.WithResult(supervise.EnrollmentResult{ID: t.Name(), Created: true})
	if err := st.EnrollmentReceipt(ctx, receipt, nil); err != nil {
		t.Fatal(err)
	}
	attaching := supervise.WithEnrollmentAttachment(guarded, receipt)
	attached := c
	attached.Enrollment = &supervise.Enrollment{ID: t.Name(), Incarnation: prior.Incarnation}
	replacement := delivery
	replacement.Task = "replacement"
	read := func() supervise.Claim {
		t.Helper()
		got, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found || got.Pending == nil || got.Pending.ID != delivery.ID {
			t.Fatal("missing the paired delivery", err)
		}
		return got
	}
	a := read()
	if a.PendingEnrollment == nil || *a.PendingEnrollment != receipt || a.Enrollment != nil {
		t.Fatal("missing the first session's durable result")
	}
	// A normal session change keeps the result for reconciliation. The
	// previous session can no longer use it to replace the current owner.
	b := c
	b.Session += "-next"
	denied := errors.New("refuse owner change at commit")
	if err := Transact(supervise.WithClaimTransition(ctx, c), st.Pool(), func(joined context.Context, tx pgx.Tx) error {
		_, delivered, err := st.PutClaimAndDeliveryResultTx(joined, tx, b, replacement)
		if err != nil || !delivered {
			return errors.New("owner transition failed before the commit check")
		}
		pg.CheckAtCommit(joined, func(context.Context) error { return denied })
		return nil
	}); !errors.Is(err, denied) || !reflect.DeepEqual(read(), a) {
		t.Fatal("a rejected owner transition changed the claim or its delivery", err)
	}
	if _, err := st.PutClaim(supervise.WithClaimTransition(ctx, c), b); err != nil {
		t.Fatal(err)
	}
	current := read()
	if current.Session != b.Session || current.PendingEnrollment == nil || *current.PendingEnrollment != receipt ||
		current.PodSessionRegistered != c.PodSessionRegistered || current.Enrollment != nil || current.Pending.Task != delivery.Task {
		t.Fatal("the session change did not retain the original result and delivery")
	}
	reject := func(writing context.Context, candidate supervise.Claim) {
		t.Helper()
		if _, err := st.PutClaim(writing, candidate); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
			t.Fatal("a stale socket replaced the claim", err)
		}
		if !reflect.DeepEqual(read(), current) {
			t.Fatal("a rejected claim changed durable state")
		}
		if _, err := st.PutClaimAndDelivery(writing, candidate, replacement); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
			t.Fatal("a stale socket replaced the paired delivery", err)
		}
		if !reflect.DeepEqual(read(), current) {
			t.Fatal("a rejected pair changed the owner, result or delivery")
		}
		if err := Transact(writing, st.Pool(), func(joined context.Context, tx pgx.Tx) error {
			_, _, err := st.PutClaimAndDeliveryResultTx(joined, tx, candidate, replacement)
			return err
		}); !errors.Is(err, runtime.ErrHarnessRetirementChanged) || !reflect.DeepEqual(read(), current) {
			t.Fatal("the direct transaction replaced another owner or delivery", err)
		}
	}
	// This snapshot predates even the intent and carries no socket context.
	reject(ctx, c)
	reject(attaching, attached)
	reject(ctx, supervise.StoredClaim(a))
	// The marker already matches. Registration still needs the same session.
	reject(supervise.WithRegistrationWrite(guarded, c, c.PodSessionRegistered), c)
	borrowed := attached
	borrowed.Session = b.Session
	reject(attaching, borrowed)
	// A new incarnation of the original session is still a different owner.
	old := c
	restored := c
	restored.OwnerRevision = current.OwnerRevision
	if _, err := st.PutClaim(supervise.WithClaimTransition(ctx, current), restored); err != nil {
		t.Fatal(err)
	}
	current = read()
	if current.Session != old.Session || current.OwnerRevision == old.OwnerRevision || current.OwnerRevision == restored.OwnerRevision ||
		current.PendingEnrollment == nil || *current.PendingEnrollment != receipt {
		t.Fatal("returning to the original session revived its authority or lost its result")
	}
	reject(ctx, old)
	reject(attaching, attached)
	reject(supervise.WithClaimTransition(ctx, old), b)
	staleGeneration := current
	staleGeneration.Generation--
	reject(supervise.WithClaimTransition(ctx, current), staleGeneration)
	borrowed = attached
	borrowed.OwnerRevision = current.OwnerRevision
	reject(attaching, borrowed)
	var compensations int
	if err := st.EnrollmentReceipt(ctx, receipt, func(_ context.Context, id string) error {
		if id != t.Name() {
			t.Fatal("compensated the wrong result")
		}
		compensations++
		return nil
	}); err != nil || compensations != 1 {
		t.Fatal("could not retire the displaced attempt", err)
	}
	c = supervise.StoredClaim(read())
	attempt = supervise.NewEnrollmentAttempt(c)
	if err := st.EnrollmentReceipt(ctx, attempt, nil); err != nil {
		t.Fatal(err)
	}
	freshID := t.Name() + "-current"
	receipt = attempt.WithResult(supervise.EnrollmentResult{ID: freshID, Created: true})
	if err := st.EnrollmentReceipt(ctx, receipt, nil); err != nil {
		t.Fatal(err)
	}
	current = read()
	attaching = supervise.WithEnrollmentAttachment(guarded, receipt)
	attached = c
	attached.Enrollment = &supervise.Enrollment{ID: freshID, Incarnation: prior.Incarnation}
	for _, mutate := range []func(*supervise.Claim){
		func(x *supervise.Claim) { x.SessionFile += "-other" },
		func(x *supervise.Claim) { x.BootTokenHash = supervise.HashBootToken(t.Name()) },
		func(x *supervise.Claim) { x.Locator.Incarnation += "-other" },
		func(x *supervise.Claim) { x.Locator.Sandbox.PodUID += "-other" },
		func(x *supervise.Claim) { x.Locator.Sandbox.Generation++ },
		func(x *supervise.Claim) { x.Locator = nil },
		func(x *supervise.Claim) { x.Generation++ },
		func(x *supervise.Claim) { x.BoundHarness = &runtime.HarnessHandoff{Target: prior} },
		func(x *supervise.Claim) { x.Handoff = &runtime.HarnessHandoff{Target: prior} },
	} {
		other := attached
		copyLoc, pod := prior, *prior.Sandbox
		copyLoc.Sandbox = &pod
		other.Locator = &copyLoc
		mutate(&other)
		reject(attaching, other)
	}
	for _, change := range []func(*supervise.EnrollmentReceipt){
		func(r *supervise.EnrollmentReceipt) { r.Slot += "x" },
		func(r *supervise.EnrollmentReceipt) { r.PodUID += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Incarnation += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Generation++ },
		func(r *supervise.EnrollmentReceipt) { r.Session += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Claim += "x" },
		func(r *supervise.EnrollmentReceipt) { r.OwnerRevision += "-other" },
		func(r *supervise.EnrollmentReceipt) { r.Attempt += "x" },
		func(r *supervise.EnrollmentReceipt) { r.Created = false },
		func(r *supervise.EnrollmentReceipt) { r.BrokerID += "x" },
		func(r *supervise.EnrollmentReceipt) { r.BrokerID = "!" },
		func(r *supervise.EnrollmentReceipt) { r.Refused = true },
	} {
		wrong := receipt
		change(&wrong)
		reject(supervise.WithEnrollmentAttachment(guarded, wrong), attached)
	}
	abort := errors.New("rollback after paired save")
	err := Transact(attaching, st.Pool(), func(joined context.Context, tx pgx.Tx) error {
		_, delivered, err := st.PutClaimAndDeliveryResultTx(joined, tx, attached, replacement)
		if err != nil || !delivered {
			return errors.New("paired save did not reach the outer transaction")
		}
		return abort
	})
	if !errors.Is(err, abort) || !reflect.DeepEqual(read(), current) {
		t.Fatal("rollback lost the current owner, receipt or delivery", err)
	}
	if _, err := st.PutClaimAndDelivery(attaching, attached, replacement); err != nil {
		t.Fatal(err)
	}
	got := read()
	if got.Session != c.Session || got.PendingEnrollment != nil || got.Enrollment == nil ||
		*got.Enrollment != *attached.Enrollment || got.Pending.Task != replacement.Task {
		t.Fatal("the exact owner did not consume the result with its delivery")
	}
}

type displacedBroker struct {
	posts   int
	revoked []string
	deletes int
	ended   string
	check   func(context.Context) error
}

func (b *displacedBroker) Carried(context.Context, []string) ([]supervise.CarriedEnrollment, error) {
	return nil, nil
}

func (b *displacedBroker) Enroll(context.Context, supervise.PodEnrollment) (supervise.EnrollmentResult, error) {
	b.posts++
	return supervise.EnrollmentResult{}, errors.New("unexpected enrollment")
}

func (b *displacedBroker) Revoke(ctx context.Context, id string) error {
	if err := b.check(ctx); err != nil {
		return err
	}
	b.deletes++
	if b.ended == id {
		// The broker maps an already ended enrollment to successful no-content.
		return nil
	}
	b.ended = id
	b.revoked = append(b.revoked, id)
	return nil
}

func TestDisplacedEnrollmentSurvivesRestart(t *testing.T) {
	for _, outcome := range []string{"created", "reused", "lost", "refused", "retry", "unknown"} {
		t.Run(outcome, func(t *testing.T) { checkDisplacedEnrollment(t, outcome) })
	}
}

func checkDisplacedEnrollment(t *testing.T, outcome string) {
	t.Helper()
	st := migratedStore(t)
	openRunningTree(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const token = podToken
	loc := func(g uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
	}
	prior := loc(4)
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
		Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
		BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
		Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	attempt := supervise.NewEnrollmentAttempt(c)
	if err := st.EnrollmentReceipt(ctx, attempt, nil); err != nil {
		t.Fatal(err)
	}
	b := c
	b.Session += "-next"
	if _, err := st.PutClaim(supervise.WithClaimTransition(ctx, c), b); err != nil {
		t.Fatal(err)
	}
	read := func() supervise.Claim {
		t.Helper()
		got, ok, err := st.ReadClaim(ctx, token)
		if err != nil || !ok || got.Session != b.Session || got.Enrollment != nil || got.OwnerRevision == c.OwnerRevision {
			t.Fatal("the new session lost ownership", err)
		}
		return got
	}
	current := read()
	created := outcome == "created" || outcome == "retry" || outcome == "unknown"
	result := supervise.EnrollmentResult{ID: t.Name(), Created: created}
	if outcome == "refused" {
		result = supervise.EnrollmentResult{Refused: true}
	}
	receipt := attempt.WithResult(result)
	if outcome != "lost" {
		for range 2 {
			if err := st.EnrollmentReceipt(ctx, receipt, nil); err != nil {
				t.Fatal("lost the exact answer during displacement", err)
			}
		}
		conflict := attempt.WithResult(supervise.EnrollmentResult{ID: t.Name() + "-other"})
		if err := st.EnrollmentReceipt(ctx, conflict, nil); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
			t.Fatal("a different answer replaced the first", err)
		}
	}
	if outcome == "refused" {
		current.PendingEnrollment = nil
	} else if outcome != "lost" {
		current.PendingEnrollment = &receipt
	}
	if !reflect.DeepEqual(read(), current) {
		t.Fatal("recording the answer changed the wrong fields")
	}
	broker := &displacedBroker{check: func(call context.Context) error {
		// Another transaction must be able to lock the owner during compensation.
		return Transact(call, st.Pool(), func(joined context.Context, tx pgx.Tx) error {
			row, err := lockedEnrollmentClaim(joined, tx, token)
			if err != nil || row.Session != b.Session || !row.EnrollmentCompensating || row.PendingEnrollment == nil || *row.PendingEnrollment != receipt {
				return errors.New("missing durable reservation or held owner lock")
			}
			return nil
		})
	}}
	if outcome == "retry" || outcome == "unknown" {
		calls := 0
		err := st.EnrollmentReceipt(ctx, receipt, func(call context.Context, id string) error {
			calls++
			if id != result.ID {
				t.Fatal("reservation selected another result")
			}
			if err := broker.check(call); err != nil {
				return err
			}
			if outcome == "unknown" {
				// Model a successful delete whose acknowledgment was lost. An
				// overlapping restart must not start another deletion in this process.
				if err := broker.Revoke(call, id); err != nil {
					return err
				}
				if err := st.EnrollmentReceipt(call, receipt, broker.Revoke); !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
					t.Fatal("overlap did not preserve the reservation", err)
				}
				return context.DeadlineExceeded
			}
			return context.Canceled
		})
		row := read()
		if calls != 1 || (!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)) ||
			!row.EnrollmentCompensating || row.PendingEnrollment == nil || *row.PendingEnrollment != receipt {
			t.Fatal("failed or uncertain cleanup lost the exact reservation", err)
		}
	}
	for range 2 {
		r := &candidateRuntime{preparedActivityRuntime: preparedActivityRuntime{fake.NewRuntime()}}
		root, stop := context.WithCancel(ctx)
		m, err := supervise.NewMachine(root, supervise.Deps{Runtime: r, Specs: r, Store: st, ClaimActivity: st.ClaimActivity,
			Secrets: broker, EnrollmentReceipt: st.EnrollmentReceipt,
			Conns: fake.NewConns(), Clock: supervise.RealClock{}, PluginContract: 24,
			PluginRelaunchable: true, RefreshGate: supervise.NewRefreshGate(0),
			Limits:   supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
			Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Minute, Stop: time.Second, LaunchBackoff: time.Millisecond}}, read())
		if err != nil {
			stop()
			t.Fatal(err)
		}
		if outcome == "lost" {
			other := supervise.NewEnrollmentAttempt(read())
			if err := st.EnrollmentReceipt(root, other, nil); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
				t.Fatal("a lost reply admitted a second attempt", err)
			}
		}
		stop()
		m.Wait()
		row := read()
		if outcome == "lost" {
			if row.PendingEnrollment == nil || *row.PendingEnrollment != attempt {
				t.Fatal("a lost answer was guessed")
			}
		} else if row.PendingEnrollment != nil || row.EnrollmentCompensating {
			t.Fatal("restart did not settle the durable answer under the new owner")
		}
	}
	wantDeletes := 0
	if created {
		wantDeletes = 1
	}
	if outcome == "unknown" {
		wantDeletes = 2
	}
	if broker.deletes != wantDeletes {
		t.Fatal("wrong number of exact delete attempts", broker.deletes)
	}
	if broker.posts != 0 || (created && (len(broker.revoked) != 1 || broker.revoked[0] != result.ID)) ||
		(!created && len(broker.revoked) != 0) {
		t.Fatal("replayed an attempt or compensated the wrong answer")
	}
}

func TestSecretPublicationBlocksConcurrentClaimWriter(t *testing.T) {
	st := migratedStore(t)
	openRunningTree(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const token = podToken
	loc := func(g uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
	}
	prior := loc(4)
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
		Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
		BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
		Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	next := c
	next.Session += "-next"
	write := func(ctx context.Context) error {
		_, err := st.PutClaim(supervise.WithClaimTransition(ctx, c), next)
		return err
	}
	entered := false
	err := st.WithSocketClaim(ctx, token, func(row supervise.Claim) error {
		entered = true
		if !supervise.SameClaimOwner(c, row) {
			return errors.New("unexpected locked owner")
		}
		// Acquire a second backend before starting the lock timeout.
		acquiring, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err := Transact(acquiring, st.pool, func(joined context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(joined, "set local lock_timeout = '200ms'"); err != nil {
				return err
			}
			return write(joined)
		})
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "55P03" || acquiring.Err() != nil {
			return errors.New("second backend did not contend on the claim lock")
		}
		waiting, stop := context.WithTimeout(ctx, 250*time.Millisecond)
		defer stop()
		called := false
		err = st.WithSocketClaim(waiting, token, func(supervise.Claim) error {
			called = true
			return nil
		})
		if called || err == nil || !errors.Is(waiting.Err(), context.DeadlineExceeded) {
			return errors.New("canceled row acquisition entered the callback")
		}
		return nil
	})
	if err != nil || !entered {
		t.Fatal("missing protected publication", err)
	}
	if err := write(ctx); err != nil {
		t.Fatal("publication retained the row", err)
	}
	if err := st.WithSocketClaim(ctx, token, func(row supervise.Claim) error {
		if row.Session != next.Session || row.OwnerRevision == c.OwnerRevision {
			return errors.New("publication ignored the committed writer")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := Transact(ctx, st.pool, func(joined context.Context, _ pgx.Tx) error {
		return st.WithSocketClaim(joined, token, func(supervise.Claim) error {
			return errors.New("uncommitted row authorized publication")
		})
	}); !errors.Is(err, runtime.ErrTokenRefused) {
		t.Fatal("delivery joined an outer transaction", err)
	}
}

func TestClaimReadWaitsForUncertainSocketWrite(t *testing.T) {
	st := migratedStore(t)
	openRunningTree(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const token = podToken
	loc := func(g uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
	}
	prior := loc(4)
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
		Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
		BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
		Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	var receipt supervise.EnrollmentReceipt
	for _, commit := range []bool{false, true} {
		pending := c
		pending.PodSessionRegistered = prior.Incarnation
		pending.Enrollment = &supervise.Enrollment{ID: "recorded", Incarnation: prior.Incarnation}
		if !commit {
			attempt := supervise.NewEnrollmentAttempt(c)
			if err := st.EnrollmentReceipt(ctx, attempt, nil); err != nil {
				t.Fatal(err)
			}
			receipt = attempt.WithResult(supervise.EnrollmentResult{ID: pending.Enrollment.ID, Created: true})
			if err := st.EnrollmentReceipt(ctx, receipt, nil); err != nil {
				t.Fatal(err)
			}
		}
		written, finish := make(chan struct{}), make(chan struct{})
		result := make(chan error, 1)
		abort := errors.New("rollback")
		go func() {
			result <- Transact(ctx, st.pool, func(txctx context.Context, _ pgx.Tx) error {
				guarded := runtime.WithHarnessRetirement(txctx, func() bool { return true })
				attaching := supervise.WithEnrollmentAttachment(guarded, receipt)
				writing := supervise.WithRegistrationWrite(attaching, c, pending.PodSessionRegistered)
				if _, err := st.PutClaim(writing, pending); err != nil {
					return err
				}
				close(written)
				select {
				case <-finish:
				case <-ctx.Done():
					return ctx.Err()
				}
				if !commit {
					return abort
				}
				return nil
			})
		}()
		select {
		case err := <-result:
			t.Fatalf("write never reached commit boundary: %v", err)
		case <-written:
		case <-time.After(10 * time.Second):
			t.Fatal("claim write timed out")
		}
		// An ordinary snapshot still sees the previous row. Recovery cannot
		// use that row to authorize a stale upsert while COMMIT is undecided.
		old, ok, err := st.ReadClaim(ctx, token)
		if err != nil || !ok || old.PodSessionRegistered != "" || old.Enrollment != nil {
			t.Fatal("the uncommitted marker became visible")
		}
		reading, stop := context.WithTimeout(ctx, 250*time.Millisecond)
		_, _, err = st.readAfterClaimWrite(reading, token)
		timedOut := errors.Is(reading.Err(), context.DeadlineExceeded)
		stop()
		close(finish)
		if err == nil || !timedOut {
			t.Fatal("a settling read passed the in-flight writer")
		}
		if err := <-result; commit && err != nil || !commit && !errors.Is(err, abort) {
			t.Fatal("unexpected transaction result")
		}
		got, ok, err := st.readAfterClaimWrite(ctx, token)
		if err != nil || !ok || (got.PendingEnrollment == nil) != commit ||
			(got.PodSessionRegistered == prior.Incarnation) != commit || (got.Enrollment != nil) != commit {
			t.Fatal("reconciliation missed the final outcome")
		}
		if _, err := st.PutClaim(ctx, got); err != nil {
			t.Fatal(err)
		}
		stored, ok, err := st.ReadClaim(ctx, token)
		if err != nil || !ok || stored.PodSessionRegistered != got.PodSessionRegistered || !reflect.DeepEqual(stored.Enrollment, got.Enrollment) {
			t.Fatal("ordinary upsert changed the reconciled socket state")
		}
	}
}

func TestSocketLossAfterClaimSQLBeforeCommit(t *testing.T) {
	st := migratedStore(t)
	openRunningTree(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const token = podToken
	loc := func(g uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
	}
	prior := loc(4)
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
		Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
		BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
		Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, cut := range []bool{true, false} {
		live, revoke := context.WithCancel(ctx)
		p := &runtime.HelloPermit{Claim: c.Token, Generation: c.Generation, Revoked: live,
			Admit: func(f func() bool) bool { return live.Err() == nil && f() }}
		attempt := c
		attempt.PodSessionRegistered = prior.Incarnation
		wrote, checked := false, false
		st.PG().SetBeforeCommit(func(context.Context, pgx.Tx) error {
			checked = wrote
			if cut {
				revoke()
			}
			return nil
		})
		err := Transact(ctx, st.pool, func(txctx context.Context, _ pgx.Tx) error {
			guarded := runtime.WithHarnessRetirement(txctx, p.Current)
			if _, err := st.PutClaim(supervise.WithRegistrationWrite(guarded, c, attempt.PodSessionRegistered), attempt); err != nil {
				return err
			}
			wrote = true
			return nil
		})
		st.PG().SetBeforeCommit(nil)
		revoke()
		if !checked || cut && !errors.Is(err, runtime.ErrHarnessRetirementChanged) || !cut && err != nil {
			t.Fatal("commit was not fenced after the final database callback")
		}
		stored, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found || (stored.PodSessionRegistered == prior.Incarnation) == cut {
			t.Fatal("durable registration does not match owner at commit")
		}
	}
}

func TestPreparedHandoffRestoresNoBootAccess(t *testing.T) {
	st := migratedStore(t)
	openRunningTree(t, st)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const token = podToken
	loc := func(g uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
	}
	prior := loc(4)
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
		Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
		BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
		Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23}
	c.State, c.Generation, c.Locator = supervise.StateLaunching, 5, nil
	c.BootTokenHash, c.CapabilityHash = nil, nil
	c.SessionRun.Ends = 2
	c.Handoff = &runtime.HarnessHandoff{Target: loc(5), Launcher: "owner", Command: "prepared", Credential: [32]byte{1}}
	c.Handoff.Commitment = supervise.HarnessCommitment(*c.Handoff, t.Name())
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	stored, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || !reflect.DeepEqual(stored.Handoff, c.Handoff) || stored.SessionRun.Ends != 2 ||
		stored.Locator != nil || len(stored.BootTokenHash) != 0 || len(stored.CapabilityHash) != 0 {
		t.Fatal("pending command did not survive without credentials")
	}
	for _, hash := range [][]byte{supervise.HashBootToken(t.Name()), c.Handoff.Commitment} {
		if _, known, err := st.ClaimByBootTokenHash(ctx, hash); err != nil || known {
			t.Fatal("pending verifier authorized a boot lookup")
		}
	}
	candidate := c.Handoff.Target
	c.BoundHarness = c.Handoff
	c.Handoff, c.Locator, c.BootTokenHash = nil, &candidate, supervise.HashBootToken(t.Name())
	transition := supervise.WithClaimTransition(ctx, stored)
	lost := runtime.WithHarnessRetirement(transition, func() bool { return false })
	if _, err := st.PutClaim(lost, c); !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
		t.Fatal("missing owner committed a locator")
	}
	if _, known, err := st.ClaimByBootTokenHash(ctx, c.BootTokenHash); err != nil || known {
		t.Fatal("rolled back publication granted access")
	}
	if _, err := st.PutClaim(runtime.WithHarnessRetirement(transition, func() bool { return true }), c); err != nil {
		t.Fatal(err)
	}
	got, known, err := st.ClaimByBootTokenHash(ctx, c.BootTokenHash)
	if err != nil || !known || got.Generation != 5 || got.Handoff != nil || got.Locator == nil || !reflect.DeepEqual(got.BoundHarness, stored.Handoff) {
		t.Fatal("confirmed locator and boot were not published together")
	}
}

func TestPreparedIncumbentActivity(t *testing.T) {
	for _, mode := range []string{"before publication", "before commit", "after commit", "replacement", "preserved", "disconnected", "failed-repair", "unknown-commit"} {
		t.Run(mode, func(t *testing.T) {
			st := migratedStore(t)
			openRunningTree(t, st)
			ctx, cancel := context.WithCancel(t.Context())
			const token = podToken
			loc := func(g uint64) runtime.Locator {
				return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
			}
			prior := loc(4)
			c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
				Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
				BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
				Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23}
			if _, err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			r := &candidateRuntime{preparedActivityRuntime: preparedActivityRuntime{fake.NewRuntime()}}
			r.ScriptResume(fake.SpawnResult{Locator: loc(5)})
			denied := errors.New("prepared, refused before incumbent stop")
			if mode == "preserved" {
				r.OnResume = func(context.Context) error { return &runtime.HarnessStartPreserved{Previous: prior, Cause: denied} }
			}
			if mode == "disconnected" {
				denied = runtime.ErrHarnessUnconfirmed
				r.OnResume = func(context.Context) error { return denied }
			}
			store := &retirementStore{Store: st, mode: mode}
			m, err := supervise.NewMachine(ctx, supervise.Deps{Runtime: r, Specs: r, Store: store, ClaimActivity: st.ClaimActivity,
				Conns: fake.NewConns(), Clock: supervise.RealClock{}, PluginContract: 24,
				PluginRelaunchable: true, RefreshGate: supervise.NewRefreshGate(0),
				Limits:   supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Minute, Stop: time.Second, LaunchBackoff: time.Millisecond}}, c)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			defer func() { cancel(); m.Wait() }()
			at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
			due := at.Add(10 * time.Minute)
			known, err := st.PutClaimActivity(ctx, token, 4, claim.SessionActivity{At: at, BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}, Phase: claim.PhaseActivity{NextReminderAt: &due}})
			if err != nil || !known {
				t.Fatalf("seed: known=%t err=%v", known, err)
			}
			check := func(stage string, generation uint64, active bool) {
				t.Helper()
				got, held, err := st.ClaimActivity(ctx, token, generation)
				stamp, background, kinds, reminder := storedActivity(t, st, token)
				t.Logf("%s generation=%d held=%t background=%t kinds=%q since=%v reminder=%v", stage, generation, held, background, kinds, got.BackgroundSince, reminder)
				if err != nil || held != active || background != active || active && (!stamp.Equal(at) || !got.At.Equal(at) || !got.BackgroundSince.Equal(at) || !got.Background || kinds != "async-job" || !reminder.Equal(due)) || !active && (!stamp.IsZero() || kinds != "" || !reminder.IsZero()) {
					t.Fatalf("%s expected active=%t, read %+v err=%v", stage, active, got, err)
				}
			}
			check("before", 4, true)
			blocked := mode == "failed-repair" || mode == "unknown-commit"
			changed := mode == "before publication" || mode == "before commit" || mode == "after commit" || blocked
			if changed {
				denied = runtime.ErrHarnessRetirementChanged
			}
			if mode == "unknown-commit" {
				denied = pg.ErrCommitOutcomeUnknown
			}
			if mode == "replacement" || changed {
				r.OnResume = func(launch context.Context) error {
					check("at stop", 4, true)
					publish := runtime.HarnessCredentialFrom(launch)
					if publish == nil {
						t.Fatal("the launcher has no way to publish the replacement credential")
					}
					err := publish(runtime.WithHarnessRetirement(launch, store.valid))
					if store.committed {
						if len(r.hash) == 0 {
							t.Fatal("runtime received no candidate credential")
						}
						if _, known, readErr := st.ClaimByBootTokenHash(ctx, r.hash); readErr != nil || known {
							t.Fatal("pending committed row admitted the candidate before the grant")
						}
					}
					if changed {
						if !errors.Is(err, denied) {
							t.Errorf("changed retirement was not refused: %v", err)
						}
						// Even a misleading runtime success must not publish this start.
						return nil
					}
					if err != nil {
						t.Fatal(err)
					}
					check("before child start", 5, false)
					return nil
				}
			}
			err = m.Handle(ctx, supervise.StalePlugin{Claim: token, Trigger: "sweep"})
			if mode != "replacement" && !errors.Is(err, denied) || mode == "replacement" && err != nil {
				t.Fatalf("wrong launch result: %v", err)
			}
			if len(r.CallsOf("Resume")) != 1 || len(r.CallsOf("Spawn")) != 0 || len(r.CallsOf("Stop")) != 0 {
				t.Fatal("expected exactly one prepared resume and no stop or spawn")
			}
			if blocked {
				stored, present, readErr := st.ReadClaim(ctx, token)
				if readErr != nil || !present || !store.committed || !store.refusedRepair || stored.Generation != 5 ||
					!stored.UnfinishedLaunch() || len(stored.BootTokenHash) != 0 || len(stored.CapabilityHash) != 0 {
					t.Fatal("failed cleanup did not leave an inert unfinished launch")
				}
				if _, known, readErr := st.ClaimByBootTokenHash(ctx, r.hash); readErr != nil || known {
					t.Fatal("candidate token survived a refused repair")
				}
				return
			}
			if changed && (store.entered != (mode != "before publication") || store.committed != (mode == "after commit")) {
				t.Fatalf("unexpected publication boundary: entered=%v committed=%v", store.entered, store.committed)
			}
			if mode == "after commit" {
				stored, present, err := st.ReadClaim(ctx, token)
				if err != nil || !present {
					t.Fatal("missing durable failure record")
				}
				for _, got := range []supervise.Claim{stored, m.Claim(), m.View().Claim} {
					if got.Generation != 5 || got.State != supervise.StateFailed || got.Locator != nil || len(got.BootTokenHash) != 0 || len(got.CapabilityHash) != 0 {
						t.Fatal("a late contradiction retained a usable credential or resurrected the old registration")
					}
				}
				return
			}
			generation := uint64(5)
			if mode != "replacement" {
				generation = 4
			}
			stored, present, err := st.ReadClaim(ctx, token)
			if err != nil || !present {
				t.Fatalf("read claim: present=%t err=%v", present, err)
			}
			for _, got := range []supervise.Claim{m.Claim(), m.View().Claim, stored} {
				if changed && (got.State != c.State || got.ServingGeneration != c.ServingGeneration || got.LastStartFailure == "") {
					t.Fatal("rolled-back publication changed the serving registration")
				}
				if mode != "replacement" && (string(got.BootTokenHash) != string(c.BootTokenHash) || string(got.CapabilityHash) != string(c.CapabilityHash)) {
					t.Fatal("unconfirmed retirement revoked the prior credential")
				}
				if mode == "disconnected" && (got.Generation != 4 || got.LastStartFailure == "" || got.Session != c.Session || got.SessionFile != c.SessionFile) {
					t.Fatal("ambiguous disconnection reported an unproven outcome")
				}
				if got.Generation != generation || got.Locator == nil || got.Locator.Incarnation != loc(generation).Incarnation || got.Session != c.Session || got.SessionFile != c.SessionFile {
					t.Fatalf("unexpected claim generation=%d locator=%+v", got.Generation, got.Locator)
				}
				if work := got.EndedWork; mode == "replacement" && (!work.Reported || !work.Background || work.Generation != 4 || len(work.Kinds) != 1 || work.Kinds[0] != "async-job") {
					t.Fatalf("the replacement lost its predecessor's interrupted work: %+v", work)
				}
			}
			check("after", generation, mode != "replacement")
		})
	}
}

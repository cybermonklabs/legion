package store

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Uses slotBoundClock and slotPreparedRuntime from prepared_pod_slot_test.go.
func TestPreparedSlotDeliverySurvivesRefusal(t *testing.T) {
	st := migratedStore(t)
	openRunningTree(t, st)
	root, finish := context.WithTimeout(t.Context(), 12*time.Second)
	defer finish()
	const token = podToken
	const architect claim.Token = "legion-legion-legion-208-architect"
	loc := func(id claim.Token, g uint64) runtime.Locator {
		return runtime.Locator{Claim: id, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "fixture", Name: "fixture", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
	}
	prior := loc(token, 4)
	c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1, Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior, Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: 23, BootTokenHash: supervise.HashBootToken("fixture-incumbent"), CapabilityHash: []byte("fixture-capability"), Enrollment: &supervise.Enrollment{ID: "fixture-enrollment", Incarnation: prior.Incarnation}, DeliveredRows: []int64{41}, GivenEntry: 6}
	if _, err := st.PutClaim(root, c); err != nil {
		t.Fatal(err)
	}
	r := &slotPreparedRuntime{preparedActivityRuntime: preparedActivityRuntime{fake.NewRuntime()}, finished: make(chan struct{})}
	clock := slotBoundClock{bound: make(chan func(), 4)}
	deps := supervise.Deps{PodStarts: supervise.NewPodStarts(clock), Runtime: r, Specs: r, Store: st, ClaimActivity: st.ClaimActivity, Conns: fake.NewConns(), Clock: supervise.RealClock{}, PluginContract: 24, PluginRelaunchable: true, RefreshGate: supervise.NewRefreshGate(0), Limits: supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2}, Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Minute, Stop: time.Second, LaunchBackoff: time.Millisecond}}
	other := loc(architect, 1)
	holder, err := supervise.NewMachine(root, deps, supervise.Claim{Token: architect, Project: c.Project, Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1, Role: claim.RoleArchitect, State: supervise.StateLaunching, Generation: 1, Locator: &other})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { finish(); holder.Wait() }()
	var grant func()
	select {
	case grant = <-clock.bound:
	default:
		t.Fatal("other role did not hold the start slot")
	}
	m, err := supervise.NewMachine(root, deps, c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { finish(); m.Wait() }()
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	due := at.Add(10 * time.Minute)
	if known, err := st.PutClaimActivity(root, token, 4, claim.SessionActivity{At: at, BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}, Phase: claim.PhaseActivity{NextReminderAt: &due}}); err != nil || !known {
		t.Fatalf("activity seed: %t %v", known, err)
	}
	req := supervise.RequestDeliver{Claim: token, Row: 42, Entry: 7, Generation: 4, Role: c.Role, Task: "resume the pending work", ID: "outbox:42"}
	var inserted string
	check := func(phase string, pending bool) {
		t.Helper()
		row, ok, e := st.ReadClaim(root, token)
		if !ok || e != nil {
			t.Fatalf("read claim: %t %v", ok, e)
		}
		a, held, e := st.ClaimActivity(root, token, 4)
		stamp, bg, kinds, reminder := storedActivity(t, st, token)
		if e != nil || !held || !a.Background || !a.At.Equal(at) || !a.BackgroundSince.Equal(at) || !stamp.Equal(at) || !bg || kinds != "async-job" || !reminder.Equal(due) {
			t.Errorf("%s: activity changed: %+v %v", phase, a, e)
		}
		expectedRows := []int64{41}
		given := int64(6)
		count := 0
		if pending {
			expectedRows = append(expectedRows, 42)
			given = 7
			count = 1
		}
		for where, v := range map[string]supervise.Claim{"memory": m.Claim(), "published": m.View().Claim, "postgres": row} {
			owner := v.Token == token && v.Generation == 4 && v.ServingGeneration == 4 && v.State == supervise.StateIdle && reflect.DeepEqual(v.Locator, &prior) && reflect.DeepEqual(v.Enrollment, c.Enrollment) && bytes.Equal(v.BootTokenHash, c.BootTokenHash) && bytes.Equal(v.CapabilityHash, c.CapabilityHash) && v.Session == c.Session && v.SessionFile == c.SessionFile
			p := v.Pending
			taskOK := p == nil
			if pending {
				taskOK = p != nil && p.ID == req.ID && p.Task == req.Task && p.Generation == 4 && p.Entry == 7 && !p.QueuedAt.IsZero() && p.ConfirmedAt.IsZero() && p.DeliveredAt.IsZero() && !p.Ran && v.Handshake.Entry == 7 && v.Handshake.Generation == 4 && v.Handshake.QueuedAt.Equal(p.QueuedAt) && v.Handshake.ConfirmedAt.IsZero()
			}
			t.Logf("%s %s owner=%t generation=%d state=%s activity=%t rows=%v given=%d pending=%t", phase, where, owner, v.Generation, v.State, held, v.DeliveredRows, v.GivenEntry, p != nil)
			if !owner || !reflect.DeepEqual(v.DeliveredRows, expectedRows) || v.GivenEntry != given || !taskOK {
				t.Errorf("%s %s lost incumbent or delivery: owner=%t task=%t", phase, where, owner, taskOK)
			}
		}
		var n int
		var incarnation string
		if e := st.Pool().QueryRow(root, `select count(*), coalesce(min(xmin::text || ':' || ctid::text),'') from pending_task_deliveries where claim_token=$1`, string(token)).Scan(&n, &incarnation); e != nil {
			t.Fatal(e)
		}
		if n != count {
			t.Errorf("%s: pending rows=%d want %d", phase, n, count)
		}
		if pending {
			if inserted == "" {
				inserted = incarnation
			}
			if incarnation == "" || incarnation != inserted {
				t.Errorf("%s: pending tuple changed %q -> %q", phase, inserted, incarnation)
			}
		}
	}
	check("baseline", false)
	called := make(chan error, 1)
	r.OnResume = func(ctx context.Context) error {
		if runtime.HarnessCredentialFrom(ctx) == nil {
			called <- errors.New("missing publication callback")
		} else {
			called <- nil
		}
		return &runtime.HarnessStartPreserved{Previous: prior, Cause: errors.New("fixture refusal before stop")}
	}
	written, done := m.HandleStart(root, supervise.StalePlugin{Claim: token, Trigger: "sweep"})
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-root.Done():
		t.Fatal("launch never queued")
	}
	check("parked", false)
	if err = m.Handle(root, req); err != nil {
		t.Fatalf("queued delivery: %v", err)
	}
	check("delivery accepted while held", true)
	if r.prepared.Load() != 1 || r.released.Load() != 0 || len(r.CallsOf("Resume")) != 0 {
		t.Fatal("preparation was not held through queued delivery")
	}
	grant()
	select {
	case <-r.finished:
	case <-root.Done():
		t.Fatal("queued preparation not released")
	}
	m.Wait()
	select {
	case e := <-called:
		if e != nil {
			t.Fatal(e)
		}
	default:
		t.Fatal("refusal not reached")
	}
	check("after preserved refusal", true)
	// Exercise the combined transaction too. Refusing after both SQL writes
	// must preserve the incumbent and the exact same pending delivery.
	candidate := m.Claim()
	if candidate.Pending == nil {
		t.Fatal("pending delivery missing before the control")
	}
	before := supervise.StoredClaim(candidate)
	candidate.Generation++
	candidate.State, candidate.Locator, candidate.Enrollment = supervise.StateLaunching, nil, nil
	candidate.BootTokenHash, candidate.CapabilityHash = supervise.HashBootToken("next"), nil
	for _, direct := range []bool{false, true} {
		joined, checked := false, false
		err = Transact(root, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			guarded := runtime.WithHarnessRetirement(supervise.WithClaimTransition(ctx, before), func() bool {
				checked = true
				return !joined
			})
			if direct {
				// Confirmed owner notices write through the transaction method.
				_, delivered, err := st.PutClaimAndDeliveryResultTx(guarded, tx, supervise.StoredClaim(candidate), *candidate.Pending)
				joined = err == nil && delivered
				return err
			}
			_, err := st.PutClaimAndDelivery(guarded, supervise.StoredClaim(candidate), *candidate.Pending)
			joined = err == nil
			return err
		})
		if !joined || !checked || !errors.Is(err, runtime.ErrHarnessRetirementChanged) {
			t.Fatalf("expected a successful savepoint and refused commit: joined=%v checked=%v err=%v", joined, checked, err)
		}
		check("rolled back", true)
	}
	if row, ok, e := st.ReadClaim(root, token); e != nil || !ok || row.LastStartFailure == "" {
		t.Fatalf("no durable refusal: %t %v", ok, e)
	}
	if err = m.Handle(root, req); err != nil {
		t.Fatalf("repeat the same delivery: %v", err)
	}
	check("same task repeated", true)
	select {
	case <-written:
		t.Fatal("unacknowledged generation published")
	default:
	}
	if r.prepared.Load() != 1 || r.released.Load() != 1 || len(r.CallsOf("Resume")) != 1 || len(r.CallsOf("Stop"))+len(r.CallsOf("Spawn")) != 0 {
		t.Fatalf("prepares=%d releases=%d calls=%v", r.prepared.Load(), r.released.Load(), r.Methods())
	}
	// The same transaction must protect both rows. First prove the new
	// generation can replace this delivery, then replay the saved old pair.
	older := supervise.StoredClaim(m.Claim())
	if older.Locator == nil || older.Generation != 4 || candidate.Generation != 5 {
		t.Fatal("missing the live predecessor for the delivery replay")
	}
	originalDelivery := *candidate.Pending
	replacement := originalDelivery
	replacement.Generation = candidate.Generation
	replacement.Task += " updated"
	if _, err := st.PutClaimAndDelivery(supervise.WithClaimTransition(root, older), supervise.StoredClaim(candidate), replacement); err != nil {
		t.Fatal(err)
	}
	checkReplacement := func() {
		t.Helper()
		got, found, err := st.ReadClaim(root, token)
		if err != nil || !found || got.Generation != candidate.Generation || got.Locator != nil ||
			got.Pending == nil || got.Pending.ID != replacement.ID || got.Pending.Generation != replacement.Generation ||
			got.Pending.Task != replacement.Task {
			t.Fatal("the newer claim and delivery were not preserved together", err)
		}
	}
	checkReplacement()
	for _, terminal := range []bool{false, true} {
		stale := older
		if terminal {
			stale.Locator = nil
		}
		if _, err := st.PutClaimAndDelivery(root, stale, originalDelivery); !errors.Is(err, runtime.ErrHarnessRetirementChanged) || !errors.Is(err, ErrStaleWriter) {
			t.Fatalf("older paired write with terminal=%t returned %v", terminal, err)
		}
		checkReplacement()
	}
	// A deliberate replay of an already superseded pause stop returns no
	// error and no delivery. Its caller must not mark the old notice told.
	stop := PauseStopClaim{Claim: token, Generation: older.Generation}
	older.State, older.Locator, older.ProjectReleaseStopped = supervise.StateQueued, nil, false
	replayed, delivered := false, true
	err = ReplayPauseStopWrite(root, stop, func(ctx context.Context) error {
		return Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
			replayed = true
			_, delivered, err = st.PutClaimAndDeliveryResultTx(ctx, tx, older, originalDelivery)
			return err
		})
	})
	if err != nil || !replayed || delivered {
		t.Fatal("a superseded pause stop reported a delivery", err)
	}
	checkReplacement()
	t.Logf("one prepared refusal, one release, one unchanged unconfirmed PostgreSQL tuple %s", inserted)
}

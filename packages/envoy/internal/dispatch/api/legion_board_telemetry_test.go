package api

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestABoardWithoutTheEventStoreShowsCurrentStateAndSaysTelemetryIsNotConfigured: a deployment
// with no telemetry reader answers the board from what Dispatch recorded alone. Each card shows its
// issue's phase, its holder (the slot and the roles in a turn) and when it entered its phase,
// which is legion_current.changed_at: INFRA-1 moved from planning to implementing at hour 2, and a
// later row repeating implementing at hour 3 moved its observed_at and not its changed_at, so the
// card's phase_since is hour 2. Where the numbers would be, the telemetry member says
// not_configured and "telemetry not configured", every list of it empty and not null, over the
// seven days up to the read.
func TestABoardWithoutTheEventStoreShowsCurrentStateAndSaysTelemetryIsNotConfigured(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedLegionProjects(t, handler, "INFRA")
	nameLegionDaemon(t, handler, "INFRA", "http://legion-infra.internal:13370")
	hour := func(hours int) time.Time { return time.Date(2026, 12, 21, hours, 0, 0, 0, time.UTC) }
	key := seedLegionIssue(t, database, "INFRA", 1, "The implementer's root", "a", nil, "")
	seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"planning"`, hour(1))
	seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hour(2))
	seedLegionObservation(t, database, "INFRA", key, legion.FieldSlot, `0`, hour(2))
	seedLegionObservation(t, database, "INFRA", key, legion.ClaimFieldPrefix+"implementer", `"working"`, hour(2))
	seedLegionObservation(t, database, "INFRA", legion.AdmissionKey, legion.FieldAdmission, `{"cap": 2, "active": ["INFRA-1"], "waiting": [], "blocked": []}`, hour(2))
	// A row repeating the value, which the intake never writes but another writer may: it moves
	// the row's observed_at and leaves the moment the phase began.
	seedLegionObservation(t, database, "INFRA", key, legion.FieldPhase, `"implementing"`, hour(3))
	seedLegionRead(t, database, "INFRA", hour(3), "")
	var observedAt, changedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select observed_at, changed_at from legion_current where project = 'INFRA' and issue_key = $1 and field = $2
	`, key, legion.FieldPhase).Scan(&observedAt, &changedAt); err != nil {
		t.Fatalf("read INFRA-1's phase row: %v", err)
	}
	if !observedAt.Equal(hour(3)) || !changedAt.Equal(hour(2)) {
		t.Fatalf("INFRA-1's phase row observed at %s, changed at %s, want hour 3 and hour 2", observedAt, changedAt)
	}

	for _, version := range []string{"/api/v1", "/api/v2"} {
		response := dispatchRequest(t, handler, http.MethodGet, version+"/projects/INFRA/legion/board", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s board: status=%d body=%s", version, response.Code, response.Body.String())
		}
		for _, empty := range []string{`"segments":[]`, `"stages":[]`, `"stage_stats":[]`, `"type_summaries":[]`} {
			if !strings.Contains(response.Body.String(), empty) {
				t.Errorf("%s board: the body holds no %s: %s", version, empty, response.Body.String())
			}
		}
		board := decodeBody[legionBoardResponse](t, response)
		card := legionCard(t, board, key)
		if card.Phase != legion.PhaseImplementing || card.Slot == nil || *card.Slot != 0 ||
			strings.Join(card.Roles, ",") != "implementer" || card.PhaseSince == nil || !card.PhaseSince.Equal(changedAt) {
			t.Errorf("%s board: card %+v, want implementing, slot 0, the implementer in a turn and phase_since %s (changed_at)", version, card, changedAt)
		}
		if keys := legionColumnKeys(t, board, legion.ColumnImplementing); strings.Join(keys, ",") != key {
			t.Errorf("%s board: the implementing column holds %v, want %s", version, keys, key)
		}
		numbers := board.Telemetry
		if numbers.State != telemetryNotConfigured || numbers.Note == nil || *numbers.Note != "telemetry not configured" {
			t.Errorf("%s board: telemetry state %q note %v, want not_configured and \"telemetry not configured\"", version, numbers.State, numbers.Note)
		}
		if len(numbers.Segments)+len(numbers.Stages)+len(numbers.StageStats)+len(numbers.TypeSummaries) != 0 {
			t.Errorf("%s board: telemetry holds numbers %+v, want none without a reader", version, numbers)
		}
		if !numbers.Window.To.Equal(board.ComputedAt) || !numbers.Window.From.Equal(board.ComputedAt.AddDate(0, 0, -legionBoardTelemetryDays)) {
			t.Errorf("%s board: window %+v, want the seven days up to computed_at %s", version, numbers.Window, board.ComputedAt)
		}
	}
}

// TestALimitedMemberIsRefusedAHiddenProjectsBoardAtBothDoors: a restricted member named on INFRA
// alone reads INFRA's board and is answered 404 PROJECT_NOT_FOUND for VAULT's, a private project
// that names them nowhere, at both versions of the route, as every other read of a hidden project
// is answered; and a live legion view of VAULT, held to the projects the same resolution reads
// (subscribeLive's viewerOf), is refused with the same code, while one of INFRA is answered its
// snapshot. VAULT's owner reads its board.
func TestALimitedMemberIsRefusedAHiddenProjectsBoardAtBothDoors(t *testing.T) {
	t.Parallel()
	rig := newHubRig(t, nil)
	now := rig.clock.Now()
	seedLegionProjects(t, rig.handler, "INFRA", "VAULT")
	for _, project := range []string{"INFRA", "VAULT"} {
		nameLegionDaemon(t, rig.handler, project, "http://legion-"+strings.ToLower(project)+".internal:13370")
		seedLegionBoard(t, rig.database, project, now)
	}
	const bob = "bob@example.com"
	seedMember(t, rig.database, rig.deps, bob, "restricted", "INFRA")
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, rig.database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})

	for _, version := range []string{"/api/v1", "/api/v2"} {
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, version+"/projects/VAULT/legion/board", nil, bob)
		if answer := decodeBody[refusalAnswer](t, hidden); hidden.Code != http.StatusNotFound || answer.Code != "PROJECT_NOT_FOUND" {
			t.Errorf("bob's GET %s VAULT board: status=%d body=%s, want 404 PROJECT_NOT_FOUND", version, hidden.Code, hidden.Body.String())
		}
		for _, read := range []struct{ login, project string }{{bob, "INFRA"}, {"alice", "VAULT"}} {
			seen := dispatchRequest(t, rig.handler, http.MethodGet, version+"/projects/"+read.project+"/legion/board", nil, read.login)
			if seen.Code != http.StatusOK {
				t.Errorf("%s's GET %s %s board: status=%d body=%s, want 200", read.login, version, read.project, seen.Code, seen.Body.String())
			}
		}
	}

	caller := model.BrowserActor(bob)
	viewer, err := rig.hub.server.viewerOf(t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	conn := newFakeLiveConn()
	if rig.hub.Subscribe(conn, deliverySubscription{Sub: "vault", View: legionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was subscribed")
	}
	conn.refusal(t, "vault", "PROJECT_NOT_FOUND")
	if !rig.hub.Subscribe(conn, deliverySubscription{Sub: "infra", View: legionView("INFRA"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of INFRA's board was refused")
	}
	if snapshot := conn.snapshot(t, "infra"); snapshot.Sub != "infra" {
		t.Fatalf("bob's live view of INFRA's board answered %+v, want its snapshot", snapshot)
	}
}

// TestALegionBoardsSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt: a restricted member named on
// INFRA and on VAULT, a private project, holds a live view of VAULT's board. Their name is taken
// off VAULT's access list, which sends the page no frame of its own; the next record of VAULT's
// daemon moves the board, and its recompute reads the member's projects again before it answers
// them (recheckLegionSubs), so they are refused PROJECT_NOT_FOUND, as a fresh subscribe is, and
// sent no frame of the board's new state. Control: drop holdLegionSubsLocked's call from recompute
// and the member is sent the board's delta in place of the refusal.
func TestALegionBoardsSubscriberWhoLosesItsProjectIsSentNothingMoreOfIt(t *testing.T) {
	t.Parallel()
	rig := newStillHubRig(t, nil)
	seedLegionProjects(t, rig.handler, "INFRA", "VAULT")
	for _, project := range []string{"INFRA", "VAULT"} {
		nameLegionDaemon(t, rig.handler, project, "http://legion-"+strings.ToLower(project)+".internal:13370")
		seedLegionBoard(t, rig.database, project, rig.clock.Now())
	}
	const bob = "bob@example.com"
	seedMember(t, rig.database, rig.deps, bob, "restricted", "INFRA")
	seedMember(t, rig.database, rig.deps, bob, "restricted", "VAULT")
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, rig.database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	caller := model.BrowserActor(bob)
	viewer, err := rig.hub.server.viewerOf(t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	if !slices.Contains(viewer.Sees, "VAULT") {
		t.Fatalf("bob sees %v, want VAULT among them before the removal", viewer.Sees)
	}
	conn := newFakeLiveConn()
	if !rig.hub.Subscribe(conn, deliverySubscription{Sub: "vault", View: legionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was refused while bob sees VAULT")
	}
	conn.snapshot(t, "vault")
	// The listener's first connection and the relay's feed each mark the board; both recomputes
	// run before the removal, so the board is marked below by the daemon's record alone.
	rig.waitFor(t, 0, "the listener's first connection", noteIs("connected"))
	rig.settlePastQuiet(t)

	accessWrite(t, rig.database, "take bob off VAULT's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, "VAULT", access.PrincipalPerson, bob, by)
		return err
	})
	now := rig.clock.Now()
	seedLegionObservation(t, rig.database, "VAULT", "VAULT-4", legion.FieldPhase, `"reviewing"`, now)
	seedLegionRead(t, rig.database, "VAULT", now, "")
	notifyChannel(t, rig.database, legion.StateChannel, "VAULT")
	rig.clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(viewQuiet))
	rig.clock.Advance(viewQuiet)
	conn.refusal(t, "vault", "PROJECT_NOT_FOUND")
	conn.empty(t, "the refusal of a subscriber who lost VAULT")
}

// TestASubscriberWhoJoinsALegionBoardWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead: alice's
// live view of VAULT's board recomputes after a record of VAULT's daemon; the recompute is held at
// its begin, after it took the subs whose callers' projects it reads. Bob, a restricted member
// named on VAULT, subscribes to the same view while it is held, and is then taken off VAULT's
// access list. Released, the recompute answers alice its delta and Bob nothing, since it read
// nothing of his projects, and marks the view again; the next recompute reads them and refuses him
// PROJECT_NOT_FOUND, so he is sent no frame of VAULT's board. Control: answer every sub of the view
// from the recompute (sendLocked in place of sendCheckedLocked) and Bob is sent the board's snapshot
// before his refusal.
func TestASubscriberWhoJoinsALegionBoardWhileItRecomputesIsAnsweredOnlyOnceItsAccessIsRead(t *testing.T) {
	t.Parallel()
	spec, refusal := parseDeliveryLiveView(legionView("VAULT"))
	if refusal == nil {
		refusal = spec.seenBy([]string{"VAULT"})
	}
	if refusal != nil {
		t.Fatalf("read the legion view of VAULT: %+v", refusal)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	rig := newStillHubRig(t, func(hub *deliveryHub) {
		observe := hub.observe
		hub.observe = func(note deliveryHubNote) {
			observe(note)
			if note.what == "recompute begin" && note.view == spec.key && armed.CompareAndSwap(true, false) {
				close(reached)
				<-release
			}
		}
	})
	seedLegionProjects(t, rig.handler, "VAULT")
	nameLegionDaemon(t, rig.handler, "VAULT", "http://legion-vault.internal:13370")
	seedLegionBoard(t, rig.database, "VAULT", rig.clock.Now())
	const bob = "bob@example.com"
	seedMember(t, rig.database, rig.deps, bob, "restricted", "VAULT")
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, rig.database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	caller := model.BrowserActor(bob)
	viewer, err := rig.hub.server.viewerOf(t.Context(), caller)
	if err != nil {
		t.Fatalf("read the projects bob sees: %v", err)
	}
	if !slices.Equal(viewer.Sees, []string{"VAULT"}) {
		t.Fatalf("bob sees %v, want VAULT alone, so his view is alice's", viewer.Sees)
	}

	held := newFakeLiveConn()
	rig.hub.Subscribe(held, subscribeFrame("a", legionView("VAULT")))
	held.snapshot(t, "a")
	rig.waitFor(t, 0, "the listener's first connection", noteIs("connected"))
	rig.settlePastQuiet(t)

	armed.Store(true)
	now := rig.clock.Now()
	seedLegionObservation(t, rig.database, "VAULT", "VAULT-4", legion.FieldPhase, `"reviewing"`, now)
	seedLegionRead(t, rig.database, "VAULT", now, "")
	notifyChannel(t, rig.database, legion.StateChannel, "VAULT")
	rig.clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", now.Add(viewQuiet))
	rig.clock.Advance(viewQuiet)
	select {
	case <-reached:
	case <-time.After(time.Minute):
		t.Fatal("the board's recompute never began")
	}

	joined := newFakeLiveConn()
	if !rig.hub.Subscribe(joined, deliverySubscription{Sub: "b", View: legionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("bob's live view of VAULT's board was refused while bob sees VAULT")
	}
	accessWrite(t, rig.database, "take bob off VAULT's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, "VAULT", access.PrincipalPerson, bob, by)
		return err
	})
	close(release)

	held.delta(t, "a")
	joined.refusal(t, "b", "PROJECT_NOT_FOUND")
	joined.empty(t, "the refusal of a subscriber who lost VAULT while the board recomputed")
}

// TestALegionBoardRechecksASubscriberWhoJoinsWhileItRecomputes: the review's reproduction of the
// late subscriber, kept as it was written: Bob subscribes to VAULT's board while its recompute is
// paused at its begin, loses VAULT, and is refused once the recompute is released.
//
//nolint:paralleltest // it holds the hub's recompute through its observe hook, which a parallel test's hub reads would share.
func TestALegionBoardRechecksASubscriberWhoJoinsWhileItRecomputes(t *testing.T) {
	reading, release := make(chan struct{}), make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var hold sync.Once
	rig := newStillHubRig(t, func(hub *deliveryHub) {
		observe := hub.observe
		hub.observe = func(note deliveryHubNote) {
			observe(note)
			if note.what == "recompute begin" && strings.HasPrefix(note.view, legionBoardView+"|") {
				hold.Do(func() {
					close(reading)
					select {
					case <-release:
					case <-hub.lifetime.Done():
					}
				})
			}
		}
	})
	testcleanup.Add(t, releaseOnce)
	seedLegionProjects(t, rig.handler, "INFRA", "VAULT")
	nameLegionDaemon(t, rig.handler, "VAULT", "http://legion.example.invalid:13370")
	seedLegionBoard(t, rig.database, "VAULT", rig.clock.Now())
	const bob = "bob@example.com"
	seedMember(t, rig.database, rig.deps, bob, "restricted", "INFRA")
	seedMember(t, rig.database, rig.deps, bob, "restricted", "VAULT")
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, rig.database, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	alice, err := rig.hub.server.viewerOf(t.Context(), model.BrowserActor("alice"))
	if err != nil {
		t.Fatal(err)
	}
	warm := newFakeLiveConn()
	rig.hub.Subscribe(warm, deliverySubscription{Sub: "a", View: legionView("VAULT"), Visible: alice.Sees, Caller: model.BrowserActor("alice")})
	select {
	case <-reading:
	case <-t.Context().Done():
		t.Fatal("recompute never began")
	}
	caller := model.BrowserActor(bob)
	viewer, err := rig.hub.server.viewerOf(t.Context(), caller)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(viewer.Sees, alice.Sees) {
		t.Fatalf("viewer sets differ: bob %v alice %v", viewer.Sees, alice.Sees)
	}
	conn := newFakeLiveConn()
	if !rig.hub.Subscribe(conn, deliverySubscription{Sub: "b", View: legionView("VAULT"), Visible: viewer.Sees, Caller: caller}) {
		t.Fatal("initial subscription refused")
	}
	accessWrite(t, rig.database, "revoke bob before the board and access reads", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, "VAULT", access.PrincipalPerson, bob, by)
		return err
	})
	viewer, err = rig.hub.server.viewerOf(t.Context(), caller)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(viewer.Sees, "VAULT") {
		t.Fatal("VAULT still visible")
	}
	releaseOnce()
	conn.refusal(t, "b", "PROJECT_NOT_FOUND")
}

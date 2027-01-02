package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const fenceRole = "legion-infra-infra-1-implementer"

var errMarkerRefused = errors.New("the stream refused the holder marker")

type gatedHolderMarkers struct {
	client *bus.Client
	off    atomic.Bool
	fails  atomic.Bool
}

func (m *gatedHolderMarkers) ReadHolderFence(ctx context.Context, role string) (bus.HolderFence, error) {
	if m.off.Load() {
		return bus.HolderFence{Subject: bus.HolderFenceSubject(role)}, nil
	}
	return m.client.ReadHolderFence(ctx, role)
}

func (m *gatedHolderMarkers) WriteHolderMarker(ctx context.Context, move bus.HolderMove, after uint64) (uint64, error) {
	switch {
	case m.fails.Load():
		return 0, errMarkerRefused
	case m.off.Load():
		return 0, nil
	}
	return m.client.WriteHolderMarker(ctx, move, after)
}

type fenceRig struct {
	*senderLimitRig
	client  *bus.Client
	markers *gatedHolderMarkers
	caller  ciphertoken.Caller
}

func newFenceRig(t *testing.T) *fenceRig {
	t.Helper()
	client := setupPublishTestClient(t)
	markers := &gatedHolderMarkers{client: client}
	return &fenceRig{
		senderLimitRig: newSenderLimitRigOn(t, client, testnats.URL(t), store.WithHolderMarkers(markers)),
		client:         client,
		markers:        markers,
		caller: ciphertoken.Caller{Session: ciphertoken.LegionDaemonSessionPrefix + "INFRA", ProjectScope: ciphertoken.ProjectScopeNamed,
			Projects: []string{"INFRA"}, LegionStatus: true},
	}
}

func (rig *fenceRig) ready(t *testing.T, sessionID string) {
	t.Helper()
	rig.register(t, sessionID, nil)
	rig.live(t, sessionID, nil)
}

func (rig *fenceRig) claim(t *testing.T, sessionID string) {
	t.Helper()
	if _, _, err := rig.deps.registry.SetRole(sessionID, "test-machine", fenceRole, false); err != nil {
		t.Fatalf("%s claims %s: %v", sessionID, fenceRole, err)
	}
}

func (rig *fenceRig) hold(t *testing.T, sessionID string) {
	t.Helper()
	rig.ready(t, sessionID)
	rig.claim(t, sessionID)
}

func fenceReviewKey(id int) string {
	return fmt.Sprintf("legion-review:INFRA:%d:%d", id, time.Now().UnixMicro())
}

type fenceReviewAnswer struct {
	status    int
	raw       string
	Reason    string `json:"reason"`
	Recipient string `json:"recipient"`
}

func (rig *fenceRig) review(t *testing.T, target, key string) fenceReviewAnswer {
	t.Helper()
	req := rig.sendRequestFrom(t, rig.caller.Session, target, map[string]any{"idempotency_key": key, "connected_only": true, "handoff": false, "role": fenceRole})
	req.URL.Path = listenerwire.ReviewSendPath
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, req.WithContext(withBrokerCaller(req.Context(), rig.caller)))
	answer := fenceReviewAnswer{status: recorder.Code, raw: recorder.Body.String()}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the review send's answer %d %s: %v", answer.status, answer.raw, err)
	}
	return answer
}

func (a fenceReviewAnswer) require(t *testing.T, what string, status int, reason string) {
	t.Helper()
	if a.status != status || a.Reason != reason {
		t.Fatalf("%s answered %d %s, want %d with reason %q", what, a.status, a.raw, status, reason)
	}
}

func (rig *fenceRig) accepted(t *testing.T, target, key string) bool {
	t.Helper()
	data, err := json.Marshal(map[string]string{"target_session": target, "idempotency_key": key})
	if err != nil {
		t.Fatal(err)
	}
	req := postJSON(listenerwire.ResolveReviewSendPath, string(data))
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, req.WithContext(withBrokerCaller(req.Context(), rig.caller)))
	var got struct{ Accepted *bool }
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &got) != nil || got.Accepted == nil {
		t.Fatalf("resolve the review send of %s to %s answered %d %s, want 200 naming accepted", key, target, recorder.Code, recorder.Body)
	}
	return *got.Accepted
}

func (rig *fenceRig) copies(t *testing.T, sessionID string) uint64 {
	t.Helper()
	return rig.storedOn(t, contracts.LegacyAgentSubject(sessionID))
}

func (rig *fenceRig) fence(t *testing.T) bus.HolderFence {
	t.Helper()
	fence, err := rig.client.ReadHolderFence(testwait.Context(t), fenceRole)
	if err != nil {
		t.Fatalf("read role %s's fence: %v", fenceRole, err)
	}
	return fence
}

func (rig *fenceRig) holder(t *testing.T) string {
	t.Helper()
	claim, err := rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), fenceRole)
	if err != nil {
		t.Fatalf("read role %s's claim: %v", fenceRole, err)
	}
	return claim.HolderSessionID
}

func (rig *fenceRig) moveAfterLookup(t *testing.T, to string) *atomic.Int32 {
	t.Helper()
	var moves atomic.Int32
	rig.deps.afterReviewHolderLookup = func(string) {
		if moves.Add(1) == 1 {
			rig.claim(t, to)
		}
	}
	return &moves
}

func (rig *fenceRig) markGhost(t *testing.T, previous, ghost string, giveUpAt time.Time) {
	t.Helper()
	fence := rig.fence(t)
	now := time.Now().UnixMilli()
	if _, err := rig.client.WriteHolderMarker(testwait.Context(t), bus.HolderMove{Role: fenceRole, Previous: previous, Next: ghost, MovedAt: now, GiveUpAt: giveUpAt.UnixMilli()}, fence.Sequence); err != nil {
		t.Fatalf("store the marker of a claim by %s that never lands: %v", ghost, err)
	}
}

func TestAReviewSendAfterTheHolderMovedReachesTheNewHolderAlone(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const former, current = "ses_fence_moved_former", "ses_fence_moved_current"
	rig.hold(t, former)
	rig.hold(t, current)
	if fence := rig.fence(t); fence.Sequence == 0 || fence.Next != current {
		t.Fatalf("role %s's fence after %s's claim is %+v, want a marker naming %s", fenceRole, current, fence, current)
	}

	key := fenceReviewKey(7101)
	rig.review(t, former, key).require(t, "the review send to the former holder", http.StatusConflict, "")
	rig.review(t, current, key).require(t, "the review send to the current holder", http.StatusOK, "")

	if n := rig.copies(t, former); n != 0 {
		t.Errorf("the former holder's subject holds %d copies, want none", n)
	}
	if n := rig.copies(t, current); n != 1 {
		t.Errorf("the current holder's subject holds %d copies, want one", n)
	}
}

func TestAReviewSendWhoseHolderMovesAfterTheLookupStoresNothingAndIsSentOnceToTheNewHolder(t *testing.T) {
	t.Parallel()
	for name, marked := range map[string]bool{
		"the role had a marker before the lookup":  true,
		"the role had no marker before the lookup": false,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newFenceRig(t)
			const former, current = "ses_fence_race_former", "ses_fence_race_current"
			rig.markers.off.Store(!marked)
			rig.hold(t, former)
			rig.markers.off.Store(false)
			rig.ready(t, current)
			if fence := rig.fence(t); (fence.Sequence != 0) != marked {
				t.Fatalf("role %s's fence before the send is %+v, want a marker there %t", fenceRole, fence, marked)
			}
			moves := rig.moveAfterLookup(t, current)

			key := fenceReviewKey(7102)
			rig.review(t, former, key).require(t, "the review send whose holder moved after its lookup", http.StatusConflict, listenerwire.ReviewSendHolderMoved)

			if moves.Load() != 1 || rig.holder(t) != current {
				t.Fatalf("the holder moved %d times and role %s is held by %q, want one move to %s", moves.Load(), fenceRole, rig.holder(t), current)
			}
			if n := rig.copies(t, former); n != 0 {
				t.Fatalf("the former holder's subject holds %d copies after the refused send, want none", n)
			}
			if rig.accepted(t, former, key) {
				t.Fatal("the review send refused as holder_moved resolves as accepted for the former holder")
			}
			rig.review(t, current, key).require(t, "the review send to the new holder", http.StatusOK, "")
			rig.review(t, current, key).require(t, "the repeated review send to the new holder", http.StatusOK, "")
			if n := rig.copies(t, current); n != 1 {
				t.Fatalf("the new holder's subject holds %d copies, want exactly one", n)
			}
			if n := rig.copies(t, former); n != 0 {
				t.Fatalf("the former holder's subject holds %d copies, want none", n)
			}
		})
	}
}

func TestAnAcceptedReviewSendIsNeitherStoredAgainNorMovedWhenTheHolderMovesAfterIt(t *testing.T) {
	t.Parallel()
	for name, late := range map[string]bool{
		"the holder moves before the repeat":                         false,
		"the holder moves between the repeat's lookup and its store": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newFenceRig(t)
			const former, current = "ses_fence_accepted_former", "ses_fence_accepted_current"
			rig.hold(t, former)
			rig.ready(t, current)
			key := fenceReviewKey(7103)
			rig.review(t, former, key).require(t, "the first review send", http.StatusOK, "")

			if late {
				rig.moveAfterLookup(t, current)
				rig.review(t, former, key).require(t, "the repeat whose holder moved after its lookup", http.StatusConflict, listenerwire.ReviewSendHolderMoved)
			} else {
				rig.claim(t, current)
				rig.review(t, former, key).require(t, "the repeat after the holder moved", http.StatusConflict, "")
			}

			if rig.holder(t) != current {
				t.Fatalf("role %s is held by %q, want %s", fenceRole, rig.holder(t), current)
			}
			if !rig.accepted(t, former, key) {
				t.Fatal("the stored review send does not resolve as accepted")
			}
			if n := rig.copies(t, former); n != 1 {
				t.Fatalf("the former holder's subject holds %d copies, want the one first stored", n)
			}
			if n := rig.copies(t, current); n != 0 {
				t.Fatalf("the new holder's subject holds %d copies, want none", n)
			}
		})
	}
}

func TestAHolderMarkerThatDoesNotStoreLeavesTheRoleToItsHolder(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const holder, claimant = "ses_fence_unmarked_holder", "ses_fence_unmarked_claimant"
	rig.hold(t, holder)
	rig.ready(t, claimant)
	before := rig.fence(t)
	rig.markers.fails.Store(true)

	claimed := postRoleClaim(rig.mux, claimant, fenceRole, "", false)
	released := httptest.NewRecorder()
	rig.mux.ServeHTTP(released, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+holder, nil))

	for what, recorder := range map[string]*httptest.ResponseRecorder{"the claim": claimed, "the release": released} {
		var answer listenerwire.APIError
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusServiceUnavailable ||
			answer.Code != listenerwire.CodeRoleClaimNotWritten || recorder.Header().Get("Retry-After") != "1" {
			t.Errorf("%s whose marker did not store answered %d %s (%v), want 503 with code %s", what, recorder.Code, recorder.Body, err, listenerwire.CodeRoleClaimNotWritten)
		}
	}
	if got := rig.holder(t); got != holder {
		t.Fatalf("role %s is held by %q after the refused writes, want %s", fenceRole, got, holder)
	}
	if after := rig.fence(t); after != before {
		t.Fatalf("role %s's fence moved from %+v to %+v, want it unchanged", fenceRole, before, after)
	}
	rig.markers.fails.Store(false)
	rig.review(t, holder, fenceReviewKey(7104)).require(t, "the review send to the holder that kept the role", http.StatusOK, "")
}

func TestAClaimAndAReleaseThroughTheListenerEachStoreAHolderMarker(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const holder, claimant = "ses_fence_routed_holder", "ses_fence_routed_claimant"
	rig.hold(t, holder)
	rig.ready(t, claimant)
	first := rig.fence(t)

	grantRoleClaim(t, rig.mux, claimant, fenceRole, "", false)
	claimed := rig.fence(t)
	released := httptest.NewRecorder()
	rig.mux.ServeHTTP(released, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+claimant, nil))
	if released.Code != http.StatusNoContent {
		t.Fatalf("the release of %s answered %d %s, want 204", claimant, released.Code, released.Body)
	}
	freed := rig.fence(t)

	if claimed.Sequence <= first.Sequence || claimed.Next != claimant {
		t.Errorf("the fence after the claim through the listener is %+v, want a marker past %d naming %s", claimed, first.Sequence, claimant)
	}
	if freed.Sequence <= claimed.Sequence || freed.Next != "" || rig.holder(t) != "" {
		t.Errorf("the fence after the release is %+v with holder %q, want a marker past %d naming no one", freed, rig.holder(t), claimed.Sequence)
	}
}

func TestAReviewSendRefusesAHolderWhoseMarkerNamesAClaimStillInFlight(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const holder, ghost = "ses_fence_inflight_holder", "ses_fence_inflight_ghost"
	rig.hold(t, holder)
	rig.markGhost(t, holder, ghost, time.Now().Add(time.Hour))

	rig.review(t, holder, fenceReviewKey(7105)).require(t, "the review send while a claim's marker is in flight", http.StatusConflict, listenerwire.ReviewSendHolderMoved)

	if n := rig.copies(t, holder); n != 0 {
		t.Fatalf("the holder's subject holds %d copies while a newer claim's marker stands, want none", n)
	}
}

func TestAReviewSendSettlesAMarkerWhoseClaimGaveUpAndReachesTheHolder(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const holder, ghost = "ses_fence_gaveup_holder", "ses_fence_gaveup_ghost"
	rig.hold(t, holder)
	rig.markGhost(t, holder, ghost, time.Now().Add(-time.Second))
	stale := rig.fence(t)

	rig.review(t, holder, fenceReviewKey(7106)).require(t, "the review send past the in-flight claim's give-up time", http.StatusOK, "")

	if settled := rig.fence(t); settled.Sequence <= stale.Sequence || settled.Next != holder {
		t.Fatalf("the fence after the send is %+v, want a settling marker past %d naming %s", settled, stale.Sequence, holder)
	}
	if n := rig.copies(t, holder); n != 1 {
		t.Fatalf("the holder's subject holds %d copies, want one", n)
	}
}

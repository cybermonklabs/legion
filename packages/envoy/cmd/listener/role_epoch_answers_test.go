// The holder epoch on the role answers (inventory I-A of INFRA-7348's plan): each answer that
// names a holder carries holder_epoch, the epoch of the claim it names as the role bucket stream's
// leader holds it, and each answer that names no holder, or a claim that carries no epoch, carries
// no holder_epoch key at all. The role read's 200 and its 404 for a lapsed holder also carry
// claimed_at, the moment of the grant that wrote the claim they name, which a renewal leaves as it
// was and a grant sets. A claim whose epoch is ahead of the clock outlasts its claim's budget and
// is answered as contention, writing nothing.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// epochAnswerRig is one listener's /v1 routes over the package's shared server, with every store
// the role routes and the publish route read open as main opens them (withPublishRoute), and the
// routes' log, shown when the row fails.
type epochAnswerRig struct {
	client   *bus.Client
	registry *store.Registry
	sessions *session.SessionRegistry
	deps     *listenerDeps
	routes   *http.ServeMux
}

func newEpochAnswerRig(t *testing.T) *epochAnswerRig {
	t.Helper()
	registry, sessions := setupSessionsTest(t, nil, nil)
	client := setupPublishTestClient(t)
	deps := withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions})
	routes := http.NewServeMux()
	registerV1Routes(routes, deps, "test-machine", epochRouteLogger(t))
	return &epochAnswerRig{client: client, registry: registry, sessions: sessions, deps: deps, routes: routes}
}

// epochRouteLogger is a routes' logger whose lines the test shows when it fails.
func epochRouteLogger(t *testing.T) *logging.Logger {
	t.Helper()
	logs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("route log:\n%s", logs.String())
		}
	})
	return logging.NewWithWriter("test", logs)
}

// serve sends one request through the rig's routes and answers it.
func (r *epochAnswerRig) serve(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	return serveEpochRoute(t, r.routes, method, path, body)
}

func serveEpochRoute(t *testing.T, routes http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	routes.ServeHTTP(recorder, httptest.NewRequest(method, path, strings.NewReader(body)))
	t.Logf("%s %s %s answered %d (Retry-After %q): %s", method, path, body, recorder.Code, recorder.Header().Get("Retry-After"), strings.TrimSpace(recorder.Body.String()))
	return recorder
}

// live registers sessionID live in the rig's session registry, as its plugin's registration
// leaves it.
func (r *epochAnswerRig) live(t *testing.T, sessionID string) {
	t.Helper()
	if err := r.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

// answerHolderEpoch is the holder_epoch key of answer's JSON body (frameHolderEpoch): its value,
// and whether the body carries the key at all, which an answer that names no holder must not.
func answerHolderEpoch(t *testing.T, answer *httptest.ResponseRecorder) (uint64, bool) {
	t.Helper()
	return frameHolderEpoch(t, "the answer", answer.Body.Bytes())
}

// requireAnswerHolderEpoch fails the row unless answer carries holder_epoch want, the epoch of the
// claim the answer names. A want of 0 is a claim that carries no epoch, which no grant of this
// build writes, so the row would test nothing.
func requireAnswerHolderEpoch(t *testing.T, what string, answer *httptest.ResponseRecorder, want uint64) {
	t.Helper()
	if want == 0 {
		t.Fatalf("UNKNOWN: the claim %s names carries no epoch, so the row tests nothing", what)
	}
	if got, carried := answerHolderEpoch(t, answer); !carried || got != want {
		t.Fatalf("%s answered %d %s: holder_epoch %d (carried %t), want %d, the epoch of the claim it names as the role bucket stream's leader holds it",
			what, answer.Code, strings.TrimSpace(answer.Body.String()), got, carried, want)
	}
}

// requireNoHolderEpoch fails the row unless answer carries no holder_epoch key at all.
func requireNoHolderEpoch(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if got, carried := answerHolderEpoch(t, answer); carried {
		t.Fatalf("%s answered %d %s: holder_epoch %d, want no holder_epoch key: the answer names no holder whose claim carries an epoch",
			what, answer.Code, strings.TrimSpace(answer.Body.String()), got)
	}
}

// answerClaimedAt is the claimed_at key of answer's JSON body: its value, the moment in
// milliseconds since 1970-01-01T00:00:00Z of the grant that wrote the claim the answer names, and
// whether the body carries the key at all, which an answer that names no holder must not. A value
// that is no positive integer fails the row: a grant's moment is a clock reading, never 0.
func answerClaimedAt(t *testing.T, answer *httptest.ResponseRecorder) (int64, bool) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(answer.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode the answer %s: %v", answer.Body.String(), err)
	}
	raw, carried := fields["claimed_at"]
	if !carried {
		return 0, false
	}
	var claimedAt int64
	if err := json.Unmarshal(raw, &claimedAt); err != nil || claimedAt <= 0 {
		t.Fatalf("the answer carries claimed_at %s, which is no positive integer of milliseconds (%v): %s", raw, err, answer.Body.String())
	}
	return claimedAt, true
}

// requireAnswerClaimedAt fails the row unless answer carries claimed_at want, the moment of the
// grant that wrote the claim the answer names (store.RoleClaim.ClaimedAt). A want of 0 is a claim
// that carries no moment, which no grant writes, so the row would test nothing.
func requireAnswerClaimedAt(t *testing.T, what string, answer *httptest.ResponseRecorder, want int64) {
	t.Helper()
	if want == 0 {
		t.Fatalf("UNKNOWN: the claim %s names carries no claimed_at, so the row tests nothing", what)
	}
	if got, carried := answerClaimedAt(t, answer); !carried || got != want {
		t.Fatalf("%s answered %d %s: claimed_at %d (carried %t), want %d, the moment of the grant that wrote the claim it names as the role bucket stream's leader holds it",
			what, answer.Code, strings.TrimSpace(answer.Body.String()), got, carried, want)
	}
}

// requireNoClaimedAt fails the row unless answer carries no claimed_at key at all.
func requireNoClaimedAt(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if got, carried := answerClaimedAt(t, answer); carried {
		t.Fatalf("%s answered %d %s: claimed_at %d, want no claimed_at key: the answer names no claim",
			what, answer.Code, strings.TrimSpace(answer.Body.String()), got)
	}
}

// epochConflict is the body of a 409 of POST /v1/roles/set, as a client decodes it.
type epochConflict struct {
	Error         string  `json:"error"`
	Role          string  `json:"role"`
	Holder        string  `json:"holder"`
	ClaimRevision *uint64 `json:"claim_revision"`
}

func decodeEpochConflict(t *testing.T, answer *httptest.ResponseRecorder) epochConflict {
	t.Helper()
	var conflict epochConflict
	if err := json.Unmarshal(answer.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("decode the 409 %s: %v", answer.Body.String(), err)
	}
	return conflict
}

// requireMismatchNames fails the row unless answer is the revision mismatch's 409 for role naming
// standing, its holder, its revision and its epoch.
func requireMismatchNames(t *testing.T, what string, answer *httptest.ResponseRecorder, role string, standing store.RoleClaim) {
	t.Helper()
	conflict := decodeEpochConflict(t, answer)
	if answer.Code != http.StatusConflict || conflict.Role != role || conflict.Holder != standing.HolderSessionID ||
		conflict.ClaimRevision == nil || *conflict.ClaimRevision != standing.Revision {
		t.Fatalf("%s answered %d %s, want the revision mismatch's 409 naming %s's holder %s at claim revision %d",
			what, answer.Code, strings.TrimSpace(answer.Body.String()), role, standing.HolderSessionID, standing.Revision)
	}
	requireAnswerHolderEpoch(t, what, answer, standing.HolderEpoch())
}

// epochClusterRig is one listener's role routes over a three-server cluster
// (testnats.StartCluster) whose role bucket keeps three copies: the bucket stream's leader is one
// member, and a direct get is the read a copy one write behind can answer, which a row holds at a
// record (holdRoleCopyBehind) while it reads the leader through the same registry.
type epochClusterRig struct {
	registry *store.Registry
	deps     *listenerDeps
	routes   *http.ServeMux
}

func newEpochClusterRig(t *testing.T) *epochClusterRig {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect the listener to the cluster: %v", err)
	}
	t.Cleanup(client.Close)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(3))
	if err != nil {
		t.Fatalf("open the listener's registry on the cluster: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(3), session.WithSessionClock(clocktest.New(time.Now()).Now))
	if err != nil {
		t.Fatalf("open the listener's session registry on the cluster: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	waitForSessions(t, sessions)
	testnats.AwaitStreamCopies(t, cluster.JetStream(t), "KV_"+bus.RoleClaimBucket, 3)
	deps := withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions})
	routes := http.NewServeMux()
	registerV1Routes(routes, deps, "test-machine", epochRouteLogger(t))
	return &epochClusterRig{registry: registry, deps: deps, routes: routes}
}

// grantThenAnother is the role bucket with another listener's grant of role landing once, just
// after the first update of role whose record names claimant has landed: after the grant the
// claim route made and before that route's answer. It keeps the record the claimant's update
// wrote. Every other call is the bucket's own.
type grantThenAnother struct {
	natsgo.KeyValue
	role, claimant string
	then           func()
	wrote          atomic.Pointer[[]byte]
}

func (kv *grantThenAnother) Update(key string, value []byte, last uint64) (uint64, error) {
	revision, err := kv.KeyValue.Update(key, value, last)
	if err != nil || key != kv.role {
		return revision, err
	}
	if claim, decodeErr := store.DecodeRoleClaim(value); decodeErr == nil && claim.HolderSessionID == kv.claimant {
		written := slices.Clone(value)
		if kv.wrote.CompareAndSwap(nil, &written) {
			kv.then()
		}
	}
	return revision, err
}

// requireRoleReadClaimedAt reads GET /v1/roles/<role> through the rig's routes, after step, and
// fails the row unless it answers the 200 of a live holder (live) or the 404 holder_lapsed of a
// lapsed one naming claim's holder at claim's revision, and carries claim's claimed_at. claim is
// role's claim as the role bucket stream's leader holds it once step has landed.
func (r *epochAnswerRig) requireRoleReadClaimedAt(t *testing.T, step, role string, live bool, claim store.RoleClaim) {
	t.Helper()
	status, reason := http.StatusOK, ""
	if !live {
		status, reason = http.StatusNotFound, "holder_lapsed"
	}
	answer := r.serve(t, http.MethodGet, "/v1/roles/"+role, "")

	var named struct {
		Reason        string `json:"reason"`
		Holder        string `json:"holder"`
		ClaimRevision uint64 `json:"claim_revision"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &named); err != nil {
		t.Fatalf("decode %s: %v", answer.Body.String(), err)
	}
	if answer.Code != status || named.Reason != reason || named.Holder != claim.HolderSessionID || named.ClaimRevision != claim.Revision {
		t.Fatalf("GET /v1/roles/%s after %s answered %d %s, want %d (reason %q) naming %s at claim revision %d",
			role, step, answer.Code, strings.TrimSpace(answer.Body.String()), status, reason, claim.HolderSessionID, claim.Revision)
	}
	requireAnswerClaimedAt(t, "GET /v1/roles/"+role+" after "+step, answer, claim.ClaimedAt)
}

// renewEpochRole renews sessionID's claims through registry as a registration of instance's
// process renews them (store.Registry.RenewRoleClaims), over sessionID's interest record as the
// bucket holds it, and answers role's claim as the role bucket stream's leader then holds it. It
// fails the row as UNKNOWN unless the renewal wrote standing, the claim before it, at a later
// revision under the same grant and moment, renewed at a moment other than its claimed_at: a
// renewal stamped in the grant's own millisecond leaves renewed_at equal to claimed_at, and the
// row could not tell an answer that wrote one from an answer that wrote the other.
func renewEpochRole(t *testing.T, registry *store.Registry, sessionID, instance, role string, standing store.RoleClaim) store.RoleClaim {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, _, err := registry.RefreshAt(ctx, sessionID)
	if err != nil {
		t.Fatalf("read %s's interest record: %v", sessionID, err)
	}
	renewal, err := registry.RenewRoleClaims(ctx, sessionID, instance, record, nil)
	if err != nil || !slices.Contains(renewal.Renewed, role) {
		t.Fatalf("UNKNOWN: %s's renewal renewed %v (%v), not %s's claim, so the row tests nothing", sessionID, renewal.Renewed, err, role)
	}
	renewed := epochLeaderClaim(t, registry, role)
	if renewed.Revision <= standing.Revision || renewed.HolderSessionID != sessionID || renewed.GrantID != standing.GrantID ||
		renewed.ClaimedAt != standing.ClaimedAt || renewed.RenewedAt == renewed.ClaimedAt {
		t.Fatalf("UNKNOWN: after %s's renewal the leader holds %+v over %+v, not that grant renewed at a moment other than its claimed_at %d, so the row tests nothing",
			sessionID, renewed, standing, standing.ClaimedAt)
	}
	return renewed
}

// requireClaimedAtFollowsTheGrant is rows I-A14 (live) and I-A15: the role read of a claim the
// holder's grant wrote, then renewed, then the claim another session's grant wrote over it, each
// read once its step has landed. Both holders are registered live where live says, and
// registered nowhere, gone, where it does not. The grants and the renewal go through another
// listener's store on a clock the row moves (store.WithClock over a clocktest.Fake), so the
// renewal lands a millisecond past the grant, and the second grant a millisecond past that, with
// no sleep; the rig's routes read each claim as the role bucket stream's leader holds it.
func requireClaimedAtFollowsTheGrant(t *testing.T, live bool, holder, next, role string) {
	t.Helper()
	rig := newEpochAnswerRig(t)
	if live {
		rig.live(t, holder)
		rig.live(t, next)
	}
	stamps := clocktest.New(time.Now())
	other := openEpochListenerStore(t, rig.client, store.WithClock(stamps.Now))

	granted := mustGrantEpochRole(t, other, holder, holdingProcess, role)
	if granted.HolderSessionID != holder || granted.ClaimedAt != stamps.Now().UnixMilli() {
		t.Fatalf("UNKNOWN: the grant of %s left %+v, not a claim of %s claimed at the row's clock %d, so the row tests nothing", role, granted, holder, stamps.Now().UnixMilli())
	}
	rig.requireRoleReadClaimedAt(t, holder+"'s grant", role, live, granted)

	stamps.Advance(time.Millisecond)
	renewed := renewEpochRole(t, other, holder, holdingProcess, role, granted)
	rig.requireRoleReadClaimedAt(t, holder+"'s renewal", role, live, renewed)

	stamps.Advance(time.Millisecond)
	taken := mustGrantEpochRole(t, other, next, secondProcess, role)
	if taken.HolderSessionID != next || taken.ClaimedAt <= granted.ClaimedAt {
		t.Fatalf("UNKNOWN: %s's grant of %s left %+v, not a claim of %s claimed after %d, so the row tests nothing", next, role, taken, next, granted.ClaimedAt)
	}
	rig.requireRoleReadClaimedAt(t, next+"'s grant", role, live, taken)
}

// I-A, the role answers. Rows I-A1 to I-A8 and I-A13 name a holder, and each carries holder_epoch,
// the epoch of the claim it names as the role bucket stream's leader holds it
// (store.Registry.RoleClaimFromLeader). Rows I-A9 to I-A12 name no holder, or a claim that carries
// no epoch, and carry no holder_epoch key at all. Rows I-A14 and I-A15 are the role read's 200 and
// its 404 for a lapsed holder, and each carries claimed_at, the moment in milliseconds of the
// grant that wrote the claim it names as the leader holds it (store.RoleClaim.ClaimedAt): the
// holder's renewal leaves it as it was, though that renewal moved renewed_at past it, and another
// session's grant sets that claim's own, above the first. I-A9 carries no claimed_at key either.
func TestEveryRoleAnswerThatNamesAHolderCarriesItsEpoch(t *testing.T) {
	t.Parallel()

	t.Run("I-A1 the role read's 200 names its live holder and that claim's epoch", func(t *testing.T) {
		t.Parallel()
		const holder, role = "ses_epoch_read_live", "epoch-answer-live"
		rig := newEpochAnswerRig(t)
		rig.live(t, holder)
		want := mustGrantEpochRole(t, rig.registry, holder, holdingProcess, role)

		answer := rig.serve(t, http.MethodGet, "/v1/roles/"+role, "")

		var read listenerwire.RoleHolder
		if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode %s: %v", answer.Body.String(), err)
		}
		if answer.Code != http.StatusOK || read.Holder != holder || read.ClaimRevision != want.Revision {
			t.Fatalf("GET /v1/roles/%s answered %d %+v, want the 200 naming %s at claim revision %d", role, answer.Code, read, holder, want.Revision)
		}
		requireAnswerHolderEpoch(t, "GET /v1/roles/"+role, answer, want.HolderEpoch())
		if read.HolderEpoch != want.HolderEpoch() {
			t.Fatalf("listenerwire.RoleHolder decodes holder_epoch as %d, want %d", read.HolderEpoch, want.HolderEpoch())
		}
	})

	t.Run("I-A2 the role read's 404 for a lapsed holder names it and that claim's epoch", func(t *testing.T) {
		t.Parallel()
		const holder, role = "ses_epoch_read_gone", "epoch-answer-gone"
		rig := newEpochAnswerRig(t)
		// The holder registered nowhere: its session is gone, and its claim stands.
		want := mustGrantEpochRole(t, rig.registry, holder, holdingProcess, role)

		answer := rig.serve(t, http.MethodGet, "/v1/roles/"+role, "")

		var refusal listenerwire.RoleRefusal
		if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("decode %s: %v", answer.Body.String(), err)
		}
		if answer.Code != http.StatusNotFound || string(refusal.Reason) != "holder_lapsed" || refusal.Holder != holder || refusal.ClaimRevision != want.Revision {
			t.Fatalf("GET /v1/roles/%s answered %d %+v, want the 404 holder_lapsed naming %s at claim revision %d", role, answer.Code, refusal, holder, want.Revision)
		}
		requireAnswerHolderEpoch(t, "GET /v1/roles/"+role, answer, want.HolderEpoch())
		if refusal.HolderEpoch != want.HolderEpoch() {
			t.Fatalf("listenerwire.RoleRefusal decodes holder_epoch as %d, want %d", refusal.HolderEpoch, want.HolderEpoch())
		}
	})

	t.Run("I-A3 a role read that starts after a claim's answer names that claim while the direct copy still names the former holder", func(t *testing.T) {
		t.Parallel()
		const former, next = "ses_epoch_behind_read_former", "ses_epoch_behind_read_next"
		rig := newEpochClusterRig(t)
		claimRole(t, rig.deps, former, lostLaneRole)
		restore := holdRoleCopyBehind(t, rig.registry, lostLaneRole)
		defer restore()
		claimRole(t, rig.deps, next, lostLaneRole)
		// Control: a direct get of the claim answers the former holder's record, so a read of
		// that copy would name the former holder and its epoch.
		requireCopyBehind(t, rig.registry, former, next)
		want := epochLeaderClaim(t, rig.registry, lostLaneRole)

		answer := serveEpochRoute(t, rig.routes, http.MethodGet, "/v1/roles/"+lostLaneRole, "")

		var read listenerwire.RoleHolder
		if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode %s: %v", answer.Body.String(), err)
		}
		if answer.Code != http.StatusOK || read.Holder != next || read.ClaimRevision != want.Revision || read.HolderEpoch != want.HolderEpoch() {
			t.Fatalf("GET /v1/roles/%s once %s's claim was answered answered %d %+v, want the 200 naming %s at claim revision %d and epoch %d, the claim the leader holds",
				lostLaneRole, next, answer.Code, read, next, want.Revision, want.HolderEpoch())
		}
		requireAnswerHolderEpoch(t, "GET /v1/roles/"+lostLaneRole, answer, want.HolderEpoch())
	})

	t.Run("I-A4 the claim's 200 carries the epoch of the grant it made and not a later read", func(t *testing.T) {
		t.Parallel()
		const first, second, third, role = "ses_epoch_set_first", "ses_epoch_set_second", "ses_epoch_set_third", "epoch-answer-set"
		rig := newEpochAnswerRig(t)
		rig.live(t, first)
		rig.live(t, second)
		claimBody := func(sessionID string) string {
			return fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, sessionID, role, holdingProcess)
		}

		granted := rig.serve(t, http.MethodPost, "/v1/roles/set", claimBody(first))

		if granted.Code != http.StatusOK {
			t.Fatalf("%s's claim of %s answered %d, want 200", first, role, granted.Code)
		}
		requireAnswerHolderEpoch(t, first+"'s claim", granted, epochLeaderClaim(t, rig.registry, role).HolderEpoch())

		// A third claim, another listener's, lands once the second claim's grant has landed and
		// before the route answers it: an answer read off the bucket after the grant would name
		// the third claim's epoch.
		other := openEpochListenerStore(t, rig.client)
		landing := &grantThenAnother{KeyValue: registryRoleKV(t, rig.registry), role: role, claimant: second}
		landing.then = func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := grantEpochRole(ctx, other, third, secondProcess, role); err != nil {
				t.Errorf("land the third claim after the second claim's grant: %v", err)
			}
		}
		setRegistryRoleKV(t, rig.registry, landing)

		answer := rig.serve(t, http.MethodPost, "/v1/roles/set", claimBody(second))

		if answer.Code != http.StatusOK {
			t.Fatalf("%s's claim of %s answered %d, want 200", second, role, answer.Code)
		}
		written := landing.wrote.Load()
		if written == nil {
			t.Fatalf("UNKNOWN: no update of %s's claim wrote a record naming %s, so no third claim landed under the route", role, second)
		}
		grant, err := store.DecodeRoleClaim(*written)
		if err != nil {
			t.Fatalf("decode the record %s's grant wrote: %v", second, err)
		}
		standing := epochLeaderClaim(t, rig.registry, role)
		if standing.HolderSessionID != third || standing.HolderEpoch() <= grant.HolderEpoch() {
			t.Fatalf("UNKNOWN: the leader holds %+v, not the third claim above the second claim's epoch %d, so the row tests nothing", standing, grant.HolderEpoch())
		}
		requireAnswerHolderEpoch(t, second+"'s claim", answer, grant.HolderEpoch())
	})

	t.Run("I-A5 the grant guard's 409 carries the standing claim's epoch and keeps its error", func(t *testing.T) {
		t.Parallel()
		const holder, role = "ses_epoch_guarded", "epoch-answer-guarded"
		rig := newGrantGuardRig(t)
		rig.seed(t, holder, role)
		ageRoleClaim(t, rig.deps, role, 2*rig.liveWindow())
		completed := rig.deps.registry.RoleClaimRepair().CompletedAt
		rig.clock.Advance(completed.Add(store.RoleClaimRepairBound + time.Second).Sub(rig.clock.Now()))
		requireGuardState(t, rig.deps.registry, role, holder, rig.liveWindow(), true, false, false)
		want := epochLeaderClaim(t, rig.deps.registry, role)

		answer := rig.claim(t, holder, role, secondProcess)

		requireGuardRefusal(t, answer, role, holder, "role claim repair: the last whole read of the role claims completed")
		requireAnswerHolderEpoch(t, "the grant guard's 409", answer, want.HolderEpoch())
		rig.requireHeldBy(t, role, holdingProcess, "a claim refused writes nothing")
	})

	t.Run("I-A6 the revision mismatch's 409 names the standing claim's epoch, and once another claim was answered names that claim while the direct copy still names the former holder", func(t *testing.T) {
		t.Parallel()
		const former, next, claimant = "ses_epoch_mismatch_former", "ses_epoch_mismatch_next", "ses_epoch_mismatch_claimant"
		rig := newEpochClusterRig(t)
		claimRole(t, rig.deps, former, lostLaneRole)
		if err := rig.deps.sessions.Put(claimant, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", claimant, err)
		}
		standing := epochLeaderClaim(t, rig.registry, lostLaneRole)
		conditional := func(revision uint64) string {
			return fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":%d}`, claimant, lostLaneRole, revision)
		}

		missed := serveEpochRoute(t, rig.routes, http.MethodPost, "/v1/roles/set", conditional(standing.Revision+1))

		requireMismatchNames(t, "a claim naming a revision the bucket does not hold", missed, lostLaneRole, standing)

		restore := holdRoleCopyBehind(t, rig.registry, lostLaneRole)
		defer restore()
		claimRole(t, rig.deps, next, lostLaneRole)
		requireCopyBehind(t, rig.registry, former, next)
		taken := epochLeaderClaim(t, rig.registry, lostLaneRole)

		stale := serveEpochRoute(t, rig.routes, http.MethodPost, "/v1/roles/set", conditional(standing.Revision))

		requireMismatchNames(t, "a claim naming the revision the direct copy still holds", stale, lostLaneRole, taken)
	})

	t.Run("I-A7 the held role's 409 carries the holder's epoch", func(t *testing.T) {
		t.Parallel()
		const holder, claimant, role = "ses_epoch_held_holder", "ses_epoch_held_claimant", "epoch-answer-held"
		rig := newEpochAnswerRig(t)
		rig.live(t, holder)
		rig.live(t, claimant)
		want := mustGrantEpochRole(t, rig.registry, holder, holdingProcess, role)

		answer := rig.serve(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true,"client_instance_id":%q}`, claimant, role, secondProcess))

		conflict := decodeEpochConflict(t, answer)
		if answer.Code != http.StatusConflict || conflict.Role != role || conflict.Holder != holder || conflict.Error != fmt.Sprintf("role %s is held by %s", role, holder) {
			t.Fatalf("a soft claim of %s held live by %s answered %d %s, want the 409 naming %s with its error as before", role, holder, answer.Code, answer.Body.String(), holder)
		}
		requireAnswerHolderEpoch(t, "the held role's 409", answer, want.HolderEpoch())
	})

	t.Run("I-A8 the publish route's 404 for a lapsed holder names it and that claim's epoch", func(t *testing.T) {
		t.Parallel()
		const holder, role = "ses_epoch_publish_gone", "epoch-answer-publish"
		rig := newEpochAnswerRig(t)
		want := mustGrantEpochRole(t, rig.registry, holder, holdingProcess, role)

		answer := rig.serve(t, http.MethodPost, "/v1/messages/publish", messageJSON(t, map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "message": "a publish that names no sender",
		}, nil))

		var refusal listenerwire.RoleRefusal
		if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("decode %s: %v", answer.Body.String(), err)
		}
		if answer.Code != http.StatusNotFound || string(refusal.Reason) != "holder_lapsed" || refusal.Holder != holder || refusal.HolderEpoch != want.HolderEpoch() {
			t.Fatalf("a role publish naming no source session to %s, held by the lapsed %s, answered %d %+v, want the 404 holder_lapsed naming %s and epoch %d",
				role, holder, answer.Code, refusal, holder, want.HolderEpoch())
		}
		requireAnswerHolderEpoch(t, "the publish route's 404", answer, want.HolderEpoch())
	})

	t.Run("I-A9 the role read's 404 for a role nobody claims carries no epoch and no claimed_at", func(t *testing.T) {
		t.Parallel()
		rig := newEpochAnswerRig(t)

		answer := rig.serve(t, http.MethodGet, "/v1/roles/epoch-answer-unclaimed", "")

		if answer.Code != http.StatusNotFound {
			t.Fatalf("GET of a role nobody claims answered %d, want 404", answer.Code)
		}
		requireNoHolderEpoch(t, "GET of a role nobody claims", answer)
		requireNoClaimedAt(t, "GET of a role nobody claims", answer)
	})

	t.Run("I-A10 the edge's 409 for a holder outside the caller's projects carries no epoch", func(t *testing.T) {
		t.Parallel()
		const reader, foreign, role = "ses_epoch_edge_reader", "ses_epoch_edge_foreign", "legion-priv-priv-9-tester"
		rig := newEdgeRigServing(t, []string{"PRIV"})
		token := rig.personToken(reader, "PRIV")
		requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
		rig.placeElsewhere(t, foreign, "PUB")
		mustGrantEpochRole(t, rig.deps.registry, foreign, holdingProcess, role)
		for _, body := range []string{
			fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, reader, role),
			fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":0}`, reader, role),
		} {
			answer := rig.call(t, http.MethodPost, token, "/v1/roles/set", body)

			conflict := decodeEpochConflict(t, answer)
			if answer.Code != http.StatusConflict || conflict.Holder != "" || conflict.ClaimRevision != nil {
				t.Fatalf("POST /v1/roles/set %s at the edge answered %d %s, want the 409 naming no holder and no claim revision", body, answer.Code, answer.Body.String())
			}
			requireNoHolderEpoch(t, "the edge's 409 to "+body, answer)
		}
	})

	t.Run("I-A11 the revision mismatch's 409 where no claim stands carries no epoch", func(t *testing.T) {
		t.Parallel()
		const claimant, role = "ses_epoch_mismatch_none", "epoch-answer-none"
		rig := newEpochAnswerRig(t)
		rig.live(t, claimant)

		answer := rig.serve(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":7}`, claimant, role))

		conflict := decodeEpochConflict(t, answer)
		if answer.Code != http.StatusConflict || conflict.Holder != "" || conflict.ClaimRevision == nil || *conflict.ClaimRevision != 0 {
			t.Fatalf("a claim of %s naming revision 7 where no claim stands answered %d %s, want the 409 naming no holder at claim revision 0", role, answer.Code, answer.Body.String())
		}
		requireNoHolderEpoch(t, "the revision mismatch's 409 where no claim stands", answer)
	})

	t.Run("I-A12 the role read's 200 for a claim the previous build granted and no renewal bound carries no epoch", func(t *testing.T) {
		t.Parallel()
		const holder, role = "ses_epoch_previous_build", "epoch-answer-previous-build"
		rig := newEpochAnswerRig(t)
		rig.live(t, holder)
		grantAsThePreviousBuild(t, rig.client, role, holder, holdingProcess)

		answer := rig.serve(t, http.MethodGet, "/v1/roles/"+role, "")

		var read listenerwire.RoleHolder
		if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode %s: %v", answer.Body.String(), err)
		}
		if answer.Code != http.StatusOK || read.Holder != holder {
			t.Fatalf("GET /v1/roles/%s answered %d %+v, want the 200 naming %s", role, answer.Code, read, holder)
		}
		requireNoHolderEpoch(t, "GET of a claim the previous build granted", answer)
	})

	t.Run("I-A13 a marked send's 404 role_not_kept names the lapsed holder and that claim's epoch", func(t *testing.T) {
		t.Parallel()
		const principal = "system:serviceaccount:dispatch:example-dispatch"
		const target, holder, role = "ses_epoch_marked_target", "ses_epoch_marked_gone", "epoch-answer-marked"
		rig := newKnownSessionRig(t)
		useDispatchPrincipal(rig.deps, principal)
		reportWakes(t, rig.deps)
		rig.register(t, target, nil)
		claimRole(t, rig.deps, holder, role)
		want := epochLeaderClaim(t, rig.deps.registry, role)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := rig.deps.sessions.Delete(ctx, holder); err != nil {
			t.Fatalf("end %s's session: %v", holder, err)
		}

		answer := sendMarkedByDispatch(t, rig.mux, principal, target, role, "are you there?")

		var refusal listenerwire.RoleRefusal
		if err := json.Unmarshal([]byte(answer.raw), &refusal); err != nil {
			t.Fatalf("decode the refusal %s: %v", answer.raw, err)
		}
		if answer.status != http.StatusNotFound || refusal.Code != "role_not_kept" || string(refusal.Reason) != "holder_lapsed" ||
			refusal.Holder != holder || refusal.HolderEpoch != want.HolderEpoch() || want.HolderEpoch() == 0 {
			t.Fatalf("a send marked with %s, held by the lapsed %s, answered %d %s, want the 404 role_not_kept holder_lapsed naming %s and epoch %d",
				role, holder, answer.status, answer.raw, holder, want.HolderEpoch())
		}
	})

	t.Run("I-A14 the role read's 200 carries the claimed_at of the grant that wrote the claim, which the holder's renewal leaves and another session's grant sets", func(t *testing.T) {
		t.Parallel()
		requireClaimedAtFollowsTheGrant(t, true, "ses_epoch_claimed_live", "ses_epoch_claimed_live_next", "epoch-answer-claimed-live")
	})

	t.Run("I-A15 the role read's 404 for a lapsed holder carries the claimed_at of the grant that wrote that claim, which the holder's renewal leaves and another session's grant sets", func(t *testing.T) {
		t.Parallel()
		requireClaimedAtFollowsTheGrant(t, false, "ses_epoch_claimed_gone", "ses_epoch_claimed_gone_next", "epoch-answer-claimed-gone")
	})
}

// A hard claim over a claim whose epoch is ahead of the registry's clock waits for that clock to
// read past the standing epoch, and a wait that outlasts the claim's budget (sendRequestBudget)
// writes nothing: the claim ends with store.ErrRoleEpochAheadOfClock, which wraps
// store.ErrRoleClaimContended, so the route answers it as contention, 503 with Retry-After: 1, and
// rolls the claim's role topic back off the claimant's interest record. The standing claim was
// granted by another listener whose clock reads an hour ahead of this one's, the wall clock this
// listener's registry reads (store.WithClock's default).
func TestAClaimWhoseRaiseOutlastsItsBudgetIsAnswered503AndWritesNothing(t *testing.T) {
	t.Parallel()
	const former, claimant, role = "ses_epoch_ahead_holder", "ses_epoch_ahead_claimant", "epoch-answer-ahead"
	lane := contracts.RoleTopicPrefix + role
	if !errors.Is(store.ErrRoleEpochAheadOfClock, store.ErrRoleClaimContended) {
		t.Fatalf("store.ErrRoleEpochAheadOfClock (%v) does not wrap store.ErrRoleClaimContended, which the claim route answers 503", store.ErrRoleEpochAheadOfClock)
	}
	rig := newEpochAnswerRig(t)
	ahead := openEpochListenerStore(t, rig.client, store.WithClock(func() time.Time { return time.Now().Add(time.Hour) }))
	before := mustGrantEpochRole(t, ahead, former, holdingProcess, role)
	if past := uint64(time.Now().Add(listenerSendRequestBudget).UnixMicro()); before.HolderEpoch() <= past {
		t.Fatalf("UNKNOWN: the standing claim's epoch %d is not ahead of the clock past the claim's budget (%d), so the row tests nothing", before.HolderEpoch(), past)
	}
	rig.live(t, claimant)
	if _, err := rig.registry.Upsert(store.Interest{SessionID: claimant, MachineID: "test-machine"}, []string{releaseKeptTopic}); err != nil {
		t.Fatalf("register %s's interests: %v", claimant, err)
	}

	answer := rig.serve(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, claimant, role))

	var refusal listenerwire.APIError
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode %s: %v", answer.Body.String(), err)
	}
	if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" ||
		!strings.Contains(refusal.Error, store.ErrRoleEpochAheadOfClock.Error()) || strings.HasPrefix(refusal.Error, busUnansweredPrefix) {
		t.Fatalf("a claim over a claim an hour ahead of the clock answered %d, Retry-After %q, %s; want 503 with Retry-After: 1 naming %q, the contention the claim's budget ended in, and not a bus that did not answer",
			answer.Code, answer.Header().Get("Retry-After"), answer.Body.String(), store.ErrRoleEpochAheadOfClock)
	}
	if after := epochLeaderClaim(t, rig.registry, role); after != before {
		t.Fatalf("after the refused claim the leader holds %+v, want the standing claim %+v unchanged: the claim wrote nothing", after, before)
	}
	if topics := epochRecordTopics(t, rig.registry, claimant); !slices.Equal(topics, []string{releaseKeptTopic}) {
		t.Fatalf("%s's interest record holds %v after the refused claim, want [%s]: the claim's role topic %s rolled back", claimant, topics, releaseKeptTopic, lane)
	}
	if topics := epochRecordTopics(t, rig.registry, former); !slices.Contains(topics, lane) {
		t.Fatalf("%s's interest record holds %v after the refused claim, want its role topic %s: the claim that stands keeps it", former, topics, lane)
	}
}

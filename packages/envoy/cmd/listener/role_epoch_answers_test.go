// The holder epoch on the role answers: each answer that
// names a holder carries holder_epoch, the epoch of the claim it names as the role bucket stream's
// leader holds it, and each answer that names no holder, or a claim that carries no epoch, carries
// no holder_epoch key at all. The role read's 200 and its 404 for a lapsed holder also carry
// claimed_at, the moment of the grant that wrote the claim they name, which the holder's renewals
// and its hand-back mark leave as it was and a grant sets, and leave the key out for a claim whose
// record holds no grant time. A claim whose epoch is ahead of the clock outlasts its claim's budget
// and is answered as contention, writing nothing.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// answerClaimedAtKey is the claimed_at key of answer's JSON body as the answer wrote it, and
// whether the body carries the key at all.
func answerClaimedAtKey(t *testing.T, answer *httptest.ResponseRecorder) (json.RawMessage, bool) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(answer.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode the answer %s: %v", answer.Body.String(), err)
	}
	raw, carried := fields["claimed_at"]
	return raw, carried
}

// answerClaimedAt is the claimed_at key of answer's JSON body: its value, the moment in
// milliseconds since 1970-01-01T00:00:00Z of the grant that wrote the claim the answer names, and
// whether the body carries the key at all, which an answer that names no holder must not. A value
// that is no positive integer fails the row: a grant's moment is a clock reading, never 0.
func answerClaimedAt(t *testing.T, answer *httptest.ResponseRecorder) (int64, bool) {
	t.Helper()
	raw, carried := answerClaimedAtKey(t, answer)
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

// requireNoClaimedAt fails the row unless answer carries no claimed_at key at all, whatever value
// it would hold: the answer names no claim, or a claim whose record holds no grant time.
func requireNoClaimedAt(t *testing.T, what string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if raw, carried := answerClaimedAtKey(t, answer); carried {
		t.Fatalf("%s answered %d %s: claimed_at %s, want no claimed_at key: the answer names no claim, or a claim whose record holds no grant time",
			what, answer.Code, strings.TrimSpace(answer.Body.String()), raw)
	}
}

// epochConflict is the body of a 409 of POST /v1/roles/set or /v1/roles/set-if-holder, as a client
// decodes it.
type epochConflict struct {
	Code          string  `json:"code"`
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
	registry, err := store.Open(t.Context(), bustest.Fixture(client.Conn), store.WithReplicas(3))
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
	if err == nil {
		kv.landed(key, value)
	}
	return revision, err
}

// landed keeps value and runs then, once, when value is the first record of role naming claimant
// that an update through this handle or its jetstream twin (grantThenAnotherJS) has landed.
func (kv *grantThenAnother) landed(key string, value []byte) {
	if key != kv.role {
		return
	}
	if claim, decodeErr := store.DecodeRoleClaim(value); decodeErr == nil && claim.HolderSessionID == kv.claimant {
		written := slices.Clone(value)
		if kv.wrote.CompareAndSwap(nil, &written) {
			kv.then()
		}
	}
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
// revision under the same grant and moment, renewed at a moment past standing's own renewal and
// other than its claimed_at: a renewal that did not move renewed_at wrote nothing a reader could
// tell, and one stamped in the grant's own millisecond leaves renewed_at equal to claimed_at, so
// the row could not tell an answer that wrote one from an answer that wrote the other.
func renewEpochRole(t *testing.T, registry *store.Registry, sessionID, instance, role string, standing store.RoleClaim) store.RoleClaim {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	record, _, err := registry.RefreshAt(ctx, sessionID)
	if err != nil {
		t.Fatalf("read %s's interest record: %v", sessionID, err)
	}
	renewal, err := registry.RenewRoleClaims(ctx, sessionID, instance, record, 0, nil, nil, nil)
	if err != nil || !slices.Contains(renewal.Renewed, role) {
		t.Fatalf("UNKNOWN: %s's renewal renewed %v (%v), not %s's claim, so the row tests nothing", sessionID, renewal.Renewed, err, role)
	}
	renewed := epochLeaderClaim(t, registry, role)
	if renewed.Revision <= standing.Revision || renewed.HolderSessionID != sessionID || renewed.GrantID != standing.GrantID ||
		renewed.ClaimedAt != standing.ClaimedAt || renewed.RenewedAt <= standing.RenewedAt || renewed.RenewedAt == renewed.ClaimedAt {
		t.Fatalf("UNKNOWN: after %s's renewal the leader holds %+v over %+v, not that grant renewed past %d at a moment other than its claimed_at %d, so the row tests nothing",
			sessionID, renewed, standing, standing.RenewedAt, standing.ClaimedAt)
	}
	return renewed
}

// requireClaimedAtFollowsTheGrant is rows I-A14 (live) and I-A15: the role read of a claim the
// holder's grant wrote, then after each of 20 registrations of the holder, after its hand-back
// mark, after a claim again by the holder's own process and after another session's grant over
// that, each read once its step has landed. Both holders are registered live where live says,
// and registered nowhere, gone, where it does not; the holder's interest row is stored before its
// grant, as its registration stores it, so the grant merges the role's lane topic into a row each
// registration below renews the claim from. The grants, the registrations and the mark go
// through another listener's store on a clock the row moves (store.WithClock over a
// clocktest.Fake), each step a millisecond past the last, with no sleep, so each registration
// moves renewed_at past claimed_at and past the registration before it; the rig's routes read
// each claim as the role bucket stream's leader holds it.
func requireClaimedAtFollowsTheGrant(t *testing.T, live bool, holder, next, role string) {
	t.Helper()
	const registrations = 20
	rig := newEpochAnswerRig(t)
	if live {
		rig.live(t, holder)
		rig.live(t, next)
	}
	stamps := clocktest.New(time.Now())
	other := openEpochListenerStore(t, rig.client, store.WithClock(stamps.Now))
	if _, err := other.UpsertWithin(testwait.Context(t), store.Interest{SessionID: holder, MachineID: "test-machine"}, nil, nil); err != nil {
		t.Fatalf("store %s's interest row: %v", holder, err)
	}

	granted := mustGrantEpochRole(t, other, holder, holdingProcess, role)
	if granted.HolderSessionID != holder || granted.ClaimedAt != stamps.Now().UnixMilli() {
		t.Fatalf("UNKNOWN: the grant of %s left %+v, not a claim of %s claimed at the row's clock %d, so the row tests nothing", role, granted, holder, stamps.Now().UnixMilli())
	}
	rig.requireRoleReadClaimedAt(t, holder+"'s grant", role, live, granted)

	standing := granted
	for registration := 1; registration <= registrations; registration++ {
		stamps.Advance(time.Millisecond)
		standing = renewEpochRole(t, other, holder, holdingProcess, role, standing)
		rig.requireRoleReadClaimedAt(t, fmt.Sprintf("%s's registration %d", holder, registration), role, live, standing)
	}

	// The holder hands the role back as an unsubscribe of its lane topic that states no process
	// does (store.Registry.Remove with no authority): that release frees no claim, so it marks
	// the one it read handed back.
	stamps.Advance(time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := other.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{}, nil); err != nil {
		t.Fatalf("hand %s back from %s: %v", role, holder, err)
	}
	marked := epochLeaderClaim(t, other, role)
	if marked.Revision <= standing.Revision || !marked.HandedBack || marked.HolderSessionID != holder ||
		marked.GrantID != standing.GrantID || marked.ClaimedAt != standing.ClaimedAt {
		t.Fatalf("UNKNOWN: after %s's hand-back the leader holds %+v over %+v, not that grant marked handed back, so the row tests nothing", holder, marked, standing)
	}
	rig.requireRoleReadClaimedAt(t, holder+"'s hand-back mark", role, live, marked)

	stamps.Advance(time.Millisecond)
	again := mustGrantEpochRole(t, other, holder, holdingProcess, role)
	if again.HolderSessionID != holder || again.HandedBack || again.GrantID == marked.GrantID || again.ClaimedAt != stamps.Now().UnixMilli() {
		t.Fatalf("UNKNOWN: %s's claim again of %s by its own process left %+v over %+v, not a fresh grant claimed at the row's clock %d, so the row tests nothing",
			holder, role, again, marked, stamps.Now().UnixMilli())
	}
	rig.requireRoleReadClaimedAt(t, holder+"'s claim again by its own process", role, live, again)

	stamps.Advance(time.Millisecond)
	taken := mustGrantEpochRole(t, other, next, secondProcess, role)
	if taken.HolderSessionID != next || taken.ClaimedAt != stamps.Now().UnixMilli() {
		t.Fatalf("UNKNOWN: %s's grant of %s left %+v, not a claim of %s claimed at the row's clock %d, so the row tests nothing", next, role, taken, next, stamps.Now().UnixMilli())
	}
	rig.requireRoleReadClaimedAt(t, next+"'s grant", role, live, taken)
}

// I-A, the role answers. Rows I-A1 to I-A8, I-A13, I-A17 and I-A18 name a holder, and each carries
// holder_epoch, the epoch of the claim it names as the role bucket stream's leader holds it
// (store.Registry.RoleClaimFromLeader), which I-A3, I-A6 and I-A17 name while the copy a direct
// get reaches is one write behind and still names the former holder. Rows I-A9 to I-A12 name no
// holder, or a claim that carries no epoch, and carry no holder_epoch key at all. Rows I-A14 and
// I-A15 are the role read's 200 and its 404 for a lapsed holder, and each carries claimed_at, the
// moment in milliseconds of the grant that wrote the claim it names as the leader holds it
// (store.RoleClaim.ClaimedAt): 20 registrations of the holder and its hand-back mark leave it as it
// was, though each registration moved renewed_at past it, and a claim again by the holder's own
// process and another session's grant each set that claim's own. I-A12 carries the claimed_at the
// previous build's grant stored.
// I-A9 carries no claimed_at key either, and neither does I-A16, a claim whose record holds no
// grant time (a bare session id an earlier build stored, which store.DecodeRoleClaim reads with
// ClaimedAt 0): its 200 names its holder with no holder_epoch key until a renewal of this build
// binds the claim an epoch, and with no claimed_at key before that renewal or after it, since the
// renewal keeps claimed_at 0.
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

	t.Run("I-A17 the grant guard's 409 names the claim the leader holds and that claim's epoch while the direct copy still names the former holder", func(t *testing.T) {
		t.Parallel()
		const former, holder = "ses_epoch_guarded_behind_former", "ses_epoch_guarded_behind"
		rig := newGrantGuardRig(t)
		// The former holder registered nowhere, so the holder's soft claim takes the role from it.
		formerClaim := mustGrantEpochRole(t, rig.deps.registry, former, holdingProcess, lostLaneRole)
		restore := holdRoleCopyBehind(t, rig.deps.registry, lostLaneRole)
		defer restore()
		rig.passEpoch(formerClaim.HolderEpoch())
		rig.seed(t, holder, lostLaneRole)
		// Control: a direct get of the claim answers the former holder's record, so a guard that
		// decided on that copy would name the former holder and its epoch.
		requireCopyBehind(t, rig.deps.registry, former, holder)
		ageRoleClaim(t, rig.deps, lostLaneRole, 2*rig.liveWindow())
		completed := rig.deps.registry.RoleClaimRepair().CompletedAt
		rig.clock.Advance(completed.Add(store.RoleClaimRepairBound + time.Second).Sub(rig.clock.Now()))
		requireGuardState(t, rig.deps.registry, lostLaneRole, holder, rig.liveWindow(), true, false, false)
		want := epochLeaderClaim(t, rig.deps.registry, lostLaneRole)
		if want.HolderSessionID != holder || want.HolderEpoch() == formerClaim.HolderEpoch() {
			t.Fatalf("UNKNOWN: the leader holds %+v, not %s's claim at an epoch other than the former claim's %d, so the row tests nothing", want, holder, formerClaim.HolderEpoch())
		}

		answer := rig.claim(t, holder, lostLaneRole, secondProcess)

		requireGuardRefusal(t, answer, lostLaneRole, holder, "role claim repair: the last whole read of the role claims completed")
		requireAnswerHolderEpoch(t, "the grant guard's 409", answer, want.HolderEpoch())
		if standing := epochLeaderClaim(t, rig.deps.registry, lostLaneRole); standing.Revision != want.Revision {
			t.Fatalf("the leader holds %s's claim at revision %d after the refused claim, want %d: a claim refused writes nothing", lostLaneRole, standing.Revision, want.Revision)
		}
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

	t.Run("I-A18 the holder-conditional claim's 200 carries the epoch of its grant, which the holding process's claim again keeps and another process's claim raises, and its 409 holder_condition_failed names the holder and that claim's epoch", func(t *testing.T) {
		t.Parallel()
		const holder, claimant, role = "ses_epoch_if_holder", "ses_epoch_if_holder_claimant", "epoch-answer-if-holder"
		rig := newEpochAnswerRig(t)
		rig.live(t, holder)
		rig.live(t, claimant)
		conditionalClaim := func(sessionID, process string) string {
			return fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q,"client_instance_id":%q}`, sessionID, role, sessionID, process)
		}

		granted := rig.serve(t, http.MethodPost, "/v1/roles/set-if-holder", conditionalClaim(holder, holdingProcess))

		if granted.Code != http.StatusOK {
			t.Fatalf("%s's holder-conditional claim of the unheld %s answered %d, want 200", holder, role, granted.Code)
		}
		want := epochLeaderClaim(t, rig.registry, role)
		if want.HolderSessionID != holder {
			t.Fatalf("UNKNOWN: the leader holds %+v after %s's claim, not %s's claim, so the row tests nothing", want, holder, holder)
		}
		requireAnswerHolderEpoch(t, holder+"'s holder-conditional claim", granted, want.HolderEpoch())

		again := rig.serve(t, http.MethodPost, "/v1/roles/set-if-holder", conditionalClaim(holder, holdingProcess))

		if again.Code != http.StatusOK {
			t.Fatalf("%s's holder-conditional claim again of %s from its holding process answered %d, want 200", holder, role, again.Code)
		}
		if kept := epochLeaderClaim(t, rig.registry, role); kept.HolderSessionID != holder || kept.HolderEpoch() != want.HolderEpoch() {
			t.Fatalf("the holding process's claim again left %+v at epoch %d, want %s's claim at epoch %d: a claim by the holding process keeps the epoch",
				kept, kept.HolderEpoch(), holder, want.HolderEpoch())
		}
		requireAnswerHolderEpoch(t, holder+"'s holder-conditional claim again from its holding process", again, want.HolderEpoch())

		refused := rig.serve(t, http.MethodPost, "/v1/roles/set-if-holder", conditionalClaim(claimant, secondProcess))

		conflict := decodeEpochConflict(t, refused)
		if refused.Code != http.StatusConflict || conflict.Code != "holder_condition_failed" || conflict.Role != role || conflict.Holder != holder {
			t.Fatalf("%s's holder-conditional claim of %s, held by %s, answered %d %s, want the 409 holder_condition_failed naming %s",
				claimant, role, holder, refused.Code, strings.TrimSpace(refused.Body.String()), holder)
		}
		requireAnswerHolderEpoch(t, "the holder-conditional claim's 409", refused, want.HolderEpoch())

		// Another process of the holder's session takes the role with its hard claim: a change of
		// holder, which raises the epoch.
		taken := rig.serve(t, http.MethodPost, "/v1/roles/set-if-holder", conditionalClaim(holder, secondProcess))

		if taken.Code != http.StatusOK {
			t.Fatalf("%s's holder-conditional claim of %s from another process answered %d, want 200", holder, role, taken.Code)
		}
		raised := epochLeaderClaim(t, rig.registry, role)
		if raised.HolderSessionID != holder || raised.ClientInstanceID != secondProcess || raised.HolderEpoch() <= want.HolderEpoch() {
			t.Fatalf("another process's claim left %+v at epoch %d, want %s's claim under process %s at an epoch above %d",
				raised, raised.HolderEpoch(), holder, secondProcess, want.HolderEpoch())
		}
		requireAnswerHolderEpoch(t, holder+"'s holder-conditional claim from another process", taken, raised.HolderEpoch())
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

	t.Run("I-A12 the role read's 200 for a claim the previous build granted and no renewal bound carries the claimed_at its grant stored and no epoch", func(t *testing.T) {
		t.Parallel()
		const holder, role = "ses_epoch_previous_build", "epoch-answer-previous-build"
		rig := newEpochAnswerRig(t)
		rig.live(t, holder)
		grantAsThePreviousBuild(t, rig.client, role, holder, holdingProcess)
		stored := epochLeaderClaim(t, rig.registry, role)
		if stored.HolderSessionID != holder || stored.HolderEpoch() != 0 {
			t.Fatalf("UNKNOWN: the previous build's grant of %s left %+v, not a claim of %s that carries no epoch, so the row tests nothing", role, stored, holder)
		}

		answer := rig.serve(t, http.MethodGet, "/v1/roles/"+role, "")

		var read listenerwire.RoleHolder
		if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode %s: %v", answer.Body.String(), err)
		}
		if answer.Code != http.StatusOK || read.Holder != holder {
			t.Fatalf("GET /v1/roles/%s answered %d %+v, want the 200 naming %s", role, answer.Code, read, holder)
		}
		requireNoHolderEpoch(t, "GET of a claim the previous build granted", answer)
		requireAnswerClaimedAt(t, "GET of a claim the previous build granted", answer, stored.ClaimedAt)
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

	t.Run("I-A14 the role read's 200 carries the claimed_at of the grant that wrote the claim, which 20 registrations of the holder and its hand-back mark leave, and a claim again by its own process and another session's grant set", func(t *testing.T) {
		t.Parallel()
		requireClaimedAtFollowsTheGrant(t, true, "ses_epoch_claimed_live", "ses_epoch_claimed_live_next", "epoch-answer-claimed-live")
	})

	t.Run("I-A15 the role read's 404 for a lapsed holder carries the claimed_at of the grant that wrote that claim, which 20 registrations of the holder and its hand-back mark leave, and a claim again by its own process and another session's grant set", func(t *testing.T) {
		t.Parallel()
		requireClaimedAtFollowsTheGrant(t, false, "ses_epoch_claimed_gone", "ses_epoch_claimed_gone_next", "epoch-answer-claimed-gone")
	})

	t.Run("I-A16 the role read's 200 for a claim whose record holds no grant time names its holder with no claimed_at, before a renewal binds it an epoch and after", func(t *testing.T) {
		t.Parallel()
		const holder, role = "ses_epoch_no_grant_time", "epoch-answer-no-grant-time"
		rig := newEpochAnswerRig(t)
		rig.live(t, holder)
		// The bare session id an earlier build stored, which store.DecodeRoleClaim reads as a
		// claim with ClaimedAt 0.
		if _, err := registryRoleKV(t, rig.registry).Create(role, []byte(holder)); err != nil {
			t.Fatalf("store %s's claim as the bare session id %s: %v", role, holder, err)
		}
		bare := epochLeaderClaim(t, rig.registry, role)
		if bare.Revision == 0 || bare.HolderSessionID != holder || bare.ClaimedAt != 0 || bare.RenewedAt != 0 || bare.HolderEpoch() != 0 {
			t.Fatalf("UNKNOWN: the leader holds %+v for %s, not the bare session id %s with no grant time, renewal or epoch, so the row tests nothing", bare, role, holder)
		}
		readNoGrantTime := func(step string, claim store.RoleClaim) *httptest.ResponseRecorder {
			t.Helper()
			answer := rig.serve(t, http.MethodGet, "/v1/roles/"+role, "")
			var read listenerwire.RoleHolder
			if err := json.Unmarshal(answer.Body.Bytes(), &read); err != nil {
				t.Fatalf("decode %s: %v", answer.Body.String(), err)
			}
			if answer.Code != http.StatusOK || read.Holder != holder || read.ClaimRevision != claim.Revision {
				t.Fatalf("GET /v1/roles/%s after %s answered %d %+v, want the 200 naming %s at claim revision %d", role, step, answer.Code, read, holder, claim.Revision)
			}
			requireNoClaimedAt(t, "GET /v1/roles/"+role+" after "+step, answer)
			return answer
		}

		requireNoHolderEpoch(t, "GET /v1/roles/"+role+" after the bare session id's store", readNoGrantTime("the bare session id's store", bare))

		// A registration of the holder's process renews the claim through the store, which
		// rewrites the record as a structured claim, binds it an epoch and keeps claimed_at 0.
		if _, err := rig.registry.Upsert(store.Interest{SessionID: holder, MachineID: "test-machine"}, []string{contracts.RoleTopicPrefix + role}); err != nil {
			t.Fatalf("register %s's interest in %s's lane topic: %v", holder, role, err)
		}
		renewed := renewEpochRole(t, rig.registry, holder, holdingProcess, role, bare)
		requireAnswerHolderEpoch(t, "GET /v1/roles/"+role+" after its renewal", readNoGrantTime("its renewal", renewed), renewed.HolderEpoch())
	})

	// The publish route's 200 names a holder and carries an epoch only where that is the claim the
	// answered forward went to. A sender publishes to a role while another session holds it, then
	// claims the role, then repeats the publish under the same dedupe key: an echo, which is
	// answered from the forward the route stored for the earlier holder (roleSend.deliveredHeld)
	// and names the sender, the holder now. That forward carries the earlier holder's epoch, which
	// the answer naming the sender leaves out (roleSend.delivered).
	t.Run("I-A19 an echo's repeat names its sender as the holder and carries no epoch of the earlier holder's claim", func(t *testing.T) {
		t.Parallel()
		const earlier, role, key = "ses_epoch_echo_earlier", "epoch-answer-echo", "epoch-answer-echo-key"
		rig := newCrashRig(t)
		rig.relayed(earlier, answerDone)
		rig.claim(rig.mux, earlier, role)
		before := epochLeaderClaim(t, rig.harness.registry, role)
		publish := func() *httptest.ResponseRecorder {
			t.Helper()
			fields := roleMessage(role, crashSender, "the same message twice")
			fields["dedupe_key"] = key
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			return rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body))
		}
		first := publish()
		if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), `"holder":"`+earlier+`"`) {
			t.Fatalf("UNKNOWN: the first publish answered %d %s, not 200 for %s, so the repeat has no earlier forward to echo", first.Code, first.Body.String(), earlier)
		}
		requireAnswerHolderEpoch(t, "the first publish's 200 for "+earlier, first, before.HolderEpoch())

		rig.relayed(crashSender, answerDone)
		rig.claim(rig.mux, crashSender, role)
		if after := epochLeaderClaim(t, rig.harness.registry, role); after.HolderSessionID != crashSender || after.HolderEpoch() <= before.HolderEpoch() {
			t.Fatalf("UNKNOWN: the leader holds %+v after %s's claim, not its claim above epoch %d", after, crashSender, before.HolderEpoch())
		}
		repeat := publish()

		if repeat.Code != http.StatusOK || !strings.Contains(repeat.Body.String(), `"holder":"`+crashSender+`"`) {
			t.Fatalf("the repeat after %s took %s answered %d %s, want 200 naming %s", crashSender, role, repeat.Code, repeat.Body.String(), crashSender)
		}
		requireNoHolderEpoch(t, "the echo's repeat naming "+crashSender, repeat)
	})
}

// A hard claim over a claim whose epoch is ahead of the registry's clock waits for that clock to
// read past the standing epoch, and a wait that outlasts the claim's budget (sendRequestBudget)
// writes nothing: the claim ends with store.ErrRoleEpochAheadOfClock, which errors.Is matches to
// store.ErrRoleClaimContended, so the route answers it as contention, 503 with Retry-After: 1, in
// a body naming its own cause and not the contention's, and rolls the claim's role topic back off
// the claimant's interest record. The standing claim was granted by another listener whose epoch
// clock reads an hour ahead of this one's, the wall clock this listener's registry raises on
// (store.WithEpochClock's default).
func TestAClaimWhoseRaiseOutlastsItsBudgetIsAnswered503AndWritesNothing(t *testing.T) {
	t.Parallel()
	const former, claimant, role = "ses_epoch_ahead_holder", "ses_epoch_ahead_claimant", "epoch-answer-ahead"
	lane := contracts.RoleTopicPrefix + role
	rig := newEpochAnswerRig(t)
	ahead := openEpochListenerStore(t, rig.client, store.WithEpochClock(func() time.Time { return time.Now().Add(time.Hour) }))
	if _, err := ahead.UpsertWithin(testwait.Context(t), store.Interest{SessionID: former, MachineID: "test-machine"}, nil, nil); err != nil {
		t.Fatalf("store %s's interest row: %v", former, err)
	}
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
		t.Fatalf("a claim over a claim an hour ahead of the clock answered %d, Retry-After %q, %s; want 503 with Retry-After: 1 naming %q, the refusal of an epoch ahead of the clock, and not a bus that did not answer",
			answer.Code, answer.Header().Get("Retry-After"), answer.Body.String(), store.ErrRoleEpochAheadOfClock)
	}
	// No write changed the record under the claim, so the body does not carry
	// store.ErrRoleClaimContended's text, which says one did.
	if strings.Contains(refusal.Error, store.ErrRoleClaimContended.Error()) {
		t.Fatalf("a claim over a claim an hour ahead of the clock answered the error %q; want its own cause without %q",
			refusal.Error, store.ErrRoleClaimContended)
	}
	if after := epochLeaderClaim(t, rig.registry, role); !reflect.DeepEqual(after, before) {
		t.Fatalf("after the refused claim the leader holds %+v, want the standing claim %+v unchanged: the claim wrote nothing", after, before)
	}
	if topics := epochRecordTopics(t, rig.registry, claimant); !slices.Equal(topics, []string{releaseKeptTopic}) {
		t.Fatalf("%s's interest record holds %v after the refused claim, want [%s]: the claim's role topic %s rolled back", claimant, topics, releaseKeptTopic, lane)
	}
	if topics := epochRecordTopics(t, rig.registry, former); !slices.Contains(topics, lane) {
		t.Fatalf("%s's interest record holds %v after the refused claim, want its role topic %s: the claim that stands keeps it", former, topics, lane)
	}
}

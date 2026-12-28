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
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/nats-io/nats.go"
)

type conditionalClaimRig struct {
	t        *testing.T
	registry *store.Registry
	sessions *session.SessionRegistry
	roleKV   nats.KeyValue
	set      http.Handler
	get      http.Handler
	deps     *listenerDeps
}

func newConditionalClaimRig(t *testing.T, sessionIDs ...string) *conditionalClaimRig {
	t.Helper()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, nil)
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions}))
	holdDeliveryBounds(deps.delivery)
	for _, sessionID := range sessionIDs {
		if err := sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine"}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		if _, err := registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{contracts.LegacyAgentSubject(sessionID)}); err != nil {
			t.Fatalf("store %s's interest row: %v", sessionID, err)
		}
	}
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open jetstream: %v", err)
	}
	roleKV, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	return &conditionalClaimRig{
		t:        t,
		registry: registry,
		sessions: sessions,
		roleKV:   roleKV,
		set:      roleSetHandler(deps, "test-machine", logging.New("test")),
		get:      roleGetHandler(deps, logging.New("test")),
		deps:     deps,
	}
}

func (r *conditionalClaimRig) bucketRevision(role string) uint64 {
	r.t.Helper()
	entry, err := r.roleKV.Get(role)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0
	}
	if err != nil {
		r.t.Fatalf("read role %s's claim entry: %v", role, err)
	}
	return entry.Revision()
}

func (r *conditionalClaimRig) claim(body string) *httptest.ResponseRecorder {
	r.t.Helper()
	recorder := httptest.NewRecorder()
	path := "/v1/roles/set"
	if strings.Contains(body, `"if_holder_session_id"`) {
		path = "/v1/roles/set-if-holder"
	}
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	r.set.ServeHTTP(recorder, request)
	return recorder
}

func (r *conditionalClaimRig) lookup(role string) (int, map[string]any) {
	r.t.Helper()
	recorder := httptest.NewRecorder()
	r.get.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
	body := map[string]any{}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		r.t.Fatalf("decode GET /v1/roles/%s (%d): %v; body %s", role, recorder.Code, err, recorder.Body.String())
	}
	return recorder.Code, body
}

func (r *conditionalClaimRig) reportsClaimRevision(role string, want uint64) {
	r.t.Helper()
	status, body := r.lookup(role)
	revision, ok := body["claim_revision"].(float64)
	if !ok {
		r.t.Errorf("GET /v1/roles/%s (%d) carries no numeric claim_revision: %v", role, status, body)
		return
	}
	if uint64(revision) != want {
		r.t.Errorf("GET /v1/roles/%s (%d) reports claim_revision %v, want %d", role, status, body["claim_revision"], want)
	}
}

func (r *conditionalClaimRig) holder(role string) string {
	r.t.Helper()
	holder, err := r.registry.RoleHolder(role)
	if err != nil {
		r.t.Fatalf("read role %s's holder: %v", role, err)
	}
	return holder
}

func (r *conditionalClaimRig) holdsRoleTopic(sessionID, role string) bool {
	r.t.Helper()
	item, err := r.registry.Get(context.Background(), sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return false
	}
	if err != nil {
		r.t.Fatalf("read %s's interest record: %v", sessionID, err)
	}
	return slices.Contains(item.Topics, contracts.RoleTopicPrefix+role)
}

func TestAConditionalRoleClaimNamingAnotherRevisionIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	const (
		role     = "conditional-stale"
		holder   = "ses_cond_holder"
		claimant = "ses_cond_claimant"
	)
	rig := newConditionalClaimRig(t, holder, claimant)

	if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, holder, role)); recorder.Code != http.StatusOK {
		t.Fatalf("the first claim: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	revision := rig.bucketRevision(role)
	if revision == 0 {
		t.Fatalf("the role bucket holds no claim for %s after %s claimed it", role, holder)
	}
	rig.reportsClaimRevision(role, revision)
	recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":%d}`, claimant, role, revision+1))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("a claim at revision %d while the bucket holds %d: status %d, body %s; want 409",
			revision+1, revision, recorder.Code, recorder.Body.String())
	}
	var answer struct {
		Error         string `json:"error"`
		Role          string `json:"role"`
		Holder        string `json:"holder"`
		ClaimRevision uint64 `json:"claim_revision"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the 409: %v; body %s", err, recorder.Body.String())
	}
	if answer.Role != role || answer.Holder != holder || answer.ClaimRevision != revision {
		t.Fatalf("the 409 says role %q, holder %q, claim_revision %d; want %q, %q, %d",
			answer.Role, answer.Holder, answer.ClaimRevision, role, holder, revision)
	}
	if !strings.Contains(answer.Error, fmt.Sprintf("revision %d", revision)) {
		t.Fatalf("the 409's error does not name the revision the bucket holds: %q", answer.Error)
	}

	if got := rig.holder(role); got != holder {
		t.Fatalf("after the refused claim role %s is held by %q, want %q", role, got, holder)
	}
	if got := rig.bucketRevision(role); got != revision {
		t.Fatalf("after the refused claim the bucket holds %s's claim at revision %d, want the untouched %d", role, got, revision)
	}
	rig.reportsClaimRevision(role, revision)
	if rig.holdsRoleTopic(claimant, role) {
		t.Fatalf("the refused claimant %s took role %s's topic into its interest record", claimant, role)
	}
}

func TestAConditionalRoleClaimNamingTheCurrentRevisionTakesTheRole(t *testing.T) {
	t.Parallel()
	const (
		role     = "conditional-fresh"
		holder   = "ses_cond_first"
		claimant = "ses_cond_second"
	)
	rig := newConditionalClaimRig(t, holder, claimant)

	if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, holder, role)); recorder.Code != http.StatusOK {
		t.Fatalf("the first claim: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	revision := rig.bucketRevision(role)
	rig.reportsClaimRevision(role, revision)

	recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":%d}`, claimant, role, revision))
	if recorder.Code != http.StatusOK {
		t.Fatalf("a claim at the revision the bucket holds (%d): status %d, body %s; want 200",
			revision, recorder.Code, recorder.Body.String())
	}
	if got := rig.holder(role); got != claimant {
		t.Fatalf("role %s is held by %q after the conditional claim, want %q", role, got, claimant)
	}
	after := rig.bucketRevision(role)
	if after == revision || after == 0 {
		t.Fatalf("the bucket holds %s's claim at revision %d after the conditional claim, want a revision of its own past %d", role, after, revision)
	}
	rig.reportsClaimRevision(role, after)
	if !rig.holdsRoleTopic(claimant, role) {
		t.Fatalf("the claimant %s holds role %s but not its topic", claimant, role)
	}
}

// A claim by a session whose entry is registered but which has no interest row takes the role and
// writes no row, since only a registration creates one, and answers the row's topics as an empty
// list: envoy-client's RoleSetWireSchema parses a list and refuses null.
func TestARoleClaimBySessionWithNoInterestRowWritesNoneAndAnswersNoTopics(t *testing.T) {
	t.Parallel()
	const role, claimant = "no-row-role", "ses_no_row"
	rig := newConditionalClaimRig(t)
	if err := rig.sessions.Put(claimant, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", claimant, err)
	}

	recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, claimant, role))
	if recorder.Code != http.StatusOK {
		t.Fatalf("the claim of a session with no interest row: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	if got := rig.holder(role); got != claimant {
		t.Fatalf("role %s is held by %q after the claim, want %q", role, got, claimant)
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer %s: %v", recorder.Body.String(), err)
	}
	if got := string(answer["topics"]); got != "[]" {
		t.Errorf("the claim answered topics %s, want an empty list: %s", got, recorder.Body.String())
	}
	if row, _, err := rig.registry.RefreshAt(t.Context(), claimant); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Errorf("%s's interest row after the claim = %+v, %v; want none", claimant, row, err)
	}
}

func TestAConditionalRoleClaimAtRevisionZeroTakesOnlyARoleWithNoClaimRecord(t *testing.T) {
	t.Parallel()
	const (
		unclaimed = "conditional-unclaimed"
		taken     = "conditional-taken"
		first     = "ses_cond_zero_first"
		second    = "ses_cond_zero_second"
	)
	rig := newConditionalClaimRig(t, first, second)

	status, body := rig.lookup(unclaimed)
	if status != http.StatusNotFound {
		t.Fatalf("GET /v1/roles/%s: status %d, body %v; want 404", unclaimed, status, body)
	}
	if revision, ok := body["claim_revision"].(float64); !ok || revision != 0 {
		t.Errorf("GET /v1/roles/%s reports claim_revision %v, want 0 for a role no record claims", unclaimed, body["claim_revision"])
	}
	if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":0}`, first, unclaimed)); recorder.Code != http.StatusOK {
		t.Fatalf("a claim at revision 0 of a role no record claims: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	if got := rig.holder(unclaimed); got != first {
		t.Fatalf("role %s is held by %q, want %q", unclaimed, got, first)
	}

	if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, first, taken)); recorder.Code != http.StatusOK {
		t.Fatalf("the first claim of %s: status %d, body %s; want 200", taken, recorder.Code, recorder.Body.String())
	}
	revision := rig.bucketRevision(taken)
	rig.reportsClaimRevision(taken, revision)
	recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":0}`, second, taken))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("a claim at revision 0 of a role %s already claims: status %d, body %s; want 409",
			first, recorder.Code, recorder.Body.String())
	}
	var answer struct {
		Holder        string `json:"holder"`
		ClaimRevision uint64 `json:"claim_revision"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the 409: %v; body %s", err, recorder.Body.String())
	}
	if answer.Holder != first || answer.ClaimRevision != revision {
		t.Fatalf("the 409 says holder %q at claim_revision %d; want %q at %d", answer.Holder, answer.ClaimRevision, first, revision)
	}
	if got := rig.holder(taken); got != first {
		t.Fatalf("after the refused claim role %s is held by %q, want %q", taken, got, first)
	}
	if rig.holdsRoleTopic(second, taken) {
		t.Fatalf("the refused claimant %s took role %s's topic into its interest record", second, taken)
	}
}

func TestALookupOfALapsedHolderReportsItsStandingClaimRevisionWhichThenClaims(t *testing.T) {
	t.Parallel()
	const (
		role     = "conditional-lapsed"
		lapsed   = "ses_cond_lapsed"
		claimant = "ses_cond_successor"
	)
	rig := newConditionalClaimRig(t, lapsed, claimant)

	if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, lapsed, role)); recorder.Code != http.StatusOK {
		t.Fatalf("the lapsing holder's claim: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	if err := rig.sessions.Delete(context.Background(), lapsed); err != nil {
		t.Fatalf("deregister %s: %v", lapsed, err)
	}
	stands := rig.bucketRevision(role)
	if stands == 0 {
		t.Fatalf("the role bucket holds no claim on %s after its holder was deregistered: a lookup releases none", role)
	}

	status, body := rig.lookup(role)
	if status != http.StatusNotFound || body["reason"] != "holder_lapsed" {
		t.Fatalf("GET /v1/roles/%s with its holder deregistered: status %d, body %v; want 404 holder_lapsed", role, status, body)
	}
	if revision, ok := body["claim_revision"].(float64); !ok || uint64(revision) != stands {
		t.Errorf("the lapsed answer reports claim_revision %v, want %d: the claim it left standing", body["claim_revision"], stands)
	}
	if got := rig.bucketRevision(role); got != stands {
		t.Fatalf("the role bucket holds %s's claim at revision %d after the lookup, want %d: a lookup takes nothing from a holder", role, got, stands)
	}

	if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":0}`, claimant, role)); recorder.Code != http.StatusConflict {
		t.Fatalf("a claim at revision 0 of a role whose claim stands: status %d, body %s; want 409", recorder.Code, recorder.Body.String())
	}
	if got := rig.holder(role); got != lapsed {
		t.Fatalf("role %s is held by %q after the refused claim, want the lapsed holder %q", role, got, lapsed)
	}

	if recorder := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":%d}`, claimant, role, stands)); recorder.Code != http.StatusOK {
		t.Fatalf("a claim at the standing revision of the lapsed role: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	if got := rig.holder(role); got != claimant {
		t.Fatalf("role %s is held by %q, want %q", role, got, claimant)
	}
}

func TestHolderConditionalRouteIsRegisteredAndProtectsAnotherHolder(t *testing.T) {
	t.Parallel()
	const role, first, other = "holder-mux", "ses_mux_first", "ses_mux_other"
	rig := newConditionalClaimRig(t, first, other)
	routes := http.NewServeMux()
	registerV1Routes(routes, rig.deps, "test-machine", logging.New("test"))
	claim := func(session string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q}`, session, role, session)
		req := httptest.NewRequest(http.MethodPost, "/v1/roles/set-if-holder", strings.NewReader(body))
		if _, pattern := routes.Handler(req); pattern != "/v1/roles/set-if-holder" {
			t.Fatalf("conditional route resolved to %q, want its own pattern", pattern)
		}
		answer := httptest.NewRecorder()
		routes.ServeHTTP(answer, req)
		return answer
	}
	if answer := claim(first); answer.Code != http.StatusOK {
		t.Fatalf("unheld role: %d %s, want 200", answer.Code, answer.Body.String())
	}
	if answer := claim(other); answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), `"holder":"ses_mux_first"`) {
		t.Fatalf("held role: %d %s, want 409 naming the holder", answer.Code, answer.Body.String())
	}
	if got := rig.holder(role); got != first {
		t.Fatalf("holder after refusal = %q, want %q", got, first)
	}
}

func TestHolderConditionalClaimOfAnUnreadableRecordStopsRetrying(t *testing.T) {
	t.Parallel()
	for i, tc := range unreadableRoleClaims {
		t.Run(tc.name, func(t *testing.T) {
			const claimant = "ses_conditional_unreadable"
			role := fmt.Sprintf("holder-unreadable-%d", i)
			rig := newConditionalClaimRig(t, claimant)
			if _, err := rig.roleKV.Put(role, []byte(tc.record)); err != nil {
				t.Fatalf("store unreadable claim: %v", err)
			}
			request := fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q}`, claimant, role, claimant)
			answer := rig.claim(request)
			assertUnreadableRoleClaimAnswer(t, answer, rig.registry, role, tc.record, tc.detail)
		})
	}
}
func TestHolderConditionalClaimDoesNotDisplaceAnotherSession(t *testing.T) {
	t.Parallel()
	const role, first, second = "holder-conditional", "ses_holder_first", "ses_holder_second"
	rig := newConditionalClaimRig(t, first, second)
	body := func(session string) string {
		return fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q}`, session, role, session)
	}
	for _, when := range []string{"unheld", "held by self"} {
		answer := rig.claim(body(first))
		if answer.Code != http.StatusOK || rig.holder(role) != first {
			t.Fatalf("%s: status %d, body %s, holder %q", when, answer.Code, answer.Body.String(), rig.holder(role))
		}
	}
	answer := rig.claim(body(second))
	if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), `"holder":"ses_holder_first"`) {
		t.Fatalf("held by another: status %d, body %s; want 409 naming %s", answer.Code, answer.Body.String(), first)
	}
	if got := rig.holder(role); got != first {
		t.Fatalf("holder after refusal: %q, want %q", got, first)
	}
}

func TestHolderConditionalClaimReadsTheLeaderBeforeRefusing(t *testing.T) {
	t.Parallel()
	const role, previous, current = "holder-copy-behind", "ses_old_holder", "ses_current_holder"
	rig := newConditionalClaimRig(t, previous, current)
	claim := func(session string) *httptest.ResponseRecorder {
		return rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"same-process"}`, session, role))
	}
	if answer := claim(previous); answer.Code != http.StatusOK {
		t.Fatalf("previous claim: %d %s", answer.Code, answer.Body.String())
	}
	stale, err := rig.roleKV.Get(role)
	if err != nil {
		t.Fatalf("read previous claim: %v", err)
	}
	if answer := claim(current); answer.Code != http.StatusOK {
		t.Fatalf("current claim: %d %s", answer.Code, answer.Body.String())
	}
	base := registryRoleKV(t, rig.registry)
	setRegistryRoleKV(t, rig.registry, staleRoleKV{KeyValue: base, role: role, stale: stale})
	t.Cleanup(func() { setRegistryRoleKV(t, rig.registry, base) })
	direct, err := rig.registry.RoleClaim(context.Background(), role)
	if err != nil || direct.HolderSessionID != previous {
		t.Fatalf("UNKNOWN: direct read returned %q, %v, want stale %q", direct.HolderSessionID, err, previous)
	}
	for _, soft := range []bool{false, true} {
		answer := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q,"client_instance_id":"same-process","soft":%t}`, current, role, current, soft))
		if answer.Code != http.StatusOK {
			t.Fatalf("current holder's conditional retry (soft=%t) behind stale replica: %d %s, want 200", soft, answer.Code, answer.Body.String())
		}
	}
}

func TestHardRoleClaimWritesWhenReplicaLags(t *testing.T) {
	t.Parallel()
	const role, previous, current, replacement = "hard-copy-behind", "ses_hard_old", "ses_hard_current", "ses_hard_new"
	rig := newConditionalClaimRig(t, previous, current, replacement)
	claim := func(session string) *httptest.ResponseRecorder {
		return rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, session, role))
	}
	if answer := claim(previous); answer.Code != http.StatusOK {
		t.Fatalf("previous claim: %d %s", answer.Code, answer.Body.String())
	}
	stale, err := rig.roleKV.Get(role)
	if err != nil {
		t.Fatalf("read previous claim: %v", err)
	}
	if answer := claim(current); answer.Code != http.StatusOK {
		t.Fatalf("current claim: %d %s", answer.Code, answer.Body.String())
	}
	base := registryRoleKV(t, rig.registry)
	setRegistryRoleKV(t, rig.registry, staleRoleKV{KeyValue: base, role: role, stale: stale})
	t.Cleanup(func() { setRegistryRoleKV(t, rig.registry, base) })
	direct, err := rig.registry.RoleClaim(context.Background(), role)
	if err != nil || direct.HolderSessionID != previous {
		t.Fatalf("UNKNOWN: direct read returned %q, %v, want stale %q", direct.HolderSessionID, err, previous)
	}
	if answer := claim(replacement); answer.Code != http.StatusOK {
		t.Fatalf("hard claim behind stale replica: %d %s, want 200", answer.Code, answer.Body.String())
	}
	leader, err := rig.registry.RoleClaimFromLeader(context.Background(), role)
	if err != nil || leader.HolderSessionID != replacement {
		t.Fatalf("leader holder = %q, %v, want %q", leader.HolderSessionID, err, replacement)
	}
}

func TestHolderConditionOnlyOnConditionalRouteAndTrimsIdentity(t *testing.T) {
	t.Parallel()
	rig := newConditionalClaimRig(t, "ses_trim")
	body := `{"session_id":" ses_trim ","role":"trim-holder","if_holder_session_id":" ses_trim "}`
	for _, condition := range []string{`" ses_trim "`, `""`, `null`} {
		old := httptest.NewRecorder()
		oldBody := fmt.Sprintf(`{"session_id":"ses_trim","role":"trim-holder","if_holder_session_id":%s}`, condition)
		rig.set.ServeHTTP(old, httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(oldBody)))
		if old.Code != http.StatusBadRequest {
			t.Fatalf("legacy route with condition %s: %d %s, want 400", condition, old.Code, old.Body.String())
		}
	}
	answer := rig.claim(body)
	if answer.Code != http.StatusOK || rig.holder("trim-holder") != "ses_trim" {
		t.Fatalf("conditional route with padded identity: %d %s, holder %q", answer.Code, answer.Body.String(), rig.holder("trim-holder"))
	}
}

type staleLostWriteKV struct {
	staleRoleKV
	replacement []byte
	injected    bool
}

func (kv *staleLostWriteKV) Update(key string, value []byte, revision uint64) (uint64, error) {
	if lost, err := kv.loseFirstUpdate(key); lost {
		return 0, err
	}
	return kv.KeyValue.Update(key, value, revision)
}

func (kv *staleLostWriteKV) loseFirstUpdate(key string) (bool, error) {
	if key != kv.role || kv.injected {
		return false, nil
	}
	kv.injected = true
	if _, err := kv.KeyValue.Put(key, kv.replacement); err != nil {
		return true, err
	}
	return true, errors.New("claim write response lost")
}

func TestConditionalClaimDoesNotReportSuccessFromStaleReplicaAfterLostWrite(t *testing.T) {
	t.Parallel()
	const role, claimant, other = "lost-write-stale", "ses_lost_writer", "ses_lost_other"
	rig := newConditionalClaimRig(t, claimant, other)
	body := fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"same-process"}`, claimant, role)
	if answer := rig.claim(body); answer.Code != http.StatusOK {
		t.Fatalf("initial claim: %d %s", answer.Code, answer.Body.String())
	}
	stale, err := rig.roleKV.Get(role)
	if err != nil {
		t.Fatalf("read initial claim: %v", err)
	}
	record, err := json.Marshal(store.RoleClaim{HolderSessionID: other})
	if err != nil {
		t.Fatalf("encode competing claim: %v", err)
	}
	base := registryRoleKV(t, rig.registry)
	racing := &staleLostWriteKV{
		staleRoleKV: staleRoleKV{KeyValue: base, role: role, stale: stale},
		replacement: record,
	}
	setRegistryRoleKV(t, rig.registry, racing)
	t.Cleanup(func() { setRegistryRoleKV(t, rig.registry, base) })
	answer := rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"same-process","if_holder_session_id":%q}`, claimant, role, claimant))
	if !racing.injected {
		t.Fatal("UNKNOWN: the conditional claim did not reach the faulted write")
	}
	if answer.Code == http.StatusOK {
		t.Fatalf("claim answered success after another session took the role: %s", answer.Body.String())
	}
	leader, err := rig.registry.RoleClaimFromLeader(context.Background(), role)
	if err != nil || leader.HolderSessionID != other {
		t.Fatalf("leader holder = %q, %v, want %q", leader.HolderSessionID, err, other)
	}
}

func TestConditionalRetryAcceptsPredecessorButRefusesAThirdSession(t *testing.T) {
	t.Parallel()
	const role, predecessor, claimant, third = "conditional-predecessor", "ses_predecessor", "ses_claimant", "ses_third"
	rig := newConditionalClaimRig(t, predecessor, claimant, third)
	hard := func(session string) *httptest.ResponseRecorder {
		return rig.claim(fmt.Sprintf(`{"session_id":%q,"role":%q}`, session, role))
	}
	if answer := hard(predecessor); answer.Code != http.StatusOK {
		t.Fatalf("predecessor claim: %d %s", answer.Code, answer.Body.String())
	}
	retry := fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q,"previous_session_id":%q}`, claimant, role, claimant, predecessor)
	answer := rig.claim(retry)
	if answer.Code != http.StatusOK || rig.holder(role) != claimant {
		t.Fatalf("retry while predecessor holds role: %d %s, holder %q; want claimant", answer.Code, answer.Body.String(), rig.holder(role))
	}
	if answer := hard(third); answer.Code != http.StatusOK {
		t.Fatalf("third session claim: %d %s", answer.Code, answer.Body.String())
	}
	answer = rig.claim(retry)
	if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), `"holder":"ses_third"`) {
		t.Fatalf("retry while third session holds role: %d %s, want 409 naming third", answer.Code, answer.Body.String())
	}
	if got := rig.holder(role); got != third {
		t.Fatalf("holder after refusal: %q, want %q", got, third)
	}
}

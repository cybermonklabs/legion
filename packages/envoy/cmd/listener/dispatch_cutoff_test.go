package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type kvRecordSnapshot struct {
	present  bool
	revision uint64
	value    []byte
}

func readKVSnapshot(t *testing.T, rig *knownSessionRig, bucket, key string) kvRecordSnapshot {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bucket)
	if err != nil {
		t.Fatalf("open KV bucket %s: %v", bucket, err)
	}
	entry, err := kv.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return kvRecordSnapshot{}
	}
	if err != nil {
		t.Fatalf("read %s from %s: %v", key, bucket, err)
	}
	return kvRecordSnapshot{
		present:  true,
		revision: entry.Revision(),
		value:    bytes.Clone(entry.Value()),
	}
}

func (s kvRecordSnapshot) requireEqual(t *testing.T, label string, got kvRecordSnapshot) {
	t.Helper()
	if s.present != got.present || s.revision != got.revision || !bytes.Equal(s.value, got.value) {
		t.Fatalf("%s mutated: before=(present=%t rev=%d value=%q), after=(present=%t rev=%d value=%q)",
			label, s.present, s.revision, s.value, got.present, got.revision, got.value)
	}
}

type cutoffStateSnapshot struct {
	roles          map[string]kvRecordSnapshot
	interest       kvRecordSnapshot
	session        kvRecordSnapshot
	known          kvRecordSnapshot
	consumerExists bool
	consumerFilter []string
}

func snapshotCutoffState(t *testing.T, rig *knownSessionRig, sessionID string, roles ...string) cutoffStateSnapshot {
	t.Helper()
	snap := cutoffStateSnapshot{
		roles:    make(map[string]kvRecordSnapshot, len(roles)),
		interest: readKVSnapshot(t, rig, bus.InterestBucket, sessionID),
		session:  readKVSnapshot(t, rig, bus.SessionBucket, sessionID),
		known:    readKVSnapshot(t, rig, bus.KnownSessionBucket, sessionID),
	}
	for _, role := range roles {
		snap.roles[role] = readKVSnapshot(t, rig, bus.RoleClaimBucket, role)
	}
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	switch {
	case errors.Is(err, bus.ErrSessionConsumerNotFound):
	case err != nil:
		t.Fatalf("read consumer info for %s: %v", sessionID, err)
	default:
		snap.consumerExists = true
		filters := slices.Clone(info.Config.FilterSubjects)
		if info.Config.FilterSubject != "" {
			filters = append(filters, info.Config.FilterSubject)
		}
		slices.Sort(filters)
		snap.consumerFilter = filters
	}
	return snap
}

func (s cutoffStateSnapshot) requireUnchanged(t *testing.T, action string, after cutoffStateSnapshot) {
	t.Helper()
	for role, beforeRole := range s.roles {
		beforeRole.requireEqual(t, action+" role claim "+role, after.roles[role])
	}
	s.interest.requireEqual(t, action+" interest row", after.interest)
	s.session.requireEqual(t, action+" session registration", after.session)
	s.known.requireEqual(t, action+" known-session record", after.known)
	if s.consumerExists != after.consumerExists || !slices.Equal(s.consumerFilter, after.consumerFilter) {
		t.Fatalf("%s mutated consumer: before=(exists=%t filters=%v), after=(exists=%t filters=%v)",
			action, s.consumerExists, s.consumerFilter, after.consumerExists, after.consumerFilter)
	}
}

func serveCutoff(mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func requireUseSessionListener(t *testing.T, action string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusForbidden {
		t.Fatalf("%s: status = %d, want 403; Retry-After=%q; body=%s",
			action, rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
	if retryAfter := rec.Header().Get("Retry-After"); retryAfter != "" {
		t.Fatalf("%s: Retry-After = %q, want empty (permanent refusal)", action, retryAfter)
	}
	var got listenerwire.APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%s: decode APIError %q: %v", action, rec.Body.String(), err)
	}
	if got.Code != listenerwire.CodeUseSessionListener {
		t.Fatalf("%s: APIError = %+v, want Code=%q", action, got, listenerwire.CodeUseSessionListener)
	}
}

func setupHeldRoleSession(t *testing.T, rig *knownSessionRig, sessionID, instanceID string, ordinaryTopics []string, roles ...string) {
	t.Helper()
	rig.register(t, sessionID, map[string]any{
		"topics":             ordinaryTopics,
		"client_instance_id": instanceID,
	})
	for _, role := range roles {
		body := fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, sessionID, role, instanceID)
		rig.post(t, "/v1/roles/set", body)
	}
	testwait.Eventually(t, "role claim cache to hold all claimed roles for "+sessionID, func() bool {
		held, err := rig.harness.registry.RolesHeldBy(sessionID)
		if err != nil {
			return false
		}
		for _, role := range roles {
			if !slices.Contains(held, role) {
				return false
			}
		}
		return true
	})
}

func TestDispatchListenerCutoffRefusesRoleAndRegistrationWritesWithoutSideEffects(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const (
		holderSession  = "ses_cutoff_holder"
		holderInstance = "inst_cutoff_holder"
		freshSession   = "ses_cutoff_fresh"
		legacyRole     = "planner"
		projectRole    = "INFRA.reviewer"
		unclaimedRole  = "architect"
		issueTopic     = "notifications.dispatch.issue.INFRA-9913.>"
		docTopic       = "notifications.dispatch.document.INFRA.doc-1.>"
	)
	setupHeldRoleSession(t, rig, holderSession, holderInstance, []string{issueTopic, docTopic}, legacyRole, projectRole)

	rig.deps.dispatchListener = true
	rig.deps.roleControlCutover = true

	allRoles := []string{legacyRole, projectRole, unclaimedRole}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
		target string
	}{
		{
			name:   "POST /v1/roles/set unclaimed role",
			method: http.MethodPost,
			path:   "/v1/roles/set",
			body:   fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, holderSession, unclaimedRole, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/roles/set soft reclaim of held role",
			method: http.MethodPost,
			path:   "/v1/roles/set",
			body:   fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q,"soft":true}`, holderSession, legacyRole, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/roles/set-if-holder",
			method: http.MethodPost,
			path:   "/v1/roles/set-if-holder",
			body:   fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q,"client_instance_id":%q}`, holderSession, legacyRole, holderSession, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/interests/subscribe existing role holder",
			method: http.MethodPost,
			path:   "/v1/interests/subscribe",
			body:   fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":"re-register","topics":[%q],"client_instance_id":%q,"delivery":{"consumer":true,"epoch":"epoch-2"}}`, holderSession, issueTopic, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/interests/subscribe fresh session",
			method: http.MethodPost,
			path:   "/v1/interests/subscribe",
			body:   fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":"new","topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-fresh"}}`, freshSession, issueTopic),
			target: freshSession,
		},
		{
			name:   "POST /v1/interests/unsubscribe empty topics array",
			method: http.MethodPost,
			path:   "/v1/interests/unsubscribe",
			body:   fmt.Sprintf(`{"session_id":%q,"topics":[],"client_instance_id":%q}`, holderSession, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/interests/unsubscribe omitted topics",
			method: http.MethodPost,
			path:   "/v1/interests/unsubscribe",
			body:   fmt.Sprintf(`{"session_id":%q,"client_instance_id":%q}`, holderSession, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/interests/unsubscribe mixed ordinary and legacy role topic",
			method: http.MethodPost,
			path:   "/v1/interests/unsubscribe",
			body:   fmt.Sprintf(`{"session_id":%q,"topics":[%q,%q],"client_instance_id":%q}`, holderSession, issueTopic, contracts.RoleTopicPrefix+legacyRole, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/interests/unsubscribe mixed ordinary and project-qualified role topic",
			method: http.MethodPost,
			path:   "/v1/interests/unsubscribe",
			body:   fmt.Sprintf(`{"session_id":%q,"topics":[%q,%q],"client_instance_id":%q}`, holderSession, issueTopic, contracts.RoleTopicPrefix+projectRole, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/interests/unsubscribe NONE-qualified role topic",
			method: http.MethodPost,
			path:   "/v1/interests/unsubscribe",
			body:   fmt.Sprintf(`{"session_id":%q,"topics":[%q,%q],"client_instance_id":%q}`, holderSession, issueTopic, contracts.RoleTopicPrefix+contracts.NoProject+"."+legacyRole, holderInstance),
			target: holderSession,
		},
		{
			name:   "POST /v1/interests/unsubscribe wildcard-project role topic",
			method: http.MethodPost,
			path:   "/v1/interests/unsubscribe",
			body:   fmt.Sprintf(`{"session_id":%q,"topics":[%q,%q],"client_instance_id":%q}`, holderSession, issueTopic, contracts.RoleTopicPrefix+"*."+legacyRole, holderInstance),
			target: holderSession,
		},
		{
			name:   "DELETE /v1/interests/{session} of role-holding session",
			method: http.MethodDelete,
			path:   "/v1/interests/" + holderSession,
			target: holderSession,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := snapshotCutoffState(t, rig, tc.target, allRoles...)
			rec := serveCutoff(rig.mux, tc.method, tc.path, tc.body)
			requireUseSessionListener(t, tc.name, rec)
			after := snapshotCutoffState(t, rig, tc.target, allRoles...)
			before.requireUnchanged(t, tc.name, after)
		})
	}

	for _, path := range []string{"/v1/roles/set", "/v1/roles/set-if-holder", "/v1/interests/subscribe", "/v1/interests/unsubscribe"} {
		rec := serveCutoff(rig.mux, http.MethodGet, path, "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s: status = %d, want 405; body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestDispatchListenerCutoffAllowsNonRoleUnsubscribeWhileKeepingRoleIntact(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	const (
		sessionID  = "ses_cutoff_nonrole_unsub"
		instanceID = "inst_cutoff_nonrole"
		role       = "planner"
		issueTopic = "notifications.dispatch.issue.INFRA-9913.>"
		docTopic   = "notifications.dispatch.document.INFRA.doc-1.>"
	)
	setupHeldRoleSession(t, rig, sessionID, instanceID, []string{issueTopic, docTopic}, role)

	rig.deps.dispatchListener = true
	rig.deps.roleControlCutover = true

	beforeRole := readKVSnapshot(t, rig, bus.RoleClaimBucket, role)
	body := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, sessionID, issueTopic)
	rec := serveCutoff(rig.mux, http.MethodPost, "/v1/interests/unsubscribe", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("non-role unsubscribe on cutover Dispatch listener: status=%d want 200; body=%s", rec.Code, rec.Body.String())
	}
	var answer listenerwire.UnsubscribeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode unsubscribe answer %q: %v", rec.Body.String(), err)
	}
	if !slices.Contains(answer.Removed, issueTopic) {
		t.Fatalf("removed = %v, want %q included", answer.Removed, issueTopic)
	}

	afterRole := readKVSnapshot(t, rig, bus.RoleClaimBucket, role)
	beforeRole.requireEqual(t, "role claim after non-role unsubscribe", afterRole)

	interest, err := rig.harness.registry.ReadInterestFromLeader(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read interest row after non-role unsubscribe: %v", err)
	}
	for _, form := range contracts.TopicForms(issueTopic) {
		if slices.Contains(interest.Topics, form) {
			t.Fatalf("interest topics still contain removed issue topic %q: %v", form, interest.Topics)
		}
	}
	if !slices.Contains(interest.Topics, docTopic) || !slices.Contains(interest.Topics, contracts.RoleTopicPrefix+role) {
		t.Fatalf("interest topics = %v; want %q and %q intact", interest.Topics, docTopic, contracts.RoleTopicPrefix+role)
	}
	known := rig.record(t, sessionID)
	for _, form := range contracts.TopicForms(issueTopic) {
		if slices.Contains(known.Topics, form) {
			t.Fatalf("known-session topics still contain removed issue topic %q: %v", form, known.Topics)
		}
	}
	filters := rig.filters(t, sessionID)
	for _, form := range contracts.TopicForms(issueTopic) {
		if slices.Contains(filters, form) {
			t.Fatalf("consumer filters still contain removed issue topic %q: %v", form, filters)
		}
	}
}

func TestDispatchListenerCutoffAdminDeleteFailsClosedOnUnreadyRoleViewAndAllowsNonRoleSession(t *testing.T) {
	t.Parallel()
	t.Run("non-role session DELETE succeeds", func(t *testing.T) {
		t.Parallel()
		rig := newKnownSessionRig(t)
		const (
			sessionID  = "ses_cutoff_admin_norole"
			issueTopic = "notifications.dispatch.issue.INFRA-9913.>"
		)
		rig.register(t, sessionID, map[string]any{"topics": []string{issueTopic}})
		testwait.Eventually(t, "role view ready", func() bool {
			return rig.harness.registry.RoleViewErr() == nil
		})
		rig.deps.dispatchListener = true
		rig.deps.roleControlCutover = true

		rec := serveCutoff(rig.mux, http.MethodDelete, "/v1/interests/"+sessionID, "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE /v1/interests/%s for non-role session: status=%d want 204; body=%s", sessionID, rec.Code, rec.Body.String())
		}
		interest, err := rig.harness.registry.ReadInterestFromLeader(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read interest row after admin delete: %v", err)
		}
		if len(interest.Topics) != 0 {
			t.Fatalf("interest topics after admin delete = %v, want empty", interest.Topics)
		}
	})

	t.Run("role view unready fails closed without writing", func(t *testing.T) {
		t.Parallel()
		rig := newKnownSessionRig(t)
		const (
			sessionID  = "ses_cutoff_admin_unready"
			instanceID = "inst_cutoff_unready"
			role       = "planner"
			issueTopic = "notifications.dispatch.issue.INFRA-9913.>"
		)
		setupHeldRoleSession(t, rig, sessionID, instanceID, []string{issueTopic}, role)
		before := snapshotCutoffState(t, rig, sessionID, role)

		refuseRoleClaimView(t, rig.harness.registry)
		if rig.harness.registry.RoleViewErr() == nil {
			t.Fatal("control: RoleViewErr() is nil after refuseRoleClaimView")
		}
		rig.deps.dispatchListener = true
		rig.deps.roleControlCutover = true

		rec := serveCutoff(rig.mux, http.MethodDelete, "/v1/interests/"+sessionID, "")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("DELETE /v1/interests/%s with unready role view: status=%d want 503; body=%s", sessionID, rec.Code, rec.Body.String())
		}
		after := snapshotCutoffState(t, rig, sessionID, role)
		before.requireUnchanged(t, "DELETE with unready role view", after)
	})
}

func TestDispatchListenerCutoffDoesNotRefuseBeforeCutoverOrOnSessionListener(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		dispatchListener   bool
		roleControlCutover bool
	}{
		{"dispatch listener before cutover", true, false},
		{"ordinary session listener after cutover", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t)
			rig.deps.dispatchListener = tc.dispatchListener
			rig.deps.roleControlCutover = tc.roleControlCutover

			const (
				sessionID  = "ses_cutoff_allowed"
				instanceID = "inst_cutoff_allowed"
				roleA      = "planner"
				roleB      = "reviewer"
				issueTopic = "notifications.dispatch.issue.INFRA-9913.>"
			)
			rig.register(t, sessionID, map[string]any{
				"topics":             []string{issueTopic},
				"client_instance_id": instanceID,
			})
			rig.post(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, sessionID, roleA, instanceID))
			rig.post(t, "/v1/roles/set-if-holder", fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q,"client_instance_id":%q}`, sessionID, roleA, sessionID, instanceID))
			rig.post(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, sessionID, roleB, instanceID))

			unsubRole := serveCutoff(rig.mux, http.MethodPost, "/v1/interests/unsubscribe",
				fmt.Sprintf(`{"session_id":%q,"topics":[%q],"client_instance_id":%q}`, sessionID, contracts.RoleTopicPrefix+roleA, instanceID))
			if unsubRole.Code != http.StatusOK {
				t.Fatalf("role unsubscribe: status=%d want 200; body=%s", unsubRole.Code, unsubRole.Body.String())
			}

			del := serveCutoff(rig.mux, http.MethodDelete, "/v1/interests/"+sessionID, "")
			if del.Code != http.StatusNoContent {
				t.Fatalf("DELETE /v1/interests/%s: status=%d want 204; body=%s", sessionID, del.Code, del.Body.String())
			}
			claimB := readKVSnapshot(t, rig, bus.RoleClaimBucket, roleB)
			if claimB.present {
				t.Fatalf("role %s claim still present after DELETE on non-cutoff listener: rev=%d", roleB, claimB.revision)
			}
		})
	}
}

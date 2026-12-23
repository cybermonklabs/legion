package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	nats "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const releaseKeptTopic = "notifications.team.release"

type roleClaimReleaseRig struct {
	registry *store.Registry
	routes   *http.ServeMux
	session  string
	role     string
}

func newRoleClaimReleaseRig(t *testing.T, sessionID, role, instance string) *roleClaimReleaseRig {
	t.Helper()
	registry, sessions := setupSessionsTest(t, nil, nil)
	registerInstance(t, sessions, sessionID, holdingProcess)
	if _, err := registry.UpsertWithin(testwait.Context(t), store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{releaseKeptTopic}, nil); err != nil {
		t.Fatalf("register %s's interests: %v", sessionID, err)
	}
	claim := store.RoleClaimRequest{SessionID: sessionID, MachineID: "test-machine", ClientInstanceID: instance, Role: role}
	if _, err := registry.SetRoleWithPrevious(testwait.Context(t), claim); err != nil {
		t.Fatalf("claim %s for %s as %q: %v", role, sessionID, instance, err)
	}
	rig := &roleClaimReleaseRig{
		registry: registry,
		routes:   http.NewServeMux(),
		session:  sessionID,
		role:     role,
	}
	registerV1Routes(rig.routes, holdRouteBounds(&listenerDeps{client: setupPublishTestClient(t), registry: registry, sessions: sessions}), "test-machine", logging.New("test"))
	rig.assertHolder(t, sessionID)
	rig.assertTopics(t, releaseKeptTopic, contracts.RoleTopicPrefix+role)
	return rig
}

func (r *roleClaimReleaseRig) unsubscribe(instance string, topics ...string) *httptest.ResponseRecorder {
	quoted := make([]string, 0, len(topics))
	for _, topic := range topics {
		quoted = append(quoted, fmt.Sprintf("%q", topic))
	}
	body := fmt.Sprintf(`{"session_id":%q,"topics":[%s],"client_instance_id":%q}`, r.session, strings.Join(quoted, ","), instance)
	recorder := httptest.NewRecorder()
	r.routes.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(body)))
	return recorder
}

func (r *roleClaimReleaseRig) remove() *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	r.routes.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+r.session, nil))
	return recorder
}

func (r *roleClaimReleaseRig) assertHolder(t *testing.T, want string) {
	t.Helper()
	holder, err := r.registry.RoleHolder(r.role)
	if err != nil {
		t.Fatalf("read %s's holder: %v", r.role, err)
	}
	if holder != want {
		t.Fatalf("%s's holder = %q, want %q", r.role, holder, want)
	}
}

func (r *roleClaimReleaseRig) assertTopics(t *testing.T, want ...string) {
	t.Helper()
	item, err := r.registry.Get(testwait.Context(t), r.session)
	if err != nil {
		t.Fatalf("read %s's interest record: %v", r.session, err)
	}
	got := slices.Sorted(slices.Values(item.Topics))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%s's topics = %v, want %v", r.session, got, want)
	}
}

func (r *roleClaimReleaseRig) assertNoRecord(t *testing.T) {
	t.Helper()
	if _, err := r.registry.Get(testwait.Context(t), r.session); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("read %s's interest record after its removal: %v, want it gone", r.session, err)
	}
}

func (r *roleClaimReleaseRig) assertRemoved(t *testing.T, recorder *httptest.ResponseRecorder, want ...string) {
	t.Helper()
	body := recorder.Body.String()
	if strings.Contains(body, `"removed":null`) {
		t.Fatalf("body = %s, want removed written as a list, never null", body)
	}
	var answer struct {
		Removed []string `json:"removed"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	got := slices.Sorted(slices.Values(answer.Removed))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("removed = %v, want %v; body %s", got, want, body)
	}
}

// An unsubscribe naming the process the claim names frees the role, and removes the topics it
// named from the record as it always has. The instance is trimmed on the way in, as session_id
// is, so a client that pads the field still hands its own role back.
func TestAnUnsubscribeNamingTheClaimsProcessFreesTheRoleAndRemovesItsTopics(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_release_own_process"
		role      = "legion-controller"
	)
	rig := newRoleClaimReleaseRig(t, sessionID, role, holdingProcess)

	recorder := rig.unsubscribe("  "+holdingProcess+"  ", contracts.RoleTopicPrefix+role)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	rig.assertRemoved(t, recorder, contracts.RoleTopicPrefix+role)
	rig.assertHolder(t, "")
	rig.assertTopics(t, releaseKeptTopic)
}

// The incident this guards, on the release side: a second process that resumed the holder's
// session id hands back a role it does not hold, and a client that cannot say which process it
// is does the same. Neither frees the live holder's claim, and both are answered 200.
//
// The claim stands, so the role's lane topic stays in the session's interest record: one record
// serves every process running under one session id, and that topic is the interest half of a
// claim this release may not free. Every other topic the request names is
// removed as it always was, which is what the topic of the holder's own, named beside the
// lane's, reads here.
func TestAnUnsubscribeThatDoesNotNameTheClaimsProcessFreesNoRole(t *testing.T) {
	t.Parallel()
	const role = "legion-controller"
	for name, instance := range map[string]string{
		"a second process of that session": secondProcess,
		"a request that states no process": "",
		"an instance of nothing but space": "   ",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("the role's own topic", func(t *testing.T) {
				t.Parallel()
				rig := newRoleClaimReleaseRig(t, "ses_release_other_topic", role, holdingProcess)

				recorder := rig.unsubscribe(instance, releaseKeptTopic, contracts.RoleTopicPrefix+role)

				if recorder.Code != http.StatusOK {
					t.Fatalf("status = %d, body %s; want 200", recorder.Code, recorder.Body.String())
				}
				rig.assertRemoved(t, recorder, releaseKeptTopic)
				rig.assertHolder(t, "ses_release_other_topic")
				rig.assertTopics(t, contracts.RoleTopicPrefix+role)
			})
			t.Run("every topic the session has", func(t *testing.T) {
				t.Parallel()
				rig := newRoleClaimReleaseRig(t, "ses_release_other_all", role, holdingProcess)

				recorder := rig.unsubscribe(instance)

				if recorder.Code != http.StatusOK {
					t.Fatalf("status = %d, body %s; want 200", recorder.Code, recorder.Body.String())
				}
				rig.assertHolder(t, "ses_release_other_all")
				rig.assertNoRecord(t)
			})
		})
	}
}

// What the route answers as removed, over the three shapes a release has. The answer is the
// topics the store took out of the record (store.Registry.Remove), never the topics the request
// named: the two differ over a role lane topic the record kept, where echoing the request would
// tell the client a topic left its record while the record still holds it. The empty list is the
// answer wherever nothing left the record, and null is never written.
func TestUnsubscribeAnswersTheTopicsItRemoved(t *testing.T) {
	t.Parallel()
	const role = "legion-controller"
	roleTopic := contracts.RoleTopicPrefix + role
	for name, tc := range map[string]struct {
		sessionID   string
		instance    string
		topics      []string
		wantRemoved []string
		wantHolder  string
		wantTopics  []string
	}{
		"a release that frees the claim it names": {
			sessionID:   "ses_answer_frees_claim",
			instance:    holdingProcess,
			topics:      []string{releaseKeptTopic, roleTopic},
			wantRemoved: []string{releaseKeptTopic, roleTopic},
		},
		"a release whose every named topic is kept": {
			sessionID:  "ses_answer_keeps_every_topic",
			instance:   secondProcess,
			topics:     []string{roleTopic},
			wantHolder: "ses_answer_keeps_every_topic",
			wantTopics: []string{releaseKeptTopic, roleTopic},
		},
		"a deregistration, which names no topic": {
			sessionID: "ses_answer_deregisters",
			instance:  holdingProcess,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleClaimReleaseRig(t, tc.sessionID, role, holdingProcess)

			recorder := rig.unsubscribe(tc.instance, tc.topics...)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, body %s; want 200", recorder.Code, recorder.Body.String())
			}
			rig.assertRemoved(t, recorder, tc.wantRemoved...)
			rig.assertHolder(t, tc.wantHolder)
			if len(tc.wantTopics) == 0 {
				rig.assertNoRecord(t)
				return
			}
			rig.assertTopics(t, tc.wantTopics...)
		})
	}
}

// The administrator's removal frees the role whoever holds it: it names no process and forces
// the release (store.RoleReleaseAuthority.Force), which is what clears the roles of a client
// that has gone away. It frees a claim naming a process and one naming none alike, and the
// session's interest record goes with it.
func TestTheAdministratorsDeleteFreesTheRoleClaimWhoeverHoldsIt(t *testing.T) {
	t.Parallel()
	const role = "legion-controller"
	for name, tc := range map[string]struct {
		sessionID string
		instance  string
	}{
		"a claim naming the session's own process": {sessionID: "ses_release_admin_named", instance: holdingProcess},
		"a claim naming no process":                {sessionID: "ses_release_admin_unnamed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleClaimReleaseRig(t, tc.sessionID, role, tc.instance)

			recorder := rig.remove()

			if recorder.Code != http.StatusNoContent {
				t.Fatalf("status = %d, body %s; want 204", recorder.Code, recorder.Body.String())
			}
			rig.assertHolder(t, "")
			rig.assertNoRecord(t)
		})
	}
}

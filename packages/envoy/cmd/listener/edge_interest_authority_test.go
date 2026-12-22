package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

func TestSharedInterestRemovalRequiresAnUnboundSession(t *testing.T) {
	t.Parallel()
	const (
		id       = "ses_interest_authority"
		project  = "PRIV"
		role     = "PRIV.lead-reviewer"
		process  = "interest-authority-process"
		interest = "notifications.dispatch.issue.PRIV.>"
		lane     = contracts.RoleTopicPrefix + role
	)
	for _, route := range []struct {
		name, method, path, body string
		status                   int
		partial                  bool
	}{
		{"delete", http.MethodDelete, "/v1/interests/" + id, "", http.StatusNoContent, false},
		{"unsubscribe all", http.MethodPost, "/v1/interests/unsubscribe",
			fmt.Sprintf(`{"session_id":%q,"client_instance_id":%q}`, id, process), http.StatusOK, false},
		{"unsubscribe role", http.MethodPost, "/v1/interests/unsubscribe",
			fmt.Sprintf(`{"session_id":%q,"client_instance_id":%q,"topics":[%q]}`, id, process, lane), http.StatusOK, true},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, bound := range []bool{true, false} {
				name := "unbound"
				if bound {
					name = "edge bound"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					var projects []string
					if bound {
						projects = []string{project}
					}
					rig := newEdgeRigServing(t, projects)
					owner := rig.personToken(id, project)
					registration := fmt.Sprintf(`{"session_id":%q,"client_instance_id":%q,"self_subscribed":true,"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, id, process, interest)
					requireStatus(t, rig.call(t, http.MethodPost, owner, "/v1/interests/subscribe", registration), http.StatusOK, "owner registration")
					claim := fmt.Sprintf(`{"session_id":%q,"client_instance_id":%q,"role":%q}`, id, process, role)
					requireStatus(t, rig.call(t, http.MethodPost, owner, "/v1/roles/set", claim), http.StatusOK, "owner role claim")

					ctx := t.Context()
					entry, found, err := rig.deps.sessions.StoredByWriter(ctx, id)
					if err != nil || !found || !slices.Equal(entry.Projects, []string{project}) ||
						(bound && !entry.BoundTo("token-"+id)) || (!bound && entry.Edge != nil) {
						t.Fatalf("registration before removal: found=%v projects=%v token=%q error=%v", found, entry.Projects, entry.Edge.Token(), err)
					}
					registry := rig.deps.registry
					before, revision, err := registry.RefreshAt(ctx, id)
					if err != nil || !slices.Contains(before.Topics, interest) || !slices.Contains(before.Topics, lane) {
						t.Fatalf("interest record before removal: %v (%v); want %s and %s", before.Topics, err, interest, lane)
					}
					grant, err := registry.RoleClaim(ctx, role)
					if err != nil || !grant.HeldByProcess(process) || grant.HolderSessionID != id || grant.Revision == 0 {
						t.Fatalf("claim before removal: %+v (%v); want %s held by %s", grant, err, role, process)
					}

					// The shared credential names the same session, person and project as the edge token.
					const sharedToken = "shared-interest-authority"
					identity := sessionAnswer(id, "outside@example.com", rig.caller.JKT())
					identity.Projects = []string{project}
					rig.broker.Says(sharedToken, identity)
					shared := apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, rig.broker), logger: rig.harness.config.logger}, rig.mux)
					callShared := func() *httptest.ResponseRecorder {
						response := httptest.NewRecorder()
						shared.ServeHTTP(response, brokerTokenRequest(t, rig.caller, route.method, route.path, sharedToken, route.body))
						return response
					}
					if route.partial && !bound {
						restore := rig.deps.sessions.SetStoredByWriterSeamForTest(id, session.SessionEntry{}, false, context.DeadlineExceeded)
						response := callShared()
						restore()
						requireStatus(t, response, http.StatusServiceUnavailable, "shared unsubscribe when the binding read fails")
						stillHeld, err := registry.RoleClaim(ctx, role)
						if err != nil || stillHeld.Revision != grant.Revision {
							t.Fatalf("claim after unanswered binding read: %+v (%v); want revision %d", stillHeld, err, grant.Revision)
						}
					}
					response := callShared()
					if bound {
						requireEdgeRefusal(t, response, http.StatusForbidden, "session_not_bound", "shared interest removal of edge session")
						entry, found, err := rig.deps.sessions.StoredByWriter(ctx, id)
						if err != nil || !found || !entry.BoundTo("token-"+id) {
							t.Errorf("edge binding after refusal: found=%v token=%q error=%v", found, entry.Edge.Token(), err)
						}
						after, afterRevision, err := registry.RefreshAt(ctx, id)
						if err != nil || afterRevision != revision || !slices.Equal(after.Topics, before.Topics) {
							t.Errorf("interest record after refusal: revision %d topics %v (%v); want revision %d topics %v", afterRevision, after.Topics, err, revision, before.Topics)
						}
						stillHeld, err := registry.RoleClaim(ctx, role)
						if err != nil || stillHeld.Revision != grant.Revision || stillHeld.HolderSessionID != id {
							t.Errorf("claim after refusal: %+v (%v); want revision %d held by %s", stillHeld, err, grant.Revision, id)
						}
						response = rig.call(t, route.method, owner, route.path, route.body)
					}
					requireStatus(t, response, route.status, "authorized interest removal")
					cleared, err := registry.RoleClaim(ctx, role)
					if err != nil || cleared.Revision != 0 {
						t.Errorf("claim after authorized removal: %+v (%v); want no claim", cleared, err)
					}
					remaining, _, err := registry.RefreshAt(ctx, id)
					if route.partial {
						if err != nil || slices.Contains(remaining.Topics, lane) || !slices.Contains(remaining.Topics, interest) {
							t.Errorf("after named unsubscribe the row has %v (%v); want the interest and no role lane", remaining.Topics, err)
						}
					} else if !errors.Is(err, nats.ErrKeyNotFound) {
						t.Errorf("after full removal the row has %v (%v); want no row", remaining.Topics, err)
					}
				})
			}
		})
	}
}

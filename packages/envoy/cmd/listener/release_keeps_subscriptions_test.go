package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAReleasedSessionKeepsItsSubscriptionsPastTheReapAllowanceAndGetsThemBackWhenWoken
// tests a session that follows two pull requests of other repositories as envoy_subscribe does.
// The daemon's clean stop deletes its session entry and consumer. The release lasts past the
// interest reaper's allowance, and a pass from another listener runs before the next process
// registers with a new client instance and only its own agent subject, then claims its role.
//
// The resumed session must list both pull requests beside its agent subject and role lane.
// Its new durable consumer must filter on both pull requests and deliver the message stored
// during the release as well as one published on each topic after the wake.
func TestAReleasedSessionKeepsItsSubscriptionsPastTheReapAllowanceAndGetsThemBackWhenWoken(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	holdRouteBounds(rig.deps)
	holdRigDeliveryBounds(t, rig)
	const (
		id      = "ses_released_follower"
		role    = "released-follower-worker"
		widgets = "notifications.github.acme.widgets.pr.3370.>"
		tools   = "notifications.github.acme.tools.pr.205.>"
	)
	agent := contracts.LegacyAgentSubject(id)
	releaseFollowedSession(t, rig, id, widgets, tools)
	reapFollowedSession(t, rig, id)

	during := rig.store(t, "notifications.github.acme.widgets.pr.3370.review")
	rig.register(t, id, map[string]any{
		"client_instance_id": "process-2", "topics": []string{agent},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-2"},
	})
	rig.post(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":"process-2"}`, id, role))

	response := httptest.NewRecorder()
	rig.mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/interests/"+id, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /v1/interests/%s: %d: %s", id, response.Code, response.Body)
	}
	var row struct {
		Topics []string `json:"topics"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &row); err != nil {
		t.Fatalf("decode interest row: %v", err)
	}
	for _, want := range []string{agent, contracts.RoleTopicPrefix + role, widgets, tools} {
		if !slices.Contains(row.Topics, want) {
			t.Errorf("envoy_list of the woken session shows %v, want %s among them", row.Topics, want)
		}
	}
	filters := rig.filters(t, id)
	for _, want := range []string{widgets, tools} {
		if !slices.Contains(filters, want) {
			t.Errorf("the woken session's consumer filters on %v, want %s among them", filters, want)
		}
	}

	sequences := []uint64{during,
		rig.store(t, "notifications.github.acme.widgets.pr.3370.comment"),
		rig.store(t, "notifications.github.acme.tools.pr.205.comment"),
	}
	ctx := testwait.Context(t)
	pull, err := rig.consumers.Pull(ctx, id)
	if err != nil {
		t.Fatalf("pull the resumed session's consumer: %v", err)
	}
	defer pull.Stop()
	for _, want := range sequences {
		msg, err := pull.Next(ctx)
		if err != nil || msg.StreamSeq != want {
			t.Fatalf("the resumed consumer handed over seq %d, %v; want seq %d", msg.StreamSeq, err, want)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", want, err)
		}
	}
}

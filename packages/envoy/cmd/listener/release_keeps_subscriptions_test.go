package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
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
	const (
		id      = "ses_released_follower"
		role    = "released-follower-worker"
		widgets = "notifications.github.acme.widgets.pr.3370.>"
		tools   = "notifications.github.acme.tools.pr.205.>"
	)
	agent := contracts.LegacyAgentSubject(id)
	register := func(instance, epoch string, topics ...string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"session_id": id, "self_subscribed": true, "client_instance_id": instance, "topics": topics,
			"delivery": map[string]any{"consumer": true, "epoch": epoch},
		})
		if err != nil {
			t.Fatalf("encode registration: %v", err)
		}
		rig.subscribe(t, string(body))
	}
	register("process-1", "epoch-1", agent, widgets, tools)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, id)
	rig.deregister(t, id, fmt.Sprintf("?if_not_registered_after=%d", time.Now().Add(time.Second).UnixMilli()))
	rig.awaitNoConsumer(t, id)
	rig.deps.consumers.deletes.Wait()

	reapAt := time.Now().Add(store.InterestReapAllowance(store.InterestReapGrace) + time.Minute)
	reaper, err := store.Open(t.Context(), rig.harness.client.Conn, store.WithReplicas(1), store.WithClock(func() time.Time { return reapAt }))
	if err != nil {
		t.Fatalf("open a second listener's interest registry: %v", err)
	}
	t.Cleanup(reaper.StopWatch)
	waitForRegistry(t, reaper)
	testwait.Eventually(t, "the reaping listener to hold the released session's row", func() bool {
		_, cached := reaper.Cached(id)
		return cached
	})
	if _, err := reaper.Reap(func(id string) (bool, error) { return sessionMayBeLive(clock.Real(), rig.harness.sessions, id) }, store.InterestReapGrace); err != nil {
		t.Fatalf("reap interests: %v", err)
	}
	testwait.Eventually(t, "the serving listener to see the reaper's write", func() bool {
		row, cached := rig.harness.registry.Cached(id)
		return !cached || row.MachineID == ""
	})

	during := rig.store(t, "notifications.github.acme.widgets.pr.3370.review")
	register("process-2", "epoch-2", agent)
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
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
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

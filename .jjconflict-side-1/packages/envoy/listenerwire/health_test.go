package listenerwire_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheHealthAnswerKeepsItsWireFields(t *testing.T) {
	t.Parallel()
	completedAt, age, read, unread, cutover := "2026-11-19T00:00:00Z", 0.5, true, false, ""
	full := listenerwire.Health{
		Bucket:               "envoy_sessions",
		CICache:              "not_applicable",
		ConsumerNames:        "UNKNOWN",
		ConsumerNamesUnknown: "the durable consumer's read failed",
		Cutover:              &cutover,
		Error:                "durable consumer unavailable: refused",
		Google:               &unread,
		Key:                  "envoy.bucket",
		MissingBuckets:       []string{"envoy_known_sessions"},
		DurableLag:           &listenerwire.DurableLag{NumAckPending: 2, NumPending: 3},
		OIDC:                 &read,
		OwnerPhases:          []listenerwire.FanoutOwnerPhase{{Slot: "0", Phase: "active"}},
		Partitions:           1,
		Reason:               "cutover not done",
		RoleClaimRepair:      &listenerwire.RoleClaimRepair{CompletedAt: &completedAt, AgeSeconds: &age, BoundSeconds: 120, PutBack: 4, TookOut: 5},
		Service:              "envoy-fanout",
		SessionCache:         &listenerwire.SessionCache{SessionGoneHorizon: "1h0m0s", SessionMaxAge: "2h0m0s"},
		Status:               listenerwire.HealthDegraded,
	}
	got, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	contract := map[string]string{
		"bucket":                 `"envoy_sessions"`,
		"ci_cache":               `"not_applicable"`,
		"consumer_names":         `"UNKNOWN"`,
		"consumer_names_unknown": `"the durable consumer's read failed"`,
		"cutover":                `""`,
		"error":                  `"durable consumer unavailable: refused"`,
		"google":                 `false`,
		"key":                    `"envoy.bucket"`,
		"missing_buckets":        `["envoy_known_sessions"]`,
		"num_ack_pending":        `2`,
		"num_pending":            `3`,
		"oidc":                   `true`,
		"owner_phases":           `[{"slot":"0","phase":"active"}]`,
		"partitions":             `1`,
		"reason":                 `"cutover not done"`,
		"role_claim_repair":      `{"completed_at":"2026-11-19T00:00:00Z","age_seconds":0.5,"bound_seconds":120,"put_back":4,"took_out":5}`,
		"service":                `"envoy-fanout"`,
		"session_cache_ready":    `false`,
		"session_cache_size":     `0`,
		"session_gone_horizon":   `"1h0m0s"`,
		"session_max_age":        `"2h0m0s"`,
		"session_watch_error":    `""`,
		"status":                 `"degraded"`,
	}
	assertHealthFields(t, got, contract)
	const waiting = `{"error":"waiting for NATS stores","google":null,"oidc":null,"status":"starting"}`
	var consumer listenerwire.Health
	if err := json.Unmarshal([]byte(waiting), &consumer); err != nil {
		t.Fatalf("decode the starting answer: %v", err)
	}
	if consumer.Status != listenerwire.HealthStarting || consumer.Error != "waiting for NATS stores" || consumer.Google != nil || consumer.OIDC != nil {
		t.Fatalf("the consumer lost the starting reason or null checks: %+v", consumer)
	}
	starting, err := json.Marshal(consumer)
	if err != nil {
		t.Fatal(err)
	}
	assertHealthFields(t, starting, map[string]string{
		"error": `"waiting for NATS stores"`, "google": `null`, "oidc": `null`, "status": `"starting"`,
	})
}

func assertHealthFields(t *testing.T, raw []byte, contract map[string]string) {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode the answer %s: %v", raw, err)
	}
	for key, encoded := range contract {
		var want any
		if err := json.Unmarshal([]byte(encoded), &want); err != nil {
			t.Fatalf("bad fixture for %s: %v", key, err)
		}
		if got, present := fields[key]; !present || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %#v (present %t), want %#v", key, got, present, want)
		}
	}
}

// The contracts' largest partition count, native.FanoutMaxPartitions, is 256, and the largest
// readiness body at it, with the router's slot and every slot in fan-out's longest phase, encodes to
// exactly the bytes ReadinessHealthMaxBytes states.
func TestTheReadinessBodyMaximumIsStatedAtFanoutMaxPartitions(t *testing.T) {
	t.Parallel()
	if native.FanoutMaxPartitions != 256 {
		t.Fatalf("native.FanoutMaxPartitions = %d, want 256", native.FanoutMaxPartitions)
	}
	body := listenerwire.Health{Partitions: native.FanoutMaxPartitions, Service: listenerwire.FanoutReadinessService, Status: listenerwire.HealthHealthy}
	for p := range native.FanoutMaxPartitions {
		body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: strconv.Itoa(p), Phase: "acquiring"})
	}
	body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: listenerwire.FanoutRouterSlot, Phase: "acquiring"})
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the largest readiness body: %v", err)
	}
	if stated := listenerwire.ReadinessHealthMaxBytes(native.FanoutMaxPartitions, true); len(encoded) != stated {
		t.Errorf("the largest readiness body at %d partitions with the router encodes to %d bytes, where ReadinessHealthMaxBytes states %d", native.FanoutMaxPartitions, len(encoded), stated)
	}
}

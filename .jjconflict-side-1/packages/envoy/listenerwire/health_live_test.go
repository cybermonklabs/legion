//go:build natslive

package listenerwire_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The readiness body fan-out stores is Health with status healthy, its service, its partition
// count, each slot's owner phase and null issuer fields: it writes owner_phases and partitions in
// their alphabetical places after oidc, and service between role_claim_repair and the session
// cache's keys, and decodes back to the same value.
func TestTheHealthBodyRoundTripsItsServiceField(t *testing.T) {
	t.Parallel()
	body := listenerwire.Health{
		OwnerPhases: []listenerwire.FanoutOwnerPhase{{Slot: "0", Phase: "active"}, {Slot: listenerwire.FanoutRouterSlot, Phase: "acquiring"}},
		Partitions:  1,
		Service:     listenerwire.FanoutReadinessService,
		Status:      listenerwire.HealthHealthy,
	}
	got, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the readiness body: %v", err)
	}
	const want = `{"google":null,"oidc":null,"owner_phases":[{"slot":"0","phase":"active"},{"slot":"router","phase":"acquiring"}],"partitions":1,"service":"envoy-fanout","status":"healthy"}`
	if string(got) != want {
		t.Fatalf("the readiness body is %s, want %s", got, want)
	}
	var decoded listenerwire.Health
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("decode the readiness body %s: %v", got, err)
	}
	if !reflect.DeepEqual(decoded, body) {
		t.Fatalf("the readiness body decodes as %+v, want %+v", decoded, body)
	}

	read := true
	ordered := listenerwire.Health{
		DurableLag:      &listenerwire.DurableLag{},
		OIDC:            &read,
		OwnerPhases:     body.OwnerPhases,
		Partitions:      1,
		Reason:          "a reason",
		RoleClaimRepair: &listenerwire.RoleClaimRepair{BoundSeconds: 120},
		Service:         listenerwire.FanoutReadinessService,
		SessionCache:    &listenerwire.SessionCache{},
		Status:          listenerwire.HealthHealthy,
	}
	got, err = json.Marshal(ordered)
	if err != nil {
		t.Fatalf("encode the body with its neighbours: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(got, &fields); err != nil {
		t.Fatalf("decode the body %s: %v", got, err)
	}
	sorted, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode the map of its fields: %v", err)
	}
	if string(got) != string(sorted) {
		t.Fatalf("the body is\n%s\nwhere the map of its fields, in key order, is\n%s", got, sorted)
	}
}

// Each committed readiness vector, a body of the scanning or the read-once layout as fan-out
// writes it, decodes as Health with its service, partition count and slot list, and encodes again
// to the same bytes.
func TestEachReadinessVectorRoundTripsAsAHealthBody(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "health", "fanout-readiness.json"))
	if err != nil {
		t.Fatalf("read the readiness vectors: %v", err)
	}
	var vectors []struct {
		Name string          `json:"name"`
		Body json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the readiness vectors: %v", err)
	}
	if len(vectors) == 0 {
		t.Fatal("testdata/health/fanout-readiness.json holds no vector")
	}
	for _, vector := range vectors {
		var compact bytes.Buffer
		if err := json.Compact(&compact, vector.Body); err != nil {
			t.Fatalf("compact the vector %q: %v", vector.Name, err)
		}
		var body listenerwire.Health
		if err := json.Unmarshal(compact.Bytes(), &body); err != nil {
			t.Errorf("the vector %q does not decode as a health body: %v", vector.Name, err)
			continue
		}
		if body.Service != listenerwire.FanoutReadinessService || body.Partitions < 1 || len(body.OwnerPhases) == 0 {
			t.Errorf("the vector %q decodes as %+v, want fan-out's service, a partition count and a slot list", vector.Name, body)
		}
		again, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the vector %q again: %v", vector.Name, err)
		}
		if string(again) != compact.String() {
			t.Errorf("the vector %q encodes again as\n%s\nwant\n%s", vector.Name, again, compact.String())
		}
	}
}

// The largest readiness body of P partitions, in either layout, every slot in fan-out's longest
// phase, encodes to exactly the bytes ReadinessHealthMaxBytes states, at each width of P's slot
// tokens.
func TestTheLargestReadinessHealthBodyEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	for _, partitions := range []int{1, 9, 10, 99, 100, native.FanoutMaxPartitions, 1000, 4096} {
		for _, router := range []bool{false, true} {
			body := listenerwire.Health{Partitions: partitions, Service: listenerwire.FanoutReadinessService, Status: listenerwire.HealthHealthy}
			for p := range partitions {
				body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: strconv.Itoa(p), Phase: "acquiring"})
			}
			if router {
				body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: listenerwire.FanoutRouterSlot, Phase: "acquiring"})
			}
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("encode the largest body of %d partitions: %v", partitions, err)
			}
			if stated := listenerwire.ReadinessHealthMaxBytes(partitions, router); len(encoded) != stated {
				t.Errorf("the largest readiness body of %d partitions (router %t) encodes to %d bytes, where ReadinessHealthMaxBytes states %d", partitions, router, len(encoded), stated)
			}
		}
	}
}

// releasedHealth is Health as main released it, before the service, partitions and owner_phases
// fields: the type a previous release of a reader decodes a body with.
type releasedHealth struct {
	Bucket               string   `json:"bucket,omitempty"`
	CICache              string   `json:"ci_cache,omitempty"`
	ConsumerNames        string   `json:"consumer_names,omitempty"`
	ConsumerNamesUnknown string   `json:"consumer_names_unknown,omitempty"`
	Cutover              *string  `json:"cutover,omitempty"`
	Error                string   `json:"error,omitempty"`
	Google               *bool    `json:"google"`
	Key                  string   `json:"key,omitempty"`
	MissingBuckets       []string `json:"missing_buckets,omitempty"`
	*listenerwire.DurableLag
	OIDC            *bool                         `json:"oidc"`
	Reason          string                        `json:"reason,omitempty"`
	RoleClaimRepair *listenerwire.RoleClaimRepair `json:"role_claim_repair,omitempty"`
	*listenerwire.SessionCache
	Status string `json:"status"`
}

// A body main's release wrote, kept as a committed vector, decodes as a Health with no service,
// partition count or slot list and encodes again to the same bytes, so the fields add no key to a
// body that sets none; and a body with service, partitions and owner_phases decodes with the
// previous release's type, which ignores those fields and keeps every other.
func TestAPreviousReleaseHealthBodyDecodesWithAndWithoutService(t *testing.T) {
	t.Parallel()
	released, err := os.ReadFile(filepath.Join("testdata", "health", "released-listener-healthy.json"))
	if err != nil {
		t.Fatalf("read the released body: %v", err)
	}
	// The vector is kept in Biome's format; the release wrote it compact, as json.Marshal does.
	var compact bytes.Buffer
	if err := json.Compact(&compact, bytes.TrimSpace(released)); err != nil {
		t.Fatalf("compact the released body: %v", err)
	}
	released = compact.Bytes()
	var current listenerwire.Health
	if err := json.Unmarshal(released, &current); err != nil {
		t.Fatalf("decode the released body %s: %v", released, err)
	}
	if current.Service != "" || current.Partitions != 0 || current.OwnerPhases != nil || current.Status != listenerwire.HealthHealthy || current.SessionCache == nil || current.SessionCache.SessionCacheSize != 4 {
		t.Fatalf("the released body decodes as %+v, want a healthy body with no service and its session cache", current)
	}
	again, err := json.Marshal(current)
	if err != nil {
		t.Fatalf("encode the released body again: %v", err)
	}
	if string(again) != string(released) {
		t.Fatalf("the released body encodes again as\n%s\nwant\n%s", again, released)
	}

	var withService map[string]any
	if err := json.Unmarshal(released, &withService); err != nil {
		t.Fatalf("decode the released body as a map: %v", err)
	}
	withService["service"] = listenerwire.FanoutReadinessService
	withService["partitions"] = 2
	withService["owner_phases"] = []listenerwire.FanoutOwnerPhase{{Slot: "0", Phase: "active"}, {Slot: "1", Phase: "active"}}
	body, err := json.Marshal(withService)
	if err != nil {
		t.Fatalf("encode the body with service: %v", err)
	}
	var previous releasedHealth
	if err := json.Unmarshal(body, &previous); err != nil {
		t.Fatalf("the previous release's type refuses the body with service %s: %v", body, err)
	}
	kept, err := json.Marshal(previous)
	if err != nil {
		t.Fatalf("encode what the previous release's type kept: %v", err)
	}
	if string(kept) != string(released) {
		t.Fatalf("the previous release's type keeps\n%s\nof the body with service, want every other field\n%s", kept, released)
	}
}

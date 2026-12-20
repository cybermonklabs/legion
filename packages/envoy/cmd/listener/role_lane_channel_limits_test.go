package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRoleLaneQueueKeepsItsProductionByteBound exercises the real 1 GiB owned
// role-queue byte limit through startRoleLane against a real NATS server with a
// blocked handler. Run only in an admitted builds Job with memory capacity for
// 1 GiB of retained envelopes, never in an issue pod.
func TestRoleLaneQueueKeepsItsProductionByteBound(t *testing.T) {
	// Not parallel: each subcase retains ~1 GiB of real valid role envelopes in memory.
	for _, overByOne := range []bool{false, true} {
		name := "exact_1GiB_accepted"
		if overByOne {
			name = "one_byte_over_1GiB_refused"
		}
		t.Run(name, func(t *testing.T) {
			harness := newListenerDeliveryHarness(t)
			met := metrics.New()
			entered, release := make(chan struct{}), make(chan struct{})
			let := sync.OnceFunc(func() { close(release) })
			var once sync.Once
			forwards := newRoleForwarderLimited(harness.config, 1)
			cleanupRoleForwarder(t, forwards)
			start := newNATSStart(time.Minute)
			lane, err := startRoleLane(
				config.Service{NATSURLs: []string{harness.client.Conn.ConnectedUrl()}, MachineID: "prod-byte-bound"},
				nil,
				func(*natsgo.Msg) {
					once.Do(func() { close(entered) })
					<-release
				},
				forwards,
				met,
				harness.config.logger,
				start,
			)
			if err != nil {
				t.Fatalf("%s: startRoleLane: %v", name, err)
			}
			t.Cleanup(lane.client.Close)
			cleanupRoleForwarder(t, forwards)
			t.Cleanup(let)
			if lane.stopWatch != nil {
				t.Cleanup(lane.stopWatch)
			}

			publisher := testnats.Connect(t, harness.client.Conn.ConnectedUrl())
			t.Cleanup(publisher.Close)
			probe := exceptionProbe(t, harness.client)
			role := "prod-byte-bound-" + name
			topic := contracts.RoleTopicPrefix + role

			// Build real valid role envelopes sized below NATS's 1 MiB max_payload.
			const chunkTarget = 512 << 10
			makeEnvelopeBytes := func(summary string, padLen int) (contracts.Envelope, []byte) {
				env := listenerTestEnvelope(topic, "prod-byte-"+id.New())
				env.PayloadSummary = summary
				env.Payload = `{"pad":"` + strings.Repeat("x", padLen) + `"}`
				data, err := json.Marshal(env)
				if err != nil {
					t.Fatalf("%s: marshal envelope: %v", name, err)
				}
				return env, data
			}
			// Calibrate exact payload weight for a 512 KiB chunk.
			_, sample := makeEnvelopeBytes("chunk", 0)
			padFor := func(target int) int {
				return target - len(sample)
			}
			// Prepare final probe envelope W first so we know its exact charged weight.
			finalEnv, finalData := makeEnvelopeBytes("final-boundary-probe", 1024)
			finalWeight := len(finalData)

			targetFill := bus.RoleLanePendingBytes
			if overByOne {
				targetFill = bus.RoleLanePendingBytes - finalWeight + 1
			}

			var totalSent uint64
			publishChunk := func(data []byte) {
				if err := publisher.Publish(topic, data); err != nil {
					t.Fatalf("%s: publish chunk %d: %v", name, totalSent, err)
				}
				totalSent++
				// Wait on observed intake progress every 32 publishes so the 64-slot
				// native channel never overflows and impersonates a queue-byte refusal.
				if totalSent%32 == 0 {
					if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
						t.Fatalf("%s: flush batch at %d: %v", name, totalSent, err)
					}
					want := totalSent
					testwait.Eventually(t, fmt.Sprintf("%s: intake to process %d envelopes", name, want), func() bool {
						return lane.client.RoleLaneQueueReceived() >= want
					})
				}
			}

			remaining := targetFill
			// Reserve space for the tail envelope so remaining never drops below len(sample).
			for remaining > chunkTarget+len(sample)+128 {
				_, data := makeEnvelopeBytes("chunk", padFor(chunkTarget))
				if len(data) != chunkTarget {
					t.Fatalf("%s: calibrated chunk len=%d, want %d", name, len(data), chunkTarget)
				}
				publishChunk(data)
				remaining -= len(data)
			}
			// Split remaining into two valid envelopes if needed to stay under 1 MiB max_payload.
			if remaining > chunkTarget {
				first := remaining / 2
				_, data := makeEnvelopeBytes("chunk", padFor(first))
				publishChunk(data)
				remaining -= len(data)
			}
			if remaining < len(sample) {
				t.Fatalf("%s: remaining %d smaller than minimal envelope %d", name, remaining, len(sample))
			}
			_, tailData := makeEnvelopeBytes("chunk", padFor(remaining))
			if len(tailData) != remaining {
				t.Fatalf("%s: tail envelope len=%d, want %d", name, len(tailData), remaining)
			}
			publishChunk(tailData)
			if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("%s: flush fill: %v", name, err)
			}
			testwait.Receive(t, name+": first envelope to block in handler", entered)
			testwait.Eventually(t, fmt.Sprintf("%s: intake to settle fill of %d envelopes", name, totalSent), func() bool {
				return lane.client.RoleLaneQueueReceived() == totalSent
			})
			if got := lane.client.RoleLaneQueueRefusals(); got != 0 {
				t.Fatalf("%s: fill to %d bytes produced %d refusals, want 0", name, targetFill, got)
			}

			acceptedCount := int(totalSent)
			if overByOne {
				if err := publisher.Publish(topic, finalData); err != nil {
					t.Fatalf("%s: publish one-byte-over envelope: %v", name, err)
				}
				totalSent++
				if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("%s: flush one-byte-over envelope: %v", name, err)
				}
				testwait.Eventually(t, name+": intake to settle the one-byte-over refusal", func() bool {
					return lane.client.RoleLaneQueueReceived() == totalSent
				})
				if got := lane.client.RoleLaneQueueRefusals(); got != 1 {
					t.Fatalf("%s: RoleLaneQueueRefusals = %d, want 1", name, got)
				}
				testwait.Eventually(t, name+": listener refusal ERROR log", func() bool {
					return len(linesIn(harness.logs.String(), roleLaneQueueRefusedLine, map[string]any{
						"event_id":   finalEnv.EventID,
						"message_id": finalEnv.DedupeKey,
						"limit":      "bytes",
					})) == 1
				})
				body := string(met.Text("envoy_role_lane_queue_refused_total"))
				if got := counterValue(t, body, `envoy_role_lane_queue_refused_total{limit="bytes"}`); got != 1 {
					t.Fatalf("%s: refusal metric = %d, want 1:\n%s", name, got, body)
				}
			} else {
				if lines := linesIn(harness.logs.String(), roleLaneQueueRefusedLine, nil); len(lines) != 0 {
					t.Fatalf("%s: exact 1 GiB fill logged unexpected refusal ERRORs: %v", name, lines)
				}
			}

			// Verify no delivery_failed exception via the real exception barrier, and U excludes
			// both the running callback and any refused envelope.
			noException(t, probe)
			drain := lane.client.BeginRoleLaneDrain(time.Second)
			testwait.Receive(t, name+": drain CountReady", drain.CountReady)
			untaken, measured := drain.Untaken()
			if !measured || untaken != acceptedCount-1 {
				t.Fatalf("%s: U = %d (measured=%t), want %d (accepted minus 1 blocked callback)", name, untaken, measured, acceptedCount-1)
			}
			let()
		})
	}
}

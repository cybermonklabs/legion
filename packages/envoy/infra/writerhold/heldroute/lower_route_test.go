//go:build linux

package heldroute

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The stores the lower route's cases lower. KV_legion_agents is a declared bucket with no
// TTL that `streams lower` takes to its table row and a head listener reads, so its /healthz
// reports it current or differing; KV_envoy_session_consumers is the three-copy bucket every
// hold's census reads behind its barrier, whose next hold's barrier puts show the reserve; and
// ENVOY_INTAKE_DELIVERIES is the declared stream with a message-count limit.
const (
	agentsStream    = "KV_" + bus.LegionAgentBucket
	consumersStream = "KV_" + topology.SessionConsumersBucket
	intakeStream    = topology.IntakeDeliveriesStream
)

// agentsReaders are the head serving processes whose topology report reads the Legion agent
// registry: the plain, GitHub and edge listeners. Dispatch reads only the notification stream.
var agentsReaders = []string{"listener", "listener-github", "listener-edge"}

// TestHeldLowerRoute is storage-v-held-lower: after the cut, the held `streams lower` lowers byte
// and message-count limits that fit with the barrier reserve, preserving every stored record,
// refuses an overfull store, one barrier record short of the reserve included, before any update,
// and every age decrease; it writes no topology stamp and changes no setting but the limits, and
// the final `streams update --hold` of the same hold and topology inputs completes the route, which
// a mismatched update refuses before it writes. Every fixture's hold ends by its valid path before
// any jsread readback or serving process start. It fails, never skips, when a resource is missing.
func TestHeldLowerRoute(t *testing.T) {
	t.Parallel()
	res := requireResources(t)

	// (1) Byte cases. A: the agent registry and KV_envoy_session_consumers each from a larger finite
	// byte limit and from no limit, in two independent fixtures with complementary starting limits.
	// Each session-consumer bucket holds exactly its row's limit less the three-record reserve;
	// `streams lower` without --hold lowers both, the update and release complete the route, every
	// record stays, the head listener reports the route current, and the next hold's barrier puts on
	// the just-lowered three-copy bucket are each accepted. B: the agent registry overfull, from a finite
	// limit, from no limit, and one barrier record short of the reserve, each its own fixture: lower
	// refuses before its update naming the store, the limit, the measured bytes and the excess, the
	// unchanged-stop release ends the hold, and the head listener reports the store differing.
	t.Run("case_1_bytes_A_and_B", func(t *testing.T) {
		t.Parallel()
		t.Run("A_fitting", func(t *testing.T) {
			t.Parallel()
			for _, c := range []struct {
				name             string
				agentsCurrent    func(row int64) int64
				consumersCurrent func(row int64) int64
			}{
				{"agents_finite_consumers_unlimited", func(row int64) int64 { return 2 * row }, func(int64) int64 { return -1 }},
				{"agents_unlimited_consumers_finite", func(int64) int64 { return -1 }, func(row int64) int64 { return 2 * row }},
			} {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					var agentsRow, consumersRow int64
					record := streams.BarrierRecordBytes(topology.SessionConsumersBucket)
					s := startStack(t, res, func(ctx context.Context, a *admin) {
						a.makeDeclared(ctx)
						agentsRow = declaredStream(t, a.settings, agentsStream).Config.MaxBytes
						consumersRow = declaredStream(t, a.settings, consumersStream).Config.MaxBytes
						a.update(ctx, agentsStream, func(config *nats.StreamConfig) { config.MaxBytes = c.agentsCurrent(agentsRow) })
						kv, err := a.js.KeyValue(ctx, bus.LegionAgentBucket)
						if err != nil {
							t.Fatalf("open %s: %v", bus.LegionAgentBucket, err)
						}
						for i := range 10 {
							if _, err := kv.Put(ctx, fmt.Sprintf("agent-%d", i), []byte(fmt.Sprintf(`{"heldroute":%d}`, i))); err != nil {
								t.Fatalf("put agent-%d: %v", i, err)
							}
						}
						a.update(ctx, consumersStream, func(config *nats.StreamConfig) { config.MaxBytes = c.consumersCurrent(consumersRow) })
						a.fillBucket(ctx, topology.SessionConsumersBucket, uint64(consumersRow)-3*record)
					})
					names := declaredNames()
					before := s.jsreadStores(names)
					id := s.routeLower()
					readings := s.lowerReadings(id)
					for _, store := range []string{agentsStream, consumersStream} {
						if !readings[store].Changed {
							t.Fatalf("lower did not lower %s: %+v", store, readings[store])
						}
					}
					agents := readings[agentsStream]
					if agents.CurrentMaxBytes != c.agentsCurrent(agentsRow) || agents.TargetMaxBytes != agentsRow {
						t.Fatalf("%s's lower reading does not match initial max_bytes %d and declared max_bytes %d: %+v",
							agentsStream, c.agentsCurrent(agentsRow), agentsRow, agents)
					}
					consumers := readings[consumersStream]
					if consumers.CurrentMaxBytes != c.consumersCurrent(consumersRow) || consumers.TargetMaxBytes != consumersRow {
						t.Fatalf("%s's lower reading does not match initial max_bytes %d and declared max_bytes %d: %+v",
							consumersStream, c.consumersCurrent(consumersRow), consumersRow, consumers)
					}
					t.Logf("fit measurement of %s: %d bytes, %d messages, barrier key present %t; lowered to %d with a reserve of %d bytes",
						consumersStream, consumers.Bytes, consumers.Msgs, consumers.BarrierPresent, consumers.TargetMaxBytes, consumers.ReserveBytes)
					if consumers.Bytes+consumers.ReserveBytes != uint64(consumersRow) || consumers.ReserveBytes != 3*record || consumers.BarrierPresent {
						t.Fatalf("%s's fit measurement is not the exact boundary of %d bytes with three barrier records of %d bytes and no barrier key: %+v",
							consumersStream, consumersRow, record, consumers)
					}
					s.requireLowerHeld(id, before, map[string]int64{agentsStream: agentsRow, consumersStream: consumersRow}, nil)
					s.completeRoute(id)
					after := s.jsreadStores(names)
					requireDeclaredAndStamped(t, s.settings, after, before)
					s.requireServingCurrent()
					s.requireNextHoldBarrier(topology.SessionConsumersBucket, 3)
				})
			}
		})
		for _, b := range []struct {
			name    string
			current func(row int64) int64
			stored  func(row int64, record uint64) uint64
		}{
			{"B_overfull_from_finite", func(row int64) int64 { return 2 * row }, func(row int64, _ uint64) uint64 { return uint64(row) + 1<<20 }},
			{"B_overfull_from_unlimited", func(int64) int64 { return -1 }, func(row int64, _ uint64) uint64 { return uint64(row) + 1<<20 }},
			{"B_one_record_short_of_the_reserve", func(int64) int64 { return -1 }, func(row int64, record uint64) uint64 { return uint64(row) - 2*record }},
		} {
			t.Run(b.name, func(t *testing.T) {
				t.Parallel()
				var row int64
				var stored uint64
				record := streams.BarrierRecordBytes(bus.LegionAgentBucket)
				s := startStack(t, res, func(ctx context.Context, a *admin) {
					a.makeDeclared(ctx)
					row = declaredStream(t, a.settings, agentsStream).Config.MaxBytes
					stored = b.stored(row, record)
					a.update(ctx, agentsStream, func(config *nats.StreamConfig) { config.MaxBytes = b.current(row) })
					a.fillBucket(ctx, bus.LegionAgentBucket, stored)
				})
				names := declaredNames()
				before := s.jsreadStores(names)
				r := s.streams("lower")
				excess := stored + 3*record - uint64(row)
				for _, want := range []string{agentsStream, "max_bytes", fmt.Sprintf("want %d: %d stored bytes plus a reserve of %d bytes", row, stored, 3*record),
					fmt.Sprintf("exceed it by %d bytes", excess)} {
					if r.code != 1 || !strings.Contains(r.output(), want) {
						t.Fatalf("lower of the overfull %s exited %d, want its refusal naming %q:\n%s", agentsStream, r.code, want, r.output())
					}
				}
				id := s.row().HoldID
				s.requireStopUnchanged(id, writerhold.CommandStreamsLower)
				s.release(id, "the refused lower changed nothing")
				requireUnchanged(t, before, s.jsreadStores(names), "a refused overfull lowering")
				s.requireServingDiffers(agentsStream, agentsReaders...)
			})
		}
	})

	// (2) Count cases on ENVOY_INTAKE_DELIVERIES, its declared durable present and unacknowledged and
	// its stored bytes below its byte limit. C, each its own fixture: from a larger finite count
	// limit, from no limit, and holding exactly the limit (no hold barrier writes the stream, so its
	// reserve is none); lower takes the declared count limit keeping every message. D, overfull by
	// one, from a finite limit and from no limit: lower refuses before its update naming the store,
	// the count limit, the observed count and the excess, its byte check passing, and the
	// unchanged-stop release leaves the stream as it was.
	t.Run("case_2_counts_C_and_D", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			name    string
			current func(row int64) int64
			stored  func(row int64) uint64
			fits    bool
		}{
			{"C_fitting_from_finite", func(row int64) int64 { return 2 * row }, func(int64) uint64 { return 100 }, true},
			{"C_fitting_from_unlimited", func(int64) int64 { return -1 }, func(int64) uint64 { return 100 }, true},
			{"C_fitting_at_the_limit", func(int64) int64 { return -1 }, func(row int64) uint64 { return uint64(row) }, true},
			{"D_overfull_from_finite", func(row int64) int64 { return 2 * row }, func(row int64) uint64 { return uint64(row) + 1 }, false},
			{"D_overfull_from_unlimited", func(int64) int64 { return -1 }, func(row int64) uint64 { return uint64(row) + 1 }, false},
		} {
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				intake := declaredRow(t, intakeStream)
				if len(intake.Consumers) == 0 {
					t.Fatalf("%s declares no durable to keep its messages", intakeStream)
				}
				var row int64
				var stored uint64
				s := startStack(t, res, func(ctx context.Context, a *admin) {
					a.makeDeclared(ctx)
					declared := declaredStream(t, a.settings, intakeStream).Config
					row = declared.MaxMsgs
					if row <= 0 {
						t.Fatalf("%s declares no count limit", intakeStream)
					}
					stored = c.stored(row)
					a.consumer(ctx, intakeStream, intake.Consumers[0].Config)
					a.update(ctx, intakeStream, func(config *nats.StreamConfig) { config.MaxMsgs = c.current(row) })
					subject := literalSubject(intake.Config().Subjects[0], "heldroute")
					a.fillCount(ctx, intakeStream, []string{subject}, stored)
					if bytes, _ := a.stored(ctx, intakeStream); int64(bytes) >= declared.MaxBytes {
						t.Fatalf("%s holds %d bytes, not below its byte limit %d", intakeStream, bytes, declared.MaxBytes)
					}
				})
				t.Logf("table row %s: max_msgs %d; the fixture stores %d messages from a count limit of %d", intakeStream, row, stored, c.current(row))
				names := declaredNames()
				before := s.jsreadStores(names)
				if !c.fits {
					r := s.streams("lower")
					for _, want := range []string{intakeStream, "max_msgs", fmt.Sprintf("want %d: %d stored messages plus a reserve of 0 messages", row, stored),
						"exceed it by 1 messages"} {
						if r.code != 1 || !strings.Contains(r.output(), want) {
							t.Fatalf("lower of the overfull %s exited %d, want its refusal naming %q:\n%s", intakeStream, r.code, want, r.output())
						}
					}
					if strings.Contains(r.stderr, intakeStream+": max_bytes") {
						t.Fatalf("the count case's byte check refused too, so the count guard is not the one cause:\n%s", r.output())
					}
					id := s.row().HoldID
					s.requireStopUnchanged(id, writerhold.CommandStreamsLower)
					s.release(id, "the refused lower changed nothing")
					requireUnchanged(t, before, s.jsreadStores(names), "a refused overfull count lowering")
					return
				}
				id := s.routeLower()
				reading := s.lowerReadings(id)[intakeStream]
				if !reading.Changed || reading.TargetMaxMsgs != row || reading.Msgs != stored || reading.ReserveMsgs != 0 {
					t.Fatalf("lower's reading of %s is not the fitting count lowering to %d over %d messages with no reserve: %+v", intakeStream, row, stored, reading)
				}
				s.requireLowerHeld(id, before, nil, map[string]int64{intakeStream: row})
				s.completeRoute(id)
				after := s.jsreadStores(names)
				requireDeclaredAndStamped(t, s.settings, after, before)
				if got := after[intakeStream].Config.MaxMsgs; got != row {
					t.Fatalf("%s's count limit is %d after the route, want its declared %d", intakeStream, got, row)
				}
				s.requireServingCurrent()
			})
		}
	})

	// (3) Order: a fitting byte lowering (the agent registry) and a required raise (the listener state
	// bucket at one copy): lower without --hold, non-final, whose hold release refuses while only the
	// lower is done, then update --hold, final, then release; one journal holds both in that order
	// and the readback shows both the lowering and the raise. Mismatch: a fitting byte lowering and a
	// replica raise on the agent registry, every store at the version before this head's: lower succeeds,
	// the update given another --session-max-age is refused before any write, its stop beside the done
	// lower, and the admitted abort leaves the lowered limit, the unraised copies, the older stamps
	// and the head listener reporting the store stale or older.
	t.Run("case_3_order_and_mismatch", func(t *testing.T) {
		t.Parallel()
		t.Run("order", func(t *testing.T) {
			t.Parallel()
			var row int64
			s := startStack(t, res, func(ctx context.Context, a *admin) {
				a.makeDeclared(ctx)
				row = declaredStream(t, a.settings, agentsStream).Config.MaxBytes
				a.update(ctx, agentsStream, func(config *nats.StreamConfig) { config.MaxBytes = 2 * row })
				a.update(ctx, listenerStateStream, func(config *nats.StreamConfig) { config.Replicas = 1 })
			})
			names := declaredNames()
			before := s.jsreadStores(names)
			id := s.routeLower()
			s.requireLowerHeld(id, before, map[string]int64{agentsStream: row}, nil)
			s.completeRoute(id)
			want := []string{"hold set intent", "hold set done", "streams lower intent", "streams lower done", "streams update intent", "streams update done",
				"hold release intent", "hold release done"}
			if got := s.journalCommands(id); !slices.Equal(got, want) {
				t.Fatalf("hold %s's journal is %v, want %v", id, got, want)
			}
			after := s.jsreadStores(names)
			requireDeclaredAndStamped(t, s.settings, after, before)
			if after[agentsStream].Config.MaxBytes != row || after[listenerStateStream].Config.Replicas != s.settings.Replicas {
				t.Fatalf("the route left %s at %d bytes and %s at %d copies, want %d and %d", agentsStream, after[agentsStream].Config.MaxBytes,
					listenerStateStream, after[listenerStateStream].Config.Replicas, row, s.settings.Replicas)
			}
			s.requireServingCurrent()
		})
		t.Run("mismatch", func(t *testing.T) {
			t.Parallel()
			var row int64
			s := startStack(t, res, func(ctx context.Context, a *admin) {
				a.makeDeclared(ctx)
				row = declaredStream(t, a.settings, agentsStream).Config.MaxBytes
				a.update(ctx, agentsStream, func(config *nats.StreamConfig) {
					config.MaxBytes = 2 * row
					config.Replicas = 1
				})
			})
			names := declaredNames()
			before := s.jsreadStores(names)
			id := s.routeLower()
			other := s.settings
			other.SessionMaxAge = 3 * time.Hour
			r := s.streamsWith(other, "update", "--hold", id)
			if r.code != 1 || !strings.Contains(r.output(), "topology_inputs") {
				t.Fatalf("the update with another --session-max-age exited %d, want its refusal naming topology_inputs:\n%s", r.code, r.output())
			}
			if _, ok := s.journal(id).Latest(writerhold.CommandStreamsLower, holdrecord.StateDone); !ok {
				t.Fatalf("hold %s's journal lost its done lower: %v", id, s.journalCommands(id))
			}
			s.requireStopUnchanged(id, writerhold.CommandStreamsUpdate)
			if a := s.hold("abort", "--hold", id, "--reason", "the mismatched update stopped"); a.code != 0 {
				t.Fatalf("hold abort --hold %s exited %d: %s", id, a.code, a.stderr)
			}
			s.requireReleased(id, holdrecord.CommandAbort)
			// Read as jsread after the row released, as every post-release readback does.
			agents := s.jsreadStores([]string{agentsStream})[agentsStream]
			version, inputs, _ := agents.stamps()
			bound, boundInputs := appliedStamps()
			if agents.Config.MaxBytes != row || agents.Config.Replicas != 1 || (version == bound && inputs == boundInputs) || version != before[agentsStream].Config.Metadata[topology.VersionMetadataKey] {
				t.Fatalf("after the abort %s holds max_bytes %d, %d copies and stamps %q, %q; want the lowered %d, the unraised 1 copy and its older stamps, not lower's %q, %q",
					agentsStream, agents.Config.MaxBytes, agents.Config.Replicas, version, inputs, row, bound, boundInputs)
			}
			s.requireServingDiffers(agentsStream, agentsReaders...)
		})
	})

	// (4) Age refusals: ENVOY_NOTIFICATIONS at 73 hours, then at no age limit, each its own fixture,
	// with a fitting byte lowering beside, its duplicate window and count limit the declaration's.
	// lower refuses before any store update naming the stream and both ages; the unchanged-stop
	// release leaves every store, the current age among it, as it was.
	t.Run("case_4_age_decrease_refusal", func(t *testing.T) {
		t.Parallel()
		for _, age := range []time.Duration{73 * time.Hour, 0} {
			t.Run(fmt.Sprintf("current_age_%s", age), func(t *testing.T) {
				t.Parallel()
				var target time.Duration
				s := startStack(t, res, func(ctx context.Context, a *admin) {
					a.makeDeclared(ctx)
					declared := declaredStream(t, a.settings, bus.Stream).Config
					target = declared.MaxAge
					a.update(ctx, bus.Stream, func(config *nats.StreamConfig) {
						config.MaxAge = age
						config.MaxBytes = declared.MaxBytes + 1<<20
					})
					subject := literalSubject(declared.Subjects[0], "heldroute")
					for i := range 3 {
						a.publish(ctx, subject, []byte(fmt.Sprintf(`{"heldroute":"notification %d"}`, i)))
					}
				})
				if target <= 0 || (age > 0 && age <= target) {
					t.Fatalf("%s declares the age %s, which a current age of %s does not lower", bus.Stream, target, age)
				}
				current := age.String()
				if age <= 0 {
					current = "0s (no limit)"
				}
				names := declaredNames()
				before := s.jsreadStores(names)
				r := s.streams("lower")
				for _, want := range []string{bus.Stream, "max_age is " + current + ", want " + target.String()} {
					if r.code != 1 || !strings.Contains(r.output(), want) {
						t.Fatalf("lower of %s at age %s exited %d, want its age refusal naming %q:\n%s", bus.Stream, current, r.code, want, r.output())
					}
				}
				id := s.row().HoldID
				s.requireStopUnchanged(id, writerhold.CommandStreamsLower)
				s.release(id, "the refused lower changed nothing")
				requireUnchanged(t, before, s.jsreadStores(names), "a refused age decrease")
			})
		}
	})

	// (5) Phases and stamps. In released and prepare fixtures the operator, admitted through the
	// real callout, sends STREAM.UPDATE of each lower target, refused with a NATS permission
	// violation; the prepare hold is aborted before the readback. In a lowering fixture, lower's
	// callback runs on a held row under its admitted, signed intent, changes only the permitted limit
	// fields and writes no topology stamp, and after the update the readback and every head serving
	// process show every store's stamps and stream id current.
	t.Run("case_5_phase_refusals_and_stamps", func(t *testing.T) {
		t.Parallel()
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
			t.Run(string(phase), func(t *testing.T) {
				t.Parallel()
				s := startStack(t, res, func(ctx context.Context, a *admin) { a.makeDeclared(ctx) })
				names := declaredNames()
				before := s.jsreadStores(names)
				requests := map[string][]byte{}
				for _, target := range []string{agentsStream, consumersStream, intakeStream} {
					config := before[target].Config
					config.MaxBytes = declaredStream(t, s.settings, target).Config.MaxBytes / 2
					requests["$JS.API.STREAM.UPDATE."+target] = streamBody(t, config)
				}
				var hold string
				if phase == natsgrant.OperatorPhasePrepare {
					hold = s.prepare(holdrecord.WorkflowStreamsUpdate, "case 5's prepared hold")
				}
				logGrant(t, "operator "+string(phase), natsgrant.Operator(phase))
				requireRefused(t, s.probeRequests(operatorAccount, natsgrant.OperatorInbox, requests), "the "+string(phase)+" operator")
				if hold != "" {
					s.abortFromPrepare(hold, "case 5's prepared hold ends")
				}
				requireUnchanged(t, before, s.jsreadStores(names), "the "+string(phase)+" operator's refused updates")
			})
		}
		t.Run("lowered", func(t *testing.T) {
			t.Parallel()
			var row int64
			s := startStack(t, res, func(ctx context.Context, a *admin) {
				a.makeDeclared(ctx)
				row = declaredStream(t, a.settings, agentsStream).Config.MaxBytes
				a.update(ctx, agentsStream, func(config *nats.StreamConfig) { config.MaxBytes = 2 * row })
			})
			names := declaredNames()
			before := s.jsreadStores(names)
			id := s.routeLower()
			s.requireLowerHeld(id, before, map[string]int64{agentsStream: row}, nil)
			s.completeRoute(id)
			requireDeclaredAndStamped(t, s.settings, s.jsreadStores(names), before)
			s.requireServingCurrent()
		})
	})
}

// lowerReading is one store's reading as `streams lower` records it in its done entry, under
// reading.<store> (writerhold's lowerRecord).
type lowerReading struct {
	Bytes           uint64 `json:"bytes"`
	Msgs            uint64 `json:"msgs"`
	LastSeq         uint64 `json:"last_seq"`
	CurrentMaxBytes int64  `json:"current_max_bytes"`
	TargetMaxBytes  int64  `json:"target_max_bytes"`
	CurrentMaxMsgs  int64  `json:"current_max_msgs"`
	TargetMaxMsgs   int64  `json:"target_max_msgs"`
	CurrentMaxAge   string `json:"current_max_age"`
	TargetMaxAge    string `json:"target_max_age"`
	ReserveBytes    uint64 `json:"reserve_bytes"`
	ReserveMsgs     uint64 `json:"reserve_msgs"`
	BarrierPresent  bool   `json:"barrier_present"`
	Changed         bool   `json:"changed"`
}

// lowerReadings are the readings hold id's done `streams lower` entry records, by store.
func (s *stack) lowerReadings(id string) map[string]lowerReading {
	s.t.Helper()
	done, ok := s.journal(id).Latest(writerhold.CommandStreamsLower, holdrecord.StateDone)
	if !ok {
		s.t.Fatalf("hold %s holds no done %s", id, writerhold.CommandStreamsLower)
	}
	readings := map[string]lowerReading{}
	for key, value := range done.Outputs {
		store, ok := strings.CutPrefix(key, "reading.")
		if !ok {
			continue
		}
		var reading lowerReading
		if err := json.Unmarshal([]byte(value), &reading); err != nil {
			s.t.Fatalf("decode the reading of %s: %v", store, err)
		}
		readings[store] = reading
	}
	s.t.Logf("hold %s's lower readings: %+v", id, readings)
	return readings
}

// routeLower runs `streams lower` without --hold, which prepares and sets its own streams-update
// hold, and requires it done but not completing the record: its output names `streams update
// --hold` as the next step and never release, and `hold release` is refused while the lower alone
// is done. It returns the hold's id; the hold stays set.
func (s *stack) routeLower() string {
	s.t.Helper()
	r := s.streams("lower")
	if r.code != 0 {
		s.t.Fatalf("streams lower exited %d: %s", r.code, r.output())
	}
	id := s.row().HoldID
	if !strings.Contains(r.stdout, "run envoy-infra streams update --hold "+id+" next") || strings.Contains(r.stdout, "hold release") {
		s.t.Fatalf("lower's output does not name streams update --hold %s alone as its next step:\n%s", id, r.stdout)
	}
	if s.journal(id).Complete {
		s.t.Fatalf("a lower alone completed hold %s's record", id)
	}
	if rel := s.hold("release", "--hold", id, "--reason", "release after a lower alone"); rel.code != 1 {
		s.t.Fatalf("hold release after a lower alone exited %d, want its refusal: %s", rel.code, rel.output())
	}
	return id
}

// completeRoute runs the final `streams update --hold id` with the same settings, requires it done,
// completing the record and naming release as the next step, and releases the hold.
func (s *stack) completeRoute(id string) {
	s.t.Helper()
	r := s.streams("update", "--hold", id)
	if r.code != 0 || !strings.Contains(r.stdout, "streams update done in hold "+id+": release it with envoy-infra hold release --hold "+id) {
		s.t.Fatalf("the final update of hold %s exited %d, want done naming its release:\n%s", id, r.code, r.output())
	}
	if !s.journal(id).Complete {
		s.t.Fatalf("the final update did not complete hold %s's record: %v", id, s.journalCommands(id))
	}
	s.release(id, "the lower and update route is done")
}

// requireLowerHeld is lower's callback read while hold id is set after its lower: the row held under
// id, the lower's intent admitted under a signed row and binding this head's topology version and
// inputs digest; and, read as the operator under the held grant, each store of before kept but for
// the limits lower lowers, bytes to their row's for each store of bytes and messages for each of
// msgs: its other settings, its metadata (no topology stamp written, its stream id kept), its
// creation, its stored messages and its sequences.
func (s *stack) requireLowerHeld(id string, before map[string]storeReading, bytes, msgs map[string]int64) {
	s.t.Helper()
	row := s.row()
	if row.Phase != natsgrant.OperatorPhaseHeld || row.HoldID != id {
		s.t.Fatalf("after the lower the row is %s under %s, want held under %s", row.Phase, row.HoldID, id)
	}
	intent, ok := s.journal(id).Latest(writerhold.CommandStreamsLower, holdrecord.StateIntent)
	version, inputs := appliedStamps()
	if !ok || intent.Row == nil || intent.Row.Gen == 0 || intent.Inputs["topology_version"] != version || intent.Inputs["topology_inputs"] != inputs {
		s.t.Fatalf("hold %s's lower has no admitted intent binding topology %q and inputs %q under a signed row: %+v", id, version, inputs, intent)
	}
	nc := s.operator()
	defer nc.Close()
	held := readStores(s.t, nc, declaredNames())
	for name, b := range before {
		got := held[name]
		if b.Present != got.Present {
			s.t.Fatalf("%s was present %t before the lower and is %t", name, b.Present, got.Present)
		}
		if !b.Present {
			continue
		}
		want := b.Config
		if limit, ok := bytes[name]; ok {
			want.MaxBytes = limit
		}
		if limit, ok := msgs[name]; ok {
			want.MaxMsgs = limit
		}
		switch {
		case !configEqual(want, got.Config):
			s.t.Fatalf("lower changed %s beyond its permitted limits:\nwant %+v\ngot  %+v", name, want, got.Config)
		case !b.Created.Equal(got.Created) || !storedRecordsEqual(b.State, got.State):
			s.t.Fatalf("lower changed %s's stored records: %+v, then %+v", name, b.State, got.State)
		}
	}
}

// requireNextHoldBarrier sets a later streams-update hold with `hold set`, reads bucket behind its
// barrier puts times on the operator's held connection under that hold's id (writerhold.ReadBucket,
// a held read of a bucket), each put accepted and no read UNKNOWN, then requires the bucket to hold
// one record on its fixed barrier key, holding that hold's id, and no per-hold barrier key, and
// releases the hold.
func (s *stack) requireNextHoldBarrier(bucket string, puts int) {
	s.t.Helper()
	if r := s.hold("set", "--workflow", string(holdrecord.WorkflowStreamsUpdate), "--reason", "the next hold's barrier reads"); r.code != 0 {
		s.t.Fatalf("the next hold's set exited %d: %s", r.code, r.output())
	}
	id := s.row().HoldID
	nc := s.operator()
	defer nc.Close()
	stream := "KV_" + bucket
	ctx, cancel := context.WithTimeout(s.t.Context(), 5*time.Minute)
	defer cancel()
	for put := 1; put <= puts; put++ {
		err := writerhold.ReadBucket(ctx, nc, bucket, id, func(context.Context) error { return nil })
		info, found, infoErr := streams.StreamInfo(ctx, nc, stream)
		if infoErr != nil || !found {
			s.t.Fatalf("read %s after barrier write %d: found %t, %v", stream, put, found, infoErr)
		}
		s.t.Logf("hold %s's barrier write %d: %v; %s holds %d bytes, %d messages, last_seq %d, max_bytes %d",
			id, put, err, stream, info.State.Bytes, info.State.Msgs, info.State.LastSeq, info.Config.MaxBytes)
		if err != nil {
			s.t.Fatalf("the next hold's barrier write %d on the just-lowered %s: %v", put, stream, err)
		}
	}
	key := "$KV." + bucket + "." + kvrecords.HoldBarrierKey
	var answer struct {
		Message *struct {
			Data []byte `json:"data"`
		} `json:"message,omitempty"`
	}
	if err := streams.Request(ctx, nc, "$JS.API.STREAM.MSG.GET."+stream, map[string]string{"last_by_subj": key}, &answer); err != nil || answer.Message == nil {
		s.t.Fatalf("read %s's barrier key: %v", stream, err)
	}
	if string(answer.Message.Data) != id {
		s.t.Fatalf("%s's barrier key holds %q, want the latest hold's id %q", stream, answer.Message.Data, id)
	}
	if fixed := subjectCounts(s.t, ctx, nc, stream, key); fixed[key] != 1 {
		s.t.Fatalf("%s holds %d records on its barrier key, want 1", stream, fixed[key])
	}
	if perHold := subjectCounts(s.t, ctx, nc, stream, key+".>"); len(perHold) != 0 {
		s.t.Fatalf("%s holds per-hold barrier keys: %v", stream, perHold)
	}
	nc.Close()
	s.release(id, "the next hold read the just-lowered bucket")
}

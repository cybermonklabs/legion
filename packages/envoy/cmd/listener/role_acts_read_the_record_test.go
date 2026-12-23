package main

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const driftRevision = uint64(1) << 62

func roleClaimCopy(t *testing.T, registry *store.Registry) (*sync.RWMutex, *kvwatch.Copy[string], *kvwatch.Watcher) {
	t.Helper()
	fields := reflect.ValueOf(registry).Elem()
	field := func(name string) reflect.Value {
		value := fields.FieldByName(name)
		return reflect.NewAt(value.Type(), unsafe.Pointer(value.UnsafeAddr()))
	}
	return field("holdersMu").Interface().(*sync.RWMutex),
		field("roleHolders").Interface().(*kvwatch.Copy[string]),
		field("roleWatcher").Elem().Interface().(*kvwatch.Watcher)
}

func dropRoleFromCopy(t *testing.T, registry *store.Registry, role string) {
	t.Helper()
	guard, roleCopy, watcher := roleClaimCopy(t, registry)
	guard.Lock()
	defer guard.Unlock()
	if outcome := roleCopy.Evict(watcher, watcher.Epoch(), role, driftRevision); outcome != kvwatch.Applied {
		t.Fatalf("take role %s out of the copy: outcome %d, want it applied", role, outcome)
	}
}

func holdRoleInCopy(t *testing.T, registry *store.Registry, role, holder string) {
	t.Helper()
	guard, roleCopy, watcher := roleClaimCopy(t, registry)
	guard.Lock()
	defer guard.Unlock()
	if outcome := roleCopy.Put(watcher, watcher.Epoch(), role, holder, driftRevision); outcome != kvwatch.Applied {
		t.Fatalf("give %s role %s in the copy: outcome %d, want it applied", holder, role, outcome)
	}
}

func requireDrift(t *testing.T, registry *store.Registry, role, copyNames, storeNames string) {
	t.Helper()
	guard, roleCopy, _ := roleClaimCopy(t, registry)
	guard.RLock()
	inCopy, _ := roleCopy.Get(role)
	guard.RUnlock()
	claim, err := registry.RoleClaim(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's claim record: %v", role, err)
	}
	if inCopy != copyNames || claim.HolderSessionID != storeNames {
		t.Fatalf("role %s: the copy names %q and the claim record %q, want the copy naming %q and the record %q",
			role, inCopy, claim.HolderSessionID, copyNames, storeNames)
	}
}

var errRoleBucketReadFailed = errors.New("the role bucket's read did not answer")

func failRoleClaimReads(t *testing.T, registry *store.Registry) *atomic.Int64 {
	t.Helper()
	reads := &atomic.Int64{}
	setRegistryRoleKV(t, registry, bucketThatFails{
		KeyValue: registryRoleKV(t, registry),
		before:   func() { reads.Add(1) },
		err:      errRoleBucketReadFailed,
	})
	return reads
}

func keptLaneHeadReads(t *testing.T, client *bus.Client, role string) func() int64 {
	t.Helper()
	lane := fmt.Sprintf("%q", bus.KeptRoleSubject(role))
	requests := make(chan *natsgo.Msg, 1<<12)
	sub, err := client.Conn.ChanSubscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, requests)
	if err != nil {
		t.Fatalf("watch the stored-message reads: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := client.Conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the stored-message reads: %v", err)
	}
	var reads int64
	return func() int64 {
		t.Helper()
		if err := client.Conn.Flush(); err != nil {
			t.Fatalf("flush the stored-message reads: %v", err)
		}
		for {
			select {
			case request := <-requests:
				if strings.Contains(string(request.Data), lane) {
					reads++
				}
			default:
				return reads
			}
		}
	}
}

func unreadableLaneHead(t *testing.T, client *bus.Client, role string) {
	t.Helper()
	if _, err := client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(role), []byte("{"), 0); err != nil {
		t.Fatalf("write role %s's cursor no read can decode: %v", role, err)
	}
}

func logRecordsNamed(logs, name, role string) []map[string]any {
	return linesIn(logs, name, map[string]any{"role": role})
}

var liveRoleActEntry = session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}

type roleActRig struct {
	harness  listenerDeliveryHarness
	cfg      listenerDeliveryHandlerConfig
	forwards chan keptHandover
}

func newRoleActRig(t *testing.T) *roleActRig {
	t.Helper()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	rig := &roleActRig{harness: harness, forwards: make(chan keptHandover, 64)}
	cfg := rig.harness.config
	cfg.forwardRole = inlineForward(func(subject string, item contracts.Envelope, msgID string, _ time.Duration) error {
		rig.forwards <- keptHandover{holder: strings.TrimPrefix(subject, contracts.AgentTopicPrefix), key: item.DedupeKey, msgID: msgID}
		return nil
	})
	rig.cfg = wireTestRoleForwarder(t, cfg)
	return rig
}

func (r *roleActRig) register(t *testing.T, sessionID string) {
	t.Helper()
	if err := r.harness.sessions.Put(sessionID, liveRoleActEntry); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

func (r *roleActRig) claim(t *testing.T, sessionID, role string) {
	t.Helper()
	claimRoleWith(t, r.harness, sessionID, role, liveRoleActEntry)
}

func (r *roleActRig) deliver(t *testing.T, role, key string) contracts.Envelope {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
	coreNATSDeliveryHandler(r.cfg)(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	r.cfg.roleForwards.settled(t)
	return item
}

func (r *roleActRig) keep(t *testing.T, role, key string) contracts.Envelope {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key)
	if _, err := keepRoleMessage(r.cfg, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep a copy on role %s's lane; the listener log says why:\n%s", role, r.harness.logs.String())
	}
	return item
}

func (r *roleActRig) walk(t *testing.T, role, holder string) (roleKeepDrainResult, error) {
	t.Helper()
	ctx := testwait.Context(t)
	lane := keptLane{role: role}
	head, err := readKeptLaneHead(ctx, r.harness.client, lane)
	if err != nil || !head.left {
		t.Fatalf("read role %s's kept lane head: %+v, %v; want a copy left on it", role, head, err)
	}
	return walkKeptRole(ctx, r.cfg, lane, holder, liveRoleActEntry, head, time.Now, reportsInline)
}

func (r *roleActRig) handOver(t *testing.T, role string, clk *clocktest.Fake) (handoverEnd, <-chan error) {
	t.Helper()
	cfg := r.cfg
	cfg.clock = clk
	ctx, cancel := clk.WithTimeout(testwait.Context(t), 2*roleKeepDrainRetryPause)
	t.Cleanup(cancel)
	ended := startDrain(ctx, cfg, role, time.Now)
	return endedOrPaused(t, clk, roleKeepDrainRetryPause, ended), ended
}

func (r *roleActRig) awaitForward(t *testing.T, holder string, item contracts.Envelope) {
	t.Helper()
	forwarded := testwait.Receive(t, fmt.Sprintf("event %s's forward to %s", item.EventID, holder), r.forwards)
	if forwarded.holder != holder || forwarded.key != roleForwardDedupePrefix+item.DedupeKey {
		t.Fatalf("the forward reached %s under %s, want event %s's to %s:\n%s",
			forwarded.holder, forwarded.key, item.EventID, holder, r.harness.logs.String())
	}
}

func (r *roleActRig) requireNoForward(t *testing.T, role string) {
	t.Helper()
	awaitKeptHandoversIdle(t, &r.cfg, role)
	select {
	case forwarded := <-r.forwards:
		t.Fatalf("a forward reached %s under %s, want none:\n%s", forwarded.holder, forwarded.key, r.harness.logs.String())
	default:
	}
}

// Every act that turns on who holds a role reads that role's claim record, in both directions the
// copy can be wrong in: a surplus copy names a session the record does not (the record names
// another session or none), and a lost copy lacks a claim the record gives a session. Each act is
// required to do what the record says: the role message, the kept-role sweep, the drain hold and
// the handover's retry. The handover's pauses run on a fake clock the case moves (handOver), so a
// handover that retries is one that armed its pause there. The test logs the cases it ran and
// their count.
func TestEachActReadsTheRecordInBothDirections(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_act_holder"
		other  = "ses_act_other"
	)
	var (
		casesMu sync.Mutex
		cases   []string
	)
	t.Cleanup(func() {
		casesMu.Lock()
		defer casesMu.Unlock()
		t.Logf("%d cases, each act run on a copy that disagrees with the claim record: %s", len(cases), strings.Join(cases, "; "))
	})
	leaf := func(t *testing.T) {
		name := strings.TrimPrefix(t.Name(), "TestEachActReadsTheRecordInBothDirections/")
		casesMu.Lock()
		cases = append(cases, name)
		casesMu.Unlock()
		t.Logf("case: %s", name)
	}

	t.Run("role message", func(t *testing.T) {
		t.Parallel()
		t.Run("surplus", func(t *testing.T) {
			t.Parallel()
			t.Run("another session", func(t *testing.T) {
				t.Parallel()
				leaf(t)
				const role = "act-message-surplus"
				rig := newRoleActRig(t)
				rig.register(t, holder)
				rig.claim(t, other, role)
				holdRoleInCopy(t, rig.harness.registry, role, holder)
				requireDrift(t, rig.harness.registry, role, holder, other)

				item := rig.deliver(t, role, "act-message-surplus")

				rig.awaitForward(t, other, item)
				rig.requireNoForward(t, role)
			})
		})
		t.Run("lost", func(t *testing.T) {
			t.Parallel()
			leaf(t)
			const role = "act-message-lost"
			rig := newRoleActRig(t)
			rig.claim(t, holder, role)
			dropRoleFromCopy(t, rig.harness.registry, role)
			requireDrift(t, rig.harness.registry, role, "", holder)

			item := rig.deliver(t, role, "act-message-lost")

			rig.awaitForward(t, holder, item)
			assertNothingKept(t, rig.harness.client, role)
		})
	})

	t.Run("kept-role sweep", func(t *testing.T) {
		t.Parallel()
		t.Run("surplus", func(t *testing.T) {
			t.Parallel()
			leaf(t)
			const role = "act-sweep-surplus"
			rig := newRoleActRig(t)
			rig.register(t, holder)
			rig.keep(t, role, "act-sweep-surplus")
			holdRoleInCopy(t, rig.harness.registry, role, holder)
			requireDrift(t, rig.harness.registry, role, holder, "")
			reads := keptLaneHeadReads(t, rig.harness.client, role)

			sweepOnce(testwait.Context(t), rig.cfg)

			rig.requireNoForward(t, role)
			if got := reads(); got == 0 {
				t.Fatalf("the sweep read role %s's kept lane %d times; want it read and handed over, as every lane is", role, got)
			}
			if wakes := sweptRoleWakes(t, rig.harness.client, role); len(wakes) != 1 {
				t.Fatalf("the sweep raised %d wake reports for role %s, want one: its handover resolved the role as no claim record names it, unheld:\n%s",
					len(wakes), role, rig.harness.logs.String())
			}
		})
		t.Run("lost", func(t *testing.T) {
			t.Parallel()
			leaf(t)
			const role = "act-sweep-lost"
			rig := newRoleActRig(t)
			item := rig.keep(t, role, "act-sweep-lost")
			rig.claim(t, holder, role)
			dropRoleFromCopy(t, rig.harness.registry, role)
			requireDrift(t, rig.harness.registry, role, "", holder)
			reads := keptLaneHeadReads(t, rig.harness.client, role)

			sweepOnce(testwait.Context(t), rig.cfg)

			rig.awaitForward(t, holder, item)
			if got := reads(); got == 0 {
				t.Fatalf("the sweep that handed role %s's copy over read its kept lane %d times, as the counter counts it; want its reads counted", role, got)
			}
		})
	})

	t.Run("drain hold", func(t *testing.T) {
		t.Parallel()
		t.Run("surplus", func(t *testing.T) {
			t.Parallel()
			leaf(t)
			const role = "act-drain-surplus"
			rig := newRoleActRig(t)
			rig.register(t, holder)
			rig.keep(t, role, "act-drain-surplus")
			holdRoleInCopy(t, rig.harness.registry, role, holder)
			requireDrift(t, rig.harness.registry, role, holder, "")

			result, err := rig.walk(t, role, holder)

			if err != nil || result.end != roleKeepHolderMoved || result.forwarded != 0 {
				t.Fatalf("the walk for %s ended %d having forwarded %d, error %v; want it ended as a moved holder with nothing forwarded: no claim record names %s",
					holder, result.end, result.forwarded, err, holder)
			}
			rig.requireNoForward(t, role)
		})
		t.Run("lost", func(t *testing.T) {
			t.Parallel()
			leaf(t)
			const role = "act-drain-lost"
			rig := newRoleActRig(t)
			item := rig.keep(t, role, "act-drain-lost")
			rig.claim(t, holder, role)
			rig.register(t, other)
			holdRoleInCopy(t, rig.harness.registry, role, other)
			requireDrift(t, rig.harness.registry, role, other, holder)

			result, err := rig.walk(t, role, holder)

			if err != nil || result.end != roleKeepLaneDrained || result.forwarded != 1 {
				t.Fatalf("the walk for %s ended %d having forwarded %d, error %v; want the lane drained with its one copy forwarded: the claim record names %s",
					holder, result.end, result.forwarded, err, holder)
			}
			rig.awaitForward(t, holder, item)
		})
	})

	t.Run("handover retry", func(t *testing.T) {
		t.Parallel()
		t.Run("surplus", func(t *testing.T) {
			t.Parallel()
			leaf(t)
			const role = "act-retry-surplus"
			rig := newRoleActRig(t)
			rig.register(t, holder)
			rig.keep(t, role, "act-retry-surplus")
			unreadableLaneHead(t, rig.harness.client, role)
			holdRoleInCopy(t, rig.harness.registry, role, holder)
			requireDrift(t, rig.harness.registry, role, holder, "")

			end, _ := rig.handOver(t, role, clocktest.New(time.Now()))

			if end.paused || end.err != nil {
				t.Fatalf("the handover of role %s armed its first pause of %s to read the lane again: %v, and reported %v (its clock held %v); want it ended at its first lane read with nothing reported and no pause armed: no claim record names a holder waiting",
					role, roleKeepDrainRetryPause, end.paused, end.err, end.armed)
			}
			rig.requireNoForward(t, role)
		})
		t.Run("lost", func(t *testing.T) {
			t.Parallel()
			leaf(t)
			const role = "act-retry-lost"
			rig := newRoleActRig(t)
			rig.keep(t, role, "act-retry-lost")
			unreadableLaneHead(t, rig.harness.client, role)
			rig.claim(t, holder, role)
			dropRoleFromCopy(t, rig.harness.registry, role)
			requireDrift(t, rig.harness.registry, role, "", holder)
			reads := keptLaneHeadReads(t, rig.harness.client, role)
			clk := clocktest.New(time.Now())

			end, ended := rig.handOver(t, role, clk)

			if !end.paused {
				t.Fatalf("the handover of role %s ended reporting %v with no pause armed on its clock (it held %v); want it to wait out a pause of %s, read the lane again and report the read that failed: the claim record names %s",
					role, end.err, end.armed, roleKeepDrainRetryPause, holder)
			}
			read := reads()
			clk.Advance(roleKeepDrainRetryPause)
			testwait.Eventually(t, "the handover's read of role "+role+"'s kept lane after its pause", func() bool { return reads() > read })
			clk.Advance(roleKeepDrainRetryPause)
			if err := testwait.Receive(t, "the handover to end with its window", ended); err == nil {
				t.Fatalf("the handover of role %s waited out its pause of %s and read the lane again, and reported nothing; want it to report the read that failed: the claim record names %s",
					role, roleKeepDrainRetryPause, holder)
			}
		})
	})
}

// No act forwards on a claim record it could not read. Every read of the role bucket's records
// fails, while the copy, which the watcher still follows, names the role's live holder: a role
// message is kept on the role's kept lane and reaches nobody, and a kept copy reaches nobody
// through the drain hold, the handover or the sweep. A registration whose renewal cannot read the
// claim is answered 200 all the same, and its WARN names the role. The control runs the same
// drives with the reads answering: the message and each kept copy reach the holder, and the
// registration renews the claim with no WARN. The handover's pauses run on a fake clock
// (handOver), so a handover that would read again is one that armed its pause there.
func TestTheActHoldsOnAFailedRead(t *testing.T) {
	t.Parallel()
	const holder = "ses_act_held"
	for _, reads := range []struct {
		name string
		fail bool
	}{
		{name: "the claim read fails", fail: true},
		{name: "control: the claim read answers"},
	} {
		t.Run(reads.name, func(t *testing.T) {
			t.Parallel()
			t.Run("role message", func(t *testing.T) {
				t.Parallel()
				const role = "act-held-message"
				rig := newRoleActRig(t)
				rig.claim(t, holder, role)
				var failed *atomic.Int64
				if reads.fail {
					failed = failRoleClaimReads(t, rig.harness.registry)
				}
				probe, err := rig.harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + role)
				if err != nil {
					t.Fatalf("subscribe to the role topic's exception lane: %v", err)
				}
				t.Cleanup(func() { _ = probe.Unsubscribe() })
				if err := rig.harness.client.Conn.Flush(); err != nil {
					t.Fatalf("flush the probe: %v", err)
				}

				item := rig.deliver(t, role, "act-held-message")

				if !reads.fail {
					rig.awaitForward(t, holder, item)
					assertNothingKept(t, rig.harness.client, role)
					noException(t, probe)
					return
				}
				if failed.Load() == 0 {
					t.Fatalf("the role message read no claim record, so no read of it failed")
				}
				waitForKeptRoleMessage(t, rig.harness.client, role, item.EventID)
				rig.requireNoForward(t, role)
				noException(t, probe)
				logs := rig.harness.logs.String()
				kept := logRecordsNamed(logs, "listener kept role message for the role's next holder", role)
				if len(kept) != 1 || kept[0]["reason"] != string(roleClaimUnread) {
					t.Fatalf("the kept lines for role %s are %v, want one naming the reason %s:\n%s", role, kept, roleClaimUnread, logs)
				}
				if failedKeeps := logRecordsNamed(logs, "listener role holder lookup failed", role); len(failedKeeps) != 0 {
					t.Fatalf("the lane logged %v, the line of a keep that failed, for a message it kept:\n%s", failedKeeps, logs)
				}
			})

			t.Run("kept copy", func(t *testing.T) {
				t.Parallel()
				t.Run("drain hold", func(t *testing.T) {
					t.Parallel()
					const role = "act-held-drain"
					rig := newRoleActRig(t)
					rig.claim(t, holder, role)
					item := rig.keep(t, role, "act-held-drain")
					var failed *atomic.Int64
					if reads.fail {
						failed = failRoleClaimReads(t, rig.harness.registry)
					}

					result, err := rig.walk(t, role, holder)

					if !reads.fail {
						if err != nil || result.end != roleKeepLaneDrained || result.forwarded != 1 {
							t.Fatalf("the walk ended %d having forwarded %d, error %v; want its one copy forwarded", result.end, result.forwarded, err)
						}
						rig.awaitForward(t, holder, item)
						return
					}
					if !errors.Is(err, errRoleBucketReadFailed) || result.end != roleKeepDrainFailed || result.forwarded != 0 || failed.Load() == 0 {
						t.Fatalf("the walk ended %d having forwarded %d after %d claim reads, error %v; want it failed on the claim read with nothing forwarded",
							result.end, result.forwarded, failed.Load(), err)
					}
					rig.requireNoForward(t, role)
				})
				t.Run("handover", func(t *testing.T) {
					t.Parallel()
					const role = "act-held-handover"
					rig := newRoleActRig(t)
					rig.claim(t, holder, role)
					item := rig.keep(t, role, "act-held-handover")
					var failed *atomic.Int64
					if reads.fail {
						failed = failRoleClaimReads(t, rig.harness.registry)
					}

					end, _ := rig.handOver(t, role, clocktest.New(time.Now()))

					if !reads.fail {
						if end.paused || end.err != nil {
							t.Fatalf("the handover of role %s armed a pause of %s: %v, and reported %v (its clock held %v); want it ended with nothing reported",
								role, roleKeepDrainRetryPause, end.paused, end.err, end.armed)
						}
						rig.awaitForward(t, holder, item)
						requireLeftLines(t, rig.harness.logs.String(), role, 0, nil, "")
						return
					}
					if end.paused || end.err != nil || failed.Load() == 0 {
						t.Fatalf("the handover of role %s armed its first pause of %s to resolve the holder again: %v, after %d claim reads, reporting %v (its clock held %v); want it ended at its first resolution with nothing reported and no pause armed, leaving the lane to the sweep",
							role, roleKeepDrainRetryPause, end.paused, failed.Load(), end.err, end.armed)
					}
					rig.requireNoForward(t, role)
					requireLeftLines(t, rig.harness.logs.String(), role, 1, map[string]any{
						"read":              "listener kept role message could not resolve the role's holder",
						"bound":             float64(roleKeepHolderWindow),
						"claim_read_failed": true,
					}, errRoleBucketReadFailed.Error())
				})
				t.Run("sweep", func(t *testing.T) {
					t.Parallel()
					const role = "act-held-sweep"
					rig := newRoleActRig(t)
					rig.claim(t, holder, role)
					item := rig.keep(t, role, "act-held-sweep")
					var failed *atomic.Int64
					if reads.fail {
						failed = failRoleClaimReads(t, rig.harness.registry)
					}
					laneReads := keptLaneHeadReads(t, rig.harness.client, role)

					sweepOnce(testwait.Context(t), rig.cfg)

					if !reads.fail {
						rig.awaitForward(t, holder, item)
						return
					}
					rig.requireNoForward(t, role)
					if got := laneReads(); got == 0 || failed.Load() == 0 {
						t.Fatalf("the sweep read role %s's kept lane %d times and its handover made %d claim reads; want the lane handed over and held on the claim read that failed",
							role, got, failed.Load())
					}
					if wakes := sweptRoleWakes(t, rig.harness.client, role); len(wakes) != 0 {
						t.Fatalf("the sweep raised %d wake reports for role %s, want none: a resolution that did not answer says nothing of whether the role has a live holder", len(wakes), role)
					}
				})
			})

			t.Run("registration", func(t *testing.T) {
				t.Parallel()
				const role = "act-held-registration"
				rig := newRoleClaimRenewalRig(t)
				seeded := rig.seed(role, lapsedClaim(holder, holdingProcess))
				var failed *atomic.Int64
				if reads.fail {
					failed = failRoleClaimReads(t, rig.registry)
				}

				rig.register(holder, holdingProcess)

				entry, err := rig.roleKV.Get(role)
				if err != nil {
					t.Fatalf("read role %s's claim from the bucket: %v", role, err)
				}
				stored, err := store.DecodeRoleClaim(entry.Value())
				if err != nil {
					t.Fatalf("decode role %s's claim: %v", role, err)
				}
				var unrenewed []map[string]any
				for _, warning := range warnLinesNaming(rig.logs.String(), holder) {
					if warning["msg"] == "listener subscribe left a role claim unrenewed" && strings.Contains(fmt.Sprint(warning["error"]), role) {
						unrenewed = append(unrenewed, warning)
					}
				}
				if !reads.fail {
					if len(unrenewed) != 0 || stored.RenewedAt <= seeded.RenewedAt {
						t.Fatalf("the registration left the claim renewed at %d (it was %d) and logged %v; want it renewed with no WARN",
							stored.RenewedAt, seeded.RenewedAt, unrenewed)
					}
					return
				}
				if len(unrenewed) != 1 || failed.Load() == 0 {
					t.Fatalf("the registration made %d claim reads and logged %v; want one WARN naming role %s:\n%s",
						failed.Load(), unrenewed, role, rig.logs.String())
				}
				if stored.RenewedAt != seeded.RenewedAt {
					t.Fatalf("the claim is renewed at %d, want it left at %d: no renewal is written over a claim no read answered", stored.RenewedAt, seeded.RenewedAt)
				}
			})
		})
	}
}

// A copy that kept a claim the store dropped gives that claim's session no role delivery. The
// role's claim record is deleted from the bucket behind the listener's copy, as another
// listener's release or the role claim reaper deletes it, and the copy goes on naming the live
// session that held it. The first role message after it does not reach that session: the role is
// unclaimed, so the message is kept for its next holder.
func TestARoleCopySurplusClaimGetsNoRoleDelivery(t *testing.T) {
	t.Parallel()
	const (
		role   = "act-copy-surplus"
		holder = "ses_act_copy_surplus"
	)
	rig := newRoleActRig(t)
	rig.claim(t, holder, role)
	if err := registryRoleKV(t, rig.harness.registry).Delete(role); err != nil {
		t.Fatalf("delete role %s's claim record from the bucket: %v", role, err)
	}
	holdRoleInCopy(t, rig.harness.registry, role, holder)
	requireDrift(t, rig.harness.registry, role, holder, "")
	probe, err := rig.harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + role)
	if err != nil {
		t.Fatalf("subscribe to the role topic's exception lane: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := rig.harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the probe: %v", err)
	}

	item := rig.deliver(t, role, "act-copy-surplus")

	waitForKeptRoleMessage(t, rig.harness.client, role, item.EventID)
	rig.requireNoForward(t, role)
	noException(t, probe)
}

//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

func TestAnUnknownRemovalOutcomeCompletesItsForcedRepairBefore503(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.unknown-removal"
	for _, route := range []string{"admin_delete", "remove_all", "named"} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/repair_fails_%t", route, fail), func(t *testing.T) {
				t.Parallel()
				s := newCauseSession(t, "unknown_removal")
				var armed, committed, attempted atomic.Bool
				var r *reconcileRig
				clk := clocktest.New(time.Now())
				final := clk.Now().Add(listenerSendRequestBudget)
				known := &bucketWriteProbe{}
				interests := &bucketWriteProbe{answer: func(w observedBucketWrite) error {
					if w.key != s.id || w.kind == "Delete" || !armed.CompareAndSwap(true, false) {
						return nil
					}
					committed.Store(w.revision != 0)
					var readErr error
					if fail {
						readErr = errors.New("the required removal repair could not read its row")
					}
					r.reads.arm(s.id, func(context.Context) {
						attempted.Store(true)
						if !slices.Contains(clk.Armed(), final) {
							t.Errorf("the removal repair has no request-budget timer at %v: %v", final, clk.Armed())
						}
					}, readErr, nil)
					return natsgo.ErrTimeout
				}}
				r = newReconcileRig(t, interests, known)
				r.c.a.deps.clock = clk
				r.registerOK(t, s, topic)
				r.adminDelete(t, s.id)
				empty, before := storedReconcileKnown(t, r.c.url, s.id)
				if before == 0 || len(empty.Topics) != 0 {
					t.Fatalf("the original known record is not conclusively empty: revision %d, %v", before, empty.Topics)
				}
				s.body = s.body.with("title", "the registration held behind the removal")
				reached, release := r.holdRecordWrite(t, s.id, nil)
				releaseRecord := sync.OnceFunc(func() { close(release) })
				t.Cleanup(releaseRecord)
				answer := r.register(t, s, topic)
				testwait.Receive(t, "the changed registration before its record write", reached)
				beforeWrites := known.writes.Load()
				armed.Store(true)
				method, path, body := http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q}`, s.id)
				if route == "admin_delete" {
					method, path, body = http.MethodDelete, "/v1/interests/"+s.id, ""
				} else if route == "named" {
					body = fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, s.id, topic)
				}
				original := r.c.a.send(method, path, body, nil)
				requireStatus(t, original, http.StatusServiceUnavailable, "the unknown-outcome removal")
				if original.Header().Get("Retry-After") != "1" {
					t.Errorf("the unknown-outcome 503 carries Retry-After %q", original.Header().Get("Retry-After"))
				}
				if !committed.Load() || !attempted.Load() {
					t.Errorf("before its 503 the original removal committed %t and attempted its required repair %t", committed.Load(), attempted.Load())
				}
				afterOriginal, fenced := storedReconcileKnown(t, r.c.url, s.id)
				if len(afterOriginal.Topics) != 0 || !fail && (fenced <= before || known.writes.Load() == beforeWrites) || fail && fenced != before {
					t.Errorf("the original repair failure=%t left revision %d -> %d, topics %v, known writes %d; successful repair must move the empty record's fence", fail, before, fenced, afterOriginal.Topics, known.writes.Load()-beforeWrites)
				}
				var heldAttempt atomic.Bool
				if fail {
					r.reads.arm(s.id, func(context.Context) { heldAttempt.Store(true) }, errors.New("the held registration's required repair failed too"), nil)
				}
				releaseRecord()
				got := testwait.Receive(t, "the held registration after the original repair attempt", answer)
				requireStatus(t, got, http.StatusServiceUnavailable, "the registration fenced or failed during completion")
				if got.Header().Get("Retry-After") != "1" {
					t.Errorf("the held registration's 503 carries Retry-After %q", got.Header().Get("Retry-After"))
				}
				if fail && !heldAttempt.Load() {
					t.Error("the held registration selected its 503 without attempting its own required reconciliation")
				}
				record, _ := storedReconcileKnown(t, r.c.url, s.id)
				interest, _, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
				if err != nil || slices.Contains(interest.Topics, topic) || slices.Contains(record.Topics, topic) != fail {
					t.Errorf("original repair failure=%t: row %v, known %v, error %v; stale metadata permitted only after both attempted repairs fail", fail, interest.Topics, record.Topics, err)
				}
			})
		}
	}
}

func TestAnEmptyRemoveAllReplayDoesNotInventAnOperationFence(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.cross-listener-removal"
	for _, originalFailed := range []bool{true, false} {
		t.Run(fmt.Sprintf("original_route_was_lost_%t", !originalFailed), func(t *testing.T) {
			t.Parallel()
			s := newCauseSession(t, "empty_replay")
			var armed, attempted atomic.Bool
			var r *reconcileRig
			known := &bucketWriteProbe{}
			interests := &bucketWriteProbe{answer: func(w observedBucketWrite) error {
				if w.key == s.id && w.kind != "Delete" && armed.CompareAndSwap(true, false) {
					r.reads.arm(s.id, func(context.Context) { attempted.Store(true) }, errors.New("the original removal's forced repair failed"), nil)
					return natsgo.ErrTimeout
				}
				return nil
			}}
			r = newReconcileRig(t, interests, known)
			r.registerOK(t, s, topic)
			r.adminDelete(t, s.id)
			_, before := storedReconcileKnown(t, r.c.url, s.id)
			s.body = s.body.with("title", "the held registration's different title")
			reached, release := r.holdRecordWrite(t, s.id, nil)
			releaseRecord := sync.OnceFunc(func() { close(release) })
			t.Cleanup(releaseRecord)
			answer := r.register(t, s, topic)
			testwait.Receive(t, "the held record write", reached)
			if originalFailed {
				armed.Store(true)
				got := r.c.a.send(http.MethodDelete, "/v1/interests/"+s.id, "", nil)
				requireStatus(t, got, http.StatusServiceUnavailable, "the original removal whose repair fails")
				if !attempted.Load() {
					t.Error("the original request skipped rather than attempted its failed repair")
				}
			} else {
				if _, err := r.c.a.harness.registry.Remove(testwait.Context(t), s.id, nil, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
					t.Fatalf("the store mutation before the original listener disappears: %v", err)
				}
			}
			b := r.c.second(t, causeRigConfig{})
			beforeWrites := known.writes.Load()
			replay := b.send(http.MethodDelete, "/v1/interests/"+s.id, "", nil)
			requireStatus(t, replay, http.StatusNoContent, "the conclusively empty replay at another listener")
			empty, replayRevision := storedReconcileKnown(t, r.c.url, s.id)
			if replayRevision != before || len(empty.Topics) != 0 || known.writes.Load() != beforeWrites {
				t.Errorf("the empty replay invented a fence: revision %d -> %d, topics %v", before, replayRevision, empty.Topics)
			}
			var registrationAttempt atomic.Bool
			r.reads.arm(s.id, func(context.Context) { registrationAttempt.Store(true) }, errors.New("the held registration's repair failed"), nil)
			releaseRecord()
			got := testwait.Receive(t, "the held registration's truthful failure", answer)
			requireStatus(t, got, http.StatusServiceUnavailable, "the held registration with an attempted failed repair")
			if got.Header().Get("Retry-After") != "1" || !registrationAttempt.Load() {
				t.Errorf("the registration's 503 has Retry-After %q and attempted repair %t", got.Header().Get("Retry-After"), registrationAttempt.Load())
			}
			interest, _, err := b.harness.registry.RefreshAtLeader(testwait.Context(t), s.id)
			record, _ := storedReconcileKnown(t, r.c.url, s.id)
			if err != nil || len(interest.Topics) != 0 || !slices.Contains(record.Topics, topic) {
				t.Errorf("the documented failed-operation residual is row %v, record %v, error %v; want an empty row and stale record topic after the failed repair", interest.Topics, record.Topics, err)
			}
			if originalFailed {
				value, err := json.Marshal(map[string]any{"session_id": s.id})
				if err != nil {
					t.Fatal(err)
				}
				requireStatus(t, b.send(http.MethodPost, "/v1/interests/unsubscribe", string(value), nil), http.StatusOK, "a later successful reconciliation")
				if fixed, _ := storedReconcileKnown(t, r.c.url, s.id); len(fixed.Topics) != 0 {
					t.Errorf("a later successful reconciliation retained stale topics %v", fixed.Topics)
				}
			}
		})
	}
}

func TestAHeldRegistrationPutsNoTopicBackThatARemovalOfEverythingTook(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.removed-before-the-record"
	s := newCauseSession(t, "removed_before_record")
	r := newReconcileRig(t, nil, nil)
	r.registerOK(t, s, topic)
	r.adminDelete(t, s.id)
	if empty, revision := storedReconcileKnown(t, r.c.url, s.id); revision == 0 || len(empty.Topics) != 0 {
		t.Fatalf("setup: the record at revision %d names %v, want no topic", revision, empty.Topics)
	}
	s.body = s.body.with("title", "the held registration's different title")
	reached, release := r.holdRecordWrite(t, s.id, nil)
	releaseRecord := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseRecord)
	answer := r.register(t, s, topic)
	testwait.Receive(t, "the registration before its record write", reached)
	requireStatus(t, r.c.a.send(http.MethodPost, "/v1/interests/unsubscribe", fmt.Sprintf(`{"session_id":%q}`, s.id), nil), http.StatusOK, "the removal of everything")
	if row, _, err := r.c.a.harness.registry.RefreshAtLeader(testwait.Context(t), s.id); err != nil || len(row.Topics) != 0 {
		t.Fatalf("control: the row after the removal names %v (%v), want no topic", row.Topics, err)
	}
	r.reads.arm(s.id, func(context.Context) {}, errors.New("the held registration cannot read its row"), nil)
	releaseRecord()
	testwait.Receive(t, "the held registration's answer", answer)
	if record, _ := storedReconcileKnown(t, r.c.url, s.id); slices.Contains(record.Topics, topic) {
		t.Errorf("the record names %v after the removal, want no %s, which the row lost", record.Topics, topic)
	}
}

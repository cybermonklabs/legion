package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type outageOrderRequest struct{}

type outageOrderReadKV struct {
	natsgo.KeyValue
	leader   bus.KeyValue
	key      string
	locks    *sessionLocks
	fails    bool
	reads    *atomic.Int32
	unlocked *atomic.Bool
}

func (kv outageOrderReadKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key != kv.key || ctx.Value(outageOrderRequest{}) == nil || kv.reads.Add(1) != 1 {
		return kv.leader.NewestFromLeader(ctx, key)
	}
	ended, end := context.WithCancel(context.Background())
	end()
	if unlock, err := kv.locks.lockWithin(ended, key); err == nil {
		unlock()
		kv.unlocked.Store(true)
	}
	if kv.fails {
		return nil, natsgo.ErrTimeout
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func TestTesterANumberedRegistrationRenewsNothingInAnOutageWhileItsStoredOrderIsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fails bool
	}{
		{name: "the order check's leader read of the session's row fails", fails: true},
		{name: "control: the order check's leader read answers"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, blind := newOutageHolder(t, true)
			sessions, registry := holder.deps.sessions, holder.deps.registry
			requireStatus(t, numberedHolderRegistration(t, holder, 5, false), http.StatusOK, "UNKNOWN: the registration at order 5 before the outage")
			stored, revision, err := registry.FromLeader(testwait.Context(t), privIntruder)
			if err != nil || stored.InterestOrder != 5 {
				t.Fatalf("UNKNOWN: before the outage the leader holds the session's row at order %d (%v), want 5", stored.InterestOrder, err)
			}
			entry, err := sessions.ReadCredential(testwait.Context(t), privIntruder)
			if err != nil || entry.StoredAt.IsZero() {
				t.Fatalf("UNKNOWN: before the outage the session's entry reads stored at %v (%v), want a stored entry", entry.StoredAt, err)
			}
			roles := []string{holder.own, holder.unnamed}
			claims := make(map[string]store.RoleClaim, len(roles))
			for _, role := range roles {
				claims[role] = epochLeaderClaim(t, registry, role)
				if claims[role].HolderSessionID != privIntruder {
					t.Fatalf("UNKNOWN: before the outage %s's claim is %+v, want the session's", role, claims[role])
				}
			}
			blind()
			reads, unlocked := &atomic.Int32{}, &atomic.Bool{}
			var base bus.KeyValue
			swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
				base = current
				return bus.NewKeyValue(outageOrderReadKV{KeyValue: current.Legacy(), leader: current, key: privIntruder,
					locks: &holder.deps.consumers.registrationLocks, fails: row.fails, reads: reads, unlocked: unlocked}, current.WatchHandle(), current.Streams())
			})
			t.Cleanup(func() { swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base }) })

			answer := numberedHolderRegistration(t, holder, 6, true)

			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if reads.Load() == 0 {
				t.Fatalf("UNKNOWN: the registration at order 6 (answered %s) made no leader read of the session's row, so no order check was reached", outcome)
			}
			if !unlocked.Load() {
				t.Fatalf("UNKNOWN: the registration at order 6 (answered %s) made its first leader read of the session's row under the session's registration lock, so that read was the full path's decision read, not the outage's order check", outcome)
			}
			if _, after, err := registry.FromLeader(testwait.Context(t), privIntruder); err != nil || after != revision {
				t.Fatalf("UNKNOWN: after the registration at order 6 (answered %s) the leader holds the session's row at revision %d (%v), want %d: the registration wrote the row, so it did not stop at the outage", outcome, after, err, revision)
			}
			if row.fails {
				if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") == "" {
					t.Errorf("the registration at order 6 whose order check's leader read failed answered %s with Retry-After %q, want a retryable 503", outcome, answer.Header().Get("Retry-After"))
				}
			} else {
				requirePrivateListOutage(t, answer, "control: the registration at order 6 in the outage")
			}
			after, err := sessions.ReadCredential(testwait.Context(t), privIntruder)
			if err != nil {
				t.Fatalf("UNKNOWN: read the session's entry after the registration at order 6: %v", err)
			}
			switch renewed := !after.StoredAt.Equal(entry.StoredAt); {
			case renewed && row.fails:
				t.Errorf("the registration at order 6 whose order check's leader read failed renewed the session's entry (stored at %v, before %v) and answered %s; want nothing renewed until a leader read shows no higher stored order", after.StoredAt, entry.StoredAt, outcome)
			case !renewed && !row.fails:
				t.Errorf("control: the registration at order 6 in the outage left the session's entry stored at %v and answered %s, want it renewed as an outage renews it", after.StoredAt, outcome)
			}
			for _, role := range roles {
				claim := epochLeaderClaim(t, registry, role)
				switch renewed := claim.Revision != claims[role].Revision; {
				case renewed && row.fails:
					t.Errorf("the registration at order 6 whose order check's leader read failed renewed %s's claim (revision %d renewed at %d, before revision %d renewed at %d); want nothing renewed until a leader read shows no higher stored order",
						role, claim.Revision, claim.RenewedAt, claims[role].Revision, claims[role].RenewedAt)
				case !renewed && !row.fails:
					t.Errorf("control: the registration at order 6 in the outage left %s's claim at revision %d, want it renewed as an outage renews it", role, claim.Revision)
				}
			}
		})
	}
}

func numberedHolderRegistration(t *testing.T, holder outageHolder, order uint64, outage bool) *httptest.ResponseRecorder {
	t.Helper()
	topics := []string{releaseKeptTopic}
	if outage {
		topics = append(topics, "notifications.dispatch.issue.PUB.PUB-1")
	}
	var body listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(consumerRegistration(privIntruder, "epoch-1", topics...)), &body); err != nil {
		t.Fatal(err)
	}
	body.ClientInstanceID, body.InterestOrder = holdingProcess, order
	request := brokerTokenRequest(t, holder.caller, http.MethodPost, "/v1/interests/subscribe", holder.namedToken(privIntruder, "INFRA"), string(mustJSON(t, body)))
	recorder := httptest.NewRecorder()
	holder.handler.ServeHTTP(recorder, request.WithContext(context.WithValue(request.Context(), outageOrderRequest{}, true)))
	return recorder
}

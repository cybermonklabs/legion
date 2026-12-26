package catchup

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

type passedDeadline struct{ context.Context }

func (passedDeadline) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

func TestARenewalDueAfterTaSendsNothing(t *testing.T) {
	t.Parallel()
	sends := 0
	s := &Service{hooks: hooks{conditionalWrite: func(context.Context, writeKind, string, uint64) error {
		sends++
		return errors.New("the renewal reached its send")
	}}}
	held := &heldContext{subject: "$KV.envoy_context_records.ckey.hold", revision: 7}
	var ended error
	err := s.renewContextHold(passedDeadline{t.Context()}, nil, held, func(cause error) { ended = cause })
	if sends != 0 {
		t.Errorf("a renewal due after T_a reached its send %d times, want none", sends)
	}
	if err != context.DeadlineExceeded || ended != context.DeadlineExceeded {
		t.Errorf("a renewal due after T_a answered %v and ended its attempt with %v, want context.DeadlineExceeded for both", err, ended)
	}
}

type holdTimingRequests struct{}

func (holdTimingRequests) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	if !strings.Contains(subject, ".STREAM.INFO.") {
		return nil, errors.New("the empty subject's guard requested a message")
	}
	return &nats.Msg{Data: []byte(`{"cluster":{"leader":"leader"},"state":{"subjects":{}}}`)}, nil
}

func TestAHoldHistogramExcludesTheGuardAndKeepsTheFirstPutAcrossRenewalRetries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn := &bus.Client{}
		var puts, renewals, deletes int
		conn.AnswerStoresForTest(func(write bus.StoredWrite, _ func() (bus.StoredAck, error)) (bus.StoredAck, error) {
			puts++
			if !strings.HasSuffix(write.Subject, ".hold") || len(write.Header["Nats-TTL"]) != 1 || write.Header["Nats-TTL"][0] != "30s" {
				t.Errorf("hold put = %+v, want a hold with its 30s TTL", write)
			}
			if len(write.Header["KV-Operation"]) > 0 {
				deletes++
				if write.Header["KV-Operation"][0] != "DEL" || write.Header["Nats-Expected-Last-Subject-Sequence"][0] != "2" {
					t.Errorf("hold delete = %+v, want DEL at the last renewal's revision 2", write)
				}
			}
			return bus.StoredAck{Sequence: uint64(puts)}, nil
		})
		registry := metrics.New()
		s := &Service{
			holdReplica:        "aaaaaaaaaaaaaaaa",
			contextHolds:       registry.NewCounter(ContextHoldsSeries, "Held attempts."),
			contextHoldSeconds: registry.NewHistogram(ContextHoldSecondsSeries, "Hold standing time.", []float64{10, 150}),
			hooks: hooks{
				guardWriting: func(context.Context, writeKind, string) { time.Sleep(200 * time.Second) },
				guardReads: func(api bus.JetStreamAPI) bus.JetStreamAPI {
					api.Requests = holdTimingRequests{}
					return api
				},
				conditionalWrite: func(_ context.Context, kind writeKind, _ string, _ uint64) error {
					if kind == kindHoldRenewal {
						renewals++
						if renewals == 1 {
							return bus.ErrBucketFull
						}
					}
					return nil
				},
			},
		}
		p := &collectionPass{c: collector{s: s}}
		held, err := p.takeContextHold(t.Context(), conn, &collection{sid: "session", cid: strings.Repeat("a", 64)}, 0)
		if err != nil {
			t.Fatal(err)
		}
		firstPut := time.Now()
		if held.began != firstPut {
			t.Errorf("hold began %s before its first put, want the 200s creation guard excluded", firstPut.Sub(held.began))
		}
		if err := s.renewContextHold(t.Context(), conn, held, func(error) {}); err != nil {
			t.Fatal(err)
		}
		if held.began != firstPut || held.revision != 2 || renewals != 2 {
			t.Errorf("renewed hold = %+v after %d tries, want revision 2 and original first-put time %s", held, renewals, firstPut)
		}
		time.Sleep(6 * time.Second)
		parent, cancel := context.WithCancel(t.Context())
		cancel()
		if err := p.runHeldCollection(parent, conn, &collection{}, held); !errors.Is(err, context.Canceled) {
			t.Errorf("cancelled held attempt = %v, want context.Canceled", err)
		}
		if deletes != 1 || puts != 3 {
			t.Errorf("hold made %d puts and %d deletes, want first put, renewal and one delete", puts, deletes)
		}
		samples := string(registry.Text(ContextHoldSecondsSeries, ContextHoldsSeries))
		for _, want := range []string{
			ContextHoldSecondsSeries + "_sum 7\n",
			ContextHoldSecondsSeries + "_count 1\n",
			ContextHoldSecondsSeries + "_bucket{le=\"150\"} 1\n",
			ContextHoldsSeries + "{outcome=\"cancelled\"} 1\n",
		} {
			if !strings.Contains(samples, want) {
				t.Errorf("hold metrics lack %q:\n%s", want, samples)
			}
		}
	})
}

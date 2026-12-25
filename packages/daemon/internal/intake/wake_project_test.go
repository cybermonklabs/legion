package intake

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type wakeDelivery struct {
	jetstream.Msg
	data []byte

	mu     sync.Mutex
	acks   int
	delays []time.Duration
	others []string
}

func (d *wakeDelivery) Subject() string { return legionWakeSubject }
func (d *wakeDelivery) Data() []byte    { return d.data }
func (d *wakeDelivery) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{Consumer: "legion-go-INFRA-wake", NumDelivered: 1,
		Sequence: jetstream.SequencePair{Stream: 1, Consumer: 1}, Timestamp: time.Now()}, nil
}

func (d *wakeDelivery) Headers() nats.Header { return nil }

func (d *wakeDelivery) InProgress() error { return nil }

func (d *wakeDelivery) Ack() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.acks++
	return nil
}

func (d *wakeDelivery) NakWithDelay(delay time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.delays = append(d.delays, delay)
	return nil
}

func (d *wakeDelivery) Nak() error                      { return d.other("nak") }
func (d *wakeDelivery) Term() error                     { return d.other("term") }
func (d *wakeDelivery) TermWithReason(string) error     { return d.other("term") }
func (d *wakeDelivery) DoubleAck(context.Context) error { return d.other("double ack") }

func (d *wakeDelivery) other(answer string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.others = append(d.others, answer)
	return nil
}

func (d *wakeDelivery) answers() (int, []time.Duration, []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.acks, d.delays, d.others
}

func wakeSpec(logs *lockedBuffer) ConsumerSpec {
	return ConsumerSpec{Project: "INFRA", AckWait: time.Second, NakDelay: time.Second, HandlerLimit: time.Minute,
		Logger: slog.New(slog.NewTextHandler(logs, nil)), ReadDispatchEvent: dispatchtest.NoStoredEventsReader(nil, "the wake durable's spec"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(nil, "the wake durable's spec")}
}

func consumeWake(t *testing.T, delivery *wakeDelivery, spec ConsumerSpec, pool store.TxPool, handlers ...Handler) bool {
	t.Helper()
	spec, err := normalizedSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	metadata, _ := delivery.Metadata()
	run := consumerRun{spec: spec, pool: testpg.ForProject(pool), names: &issueNames{}, remade: &remadeFailures{}, refused: NewRecentKeys[string](DroppedSettlementsKept)}
	return consumeMessage(context.Background(), delivery, metadata, run, handlers)
}

func TestAWakeReportForAnotherProjectIsNoFact(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	millis := strconv.FormatInt(at.UnixMilli(), 10)
	roleReport := func(token string) string { return `{"kind":"role_message","role":"` + token + `","at":` + millis + `}` }
	decode := func(t *testing.T, id, payload string) Fact {
		t.Helper()
		decoded, err := decodeMessage(legionWakeSubject, "INFRA", nil, nil, envelopeJSON(t, id, "envoy", payload), nil)
		if err != nil {
			t.Fatalf("decode the wake report %s: %v", payload, err)
		}
		return decoded.Fact
	}
	consumed := func(t *testing.T, id, payload string) (called int, processed bool) {
		t.Helper()
		pool := migratedPool(t)
		handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
			called++
			return Result{}, nil
		})
		delivery := &wakeDelivery{data: envelopeJSON(t, id, "envoy", payload)}
		if !consumeWake(t, delivery, wakeSpec(&lockedBuffer{}), pool, handler) {
			t.Fatal("consumeMessage = false, want the report handled")
		}
		acks, delays, others := delivery.answers()
		if acks != 1 || len(delays) != 0 || len(others) != 0 {
			t.Fatalf("answers = %d acknowledgements, naks after %v, others %v; want one acknowledgement and nothing else", acks, delays, others)
		}
		if err := pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where event_id = $1)`,
			id).Scan(&processed); err != nil {
			t.Fatalf("read processed_events: %v", err)
		}
		return called, processed
	}

	t.Run("(a) a role of the project bet is no fact and is acknowledged with no row", func(t *testing.T) {
		payload := roleReport("legion-bet-bet-12-implementer")
		if fact := decode(t, "wake-bet", payload); fact != nil {
			t.Fatalf("decoded fact = %#v, want none for a role of another project", fact)
		}
		called, processed := consumed(t, "wake-bet", payload)
		if called != 0 {
			t.Fatalf("the handler ran %d times, want never for another project's role report", called)
		}
		if processed {
			t.Fatal("processed_events holds the report of another project's role, want no row")
		}
	})

	t.Run("control: a role of the project infra runs the handler once and leaves its row", func(t *testing.T) {
		called, processed := consumed(t, "wake-infra-consumed", roleReport("legion-infra-infra-12-implementer"))
		if called != 1 {
			t.Fatalf("the handler ran %d times, want once for a role report of the daemon's own project", called)
		}
		if !processed {
			t.Fatal("processed_events holds no row for the report of the project's own role, want its row")
		}
	})

	t.Run("(c) a role of the project infrax is no fact", func(t *testing.T) {
		if fact := decode(t, "wake-infrax", roleReport("legion-infrax-infrax-12-implementer")); fact != nil {
			t.Fatalf("decoded fact = %#v, want none: infrax is another project whose token begins with infra", fact)
		}
	})

	t.Run("(e) a role of the project infra named under INFRA is a wake of its token", func(t *testing.T) {
		const token = "legion-infra-infra-12-implementer"
		want := ListenerWake{Kind: ListenerWakeRole, Role: token, At: at, Report: "wake-infra-new-form"}
		if fact := decode(t, "wake-infra-new-form", roleReport("INFRA."+token)); !reflect.DeepEqual(fact, want) {
			t.Fatalf("decoded fact = %#v, want %#v", fact, want)
		}
	})

	t.Run("(f) in the new form, a role of another project or under another project is no fact", func(t *testing.T) {
		for _, role := range []string{
			"BET.legion-bet-bet-12-implementer",
			"INFRA.legion-bet-bet-12-implementer",
			"BET.legion-infra-infra-12-implementer",
		} {
			if fact := decode(t, "wake-"+role, roleReport(role)); fact != nil {
				t.Errorf("decoded fact for %s = %#v, want none", role, fact)
			}
		}
	})

	t.Run("(g) a followed report is a wake for every project", func(t *testing.T) {
		const topic = "notifications.team.x"
		payload := `{"kind":"followed_topic","session":"session-1","topic":"` + topic + `","at":` + millis + `}`
		want := ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", Topic: topic, At: at, Report: "wake-followed"}
		for _, project := range []string{"INFRA", "BET"} {
			decoded, err := decodeMessage(legionWakeSubject, project, nil, nil, envelopeJSON(t, want.Report, "envoy", payload), nil)
			if err != nil {
				t.Fatalf("decode the followed report for %s: %v", project, err)
			}
			if !reflect.DeepEqual(decoded.Fact, want) {
				t.Errorf("decoded followed report for %s = %#v, want %#v", project, decoded.Fact, want)
			}
		}
	})
}

func TestAWakeNoClaimHoldsIsAcknowledgedWithoutItsHandlers(t *testing.T) {
	t.Parallel()
	payload := `{"kind":"agent_message","session":"session-1","at":` + strconv.FormatInt(time.Now().UnixMilli(), 10) + `}`
	for _, c := range []struct {
		name    string
		applies bool
		err     error
		applied int
	}{
		{name: "no claim holds the session", applies: false, applied: 0},
		{name: "a claim holds the session", applies: true, applied: 1},
		{name: "the read of the claims failed", err: errors.New("the read failed"), applied: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			called := 0
			handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
				called++
				return Result{}, nil
			})
			var asked []ListenerWake
			spec := wakeSpec(&lockedBuffer{})
			spec.WakeApplies = func(_ context.Context, wake ListenerWake) (bool, error) {
				asked = append(asked, wake)
				return c.applies, c.err
			}
			delivery := &wakeDelivery{data: envelopeJSON(t, "wake-agent", "envoy", payload)}
			if !consumeWake(t, delivery, spec, migratedPool(t), handler) {
				t.Fatal("consumeMessage = false, want the report handled")
			}
			if acks, delays, others := delivery.answers(); acks != 1 || len(delays) != 0 || len(others) != 0 {
				t.Fatalf("answers = %d acknowledgements, naks after %v, others %v; want one acknowledgement and nothing else", acks, delays, others)
			}
			if len(asked) != 1 || asked[0].Kind != ListenerWakeAgent || asked[0].Session != "session-1" {
				t.Fatalf("the daemon was asked about %+v, want the agent wake of session-1 once", asked)
			}
			if called != c.applied {
				t.Fatalf("the handler ran %d times, want %d", called, c.applied)
			}
		})
	}
}

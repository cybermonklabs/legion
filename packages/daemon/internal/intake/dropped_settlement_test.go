package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestDecodeChecksNamesTheFieldOfARefusedSettlement(t *testing.T) {
	t.Parallel()
	runs := []record.AttemptRun{{Name: "build", ID: 1}, {Name: "unit", ID: 2}}
	set := func(key string, value any) func(map[string]any) {
		return func(payload map[string]any) { payload[key] = value }
	}
	drop := func(key string) func(map[string]any) {
		return func(payload map[string]any) { delete(payload, key) }
	}
	run := func(name string, id int64) map[string]any { return map[string]any{"name": name, "id": id} }
	for _, tc := range []struct {
		name    string
		change  func(map[string]any)
		refused string
	}{
		{"no number", drop("number"), "number is absent or not a pull request number"},
		{"a number that is no number", set("number", "forty-two"), "number is absent or not a pull request number"},
		{"the number of another pull request than the subject's", set("number", "43"), "number 43 is not the pull request its subject names"},
		{"no sha", drop("sha"), "sha is absent or not a string"},
		{"a sha that is no string", set("sha", 7), "sha is absent or not a string"},
		{"an empty sha", set("sha", ""), "sha is empty"},
		{"no check runs", drop("check_runs"), "check_runs is absent"},
		{"check runs that do not parse", set("check_runs", "build"), "check_runs does not parse as a list of check runs, each a name and an id"},
		{"a run whose id is no number", set("check_runs", []any{map[string]any{"name": "build", "id": "7"}}), "check_runs does not parse as a list of check runs, each a name and an id"},
		{"an empty list of check runs", set("check_runs", []any{}), "check_runs is an empty list"},
		{"a null list of check runs", set("check_runs", nil), "check_runs is an empty list"},
		{"a run with no name", set("check_runs", []any{run("", 1)}), "check_runs names a run with no name"},
		{"a run of id 0", set("check_runs", []any{run("build", 0)}), `check_runs names "build" with the id 0, not above 0`},
		{"a run of a negative id", set("check_runs", []any{run("build", -4)}), `check_runs names "build" with the id -4, not above 0`},
		{"a run named twice", set("check_runs", []any{run("build", 1), run("unit", 2), run("build", 3)}), `check_runs names "build" twice`},
		{"no generation", drop("generation"), "generation is absent or not a whole number"},
		{"a generation that is a string", set("generation", "3"), "generation is absent or not a whole number"},
		{"a generation that is no whole number", set("generation", 1.5), "generation is absent or not a whole number"},
		{"a negative generation", set("generation", -1), "generation is -1, below 0"},
		{"no snapshot", drop("snapshot"), "snapshot is absent or not a string"},
		{"a snapshot that is no string", set("snapshot", 3), "snapshot is absent or not a string"},
		{"an empty snapshot", set("snapshot", ""), "snapshot is empty"},
		{"no failed group", drop("failed"), "failed is absent"},
		{"a failed group that is no group", set("failed", "unit"), "failed is not a group of check names"},
		{"a failed group whose count is not its names", set("failed", map[string]any{"count": 2, "checks": []string{"unit"}}), "failed counts 2 checks and names 1"},
		{"a failed group naming a check with no name", set("failed", checkGroup([]string{""})), "failed names a check with no name"},
		{"no cancelled group", drop("cancelled"), "cancelled is absent"},
		{"a cancelled group whose count is not its names", set("cancelled", map[string]any{"count": 1, "checks": []string{}}), "cancelled counts 1 checks and names 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload(runs, nil, nil)
			tc.change(payload)
			decoded := decodeSettlement(t, payload)
			if decoded.Fact != nil || decoded.Refused == nil || decoded.Refused.reason != tc.refused {
				t.Fatalf("decoded %#v, refused %+v; want no fact, refused %q", decoded.Fact, decoded.Refused, tc.refused)
			}
			if want := readFromPayload(payload); !reflect.DeepEqual(decoded.Refused.settlement, want) {
				t.Fatalf("the refused settlement reads as %v, want %v: each of sha, generation and snapshot that reads as its type",
					decoded.Refused.settlement.attributes(), want.attributes())
			}
		})
	}
	t.Run("refusals are acknowledged rather than terminated", func(t *testing.T) {
		badCount := settlementPayload(runs, []string{"unit"}, nil)
		badCount["failed"] = map[string]any{"count": 2, "checks": []string{"unit"}}
		requireDroppedAck(t, statusesSubject, settlementEnvelope(t, "checks-refused", badCount), 3)
		badGeneration := settlementPayload(runs, nil, nil)
		badGeneration["generation"] = "4"
		requireDroppedAck(t, statusesSubject, settlementEnvelope(t, "checks-refused-again", badGeneration), 1)
	})
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"a repository the daemon does not hear", set("repo", "example-org/example-repo")},
		{"a payload of another kind", set("kind", "comment")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := settlementPayload(runs, nil, nil)
			payload["number"] = "forty-two"
			tc.change(payload)
			if decoded := decodeSettlement(t, payload); decoded.Fact != nil || decoded.Refused != nil {
				t.Fatalf("decoded %#v, refused %+v; want no fact and nothing refused: it is no checks settlement of this daemon", decoded.Fact, decoded.Refused)
			}
		})
	}
	t.Run("a settlement that decodes", func(t *testing.T) {
		decoded := decodeSettlement(t, settlementPayload(runs, nil, nil))
		if decoded.Refused != nil {
			t.Fatalf("refused %+v, want nothing refused", decoded.Refused)
		}
		settledChecks(t, decoded)
	})
}

func readFromPayload(payload map[string]any) settlementRead {
	var read settlementRead
	if sha, ok := payload["sha"].(string); ok {
		read.SHA = &sha
	}
	if generation, ok := payload["generation"].(int); ok {
		whole := int64(generation)
		read.Generation = &whole
	}
	if snapshot, ok := payload["snapshot"].(string); ok {
		read.Snapshot = &snapshot
	}
	return read
}

type deliveredMessage struct {
	unexpectedMessage
	subject string
	data    []byte
	acks    *atomic.Int64
}

var _ jetstream.Msg = deliveredMessage{}

func settlementDelivery(t *testing.T, id string, payload map[string]any, acks *atomic.Int64) deliveredMessage {
	t.Helper()
	return deliveredMessage{unexpectedMessage: unexpectedMessage{t: t}, subject: statusesSubject, data: settlementEnvelope(t, id, payload), acks: acks}
}

func (m deliveredMessage) Subject() string { return m.subject }
func (m deliveredMessage) Data() []byte    { return m.data }
func (m deliveredMessage) Ack() error      { m.acks.Add(1); return nil }
func (deliveredMessage) InProgress() error { return nil }
func (deliveredMessage) Headers() nats.Header {
	return nats.Header{"Nats-Msg-Id": {"delivered"}}
}

func (deliveredMessage) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{Sequence: jetstream.SequencePair{Stream: 7, Consumer: 7}, NumDelivered: 1}, nil
}

func settlementEnvelope(t *testing.T, id string, payload map[string]any) []byte {
	t.Helper()
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return envelopeJSON(t, id, "github", string(text))
}

func dropConsumer(t *testing.T, logs *lockedBuffer) (context.Context, ConsumerSpec, *issueNames, *RecentKeys[string]) {
	t.Helper()
	spec := consumerSpec(logs)
	spec.AckWait = testwait.Remaining(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(spec.AckWait))
	t.Cleanup(cancel)
	spec, err := normalizedSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, spec, &issueNames{}, NewRecentKeys[string](DroppedSettlementsKept)
}

func consumeDropped(ctx context.Context, message jetstream.Msg, spec ConsumerSpec, pool store.TxPool, names *issueNames, refused *RecentKeys[string]) bool {
	metadata, _ := message.Metadata()
	run := consumerRun{spec: spec, repositories: capturedRepositories, pool: testpg.ForProject(pool), names: names, remade: &remadeFailures{}, refused: refused}
	return consumeMessage(ctx, message, metadata, run, nil)
}

func requireDroppedAck(t *testing.T, subject string, body []byte, deliveries int) {
	t.Helper()
	logs := &lockedBuffer{}
	ctx, spec, names, refused := dropConsumer(t, logs)
	var acks atomic.Int64
	message := deliveredMessage{unexpectedMessage: unexpectedMessage{t: t}, subject: subject, data: body, acks: &acks}
	for delivery := 1; delivery <= deliveries; delivery++ {
		if !consumeDropped(ctx, message, spec, nil, names, refused) || acks.Load() != int64(delivery) {
			t.Fatalf("delivery %d: got %d acknowledgements, want one per delivery:\n%s", delivery, acks.Load(), logs)
		}
	}
}

func TestAConsumedSettlementOfAnUnrecordedPullRequestIsKeptOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	ctx, spec, names, dropped := dropConsumer(t, logs)
	settlement := func(generation int) map[string]any {
		payload := settlementPayload([]record.AttemptRun{{Name: "build", ID: 1}}, nil, nil)
		payload["generation"], payload["snapshot"] = generation, fmt.Sprintf("snapshot-%d", generation)
		return payload
	}
	var acks atomic.Int64
	message := settlementDelivery(t, "checks-unrecorded", settlement(3), &acks)
	for delivery := 1; delivery <= 3; delivery++ {
		if !consumeDropped(ctx, message, spec, pool, names, dropped) {
			t.Fatalf("delivery %d was not handled, want it acknowledged; the consumer's log:\n%s", delivery, logs)
		}
		if got := acks.Load(); got != int64(delivery) {
			t.Fatalf("after delivery %d the message was acknowledged %d times, want once for each delivery", delivery, got)
		}
	}
	if kept := keptSettlements(t, pool); kept != 1 {
		t.Fatalf("%d kept settlements after the settlement was delivered three times, want 1:\n%s", kept, logs)
	}
	var subject, headers, payload []byte
	if err := pool.QueryRow(context.Background(), `select subject, headers, payload from kept_pull_request_facts where event_id = 'checks-unrecorded'`).
		Scan(&subject, &headers, &payload); err != nil {
		t.Fatalf("read the kept settlement's message: %v", err)
	}
	if string(subject) != statusesSubject || string(payload) != string(message.data) || !strings.Contains(string(headers), "Nats-Msg-Id: delivered") {
		t.Fatalf("the kept settlement holds the message %q, headers %q, payload %d bytes, want %q, its Nats-Msg-Id and the %d bytes delivered",
			subject, headers, len(payload), statusesSubject, len(message.data))
	}
	next := settlementDelivery(t, "checks-unrecorded-next", settlement(4), &acks)
	if !consumeDropped(ctx, next, spec, pool, names, dropped) {
		t.Fatalf("the next settlement was not handled, want it acknowledged; the consumer's log:\n%s", logs)
	}
	if kept := keptSettlements(t, pool); kept != 2 {
		t.Fatalf("%d kept settlements after the head's next settlement, want 2:\n%s", kept, logs)
	}
	if processed := processedEvents(t, pool); processed != 2 {
		t.Fatalf("%d processed events, want one for each settlement kept", processed)
	}
	if got := strings.Count(logs.String(), "a checks settlement was dropped"); got != 0 {
		t.Fatalf("%d drop lines for kept settlements, want none:\n%s", got, logs)
	}
}

func keptSettlements(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from kept_pull_request_facts where kind = 'checks'`).Scan(&count); err != nil {
		t.Fatalf("count the kept settlements: %v", err)
	}
	return count
}

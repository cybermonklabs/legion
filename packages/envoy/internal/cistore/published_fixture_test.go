package cistore

//ci:reads packages/contracts/fixtures/checks-settlement/published.json readPublishedFixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// publishedFixture is packages/contracts/fixtures/checks-settlement/published.json, which the
// Legion daemon's fake GitHub test reads too (packages/daemon/internal/githubtest): that fake
// copies the listener's settlement, its record of the settled head, the subject segment and
// Dispatch's delivery durable by hand, since the daemon module cannot import this module's
// internal packages. Here the listener's own code makes each value, and there the copies make the
// same, so a change of either that the other does not take fails one of the two tests.
type publishedFixture struct {
	Settlements []struct {
		Owner      string `json:"owner"`
		Repo       string `json:"repo"`
		Number     int    `json:"number"`
		SHA        string `json:"sha"`
		Generation uint64 `json:"generation"`
		Superseded bool   `json:"superseded"`
		CheckRuns  []struct {
			Name        string `json:"name"`
			ID          uint64 `json:"id"`
			Status      string `json:"status"`
			Conclusion  string `json:"conclusion"`
			CompletedAt string `json:"completed_at"`
			URL         string `json:"url"`
		} `json:"check_runs"`
		Statuses []struct {
			Context   string `json:"context"`
			State     string `json:"state"`
			CreatedAt string `json:"created_at"`
		} `json:"statuses"`
		Topic     string          `json:"topic"`
		DedupeKey string          `json:"dedupe_key"`
		Payload   json.RawMessage `json:"payload"`
		// Record is the listener's record of the head in its CI bucket: the listener's clock at
		// each write, in Unix milliseconds, and the record's key and value.
		Record struct {
			WrittenAt int64           `json:"written_at"`
			Key       string          `json:"key"`
			Value     json.RawMessage `json:"value"`
		} `json:"record"`
	} `json:"settlements"`
	SubjectSegments []struct {
		Value   string `json:"value"`
		Segment string `json:"segment"`
	} `json:"subject_segments"`
	DispatchDeliveryDurable string `json:"dispatch_delivery_durable"`
}

// readPublishedFixture reads the shared fixture, and fails the test where it holds no settlement,
// no subject segment or no durable, since a check of nothing would pass.
func readPublishedFixture(t *testing.T) publishedFixture {
	t.Helper()
	path := filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "published.json")
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var fixture publishedFixture
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	if len(fixture.Settlements) == 0 || len(fixture.SubjectSegments) == 0 || fixture.DispatchDeliveryDurable == "" {
		t.Fatalf("UNKNOWN: %s holds %d settlements, %d subject segments and the durable %q, so nothing was checked against it",
			path, len(fixture.Settlements), len(fixture.SubjectSegments), fixture.DispatchDeliveryDurable)
	}
	return fixture
}

// The listener publishes each settlement of the shared fixture, from a record of its check runs
// and commit statuses, on the fixture's subject, with its dedupe key and its payload
// (settlementEnvelope), and keeps that record under the fixture's key with the fixture's value,
// byte for byte, as its bucket holds it once the store has written each commit status into it
// (Key, recordStatus); the contracts write each name as the subject segment the fixture names;
// and Dispatch's delivery intake reads the durable the fixture names.
func TestTheListenerPublishesTheSharedFixturesSettlements(t *testing.T) {
	t.Parallel()
	fixture := readPublishedFixture(t)
	for _, want := range fixture.Settlements {
		t.Run(fmt.Sprintf("the settlement of %s/%s#%d at %.7s, generation %d", want.Owner, want.Repo, want.Number, want.SHA, want.Generation), func(t *testing.T) {
			t.Parallel()
			if want.Record.Key == "" || len(want.Record.Value) == 0 || want.Record.WrittenAt == 0 {
				t.Fatalf("UNKNOWN: the fixture holds no record of the head beside its settlement (key %q, written at %d), so the record was checked against nothing",
					want.Record.Key, want.Record.WrittenAt)
			}
			if uint64(len(want.Statuses)) > want.Generation {
				t.Fatalf("UNKNOWN: the fixture's record is at generation %d, below its %d commit statuses, each of whose writes advances the generation, so no record before them leads to it",
					want.Generation, len(want.Statuses))
			}
			// The record as the listener's writes leave it at the settlement, on a store on the
			// package's NATS whose clock reads the fixture's written_at. Each run is recorded as
			// the webhook route records it (Store.Record's mutation) into the record before the
			// statuses, having settled once before where the fixture says so, and that record is
			// written to the store's bucket as the store encodes it (encodeRecord). The store then
			// writes each commit status into it as a read writes one (recordStatus), mapped from
			// GitHub's status as the reconcile maps one (contracts.GithubStatusObservation). Each
			// status is a context of its own, so its write moves the snapshot, and a write that
			// moves it advances the generation once (sealRecord): the record before them is one
			// generation back for each, and after them at the settlement's. The settlement is
			// built from the record the bucket then holds, as the summary loop builds one from its
			// own read of the record (ClaimStillHeld), and the record's value is the bytes the
			// bucket holds. The fixture stamps every write at one time, as the daemon's copy writes a
			// record, so it does not pin recordStatus's last_event_at, rearm or SettledHash clearing:
			// the record before the statuses already holds those values (statuses_test.go holds them).
			conn, cleanup := connectNATS(t)
			defer cleanup()
			listener := openStore(t, conn, WithClock(clocktest.New(time.UnixMilli(want.Record.WrittenAt))))
			state := State{Owner: want.Owner, Repo: want.Repo, Number: strconv.Itoa(want.Number), SHA: want.SHA,
				Generation: want.Generation - uint64(len(want.Statuses))}
			if want.Superseded {
				state.EmittedCount = 1
			}
			for _, run := range want.CheckRuns {
				observation := contracts.CIObservation{Owner: state.Owner, Repo: state.Repo, Number: state.Number, SHA: state.SHA,
					CheckName: contracts.CheckNameKey(run.Name), CheckRunID: run.ID, URL: run.URL, Status: run.Status,
					Conclusion: run.Conclusion, ObservedAt: run.CompletedAt}
				if !listener.marked(byWebhook, func(st *State) bool { return listener.applyCheckRun(st, observation) })(&state) {
					t.Fatalf("the listener's record took nothing of the fixture's run %s (%d)", run.Name, run.ID)
				}
			}
			key := Key(state.Owner, state.Repo, state.Number, state.SHA)
			runs, err := encodeRecord(&state)
			if err != nil {
				t.Fatalf("encode the record of the runs: %v", err)
			}
			if _, err := listener.kv().WatchHandle().Create(testnats.Context(t), key, runs); err != nil {
				t.Fatalf("write the record of the runs: %v", err)
			}
			for _, status := range want.Statuses {
				observation, ok := contracts.GithubStatusObservation(map[string]any{"context": status.Context, "state": status.State, "created_at": status.CreatedAt},
					state.Owner, state.Repo, state.Number, state.SHA)
				if !ok {
					t.Fatalf("the reconcile maps no observation of the fixture's status %s (%s)", status.Context, status.State)
				}
				if changed, err := recordStatus(t, listener, observation); err != nil || !changed {
					t.Fatalf("the listener's record took nothing of the fixture's status %s (%s): changed %v, %v", status.Context, status.State, changed, err)
				}
			}
			entry, err := listener.kv().WatchHandle().Get(testnats.Context(t), key)
			if err != nil {
				t.Fatalf("read the record: %v", err)
			}
			value := entry.Value()
			var stored State
			if err := json.Unmarshal(value, &stored); err != nil {
				t.Fatalf("decode the record %s: %v", value, err)
			}
			envelope, err := settlementEnvelope(stored, time.Now().UnixMilli())
			if err != nil {
				t.Fatalf("make the settlement's envelope: %v", err)
			}
			if envelope.Topic != want.Topic {
				t.Errorf("the subject is %q, want the fixture's %q", envelope.Topic, want.Topic)
			}
			if envelope.DedupeKey != want.DedupeKey {
				t.Errorf("the dedupe key is %q, want the fixture's %q", envelope.DedupeKey, want.DedupeKey)
			}
			if got, wanted := publishedCanonical(t, []byte(envelope.Payload)), publishedCanonical(t, want.Payload); got != wanted {
				t.Errorf("the payload is\n%s\nwant the fixture's\n%s", got, wanted)
			}
			if key != want.Record.Key {
				t.Errorf("the record's key is %q, want the fixture's %q", key, want.Record.Key)
			}
			var wanted bytes.Buffer
			if err := json.Compact(&wanted, want.Record.Value); err != nil {
				t.Fatalf("compact the fixture's record %s: %v", want.Record.Value, err)
			}
			if !bytes.Equal(value, wanted.Bytes()) {
				t.Errorf("the record's value is\n%s\nwant the fixture's, byte for byte\n%s", value, wanted.Bytes())
			}
		})
	}
	t.Run("the subject segments", func(t *testing.T) {
		t.Parallel()
		for _, want := range fixture.SubjectSegments {
			if got := contracts.SanitizeSubjectSegment(want.Value); got != want.Segment {
				t.Errorf("SanitizeSubjectSegment(%q) = %q, want the fixture's %q", want.Value, got, want.Segment)
			}
		}
	})
	t.Run("the delivery durable", func(t *testing.T) {
		t.Parallel()
		if bus.DispatchDeliveryDurable != fixture.DispatchDeliveryDurable {
			t.Errorf("DispatchDeliveryDurable = %q, want the fixture's %q", bus.DispatchDeliveryDurable, fixture.DispatchDeliveryDurable)
		}
	})
}

// publishedCanonical is the JSON document raw, indented with its members in name order, so two
// documents that hold the same values compare equal whatever order each wrote its members in.
func publishedCanonical(t *testing.T, raw []byte) string {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	canonical, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", raw, err)
	}
	return string(canonical)
}

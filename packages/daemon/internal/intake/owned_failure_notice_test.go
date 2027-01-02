package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type ownedNotice struct {
	issue string
	kind  record.NoticeKind
	role  claim.Role
	text  string
}

func ownedNotices(t *testing.T, pool *pgxpool.Pool) []ownedNotice {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select issue, payload::text from outbox where kind = $1 order by id`, string(record.OutboxKindNotice))
	if err != nil {
		t.Fatalf("read the queued notices: %v", err)
	}
	type row struct {
		Issue   string
		Payload string
	}
	read, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		t.Fatalf("read the queued notices: %v", err)
	}
	notices := make([]ownedNotice, len(read))
	for i, r := range read {
		var notice record.Notice
		if err := json.Unmarshal([]byte(r.Payload), &notice); err != nil {
			t.Fatalf("read notice %q: %v", r.Payload, err)
		}
		notices[i] = ownedNotice{issue: r.Issue, kind: notice.Kind, role: notice.Role, text: notice.Reason}
	}
	return notices
}

type ownedWakes struct {
	mu    sync.Mutex
	woken []string
}

func (w *ownedWakes) wake(issue string, kind record.OutboxKind) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.woken = append(w.woken, issue+" "+string(kind))
}

func (w *ownedWakes) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.woken)
}

// TestAnOwnedEventThatKeepsFailingTellsItsArchitectOnceAndIsRetriedOn checks that an event of a
// Legion issue that intake retries without end reaches the issue's architect once it has failed past
// the give-up bound: 21 deliveries and an hour. The event is returned for retry at each delivery, a
// restart tells nothing again, and an event of an issue that no Legion tree records tells nobody. An
// outside issue that the daemon tracks gets no notice either: only its own project's daemon writes
// its notices. While no architect can take the notice, a failed delivery tells nothing, and the first
// one after an architect can take it tells it once.
func TestAnOwnedEventThatKeepsFailingTellsItsArchitectOnceAndIsRetriedOn(t *testing.T) {
	t.Parallel()
	example := dependencyWakeExample(t)
	var envelope envoyEnvelope
	if err := json.Unmarshal(example, &envelope); err != nil {
		t.Fatal(err)
	}
	type source struct {
		name    string
		issue   string
		subject string
		data    []byte
		deliver func(run consumerRun, delivery *fakeDelivery)
	}
	dispatchEvent := func(issue string) source {
		data := bytes.ReplaceAll(example, []byte("TT-1"), []byte(issue))
		return source{name: "a Dispatch event of " + issue, issue: issue, subject: strings.ReplaceAll(envelope.Topic, "TT-1", issue), data: data,
			deliver: func(run consumerRun, delivery *fakeDelivery) {
				consumers := Consumers{spec: run.spec}
				if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, run) {
					t.Fatal("the issue receiver passed over the event")
				}
			}}
	}
	retainedWake := source{name: "a retained wake of TT-1", issue: "TT-1", subject: legionWakeSubject,
		deliver: func(run consumerRun, delivery *fakeDelivery) {
			wake := ListenerWake{Kind: ListenerWakeRole, Role: "legion-tt-tt-1-implementer", Kept: true, At: delivery.metadata.Timestamp}
			run.acknowledgeTaskSource(t.Context(), delivery, &delivery.metadata, decodedMessage{Fact: wake}, run.position(&delivery.metadata, false))
		}}
	outside := dispatchEvent("TT-1")
	outside.name, outside.issue = "a Dispatch event of the tracked outside issue OT-1", "OT-1"
	outside.subject, outside.data = strings.ReplaceAll(envelope.Topic, "TT", "OT"), bytes.ReplaceAll(example, []byte("TT"), []byte("OT"))
	vacant := dispatchEvent("TT-1")
	vacant.name = "a Dispatch event of TT-1 while no architect can take its notice"
	for _, row := range []struct {
		source source
		owned  bool
		vacant bool
	}{
		{source: dispatchEvent("TT-1"), owned: true},
		{source: retainedWake, owned: true},
		{source: dispatchEvent("TT-2")},
		{source: outside},
		{source: vacant, owned: true, vacant: true},
	} {
		t.Run(row.source.name, func(t *testing.T) {
			t.Parallel()
			raw := migratedPool(t)
			recordIssue(t, raw, "TT", "TT-1")
			recordIssue(t, raw, "OT", "OT-1")
			logs := &lockedBuffer{}
			spec := returnSpec(t, logs)
			spec.OutsideIssue = func(key string) bool { return key == "OT-1" }
			takes := !row.vacant
			spec.ArchitectTakesNotice = func(context.Context, string) (bool, error) { return takes, nil }
			stored := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
			clock := clocktest.New(stored)
			spec.Clock = clock
			wakes := &ownedWakes{}
			spec.WakeOutbox = wakes.wake
			consumer := dispatchConsumerName(spec.Project)
			if row.source.subject == legionWakeSubject {
				consumer = "legion-tt-wakes"
			}
			first := newDelivery(t, consumer, row.source.subject, row.source.data, 41, stored)
			newRun := func() consumerRun {
				return consumerRun{spec: spec, pool: testpg.ForProject(raw), names: &issueNames{}, remade: &remadeFailures{}, warned: &issueWarnings{}, progress: &consumerProgress{}}
			}
			run := newRun()
			deliver := func(n uint64) {
				t.Helper()
				delivery := first.deliveredAgain(n)
				row.source.deliver(run, delivery)
				acks, terms, naks := delivery.asked()
				if acks != 0 || terms != 0 || len(naks) != 1 {
					t.Fatalf("delivery %d of the failing event, %s after it was stored: %d acks, %d terms, returns %v; want it returned for retry",
						n, clock.Now().Sub(stored), acks, terms, naks)
				}
				clock.Advance(naks[0])
			}
			requireTold := func(when string, want int) {
				t.Helper()
				notices := ownedNotices(t, raw)
				if len(notices) != want {
					t.Fatalf("%s the outbox holds the notices %+v, want %d", when, notices, want)
				}
				for _, notice := range notices {
					if notice.issue != "TT-1" || notice.kind != record.MessageRefusedNotice || notice.role != claim.RoleArchitect ||
						!strings.Contains(notice.text, "keeps trying") || !strings.Contains(notice.text, errPodNotReady.Error()) {
						t.Fatalf("%s the notice is %+v, want a message-refused notice to TT-1's architect that says Legion keeps trying and gives the error", when, notice)
					}
				}
				if woken := wakes.all(); len(woken) != want || want == 1 && woken[0] != "TT-1 notice" {
					t.Fatalf("%s the outbox was woken for %q, want %d wake of TT-1's notices", when, woken, want)
				}
			}
			for n := uint64(1); n <= uint64(spec.GiveUpDeliveries); n++ {
				deliver(n)
			}
			requireTold("after 21 failed deliveries within "+clock.Now().Sub(stored).String()+",", 0)
			clock.Advance(stored.Add(spec.GiveUpAfter).Sub(clock.Now()))
			want := 0
			if row.owned {
				want = 1
			}
			deliver(uint64(spec.GiveUpDeliveries) + 1)
			if row.vacant {
				requireTold("after the 22nd failed delivery an hour after the event was stored, while no architect can take the notice,", 0)
				takes = true
			} else {
				requireTold("after the 22nd failed delivery an hour after the event was stored,", want)
			}
			deliver(uint64(spec.GiveUpDeliveries) + 2)
			requireTold("after the 23rd failed delivery,", want)
			run = newRun()
			deliver(uint64(spec.GiveUpDeliveries) + 3)
			requireTold("after a failed delivery once the daemon restarted,", want)
		})
	}
}

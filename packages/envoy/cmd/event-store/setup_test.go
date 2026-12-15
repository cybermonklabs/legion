//go:build unix

package main

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"
	"weak"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Setup after a capture filter change finds no valid mark and reads every mark of the key, page
// by page. With marks at about one a second and a 30-day TTL a key can hold millions, so setup
// must hold one page of marks at a time and fold what it needs from them. Each page's canary
// lists are watched through weak pointers: when the walk reaches a page, the lists of every page
// before it must be freed. The fold still finds the highest seen (5,000, on the second page) and
// the highest through whose canaries are present (10, on the third page): the gap is (10, 5000].
func TestSetupHoldsOnePageOfMarksAtATime(t *testing.T) {
	ctx := context.Background()
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, "many-marks")
	publishAll(t, js, "notifications.legion.p.state", "m-1")
	key := streamKey(streamName, "many-marks")
	replica := newFakeCluster(t).replica("first")
	stored := fakeBusRow{Stream: streamName, Seq: 1, Subject: "notifications.legion.p.state", PublishedAt: fakeTestTime, WrittenAt: fakeTestTime, Raw: "stored"}
	replica.seed(fakeBus, stored.row())
	const marks = 1200
	rows := make([]fakeRow, 0, marks)
	for through := uint64(1); through <= marks; through++ {
		m := fakeMark{Stream: key, Filters: "notifications.other.>", Through: through, ThroughKey: fmt.Sprintf("key-%d", through), Created: fakeTestTime, Seen: through, SeenKey: fmt.Sprintf("key-%d", through), Canaries: []string{fmt.Sprintf("absent-%d", through)}, PrevCanaries: []string{}, Writer: "old", At: fakeTestTime.Add(time.Duration(through) * time.Second)}
		switch through {
		case 600:
			m.Seen, m.SeenKey = 5000, "key-5000"
		case 10:
			m.Canaries = []string{contractKey(stored.Subject, stored.PublishedAt, stored.Raw)}
		}
		rows = append(rows, m.row())
	}
	replica.seed(fakeMarks, rows...)

	w := stepWriter(t, js, url, defaultTiming(), replica)
	var watched [][]weak.Pointer[string]
	held := 0
	w.hooks.beforeWalkPage = func(_ context.Context, page []throughMarks) {
		runtime.GC()
		runtime.GC()
		for _, earlier := range watched {
			for _, list := range earlier {
				if list.Value() != nil {
					held++
				}
			}
		}
		var lists []weak.Pointer[string]
		for _, at := range page {
			for _, m := range at.marks {
				lists = append(lists, weak.Make(&m.canaries[0]))
			}
		}
		watched = append(watched, lists)
	}
	if err := w.setup(ctx); err != nil {
		t.Fatal(err)
	}
	if len(watched) != 3 {
		t.Fatalf("setup's walk read %d pages of marks; want 3: the case judges nothing", len(watched))
	}
	if held != 0 {
		t.Errorf("when the walk reached each page, %d canary lists of earlier pages were still held; want none", held)
	}
	var gaps []fakeGap
	for _, g := range replica.gapsFinal() {
		g.FoundAt = time.Time{}
		gaps = append(gaps, g)
	}
	want := []fakeGap{{Stream: key, First: 11, Last: 5000, Reason: reasonRestored + endingCountUnknown}}
	if !slices.Equal(gaps, want) {
		t.Errorf("gaps = %v, want %v", gaps, want)
	}
}

// A gap row's ending is fixed only when the row is first inserted with quorum; until then a held
// "count exact" gap turns "count unknown" when an info read of the round or the setup that
// inserts it shows a subject outside the capture filters. On a stream whose subjects are the
// capture filters, a round holds the expiry gap [6, 8] "count exact" while gap inserts are
// refused; a subject outside the filters is then added, and the next setup inserts the held gap.
// Control: the same with no subject added, where the gap stays exact.
func TestSetupTurnsAHeldExactGapUnknownWhenItsInfoShowsAnotherSubject(t *testing.T) {
	for _, form := range []string{"subject added", "control"} {
		t.Run(form, func(t *testing.T) {
			ctx := context.Background()
			url := testnats.URL(t)
			nc := testnats.Connect(t, url)
			defer nc.Close()
			js, err := nc.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			config := &nats.StreamConfig{Name: bus.Stream, Subjects: slices.Clone(captureFilters), Storage: nats.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "exact"}}
			if _, err := js.AddStream(config); err != nil {
				t.Fatal(err)
			}
			publishAll(t, js, "notifications.legion.p.state", "m-1", "m-2", "m-3", "m-4", "m-5")
			replica := newFakeCluster(t).replica("first")
			w := stepWriter(t, js, url, defaultTiming(), replica)
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := w.round(ctx); err != nil {
				t.Fatal(err)
			}
			replica.refuseInserts(fakeGaps)
			publishAll(t, js, "notifications.legion.p.state", "m-6", "m-7", "m-8")
			if err := js.PurgeStream(bus.Stream); err != nil {
				t.Fatal(err)
			}
			if _, err := w.round(ctx); err != nil {
				t.Fatal(err)
			}
			key := streamKey(streamName, "exact")
			exact := gapRow{stream: key, first: 6, last: 8, reason: reasonExpired + endingCountExact}
			if v := w.view(); v.newest == nil || v.newest.through != 5 || !slices.Equal(v.gaps, []gapRow{exact}) {
				t.Fatalf("the writer's newest mark is %+v and it holds the gaps %+v; want a mark through 5 and %+v held: the case judges nothing", v.newest, v.gaps, exact)
			}
			if form == "subject added" {
				config.Subjects = append(config.Subjects, "notifications.agent.>")
				if _, err := js.UpdateStream(config); err != nil {
					t.Fatal(err)
				}
			}
			replica.takeInserts(fakeGaps)
			if err := w.setup(ctx); err != nil {
				t.Fatal(err)
			}
			want := exact.reason
			if form == "subject added" {
				want = reasonExpired + endingCountUnknown
			}
			var got []string
			for _, g := range replica.gapsFinal() {
				got = append(got, fmt.Sprintf("%s %d-%d %s", g.Stream, g.First, g.Last, g.Reason))
			}
			if wanted := []string{fmt.Sprintf("%s 6-8 %s", key, want)}; !slices.Equal(got, wanted) {
				t.Fatalf("after setup the replica holds the gaps %v; want %v", got, wanted)
			}
			if inserts := replica.cluster.inserts(fakeGaps); len(inserts) == 0 || inserts[len(inserts)-1].Quorum != 1 || inserts[len(inserts)-1].Code != 0 {
				t.Fatalf("the gap inserts were %+v; want the last one setup's, with quorum 1, stored", inserts)
			}
		})
	}
}

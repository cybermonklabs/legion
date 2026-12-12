package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The list hub's tests run on test kinds whose read the test answers (testListKind), registered
// through testServerOptions.listKinds for a socket's server, or given to a hub of the test's own
// (newDirectListHub) where the test drives the hub's clock or its callers itself.

// The two test kinds: a socket that holds one view of each holds two views.
const (
	testListView      = "test_list"
	otherTestListView = "test_list_other"
)

// testListBody is a test kind's body: rows, each keyed by its id, and the count of every row.
type testListBody struct {
	Rows  []testListRow `json:"rows"`
	Total int           `json:"total"`
}

type testListRow struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Rank  int    `json:"rank"`
}

// testListClasses is how a delta sends a test kind's body: its rows item by item, and its total
// whole, as an Inbox's asks and total are.
var testListClasses = deliveryLiveClasses{
	body:  reflect.TypeFor[testListBody](),
	lists: []string{"rows"},
	whole: map[string][]string{"total": nil},
}

// testListKind is a list view kind whose read the test answers: each read takes the body the kind
// holds at that moment, counts itself, and sends a testListRead, which carries a release while
// the kind holds its reads (hold), and then waits for it. started and stopped receive each view
// whose source the hub started and stopped.
type testListKind struct {
	// now is what a read records as its moment: the wall clock, or a hub's fake.
	now   func() time.Time
	floor time.Duration
	reads chan testListRead
	// started and stopped receive the view of each start and stop of the kind's source.
	started, stopped chan *listView
	// count is every read so far; active the reads running now and maxActive the most at once.
	count, active, maxActive atomic.Int32

	mu   sync.Mutex
	body testListBody
	held bool
}

// testListRead is one read of a test kind: the reader it read for, the moment it began on the
// kind's clock, and, while the kind held its reads, the release it waits for.
type testListRead struct {
	reader  string
	at      time.Time
	release chan struct{}
}

func newTestListKind(body testListBody) *testListKind {
	return &testListKind{
		now: time.Now, body: body,
		reads:   make(chan testListRead, 256),
		started: make(chan *listView, 64), stopped: make(chan *listView, 64),
	}
}

func (k *testListKind) kind() listKind {
	return listKind{classes: testListClasses, floor: k.floor, read: k.read, start: k.start}
}

func (k *testListKind) set(body testListBody) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.body = body
}

func (k *testListKind) hold(held bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.held = held
}

func (k *testListKind) read(ctx context.Context, view *listView) (listViewAnswer, error) {
	active := k.active.Add(1)
	defer k.active.Add(-1)
	for {
		most := k.maxActive.Load()
		if active <= most || k.maxActive.CompareAndSwap(most, active) {
			break
		}
	}
	k.mu.Lock()
	body := testListBody{Rows: slices.Clone(k.body.Rows), Total: k.body.Total}
	held := k.held
	k.mu.Unlock()
	read := testListRead{reader: view.reader, at: k.now()}
	if held {
		read.release = make(chan struct{})
	}
	k.count.Add(1)
	k.reads <- read
	if held {
		select {
		case <-read.release:
		case <-ctx.Done():
			return listViewAnswer{}, ctx.Err()
		}
	}
	return listViewAnswer{body: body, source: listSourceDatabase}, nil
}

func (k *testListKind) start(view *listView) func() {
	k.started <- view
	return func() { k.stopped <- view }
}

// nextRead is the kind's next read. Its one bound is the test binary's deadline.
func (k *testListKind) nextRead(t *testing.T, what string) testListRead {
	t.Helper()
	return testwait.Receive(t, what, k.reads)
}

// noReadQueued fails when a read has begun that the test has not taken. It waits for nothing.
func (k *testListKind) noReadQueued(t *testing.T, after string) {
	t.Helper()
	select {
	case read := <-k.reads:
		t.Fatalf("after %s, a read for %s began", after, read.reader)
	default:
	}
}

// rows is a test body of rows, its total their count.
func rows(rows ...testListRow) testListBody {
	return testListBody{Rows: rows, Total: len(rows)}
}

func testListLiveView(kind string) LiveView {
	return LiveView{DeliveryLiveView: DeliveryLiveView{Kind: kind}}
}

// markAll marks every view of kind the hub holds.
func markAll(hub *listHub, kind string) int {
	return hub.mark(kind, func(*listView) bool { return true })
}

// listViewCount is how many views the hub holds.
func listViewCount(hub *listHub) int {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return len(hub.views)
}

// awaitNoListView waits until the hub holds no view. Its one bound is the test binary's deadline.
func awaitNoListView(t *testing.T, hub *listHub) {
	t.Helper()
	testwait.Until(t, "the list hub to hold no view (views held)", func() (int, bool) {
		held := listViewCount(hub)
		return held, held == 0
	})
}

// listResumeFrame is a resume of seq and revs as a subscribe frame carries it.
func listResumeFrame(t *testing.T, seq string, revs DeliveryLiveRevs) string {
	t.Helper()
	resume, err := json.Marshal(DeliveryLiveResume{Seq: seq, Revs: revs})
	if err != nil {
		t.Fatalf("encode a resume: %v", err)
	}
	return string(resume)
}

// listBodyOf decodes a snapshot's body as a test kind's.
func listBodyOf(t *testing.T, raw json.RawMessage) testListBody {
	t.Helper()
	var body testListBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode a test kind's body from %s: %v", raw, err)
	}
	return body
}

// encodedRow is a row as the body encodes it, which is what a delta sends and its revision is of.
func encodedRow(t *testing.T, row testListRow) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode row %s: %v", row.ID, err)
	}
	return encoded
}

// requireRowChanges fails unless the delta's rows are exactly upsert, whole and in order, and the
// ids in remove.
func requireRowChanges(t *testing.T, what string, delta DeliveryLiveDelta, upsert []testListRow, remove []string) {
	t.Helper()
	changes := delta.Items["rows"]
	var got []string
	for _, raw := range changes.Upsert {
		got = append(got, string(raw))
	}
	var want []string
	for _, row := range upsert {
		want = append(want, string(encodedRow(t, row)))
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: rows upserted %v, want %v", what, got, want)
	}
	if !slices.Equal(changes.Remove, remove) && (len(changes.Remove) > 0 || len(remove) > 0) {
		t.Errorf("%s: rows removed %v, want %v", what, changes.Remove, remove)
	}
}

// framesBySub reads the next frame of each of subs, in whatever order they come, failing on a frame
// of any other sub.
func framesBySub(t *testing.T, client *socketClient, subs ...string) map[string]any {
	t.Helper()
	got := map[string]any{}
	for len(got) < len(subs) {
		frame := client.next(t, "the next frame of each of "+strings.Join(subs, ", "))
		var sub string
		switch frame := frame.(type) {
		case DeliveryLiveSnapshot:
			sub = frame.Sub
		case DeliveryLiveDelta:
			sub = frame.Sub
		default:
			t.Fatalf("frame = %+v, want a snapshot or a delta of one of %v", frame, subs)
		}
		if !slices.Contains(subs, sub) || got[sub] != nil {
			t.Fatalf("a frame of %q, want one of each of %v (had %v)", sub, subs, got)
		}
		got[sub] = frame
	}
	return got
}

// listFrame is the next frame the list hub sent conn, which it encodes itself (liveEncodedFrame),
// decoded by its type.
func (c *fakeLiveConn) listFrame(t *testing.T, what string) any {
	t.Helper()
	sent := testwait.Receive(t, what, c.frames)
	data, ok := sent.frame.(liveEncodedFrame)
	if !ok {
		t.Fatalf("the list hub sent a %T, want a frame it encoded (liveEncodedFrame)", sent.frame)
	}
	return decodeSocketFrame(t, data)
}

// newDirectListHub is a list hub of the test's own on served's database, on clock, serving kinds,
// whose observe is observe. Its lifetime ends at the test's end, which ends its worker and its
// reads, and the cleanup waits for them.
func newDirectListHub(t *testing.T, served *server, clock hubClock, kinds map[string]listKind, observe func(listHubNote)) *listHub {
	t.Helper()
	lifetime, stop := context.WithCancel(t.Context())
	hub := newListHub(served, lifetime, clock, kinds)
	hub.observe = observe
	testcleanup.Add(t, func() {
		stop()
		hub.wait()
	})
	return hub
}

var aliceCookie = model.Actor{Kind: "user", ID: "alice", Credential: personCredential, Proven: true}

// A list view's first frame is a snapshot of its body with seq 1, the total the read answered, and
// a revision for each row by its id and for the total, and it names no change log's moment.
func TestAListViewAnswersASnapshotWithSeqOneATotalAndARevisionPerRow(t *testing.T) {
	t.Parallel()
	body := testListBody{Rows: []testListRow{{ID: "a", Title: "first", Rank: 1}, {ID: "b", Title: "second", Rank: 2}}, Total: 3}
	kind := newTestListKind(body)
	rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))

	client.send(t, liveSubscribe("l", testListLiveView(testListView), ""))
	snapshot := client.snapshot(t, "l")
	if snapshot.Seq != "1" {
		t.Errorf("the snapshot's seq = %q, want 1", snapshot.Seq)
	}
	if snapshot.ChangedAt != nil {
		t.Errorf("the snapshot's changed_at = %v, want null: a list view reads no change log", snapshot.ChangedAt)
	}
	if got := listBodyOf(t, snapshot.Body); !reflect.DeepEqual(got, body) {
		t.Errorf("the snapshot's body = %+v, want the read's %+v", got, body)
	}
	want := map[string]string{}
	for _, row := range body.Rows {
		want[row.ID] = deliveryLiveRevision(encodedRow(t, row))
	}
	if got := snapshot.Revs.Items["rows"]; !reflect.DeepEqual(got, want) {
		t.Errorf("the snapshot's row revisions = %v, want one per row by its id: %v", got, want)
	}
	if got, want := snapshot.Revs.Fields["total"], deliveryLiveRevision([]byte("3")); got != want {
		t.Errorf("the snapshot's total revision = %q, want %q", got, want)
	}
	if read := kind.nextRead(t, "the view's read"); read.reader != "person:alice" {
		t.Errorf("the view read for %q, want person:alice", read.reader)
	}
}

// A marked view's next frame is a delta with the next seq: each row that changed or came, whole,
// the ids of the rows that left, and the total only when it moved.
func TestAListViewSendsTheRowsThatChangedWholeAndTheIdsThatLeft(t *testing.T) {
	t.Parallel()
	a, b, c := testListRow{ID: "a", Title: "a", Rank: 1}, testListRow{ID: "b", Title: "b", Rank: 2}, testListRow{ID: "c", Title: "c", Rank: 3}
	kind := newTestListKind(rows(a, b, c))
	rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.send(t, liveSubscribe("l", testListLiveView(testListView), ""))
	client.snapshot(t, "l")

	retitled, came := testListRow{ID: "b", Title: "b, retitled", Rank: 2}, testListRow{ID: "d", Title: "d", Rank: 4}
	kind.set(rows(a, retitled, came))
	markAll(rig.served.listHub, testListView)
	delta := client.delta(t, "l")
	if delta.Seq != "2" {
		t.Errorf("the delta's seq = %q, want 2", delta.Seq)
	}
	requireRowChanges(t, "a retitle, a row that came and one that left", delta, []testListRow{retitled, came}, []string{"c"})
	if _, sent := delta.Set["total"]; sent {
		t.Errorf("the delta sends the total %s, which did not move", delta.Set["total"])
	}
	if rev := delta.Revs.Items["rows"]["c"]; rev != nil {
		t.Errorf("the delta's revision of the row that left = %q, want null", *rev)
	}
	if rev := delta.Revs.Items["rows"]["d"]; rev == nil || *rev != deliveryLiveRevision(encodedRow(t, came)) {
		t.Errorf("the delta's revision of the row that came = %v, want its own", rev)
	}

	kind.set(testListBody{Rows: []testListRow{a, retitled, came}, Total: 9})
	markAll(rig.served.listHub, testListView)
	delta = client.delta(t, "l")
	if delta.Seq != "3" {
		t.Errorf("the second delta's seq = %q, want 3", delta.Seq)
	}
	requireRowChanges(t, "a total that moved alone", delta, nil, nil)
	if got := string(delta.Set["total"]); got != "9" {
		t.Errorf("the second delta's total = %q, want 9", got)
	}
}

// Two tabs of one reader share one view: the second tab's subscription reads nothing and is
// answered a snapshot with seq 1 although the first tab's subscription is at 4, and one read
// later answers both, each at its own next seq.
func TestTabsOfOneReaderShareOneViewAndCountTheirOwnSeq(t *testing.T) {
	t.Parallel()
	kind := newTestListKind(rows(testListRow{ID: "a", Title: "v0"}))
	rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
	first := rig.dialBuild(t, "dev", asUser("alice"))
	first.send(t, liveSubscribe("first", testListLiveView(testListView), ""))
	first.snapshot(t, "first")
	for version := 1; version <= 3; version++ {
		kind.set(rows(testListRow{ID: "a", Title: fmt.Sprintf("v%d", version)}))
		markAll(rig.served.listHub, testListView)
		if delta := first.delta(t, "first"); delta.Seq != fmt.Sprint(version+1) {
			t.Fatalf("the first tab's delta of v%d has seq %q, want %d", version, delta.Seq, version+1)
		}
	}
	if got := kind.count.Load(); got != 4 {
		t.Fatalf("%d reads for the first tab's snapshot and three deltas, want 4", got)
	}

	second := rig.dialBuild(t, "dev", asUser("alice"))
	second.send(t, liveSubscribe("second", testListLiveView(testListView), ""))
	snapshot := second.snapshot(t, "second")
	if snapshot.Seq != "1" {
		t.Errorf("the second tab's snapshot has seq %q, want 1", snapshot.Seq)
	}
	if got := listBodyOf(t, snapshot.Body); got.Rows[0].Title != "v3" {
		t.Errorf("the second tab's snapshot holds %+v, want the view's v3", got)
	}
	if got := kind.count.Load(); got != 4 {
		t.Errorf("the second tab's subscription made %d reads, want none: it shares the first tab's view", got-4)
	}
	if got := listViewCount(rig.served.listHub); got != 1 {
		t.Errorf("the hub holds %d views for two tabs of one reader, want 1", got)
	}

	kind.set(rows(testListRow{ID: "a", Title: "v4"}))
	markAll(rig.served.listHub, testListView)
	if delta := first.delta(t, "first"); delta.Seq != "5" {
		t.Errorf("the first tab's delta of v4 has seq %q, want 5", delta.Seq)
	}
	if delta := second.delta(t, "second"); delta.Seq != "2" {
		t.Errorf("the second tab's delta of v4 has seq %q, want 2", delta.Seq)
	}
	if got := kind.count.Load(); got != 5 {
		t.Errorf("%d reads, want 5: one read answers both tabs", got)
	}
}

// A view is one reader's and what that reader may see: one person's cookie and a narrower token
// of theirs, two sessions, two service-account tokens, and a personal token without the person
// scope beside its owner's cookie each hold a view of their own, each read for its own reader,
// and two tabs of any one of them share theirs.
func TestReadersWithAnotherViewerGetAViewOfTheirOwn(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	alice := "alice"
	brokerToken := func(session string, projects ...string) model.Actor {
		return model.Actor{Kind: "session", ID: session, Owner: &alice, Credential: &model.Credential{
			Scopes: []string{model.ScopePerson}, Session: session, Projects: projects,
		}}
	}
	session := func(id string) model.Actor {
		return model.Actor{Kind: "session", ID: id, Credential: &model.Credential{Session: id}}
	}
	service := func(subject string) model.Actor {
		return model.Actor{Service: &subject, Credential: scopelessCredential}
	}
	personalToken := model.Actor{Kind: "session", Owner: &alice, Credential: &model.Credential{TokenID: "token-1", TokenName: "probe"}}
	shared := model.Actor{Credential: scopelessCredential}
	for name, test := range map[string]struct {
		actors  []model.Actor
		readers []string
	}{
		"a person's cookie and a narrower token of theirs": {
			[]model.Actor{aliceCookie, brokerToken("ses-narrow", "PUB")}, []string{"person:alice", "person:alice"},
		},
		"two sessions": {
			[]model.Actor{session("ses-1"), session("ses-2")}, []string{"session:ses-1", "session:ses-2"},
		},
		"two service-account tokens": {
			[]model.Actor{service("pod-a"), service("pod-b")}, []string{"service:pod-a", "service:pod-b"},
		},
		"a personal token without the person scope and its owner's cookie": {
			[]model.Actor{personalToken, aliceCookie}, []string{"owner:alice", "person:alice"},
		},
		"the shared token": {
			[]model.Actor{shared}, []string{"shared"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kind := newTestListKind(rows(testListRow{ID: "a"}))
			hub := newDirectListHub(t, served, hubClockOf{clock.Real()}, map[string]listKind{testListView: kind.kind()}, nil)
			for tab := range 2 {
				for index, actor := range test.actors {
					conn := newFakeLiveConn()
					sub := fmt.Sprintf("tab%d-%d", tab, index)
					if !hub.Subscribe(t.Context(), conn, actor, liveSubscribe(sub, testListLiveView(testListView), "")) {
						t.Fatalf("subscribe %s: refused", sub)
					}
					if snapshot, ok := conn.listFrame(t, "the snapshot of "+sub).(DeliveryLiveSnapshot); !ok || snapshot.Seq != "1" {
						t.Fatalf("the first frame of %s is not a snapshot with seq 1", sub)
					}
				}
			}
			hub.mu.Lock()
			var readers []string
			for key, view := range hub.views {
				readers = append(readers, key.reader)
				if len(view.subs) != 2 {
					t.Errorf("the view of %s holds %d subscriptions, want its two tabs", key.reader, len(view.subs))
				}
			}
			hub.mu.Unlock()
			slices.Sort(readers)
			if !slices.Equal(readers, test.readers) {
				t.Errorf("the hub holds views for %v, want %v", readers, test.readers)
			}
			var read []string
			for range test.readers {
				read = append(read, kind.nextRead(t, "a read of each view").reader)
			}
			slices.Sort(read)
			if !slices.Equal(read, test.readers) {
				t.Errorf("the views read for %v, want each for its own reader: %v", read, test.readers)
			}
		})
	}
}

// A resume, from a socket on any process, is answered with exactly one delta against the
// revisions the page holds, at the resume's seq plus 1: empty when nothing differs, else the rows
// that moved or came, whole, and the ids that left. The next frame follows it at the seq after.
func TestAResumeIsAnsweredWithOneDeltaAtItsSeqPlusOne(t *testing.T) {
	t.Parallel()
	a, b := testListRow{ID: "a", Title: "a", Rank: 1}, testListRow{ID: "b", Title: "b", Rank: 2}
	moved, came := testListRow{ID: "b", Title: "b", Rank: 0}, testListRow{ID: "c", Title: "c", Rank: 3}
	for name, test := range map[string]struct {
		after  testListBody
		upsert []testListRow
		remove []string
		total  string
	}{
		"nothing differs": {after: rows(a, b)},
		"one row moved":   {after: rows(a, moved), upsert: []testListRow{moved}},
		"one row left":    {after: rows(a), remove: []string{"b"}, total: "1"},
		"one row came":    {after: rows(a, b, came), upsert: []testListRow{came}, total: "3"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kind := newTestListKind(rows(a, b))
			rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
			before := rig.dialBuild(t, "dev", asUser("alice"))
			before.send(t, liveSubscribe("l", testListLiveView(testListView), ""))
			held := before.snapshot(t, "l")
			// The page's socket ends, and its view with it, so the resume is answered by a read of its
			// own, as on the process a reconnect reaches.
			_ = before.conn.Close()
			awaitNoListView(t, rig.served.listHub)

			kind.set(test.after)
			client := rig.dialBuild(t, "dev", asUser("alice"))
			client.send(t, liveSubscribe("l", testListLiveView(testListView), listResumeFrame(t, "6", held.Revs)))
			delta := client.delta(t, "l")
			if delta.Seq != "7" {
				t.Errorf("the resume's answer has seq %q, want 7", delta.Seq)
			}
			requireRowChanges(t, "the resume's answer", delta, test.upsert, test.remove)
			if got := string(delta.Set["total"]); got != test.total {
				t.Errorf("the resume's answer sets the total to %q, want %q", got, test.total)
			}

			last := testListRow{ID: "z", Title: "z", Rank: 9}
			kind.set(testListBody{Rows: append(slices.Clone(test.after.Rows), last), Total: test.after.Total})
			markAll(rig.served.listHub, testListView)
			next := client.delta(t, "l")
			if next.Seq != "8" {
				t.Errorf("the frame after the resume's answer has seq %q, want 8", next.Seq)
			}
			requireRowChanges(t, "the frame after the resume's answer", next, []testListRow{last}, nil)
		})
	}
}

// A resume the hub cannot read - a seq that is no number, revs that are no revisions object, a
// revision that is not 16 hex digits - is answered a snapshot with seq 1 of that view alone; the
// socket's other view resumes with its own delta, and the socket stays open.
func TestAResumeThatCannotBeReadGetsASnapshotForThatViewAlone(t *testing.T) {
	t.Parallel()
	for name, unreadable := range map[string]func(held DeliveryLiveRevs) string{
		"seq not a number": func(held DeliveryLiveRevs) string {
			resume, _ := json.Marshal(map[string]any{"seq": "x", "revs": held})
			return string(resume)
		},
		"revs a string": func(DeliveryLiveRevs) string { return `{"seq":"1","revs":"held"}` },
		"a revision of 5 digits": func(held DeliveryLiveRevs) string {
			resume, _ := json.Marshal(map[string]any{"seq": "1", "revs": map[string]any{
				"items": map[string]any{"rows": map[string]string{"a": "abcde"}}, "maps": held.Maps, "counts": held.Counts, "fields": held.Fields,
			}})
			return string(resume)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, came := testListRow{ID: "a", Title: "a"}, testListRow{ID: "c", Title: "c"}
			kind, other := newTestListKind(rows(a)), newTestListKind(rows(testListRow{ID: "a", Title: "other"}))
			rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{
				testListView: kind.kind(), otherTestListView: other.kind(),
			}}, nil)
			before := rig.dialBuild(t, "dev", asUser("alice"))
			before.send(t, liveSubscribe("a", testListLiveView(testListView), ""))
			before.send(t, liveSubscribe("b", testListLiveView(otherTestListView), ""))
			held := framesBySub(t, before, "a", "b")
			_ = before.conn.Close()
			awaitNoListView(t, rig.served.listHub)

			kind.set(rows(a, came))
			client := rig.dialBuild(t, "dev", asUser("alice"))
			readable := held["a"].(DeliveryLiveSnapshot)
			client.send(t, liveSubscribe("a", testListLiveView(testListView), listResumeFrame(t, readable.Seq, readable.Revs)))
			client.send(t, liveSubscribe("b", testListLiveView(otherTestListView), unreadable(held["b"].(DeliveryLiveSnapshot).Revs)))
			answers := framesBySub(t, client, "a", "b")
			snapshot, ok := answers["b"].(DeliveryLiveSnapshot)
			if !ok {
				t.Fatalf("the unreadable resume's answer = %+v, want a snapshot", answers["b"])
			}
			if snapshot.Seq != "1" {
				t.Errorf("the unreadable resume's snapshot has seq %q, want 1", snapshot.Seq)
			}
			if got := listBodyOf(t, snapshot.Body); got.Rows[0].Title != "other" {
				t.Errorf("the unreadable resume's snapshot holds %+v, want its own view's body", got)
			}
			delta, ok := answers["a"].(DeliveryLiveDelta)
			if !ok {
				t.Fatalf("the other view's answer = %+v, want its delta", answers["a"])
			}
			if delta.Seq != "2" {
				t.Errorf("the other view's delta has seq %q, want 2", delta.Seq)
			}
			requireRowChanges(t, "the other view's delta", delta, []testListRow{came}, nil)
			client.sentNothingUnread(t, "the two answers")
		})
	}
}

// listStateRig is a direct list hub on a clock standing still, whose one view of a test kind
// alice subscribed has had its first read: the state table of when a marked view reads.
type listStateRig struct {
	hub   *listHub
	clock *fakeHubClock
	kind  *testListKind
	conn  *fakeLiveConn
	notes chan listHubNote
	// t0 is the moment the view's first read began.
	t0 time.Time
}

func newListStateRig(t *testing.T, served *server, floor time.Duration, held bool) (*listStateRig, testListRead) {
	t.Helper()
	rig := &listStateRig{clock: newStillHubClock(), kind: newTestListKind(rows(testListRow{ID: "a"})), conn: newFakeLiveConn(), notes: make(chan listHubNote, 4096)}
	rig.kind.now, rig.kind.floor = rig.clock.Now, floor
	rig.kind.hold(held)
	rig.hub = newDirectListHub(t, served, rig.clock, map[string]listKind{testListView: rig.kind.kind()}, func(note listHubNote) {
		select {
		case rig.notes <- note:
		default:
		}
	})
	rig.t0 = rig.clock.Now()
	if !rig.hub.Subscribe(t.Context(), rig.conn, aliceCookie, liveSubscribe("l", testListLiveView(testListView), "")) {
		t.Fatal("subscribe: refused")
	}
	first := rig.kind.nextRead(t, "the view's first read")
	if !first.at.Equal(rig.t0) {
		t.Fatalf("the first read began at %v, want at once, %v", first.at, rig.t0)
	}
	if !held {
		rig.conn.listFrame(t, "the snapshot")
	}
	return rig, first
}

// awaitIdle waits for the worker to wait with no read running, no view marked and no timer armed.
func (rig *listStateRig) awaitIdle(t *testing.T) {
	t.Helper()
	for {
		note := testwait.Receive(t, "the list hub's worker to wait with nothing due", rig.notes)
		if note.what != "wait" || !note.at.IsZero() {
			continue
		}
		rig.hub.mu.Lock()
		idle := rig.hub.reading == 0
		for _, view := range rig.hub.views {
			idle = idle && !view.marked
		}
		rig.hub.mu.Unlock()
		if idle {
			return
		}
	}
}

// readsAt waits for the hub to arm its timer for at, proves no read began before, moves the clock
// there, and answers the read that begins.
func (rig *listStateRig) readsAt(t *testing.T, at time.Time) testListRead {
	t.Helper()
	rig.clock.AwaitArmedAt(t, fmt.Sprintf("the view's read at %v after the first", at.Sub(rig.t0)), at)
	rig.kind.noReadQueued(t, "the hub armed its timer, before the clock reached it")
	rig.clock.Set(at)
	read := rig.kind.nextRead(t, "the marked view's read")
	if !read.at.Equal(at) {
		t.Fatalf("the read began at %v after the first, want %v", read.at.Sub(rig.t0), at.Sub(rig.t0))
	}
	return read
}

func (rig *listStateRig) mark(t *testing.T) {
	t.Helper()
	if marked := markAll(rig.hub, testListView); marked != 1 {
		t.Fatalf("a mark marked %d views, want the one", marked)
	}
}

// The state table of when a marked list view reads, on a clock standing still: one mark reads
// viewQuiet after it; marks that keep coming read viewMaxWait after the first; a kind's floor holds
// the read to that long after the last read; a mark during a read makes one more read once it
// ends; no mark reads nothing; and a view whose last subscription left reads nothing.
func TestAMarkedListViewReadsWhenItsStateTableSays(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	t.Run("one mark reads 250 ms after it", func(t *testing.T) {
		t.Parallel()
		rig, _ := newListStateRig(t, served, 0, false)
		rig.awaitIdle(t)
		rig.mark(t)
		rig.readsAt(t, rig.t0.Add(viewQuiet))
	})
	t.Run("marks every 100 ms read 2 s after the first", func(t *testing.T) {
		t.Parallel()
		rig, _ := newListStateRig(t, served, 0, false)
		rig.awaitIdle(t)
		for range 19 {
			rig.mark(t)
			rig.clock.Advance(100 * time.Millisecond)
			rig.kind.noReadQueued(t, "a mark 100 ms after the one before")
		}
		rig.mark(t)
		rig.readsAt(t, rig.t0.Add(viewMaxWait))
		rig.awaitIdle(t)
		if got := rig.kind.count.Load(); got != 2 {
			t.Errorf("%d reads, want the first and one for every mark", got)
		}
	})
	t.Run("a mark 1 s after a read with a 2 s floor reads 2 s after that read", func(t *testing.T) {
		t.Parallel()
		rig, _ := newListStateRig(t, served, 2*time.Second, false)
		rig.awaitIdle(t)
		rig.clock.Advance(time.Second)
		rig.mark(t)
		rig.readsAt(t, rig.t0.Add(2*time.Second))
	})
	t.Run("a mark during a read makes one more read after it", func(t *testing.T) {
		t.Parallel()
		rig, first := newListStateRig(t, served, 0, true)
		rig.kind.hold(false)
		rig.mark(t)
		close(first.release)
		rig.conn.listFrame(t, "the snapshot of the held read")
		rig.readsAt(t, rig.t0.Add(viewQuiet))
		rig.awaitIdle(t)
		if got := rig.kind.count.Load(); got != 2 {
			t.Errorf("%d reads, want the held one and one more for the mark during it", got)
		}
	})
	t.Run("no mark reads nothing", func(t *testing.T) {
		t.Parallel()
		rig, _ := newListStateRig(t, served, 0, false)
		rig.awaitIdle(t)
		if armed := rig.clock.fake.Armed(); len(armed) > 0 {
			t.Errorf("the hub armed timers for %v with no view marked", armed)
		}
		rig.clock.Advance(time.Minute)
		rig.kind.noReadQueued(t, "a minute with no mark")
	})
	t.Run("the last subscription leaves while marked and nothing reads", func(t *testing.T) {
		t.Parallel()
		rig, _ := newListStateRig(t, served, 0, false)
		rig.awaitIdle(t)
		rig.mark(t)
		rig.clock.AwaitArmedAt(t, "the marked view's read", rig.t0.Add(viewQuiet))
		rig.hub.Unsubscribe(rig.conn, "l")
		rig.clock.Set(rig.t0.Add(3 * time.Second))
		rig.awaitIdle(t)
		rig.kind.noReadQueued(t, "the view's last subscription left")
		if got := rig.kind.count.Load(); got != 1 {
			t.Errorf("%d reads, want only the first", got)
		}
	})
}

// Ten views marked at once read four at a time: with every read held at the test's stand-in, four
// begin, the hub then finds the pool full and holds four reads running, and a fifth begins only
// once one of the four ends. Every view is answered in the end, and no more than four ran at once.
func TestListViewReadsRunBesideEachOtherUpToThePoolBound(t *testing.T) {
	t.Parallel()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	kind := newTestListKind(rows(testListRow{ID: "a"}))
	kind.hold(true)
	full := make(chan struct{}, 1)
	hub := newDirectListHub(t, served, hubClockOf{clock.Real()}, map[string]listKind{testListView: kind.kind()}, func(note listHubNote) {
		if note.what == "pool full" {
			select {
			case full <- struct{}{}:
			default:
			}
		}
	})
	conn := newFakeLiveConn()
	// The spec's bound, written here rather than read from listViewReaders, so a pool of another
	// size fails this test.
	const views, pool = 10, 4
	for reader := range views {
		actor := model.Actor{Kind: "user", ID: fmt.Sprintf("reader%d", reader), Credential: personCredential, Proven: true}
		if !hub.Subscribe(t.Context(), conn, actor, liveSubscribe(fmt.Sprintf("v%d", reader), testListLiveView(testListView), "")) {
			t.Fatalf("subscribe reader%d: refused", reader)
		}
	}
	var running []testListRead
	for range pool {
		running = append(running, kind.nextRead(t, "the reads the pool runs at once"))
	}
	testwait.Receive(t, "the hub to find the pool full", full)
	hub.mu.Lock()
	reading := hub.reading
	hub.mu.Unlock()
	if reading != pool {
		t.Fatalf("the hub runs %d reads, want the pool's %d", reading, pool)
	}
	kind.noReadQueued(t, "four reads held and the pool full")

	// Each read that ends lets the next begin: the fifth only once one of the four ended, and so on
	// until every view has read.
	for started := len(running); len(running) > 0; {
		close(running[0].release)
		running = running[1:]
		if started < views {
			running = append(running, kind.nextRead(t, "the next read, once one of those running ended"))
			started++
		}
	}
	for range views {
		if _, ok := conn.listFrame(t, "each view's snapshot").(DeliveryLiveSnapshot); !ok {
			t.Fatal("a view's answer is not a snapshot")
		}
	}
	if most := kind.maxActive.Load(); most != pool {
		t.Errorf("at most %d reads ran at once, want the pool's %d", most, pool)
	}
}

// A list view's read waits on no delivery recompute: with the delivery hub's recompute held at its
// stand-in, a list view subscribed on the same socket is answered its snapshot.
func TestAListViewReadWaitsOnNoDeliveryRecompute(t *testing.T) {
	t.Parallel()
	kind := newTestListKind(rows(testListRow{ID: "a"}))
	rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
	began, release := make(chan struct{}, 1), make(chan struct{})
	var hold, released sync.Once
	rig.served.deliveryHub.observe = func(note deliveryHubNote) {
		if note.what == "recompute begin" {
			hold.Do(func() {
				began <- struct{}{}
				<-release
			})
		}
	}
	releaseRecompute := func() { released.Do(func() { close(release) }) }
	testcleanup.Add(t, releaseRecompute)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.send(t, deliverySubscribe("d", presetView(deliveryLiveTimeline, 7, "")))
	testwait.Receive(t, "the delivery hub's recompute to begin", began)

	client.send(t, liveSubscribe("l", testListLiveView(testListView), ""))
	client.snapshot(t, "l")
	releaseRecompute()
	client.refusal(t, "d", "DELIVERY_NOT_CONFIGURED")
}

// A list view names its kind and the members its kind reads: one that names any other member is
// refused INVALID_FRAME naming it, starts nothing, and the socket goes on. An agents view's all and
// seen are such members of every other list kind, the inbox and credential_requests views among
// them.
func TestAListViewThatNamesAnotherMemberIsRefused(t *testing.T) {
	t.Parallel()
	kind := newTestListKind(rows(testListRow{ID: "a"}))
	rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	preset, query, at, project, session := 7, "search=x", "2026-01-01", "ACME", "ses-1"
	for _, test := range []struct {
		sub, member string
		view        LiveView
	}{
		{"window", "window", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: testListView, Window: &DeliveryLiveWindow{Preset: &preset}}}},
		{"query", "query", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: testListView, Query: &query}}},
		{"at", "at", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: testListView, At: &at}}},
		{"project", "project", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: testListView, Project: &project}}},
		{"issue", "issue", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: testListView, Issue: json.RawMessage(`"ACME-1"`)}}},
		{"session_id", "session_id", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: testListView}, SessionID: &session}},
		{"all", "all", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: testListView}, All: json.RawMessage(`true`)}},
		{"seen", "seen", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: testListView}, Seen: json.RawMessage(`true`)}},
		{"inbox seen", "seen", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: inboxLiveView}, Seen: json.RawMessage(`true`)}},
		{"inbox all", "all", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: inboxLiveView}, All: json.RawMessage(`true`)}},
		{"credential_requests seen", "seen", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: credentialRequestsLiveView}, Seen: json.RawMessage(`true`)}},
		{"credential_requests all", "all", LiveView{DeliveryLiveView: DeliveryLiveView{Kind: credentialRequestsLiveView}, All: json.RawMessage(`true`)}},
	} {
		client.send(t, liveSubscribe(test.sub, test.view, ""))
		refusal := client.refusal(t, test.sub, "INVALID_FRAME")
		if !strings.Contains(refusal.Message, test.member) {
			t.Errorf("the refusal of a %s view naming %s says %q, which does not name it", test.view.Kind, test.member, refusal.Message)
		}
	}
	client.send(t, liveSubscribe("l", testListLiveView(testListView), ""))
	client.snapshot(t, "l")
	if got := kind.count.Load(); got != 1 {
		t.Errorf("%d reads, want the one view's: a refused view starts nothing", got)
	}
}

// A list view is held to every member its frame names, whatever the member's value: a member no
// view declares (a login, as if the view could name a reader other than the socket's) and a member
// of another kind sent as false or null are refused INVALID_FRAME, naming the member as the page
// spelled it, and start nothing. A member is matched as the frame's decode matches it, ignoring
// case. The rule is the list views' alone: a frame of an older kind naming the same members is
// answered, as a page of a newer build is while a release rolls out.
// Delivery, events and agent views ignore all and seen, regardless of their JSON types.
// The agents kind alone decodes those members as booleans.
func TestAListViewFrameIsRefusedForAMemberItsKindDoesNotReadWhateverItsValue(t *testing.T) {
	t.Parallel()
	kind := newTestListKind(rows(testListRow{ID: "a"}))
	const session = "00000000-7334-4000-8000-000000000001"
	source := agentstream.NewMemory()
	source.SetReplay(session, agentstream.Frame(`{"v":1,"session_id":"`+session+`","frames":[]}`))
	rig := newLiveSocketRig(t, testServerOptions{
		listKinds:   map[string]listKind{testListView: kind.kind()},
		agentStream: source,
	}, nil)
	seedHubSettings(t, rig.database)
	for _, test := range []struct{ name, view, member string }{
		{"a credential_requests view naming a login", `{"kind":"credential_requests","login":"other"}`, "login"},
		{"an inbox view naming a login", `{"kind":"inbox","login":"other"}`, "login"},
		{"an inbox view naming seen false", `{"kind":"inbox","seen":false}`, "seen"},
		{"an inbox view naming all false", `{"kind":"inbox","all":false}`, "all"},
		{"a credential_requests view naming seen false", `{"kind":"credential_requests","seen":false}`, "seen"},
		{"a credential_requests view naming Seen false", `{"kind":"credential_requests","Seen":false}`, "Seen"},
		{"a view naming a null window", `{"kind":"` + testListView + `","window":null}`, "window"},
		{"a view naming a null query", `{"kind":"` + testListView + `","query":null}`, "query"},
		{"a view naming a null session_id", `{"kind":"` + testListView + `","session_id":null}`, "session_id"},
		{"an inbox view naming all as an object", `{"kind":"inbox","all":{}}`, "all"},
		{"an inbox view naming seen as an array", `{"kind":"inbox","seen":[]}`, "seen"},
		{"a credential_requests view naming all as an object", `{"kind":"credential_requests","all":{}}`, "all"},
		{"a credential_requests view naming seen as an array", `{"kind":"credential_requests","seen":[]}`, "seen"},
		{"an agents view naming all as an object", `{"kind":"agents","all":{}}`, "all"},
		{"an agents view naming seen as an array", `{"kind":"agents","all":true,"seen":[]}`, "seen"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := rig.dialBuild(t, "dev", asUser("alice"))
			client.sendText(t, []byte(`{"type":"subscribe","sub":"l","view":`+test.view+`}`))
			if refusal := client.refusal(t, "l", "INVALID_FRAME"); !strings.Contains(refusal.Message, test.member) {
				t.Errorf("the refusal of %s says %q, which does not name %s", test.view, refusal.Message, test.member)
			}
		})
	}
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.sendText(t, []byte(`{"type":"subscribe","sub":"l","view":{"kind":"`+testListView+`"}}`))
	client.snapshot(t, "l")
	if got := kind.count.Load(); got != 1 {
		t.Errorf("%d reads, want the one view's: a refused view starts nothing", got)
	}
	client.sendText(t, []byte(`{"type":"subscribe","sub":"p","view":{"kind":"timeline","window":{"preset":7},"query":"","login":"other","seen":false}}`))
	client.snapshot(t, "p")
	wantSnapshot := func(t *testing.T, client *socketClient) {
		t.Helper()
		client.snapshot(t, "legacy")
	}
	wantEventsStart := func(t *testing.T, client *socketClient) {
		t.Helper()
		eventsStart(t, client, "legacy")
	}
	wantAgentResponder := func(t *testing.T, client *socketClient) {
		t.Helper()
		if data := client.agentFrame(t, "legacy", "responder"); data != `{"v":1,"responding":true}` {
			t.Fatalf("the agent responder is %s, want an answering agent", data)
		}
	}
	for _, test := range []struct {
		name, view string
		check      func(*testing.T, *socketClient)
	}{
		{"a timeline view ignores all as an object", `{"kind":"timeline","window":{"preset":7},"query":"","all":{}}`, wantSnapshot},
		{"a timeline view ignores seen as an array", `{"kind":"timeline","window":{"preset":7},"query":"","seen":[]}`, wantSnapshot},
		{"an events view ignores all as an object", `{"kind":"events","all":{}}`, wantEventsStart},
		{"an events view ignores seen as an array", `{"kind":"events","seen":[]}`, wantEventsStart},
		{"an agent view ignores all as an object", `{"kind":"agent","session_id":"` + session + `","all":{}}`, wantAgentResponder},
		{"an agent view ignores seen as an array", `{"kind":"agent","session_id":"` + session + `","seen":[]}`, wantAgentResponder},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := rig.dialBuild(t, "dev", asUser("alice"))
			client.sendText(t, []byte(`{"type":"subscribe","sub":"legacy","view":`+test.view+`}`))
			test.check(t, client)
		})
	}
}

// A view and its kind's source stop with the view's last subscription: one tab's unsubscribe
// leaves them running for the other tab, and the other tab's socket's end stops the source, ends
// the view's context and leaves the hub no view to mark.
func TestTheLastSubscriptionsEndStopsItsView(t *testing.T) {
	t.Parallel()
	kind := newTestListKind(rows(testListRow{ID: "a"}))
	rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
	first, second := rig.dialBuild(t, "dev", asUser("alice")), rig.dialBuild(t, "dev", asUser("alice"))
	first.send(t, liveSubscribe("a", testListLiveView(testListView), ""))
	first.snapshot(t, "a")
	second.send(t, liveSubscribe("b", testListLiveView(testListView), ""))
	second.snapshot(t, "b")
	view := testwait.Receive(t, "the source's start", kind.started)

	first.send(t, LiveUnsubscribe{Type: "unsubscribe", Sub: "a"})
	sendMarker(t, first)
	if got := listViewCount(rig.served.listHub); got != 1 {
		t.Fatalf("after one tab's unsubscribe the hub holds %d views, want the other tab's", got)
	}
	select {
	case <-kind.stopped:
		t.Fatal("one tab's unsubscribe stopped the source the other tab's view reads")
	default:
	}

	_ = second.conn.Close()
	if stopped := testwait.Receive(t, "the source's stop", kind.stopped); stopped != view {
		t.Fatal("the hub stopped the source of another view")
	}
	awaitNoListView(t, rig.served.listHub)
	if view.ctx.Err() == nil {
		t.Error("the view's context is still live once its last subscription ended")
	}
	if marked := markAll(rig.served.listHub, testListView); marked != 0 {
		t.Errorf("a mark marked %d views after the last subscription ended, want none", marked)
	}
	select {
	case <-kind.started:
		t.Error("the hub started the source again")
	default:
	}
}

// takeFrameBytes is the next message the socket sends but a heartbeat, as its bytes.
func takeFrameBytes(t *testing.T, client *socketClient, what string) []byte {
	t.Helper()
	for {
		data := client.take(t, what)
		if _, beat := decodeSocketFrame(t, data).(LiveHeartbeat); !beat {
			return data
		}
	}
}

// /metrics counts each list view read by its kind and source, and each frame and its bytes by kind
// and frame; under the test hooks it counts each read by its reader too, and without them it has no
// such counter at all. The hub counts a frame once it has queued it, and ends its read after that,
// so the test scrapes once the read that sent the delta has ended, and holds each count to its
// whole line.
func TestTheListViewCountersCountReadsFramesAndBytes(t *testing.T) {
	t.Parallel()
	for name, testHooks := range map[string]bool{"with the test hooks": true, "without the test hooks": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			registry := metrics.New()
			kind := newTestListKind(rows(testListRow{ID: "a", Title: "a"}))
			rig := newLiveSocketRig(t, testServerOptions{metrics: registry, testHooks: testHooks, listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
			ended := make(chan listHubNote, 8)
			rig.served.listHub.observe = func(note listHubNote) {
				if note.what == "read end" {
					offerNote(ended, note)
				}
			}
			client := rig.dialBuild(t, "dev", asUser("alice"))
			client.send(t, liveSubscribe("l", testListLiveView(testListView), ""))
			snapshot := takeFrameBytes(t, client, "the snapshot")
			testwait.Receive(t, "the end of the read that sent the snapshot", ended)
			kind.set(rows(testListRow{ID: "a", Title: "a, retitled"}))
			markAll(rig.served.listHub, testListView)
			delta := takeFrameBytes(t, client, "the delta")
			testwait.Receive(t, "the end of the read that sent the delta", ended)

			scraped := scrape(t, registry)
			lines := strings.Split(scraped, "\n")
			for _, want := range []string{
				listViewReadsMetric + `{kind="test_list",source="database"} 2`,
				listViewFramesMetric + `{kind="test_list",frame="snapshot"} 1`,
				listViewFramesMetric + `{kind="test_list",frame="delta"} 1`,
				fmt.Sprintf(listViewFrameBytesMetric+`{kind="test_list",frame="snapshot"} %d`, len(snapshot)),
				fmt.Sprintf(listViewFrameBytesMetric+`{kind="test_list",frame="delta"} %d`, len(delta)),
			} {
				if !slices.Contains(lines, want) {
					t.Errorf("the metrics hold no line %q:\n%s", want, scraped)
				}
			}
			readerLine := listViewReaderReadsMetric + `{kind="test_list",source="database",reader="person:alice"} 2`
			switch {
			case testHooks && !slices.Contains(lines, readerLine):
				t.Errorf("the metrics hold no line %q:\n%s", readerLine, scraped)
			case !testHooks && strings.Contains(scraped, listViewReaderReadsMetric):
				t.Errorf("a process without the test hooks counts reads by reader:\n%s", scraped)
			}
		})
	}
}

// secondListSettingsProcess is a second Dispatch process on database, with the test hooks on and
// booted with DISPATCH_TEST_ROSTER_UNCACHED, as the first is; it answers the server, whose
// settings the test reads. It takes its test-hook lock before it answers, so every hook a call
// sends from then on reaches it.
func secondListSettingsProcess(t *testing.T, database *store.Store) *server {
	t.Helper()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, listenerRosterUncached: true, store: storetest.SecondProcess(t, database)})
	if _, err := served.testHooks.awaitOwnLock(testwait.Context(t)); err != nil {
		t.Fatalf("the second process's test-hook listener did not take its lock: %v", err)
	}
	return served
}

// The list settings hook sets each value it names on every process and leaves the others as they
// are, its DELETE sets every value back to its default on every process, and a value below 1 is
// refused with nothing set. roster_stored: true makes a process booted with
// DISPATCH_TEST_ROSTER_UNCACHED read and store the listener's answer, as production does, so two
// agents lists in the stored answer's age ask the listener once rather than twice.
func TestTheListSettingsHookSetsEachValueOnEveryProcessAndItsDeleteRestoresThem(t *testing.T) {
	t.Parallel()
	listener, calls := sessionsListener(t, "[]")
	handler, database, _, first := newRegisteredTestServer(t, testServerOptions{testHooks: true, listenerRosterUncached: true, envoyURL: listener})
	// Past any run, so the stored answer is fresh for the second list however slow the machine is.
	first.rosters.ttl = pastTheRun
	second := secondListSettingsProcess(t, database)
	type settings struct {
		inboxBound, openGapLimit int64
		rosterStored             bool
	}
	requireSettings := func(t *testing.T, after string, want settings) {
		t.Helper()
		for name, process := range map[string]*server{"the first process": first, "the second process": second} {
			if got := (settings{process.listInboxBound(), process.listOpenGapLimit(), process.rosterStored()}); got != want {
				t.Errorf("after %s, %s holds %+v, want %+v", after, name, got, want)
			}
		}
	}
	listenerCallsOfTwoLists := func(t *testing.T) int32 {
		t.Helper()
		before := calls.Load()
		for range 2 {
			if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/agents: status=%d body=%s", response.Code, response.Body.String())
			}
		}
		return calls.Load() - before
	}
	put := func(t *testing.T, body map[string]any) {
		t.Helper()
		if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/live/_test/list-settings", body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("PUT /api/v1/live/_test/list-settings %v: status=%d body=%s", body, response.Code, response.Body.String())
		}
	}
	defaults := settings{listInboxBound, listOpenGapLimit, false}

	requireSettings(t, "the boot", defaults)
	if got := listenerCallsOfTwoLists(t); got != 2 {
		t.Errorf("booted with the roster uncached, two agents lists asked the listener %d times, want 2", got)
	}
	put(t, map[string]any{"inbox_bound": 5})
	requireSettings(t, "a PUT of the inbox bound", settings{5, listOpenGapLimit, false})
	put(t, map[string]any{"open_gap_limit": 1, "roster_stored": true})
	requireSettings(t, "a PUT of the gap limit and the stored roster", settings{5, 1, true})
	if got := listenerCallsOfTwoLists(t); got != 1 {
		t.Errorf("with roster_stored, two agents lists asked the listener %d times, want 1: the second reads the stored answer", got)
	}
	if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/live/_test/list-settings", map[string]any{"inbox_bound": 0}, "alice"); response.Code != http.StatusBadRequest {
		t.Errorf("PUT an inbox bound of 0: status=%d, want 400", response.Code)
	}
	requireSettings(t, "a refused PUT", settings{5, 1, true})

	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/live/_test/list-settings", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("DELETE /api/v1/live/_test/list-settings: status=%d body=%s", response.Code, response.Body.String())
	}
	requireSettings(t, "the DELETE", defaults)
	if got := listenerCallsOfTwoLists(t); got != 2 {
		t.Errorf("after the DELETE, two agents lists asked the listener %d times, want 2: the boot setting is back", got)
	}
}

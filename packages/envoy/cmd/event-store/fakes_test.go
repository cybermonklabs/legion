//go:build unix

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// These tests drive the fake replicas over HTTP as the writer does, so each of the fakes' rules
// that the writer's tests rely on is shown to hold, and each check is shown able to fail.

var fakeTestTime = time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

const fakeTestKey = bus.Stream + "@id-1"

// fakeAnswer is what one request to a fake replica got back: an error when the connection closed
// with no answer.
type fakeAnswer struct {
	err     error
	status  int
	code    int
	display string
	body    string
	took    time.Duration
}

func fakePost(r *fakeReplica, params url.Values, body string) fakeAnswer {
	start := time.Now()
	resp, err := http.Post(r.URL()+"/?"+params.Encode(), "text/plain", strings.NewReader(body))
	if err != nil {
		return fakeAnswer{err: err, took: time.Since(start)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	code, _ := strconv.Atoi(resp.Header.Get("X-ClickHouse-Exception-Code"))
	return fakeAnswer{err: err, status: resp.StatusCode, code: code, display: resp.Header.Get(fakeDisplayHeader), body: string(data), took: time.Since(start)}
}

// contractInsert is the URL of an insert into table as the writer's contract sends it; a quorum
// above 0 adds the quorum settings.
func contractInsert(table string, quorum int, timeout time.Duration) url.Values {
	params := url.Values{
		"query":                            {"INSERT INTO events." + table + " FORMAT JSONEachRow"},
		"wait_end_of_query":                {"1"},
		"async_insert":                     {"0"},
		"deduplicate_insert":               {"disable"},
		"materialized_views_ignore_errors": {"0"},
	}
	if quorum > 0 {
		params.Set("insert_quorum", strconv.Itoa(quorum))
		params.Set("insert_quorum_parallel", "1")
		params.Set("insert_quorum_timeout", strconv.FormatInt(timeout.Milliseconds(), 10))
	}
	return params
}

// testMessages is a bus row of each payload, at stream sequences from 1.
func testMessages(raws ...string) []fakeRow {
	rows := make([]fakeRow, len(raws))
	for i, raw := range raws {
		seq := uint64(i + 1)
		rows[i] = fakeBusRow{Stream: bus.Stream, Seq: seq, Subject: "notifications.legion.p.state", PublishedAt: fakeTestTime.Add(time.Duration(seq)), WrittenAt: fakeTestTime, Raw: raw}.row()
	}
	return rows
}

func testGap(first, last uint64) fakeGap {
	return fakeGap{Stream: fakeTestKey, First: first, Last: last, FoundAt: fakeTestTime, Reason: "expired before covered; count unknown"}
}

func testMark(writer string, through, seen uint64, at time.Time) fakeMark {
	return fakeMark{Stream: fakeTestKey, Filters: "notifications.legion.>", Through: through, ThroughKey: "key-" + strconv.FormatUint(through, 10), Created: fakeTestTime, Seen: seen, SeenKey: "key-" + strconv.FormatUint(seen, 10), Canaries: []string{"c-1"}, PrevCanaries: []string{}, Writer: writer, At: at}
}

func heldRaws(r *fakeReplica) []string {
	return slices.Sorted(maps.Keys(r.raws()))
}

// heldItems is the payload of each events.bus_items FINAL row r holds, sorted.
func heldItems(r *fakeReplica) []string {
	var items []string
	for _, item := range r.itemsFinal() {
		items = append(items, item.Item)
	}
	slices.Sort(items)
	return items
}

func heldGaps(r *fakeReplica) []string {
	var gaps []string
	for _, gap := range r.gapsFinal() {
		gaps = append(gaps, gap.key())
	}
	return gaps
}

func heldMarks(r *fakeReplica) []string {
	var marks []string
	for _, mark := range r.marksFinal() {
		marks = append(marks, fmt.Sprintf("%s/%d/%d", mark.Writer, mark.Through, mark.Seen))
	}
	return marks
}

// marksAt posts the walk's read of key's marks at throughs, as the writer sends it.
func marksAt(r *fakeReplica, key string, throughs ...uint64) fakeAnswer {
	text := make([]string, len(throughs))
	for i, through := range throughs {
		text[i] = strconv.FormatUint(through, 10)
	}
	return fakePost(r, url.Values{"param_key": {key}, "param_throughs": {"[" + strings.Join(text, ",") + "]"}}, fakeMarksAtStatement)
}

// fakeReplicaRow is one line of the replica read.
type fakeReplicaRow struct {
	Table   string           `json:"table"`
	Expired uint8            `json:"is_session_expired"`
	Active  map[string]uint8 `json:"replica_is_active"`
}

func readReplicas(t *testing.T, r *fakeReplica) []fakeReplicaRow {
	t.Helper()
	answer := fakePost(r, nil, fakeReplicaReadStatement)
	if answer.err != nil || answer.status != http.StatusOK {
		t.Fatalf("replica read on %s: %v %d %s", r.name, answer.err, answer.status, answer.body)
	}
	var rows []fakeReplicaRow
	scanner := bufio.NewScanner(strings.NewReader(answer.body))
	for scanner.Scan() {
		var row fakeReplicaRow
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatalf("replica read on %s: %v in %q", r.name, err, answer.body)
		}
		rows = append(rows, row)
	}
	return rows
}

// activeOn is the replica_is_active map r answers for events.bus, and its is_session_expired.
func activeOn(t *testing.T, r *fakeReplica) (map[string]uint8, uint8) {
	t.Helper()
	rows := readReplicas(t, r)
	if len(rows) != 4 {
		t.Fatalf("replica read on %s answered %+v; want one row per events table", r.name, rows)
	}
	return rows[0].Active, rows[0].Expired
}

// errorRecorder takes the errors a fake reports, so a test can show the fake reports one.
type errorRecorder struct {
	testing.TB
	mu     sync.Mutex
	errors []string
}

func (e *errorRecorder) Errorf(format string, args ...any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.errors = append(e.errors, fmt.Sprintf(format, args...))
}

func (e *errorRecorder) take() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	taken := e.errors
	e.errors = nil
	return taken
}

func TestFakeQuorumInsertReachesEveryFetchingReplica(t *testing.T) {
	c := newFakeCluster(t)
	a, b, v := c.replica("a"), c.replica("b"), c.unlistedReplica("v")
	for _, r := range []*fakeReplica{a, b, v} {
		if raws, items := heldRaws(r), heldItems(r); len(raws) != 0 || len(items) != 0 {
			t.Fatalf("%s holds %v and the items %v before any insert", r.name, raws, items)
		}
	}
	rows := testMessages("m-1", "m-2")
	answer := fakePost(a, contractInsert(fakeBus, 3, 5*time.Second), fakeBody(fakeBus, rows...))
	if answer.err != nil || answer.status != http.StatusOK || answer.took > 2*time.Second {
		t.Fatalf("quorum 3 insert with three fetching replicas: %v %d %q after %v; want 200 at once", answer.err, answer.status, answer.body, answer.took)
	}
	for _, r := range []*fakeReplica{a, b, v} {
		if raws, items := heldRaws(r), heldItems(r); !slices.Equal(raws, []string{"m-1", "m-2"}) || !slices.Equal(items, []string{"m-1", "m-2"}) {
			t.Errorf("%s holds %v and the items %v; want m-1 and m-2 in both", r.name, raws, items)
		}
		for _, row := range r.busFinal() {
			if want := contractKey(row.Subject, row.PublishedAt, row.Raw); row.MessageKey != want {
				t.Errorf("%s keys %s as %s; want %s", r.name, row.Raw, row.MessageKey, want)
			}
		}
	}
	inserts := c.inserts(fakeBus)
	if len(inserts) != 1 || inserts[0].Code != 0 || !inserts[0].Stored || inserts[0].Quorum != 3 || inserts[0].Rows != 2 || inserts[0].Replica != "a" {
		t.Fatalf("insert log %+v; want one stored quorum 3 insert of 2 rows on a", inserts)
	}
	if settings := inserts[0].Settings; settings.Get("async_insert") != "0" || settings.Get("insert_quorum_parallel") != "1" || settings.Has("query") {
		t.Errorf("logged settings %v; want the request's settings without its query", settings)
	}
	answer = fakePost(a, contractInsert(fakeBus, 4, 5*time.Second), fakeBody(fakeBus, testMessages("m-3")...))
	if answer.code != 285 {
		t.Errorf("quorum 4 over three replicas answered %d %q; want Code 285", answer.code, answer.body)
	}
}

func TestFakeQuorumWithAReplicaDownAnswers285AndWritesNothing(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	b.down()
	if answer := fakePost(b, nil, fakeIdentifyStatement); answer.err == nil {
		t.Fatalf("a replica that is down answered %d %q; want no answer", answer.status, answer.body)
	}
	answer := fakePost(a, contractInsert(fakeBus, 2, 5*time.Second), fakeBody(fakeBus, testMessages("m-1")...))
	if answer.status != http.StatusInternalServerError || answer.code != 285 || answer.took > 2*time.Second {
		t.Fatalf("quorum 2 with b down: %d Code %d %q after %v; want Code 285 at once", answer.status, answer.code, answer.body, answer.took)
	}
	b.up()
	if raws, rawsB := heldRaws(a), heldRaws(b); len(raws) != 0 || len(rawsB) != 0 {
		t.Fatalf("after Code 285, a holds %v and b %v; want nothing written", raws, rawsB)
	}
	if inserts := c.inserts(fakeBus); len(inserts) != 1 || inserts[0].Code != 285 || inserts[0].Stored {
		t.Fatalf("insert log %+v; want one unstored insert with Code 285", inserts)
	}
	// Control: quorum 1 with b down lands on a, and b fetches it once up, so the check above can
	// see rows.
	b.down()
	if answer := fakePost(a, contractInsert(fakeBus, 1, 5*time.Second), fakeBody(fakeBus, testMessages("m-2")...)); answer.status != http.StatusOK {
		t.Fatalf("quorum 1 with b down: %d %q; want 200", answer.status, answer.body)
	}
	b.up()
	if raws, rawsB := heldRaws(a), heldRaws(b); !slices.Equal(raws, []string{"m-2"}) || !slices.Equal(rawsB, []string{"m-2"}) {
		t.Fatalf("after quorum 1, a holds %v and b %v; want m-2 on both", raws, rawsB)
	}
}

func TestFakeQuorumWithAReplicaNotFetchingAnswers319AfterTheTimeout(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	b.stopFetches(fakeGaps)
	answer := fakePost(a, contractInsert(fakeGaps, 2, 300*time.Millisecond), fakeBody(fakeGaps, testGap(1, 4).row()))
	if answer.code != 319 || answer.took < 300*time.Millisecond {
		t.Fatalf("quorum 2 with b's gaps fetches stopped: Code %d %q after %v; want Code 319 after 300 ms", answer.code, answer.body, answer.took)
	}
	if gaps, gapsB := heldGaps(a), heldGaps(b); !slices.Equal(gaps, []string{testGap(1, 4).key()}) || len(gapsB) != 0 {
		t.Fatalf("after Code 319, a holds %v and b %v; want the part on a only", gaps, gapsB)
	}
	// Control: the stop is per table, so a bus quorum still reaches b.
	if answer := fakePost(a, contractInsert(fakeBus, 2, 5*time.Second), fakeBody(fakeBus, testMessages("m-1")...)); answer.status != http.StatusOK {
		t.Fatalf("bus quorum with only b's gaps fetches stopped: %d %q; want 200", answer.status, answer.body)
	}
	b.startFetches(fakeGaps)
	if gapsB := heldGaps(b); !slices.Equal(gapsB, []string{testGap(1, 4).key()}) {
		t.Fatalf("b holds %v once it fetches; want the part Code 319 left", gapsB)
	}
	// Control: the wait looks again, so a replica that starts fetching meets the quorum.
	b.stopFetches(fakeGaps)
	done := make(chan fakeAnswer, 1)
	go func() {
		done <- fakePost(a, contractInsert(fakeGaps, 2, 10*time.Second), fakeBody(fakeGaps, testGap(5, 6).row()))
	}()
	waitUntil(t, "the second gaps insert to wait for its quorum", 5*time.Second, func() bool {
		inserts := c.inserts(fakeGaps)
		return len(inserts) == 2 && inserts[1].Stored
	})
	b.startFetches(fakeGaps)
	if answer := <-done; answer.status != http.StatusOK || answer.took > 5*time.Second {
		t.Fatalf("quorum met during the wait: %d %q after %v; want 200 before the timeout", answer.status, answer.body, answer.took)
	}
	// setQuorumTimeout overrides the request's insert_quorum_timeout.
	c.setQuorumTimeout(200 * time.Millisecond)
	b.stopFetches(fakeGaps)
	if answer := fakePost(a, contractInsert(fakeGaps, 2, time.Minute), fakeBody(fakeGaps, testGap(7, 8).row())); answer.code != 319 || answer.took > 5*time.Second {
		t.Fatalf("a 1-minute quorum timeout under a 200 ms override: Code %d after %v; want Code 319 at once", answer.code, answer.took)
	}
}

func TestFakeRefusedBusQuorumWritesNoItems(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	b.stopFetches(fakeBus)
	body := fakeBody(fakeBus, testMessages("m-1")...)
	if answer := fakePost(a, contractInsert(fakeBus, 2, 200*time.Millisecond), body); answer.code != 319 {
		t.Fatalf("bus quorum with b's bus fetches stopped: Code %d %q; want 319", answer.code, answer.body)
	}
	b.startFetches(fakeBus)
	if raws, rawsB, items, itemsB := heldRaws(a), heldRaws(b), heldItems(a), heldItems(b); !slices.Equal(raws, []string{"m-1"}) || !slices.Equal(rawsB, []string{"m-1"}) || len(items) != 0 || len(itemsB) != 0 {
		t.Fatalf("after a refused bus quorum, bus on a %v and b %v, items on a %v and b %v; want m-1 in bus and no item", raws, rawsB, items, itemsB)
	}
	if answer := fakePost(a, contractInsert(fakeBus, 0, 0), body); answer.status != http.StatusOK {
		t.Fatalf("the same rows sent again: %d %q", answer.status, answer.body)
	}
	if items, itemsB := heldItems(a), heldItems(b); !slices.Equal(items, []string{"m-1"}) || !slices.Equal(itemsB, []string{"m-1"}) {
		t.Fatalf("after the rows are sent again, items on a %v and b %v; want m-1 on both", items, itemsB)
	}
	// Control: a bus quorum that every replica meets writes the items on each.
	if answer := fakePost(a, contractInsert(fakeBus, 2, 5*time.Second), fakeBody(fakeBus, testMessages("m-2")...)); answer.status != http.StatusOK {
		t.Fatalf("bus quorum with both fetching: %d %q", answer.status, answer.body)
	}
	if items, itemsB := heldItems(a), heldItems(b); !slices.Equal(items, []string{"m-1", "m-2"}) || !slices.Equal(itemsB, []string{"m-1", "m-2"}) {
		t.Fatalf("after a met bus quorum, items on a %v and b %v; want m-1 and m-2 on both", items, itemsB)
	}
}

func TestFakeBusItemsLagFailsTheBusQuorum(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	b.stopFetches(fakeItems)
	if answer := fakePost(a, contractInsert(fakeBus, 2, 200*time.Millisecond), fakeBody(fakeBus, testMessages("m-1")...)); answer.code != 319 {
		t.Fatalf("bus quorum with b's bus_items fetches stopped: Code %d %q; want 319", answer.code, answer.body)
	}
	if rawsB, items, itemsB := heldRaws(b), heldItems(a), heldItems(b); !slices.Equal(rawsB, []string{"m-1"}) || !slices.Equal(items, []string{"m-1"}) || len(itemsB) != 0 {
		t.Fatalf("bus on b %v, items on a %v and b %v; want m-1 in b's bus and in a's items only", rawsB, items, itemsB)
	}
	c.setProfile("materialized_views_ignore_errors", "1")
	params := contractInsert(fakeBus, 2, 200*time.Millisecond)
	params.Del("materialized_views_ignore_errors")
	if answer := fakePost(a, params, fakeBody(fakeBus, testMessages("m-2")...)); answer.status != http.StatusOK {
		t.Fatalf("the items' quorum failure under a profile that ignores view errors: Code %d %q; want 200", answer.code, answer.body)
	}
	// Control: the request's own setting wins over the profile.
	if answer := fakePost(a, contractInsert(fakeBus, 2, 200*time.Millisecond), fakeBody(fakeBus, testMessages("m-3")...)); answer.code != 319 {
		t.Fatalf("materialized_views_ignore_errors=0 sent under that profile: Code %d %q; want 319", answer.code, answer.body)
	}
}

func TestFakeReplicaRead(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	v := c.unlistedReplica("v")
	rows := readReplicas(t, a)
	var tables []string
	for _, row := range rows {
		tables = append(tables, row.Table)
		if row.Expired != 0 || !maps.Equal(row.Active, map[string]uint8{"a": 1, "b": 1, "v": 1}) {
			t.Errorf("replica read row %+v; want session live and a, b, v active", row)
		}
	}
	if !slices.Equal(tables, fakeTableNames) {
		t.Fatalf("replica read names %v; want %v", tables, fakeTableNames)
	}
	b.down()
	v.down()
	if active, _ := activeOn(t, a); !maps.Equal(active, map[string]uint8{"a": 1, "b": 0, "v": 0}) {
		t.Fatalf("with b and v down, a reads %v; want them inactive", active)
	}
	b.up()
	v.up()
	a.expireSession()
	if active, expired := activeOn(t, a); expired != 1 || len(active) != 0 {
		t.Fatalf("a with its session expired reads %v, is_session_expired %d; want 1 and no replica", active, expired)
	}
	if active, expired := activeOn(t, b); expired != 0 || !maps.Equal(active, map[string]uint8{"a": 0, "b": 1, "v": 1}) {
		t.Fatalf("b reads %v, is_session_expired %d, while a's session is expired; want a inactive", active, expired)
	}
	if answer := fakePost(a, contractInsert(fakeGaps, 0, 0), fakeBody(fakeGaps, testGap(1, 2).row())); answer.code != 242 {
		t.Fatalf("a plain insert on a replica with no session: Code %d %q; want 242", answer.code, answer.body)
	}
	a.renewSession()
	b.refuseReplicaRead()
	if answer := fakePost(b, nil, fakeReplicaReadStatement); answer.status != http.StatusForbidden || answer.code != 497 {
		t.Fatalf("a refused replica read: %d Code %d %q; want 403 Code 497", answer.status, answer.code, answer.body)
	}
	if active, expired := activeOn(t, a); expired != 0 || !maps.Equal(active, map[string]uint8{"a": 1, "b": 1, "v": 1}) {
		t.Fatalf("a reads %v, is_session_expired %d, while b refuses the read; want every replica active", active, expired)
	}
	b.allowReplicaRead()
	if active, _ := activeOn(t, b); !maps.Equal(active, map[string]uint8{"a": 1, "b": 1, "v": 1}) {
		t.Fatalf("b reads %v once allowed; want every replica active", active)
	}
	if reads, readsB := a.requests(fakeReplicaRead), b.requests(fakeReplicaRead); reads != 4 || readsB != 3 {
		t.Errorf("a counted %d replica reads and b %d; want the 4 and 3 this test sent", reads, readsB)
	}
}

func TestFakeKeeperDownRefusesEveryReplicatedInsert(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	if answer := fakePost(a, contractInsert(fakeBus, 0, 0), fakeBody(fakeBus, testMessages("m-1")...)); answer.status != http.StatusOK {
		t.Fatalf("a plain insert with Keeper up: %d %q; want 200", answer.status, answer.body)
	}
	c.keeperDown()
	for _, r := range []*fakeReplica{a, b} {
		for _, quorum := range []int{0, 2} {
			for _, table := range []string{fakeBus, fakeGaps, fakeMarks} {
				body := map[string]string{fakeBus: fakeBody(fakeBus, testMessages("m-2")...), fakeGaps: fakeBody(fakeGaps, testGap(1, 2).row()), fakeMarks: fakeBody(fakeMarks, testMark("w", 1, 1, fakeTestTime).row())}[table]
				if answer := fakePost(r, contractInsert(table, quorum, time.Second), body); answer.code != 242 {
					t.Errorf("insert into %s on %s at quorum %d with Keeper down: Code %d %q; want 242", table, r.name, quorum, answer.code, answer.body)
				}
			}
		}
		if _, expired := activeOn(t, r); expired != 1 {
			t.Errorf("%s reads is_session_expired %d with Keeper down; want 1", r.name, expired)
		}
	}
	c.keeperUp()
	if raws, rawsB, gaps, marks := heldRaws(a), heldRaws(b), heldGaps(a), heldMarks(a); !slices.Equal(raws, []string{"m-1"}) || !slices.Equal(rawsB, []string{"m-1"}) || len(gaps) != 0 || len(marks) != 0 {
		t.Fatalf("after Keeper's outage a holds %v %v %v and b %v; want m-1 alone", raws, gaps, marks, rawsB)
	}
	if answer := fakePost(a, contractInsert(fakeBus, 2, 5*time.Second), fakeBody(fakeBus, testMessages("m-2")...)); answer.status != http.StatusOK {
		t.Fatalf("a quorum insert once Keeper is back: %d %q; want 200", answer.status, answer.body)
	}
}

func TestFakeRestorePoints(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	insert := func(table string, rows ...fakeRow) {
		t.Helper()
		if answer := fakePost(a, contractInsert(table, 2, 5*time.Second), fakeBody(table, rows...)); answer.status != http.StatusOK {
			t.Fatalf("insert into %s: %d %q", table, answer.status, answer.body)
		}
	}
	insert(fakeBus, testMessages("m-1")...)
	insert(fakeGaps, testGap(1, 1).row())
	insert(fakeMarks, testMark("w", 1, 1, fakeTestTime).row())
	saved := a.backup()
	insert(fakeBus, testMessages("m-2")...)
	insert(fakeGaps, testGap(2, 2).row())
	insert(fakeMarks, testMark("w", 2, 2, fakeTestTime).row())
	want := func(table string, held func(*fakeReplica) []string, rows ...string) {
		t.Helper()
		for _, r := range []*fakeReplica{a, b} {
			if got := held(r); !slices.Equal(got, rows) {
				t.Errorf("%s on %s holds %v; want %v", table, r.name, got, rows)
			}
		}
	}
	both := func() {
		t.Helper()
		want(fakeBus, heldRaws, "m-1", "m-2")
		want(fakeGaps, heldGaps, testGap(1, 1).key(), testGap(2, 2).key())
		want(fakeMarks, heldMarks, "w/1/1", "w/2/2")
	}
	both()
	c.restore(saved, fakeBus)
	want(fakeBus, heldRaws, "m-1")
	want(fakeItems, heldItems, "m-1", "m-2")
	want(fakeGaps, heldGaps, testGap(1, 1).key(), testGap(2, 2).key())
	want(fakeMarks, heldMarks, "w/1/1", "w/2/2")
	insert(fakeBus, testMessages("m-2")...)
	c.restore(saved, fakeGaps)
	want(fakeGaps, heldGaps, testGap(1, 1).key())
	want(fakeBus, heldRaws, "m-1", "m-2")
	want(fakeMarks, heldMarks, "w/1/1", "w/2/2")
	insert(fakeGaps, testGap(2, 2).row())
	c.restore(saved, fakeMarks)
	want(fakeMarks, heldMarks, "w/1/1")
	want(fakeGaps, heldGaps, testGap(1, 1).key(), testGap(2, 2).key())
	want(fakeBus, heldRaws, "m-1", "m-2")
	insert(fakeMarks, testMark("w", 2, 2, fakeTestTime).row())
	both()
	c.restore(saved)
	want(fakeBus, heldRaws, "m-1")
	want(fakeItems, heldItems, "m-1")
	want(fakeGaps, heldGaps, testGap(1, 1).key())
	want(fakeMarks, heldMarks, "w/1/1")
}

func TestFakeBlockHistoryDeduplicatesUnlessDisabled(t *testing.T) {
	c := newFakeCluster(t)
	a := c.replica("a")
	deduplicating := contractInsert(fakeGaps, 0, 0)
	deduplicating.Del("deduplicate_insert")
	body := fakeBody(fakeGaps, testGap(1, 4).row())
	saved := a.backup()
	if answer := fakePost(a, deduplicating, body); answer.status != http.StatusOK || len(heldGaps(a)) != 1 {
		t.Fatalf("first insert: %d %q, a holds %v", answer.status, answer.body, heldGaps(a))
	}
	c.restoreKeepingBlockHistory(saved, fakeGaps)
	if answer := fakePost(a, deduplicating, body); answer.status != http.StatusOK || len(heldGaps(a)) != 0 {
		t.Fatalf("the same insert after a rollback that keeps Keeper's history: %d, a holds %v; want 200 and the row dropped", answer.status, heldGaps(a))
	}
	if inserts := c.inserts(fakeGaps); !inserts[1].Deduplicated || inserts[1].Stored {
		t.Fatalf("insert log %+v; want the second insert deduplicated", inserts)
	}
	// Control: deduplicate_insert=disable stores the row over the same history.
	if answer := fakePost(a, contractInsert(fakeGaps, 0, 0), body); answer.status != http.StatusOK || len(heldGaps(a)) != 1 {
		t.Fatalf("the same insert with deduplicate_insert=disable: %d, a holds %v; want the row", answer.status, heldGaps(a))
	}
	c.restore(saved, fakeGaps)
	if answer := fakePost(a, deduplicating, body); answer.status != http.StatusOK || len(heldGaps(a)) != 1 {
		t.Fatalf("the same insert after a restore that drops the history: %d, a holds %v; want the row", answer.status, heldGaps(a))
	}
}

func TestFakeOptimizeFinalAppliesTheMarksTTL(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	for _, form := range []string{"shortened", "production"} {
		t.Run(form, func(t *testing.T) {
			c := newFakeCluster(t)
			a, b := c.replica("a"), c.replica("b")
			if form == "shortened" {
				c.setMarksTTL(time.Hour)
			}
			a.seed(fakeMarks, testMark("w", 1, 1, now.Add(-2*time.Hour)).row(), testMark("w", 2, 2, now).row())
			if answer := marksAt(a, fakeTestKey, 1, 2); strings.Count(answer.body, "\n") != 2 {
				t.Fatalf("marks read before the merge: %q; want both marks, since only a merge applies the TTL", answer.body)
			}
			a.optimizeFinal(fakeMarks)
			want := []string{"w/2/2"}
			if form == "production" {
				want = []string{"w/1/1", "w/2/2"}
			}
			for _, r := range []*fakeReplica{a, b} {
				if marks := heldMarks(r); !slices.Equal(marks, want) {
					t.Errorf("after OPTIMIZE FINAL %s holds %v; want %v", r.name, marks, want)
				}
				if answer := marksAt(r, fakeTestKey, 1, 2); strings.Count(answer.body, "\n") != len(want) {
					t.Errorf("marks read on %s after the merge: %q; want %d marks", r.name, answer.body, len(want))
				}
			}
		})
	}
}

func TestFakeMergeCollapsesBySortingKey(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	at := time.Now().UTC().Truncate(time.Millisecond)
	a.seed(fakeMarks, testMark("1", 5, 5, at).row())
	a.seed(fakeMarks, testMark("1", 5, 9, at).row())
	a.seed(fakeMarks, testMark("2", 5, 7, at).row())
	if answer := marksAt(b, fakeTestKey, 5); strings.Count(answer.body, "\n") != 3 {
		t.Fatalf("marks read before the merge: %q; want every row, unmerged", answer.body)
	}
	if marks := heldMarks(b); !slices.Equal(marks, []string{"1/5/9", "2/5/7"}) {
		t.Fatalf("FINAL on b holds %v; want writer 1's later mark and writer 2's", marks)
	}
	a.optimizeFinal(fakeMarks)
	if answer := marksAt(b, fakeTestKey, 5); strings.Count(answer.body, "\n") != 2 || !strings.Contains(answer.body, `"seen":"9"`) || strings.Contains(answer.body, `"seen":"5"`) {
		t.Fatalf("marks read after the merge: %q; want one row per sorting key, the later seen 9", answer.body)
	}
}

func TestFakeFetchFailpointHoldsOnePart(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	b.down()
	for _, raw := range []string{"m-1", "m-2", "m-3"} {
		if answer := fakePost(a, contractInsert(fakeBus, 0, 0), fakeBody(fakeBus, testMessages(raw)...)); answer.status != http.StatusOK {
			t.Fatalf("plain insert of %s: %d %q", raw, answer.status, answer.body)
		}
	}
	blocks := c.busBlocks("m-2")
	if len(blocks) != 1 {
		t.Fatalf("m-2 is in the bus blocks %v; want one", blocks)
	}
	b.blockFetch(fakeBus, blocks...)
	b.up()
	if raws, rawsA := heldRaws(b), heldRaws(a); !slices.Equal(raws, []string{"m-1", "m-3"}) || !slices.Equal(rawsA, []string{"m-1", "m-2", "m-3"}) {
		t.Fatalf("with m-2's fetch failing, b holds %v and a %v; want b without m-2", raws, rawsA)
	}
	b.unblockFetch(fakeBus, blocks...)
	if raws := heldRaws(b); !slices.Equal(raws, []string{"m-1", "m-2", "m-3"}) {
		t.Fatalf("with the failpoint off, b holds %v; want every message", raws)
	}
}

func TestFakeTakesPlainInsertsWithFetchesStopped(t *testing.T) {
	c := newFakeCluster(t)
	a, b := c.replica("a"), c.replica("b")
	b.stopFetches()
	if answer := fakePost(b, contractInsert(fakeBus, 0, 0), fakeBody(fakeBus, testMessages("m-1")...)); answer.status != http.StatusOK {
		t.Fatalf("plain insert on b with its fetches stopped: %d %q; want 200", answer.status, answer.body)
	}
	if answer := fakePost(a, contractInsert(fakeBus, 0, 0), fakeBody(fakeBus, testMessages("m-2")...)); answer.status != http.StatusOK {
		t.Fatalf("plain insert on a: %d %q", answer.status, answer.body)
	}
	if raws, rawsA := heldRaws(b), heldRaws(a); !slices.Equal(raws, []string{"m-1"}) || !slices.Equal(rawsA, []string{"m-1", "m-2"}) {
		t.Fatalf("b holds %v and a %v; want b to hold its own insert alone and a both", raws, rawsA)
	}
	b.startFetches()
	if raws := heldRaws(b); !slices.Equal(raws, []string{"m-1", "m-2"}) {
		t.Fatalf("b holds %v once it fetches; want both", raws)
	}
	b.refuseInserts(fakeBus)
	if answer := fakePost(b, contractInsert(fakeBus, 0, 0), fakeBody(fakeBus, testMessages("m-3")...)); answer.code != 252 {
		t.Fatalf("an insert b refuses: Code %d %q; want 252", answer.code, answer.body)
	}
	if answer := fakePost(b, contractInsert(fakeGaps, 0, 0), fakeBody(fakeGaps, testGap(1, 2).row())); answer.status != http.StatusOK {
		t.Fatalf("a gaps insert while b refuses bus inserts: %d %q; want 200", answer.status, answer.body)
	}
	b.takeInserts(fakeBus)
	if answer := fakePost(b, contractInsert(fakeBus, 0, 0), fakeBody(fakeBus, testMessages("m-3")...)); answer.status != http.StatusOK {
		t.Fatalf("an insert once b takes them again: %d %q; want 200", answer.status, answer.body)
	}
}

func TestFakeIdentityAndLookups(t *testing.T) {
	c := newFakeCluster(t)
	a := c.replica("a")
	if answer := fakePost(a, nil, fakeIdentifyStatement); answer.body != "a\n" || answer.display != "a.fake" {
		t.Fatalf("identify: %q as %q; want a as a.fake", answer.body, answer.display)
	}
	a.answerAs("other.fake")
	if answer := fakePost(a, nil, fakeIdentifyStatement); answer.display != "other.fake" {
		t.Fatalf("display after answerAs: %q; want other.fake", answer.display)
	}
	rows := testMessages("m-1", "m-2")
	a.seed(fakeBus, rows...)
	held := contractKey(rows[0].textOf("subject"), rows[0].timeOf("published_at"), rows[0].textOf("raw"))
	lookup := url.Values{"param_name": {bus.Stream}, "param_keys": {fmt.Sprintf("['%s','missing']", held)}}
	if answer := fakePost(a, lookup, fakeBusLookupStatement); answer.body != fmt.Sprintf("{\"message_key\":%q}\n", held) {
		t.Fatalf("bus lookup: %q; want the one held key", answer.body)
	}
	other := url.Values{"param_name": {"OTHER"}, "param_keys": {fmt.Sprintf("['%s']", held)}}
	if answer := fakePost(a, other, fakeBusLookupStatement); answer.body != "" {
		t.Fatalf("bus lookup under another stream: %q; want nothing", answer.body)
	}
	a.seed(fakeGaps, fakeGap{Stream: "S@1", First: 3, Last: 4, FoundAt: fakeTestTime, Reason: "it's restored; count unknown"}.row())
	gapLookup := url.Values{"param_rows": {`[('S@1',3,4,'it\'s restored; count unknown'),('S@1',3,5,'x')]`}}
	if answer := fakePost(a, gapLookup, fakeGapLookupStatement); answer.body != `{"stream":"S@1","first_seq":"3","last_seq":"4","reason":"it's restored; count unknown"}`+"\n" {
		t.Fatalf("gap lookup: %q; want the one held gap", answer.body)
	}
	a.seed(fakeMarks, testMark("w", 7, 9, fakeTestTime).row(), fakeMark{Stream: "ENVOY_CI_EVENTS@2", At: fakeTestTime, Created: fakeTestTime}.row())
	wantMark := fmt.Sprintf(`{"stream":%q,"filters":"notifications.legion.>","through":"7","through_key":"key-7","created":"2026-12-15 10:00:00.000000000","seen":"9","seen_key":"key-9","canaries":["c-1"],"prev_canaries":[],"writer":"w","at":"2026-12-15 10:00:00.000"}`+"\n", fakeTestKey)
	key := url.Values{"param_key": {fakeTestKey}}
	reads := []struct {
		name, statement string
		params          url.Values
		want            string
	}{
		{"walk page", fakeThroughsStatement, key, "7\tkey-7\t2026-12-15 10:00:00.000000000\n"},
		{"walk page below 7", fakeThroughsBelowStatement, url.Values{"param_key": {fakeTestKey}, "param_below": {"7"}}, ""},
		{"walk page below 8", fakeThroughsBelowStatement, url.Values{"param_key": {fakeTestKey}, "param_below": {"8"}}, "7\tkey-7\t2026-12-15 10:00:00.000000000\n"},
		{"marks of a walk page", fakeMarksAtStatement, url.Values{"param_key": {fakeTestKey}, "param_throughs": {"[6,7]"}}, wantMark},
		{"newest mark", fakeNewestMarkStatement, key, wantMark},
		{"newer seen, before the mark", fakeNewerSeenStatement, url.Values{"param_key": {fakeTestKey}, "param_at": {"2026-12-15 09:59:59.999"}}, wantMark},
		{"newer seen, at the mark", fakeNewerSeenStatement, url.Values{"param_key": {fakeTestKey}, "param_at": {"2026-12-15 10:00:00.000"}}, ""},
		{"keys", fakeKeysStatement, url.Values{"param_prefix": {bus.Stream + "@"}}, fmt.Sprintf(`{"stream":%q,"seen":"9","seen_key":"key-9"}`+"\n", fakeTestKey)},
	}
	for _, read := range reads {
		if answer := fakePost(a, read.params, read.statement); answer.status != http.StatusOK || answer.body != read.want {
			t.Errorf("%s: %d\n%s\nwant\n%s", read.name, answer.status, answer.body, read.want)
		}
	}
	if a.requests(fakeBusLookup) != 2 || a.requests(fakeGapLookup) != 1 || a.requests(fakeMarksRead) != len(reads) || a.requests(fakeThroughsRead) != 3 || a.requests(fakeNewerSeenRead) != 2 || a.requests(fakeIdentify) != 2 {
		t.Errorf("request counts: bus %d, gap %d, marks %d, walk pages %d, newer seen %d, identify %d", a.requests(fakeBusLookup), a.requests(fakeGapLookup), a.requests(fakeMarksRead), a.requests(fakeThroughsRead), a.requests(fakeNewerSeenRead), a.requests(fakeIdentify))
	}
}

func TestFakeFlagsRequestsOutsideTheContract(t *testing.T) {
	recorder := &errorRecorder{TB: t}
	c := newFakeCluster(recorder)
	a := c.replica("a")
	keys := make([]string, fakeLookupLimit+1)
	for i := range keys {
		keys[i] = fmt.Sprintf("'k%d'", i)
	}
	lookup := func(keys []string) url.Values {
		return url.Values{"param_name": {"S"}, "param_keys": {"[" + strings.Join(keys, ",") + "]"}}
	}
	key := url.Values{"param_key": {"S@1"}}
	busRow := fakeBody(fakeBus, testMessages("m-1")...)
	auto := contractInsert(fakeBus, 2, time.Second)
	auto.Set("insert_quorum", "auto")
	cases := []struct {
		name   string
		params url.Values
		body   string
	}{
		{"identify with a trailing newline", nil, fakeIdentifyStatement + "\n"},
		{"replica read with a doubled space", nil, strings.Replace(fakeReplicaReadStatement, " FROM", "  FROM", 1)},
		{"marks read of other columns", key, "SELECT * FROM events.writer_marks WHERE stream = {key:String} ORDER BY at DESC LIMIT 1 FORMAT JSONEachRow"},
		{"marks read with an undeclared parameter", url.Values{"param_key": {"S@1"}, "param_extra": {"1"}}, fakeNewestMarkStatement},
		{"marks read with a literal key", nil, strings.Replace(fakeNewestMarkStatement, "{key:String}", "'S@1'", 1)},
		{"keys read of a bare stream name", url.Values{"param_prefix": {"S"}}, fakeKeysStatement},
		{"keys read with unqualified columns", url.Values{"param_prefix": {"S@"}}, strings.ReplaceAll(fakeKeysStatement, "m.", "")},
		{"bus lookup of 513 keys", lookup(keys), fakeBusLookupStatement},
		{"bus lookup with no key", lookup(nil), fakeBusLookupStatement},
		{"insert into bus_items", contractInsert(fakeItems, 0, 0), busRow},
		{"bus row with message_key", contractInsert(fakeBus, 0, 0), strings.Replace(busRow, `"raw"`, `"message_key":"k","raw"`, 1)},
		{"bus row without written_at", contractInsert(fakeBus, 0, 0), strings.Replace(busRow, `"written_at"`, `"other_at"`, 1)},
		{"gap row with a time in another layout", contractInsert(fakeGaps, 0, 0), strings.Replace(fakeBody(fakeGaps, testGap(1, 2).row()), "2026-12-15 10:00:00", "2026-12-15T10:00:00", 1)},
		{"insert_quorum auto", auto, busRow},
	}
	// Control: every request of the contract raises nothing on the same recorder.
	reads := []struct {
		params    url.Values
		statement string
	}{
		{nil, fakeIdentifyStatement},
		{nil, fakeReplicaReadStatement},
		{key, fakeThroughsStatement},
		{key, fakeNewestMarkStatement},
		{url.Values{"param_prefix": {"S@"}}, fakeKeysStatement},
		{lookup(keys[:fakeLookupLimit]), fakeBusLookupStatement},
	}
	for _, read := range reads {
		if answer := fakePost(a, read.params, read.statement); answer.status != http.StatusOK {
			t.Fatalf("contract statement %.80q: %d %q", read.statement, answer.status, answer.body)
		}
	}
	gapRow := fakeBody(fakeGaps, testGap(1, 2).row())
	nanos := strings.Replace(gapRow, "10:00:00.000", "10:00:00.000000000", 1)
	for _, insert := range []struct{ table, body string }{{fakeBus, busRow}, {fakeGaps, gapRow}, {fakeGaps, nanos}} {
		if answer := fakePost(a, contractInsert(insert.table, 0, 0), insert.body); answer.status != http.StatusOK {
			t.Fatalf("contract insert %q: %d %q", insert.body, answer.status, answer.body)
		}
	}
	if errors := recorder.take(); len(errors) != 0 {
		t.Fatalf("contract requests raised %v; want none", errors)
	}
	for _, tc := range cases {
		answer := fakePost(a, tc.params, tc.body)
		if errors := recorder.take(); answer.status != http.StatusBadRequest || len(errors) != 1 {
			t.Errorf("%s: %d %q, reported %v; want 400 and one reported defect", tc.name, answer.status, answer.body, errors)
		}
	}
}

func TestFakeTablesAreTheLiveSchema(t *testing.T) {
	data, err := os.ReadFile("testdata/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	live := map[string]*fakeTable{}
	for _, statement := range strings.Split(string(data), ";") {
		name, found := strings.CutPrefix(fakeNormalDDL(statement), "CREATE TABLE IF NOT EXISTS events.")
		if name, _, _ = strings.Cut(name, " "); !found || !slices.Contains(fakeTableNames, name) {
			continue
		}
		table, err := parseFakeDDL(statement)
		if err != nil {
			t.Errorf("the fakes cannot model events.%s of testdata/schema.sql: %v", name, err)
			continue
		}
		live[name] = table
	}
	for _, name := range fakeTableNames {
		if !reflect.DeepEqual(live[name], fakeSchema[name]) {
			t.Errorf("events.%s: testdata/schema.sql reads as %+v and the fakes' statement as %+v", name, live[name], fakeSchema[name])
		}
	}
	// Control: the comparison sees a changed TTL.
	changed, err := parseFakeDDL(strings.Replace(fakeMarksDDL, "INTERVAL 30 DAY", "INTERVAL 7 DAY", 1))
	if err != nil || reflect.DeepEqual(changed, fakeSchema[fakeMarks]) {
		t.Fatalf("a marks statement with a 7-day TTL parsed as %+v, %v; want it to differ from the fakes'", changed, err)
	}
}

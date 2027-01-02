package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const joinedSettle = 10 * time.Second

type joinedRead struct {
	Method string
	Path   string
	Query  url.Values
	Person bool
	At     time.Time
	Done   time.Time
}

func (read joinedRead) String() string {
	if len(read.Query) == 0 {
		return read.Method + " " + read.Path
	}
	return read.Method + " " + read.Path + "?" + read.Query.Encode()
}

type joinedRule struct {
	match func(*http.Request) bool
	left  int
	serve func(w http.ResponseWriter, req *http.Request)
}

type joinedDispatch struct {
	t       *testing.T
	forward *httputil.ReverseProxy
	server  *httptest.Server
	mu      sync.Mutex
	reads   []joinedRead
	rules   []*joinedRule
}

func newJoinedDispatch(t *testing.T) *joinedDispatch {
	t.Helper()
	d := &joinedDispatch{t: t}
	d.server = httptest.NewServer(d)
	t.Cleanup(d.server.Close)
	return d
}

func (d *joinedDispatch) serve(base string) {
	d.t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		d.t.Fatalf("parse the scratch Dispatch address %s: %v", base, err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.forward = httputil.NewSingleHostReverseProxy(target)
}

func (d *joinedDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	d.mu.Lock()
	forward := d.forward
	person := req.Header.Get("X-Dispatch-User") != ""
	d.reads = append(d.reads, joinedRead{Method: req.Method, Path: req.URL.Path, Query: req.URL.Query(), Person: person, At: time.Now()})
	place := len(d.reads) - 1
	var rule *joinedRule
	for _, candidate := range d.rules {
		if !person && candidate.left != 0 && candidate.match(req) {
			rule = candidate
			if rule.left > 0 {
				rule.left--
			}
			break
		}
	}
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.reads[place].Done = time.Now()
		d.mu.Unlock()
	}()
	if forward == nil {
		http.Error(w, "the scratch Dispatch has not started", http.StatusServiceUnavailable)
		return
	}
	if rule == nil {
		forward.ServeHTTP(w, req)
		return
	}
	rule.serve(w, req)
}

func (d *joinedDispatch) add(times int, match func(*http.Request) bool, serve func(http.ResponseWriter, *http.Request)) *joinedRule {
	rule := &joinedRule{match: match, left: times, serve: serve}
	d.mu.Lock()
	d.rules = append([]*joinedRule{rule}, d.rules...)
	d.mu.Unlock()
	return rule
}

func (d *joinedDispatch) drop(rule *joinedRule) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.rules = slices.DeleteFunc(d.rules, func(candidate *joinedRule) bool { return candidate == rule })
}

func (d *joinedDispatch) hold(match func(*http.Request) bool) (entered <-chan struct{}, release func()) {
	reached, let := make(chan struct{}, 64), make(chan struct{})
	var rule *joinedRule
	rule = d.add(-1, match, func(w http.ResponseWriter, req *http.Request) {
		select {
		case reached <- struct{}{}:
		default:
		}
		select {
		case <-let:
		case <-req.Context().Done():
			return
		}
		d.forward.ServeHTTP(w, req)
	})
	release = sync.OnceFunc(func() {
		d.drop(rule)
		close(let)
	})
	d.t.Cleanup(release)
	return reached, release
}

func (d *joinedDispatch) fail(times int, match func(*http.Request) bool) *joinedRule {
	return d.add(times, match, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"UNAVAILABLE","message":"the test's Dispatch read failed"}}`))
	})
}

func (d *joinedDispatch) rewrite(match func(*http.Request) bool, edit func([]byte) []byte) *joinedRule {
	return d.add(-1, match, func(w http.ResponseWriter, req *http.Request) {
		recorded, plain := httptest.NewRecorder(), req.Clone(req.Context())
		plain.Header.Del("Accept-Encoding")
		d.forward.ServeHTTP(recorded, plain)
		body := recorded.Body.Bytes()
		if recorded.Code == http.StatusOK {
			body = edit(body)
		}
		for key, values := range recorded.Header() {
			if key == "Content-Length" {
				continue
			}
			w.Header()[key] = values
		}
		w.WriteHeader(recorded.Code)
		_, _ = w.Write(body)
	})
}

func (d *joinedDispatch) readsOf(match func(joinedRead) bool) []joinedRead {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(d.reads), func(read joinedRead) bool { return read.Person || !match(read) })
}

func joinedEventPath(issue string) string { return "/api/v2/issues/" + issue + "/events" }

func joinedIDRead(issue string, id int64) func(*http.Request) bool {
	return func(req *http.Request) bool {
		return req.Method == http.MethodGet && req.URL.Path == joinedEventPath(issue) && req.URL.Query().Get("ids") == strconv.FormatInt(id, 10)
	}
}

func joinedHistoryRead(issue string) func(*http.Request) bool {
	return func(req *http.Request) bool {
		return req.Method == http.MethodGet && req.URL.Path == joinedEventPath(issue) && !req.URL.Query().Has("ids")
	}
}

func joinedSnapshotRead(issue string) func(*http.Request) bool {
	return func(req *http.Request) bool {
		return req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+issue+"/workflow"
	}
}

func (d *joinedDispatch) idReads(issue string, id int64) []joinedRead {
	value := strconv.FormatInt(id, 10)
	return d.readsOf(func(read joinedRead) bool {
		return read.Method == http.MethodGet && (issue == "" || read.Path == joinedEventPath(issue)) &&
			strings.HasSuffix(read.Path, "/events") && read.Query.Get("ids") == value
	})
}

func (d *joinedDispatch) readsOn(match func(*http.Request) bool) []joinedRead {
	return d.readsOf(func(read joinedRead) bool {
		return match(&http.Request{Method: read.Method, URL: &url.URL{Path: read.Path, RawQuery: read.Query.Encode()}})
	})
}

func joinedDecode(body []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	return decoder.Decode(into)
}

func joinedSnapshotAt(revision int64) func([]byte) []byte {
	return func(body []byte) []byte {
		var snapshot map[string]any
		if joinedDecode(body, &snapshot) != nil {
			return body
		}
		if shown, err := snapshot["revision"].(json.Number).Int64(); err == nil && shown > revision {
			snapshot["revision"] = revision
		}
		kept, err := json.Marshal(snapshot)
		if err != nil {
			return body
		}
		return kept
	}
}

func joinedWithoutEvent(id int64) func([]byte) []byte {
	return func(body []byte) []byte {
		var page map[string]json.RawMessage
		var events []map[string]any
		if joinedDecode(body, &page) != nil || joinedDecode(page["items"], &events) != nil {
			return body
		}
		events = slices.DeleteFunc(events, func(event map[string]any) bool { return fmt.Sprint(event["id"]) == strconv.FormatInt(id, 10) })
		if events == nil {
			events = []map[string]any{}
		}
		items, err := json.Marshal(events)
		if err != nil {
			return body
		}
		page["items"] = items
		kept, err := json.Marshal(page)
		if err != nil {
			return body
		}
		return kept
	}
}

type joinedAcks struct {
	project string
	mu      sync.Mutex
	acks    map[string]map[uint64][]string
}

func newJoinedAcks(t *testing.T, js jetstream.JetStream) *joinedAcks {
	t.Helper()
	a := &joinedAcks{acks: map[string]map[uint64][]string{}}
	answers, err := js.Conn().Subscribe("$JS.ACK.ENVOY_NOTIFICATIONS.>", func(msg *nats.Msg) {
		tokens := strings.Split(msg.Subject, ".")
		at := 3
		if len(tokens) >= 11 {
			at = 5
		}
		if len(tokens) < 9 {
			return
		}
		seq, err := strconv.ParseUint(tokens[at+2], 10, 64)
		if err != nil {
			return
		}
		consumer := tokens[at]
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.acks[consumer] == nil {
			a.acks[consumer] = map[uint64][]string{}
		}
		a.acks[consumer][seq] = append(a.acks[consumer][seq], string(msg.Data))
	})
	if err != nil {
		t.Fatalf("watch the acknowledgements of the notification stream: %v", err)
	}
	t.Cleanup(func() { _ = answers.Unsubscribe() })
	if err := js.Conn().Flush(); err != nil {
		t.Fatalf("watch the acknowledgements of the notification stream: %v", err)
	}
	return a
}

func (a *joinedAcks) of(seq uint64) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.acks["legion-go-"+a.project+"-dispatch"][seq])
}

func (a *joinedAcks) acked(seq uint64) bool {
	return slices.ContainsFunc(a.of(seq), func(answer string) bool { return strings.HasPrefix(answer, "+ACK") })
}

func (a *joinedAcks) returned(seq uint64) int {
	count := 0
	for _, answer := range a.of(seq) {
		if strings.HasPrefix(answer, "-NAK") {
			count++
		}
	}
	return count
}

type joinedEvent map[string]any

func (e joinedEvent) number(field string) int64 {
	value, _ := strconv.ParseInt(fmt.Sprint(e[field]), 10, 64)
	return value
}

func (e joinedEvent) id() int64     { return e.number("id") }
func (e joinedEvent) seq() int64    { return e.number("seq") }
func (e joinedEvent) typ() string   { return fmt.Sprint(e["type"]) }
func (e joinedEvent) issue() string { return fmt.Sprint(e["issue_key"]) }

func (e joinedEvent) payload() map[string]any {
	payload, _ := e["payload"].(map[string]any)
	return payload
}

func (e joinedEvent) copy() joinedEvent {
	raw, err := json.Marshal(e)
	if err != nil {
		panic(err)
	}
	var copied joinedEvent
	if err := joinedDecode(raw, &copied); err != nil {
		panic(err)
	}
	return copied
}

func (e joinedEvent) as(id int64) joinedEvent {
	copied := e.copy()
	copied["id"] = id
	return copied
}

func (e joinedEvent) at(seq int64) joinedEvent {
	copied := e.copy()
	copied["seq"] = seq
	return copied
}

func (e joinedEvent) on(issue string) joinedEvent {
	copied := e.copy()
	copied["issue_key"] = issue
	if payload := copied.payload(); payload != nil {
		if _, ok := payload["key"]; ok {
			payload["key"] = issue
		}
		if _, ok := payload["issue_key"]; ok {
			payload["issue_key"] = issue
		}
	}
	return copied
}

func (e joinedEvent) typed(kind string) joinedEvent {
	copied := e.copy()
	copied["type"] = kind
	return copied
}

func (e joinedEvent) by(actor map[string]any) joinedEvent {
	copied := e.copy()
	copied["actor"] = actor
	if payload := copied.payload(); payload != nil {
		if _, ok := payload["actor"]; ok {
			payload["actor"] = actor
		}
	}
	return copied
}

func (e joinedEvent) with(fields map[string]any) joinedEvent {
	copied := e.copy()
	payload := copied.payload()
	if payload == nil {
		payload = map[string]any{}
		copied["payload"] = payload
	}
	for field, value := range fields {
		payload[field] = value
	}
	return copied
}

func (e joinedEvent) subject() string {
	return "notifications.dispatch.issue." + e.issue() + "." + e.typ()
}

type joinedRig struct {
	*ownerStepsRig
	reads  *joinedDispatch
	acks   *joinedAcks
	x, y   string
	nextID int64
}

func newJoinedRig(t *testing.T, configure ...func(*ownerStepsRig)) *joinedRig {
	t.Helper()
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	acks := newJoinedAcks(t, proof.js)
	reads := newJoinedDispatch(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{env: append([]string{"DISPATCH_SERVER_URL=" + reads.server.URL}, createsStaged...)})
	reads.serve(board.base)
	r := newOwnerStepsRig(t, proof, board, 2, config.Project{}, append([]func(*ownerStepsRig){func(r *ownerStepsRig) {
		r.cfg.DispatchURL = reads.server.URL
		acks.project = r.cfg.Project
	}}, configure...)...)
	j := &joinedRig{ownerStepsRig: r, reads: reads, acks: acks, x: r.issues[0].key, y: r.issues[1].key}
	for _, issue := range []string{j.x, j.y} {
		for _, event := range j.feed(issue) {
			j.nextID = max(j.nextID, event.id())
		}
	}
	j.nextID += 100000
	return j
}

func (j *joinedRig) feed(issue string) []joinedEvent {
	j.t.Helper()
	answer, err := personGet(&http.Client{Timeout: testwait.Remaining(j.t)}, j.dispatch.base, "step-records",
		fmt.Sprintf("/api/v1/issues/%s/events?after=0&limit=200", issue))
	if err != nil {
		j.t.Fatalf("read the events Dispatch stores for %s: %v", issue, err)
	}
	var events []joinedEvent
	if err := joinedDecode(answer, &events); err != nil {
		j.t.Fatalf("decode the events Dispatch stores for %s: %v", issue, err)
	}
	return events
}

func (j *joinedRig) last(issue, kind string) joinedEvent {
	j.t.Helper()
	events := j.feed(issue)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].typ() == kind {
			return events[i]
		}
	}
	j.t.Fatalf("Dispatch stores no %s event for %s", kind, issue)
	return nil
}

func (j *joinedRig) revision(issue string) int64 {
	j.t.Helper()
	events := j.feed(issue)
	return events[len(events)-1].seq()
}

func (j *joinedRig) absentID() int64 {
	j.nextID++
	return j.nextID
}

func (j *joinedRig) nextStoredIDIs(id int64) {
	j.t.Helper()
	conn, err := pgx.Connect(j.t.Context(), j.dispatch.database)
	if err != nil {
		j.t.Fatalf("open the scratch Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(j.t.Context(), `select setval('public.events_id_seq', $1, true)`, id-1); err != nil {
		j.t.Fatalf("set the next event ID Dispatch assigns to %d: %v", id, err)
	}
}

func (j *joinedRig) deliver(e joinedEvent) uint64 {
	j.t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		j.t.Fatalf("encode the event of the notice on %s: %v", e.subject(), err)
	}
	seq, err := putEnvelopeAt(j.js, e.subject(), "dispatch", intake.DispatchEventID(e.id()), string(raw))
	if err != nil {
		j.t.Fatal(err)
	}
	return seq
}

func (j *joinedRig) settled(seq uint64) bool {
	return testwait.Holds(joinedSettle, testwait.Poll, func() bool { return j.acks.acked(seq) })
}

func (j *joinedRig) receipts(issue string, id int64) int {
	j.t.Helper()
	return j.countReceipts(dispatchNoticeSource, dispatchNoticeKey(issue, id))
}

func (j *joinedRig) applied(id int64) int {
	j.t.Helper()
	return j.countReceipts("dispatch", intake.DispatchEventID(id))
}

func (j *joinedRig) countReceipts(source, event string) int {
	j.t.Helper()
	count, err := store.ReadOnly(j.t.Context(), j.st.Pool(), "count the receipts of "+event, func(ctx context.Context, tx pgx.Tx) (int, error) {
		var count int
		err := tx.QueryRow(ctx, `select count(*) from processed_events where source = $1 and event_id = $2`, source, event).Scan(&count)
		return count, err
	})
	if err != nil {
		j.t.Fatal(err)
	}
	return count
}

func (j *joinedRig) recorded(issue string) record.Issue {
	j.t.Helper()
	found, err := store.ReadOnly(j.t.Context(), j.st.Pool(), "read the record of "+issue, func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return j.records.Issue(ctx, tx, issue)
	})
	if err != nil || found == nil {
		j.t.Fatalf("read the daemon's record of %s: %v (found %t)", issue, err, found != nil)
	}
	return *found
}

func (j *joinedRig) warnings(e joinedEvent) []map[string]any {
	j.t.Helper()
	return slices.DeleteFunc(loggedMessages(j.t, j.logs.String(), intake.DispatchEventNotStoredLine), func(line map[string]any) bool {
		return line["subject"] != e.subject() || line["event_id"] != intake.DispatchEventID(e.id())
	})
}

func (j *joinedRig) launches(issue string, role claim.Role) int {
	count := 0
	for _, call := range j.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == role {
			count++
		}
	}
	return count
}

func (j *joinedRig) outboxRows(issue string, kind record.OutboxKind) int {
	j.t.Helper()
	var rows int
	if err := j.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2`, issue, string(kind)).Scan(&rows); err != nil {
		j.t.Fatalf("count the %s rows of %s: %v", kind, issue, err)
	}
	return rows
}

func (j *joinedRig) asDaemon(method, path string, body any, want int) {
	j.t.Helper()
	if status, answer := j.dispatchRequest(method, path, body, "Authorization", "Bearer "+j.dispatch.token); status != want {
		j.t.Fatalf("%s %s as the daemon = %d %s, want %d", method, path, status, answer, want)
	}
}

func (j *joinedRig) specGate(issue string) record.DesignGate {
	j.t.Helper()
	gate, err := store.ReadOnly(j.t.Context(), j.st.Pool(), "read the gates of "+issue, func(ctx context.Context, tx pgx.Tx) (*record.DesignGate, error) {
		gates, err := j.records.GatesOf(ctx, tx, issue)
		return record.SpecGate(gates), err
	})
	if err != nil || gate == nil {
		j.t.Fatalf("read the spec gate of %s: %v (found %t)", issue, err, gate != nil)
	}
	return *gate
}

func (j *joinedRig) stop(issue string) (by, actor string) {
	j.t.Helper()
	type held struct{ by, actor string }
	stop, err := store.ReadOnly(j.t.Context(), j.st.Pool(), "read the stop of "+issue, func(ctx context.Context, tx pgx.Tx) (held, error) {
		by, actor, err := j.records.IssueStop(ctx, tx, issue)
		return held{by, actor}, err
	})
	if err != nil {
		j.t.Fatalf("read the stop of %s: %v", issue, err)
	}
	return stop.by, stop.actor
}

func (j *joinedRig) resumes(issue string) int {
	count := 0
	for _, call := range j.rt.Calls() {
		if call.Method == "Resume" && call.Spec.Issue == issue {
			count++
		}
	}
	return count
}

func (j *joinedRig) ends(issue string) int {
	calls := j.rt.Calls()
	agents := map[claim.Token]bool{}
	for _, call := range calls {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
			agents[call.Spec.Claim] = true
		}
	}
	count := 0
	for _, call := range calls {
		if (call.Method == "Stop" && agents[call.Locator.Claim]) || (call.Method == "Release" && agents[call.Released.Claim]) {
			count++
		}
	}
	return count
}

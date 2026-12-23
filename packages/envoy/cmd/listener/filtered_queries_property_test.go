package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	filteredQueryCases      = 10_000
	filteredQueryLeastCases = 10_000
)

const (
	filteredQueryPool       = 60
	filteredQueryCrowd      = 250
	filteredQueryCrowdCases = 50
	filteredQueryClockStep  = 40 * time.Second
	filteredQueryClockLimit = 45 * time.Minute
)

var (
	filteredQueryProjects = []string{"ACME", "INFRA", "OPS"}
	filteredQueryEvents   = []string{"created", "updated", "comment"}
	filteredQueryRoles    = []string{"legion-acme-acme-1-reviewer", "legion-infra-controller", "lead-reviewer"}
	filteredQueryMachines = []string{"machine-a", "machine-b", "machine-c"}
	filteredQueryWords    = []string{"ACME", "INFRA", "ACME-1", "INFRA-2", "created", "squad-1", "x"}
)

// The filtered queries of the listener's /v1 equal the listener's own subject match over the same
// records, over 10,000 seeded cases. Each case is the registry a seeded walk has reached, a step
// further on than the case before (filteredQueryWalk.step), and a subject. The walk writes interest
// rows of several projects, their topics in both forms and in wildcards, live and stopped; it
// registers sessions and removes registrations, and moves the session registry's clock, so the
// rows' sessions are live, unresponsive, gone or never registered.
//
// In each case GET /v1/interests/?subject= answers, row for row in session id order, every row the
// walk wrote that a scan finds following the subject, each narrowed to the topics the scan finds,
// in their stored spelling and order: a topic follows when one of its forms (contracts.TopicForms)
// matches the subject as given under routing.Match, which is the rule the route narrows by
// (store.MatchingTopics) restated, not called. Each row's last_seen is the session's last
// registration stamp, which the walk records as it registers (filteredQueryWalk.register), and the
// whole list (GET /v1/interests/) holds exactly the rows the walk wrote, each with that last_seen.
// Both are compared as the bytes the route sends against the walk's rows as a route encodes them
// (jsonAnswer), so a case decodes neither interests answer unless it fails. Then GET
// /v1/sessions?ids= for the sessions that answer names, at most listenerwire.MaxSessionQueryIDs of
// them (an answer that names more has its ids drawn from it), with include=unresponsive or without,
// answers the rows of the whole list (GET /v1/sessions, with the same include) whose ids it names,
// in that list's order, each row the same bytes: both sessions answers are read as their rows as
// sent (listedSessionRows), never into a row's fields unless the case fails.
//
// Every write the walk makes is held by the listener's copy before the case reads a route, with no
// wait on its watcher: a row is written to the bucket and read back through
// store.Registry.RefreshAt, which caches the row it reads; a row is removed through
// store.Registry.Remove and a registration written or deleted through the session registry, each
// of which brings the copy up to the bucket before it returns. The cases are drawn from PCG(8474,
// 12), a fixed seed. The test fails when fewer than 10,000 cases ran, and when no case drew its ids
// at the bound. Control: an interests route that matches with no regard to a subject's project
// token finds a counterexample.
//
// A case costs its walk's writes and four route reads: neither interests answer is decoded where it
// matches, each sessions answer is read as its rows and no further, and a removal reads the key
// back with one request (store.Registry.reconcileDeleted) rather than through a consumer. Before
// that, under -race on a loaded dev box, 10,000 cases took 214 s: 94 s of writes (53 s of them
// removals, 9.3 ms each), 84 s reading and decoding the two whole lists, 22 s the two filtered
// answers and 8 s the scan (INFRA-7852).
func TestTheFilteredRoutesEqualTheListenersSubjectMatchOverTenThousandCases(t *testing.T) {
	t.Parallel()
	d, sessionClock := stalledSessionsRig(t)
	interests := adminInterestsHandler(clock.Real(), d.registry, d.sessions, nil, nil, logging.New("test"), productionCheckCounters{}, nil, nil)
	sessions := sessionsHandler(d.registry, d.sessions, nil, nil)
	const seed = 8474
	t.Logf("filtered query seed: PCG(%d, 12)", seed)
	giveUp := untilGiveUp(t)
	writeCtx, cancelWrite := context.WithTimeout(testwait.Context(t), giveUp)
	defer cancelWrite()
	js, err := d.client.Conn.JetStream(nats.MaxWait(giveUp))
	if err != nil {
		t.Fatalf("open the JetStream context with the give-up wait: %v", err)
	}
	bucket, err := js.KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket with the give-up wait: %v", err)
	}
	walk := &filteredQueryWalk{
		t: t, rng: rand.New(rand.NewPCG(seed, 12)), d: d, bucket: bucket, clock: sessionClock,
		writeCtx: writeCtx, rows: map[string]listenerwire.Interest{}, lastSeen: map[string]int64{}, stamp: time.Now().UnixMilli(),
	}
	crowdFrom := filteredQueryCases / 5
	crowdUntil := crowdFrom + filteredQueryCrowdCases
	ran, matched, named, drew := 0, 0, 0, 0
	for c := range filteredQueryCases {
		switch c {
		case crowdFrom:
			walk.crowdIn()
		case crowdUntil:
			walk.crowdOut()
		}
		walk.step()
		subject := walk.subject(c >= crowdFrom && c < crowdUntil)

		path := "/v1/interests/?subject=" + url.QueryEscape(subject)
		want := walk.scan(subject)
		if answered := routeBody(t, interests, path); !bytes.Equal(answered, jsonAnswer(want)) {
			t.Fatalf("case %d: %s", c, rowsApart(t, path, answered, want))
		}
		if whole, held := routeBody(t, interests, "/v1/interests/"), walk.held(); !bytes.Equal(whole, jsonAnswer(held)) {
			t.Fatalf("case %d: the whole list is not the rows the walk wrote: %s", c, rowsApart(t, "/v1/interests/", whole, held))
		}

		if len(want) > 0 {
			matched++
		}
		ids := make([]string, 0, len(want))
		for _, row := range want {
			ids = append(ids, row.SessionID)
		}
		if len(ids) > listenerwire.MaxSessionQueryIDs {
			ids = walk.draw(ids)
			drew++
		}
		include := ""
		if walk.rng.IntN(2) == 0 {
			include = "include=unresponsive"
		}
		path = "/v1/sessions?ids=" + url.QueryEscape(strings.Join(ids, ","))
		listPath := "/v1/sessions"
		if include != "" {
			path += "&" + include
			listPath += "?" + include
		}
		_, answer := listedSessionRows(t, path, routeBody(t, sessions, path))
		listedIDs, listed := listedSessionRows(t, listPath, routeBody(t, sessions, listPath))
		chosen := make(map[string]bool, len(ids))
		for _, id := range ids {
			chosen[id] = true
		}
		wantRows := []json.RawMessage{}
		for i, id := range listedIDs {
			if chosen[id] {
				wantRows = append(wantRows, listed[i])
			}
		}
		if !slices.EqualFunc(answer, wantRows, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
			t.Fatalf("case %d: GET %s answers %d rows, want the %d rows of GET %s it names: %s", c, path, len(answer), len(wantRows), listPath,
				firstRowApart(decodeSessionRows(t, answer), decodeSessionRows(t, wantRows)))
		}
		if len(answer) > 0 {
			named++
		}
		ran++
	}
	if ran < filteredQueryLeastCases {
		t.Fatalf("%d cases ran, want at least %d", ran, filteredQueryLeastCases)
	}
	if drew == 0 {
		t.Fatalf("no case of %d answered more than %d sessions, so no ids query was drawn at the route's bound", ran, listenerwire.MaxSessionQueryIDs)
	}
	t.Logf("%d cases ran: %d answered an interest row, %d listed a session it named, and %d drew their ids at the bound of %d",
		ran, matched, named, drew, listenerwire.MaxSessionQueryIDs)
}

func serveGet(handler http.Handler, path string) *http.Response {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder.Result()
}

func decodeSessionRows(t *testing.T, rows []json.RawMessage) []listenerwire.SessionInfo {
	t.Helper()
	decoded := make([]listenerwire.SessionInfo, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal(row, &decoded[i]); err != nil {
			t.Fatalf("decode a sessions row: %v\n%s", err, row)
		}
	}
	return decoded
}

func routeBody(t *testing.T, handler http.Handler, path string) []byte {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, want %d; body %s", path, recorder.Code, http.StatusOK, recorder.Body.Bytes())
	}
	return recorder.Body.Bytes()
}

func jsonAnswer(value any) []byte {
	recorder := httptest.NewRecorder()
	writeJSON(recorder, http.StatusOK, value)
	return recorder.Body.Bytes()
}

func rowsApart[T any](t *testing.T, path string, body []byte, want []T) string {
	t.Helper()
	var got []T
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode GET %s: %v\n%s", path, err, body)
	}
	return fmt.Sprintf("GET %s answers %d rows, want %d: %s", path, len(got), len(want), firstRowApart(got, want))
}

func listedSessionRows(t *testing.T, path string, body []byte) ([]string, []json.RawMessage) {
	t.Helper()
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		t.Fatalf("decode GET %s: %v\n%s", path, err, body)
	}
	if rows == nil {
		t.Fatalf("GET %s answers null, want a list of rows: %s", path, body)
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		rest, ok := bytes.CutPrefix(row, []byte(`{"session_id":"`))
		end := bytes.IndexByte(rest, '"')
		if !ok || end < 0 {
			t.Fatalf("GET %s answers row %d with no session_id first: %s", path, i, row)
		}
		ids[i] = string(rest[:end])
	}
	return ids, rows
}

func firstRowApart[T any](got, want []T) string {
	for i := range max(len(got), len(want)) {
		var gotRow, wantRow any = "no row", "no row"
		if i < len(got) {
			gotRow = got[i]
		}
		if i < len(want) {
			wantRow = want[i]
		}
		if !reflect.DeepEqual(gotRow, wantRow) {
			return fmt.Sprintf("row %d is %+v, want %+v", i, gotRow, wantRow)
		}
	}
	return "the rows are the same"
}

type filteredQueryWalk struct {
	t        *testing.T
	rng      *rand.Rand
	d        *listenerDeps
	bucket   nats.KeyValue
	clock    *stateClock
	writeCtx context.Context
	advanced time.Duration
	rows     map[string]listenerwire.Interest
	lastSeen map[string]int64
	stamp    int64
}

func (w *filteredQueryWalk) pick(words []string) string {
	return words[w.rng.IntN(len(words))]
}

func (w *filteredQueryWalk) poolSession() string {
	return fmt.Sprintf("ses_fq_%02d", w.rng.IntN(filteredQueryPool))
}

func (w *filteredQueryWalk) issueKey(project string) string {
	return project + "-" + strconv.Itoa(1+w.rng.IntN(3))
}

func (w *filteredQueryWalk) form(topic string) string {
	return w.pick(contracts.TopicForms(topic))
}

func (w *filteredQueryWalk) topic() string {
	project := w.pick(filteredQueryProjects)
	switch w.rng.IntN(9) {
	case 0:
		return w.form(contracts.DispatchIssueSubject(project, w.issueKey(project), w.pick(filteredQueryEvents)))
	case 1:
		return w.form(contracts.DispatchIssueTopicPrefix + project + "." + w.issueKey(project) + "." + w.pick([]string{"*", ">"}))
	case 2:
		return contracts.DispatchIssueTopicPrefix + project + ".>"
	case 3:
		return contracts.DispatchIssueTopicPrefix + "*.*." + w.pick(filteredQueryEvents)
	case 4:
		return w.form(contracts.AgentSubject(project, w.poolSession()))
	case 5:
		return w.form(contracts.RoleSubject(project, w.pick(filteredQueryRoles)))
	case 6:
		return w.pick([]string{"notifications.team.squad-1", "notifications.team.squad-2", "notifications.team.*", "notifications.team.>"})
	case 7:
		return w.pick([]string{"notifications.>", "notifications.dispatch.>"})
	default:
		return "notifications.github.acme." + w.pick([]string{"pub", "two"}) + ".>"
	}
}

func (w *filteredQueryWalk) row(sessionID string) listenerwire.Interest {
	w.stamp++
	item := listenerwire.Interest{SessionID: sessionID, Dir: "/fq/" + sessionID, UpdatedAt: w.stamp}
	if w.rng.IntN(4) == 0 {
		item.Stopped = true
	} else {
		item.MachineID = w.pick(filteredQueryMachines)
	}
	for range 1 + w.rng.IntN(4) {
		if topic := w.topic(); !slices.Contains(item.Topics, topic) {
			item.Topics = append(item.Topics, topic)
		}
	}
	return item
}

func (w *filteredQueryWalk) put(item listenerwire.Interest) {
	w.t.Helper()
	raw, err := json.Marshal(item)
	if err != nil {
		w.t.Fatalf("encode %s's interest row: %v", item.SessionID, err)
	}
	if _, err := w.bucket.Put(item.SessionID, raw); err != nil {
		w.t.Fatalf("store %s's interest row: %v", item.SessionID, err)
	}
	read, _, err := w.d.registry.RefreshAt(testwait.Context(w.t), item.SessionID)
	if err != nil || !reflect.DeepEqual(read.Wire(), item) {
		w.t.Fatalf("the store reads %s's interest row back as %+v (%v), want the row written %+v", item.SessionID, read.Wire(), err, item)
	}
	w.rows[item.SessionID] = item
}

func (w *filteredQueryWalk) remove(sessionID string) {
	w.t.Helper()
	if _, err := w.d.registry.Remove(testwait.Context(w.t), sessionID, nil, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		w.t.Fatalf("remove %s's interest row: %v", sessionID, err)
	}
	if _, cached := w.d.registry.Cached(sessionID); cached {
		w.t.Fatalf("the store still holds %s's interest row after its removal", sessionID)
	}
	delete(w.rows, sessionID)
}

func (w *filteredQueryWalk) register(sessionID string) {
	w.t.Helper()
	entry := session.SessionEntry{MachineID: "test-machine", Dir: "/fq/" + sessionID, Title: w.pick([]string{"writer", "reviewer"})}
	if _, _, err := w.d.sessions.PutWithin(w.writeCtx, sessionID, entry, nil); err != nil {
		w.t.Fatalf("register %s: %v", sessionID, err)
	}
	w.lastSeen[sessionID] = w.clock.Now().UnixMilli()
}

func (w *filteredQueryWalk) step() {
	w.t.Helper()
	for range 1 + w.rng.IntN(3) {
		sessionID := w.poolSession()
		if _, held := w.rows[sessionID]; held && w.rng.IntN(5) < 2 {
			w.remove(sessionID)
		} else {
			w.put(w.row(sessionID))
		}
	}
	if w.rng.IntN(3) == 0 {
		w.register(w.poolSession())
	}
	if w.rng.IntN(20) == 0 {
		sessionID := w.poolSession()
		if err := w.d.sessions.Delete(testwait.Context(w.t), sessionID); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
			w.t.Fatalf("remove %s's registration: %v", sessionID, err)
		}
	}
	if w.rng.IntN(120) == 0 && w.advanced+filteredQueryClockStep <= filteredQueryClockLimit {
		w.clock.advance(filteredQueryClockStep)
		w.advanced += filteredQueryClockStep
	}
}

func crowdSession(i int) string {
	return fmt.Sprintf("ses_fq_crowd_%03d", i)
}

func (w *filteredQueryWalk) crowdIn() {
	w.t.Helper()
	for i := range filteredQueryCrowd {
		item := w.row(crowdSession(i))
		item.Topics = append([]string{"notifications.team.>"}, slices.DeleteFunc(item.Topics, func(topic string) bool { return topic == "notifications.team.>" })...)
		w.put(item)
		if i%2 == 0 {
			w.register(item.SessionID)
		}
	}
}

func (w *filteredQueryWalk) crowdOut() {
	w.t.Helper()
	for i := range filteredQueryCrowd {
		w.remove(crowdSession(i))
	}
}

func (w *filteredQueryWalk) literal(pattern string) string {
	var tokens []string
	for token := range strings.SplitSeq(pattern, ".") {
		switch token {
		case "*":
			tokens = append(tokens, w.pick(filteredQueryWords))
		case ">":
			for range 1 + w.rng.IntN(2) {
				tokens = append(tokens, w.pick(filteredQueryWords))
			}
		default:
			tokens = append(tokens, token)
		}
	}
	return strings.Join(tokens, ".")
}

func (w *filteredQueryWalk) subject(crowded bool) string {
	if crowded && w.rng.IntN(2) == 0 {
		return "notifications.team.squad-" + strconv.Itoa(1+w.rng.IntN(2))
	}
	if len(w.rows) > 0 && w.rng.IntN(5) < 3 {
		held := slices.Sorted(maps.Keys(w.rows))
		row := w.rows[held[w.rng.IntN(len(held))]]
		return w.form(w.literal(w.pick(row.Topics)))
	}
	project := w.pick(filteredQueryProjects)
	switch w.rng.IntN(7) {
	case 0:
		return w.form(contracts.DispatchIssueSubject(project, w.issueKey(project), w.pick(filteredQueryEvents)))
	case 1:
		return contracts.DispatchIssueSubject(w.pick(filteredQueryProjects), w.issueKey(project), w.pick(filteredQueryEvents))
	case 2:
		return w.form(contracts.AgentSubject(project, w.poolSession()))
	case 3:
		return w.form(contracts.RoleSubject(project, w.pick(filteredQueryRoles)))
	case 4:
		return "notifications.team.squad-" + strconv.Itoa(1+w.rng.IntN(2))
	case 5:
		return " " + contracts.DispatchIssueSubject(project, w.issueKey(project), w.pick(filteredQueryEvents)) + " "
	default:
		return "notifications.slack.nobody"
	}
}

func (w *filteredQueryWalk) held() []listenerwire.InterestRow {
	rows := make([]listenerwire.InterestRow, 0, len(w.rows))
	for _, sessionID := range slices.Sorted(maps.Keys(w.rows)) {
		rows = append(rows, listenerwire.InterestRow{Interest: w.rows[sessionID], LastSeen: w.lastSeen[sessionID]})
	}
	return rows
}

func (w *filteredQueryWalk) scan(subject string) []listenerwire.InterestRow {
	want := []listenerwire.InterestRow{}
	for _, row := range w.held() {
		topics := []string{}
		for _, topic := range row.Topics {
			if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, subject) }) {
				topics = append(topics, topic)
			}
		}
		if len(topics) > 0 {
			row.Topics = topics
			want = append(want, row)
		}
	}
	return want
}

func (w *filteredQueryWalk) draw(ids []string) []string {
	chosen := w.rng.Perm(len(ids))[:listenerwire.MaxSessionQueryIDs]
	slices.Sort(chosen)
	drawn := make([]string, 0, len(chosen))
	for _, i := range chosen {
		drawn = append(drawn, ids[i])
	}
	return drawn
}

// On an edge listener that serves a project A (ACME) and a private project P (PRIV), a token of A
// alone gets nothing of P from either filtered query. GET /v1/sessions?ids= naming sessions of both
// projects answers A's sessions alone, with A's topics alone; GET /v1/interests/?subject= for a
// topic of P is refused, as the edge refuses every list of interests (edgeInterestReadRefusal); and
// the read of the token's own session's interests for that topic answers no topic, though another
// listener stored one of P in the row (edgeShownTopics), while the same read for a topic of A
// answers A's. P has a session registered through this edge under a token of P and one registered
// through a shared listener, which follows a topic of A too; no answer names either session, a
// topic of P or P itself. Control: with the edge's narrowing of the two routes taken out
// (edgeScope.showsConfirmed and the refusal of the whole interest list, edgeInterestReadRefusal),
// P's sessions are in the answers and the test fails.
func TestTheFilteredRoutesAnswerNothingOfAProjectTheTokenDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"ACME", "PRIV"})
	const (
		reader     = "ses_filtered_acme_reader"
		peer       = "ses_filtered_acme_peer"
		edgeP      = "ses_filtered_p_at_the_edge"
		sharedP    = "ses_filtered_p_shared"
		topicOfA   = "notifications.dispatch.issue.ACME.>"
		topicOfP   = "notifications.dispatch.issue.PRIV.>"
		subjectOfA = "notifications.dispatch.issue.ACME.ACME-1.created"
		subjectOfP = "notifications.dispatch.issue.PRIV.PRIV-1.created"
	)
	token := rig.personToken(reader, "ACME")
	requireStatus(t, rig.subscribe(t, token, reader, topicOfA), http.StatusOK, "the registration of A's session at the edge")
	requireStatus(t, rig.subscribe(t, rig.personToken(edgeP, "PRIV"), edgeP, topicOfP), http.StatusOK, "the registration of P's session at the edge")
	rig.placeElsewhereFollowing(t, peer, []string{"ACME"}, topicOfA)
	rig.placeElsewhereFollowing(t, sharedP, []string{"PRIV"}, topicOfP, topicOfA)
	if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: reader, MachineID: "shared-listener"}, []string{topicOfP}); err != nil {
		t.Fatalf("store a topic of P in %s's row as another listener would: %v", reader, err)
	}
	nothingOfP := func(asked string, recorder *httptest.ResponseRecorder) {
		t.Helper()
		for _, named := range []string{"PRIV", edgeP, sharedP} {
			if strings.Contains(recorder.Body.String(), named) {
				t.Errorf("%s answered %d %s, which names %s of project P", asked, recorder.Code, recorder.Body.String(), named)
			}
		}
	}

	ids := strings.Join([]string{reader, peer, edgeP, sharedP}, ",")
	for _, path := range []string{"/v1/sessions?ids=" + ids, "/v1/sessions?ids=" + ids + "&include=unresponsive"} {
		recorder := rig.call(t, http.MethodGet, token, path, "")
		requireStatus(t, recorder, http.StatusOK, "GET "+path)
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode GET %s: %s: %v", path, recorder.Body.String(), err)
		}
		listed := make([]string, 0, len(rows))
		for _, row := range rows {
			listed = append(listed, row.SessionID)
		}
		if want := []string{peer, reader}; !slices.Equal(listed, want) {
			t.Errorf("GET %s lists %v, want A's sessions %v alone", path, listed, want)
		}
		nothingOfP("GET "+path, recorder)
	}

	path := "/v1/interests/?subject=" + url.QueryEscape(subjectOfP)
	recorder := rig.call(t, http.MethodGet, token, path, "")
	requireEdgeRefusal(t, recorder, http.StatusForbidden, edgeSessionNotInProject, "GET "+path)
	nothingOfP("GET "+path, recorder)

	for _, read := range []struct {
		subject string
		want    []string
	}{
		{subjectOfP, []string{}},
		{subjectOfA, []string{topicOfA}},
	} {
		path := "/v1/interests/" + reader + "?subject=" + url.QueryEscape(read.subject)
		recorder := rig.call(t, http.MethodGet, token, path, "")
		requireStatus(t, recorder, http.StatusOK, "GET "+path)
		var row listenerwire.InterestRow
		if err := json.Unmarshal(recorder.Body.Bytes(), &row); err != nil {
			t.Fatalf("decode GET %s: %s: %v", path, recorder.Body.String(), err)
		}
		if row.SessionID != reader || !slices.Equal(row.Topics, read.want) {
			t.Errorf("GET %s answers %s with topics %q, want %s with %q", path, row.SessionID, row.Topics, reader, read.want)
		}
		nothingOfP("GET "+path, recorder)
	}
}

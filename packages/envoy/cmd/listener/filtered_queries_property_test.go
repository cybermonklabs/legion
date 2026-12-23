package main

import (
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
	"regexp"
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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// Eight independent walks cover 10,000 cases. Only the first adds the crowd;
// the others use the same changing pool without repeating that setup.
const filteredQueryCasesPerWalk = 1_250

// The clock spans live, unresponsive and gone records without aging any
// registration past the registry's one-hour TTL.
const (
	filteredQueryPool       = 60
	filteredQueryCrowd      = 250
	filteredQueryCrowdCases = 50
	filteredQueryClockStep  = 40 * time.Second
	filteredQueryClockLimit = 45 * time.Minute
)

// The words the walk's topics and subjects are made of: several projects and their issues, the
// events of an issue, roles of a project and of none, the machines live rows name, and the words a
// wildcard stands for in a subject.
var (
	filteredQueryProjects = []string{"ACME", "INFRA", "OPS"}
	filteredQueryEvents   = []string{"created", "updated", "comment"}
	filteredQueryRoles    = []string{"legion-acme-acme-1-reviewer", "legion-infra-controller", "lead-reviewer"}
	filteredQueryMachines = []string{"machine-a", "machine-b", "machine-c"}
	filteredQueryWords    = []string{"ACME", "INFRA", "ACME-1", "INFRA-2", "created", "squad-1", "x"}
)

// Each walk changes the interest and session records in a real JetStream
// account, then compares the HTTP routes' rows against the written records.
// The subject view must keep only matching topics in their original order,
// and the ids view must equal the corresponding rows of the whole session
// list, both with and without unresponsive sessions.
func TestTheFilteredRoutesMatchTheSubjectWalk1(t *testing.T) {
	t.Parallel()
	checkFilteredQueryWalk(t, 1)
}

func TestTheFilteredRoutesMatchTheSubjectWalk2(t *testing.T) {
	t.Parallel()
	checkFilteredQueryWalk(t, 2)
}

func TestTheFilteredRoutesMatchTheSubjectWalk3(t *testing.T) {
	t.Parallel()
	checkFilteredQueryWalk(t, 3)
}

func TestTheFilteredRoutesMatchTheSubjectWalk4(t *testing.T) {
	t.Parallel()
	checkFilteredQueryWalk(t, 4)
}

func TestTheFilteredRoutesMatchTheSubjectWalk5(t *testing.T) {
	t.Parallel()
	checkFilteredQueryWalk(t, 5)
}

func TestTheFilteredRoutesMatchTheSubjectWalk6(t *testing.T) {
	t.Parallel()
	checkFilteredQueryWalk(t, 6)
}

func TestTheFilteredRoutesMatchTheSubjectWalk7(t *testing.T) {
	t.Parallel()
	checkFilteredQueryWalk(t, 7)
}

func TestTheFilteredRoutesMatchTheSubjectWalk8(t *testing.T) {
	t.Parallel()
	checkFilteredQueryWalk(t, 8)
}

func checkFilteredQueryWalk(t *testing.T, walkNumber uint64) {
	t.Helper()
	// These writes set up HTTP query cases. Keep their JetStream files off
	// the runner disk, whose sync latency is not part of either route contract.
	_, uri := testnats.StartOnMemoryFilesystem(t)
	d, sessionClock := stalledSessionsRigOn(t, uri)
	interests := adminInterestsHandler(clock.Real(), d.registry, d.sessions, nil, nil, logging.New("test"), productionCheckCounters{}, nil, nil)
	sessions := sessionsHandler(d.registry, d.sessions, nil, nil)
	const seed = 8474
	stream := 11 + walkNumber
	t.Logf("filtered query seed: PCG(%d, %d)", seed, stream)
	// A session write and a raw bucket write are setup for the property, not tests of the JetStream
	// request timeout or the nats.go KV's default 5 s. Give both the shared wait even under
	// -timeout 0, when testwait.Context has no deadline. The raw bucket is opened through a
	// JetStream context whose default wait is the same give-up, so the walk's Put on it also
	// waits to it (the walk uses only Put on that handle).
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
		t: t, rng: rand.New(rand.NewPCG(seed, stream)), d: d, bucket: bucket, clock: sessionClock,
		writeCtx: writeCtx, rows: map[string]listenerwire.Interest{}, lastSeen: map[string]int64{},
		matchers: map[string]*regexp.Regexp{}, stamp: time.Now().UnixMilli(),
	}
	crowdFrom := filteredQueryCasesPerWalk
	if walkNumber == 1 {
		crowdFrom = filteredQueryCasesPerWalk / 5
	}
	crowdUntil := crowdFrom + filteredQueryCrowdCases
	ran, matched, named, drew := 0, 0, 0, 0
	for c := range filteredQueryCasesPerWalk {
		switch c {
		case crowdFrom:
			walk.crowdIn()
		case crowdUntil:
			walk.crowdOut()
		}
		walk.step()
		// Each independent walk sees the full age range, not just the first
		// eighth of the long walk's clock.
		if c%15 == 0 && walk.advanced+filteredQueryClockStep <= filteredQueryClockLimit {
			walk.clock.advance(filteredQueryClockStep)
			walk.advanced += filteredQueryClockStep
		}
		subject := walk.subject(c >= crowdFrom && c < crowdUntil)

		path := "/v1/interests/?subject=" + url.QueryEscape(subject)
		held := walk.held()
		want := walk.scan(held, subject)
		if answered := queryRows[listenerwire.InterestRow](t, interests, path); !reflect.DeepEqual(answered, want) {
			t.Fatalf("case %d: GET %s: %s", c, path, firstRowApart(answered, want))
		}
		if whole := queryRows[listenerwire.InterestRow](t, interests, "/v1/interests/"); !reflect.DeepEqual(whole, held) {
			t.Fatalf("case %d: the whole list is not the rows the walk wrote: %s", c, firstRowApart(whole, held))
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
		answer := queryRows[listenerwire.SessionInfo](t, sessions, path)
		listed := queryRows[listenerwire.SessionInfo](t, sessions, listPath)
		chosen := make(map[string]bool, len(ids))
		for _, id := range ids {
			chosen[id] = true
		}
		wantRows := []listenerwire.SessionInfo{}
		for _, row := range listed {
			if chosen[row.SessionID] {
				wantRows = append(wantRows, row)
			}
		}
		if !reflect.DeepEqual(answer, wantRows) {
			t.Fatalf("case %d: GET %s answers %d rows, want the %d rows of GET %s it names: %s", c, path, len(answer), len(wantRows), listPath,
				firstRowApart(answer, wantRows))
		}
		if len(answer) > 0 {
			named++
		}
		ran++
	}
	if ran != filteredQueryCasesPerWalk || matched == 0 || matched == ran || named == 0 {
		t.Fatalf("need %d cases with matching and nonmatching interests and named sessions: ran %d, matched %d, named %d",
			filteredQueryCasesPerWalk, ran, matched, named)
	}
	if walkNumber == 1 && drew == 0 {
		t.Fatalf("no case of %d answered more than %d sessions, so no ids query was drawn at the route's bound", ran, listenerwire.MaxSessionQueryIDs)
	}
	t.Logf("%d cases ran: %d answered an interest row, %d listed a session it named, and %d drew their ids at the bound of %d",
		ran, matched, named, drew, listenerwire.MaxSessionQueryIDs)
}

// serveGet answers a GET of path from handler.
func serveGet(handler http.Handler, path string) *http.Response {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder.Result()
}

// queryRows compares the HTTP contract's fields, not JSON key order or whitespace.
func queryRows[T any](t *testing.T, handler http.Handler, path string) []T {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, want %d; body %s", path, recorder.Code, http.StatusOK, recorder.Body.Bytes())
	}
	var rows []T
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET %s: %v\n%s", path, err, recorder.Body.Bytes())
	}
	if rows == nil {
		t.Fatalf("GET %s answers null, want a list of rows", path)
	}
	return rows
}

// firstRowApart names the first row at which got and want differ, for a case's failure.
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

// filteredQueryWalk is the registry the property's cases run over, as a seeded walk changes it: the
// interest rows it has written, by session id, as the routes answer them, and each session's last
// registration stamp, which the routes answer as its last_seen; the listener it writes them
// through, and that listener's interest bucket; and the session registry's clock, which it moves.
// stamp numbers each row's updated_at. Every choice it makes reads rng, in an order no map
// iteration decides, so one seed makes one walk.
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
	matchers map[string]*regexp.Regexp
	stamp    int64
}

// pick is one of words.
func (w *filteredQueryWalk) pick(words []string) string {
	return words[w.rng.IntN(len(words))]
}

// poolSession is one of the walk's filteredQueryPool sessions.
func (w *filteredQueryWalk) poolSession() string {
	return fmt.Sprintf("ses_fq_%02d", w.rng.IntN(filteredQueryPool))
}

// issueKey is an issue of project.
func (w *filteredQueryWalk) issueKey(project string) string {
	return project + "-" + strconv.Itoa(1+w.rng.IntN(3))
}

// form is one of topic's forms (contracts.TopicForms).
func (w *filteredQueryWalk) form(topic string) string {
	return w.pick(contracts.TopicForms(topic))
}

// topic is a topic a session follows: an issue's event in either form, a wildcard over an issue in
// either form, a whole project's issues, an event of any project's issues, a session's agent
// subject or a role's subject in either form, a team topic or a wildcard over the team topics, a
// wildcard over every topic or every Dispatch topic, or a GitHub repository's topics.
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

// row is a fresh interest row of sessionID: stopped one time in four and else live on one of
// three machines, following one to four topics.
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

// put writes item to the interest bucket as another listener's registration or reaper writes it,
// and reads it back through the listener's store, which caches the row it reads
// (store.Registry.RefreshAt).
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

// remove takes every topic off sessionID's interest row as the administrator's DELETE
// /v1/interests/<session_id> does (store.Registry.Remove, forced), which leaves the row with no
// topics and the rest of it as it was, and holds the row the store reads back, stamped by the
// store's clock.
func (w *filteredQueryWalk) remove(sessionID string) {
	w.t.Helper()
	if _, err := w.d.registry.Remove(testwait.Context(w.t), sessionID, nil, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		w.t.Fatalf("remove %s's interests: %v", sessionID, err)
	}
	read, _, err := w.d.registry.RefreshAt(testwait.Context(w.t), sessionID)
	emptied := read.Wire()
	want := w.rows[sessionID]
	want.Topics, want.UpdatedAt = []string{}, emptied.UpdatedAt
	if err != nil || !reflect.DeepEqual(emptied, want) {
		w.t.Fatalf("the store reads %s's interest row back as %+v (%v) after its removal, want %+v", sessionID, emptied, err, want)
	}
	w.rows[sessionID] = emptied
}

// register writes sessionID's registration, stamped by the session registry's clock, and records
// that stamp as the session's last_seen (lastSeen): the registry stamps a registration with its
// clock's millisecond (session.SessionRegistry.PutWithin), and after a removal it keeps the
// session's final stamp for one TTL (session.SessionRegistry.LastSeen), longer than the walk's
// clock moves (filteredQueryClockLimit), so a removal leaves the record as it is.
func (w *filteredQueryWalk) register(sessionID string) {
	w.t.Helper()
	entry := session.SessionEntry{MachineID: "test-machine", Dir: "/fq/" + sessionID, Title: w.pick([]string{"writer", "reviewer"})}
	if _, _, err := w.d.sessions.PutWithin(w.writeCtx, sessionID, entry, nil); err != nil {
		w.t.Fatalf("register %s: %v", sessionID, err)
	}
	w.lastSeen[sessionID] = w.clock.Now().UnixMilli()
}

// step changes one to three interest rows, sometimes registering or removing a session.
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
}

// crowdSession is the ith of the sessions that follow every team topic.
func crowdSession(i int) string {
	return fmt.Sprintf("ses_fq_crowd_%03d", i)
}

// crowdIn writes the rows of filteredQueryCrowd sessions that follow every team topic beside topics
// of their own, and registers every other one of them.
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

// crowdOut removes the rows crowdIn wrote.
func (w *filteredQueryWalk) crowdOut() {
	w.t.Helper()
	for i := range filteredQueryCrowd {
		w.remove(crowdSession(i))
	}
}

// literal is a subject pattern matches: each "*" a word, and ">" one or two words.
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

// subject is the subject a case asks for, a published subject with no wildcard: three times in five,
// one that a topic of a row the walk holds matches, in either of its forms; else an issue's event
// in either form, an issue's event under a project that may not be its key's, a session's agent
// subject or a role's subject in either form, a team topic, an issue's event with spaces around it,
// or a topic nobody follows. While the crowd is in, half the subjects are team topics.
func (w *filteredQueryWalk) subject(crowded bool) string {
	if crowded && w.rng.IntN(2) == 0 {
		return "notifications.team.squad-" + strconv.Itoa(1+w.rng.IntN(2))
	}
	followed := slices.DeleteFunc(slices.Sorted(maps.Keys(w.rows)), func(sessionID string) bool { return len(w.rows[sessionID].Topics) == 0 })
	if len(followed) > 0 && w.rng.IntN(5) < 3 {
		row := w.rows[followed[w.rng.IntN(len(followed))]]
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

// held is GET /v1/interests/'s answer as the walk holds it: every row the walk wrote, in session id
// order, each with the last registration the session registry stamped for its session as its
// last_seen (lastSeen), as the route reports it (lastSeenOf).
func (w *filteredQueryWalk) held() []listenerwire.InterestRow {
	rows := make([]listenerwire.InterestRow, 0, len(w.rows))
	for _, sessionID := range slices.Sorted(maps.Keys(w.rows)) {
		rows = append(rows, listenerwire.InterestRow{Interest: w.rows[sessionID], LastSeen: w.lastSeen[sessionID]})
	}
	return rows
}

// scan uses an independent wildcard matcher. TopicForms supplies the supported
// canonical and deployed spellings, but the oracle does not use the Listener's
// index or its subject matching code.
func (w *filteredQueryWalk) scan(held []listenerwire.InterestRow, subject string) []listenerwire.InterestRow {
	want := []listenerwire.InterestRow{}
	for _, row := range held {
		topics := []string{}
		for _, topic := range row.Topics {
			if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool {
				return w.matcher(form).MatchString(subject)
			}) {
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

func (w *filteredQueryWalk) matcher(pattern string) *regexp.Regexp {
	if existing := w.matchers[pattern]; existing != nil {
		return existing
	}
	var expression strings.Builder
	expression.WriteByte('^')
	for i, token := range strings.Split(pattern, ".") {
		if i > 0 {
			expression.WriteString(`\.`)
		}
		switch token {
		case "*":
			expression.WriteString(`[^.]+`)
		case ">":
			expression.WriteString(`[^.]+(?:\.[^.]+)*`)
		default:
			expression.WriteString(regexp.QuoteMeta(token))
		}
	}
	expression.WriteByte('$')
	matcher := regexp.MustCompile(expression.String())
	w.matchers[pattern] = matcher
	return matcher
}

// draw is listenerwire.MaxSessionQueryIDs of ids, in their order.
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

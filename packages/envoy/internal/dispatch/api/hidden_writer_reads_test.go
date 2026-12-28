package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	openCredential   = "a-token-of-the-shown-session-for-its-own-project"
	hiddenCredential = "a-token-of-the-shown-session-for-the-private-project"
	lateCredential   = "a-token-of-the-shown-session-for-a-project-to-come"
	lateProject      = "LATE"
)

// writerScene has one agent, readShown, that every reader sees. What it writes with hiddenCredential on a public issue
// shows the readers outside the private project "dispatch" as its writer. A direct reply with hiddenCredential is of the
// private project, so they do not read it. One with lateCredential, written before addLateProject, stays where they do.
type writerScene struct {
	*privateProjectRig
	posts *answersFixture
}

const agentItself = "the agent itself"

type writerReader struct {
	name   string
	inside bool
	get    func(t *testing.T, path string) *httptest.ResponseRecorder
}

func newWriterScene(t *testing.T, intercepts ...func(http.ResponseWriter, *http.Request) bool) *writerScene {
	t.Helper()
	return newWriterSceneWith(t, nil, intercepts...)
}

func newWriterSceneWith(t *testing.T, embedder embed.Embedder, intercepts ...func(http.ResponseWriter, *http.Request) bool) *writerScene {
	t.Helper()
	rig, posts := newHiddenReadsRigWith(t, embedder, intercepts...)
	for token, project := range map[string]string{openCredential: brokerTestProject, hiddenCredential: privateTestProject, lateCredential: lateProject} {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Session, answer.Projects = readShown, []string{project}
		rig.broker.Says(token, answer)
	}
	return &writerScene{rig, posts}
}

func (scene *writerScene) addLateProject(t *testing.T) {
	t.Helper()
	requireTaken(t, "create "+lateProject, scene.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": lateProject, "name": lateProject}), http.StatusCreated)
	scene.alsoPrivate = append(scene.alsoPrivate, lateProject)
}

func (scene *writerScene) write(t *testing.T, credential, method, path string, body map[string]any) string {
	t.Helper()
	sent := map[string]any{"actor": answersActor(readShown)}
	for name, value := range body {
		sent[name] = value
	}
	response := scene.send(t, credential, method, path, sent)
	if response.Code/100 != 2 {
		t.Fatalf("%s %s with %s: status=%d body=%s", method, path, credential, response.Code, response.Body)
	}
	if response.Body.Len() == 0 {
		return ""
	}
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

func (scene *writerScene) ask(t *testing.T, credential, issue, question string) string {
	t.Helper()
	return scene.write(t, credential, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question, "options": []map[string]string{{"label": "Postgres"}, {"label": "SQLite"}},
	})
}

func (scene *writerScene) readers() []writerReader {
	asLogin := func(login string) func(*testing.T, string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			t.Helper()
			return dispatchRequest(t, scene.handler, http.MethodGet, path, nil, login)
		}
	}
	readers := []writerReader{
		{"a member of the hidden project", true, asLogin(brokerTestPerson)},
		{agentItself, true, func(t *testing.T, path string) *httptest.ResponseRecorder {
			t.Helper()
			return scene.send(t, openCredential, http.MethodGet, path, nil)
		}},
	}
	for _, reader := range followerReaders {
		readers = append(readers, writerReader{reader.login, false, asLogin(reader.login)})
	}
	return readers
}

func (reader writerReader) read(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	response := reader.get(t, path)
	requireTaken(t, reader.name+" reads "+path, response, http.StatusOK)
	return response
}

// lastAt is the time of the agent's newest event on issues, or of its newest one with a credential of project.
func (scene *writerScene) lastAt(t *testing.T, project string, issues ...string) string {
	t.Helper()
	var at time.Time
	if err := scene.database.Pool.QueryRow(t.Context(), `select max(created_at) from events
		where actor->>'id' = $1 and issue_key = any($2) and ($3 = '' or actor->>'project' = $3)`, readShown, issues, project).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return timestampValue(at)
}

// TestAReadByAnAgentsIDLeavesOutAnEntryThatHidesItsWriter: the agent asks, comments and writes a message once with each
// credential. Each read by its id gives a reader outside the private project the open one of the two, and counts that
// one alone.
func TestAReadByAnAgentsIDLeavesOutAnEntryThatHidesItsWriter(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	issue := "/api/v1/issues/" + scene.posts.issue
	type entries struct{ hidden, open string }
	var asks, comments, messages entries
	for _, writing := range []struct {
		credential            string
		ask, comment, message *string
	}{
		{hiddenCredential, &asks.hidden, &comments.hidden, &messages.hidden},
		{openCredential, &asks.open, &comments.open, &messages.open},
	} {
		*writing.ask = scene.ask(t, writing.credential, scene.posts.issue, "What waits for "+writing.credential+"?")
		*writing.comment = scene.write(t, writing.credential, http.MethodPost, issue+"/comments", map[string]any{"body": "The kingfisher of " + writing.credential})
		*writing.message = scene.write(t, writing.credential, http.MethodPost, issue+"/messages", map[string]any{"body": "A note with " + writing.credential})
	}
	reads := []struct {
		target, count string
		atCut         bool
		entries       entries
	}{
		{"/api/v1/asks/open?author_session={session}", "count", true, asks},
		{"/api/v2/asks?author_session={session}&state=all", "total", false, asks},
		{"/api/v1/issues/{issue}/asks?state=all&order=activity&author={session}", "", false, asks},
		{"/api/v1/issues/{issue}/asks?state=all&order=activity&limit=1&author={session}", "remaining", false, asks},
		{"/api/v1/issues/{issue}/comments?order=activity&author={session}", "", false, comments},
		{"/api/v1/issues/{issue}/comments?order=activity&limit=1&author={session}", "remaining", false, comments},
		{"/api/v1/issues/{issue}/messages?order=activity&author={session}", "", false, messages},
		{"/api/v1/issues/{issue}/messages?order=activity&limit=1&author={session}", "remaining", false, messages},
		{"/api/v1/search/results?q=kingfisher&keywords_only=true&author={session}", "total", true, comments},
		{"/api/v2/search-results?q=kingfisher&keywords_only=true&author={session}", "total", false, comments},
	}
	require := func(when string, reader writerReader, inside bool, target, count string, entries entries) {
		t.Helper()
		response := reader.read(t, target)
		body := response.Body.String()
		if !strings.Contains(body, entries.open) {
			t.Errorf("%s, %s reads %s without the open entry %s: %s", when, reader.name, target, entries.open, body)
		}
		if held := strings.Contains(body, entries.hidden); count != "remaining" && held != inside {
			t.Errorf("%s, %s reads the hidden entry %s in %s: %t, want %t: %s", when, reader.name, entries.hidden, target, held, inside, body)
		}
		if count == "" {
			return
		}
		want := 0
		if count != "remaining" {
			want++
		}
		if inside {
			want++
		}
		if got := string(decodeBody[map[string]json.RawMessage](t, response)[count]); got != strconv.Itoa(want) {
			t.Errorf("%s, %s reads %s with %s %s, want %d", when, reader.name, target, count, got, want)
		}
	}
	targetOf := strings.NewReplacer("{session}", readShown, "{issue}", scene.posts.issue).Replace
	for _, read := range reads {
		for _, reader := range scene.readers() {
			if reader.inside || reader.name == followerReaders[0].login {
				require("with nothing private", reader, true, targetOf(read.target), read.count, read.entries)
			}
		}
	}

	scene.makePrivate(t)
	(&asOfRig{brokerTokenRig: scene.brokerTokenRig, key: scene.caller}).settle(t)
	cut := databaseCut(t, scene.database)
	fillTextVersionsPast(t, scene.database, cut)
	for _, read := range reads {
		for _, reader := range scene.readers() {
			require("with a private project", reader, reader.inside, targetOf(read.target), read.count, read.entries)
			if read.atCut {
				require("at a past time", reader, reader.inside, withAsOf(t, targetOf(read.target), cut), read.count, read.entries)
			}
		}
	}
}

// TestAMeaningSearchByAuthorLeavesOutAnEntryThatHidesItsWriter: no entry holds the word that is searched for, so each is
// found by its meaning alone.
func TestAMeaningSearchByAuthorLeavesOutAnEntryThatHidesItsWriter(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	scene := newWriterSceneWith(t, embedder)
	entries := map[string][]string{}
	for index, credential := range []string{hiddenCredential, openCredential} {
		ask := scene.ask(t, credential, scene.posts.issue, "What waits for "+credential+"?")
		message := scene.write(t, credential, http.MethodPost, "/api/v1/issues/"+scene.posts.issue+"/messages", map[string]any{"body": "A note with " + credential})
		entries[credential] = []string{ask, message}
		windowOwedOwners(t, scene.deps)
		embedWindowsAs(t, scene.database, embedder, "ask_part", "ask/"+ask, angledVector(0.9, 2+2*index))
		embedWindowsAs(t, scene.database, embedder, "message_block", "message/"+message, angledVector(0.9, 3+2*index))
	}
	processAllPending(t, scene.database, embedder)
	scene.makePrivate(t)
	for _, reader := range scene.readers() {
		for _, path := range []string{"/api/v1/search/results", "/api/v2/search-results"} {
			body := reader.read(t, path+"?q=wibbleflorp&author="+readShown).Body.String()
			for credential, want := range map[string]bool{openCredential: true, hiddenCredential: reader.inside} {
				for _, entry := range entries[credential] {
					if strings.Contains(body, entry) != want {
						t.Errorf("%s searches on %s by the agent's id and finds the entry %s written with %s: %t, want %t: %s", reader.name, path, entry, credential, !want, want, body)
					}
				}
			}
		}
	}
}

// TestWhatIsCountedForAnAgentLeavesOutAnEntryThatHidesItsWriter: the agent asks in the open, and then asks and claims the
// issue with the hidden credential. On a second issue it wrote with the hidden one alone. Its place among the
// collaborators, its open questions and its last activity follow the entries whose writer the reader sees.
func TestWhatIsCountedForAnAgentLeavesOutAnEntryThatHidesItsWriter(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	mixed, quiet := scene.posts.issue, scene.issue(t, brokerTestProject, "Only a hidden entry", nil)
	scene.ask(t, openCredential, mixed, "Which day do we ship?")
	scene.ask(t, hiddenCredential, mixed, "Who signs?")
	scene.write(t, hiddenCredential, http.MethodPost, "/api/v1/issues/"+mixed+"/claim", nil)
	scene.write(t, hiddenCredential, http.MethodPost, "/api/v1/issues/"+quiet+"/comments", map[string]any{"body": "Written with the hidden credential."})
	scene.makePrivate(t)

	type place struct {
		reasons []string
		lastAt  string
	}
	placeOf := func(reader writerReader, issue string) *place {
		t.Helper()
		var first, second *place
		for _, agent := range decodeBody[collaboratorsAnswer](t, reader.read(t, "/api/v1/issues/"+issue+"/collaborators")).Agents {
			if agent.SessionID == readShown {
				first = &place{agent.Reasons, deref(agent.LastAt)}
			}
		}
		paged := decodeBody[struct {
			Items []collaboratorV2 `json:"items"`
			Total int              `json:"total"`
		}](t, reader.read(t, "/api/v2/issues/"+issue+"/collaborators"))
		for _, item := range paged.Items {
			if item.SessionID == readShown {
				second = &place{item.Reasons, deref(item.LastAt)}
			}
		}
		if (first == nil) != (second == nil) || first != nil && (first.lastAt != second.lastAt || !slices.Equal(first.reasons, second.reasons)) {
			t.Errorf("%s reads the agent on %s as %+v on v1 and as %+v on v2", reader.name, issue, first, second)
		}
		if paged.Total != len(paged.Items) {
			t.Errorf("%s reads %d collaborators of %s with a total of %d", reader.name, len(paged.Items), issue, paged.Total)
		}
		return first
	}
	for _, reader := range scene.readers() {
		reasons, open, project, everywhere := []string{"posted"}, 1, brokerTestProject, []string{mixed}
		if reader.inside {
			reasons, open, project, everywhere = []string{"claimed", "posted"}, 2, "", []string{mixed, quiet}
		}
		if got, lastAt := placeOf(reader, mixed), scene.lastAt(t, project, mixed); got == nil || !slices.Equal(got.reasons, reasons) || got.lastAt != lastAt {
			t.Errorf("%s reads the agent among the collaborators as %+v, want %q at %s", reader.name, got, reasons, lastAt)
		}
		if got := placeOf(reader, quiet); (got != nil) != reader.inside {
			t.Errorf("%s reads the agent among the collaborators of the issue of its hidden entry as %+v, want it there: %t", reader.name, got, reader.inside)
		}
		for version, rows := range map[string][]agentResponse{
			"v1": decodeBody[[]agentResponse](t, reader.read(t, "/api/v1/agents")),
			"v2": decodeBody[page[agentResponse]](t, reader.read(t, "/api/v2/agents")).Items,
		} {
			index := slices.IndexFunc(rows, func(row agentResponse) bool { return row.SessionID == readShown })
			if index < 0 {
				t.Fatalf("%s reads the agents on %s without %s", reader.name, version, readShown)
			}
			if row, last := rows[index], scene.lastAt(t, project, everywhere...); row.OpenAsks != open || deref(row.LastActivity) != last {
				t.Errorf("%s reads the agent on %s with %d open questions and the activity %s, want %d and %s",
					reader.name, version, row.OpenAsks, deref(row.LastActivity), open, last)
			}
		}
	}
}

// TestTheCommandBarsRosterLeavesOutAClaimThatHidesItsHolder: the agent claims one issue with each credential.
func TestTheCommandBarsRosterLeavesOutAClaimThatHidesItsHolder(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	open, hidden := scene.posts.issue, scene.issue(t, brokerTestProject, "Claimed with the hidden credential", nil)
	scene.write(t, openCredential, http.MethodPost, "/api/v1/issues/"+open+"/claim", nil)
	scene.write(t, hiddenCredential, http.MethodPost, "/api/v1/issues/"+hidden+"/claim", nil)
	scene.makePrivate(t)
	for login, want := range map[string][]string{
		brokerTestPerson: {hidden, open}, followerReaders[0].login: {open}, followerReaders[1].login: {open}, followerReaders[2].login: {open},
	} {
		reader := model.BrowserActor(login)
		answer, err := scene.served.goingRosterTold(scene.asCaller(t, reader), reader, agentwire.CallAnswer{Status: http.StatusOK, Body: []byte(`[]`)})
		if err != nil {
			t.Fatal(err)
		}
		var roster goingRoster
		if err := json.Unmarshal(answer.Body, &roster); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range roster.Sessions {
			for _, claim := range row.Claims {
				got = append(got, claim.Issue)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("the command bar tells %s of the claims on %q, want %q", login, got, want)
		}
	}
}

// TestTheAnswersForAnAgentLeaveOutWhatOnlyAHiddenEntryExplains: each item reached the agent for one reason, or for two. A
// reader outside the private project gets it unless a hidden entry is a reason and they see no other, now or when the item
// was delivered. The claims and the follows then end, and the lists stay as they were.
func TestTheAnswersForAnAgentLeaveOutWhatOnlyAHiddenEntryExplains(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	const other = "session-of-another-agent"
	on := func(title string) *answersFixture {
		t.Helper()
		posts := *scene.posts
		posts.issue = scene.issue(t, brokerTestProject, title, nil)
		return &posts
	}
	claim := func(posts *answersFixture, credential, method string) {
		t.Helper()
		scene.write(t, credential, method, "/api/v1/issues/"+posts.issue+"/claim", nil)
	}
	postgres := []string{"Postgres"}

	question := on("A hidden question")
	hiddenQuestion := scene.ask(t, hiddenCredential, question.issue, "Which database?")
	firstAnswer := question.answer(t, hiddenQuestion, postgres, "Postgres", nil)

	joined := on("A hidden question with an open comment of the agent")
	joinedQuestion := scene.ask(t, hiddenCredential, joined.issue, "Which queue?")
	scene.write(t, openCredential, http.MethodPost, "/api/v1/issues/"+joined.issue+"/comments", map[string]any{"body": "I lean to the first.", "ask_id": joinedQuestion})
	joined.answer(t, joinedQuestion, postgres, "Postgres", nil)

	openClaim := on("An open claim")
	claim(openClaim, openCredential, http.MethodPost)
	openComment := openClaim.comment(t, map[string]any{"body": "Please add a test."}, "alice")

	// The claim that the delivery followed is younger than the comment, so once it has ended nothing says why the agent got it.
	lateClaim := on("An open claim after the comment")
	lateComment := lateClaim.comment(t, map[string]any{"body": "Please add a line."}, "alice")
	claim(lateClaim, openCredential, http.MethodPost)

	claimedQuestion := on("A hidden question under an open claim")
	claim(claimedQuestion, openCredential, http.MethodPost)
	underClaim := scene.ask(t, hiddenCredential, claimedQuestion.issue, "Which cache?")
	claimedQuestion.answer(t, underClaim, postgres, "Postgres", nil)

	hiddenClaim := on("A hidden claim")
	claim(hiddenClaim, hiddenCredential, http.MethodPost)
	hiddenClaimComment := hiddenClaim.comment(t, map[string]any{"body": "Please add a page."}, "alice")
	mention := hiddenClaim.comment(t, map[string]any{"body": "@shown, is it ready?", "mentions": []map[string]any{{"target": "session:" + readShown}}}, "alice")
	targeted := hiddenClaim.message(t, map[string]any{"body": "A word to the agent.", "target": "session:" + readShown, "delivery": "btw"}, "alice")

	followed := on("A question that the agent follows with the hidden credential")
	followedQuestion := followed.ask(t, other, "Which region?")
	follower := "/api/v1/asks/" + followedQuestion + "/followers/" + readShown
	scene.write(t, hiddenCredential, http.MethodPut, follower, nil)
	followed.answer(t, followedQuestion, postgres, "Postgres", nil)

	silent := on("A question that the agent follows, which no event tells")
	silentQuestion := silent.ask(t, other, "Which name?")
	seedExec(t, scene.database, "a follow without an event", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, silentQuestion, readShown)
	silent.answer(t, silentQuestion, postgres, "Postgres", nil)

	thread := on("A thread that the agent follows with the hidden credential")
	root := thread.comment(t, map[string]any{"body": "Which colour?"}, "alice")
	threadFollower := "/api/v1/comments/" + root + "/followers/" + readShown
	scene.write(t, hiddenCredential, http.MethodPut, threadFollower, nil)
	threadReply := thread.comment(t, map[string]any{"body": "Green, I think.", "reply_to": root}, "alice")
	scene.posts.publishOutbox(t)
	seedExec(t, scene.database, "a delivery that waited until the agent had claimed the issue", `
		update events set published_destinations = published_destinations || $2::text
		where type = 'comment.created' and payload->>'id' = $1 and not published_destinations @> array[$2::text]`,
		lateComment, contracts.LegacyAgentSubject(readShown))

	explained := []string{joinedQuestion, openComment, lateComment, underClaim, mention, targeted, silentQuestion}
	every := append(slices.Clone(explained), hiddenQuestion, hiddenClaimComment, followedQuestion, threadReply)
	idsOf := func(items []displaymodel.SessionAnswerWithTrees) []string {
		ids := make([]string, len(items))
		for index, item := range items {
			ids[index] = item.ID
		}
		slices.Sort(ids)
		return ids
	}
	names := map[string]string{
		hiddenQuestion: "the hidden question", joinedQuestion: "the hidden question with an open comment", openComment: "the comment under an open claim",
		lateComment: "the comment before an open claim",
		underClaim:  "the hidden question under an open claim", hiddenClaimComment: "the comment under a hidden claim", mention: "the mention under a hidden claim",
		targeted: "the message to the agent", followedQuestion: "the question with a hidden follow", threadReply: "the reply in a thread with a hidden follow",
		silentQuestion: "the question with a follow that no event tells",
	}
	named := func(ids []string) []string {
		var texts []string
		for _, id := range ids {
			texts = append(texts, names[id])
		}
		return texts
	}
	require := func(when, who string, got, want []string) {
		t.Helper()
		want = slices.Sorted(slices.Values(want))
		if !slices.Equal(got, want) {
			t.Errorf("%s, %s reads the items %q, want %q", when, who, named(got), named(want))
		}
	}
	base := "/agents/" + readShown + "/answers"
	list := func(when string, reader writerReader, want []string) displaymodel.SessionAnswersResponse {
		t.Helper()
		first := decodeBody[displaymodel.SessionAnswersResponse](t, reader.read(t, "/api/v1"+base))
		require(when+", on v1", reader.name, idsOf(first.Items), want)
		outcomes := decodeBody[displaymodel.SessionAnswersResponse](t, reader.read(t, "/api/v1"+base+"?command_outcomes=true"))
		require(when+", with the outcomes of commands", reader.name, idsOf(outcomes.Items), want)
		second := decodeBody[sessionAnswersV2](t, reader.read(t, "/api/v2"+base))
		require(when+", on v2", reader.name, idsOf(second.Items), want)
		short := decodeBody[sessionAnswersV2](t, reader.read(t, "/api/v2"+base+"?limit=2&offset=1"))
		if first.Total != len(want) || second.Total != len(want) || short.Total != len(want) || len(short.Items) != min(2, len(want)-1) {
			t.Errorf("%s, %s reads totals of %d, %d and %d and a page of %d items, want %d and a full page",
				when, reader.name, first.Total, second.Total, short.Total, len(short.Items), len(want))
		}
		return first
	}
	wanted := func(reader writerReader) []string {
		if reader.inside {
			return every
		}
		return explained
	}
	for _, reader := range scene.readers() {
		if reader.inside || reader.name == followerReaders[0].login {
			list("with nothing private", reader, every)
		}
	}

	scene.makePrivate(t)
	(&asOfRig{brokerTokenRig: scene.brokerTokenRig, key: scene.caller}).settle(t)
	cut := databaseCut(t, scene.database)
	cursors := map[string]string{}
	for _, reader := range scene.readers() {
		listed := list("while the claims stand", reader, wanted(reader))
		cursors[reader.name] = listed.Cursor
		for _, item := range listed.Items {
			relation := model.SessionAnswerRelationAnsweredYourAsk
			if (item.ID == underClaim || item.ID == silentQuestion) && !reader.inside {
				relation = model.SessionAnswerRelationAnsweredAnAsk
			}
			if slices.Contains([]string{underClaim, joinedQuestion, silentQuestion}, item.ID) && item.Relation != relation {
				t.Errorf("%s reads %s with the relation %s, want %s", reader.name, names[item.ID], item.Relation, relation)
			}
		}
	}

	claim(openClaim, openCredential, http.MethodDelete)
	claim(lateClaim, openCredential, http.MethodDelete)
	claim(claimedQuestion, openCredential, http.MethodDelete)
	claim(hiddenClaim, hiddenCredential, http.MethodDelete)
	scene.write(t, hiddenCredential, http.MethodDelete, follower, nil)
	scene.write(t, hiddenCredential, http.MethodDelete, threadFollower, nil)
	for _, reader := range scene.readers() {
		list("once the claims have ended", reader, wanted(reader))
		past := decodeBody[displaymodel.SessionAnswersResponse](t, reader.read(t, withAsOf(t, "/api/v1"+base, cut)))
		require("at a past time", reader.name, idsOf(past.Items), wanted(reader))
	}

	question.answer(t, hiddenQuestion, []string{"SQLite"}, "SQLite", &firstAnswer.Answer.At)
	for _, comment := range []string{openComment, hiddenClaimComment} {
		requireTaken(t, "edit "+names[comment], dispatchRequest(t, scene.handler, http.MethodPatch, "/api/v1/comments/"+comment,
			map[string]any{"body": "Please add two."}, "alice"), http.StatusOK)
	}
	scene.posts.publishOutbox(t)
	safeHorizon(t, scene.served)
	after := func(when string, reader writerReader, inside bool) {
		t.Helper()
		want := []string{openComment}
		if inside {
			want = append(want, hiddenClaimComment, hiddenQuestion)
		}
		changes := decodeBody[displaymodel.SessionAnswersChanges](t, reader.read(t, "/api/v1"+base+"?after="+url.QueryEscape(cursors[reader.name])))
		changed := slices.DeleteFunc(idsOf(changes.Changed), func(id string) bool {
			return !slices.Contains([]string{openComment, hiddenClaimComment, hiddenQuestion}, id)
		})
		require(when, reader.name, changed, want)
		var stray []string
		for _, item := range changes.Changed {
			if !slices.Contains(wanted(reader), item.ID) && !inside {
				stray = append(stray, item.ID)
			}
		}
		for _, ref := range changes.Removed {
			stray = append(stray, ref.ID)
		}
		if len(stray) != 0 {
			t.Errorf("%s, %s reads %q too, want nothing of them", when, reader.name, named(stray))
		}
	}
	for _, reader := range scene.readers() {
		after("after their cursor", reader, reader.inside)
	}
	scene.makePublic(t)
	for _, reader := range scene.readers() {
		if reader.name == followerReaders[0].login {
			after("after the cursor that they got as an outsider", reader, true)
		}
	}
}

// TestTheAnswersOnEitherSubjectLeaveOutWhatOnlyAHiddenEntryExplains: a person answers one question of the agent with each
// credential, and the answers reach it on its own subject alone or on Dispatch's copy of it alone, which another statement
// reads. An answer that was published after a past time makes the list unknown then, but only to who reads that answer.
func TestTheAnswersOnEitherSubjectLeaveOutWhatOnlyAHiddenEntryExplains(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	answered := func(credential string) string {
		question := scene.ask(t, credential, scene.posts.issue, "Which database, "+credential+"?")
		scene.posts.answer(t, question, []string{"Postgres"}, "Postgres", nil)
		return question
	}
	hidden, open := answered(hiddenCredential), answered(openCredential)
	scene.posts.publishOutbox(t)
	scene.makePrivate(t)
	(&asOfRig{brokerTokenRig: scene.brokerTokenRig, key: scene.caller}).settle(t)
	cut := databaseCut(t, scene.database)
	copied, err := native.DispatchAgentSubject(brokerTestProject, readShown)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{contracts.LegacyAgentSubject(readShown), copied} {
		publish := func(question, at string) {
			t.Helper()
			seedExec(t, scene.database, "the publication of an answer", `
				update events set published_destinations = array[$2::text], published_at = `+at+`
				where type = 'ask.answered' and payload->>'id' = $1`, question, subject)
		}
		require := func(when, target string, reader writerReader, want ...string) {
			t.Helper()
			items := decodeBody[displaymodel.SessionAnswersResponse](t, reader.read(t, target)).Items
			got := make([]string, len(items))
			for index, item := range items {
				got[index] = item.ID
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("on %s, %s, %s reads the answers to %q, want %q (hidden %s, open %s)", subject, when, reader.name, got, want, hidden, open)
			}
		}
		target := "/agents/" + readShown + "/answers"
		past := withAsOf(t, "/api/v1"+target, cut)
		publish(hidden, "created_at")
		publish(open, "created_at")
		for _, reader := range scene.readers() {
			want := []string{open}
			if reader.inside {
				want = append(want, hidden)
			}
			require("on v1", "/api/v1"+target, reader, want...)
			require("on v2", "/api/v2"+target, reader, want...)
			require("at a past time", past, reader, want...)
		}
		publish(hidden, "now()")
		for _, reader := range scene.readers() {
			if reader.inside {
				require("before the hidden one was published", past, reader)
			} else {
				require("before the hidden one was published", past, reader, open)
			}
		}
	}
}

// TestAPersonMarksAReplyThatHidesItsWriterOnlyInTheirOwnConversation: the agent answers a person's direct message, and
// writes a message on a public issue. Both show the person "dispatch" as their writer.
func TestAPersonMarksAReplyThatHidesItsWriterOnlyInTheirOwnConversation(t *testing.T) {
	t.Parallel()
	scene := newWriterScene(t)
	person := followerReaders[0].login
	root := scene.posts.direct(t, readShown, map[string]any{"body": "Are you there?", "delivery": "aside"}, person)
	own := scene.write(t, lateCredential, http.MethodPost, "/api/v1/messages/"+root+"/reply?follow_up=true", map[string]any{"attempt": 1, "body": "Yes."})
	scene.addLateProject(t)
	public := scene.write(t, hiddenCredential, http.MethodPost, "/api/v1/issues/"+scene.posts.issue+"/messages", map[string]any{"body": "A note for everybody."})
	foreign := scene.posts.message(t, map[string]any{"body": "A note of another agent."}, "session-of-another-agent")
	scene.makePrivate(t)

	mark := func(replies ...string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, scene.handler, http.MethodPut, "/api/v1/me/agents/"+readShown+"/state", map[string]any{"read_replies": replies}, person)
	}
	requireUnread := func(when string, want int) {
		t.Helper()
		if got := unreadReplies(t, scene.handler, person, readShown).UnreadReplies; got != want {
			t.Errorf("%s, the person has %d unread replies of the agent, want %d", when, got, want)
		}
	}
	requireUnread("before a mark", 1)
	refused, unknown := mark(public), mark(foreign)
	requireTaken(t, "mark another agent's message", unknown, http.StatusBadRequest)
	if differences := answerDifferences(refused, unknown, strings.NewReplacer(foreign, public)); len(differences) != 0 {
		t.Errorf("a message that hides its writer is refused apart from another agent's: %s", strings.Join(differences, "; "))
	}
	requireTaken(t, "mark one of each", mark(own, public), http.StatusBadRequest)
	requireUnread("after the refusals", 1)
	requireTaken(t, "mark the reply in the person's own conversation", mark(own), http.StatusOK)
	requireUnread("after the mark", 0)
}

// TestADirectThreadNamesNoAgentWhoseReplyHidesIt: the agent took the place of the session that a person wrote to, and
// answered with the credential of a project that Dispatch did not have yet. The listener then no longer says that it did.
func TestADirectThreadNamesNoAgentWhoseReplyHidesIt(t *testing.T) {
	t.Parallel()
	var replaced atomic.Bool
	replaced.Store(true)
	scene := newWriterScene(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/successors") {
			return false
		}
		successors := listenerwire.SessionSuccessors{Principal: "named:" + lateProject + ":" + brokerTestPerson, Successors: []string{}}
		if replaced.Load() {
			successors.Successors = append(successors.Successors, readShown)
		}
		if err := json.NewEncoder(w).Encode(successors); err != nil {
			t.Errorf("answer the successors: %v", err)
		}
		return true
	})
	person := followerReaders[0].login
	root := scene.posts.direct(t, readUnknown, map[string]any{"body": "Are you there?", "delivery": "btw"}, person)
	scene.write(t, lateCredential, http.MethodPost, "/api/v1/messages/"+root+"/reply", map[string]any{"attempt": 1, "body": "I took over."})
	replaced.Store(false)
	scene.addLateProject(t)
	token := mintPersonalToken(t, scene.handler, person, "threads", []string{}).Token
	read := func(session string) *httptest.ResponseRecorder {
		t.Helper()
		return bearerTokenRequest(t, scene.handler, http.MethodGet, "/api/v1/messages/"+root+"?session="+session, token, nil)
	}
	requireTaken(t, "with nothing private, name the agent that answered", read(readShown), http.StatusOK)
	scene.makePrivate(t)
	const never = "session-that-never-was-in-the-thread"
	refused := read(readShown)
	requireTaken(t, "name the agent whose reply hides it", refused, http.StatusForbidden)
	if differences := answerDifferences(refused, read(never), strings.NewReplacer(never, readShown)); len(differences) != 0 {
		t.Errorf("the agent whose reply hides it is refused apart from one that never was in the thread: %s", strings.Join(differences, "; "))
	}
}

// TestAHolderWithoutAStoredRowStaysForFullMembers: the holder's session has no row and no listener lists it, as once it
// has ended.
func TestAHolderWithoutAStoredRowStaysForFullMembers(t *testing.T) {
	t.Parallel()
	rig := newHiddenHolderRig(t, testServerOptions{})
	const ended = "role-session-that-ended"
	issue := rig.issue(t, brokerTestProject, "Held by a session that ended", nil)
	publishHoldersInside(t, rig, issue, issueRoleHolderSetEntry{Role: "architect", Session: ended, Claim: claimTokenOf(issue, "architect"), WorksStep: true})
	awaitBackgroundWrites(t, rig.served)
	forgetStoredSession(t, rig.database, ended)
	rig.makePrivate(t)
	paths := []string{"/api/v1/issues/{key}/collaborators", "/api/v2/issues/{key}/collaborators", "/api/v1/issues/{key}/events", "/api/v2/issues/{key}/events"}
	for _, path := range append(paths, roleHolderReads...) {
		path = strings.Replace(path, "{key}", issue, 1)
		for login, sees := range map[string]bool{brokerTestPerson: true, fullOutsider: true, secondOutsider: true, limitedOutsider: false} {
			if body := readRoleAnswerAs(t, rig, path, login).Body.String(); strings.Contains(body, ended) != sees {
				t.Errorf("%s reads %s as %s; it names the holder: %t, want %t", login, path, body, !sees, sees)
			}
		}
	}
}

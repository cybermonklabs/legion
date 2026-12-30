package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	harbourCode   = "4242"
	harbourAnswer = "One item says the harbour code is " + harbourCode + "."
)

type conversation struct {
	w      commandWitness
	as     http.Handler
	writer *recordedWriter
	script *atomic.Pointer[scriptedDecisions]
	last   string
}

func (w commandWitness) converse(t *testing.T, as http.Handler) *conversation {
	t.Helper()
	writer := &recordedWriter{answer: harbourAnswer}
	script := startChangePlanner(t, w.server, &scriptedDecisions{}, "", agentWrites(writer))
	return &conversation{w: w, as: as, writer: writer, script: script}
}

func (c *conversation) ask(t *testing.T, words, answer string, decisions *scriptedDecisions) string {
	t.Helper()
	c.script.Store(decisions)
	c.writer.say(answer)
	asked := c.writer.count()
	c.last = askAndWait(t, c.as, goingRunInput{Words: words, Line: "ask", Continues: c.last})
	return c.writer.since(asked)
}

func (c *conversation) file(t *testing.T, words string) string {
	t.Helper()
	c.script.Store(&scriptedDecisions{yes: []string{"op:create"}, picks: map[string]string{"project:$0": commandWitnessProject}})
	c.writer.say(`{"issues":[{"title":"Change the lock of the gate"}]}`)
	asked := c.writer.count()
	res := dispatchRequest(t, c.as, http.MethodPost, commandBarRuns, goingRunInput{Words: words, Line: "do", Continues: c.last}, "")
	requireCommandStatus(t, "start a change run", res, http.StatusCreated)
	c.last = decodeBody[struct{ ID string }](t, res).ID
	path := commandBarRuns + "/" + c.last
	testwait.Until(t, "the plan to wait for its person", func() (string, bool) {
		read := dispatchRequest(t, c.as, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", read, http.StatusOK)
		state := decodeBody[struct{ State string }](t, read).State
		if state == "failed" || state == "done" {
			t.Fatalf("the change run made no plan: %s", read.Body)
		}
		return state, state == "waiting"
	})
	requireCommandStatus(t, "stop the run", dispatchRequest(t, c.as, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
	return c.writer.since(asked)
}

func (c *conversation) requireEarlierAnswer(t *testing.T, when string, given bool) {
	t.Helper()
	for line, input := range map[string]string{
		"a question": c.ask(t, "and who wrote it", "Nothing more is written there.", &scriptedDecisions{}),
		"a change":   c.file(t, "file an issue for that in "+commandWitnessProject),
	} {
		if strings.Contains(input, harbourAnswer) != given {
			t.Errorf("%s, %s was given the earlier answer: %t, want %t; the model read:\n%s", when, line, !given, given, input)
		}
	}
}

func TestAnEarlierAnswerIsGivenOnlyWhileItsPersonMayReadAllItWasMadeFrom(t *testing.T) {
	t.Parallel()
	listing := &scriptedDecisions{yes: []string{"listing", "table"},
		picks: map[string]string{"scope": "all", "group": "project", "shape": "table", "status": "any", "assignee": "any", "label": "any"}}
	created := func(t *testing.T, w commandWitness, path string, body map[string]any) string {
		t.Helper()
		res := dispatchRequest(t, w.alice, http.MethodPost, path, body, "")
		requireCommandStatus(t, "write on "+path, res, http.StatusCreated)
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, res).ID
	}
	vaultIssue := func(t *testing.T, w commandWitness) string {
		return createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	}
	loseVault := func(t *testing.T, w commandWitness, _ string) {
		w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	}
	regainVault := func(t *testing.T, w commandWitness, _ string) {
		w.setVisibility(t, "VAULT", model.ProjectPublic, commandWitnessAlice)
	}
	remove := func(path string) func(*testing.T, commandWitness, string) {
		return func(t *testing.T, w commandWitness, id string) {
			if res := dispatchRequest(t, w.alice, http.MethodDelete, path+id, nil, ""); res.Code/100 != 2 {
				t.Fatalf("delete %s%s: HTTP %d %s", path, id, res.Code, res.Body)
			}
		}
	}
	for _, tc := range []struct {
		name, words  string
		decisions    *scriptedDecisions
		seed         func(*testing.T, commandWitness) string
		lose, regain func(*testing.T, commandWitness, string)
	}{
		{name: "an issue it named", words: "what is VAULT-1 about", decisions: &scriptedDecisions{}, seed: vaultIssue, lose: loseVault, regain: regainVault},
		{name: "a search", words: "harbour code east gate", decisions: &scriptedDecisions{}, seed: vaultIssue, lose: loseVault, regain: regainVault},
		{name: "a list", words: "how many issues does each project have", decisions: listing, seed: vaultIssue, lose: loseVault, regain: regainVault},
		{name: "a comment, deleted since", words: "what is FERRY-1 about", decisions: &scriptedDecisions{},
			seed: func(t *testing.T, w commandWitness) string {
				return created(t, w, "/api/v1/issues/FERRY-1/comments", map[string]any{"body": "The harbour code is " + harbourCode})
			}, lose: remove("/api/v1/comments/")},
		{name: "a message, deleted since", words: "what is FERRY-1 about", decisions: &scriptedDecisions{},
			seed: func(t *testing.T, w commandWitness) string {
				return created(t, w, "/api/v1/issues/FERRY-1/messages", map[string]any{"body": "The harbour code is " + harbourCode})
			}, lose: remove("/api/v1/messages/")},
		{name: "a document, deleted since", words: "what is FERRY-1 about", decisions: &scriptedDecisions{},
			seed: func(t *testing.T, w commandWitness) string {
				up := multipartRequest(t, w.alice, "/api/v1/issues/FERRY-1/artifacts", map[string]string{"name": "gate.txt"}, "gate.txt", "text/plain", []byte("The harbour code is "+harbourCode), "")
				requireCommandStatus(t, "attach a document", up, http.StatusCreated)
				return decodeBody[struct {
					Artifact struct {
						ID string `json:"id"`
					} `json:"artifact"`
				}](t, up).Artifact.ID
			}, lose: func(t *testing.T, w commandWitness, id string) {
				seedExec(t, w.db, "delete the document", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind": "user", "id": "alice"}')`, id)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
			seeded := tc.seed(t, w)
			c := w.converse(t, w.bob)
			if input := c.ask(t, tc.words, harbourAnswer, tc.decisions); !strings.Contains(input, harbourCode) {
				t.Fatalf("the first answer was not made from %s, so this reading sees nothing:\n%s", tc.name, input)
			}
			c.requireEarlierAnswer(t, "while bob may read it", true)
			tc.lose(t, w, seeded)
			c.requireEarlierAnswer(t, "after bob lost it", false)
			if tc.regain != nil {
				tc.regain(t, w, seeded)
				c.requireEarlierAnswer(t, "after bob got it back", true)
			}
		})
	}
}

func TestAnAnswerLeftOutOnceStaysOutForTheWholeConversation(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	c := w.converse(t, w.bob)
	c.ask(t, "harbour code east gate", harbourAnswer, &scriptedDecisions{})
	const again = "As I said, it is " + harbourCode + "."
	if input := c.ask(t, "say that again", again, &scriptedDecisions{}); !strings.Contains(input, harbourAnswer) {
		t.Fatalf("the second question was not given the first answer:\n%s", input)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	const after = "The winter timetable is on its way."
	for turn := 3; turn <= 11; turn++ {
		input := c.ask(t, "what is FERRY-1 about", after, &scriptedDecisions{})
		if strings.Contains(input, harbourCode) {
			t.Fatalf("question %d of the conversation was given what bob lost before question 3:\n%s", turn, input)
		}
		if turn > 3 && !strings.Contains(input, after) {
			t.Fatalf("question %d was not given the answer to question %d, which bob may read whole:\n%s", turn, turn-1, input)
		}
	}
}

func TestAFollowUpThroughATokenIsGivenOnlyWhatTheTokenReads(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	c := w.converse(t, w.alice)
	c.ask(t, "harbour code east gate", harbourAnswer, &scriptedDecisions{})
	c.requireEarlierAnswer(t, "from alice's browser", true)
	c.as = w.tokenFor(t, commandWitnessProject)
	c.requireEarlierAnswer(t, "through a token for "+commandWitnessProject+" alone", false)
}

func TestEveryReadOfTheCommandBarSaysWhatItsAnswersAreMadeFrom(t *testing.T) {
	t.Parallel()
	deploymentWide := map[string]bool{
		"/api/v1/whoami":   true,
		"/api/v2/me":       true,
		"/api/v2/projects": true,
	}
	sources := goingReadSources()
	bound := 0
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet || !goingAgentReadRoute(route.Pattern) {
			continue
		}
		bound++
		rows, listed := sources[route.Pattern]
		open := route.Sight == sightUntilPrivate || route.Sight == sightOpenOnly
		wide := deploymentWide[route.Pattern] || route.Sight == sightDeployment
		derived, decided := goingReadRowsOf(route)
		hand, byHand := goingReadSourcesByHand[route.Pattern]
		switch {
		case !listed:
			t.Errorf("the command bar reads %s, and neither its declaration nor goingReadSourcesByHand says what an answer from it is made from", route.Pattern)
		case byHand && decided && hand == derived:
			t.Errorf("goingReadSourcesByHand repeats what the declaration of %s says", route.Pattern)
		case rows.nothing && !wide:
			t.Errorf("%s answers rows of its own caller, so an answer from it is made from them and not from nothing", route.Pattern)
		case !rows.nothing && wide:
			t.Errorf("%s answers the same rows to every caller, so an answer from it should be made from nothing", route.Pattern)
		case rows.unheld != (route.Sight == sightUntilPrivate):
			t.Errorf("%s is %s and its rows say unheld = %t", route.Pattern, route.Sight, rows.unheld)
		case rows.open != open:
			t.Errorf("%s is %s, which answers a restricted member %t, and its rows say open = %t", route.Pattern, route.Sight, !open, rows.open)
		}
	}
	for pattern := range deploymentWide {
		if _, listed := sources[pattern]; !listed {
			t.Errorf("%s is named as a deployment-wide read, and the command bar reads no such route", pattern)
		}
	}
	if bound != len(sources) {
		t.Errorf("the command bar reads %d routes and goingReadSources lists %d", bound, len(sources))
	}
}

func TestAReadIsMadeFromWhatItsDeclarationNames(t *testing.T) {
	t.Parallel()
	routes := make(map[string]apiRoute)
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet {
			routes[route.Pattern] = route
		}
	}
	for pattern, want := range map[string]goingReadRows{
		"/api/v2/artifacts/{id}/comments":          {item: sourceDocument, kind: sourceComment, id: "id"},
		"/api/v2/issues/{key}/asks":                {kind: sourceAsk, replies: sourceComment, id: "id"},
		"/api/v2/agents/{session_id}/messages":     {kind: sourceMessage, id: "id", unheld: true, open: true},
		"/api/v2/agents":                           {kind: sourceSession, id: "session_id", unheld: true, open: true},
		"/api/v2/me/inbox":                         {id: "id", unheld: true, open: true, own: true},
		"/api/v2/me/definitions":                   {id: "id", own: true},
		"/api/v2/members":                          {id: "email", open: true},
		"/api/v2/search-records":                   {id: "id"},
		"/api/v2/issues/{key}/events":              {events: true, id: "id"},
		"/api/v2/limit-set":                        {nothing: true},
		"/api/v2/settings/text-model":              {nothing: true},
		"/api/v2/comments/{id}/corrections":        {item: sourceComment, id: "id"},
		"/api/v2/projects/{key}/legion/board":      {id: "id"},
		"/api/v2/artifacts/{id}/versions/{number}": {item: sourceDocument, id: "number"},
	} {
		route, declared := routes[pattern]
		if !declared {
			t.Errorf("no GET %s is declared", pattern)
			continue
		}
		if got, decided := goingReadRowsOf(route); !decided || got != want {
			t.Errorf("%s: its declaration says %+v (decided %t), want %+v", pattern, got, decided, want)
		}
	}
	for _, undecided := range []apiRoute{
		{routeRow: routeRow{Pattern: "/api/v2/results/{id}", Sight: sightPath, ProjectOf: projectPathResult, Kind: kindItem}},
		{routeRow: routeRow{Pattern: "/api/v2/stamps", Sight: sightFiltered, Kind: kindSingleton}},
		{routeRow: routeRow{Pattern: "/api/v2/files", Sight: sightFiltered, Kind: kindBytes}},
		{routeRow: routeRow{Pattern: "/api/v2/unclassed", Sight: sightUnset, Kind: kindCollection}},
	} {
		if rows, decided := goingReadRowsOf(undecided); decided {
			t.Errorf("%s decides its sources as %+v, want a row by hand", undecided.Pattern, rows)
		}
	}
}

func TestAReadSaysWhatAnAnswerFromItIsMadeFrom(t *testing.T) {
	t.Parallel()
	const one, two = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	for _, tc := range []struct {
		name, pattern, path, body, want string
		everyProject                    bool
	}{
		{name: "an issue and what it names", pattern: "/api/v2/issues/{key}", path: "/api/v2/issues/FERRY-1",
			body: `{"key":"FERRY-1","title":"SHOAL-9","parent":"VAULT-1","blocked_by":["REEF-2"]}`, want: `{"project":["FERRY","REEF","VAULT"]}`},
		{name: "a page of a list", pattern: "/api/v2/issues", path: "/api/v2/issues?limit=1",
			body: `{"items":[{"key":"FERRY-1"}],"total":37}`, want: `{"project":["FERRY"]}`, everyProject: true},
		{name: "a count of one project", pattern: "/api/v2/issues", path: "/api/v2/issues?limit=1&project=VAULT",
			body: `{"items":[],"total":37}`, want: `{"project":["VAULT"]}`},
		{name: "a project that holds nothing", pattern: "/api/v2/issues", path: "/api/v2/issues?project=VAULT",
			body: `{"items":[],"total":0}`, want: `{}`},
		{name: "a search", pattern: "/api/v2/search-results", path: "/api/v2/search-results?q=gate",
			body: `{"items":[{"kind":"document","id":"` + one + `","owner":{"kind":"document","project":"REEF"}},{"kind":"comment","id":"` + two + `","owner":{"key":"FERRY-1"}}]}`,
			want: `{"artifact":["` + one + `"],"comment":["` + two + `"],"project":["FERRY","REEF"]}`},
		{name: "a thread", pattern: "/api/v2/issues/{key}/messages", path: "/api/v2/issues/FERRY-1/messages",
			body: `{"items":[{"id":"` + one + `","replies":[{"id":"` + two + `"}]}],"total":1}`, want: `{"message":["` + one + `","` + two + `"],"project":["FERRY"]}`},
		{name: "events, one of a comment deleted before the read", pattern: "/api/v2/issues/{key}/events", path: "/api/v2/issues/FERRY-1/events",
			body: `{"items":[{"type":"comment.created","payload":{"id":"` + one + `","body":"Tides"}},{"type":"comment.created","payload":{"id":"` + two + `","deleted_at":"2026-11-02T09:00:00Z"}},{"type":"comment.deleted","payload":{"id":"` + two + `","deleted_at":"2026-11-02T09:00:00Z"}}]}`,
			want: `{"comment":["` + one + `"],"project":["FERRY"]}`},
		{name: "the list of people", pattern: "/api/v1/people", path: "/api/v1/people", body: `[{"name":"Ana","email":"ana@example.com"}]`, want: `{"open":["/api/v1/people"]}`},
		{name: "counts by project", pattern: "/api/v2/priorities", path: "/api/v2/priorities",
			body: `{"items":[],"total":0,"work_under_no_priority":{"by_project":{"VAULT":3}}}`, want: `{"open":["/api/v2/priorities"],"project":["VAULT"]}`},
		{name: "the text of a file", pattern: "/api/v2/artifacts/{id}/versions/{number}", path: "/api/v2/artifacts/" + one + "/versions/1",
			body: `The harbour code is 4242`, want: `{"artifact":["` + one + `"]}`},
		{name: "a route that the list does not name", pattern: "/api/v2/nowhere", path: "/api/v2/nowhere", body: `{}`, want: `{"unknown":["/api/v2/nowhere"]}`},
		{name: "the comments of a document", pattern: "/api/v2/artifacts/{id}/comments", path: "/api/v2/artifacts/" + one + "/comments",
			body: `{"items":[{"id":"` + two + `","body":"Tides"}],"total":1}`, want: `{"artifact":["` + one + `"],"comment":["` + two + `"]}`},
		{name: "a key that names no issue or project", pattern: "/api/v2/request-keys/{key}/received", path: "/api/v2/request-keys/VAULT-1/received",
			body: `{"received":true}`, want: `{}`},
		{name: "the issue a query names", pattern: "/api/v2/ci-verification", path: "/api/v2/ci-verification?issue=VAULT-1&owner=acme&repo=widgets&number=7&sha=" + strings.Repeat("a", 40),
			body: `{"verified_rev":"1","verified_stream":"2"}`, want: `{"project":["VAULT"]}`},
		{name: "a query that names no issue", pattern: "/api/v2/ci-verification", path: "/api/v2/ci-verification?issue=vault",
			body: `{"verified_rev":"1","verified_stream":"2"}`, want: `{"unknown":["/api/v2/ci-verification"]}`},
		{name: "a session's messages", pattern: "/api/v2/agents/{session_id}/messages", path: "/api/v2/agents/legion-ferry-1/messages",
			body: `{"items":[{"id":"` + one + `"}],"total":1}`, want: `{"message":["` + one + `"],"open":["/api/v2/agents/{session_id}/messages"],"session":["legion-ferry-1"]}`},
		{name: "a deployment-wide read", pattern: "/api/v2/limit-set", path: "/api/v2/limit-set", body: `{"project":"VAULT"}`, want: `{}`},
		{name: "the links to a block, which a document and a comment hold", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1%2Fspec%23b-abcdefgh",
			body: `{"node":{"kind":"block","id":"b-abcdefgh","project":"FERRY","text":"The harbour code is 4242.","parent":{"kind":"artifact","id":"` + one + `"}},` +
				`"items":[{"kind":"mentions","direction":"in","node":{"kind":"comment_block","id":"b-ijklmnop","parent":{"kind":"comment","id":"` + two + `"}}}],"total":1}`,
			want: `{"artifact":["` + one + `"],"comment":["` + two + `"],"open":["/api/v2/references"],"project":["FERRY"]}`},
		{name: "linked nodes of kinds the reader of sources does not know, or whose holder the answer leaves out", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"links","node":{"kind":"widget","id":"w1"}},{"kind":"links","node":{"kind":"role","id":"reviewer"}},` +
				`{"kind":"constrained_by","node":{"kind":"constraint","id":"` + one + `","parent":null}}],"total":3}`,
			want: `{"open":["/api/v2/references"],"project":["FERRY"],"unknown":["constraint","role","widget"]}`},
		{name: "linked nodes held by what the answer carries beside them", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"constrained_by","node":{"kind":"constraint","id":"` + one + `","project":"VAULT"}},` +
				`{"kind":"part_of","node":{"kind":"component","id":"HARBOUR/quay","project":"HARBOUR","parent":{"kind":"component","id":"DOCK/pier"}}},` +
				`{"kind":"part_of","node":{"kind":"lens","id":"` + two + `","parent":{"kind":"artifact","id":"` + one + `"}}}],"total":3}`,
			want: `{"artifact":["` + one + `"],"open":["/api/v2/references"],"project":["DOCK","FERRY","HARBOUR","VAULT"]}`},
		{name: "a linked person, a session's page and a lens kind", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","node":{"kind":"person","id":"carol@d.example"}},{"kind":"links","node":{"kind":"page","id":"session/legion-ferry-1"}},` +
				`{"kind":"links","node":{"kind":"page","id":"role/reviewer"}},{"kind":"kind","node":{"kind":"lens_kind","id":"trade-off"}}],"total":4}`,
			want: `{"open":["/api/v2/references"],"person":["carol@d.example"],"project":["FERRY"],"session":["legion-ferry-1"],"unknown":["page"]}`},
		{name: "blocks that name no holder but their address", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","block":{"kind":"block","id":"VAULT-2/spec#x","parent":null}},{"kind":"mentions","block":{"kind":"block","id":"notes#y"}}],"total":2}`,
			want: `{"open":["/api/v2/references"],"project":["FERRY","VAULT"],"unknown":["block"]}`},
		{name: "a linked node deleted before the read", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","node":{"kind":"comment_block","id":"b-x","deleted_at":"2026-11-02T09:00:00Z","parent":{"kind":"comment","id":"` + two + `"}}}],"total":1}`,
			want: `{"open":["/api/v2/references"],"project":["FERRY"]}`},
		{name: "the documents an ask names", pattern: "/api/v2/asks/{id}", path: "/api/v2/asks/" + one,
			body: `{"id":"` + one + `","scope_artifact_id":"` + two + `","block_artifact":{"id":"33333333-3333-4333-8333-333333333333","slug":"spec"},"question_document":"44444444-4444-4444-8444-444444444444"}`,
			want: `{"artifact":["22222222-2222-4222-8222-222222222222","33333333-3333-4333-8333-333333333333","44444444-4444-4444-8444-444444444444"],"ask":["` + one + `"]}`},
	} {
		sources := make(goingSources)
		everyProject := sources.readFrom(tc.pattern, tc.path, []byte(tc.body))
		if got, err := json.Marshal(sources); err != nil || string(got) != tc.want || everyProject != tc.everyProject {
			t.Errorf("%s: made from %s, every project %t (%v), want %s, %t", tc.name, got, everyProject, err, tc.want, tc.everyProject)
		}
	}
}

func TestAnAnswerFromAListThatIsOpenToAllIsKeptThoughItNamesAProjectItsReaderNeverSaw(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	seedExec(t, w.db, "work in both projects", `update issues set status = 'in_progress'`)
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	startBarRun(t, w.bob, goingRunInput{Words: "which work is under no priority", Line: "ask"})
	agent, listener := w.server.agentOf(ctx)
	claim, refusal := listener.claim(ctx, agentwire.ClaimRequest{Instance: "open-list-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	read, err := goingagent.NewWork(agent, *claim.Run).Question().Get(ctx, "Read the priorities", "/api/v2/priorities")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(read.Body), "VAULT") {
		t.Fatalf("GET /api/v2/priorities names no project that bob does not see, so goingReadSources must hold it and this test can go: %s", read.Body)
	}
	sights, err := w.server.goingRunSights(ctx, model.Actor{Kind: "user", ID: commandWitnessBob, Credential: personCredential, Proven: true}, []string{claim.Run.ID})
	if err != nil {
		t.Fatal(err)
	}
	if sight := sights[claim.Run.ID]; !sight.listed || sight.hidden || !sight.madeFrom[goingSource{sourceProject, commandWitnessProject}] {
		t.Fatalf("the run is seen as %+v, want a list that names %s and hides nothing", sight, commandWitnessProject)
	}
}

func startBarRun(t *testing.T, as http.Handler, input goingRunInput) string {
	t.Helper()
	res := dispatchRequest(t, as, http.MethodPost, commandBarRuns, input, "")
	requireCommandStatus(t, "start a run", res, http.StatusCreated)
	return decodeBody[struct{ ID string }](t, res).ID
}

func (w commandWitness) tokenFor(t *testing.T, project string) http.Handler {
	t.Helper()
	minted := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "for " + project, "projects": []string{project}}, "")
	requireCommandStatus(t, "mint a token for one project", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted).Token
	return http.HandlerFunc(func(res http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+token)
		w.handler.ServeHTTP(res, r.WithContext(t.Context()))
	})
}

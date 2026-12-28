package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const crossProjectQuestion = "Which cache do we drop first when the backlog grows?"

const crossProjectIssueSpec = "Weekly planning notes."

func crossProjectQueryTexts() []string {
	return []string{
		crossProjectQuestion,
		crossProjectQuestion + "\n",
		crossProjectQuestion + "\n" + crossProjectIssueSpec,
		crossProjectQuestion + "\n" + crossProjectIssueSpec + "\n",
	}
}

type crossProjectEmbedder struct {
	*fakeEmbedder
	mu     sync.Mutex
	held   chan struct{}
	called chan struct{}
}

func newCrossProjectEmbedder() *crossProjectEmbedder {
	return &crossProjectEmbedder{fakeEmbedder: &fakeEmbedder{vectors: map[string][]float32{}}}
}

func (e *crossProjectEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	held, called := e.held, e.called
	e.mu.Unlock()
	if held != nil {
		select {
		case called <- struct{}{}:
		default:
		}
		select {
		case <-held:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return e.fakeEmbedder.Embed(ctx, texts, inputType)
}

func (e *crossProjectEmbedder) hold() (called <-chan struct{}, release func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	held := make(chan struct{})
	e.held, e.called = held, make(chan struct{}, 1)
	return e.called, sync.OnceFunc(func() { close(held) })
}

type failingCrossProjectRead struct {
	mu  sync.Mutex
	err error
}

func (f *failingCrossProjectRead) read(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *failingCrossProjectRead) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func crossProjectAsker(
	t *testing.T, handler http.Handler, database *store.Store, embedder *crossProjectEmbedder, project string,
) (target, own, host, hostArtifact string) {
	t.Helper()
	createSuggestionProject(t, handler, project)
	const targetTitle, targetSpec = "Harbour crane rota drifts", "The crane rota slips by one shift each month."
	embedder.vectors[issueEmbeddingText(targetTitle, targetSpec)] = angledVector(0.85, 9)
	target = createSearchIssue(t, handler, project, targetTitle, targetSpec)
	own = createSearchIssue(t, handler, project, "Our own settled questions", "Questions this project settled itself.")
	seedAnsweredQuestion(t, handler, database, embedder, own,
		"Which cache does this project drop first when the backlog grows?",
		"We drop the rendered page cache first, and keep the index cache.", 0.95, 10)
	spec := "# Spec\n\n" + crossProjectIssueSpec + "\n"
	issue := createAdviceIssue(t, handler, project, "Weekly rota planning", &spec)
	return target, own, issue.Key, issue.PrimaryArtifactID
}

func seedAnsweredQuestion(
	t *testing.T, handler http.Handler, database *store.Store, embedder *crossProjectEmbedder,
	issueKey, question, answer string, similarity float64, axis int,
) string {
	t.Helper()
	creationQuestion, legacy := text.HeadUnits16(question, maxAskInputUnits)
	id := createSearchAsk(t, handler, issueKey, creationQuestion, "Yes", "No")
	if legacy {
		seedExec(t, database, "an earlier build's ask question",
			`update asks set question = $2 where id = $1::uuid`, id, question)
	}
	answerSearchAsk(t, handler, id, map[string]any{"text": answer})
	embedWindowsAs(t, database, embedder.fakeEmbedder, "ask_part", "ask/"+id, angledVector(similarity, axis))
	return id
}

func crossProjectInput(project string) relatedInput {
	return relatedInput{project: project, text: crossProjectQuestion, title: crossProjectQuestion, question: true, viewer: fixedRelatedViewer(everyProjectViewer)}
}

func crossProjectCheckOnTheSide(ctx context.Context, srv *server, project string) <-chan *displaymodel.Suggestions {
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		answered <- srv.relatedCheck(withHeldViewer(ctx, everyProjectViewer), crossProjectInput(project))
	}()
	return answered
}

func crossProjectCheckHeld(t *testing.T, deps Deps, project string) *displaymodel.Suggestions {
	t.Helper()
	return testwait.Receive(t, "the related-item check of "+project+" to answer",
		crossProjectCheckOnTheSide(context.Background(), directServer(deps), project))
}

var checkStart = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

func crossProjectItemIDs(items []displaymodel.WriteSuggestion) []string {
	ids := make([]string, len(items))
	for index, item := range items {
		ids[index] = item.ID
	}
	return ids
}

func relatedItemIDs(items []displaymodel.WriteSuggestion) []string {
	ids := make([]string, len(items))
	for index, item := range items {
		ids[index] = item.Kind + ":" + item.ID
	}
	return ids
}

func crossAdvice(t *testing.T, what string, response *httptest.ResponseRecorder) *displaymodel.Suggestions {
	t.Helper()
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	var envelope struct {
		Advice *struct {
			Suggestions *displaymodel.Suggestions `json:"suggestions"`
		} `json:"advice"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	if envelope.Advice == nil || envelope.Advice.Suggestions == nil {
		t.Fatalf("%s: advice.suggestions missing: %s", what, response.Body.String())
	}
	return envelope.Advice.Suggestions
}

func crossRouteSuggestions(t *testing.T, what string, response *httptest.ResponseRecorder) *displaymodel.Suggestions {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return decodeBody[*displaymodel.Suggestions](t, response)
}

func askStateAndAnswer(t *testing.T, database *store.Store, askID string) (kind, state, text string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select kind, state, coalesce(answer->>'text', '') from asks where id = $1`, askID,
	).Scan(&kind, &state, &text); err != nil {
		t.Fatalf("read the ask %s: %v", askID, err)
	}
	return kind, state, text
}

func embeddedAskWindows(t *testing.T, database *store.Store, askID string) int {
	t.Helper()
	var windows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from embeddings
		 where kind = 'ask_part' and split_part(id, '#', 1) = $1 and embedding is not null`,
		"ask/"+askID).Scan(&windows); err != nil {
		t.Fatalf("count the windows of the ask %s: %v", askID, err)
	}
	return windows
}

func askWindowsHold(t *testing.T, database *store.Store, askID, phrase string) bool {
	t.Helper()
	for _, text := range windowTexts(t, database, "ask_part", "ask/"+askID) {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// A question write offers the answered question of another project, and a write that is not a
// question offers none. The five forms the check runs in are all here: an ask create, a new
// ask block and the POST form of the related route are questions to a person; an issue
// create and the GET form are not.
//
// Each form's answer also says it searched by meaning and keywords and lists the asking
// project's target issue, which shares no word with the question and can only be found by
// meaning: that is what says the check embedded the text this case mapped, so a form offering no
// cross-project item is one the rule left out rather than one whose vector missed.
//
// What each form offers is the verdict here, not how long its check waits on its meaning half:
// the server takes the test's give-up (meaningVerdictBound) for the check's bounds and for the
// write's search budget. On the held clock a deadline that wall time passed before the check
// armed it fires at once, and a write's budget runs from its commit, so on a busy machine that
// budget would answer the three writes by keywords alone.
// If this test fails because it is brittle, delete it.
func TestCrossProjectRelatedOffersAnAnsweredQuestionToQuestionWritesOnly(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held(), relatedBound: meaningVerdictBound(t)})
	served.writeSearchBudget = meaningVerdictBound(t)
	target, own, host, hostArtifact := crossProjectAsker(t, handler, database, embedder, "XASK")
	createSuggestionProject(t, handler, "XOTH")
	owner := createSearchIssue(t, handler, "XOTH", "Backlog runbook", "What to do when the backlog grows.")
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)

	params := url.Values{"title": {crossProjectQuestion}}
	got := crossRouteSuggestions(t, "GET related", dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/projects/XASK/related?"+params.Encode(), nil, "alice"))
	if got.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(got.Related), target) {
		t.Fatalf("the GET form = %+v, want it searched by meaning and keywords and listed %s", got, target)
	}
	if len(got.OtherProjects) != 0 {
		t.Fatalf("the GET form offered %+v, want no answered question of another project", got.OtherProjects)
	}

	posted := crossRouteSuggestions(t, "POST related", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/projects/XASK/related", map[string]any{"title": crossProjectQuestion}, "alice"))
	if posted.Search != relatedMeaningAndKeywords || posted.Outcome != relatedFound {
		t.Fatalf("the POST form = %+v, want found by meaning and keywords", posted)
	}
	if !slices.Equal(relatedItemIDs(posted.Related), relatedItemIDs(got.Related)) || len(posted.Related) == 0 {
		t.Fatalf("the POST form's items = %v, want the GET form's %v unchanged and ahead of the other project's",
			relatedItemIDs(posted.Related), relatedItemIDs(got.Related))
	}
	if ids := crossProjectItemIDs(posted.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("the POST form offered %v, want the one answered question %s of XOTH", ids, offered)
	}
	item := posted.OtherProjects[0]
	if item.Kind != "ask" || item.Owner.Project != "XOTH" || item.Owner.Key != owner {
		t.Fatalf("the offered item = %+v, want the ask of %s, carrying its project XOTH", item, owner)
	}
	if item.Ask == nil || item.Ask.State != "answered" || item.Snippet != "" {
		t.Fatalf("the offered item = %+v, want the answered state without a snippet", item)
	}
	for _, related := range posted.Related {
		if related.ID == offered || related.Owner.Project == "XOTH" {
			t.Fatalf("related = %+v, want the other project's answered question in other_projects alone", posted.Related)
		}
	}
	for _, item := range posted.OtherProjects {
		if item.Owner.Project == "XASK" {
			t.Fatalf("offered %+v, want nothing of the asking project: the leg reads the other projects", item)
		}
	}
	if !slices.Contains(relatedOwnerKeys(posted.Related), own) {
		t.Fatalf("related = %v, want the asking project's own answered question (%s) among the same-project items",
			relatedOwnerKeys(posted.Related), own)
	}

	none := crossRouteSuggestions(t, "POST related excluding the target", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/projects/XASK/related", map[string]any{
			"title": crossProjectQuestion, "exclude_issues": []string{target, own},
		}, "alice"))
	if none.Outcome != relatedNone || len(none.Related) != 0 {
		t.Fatalf("the check with %s left out = %+v, want the outcome none its own project decides", target, none)
	}
	if ids := crossProjectItemIDs(none.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("the check with %s left out offered %v, want %s still", target, ids, offered)
	}

	created := crossAdvice(t, "the ask create", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+host+"/asks", map[string]any{"question": crossProjectQuestion}, "alice"))
	if created.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(created.Related), target) {
		t.Fatalf("the ask create = %+v, want it searched by meaning and keywords and listed %s", created, target)
	}
	if ids := crossProjectItemIDs(created.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("the ask create offered %v, want %s", ids, offered)
	}

	filed := crossAdvice(t, "the issue create", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "XASK", "title": crossProjectQuestion, "spec": crossProjectIssueSpec, "force": true,
	}, "alice"))
	if filed.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(filed.Related), target) {
		t.Fatalf("the issue create = %+v, want it searched by meaning and keywords and listed %s", filed, target)
	}
	if len(filed.OtherProjects) != 0 {
		t.Fatalf("the issue create offered %+v, want no answered question of another project", filed.OtherProjects)
	}

	checks, present := decisionBlockChecksOf(t, editDocument(t, handler, hostArtifact,
		insertAtEnd(":::ask{#evict}\n"+crossProjectQuestion+"\n:::")))
	if !present || len(checks) != 1 || checks[0].Suggestions == nil {
		t.Fatalf("decision_block_checks = %+v (present %t), want one with its suggestions", checks, present)
	}
	block := checks[0].Suggestions
	if ids := crossProjectItemIDs(block.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("the ask block offered %v, want %s", ids, offered)
	}
	t.Logf("measured: the ask create, the ask block and the POST form each offered the ask %s of XOTH at cosine 0.90; "+
		"the issue create and the GET form offered none, both having searched by meaning and keywords and listed %s",
		offered, target)
}

// Only an answered question whose answer carries text is offered. Six asks of the other project
// stand nearer the question than the one that qualifies and none of them is offered: one nobody
// answered, one answered with a chosen option and no text, one answered with a blank text, one
// resolved after it was answered with text, one request to approve a document, and one
// answered question below the meaning floor.
//
// Each of the six carries a vector of its own, which the case counts first: what leaves them out
// is the statement's rule, not a missing row.
func TestCrossProjectRelatedSkipsAsksThatDoNotQualify(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	target, _, _, _ := crossProjectAsker(t, handler, database, embedder, "XQUAL")
	createSuggestionProject(t, handler, "XANS")
	spec := "# Spec\n\nHow the backlog is drained.\n"
	owner := createAdviceIssue(t, handler, "XANS", "Backlog drain notes", &spec)

	unanswered := createSearchAsk(t, handler, owner.Key, "Which queue do we drain first at peak?", "Yes", "No")
	embedWindowsAs(t, database, embedder.fakeEmbedder, "ask_part", "ask/"+unanswered, angledVector(0.95, 2))

	optionOnly := createSearchAsk(t, handler, owner.Key, "Do we drain the queue nightly?", "Yes", "No")
	answerSearchAsk(t, handler, optionOnly, map[string]any{"selected": []string{"Yes"}})
	embedWindowsAs(t, database, embedder.fakeEmbedder, "ask_part", "ask/"+optionOnly, angledVector(0.94, 3))

	blankText := createSearchAsk(t, handler, owner.Key, "Do we drain the queue each morning?", "Yes", "No")
	answerSearchAsk(t, handler, blankText, map[string]any{"selected": []string{"Yes"}, "text": "   "})
	embedWindowsAs(t, database, embedder.fakeEmbedder, "ask_part", "ask/"+blankText, angledVector(0.93, 4))

	resolved := seedAnsweredQuestion(t, handler, database, embedder, owner.Key,
		"Which buffer do we flush when the backlog grows?",
		"Flush the write buffer; the read buffer refills itself.", 0.92, 5)
	retraction := model.AskResolution{
		Kind: "resolved", Reason: "the document moved on", Actor: model.Actor{Kind: "user", ID: "alice"}, At: time.Now().UTC(),
	}
	retracted := asks.Recorded(asks.StateResolved, nil, &retraction)
	retracted.Who, retracted.At, retracted.Event = retraction.Actor, retraction.At, graphstore.NoEvent
	settleAskAsTheCatchUp(t, database, resolved, retracted)
	if tag, err := database.Pool.Exec(context.Background(),
		`update ask_block_state set owed_at = null, windows_owed_at = null where ask_id = $1`,
		resolved); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("clear the index marks of the settled ask %s: %v (%d rows)", resolved, err, tag.RowsAffected())
	}

	requested := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{"actor": sessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	approval := decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, requested).Ask.ID
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+approval+"/answer", map[string]any{
		"selected": []string{"Request changes"}, "text": "Say which cache the drain empties first.",
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the approval request: status=%d body=%s", answered.Code, answered.Body.String())
	}
	embedWindowsAs(t, database, embedder.fakeEmbedder, "ask_part", "ask/"+approval, angledVector(0.91, 6))

	belowFloor := seedAnsweredQuestion(t, handler, database, embedder, owner.Key,
		"Which log do we trim when the disk fills?",
		"Trim the debug log first; the audit log is kept whole.", 0.1, 7)
	keeper := seedAnsweredQuestion(t, handler, database, embedder, owner.Key,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.5, 8)
	processAllPending(t, database, embedder)

	for _, ask := range []struct {
		what string
		id   string
	}{
		{"the unanswered question", unanswered}, {"the question answered with an option alone", optionOnly},
		{"the question answered with a blank text", blankText}, {"the resolved question", resolved},
		{"the request to approve a document", approval}, {"the question below the meaning floor", belowFloor},
		{"the question that qualifies", keeper},
	} {
		if windows := embeddedAskWindows(t, database, ask.id); windows == 0 {
			t.Fatalf("%s (%s) carries no embedded window; the case would prove nothing about the rule", ask.what, ask.id)
		}
	}
	if kind, state, _ := askStateAndAnswer(t, database, resolved); kind != "question" || state != "resolved" {
		t.Fatalf("the resolved ask = (%s, %s), want a resolved question", kind, state)
	}
	if !askWindowsHold(t, database, resolved, "the read buffer refills itself") {
		t.Fatalf("the resolved ask %s holds no window carrying its answer; "+
			"its state is then not what leaves it out of the offer", resolved)
	}
	if kind, state, text := askStateAndAnswer(t, database, approval); kind != "approval" || state != "answered" || text == "" {
		t.Fatalf("the approval ask = (%s, %s, answer text %q), want an answered approval carrying text", kind, state, text)
	}
	if _, _, text := askStateAndAnswer(t, database, blankText); strings.TrimSpace(text) != "" {
		t.Fatalf("the blank-text answer holds %q, want only whitespace", text)
	}

	suggestions := crossProjectCheckHeld(t, deps, "XQUAL")
	if suggestions.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := crossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{keeper}) {
		t.Fatalf("offered %v, want the one answered question with text, %s, alone", ids, keeper)
	}
	t.Logf("measured: of seven asks of XANS, each carrying an embedded window, only %s (cosine 0.50) was offered; "+
		"the unanswered (0.95), option-only (0.94), blank-text (0.93), resolved (0.92) and approval (0.91) asks all "+
		"stood nearer and were left out, and the answered question at cosine 0.10 is under the %.2f floor",
		keeper, searchMeaningFloor)
}

// An ask whose question and whose answer both match is offered once. Its parts are longer than
// one window holds (itemblocks.WindowTextChars is 1200), so it has more than one row of
// embeddings of kind ask_part and the leg must fold them to the ask; the case counts those rows
// first and fails below two, since a short ask makes one window and would pass without
// exercising the fold.
func TestCrossProjectRelatedOffersAnAskMatchedThroughTwoPartsOnce(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	target, _, _, _ := crossProjectAsker(t, handler, database, embedder, "XTWO")
	createSuggestionProject(t, handler, "XLONG")
	owner := createSearchIssue(t, handler, "XLONG", "Cache sizing review", "How each cache is sized.")
	question := "Which cache do we drop first when the backlog grows? " +
		strings.Repeat("The page cache holds the rendered pages a reader asks for most often. ", 20)
	answer := "Drop the page cache first. " +
		strings.Repeat("The index cache is dearer to rebuild, since every shard is read again. ", 20)
	if len(question) < itemblocks.WindowTextChars || len(answer) < itemblocks.WindowTextChars {
		t.Fatalf("the seeded question (%d chars) and answer (%d chars) must each be longer than a window of %d",
			len(question), len(answer), itemblocks.WindowTextChars)
	}
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner, question, answer, 0.9, 2)
	processAllPending(t, database, embedder)

	windows := embeddedAskWindows(t, database, offered)
	if windows < 2 {
		t.Fatalf("the ask %s holds %d embedded ask_part window(s), want at least two: "+
			"one window would let the case pass without exercising the fold", offered, windows)
	}
	suggestions := crossProjectCheckHeld(t, deps, "XTWO")
	if suggestions.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := crossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("offered %v, want the ask %s once", ids, offered)
	}
	t.Logf("measured: the ask %s holds %d windows of kind ask_part, each at cosine 0.90, and is offered once", offered, windows)
}

// Two qualifying answered questions of one issue are both offered: the leg offers asks, and
// nothing folds them to their owner the way the same-project items are folded.
func TestCrossProjectRelatedOffersTwoQualifyingAsksOfOneIssue(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	target, _, _, _ := crossProjectAsker(t, handler, database, embedder, "XPAIR")
	createSuggestionProject(t, handler, "XONE")
	owner := createSearchIssue(t, handler, "XONE", "Backlog drain review", "One issue, two settled questions.")
	first := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	second := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"Which buffer do we flush when the backlog grows?",
		"Flush the write buffer; the read buffer refills itself.", 0.8, 3)
	processAllPending(t, database, embedder)

	suggestions := crossProjectCheckHeld(t, deps, "XPAIR")
	if suggestions.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := crossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{first, second}) {
		t.Fatalf("offered %v, want both asks of %s: %s (0.90) then %s (0.80)", ids, owner, first, second)
	}
	for _, item := range suggestions.OtherProjects {
		if item.Owner.Key != owner || item.Owner.Project != "XONE" {
			t.Fatalf("the offered item %+v, want it owned by %s of XONE", item, owner)
		}
	}
	t.Logf("measured: both answered questions of %s were offered, at cosine 0.90 and 0.80", owner)
}

// At most two are offered, and they are the two nearest in meaning: four answered questions of
// the other project qualify, at cosine 0.90, 0.80, 0.70 and 0.60.
// If this test fails because it is brittle, delete it.
func TestCrossProjectRelatedOffersAtMostTwoAndTheNearest(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	target, _, _, _ := crossProjectAsker(t, handler, database, embedder, "XBEST")
	createSuggestionProject(t, handler, "XFOUR")
	owner := createSearchIssue(t, handler, "XFOUR", "Backlog questions", "Four settled questions.")
	questions := []struct {
		question, answer string
		similarity       float64
		axis             int
	}{
		{"When the backlog grows, which store do we empty first?", "Empty the page store first.", 0.9, 2},
		{"Which buffer do we flush when the backlog grows?", "Flush the write buffer first.", 0.8, 3},
		{"Which log do we trim when the backlog grows?", "Trim the debug log first.", 0.7, 4},
		{"Which shard do we move when the backlog grows?", "Move the coldest shard first.", 0.6, 5},
	}
	seeded := make([]string, 0, len(questions))
	for _, seed := range questions {
		seeded = append(seeded, seedAnsweredQuestion(t, handler, database, embedder, owner,
			seed.question, seed.answer, seed.similarity, seed.axis))
	}
	processAllPending(t, database, embedder)

	suggestions := crossProjectCheckHeld(t, deps, "XBEST")
	if suggestions.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := crossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, seeded[:suggestionOtherProjectCount]) {
		t.Fatalf("offered %v, want the %d nearest of the four: %v", ids, suggestionOtherProjectCount, seeded[:suggestionOtherProjectCount])
	}
	t.Logf("measured: of four qualifying asks at cosine 0.90, 0.80, 0.70 and 0.60, the %d offered were the 0.90 and the 0.80",
		suggestionOtherProjectCount)
}

// The leg reads the embedding the stage already made: one check whose cross-project item is
// offered costs exactly one query embedding, which is queryEmbeddingCalls calls of the embedder
// (queryEmbedders), so a leg that embedded again would double them. The check runs on the
// server's held clock (crossProjectCheckHeld), and so do the seed writes' checks
// (clocktest.Held), so each returns only once its meaning stage has embedded, and none embeds
// inside the count.
func TestCrossProjectRelatedMakesNoSecondEmbeddingCall(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	crossProjectAsker(t, handler, database, embedder, "XONCE")
	createSuggestionProject(t, handler, "XCALL")
	owner := createSearchIssue(t, handler, "XCALL", "Backlog runbook", "What to do when the backlog grows.")
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)

	before := embedderCalls(embedder.fakeEmbedder)
	suggestions := crossProjectCheckHeld(t, deps, "XONCE")
	calls := embedderCalls(embedder.fakeEmbedder) - before
	if ids := crossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("offered %v, want %s: a check that offered nothing would say nothing about the call count", ids, offered)
	}
	if calls != queryEmbeddingCalls {
		t.Fatalf("the check called the embedder %d times, want one query embedding's %d: the leg reuses the stage's embedding", calls, queryEmbeddingCalls)
	}
	t.Logf("measured: one check that offered the ask %s cost %d calls of the embedder, one query embedding", offered, calls)
}

// With the embedder answering nothing inside the allowance, the check has no vector: it answers
// its keyword search's result, says the meaning search did not answer in time, and offers no
// answered question of another project.
//
// Production's meaning allowance is what ends the silent check's meaning search, on a fake clock
// the case moves: the embedder holds the check's call until its context ends, and the case moves
// the clock from the check's start to the meaning deadline the check armed, in one step, only once
// the keyword stage has answered. Before that deadline fires, a check that waits for it reads its
// clock twice, at its start and at the keyword stage's answer, which comes a database round trip
// after the term pick; the check's wait for its meaning deadline follows that pick. Its own
// allowance lies past that deadline on the same clock, which the case never moves to.
func TestCrossProjectRelatedWithoutAnEmbeddingOffersNothing(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	createSuggestionProject(t, handler, "XQUIET")
	keyword := createSearchIssue(t, handler, "XQUIET", "Cache drop order for the backlog", "")
	createSuggestionProject(t, handler, "XSILENT")
	owner := createSearchIssue(t, handler, "XSILENT", "Backlog runbook", "What to do when the backlog grows.")
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)
	if ids := crossProjectItemIDs(crossProjectCheckHeld(t, deps, "XQUIET").OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("offered %v while the embedder answered, want %s", ids, offered)
	}

	clock := clocktest.New(checkStart)
	var reads atomic.Int64
	silent := directServer(deps)
	silent.deps.Clock = clocktest.WithNow(clock, func() time.Time {
		at := clock.Now()
		reads.Add(1)
		return at
	})
	called, release := embedder.hold()
	testcleanup.Add(t, release)
	type checked struct {
		suggestions *displaymodel.Suggestions
		record      relatedRecord
	}
	answered := make(chan checked, 1)
	go func() {
		suggestions, record := silent.runRelatedCheck(withHeldViewer(context.Background(), everyProjectViewer), crossProjectInput("XQUIET"), checkStart)
		answered <- checked{suggestions: suggestions, record: record}
	}()
	testwait.Receive(t, "the check's call of the embedder", called)
	meaningDeadline := checkStart.Add(relatedMeaningAllowance)
	clock.AwaitArmedAt(t, "the check's meaning deadline", meaningDeadline)
	testwait.Until(t, "the keyword stage's answer, the check's second read of its clock", func() (int64, bool) {
		read := reads.Load()
		return read, read >= 2
	})
	clock.Set(meaningDeadline)
	check := testwait.Receive(t, "the check's answer once its clock reached the meaning deadline", answered)
	suggestions := check.suggestions
	if suggestions.Search != relatedKeywordsOnly ||
		suggestions.SearchNote != "meaning search did not answer within 3s" {
		t.Fatalf("suggestions = %+v, want the keyword result and the note that meaning search did not answer", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), keyword) {
		t.Fatalf("related = %+v, want the keyword match %s to stand", suggestions.Related, keyword)
	}
	if len(suggestions.OtherProjects) != 0 {
		t.Fatalf("offered %+v, want none: with no vector there is nothing to search another project by", suggestions.OtherProjects)
	}
}

// The cross-project query alone overrunning costs the check nothing but its own items: the
// answer holds the fused same-project items, says it searched by meaning and keywords, carries
// no cross-project item, and the check is recorded as made.
//
// The grace, and nothing later, ends the check's wait for the leg. The server runs production's
// meaning allowance and grace on a fake clock that stands still through the seeding, so the write's
// check starts at checkStart and arms its meaning deadline relatedMeaningAllowance after it. The
// write's search budget, which ends that wait too and in production ends before the grace, takes
// the test's give-up (meaningVerdictBound), past the clock's one move. The case holds the write's
// leg until it releases it, whatever the leg's context does, so only the grace can end the check's
// wait for it: the check arms that grace crossProjectGrace after its start once the meaning stage
// has answered, and the case moves the clock from that start to the grace in one step, short of
// the meaning deadline. The write then answers, the check has ended the leg's context with the
// meaning deadline still ahead.
func TestCrossProjectRelatedQueryOverrunningKeepsTheOneProjectAnswer(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	clock := clocktest.New(checkStart)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, clock: clock})
	served.writeSearchBudget = meaningVerdictBound(t)
	held := newHeldCrossProjectRead(t)
	served.beforeCrossProjectRead = held.read
	target, _, host, _ := crossProjectAsker(t, handler, database, embedder, "XSLOW")
	createSuggestionProject(t, handler, "XLATE")
	owner := createSearchIssue(t, handler, "XLATE", "Backlog runbook", "What to do when the backlog grows.")
	seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)

	body, err := json.Marshal(map[string]any{"question": crossProjectQuestion})
	if err != nil {
		t.Fatalf("encode the ask: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+host+"/asks", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	request = request.WithContext(context.WithValue(request.Context(), heldReadKey{}, true))
	responded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		responded <- recorder
	}()
	leg := held.next(t)
	grace, meaningDeadline := checkStart.Add(crossProjectGrace), checkStart.Add(relatedMeaningAllowance)
	clock.AwaitArmedAt(t, "the check's grace for its cross-project leg", grace)
	clock.Set(grace)
	response := testwait.Receive(t, "the ask create's answer once its clock reached the grace", responded)
	created := crossAdvice(t, "the ask create", response)
	if created.Outcome != relatedFound || created.Search != relatedMeaningAndKeywords || created.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords, with no note", created)
	}
	if !slices.Contains(relatedOwnerKeys(created.Related), target) {
		t.Fatalf("related = %+v, want the fused same-project items, %s among them", created.Related, target)
	}
	if len(created.OtherProjects) != 0 || created.Missing != "" {
		t.Fatalf("suggestions = %+v, want no cross-project item and nothing missing", created)
	}
	rows := readRelatedCheckRows(t, database, "source_ask_id = $1", decodeBody[model.Ask](t, response).ID)
	if len(rows) != 1 || rows[0].Outcome == relatedNotMade || rows[0].Reason != nil ||
		rows[0].Search == nil || *rows[0].Search != relatedMeaningAndKeywords {
		t.Fatalf("related_checks = %+v, want one row made, searched by meaning and keywords, with no reason", rows)
	}
	testwait.Receive(t, "the end of the leg's context", leg.ctx.Done())
	if err := leg.ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("once the write answered, its leg's context read %v, want %v: the check did not end the leg when its grace ran out, with the meaning deadline %v still ahead",
			err, context.Canceled, meaningDeadline)
	}
	held.release()
}

// A cross-project query that fails leaves the same answer, and records no reason: the leg is
// offered beside the check's own result and never decides it. The answer is the verdict, not how
// long the check waits on its meaning half: the server takes the test's give-up
// (meaningVerdictBound) for the check's bounds and for the write's search budget, which
// runs from the commit on the held clock, so a busy machine does not answer the ask create by
// keywords alone.
func TestCrossProjectRelatedQueryFailingKeepsTheOneProjectAnswer(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held(), relatedBound: meaningVerdictBound(t)})
	served.writeSearchBudget = meaningVerdictBound(t)
	failing := &failingCrossProjectRead{}
	served.beforeCrossProjectRead = failing.read
	target, _, host, _ := crossProjectAsker(t, handler, database, embedder, "XFAIL")
	createSuggestionProject(t, handler, "XBROKE")
	owner := createSearchIssue(t, handler, "XBROKE", "Backlog runbook", "What to do when the backlog grows.")
	seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)

	failing.fail(errors.New("the other projects' read failed"))
	response := dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+host+"/asks", map[string]any{"question": crossProjectQuestion}, "alice")
	created := crossAdvice(t, "the ask create", response)
	if created.Outcome != relatedFound || created.Search != relatedMeaningAndKeywords || created.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want found by meaning and keywords, with no note", created)
	}
	if !slices.Contains(relatedOwnerKeys(created.Related), target) || len(created.OtherProjects) != 0 {
		t.Fatalf("suggestions = %+v, want the same-project items with %s among them and no cross-project item", created, target)
	}
	rows := readRelatedCheckRows(t, database, "source_ask_id = $1", decodeBody[model.Ask](t, response).ID)
	if len(rows) != 1 || rows[0].Outcome == relatedNotMade || rows[0].Reason != nil {
		t.Fatalf("related_checks = %+v, want one row made, with no reason recorded", rows)
	}
}

type heldReadKey struct{}

type heldRead struct {
	ctx context.Context
}

type heldCrossProjectRead struct {
	reads    chan heldRead
	released chan struct{}
	free     sync.Once
}

func newHeldCrossProjectRead(t *testing.T) *heldCrossProjectRead {
	held := &heldCrossProjectRead{reads: make(chan heldRead, 1), released: make(chan struct{})}
	testcleanup.Add(t, held.release)
	return held
}

func (h *heldCrossProjectRead) read(ctx context.Context) error {
	if ctx.Value(heldReadKey{}) == nil {
		return nil
	}
	select {
	case h.reads <- heldRead{ctx: ctx}:
	default:
	}
	<-h.released
	return errors.New("the held cross-project read was released")
}

func (h *heldCrossProjectRead) release() { h.free.Do(func() { close(h.released) }) }

func (h *heldCrossProjectRead) next(t *testing.T) heldRead {
	t.Helper()
	return testwait.Receive(t, "the check's cross-project leg to come to its read", h.reads)
}

// The boundary: the same-project query answers inside the meaning allowance with less than the
// grace left. The check runs production's meaning allowance and grace on a fake clock the case
// moves, from checkStart. The embedder holds the check's call until the clock stands half a grace
// short of the meaning deadline, so the grace the check arms for its leg once the meaning stage has
// answered would end past that deadline, and the leg never answers on its own: only the meaning
// deadline can end the check's wait for the leg. The check had not answered while the clock stood
// short of the meaning deadline, its answer once the clock reached it is still meaning and keywords
// with the same-project items whole, and the leg's context was ended by that deadline: the grace
// was cut at it, not sooner and not later.
func TestCrossProjectRelatedAnswersWithLessThanTheGraceLeft(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	held := newHeldCrossProjectRead(t)
	clock := clocktest.New(checkStart)
	srv := directServer(deps)
	srv.deps.Clock = clock
	srv.beforeCrossProjectRead = held.read
	target, _, _, _ := crossProjectAsker(t, handler, database, embedder, "XEDGE")
	createSuggestionProject(t, handler, "XNEAR")
	owner := createSearchIssue(t, handler, "XNEAR", "Backlog runbook", "What to do when the backlog grows.")
	seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	processAllPending(t, database, embedder)

	called, release := embedder.hold()
	testcleanup.Add(t, release)
	marked := context.WithValue(context.Background(), heldReadKey{}, true)
	answered := crossProjectCheckOnTheSide(marked, srv, "XEDGE")
	testwait.Receive(t, "the check's call of the embedder", called)
	meaningDeadline := checkStart.Add(relatedMeaningAllowance)
	clock.Advance(relatedMeaningAllowance - crossProjectGrace/2)
	release()
	leg := held.next(t)
	graceEnd := clock.Now().Add(crossProjectGrace)
	clock.AwaitArmedAt(t, "the check's grace for its cross-project leg", graceEnd)
	select {
	case early := <-answered:
		t.Fatalf("the check answered %+v with its clock short of its meaning deadline, the leg held", early)
	default:
	}
	if err := leg.ctx.Err(); err != nil {
		t.Fatalf("the leg's context ended (%v) with the check's clock short of its meaning deadline", err)
	}
	clock.Set(meaningDeadline)
	suggestions := testwait.Receive(t, "the check's answer once its clock reached the meaning deadline", answered)
	if suggestions.Search != relatedMeaningAndKeywords || suggestions.SearchNote != "" {
		t.Fatalf("suggestions = %+v, want meaning and keywords: the stage answered inside its allowance", suggestions)
	}
	if !slices.Contains(relatedOwnerKeys(suggestions.Related), target) || len(suggestions.OtherProjects) != 0 {
		t.Fatalf("suggestions = %+v, want the same-project items whole, %s among them, and no cross-project item", suggestions, target)
	}
	testwait.Receive(t, "the end of the leg's context", leg.ctx.Done())
	if err := leg.ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("once the check answered, its leg's context read %v, want %v: the grace ended before the meaning deadline did",
			err, context.DeadlineExceeded)
	}
	held.release()
}

// The statement filters the asks it must not offer rather than paging past them: two asks that
// do not qualify, one unanswered and one answered with no text, both stand nearer the question
// than the one that does, and the qualifying ask is still offered.
func TestCrossProjectRelatedFiltersNonQualifyingAsksRatherThanPagingPastThem(t *testing.T) {
	t.Parallel()
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	target, _, _, _ := crossProjectAsker(t, handler, database, embedder, "XDEPTH")
	createSuggestionProject(t, handler, "XABOVE")
	owner := createSearchIssue(t, handler, "XABOVE", "Backlog runbook", "What to do when the backlog grows.")
	nearer := createSearchAsk(t, handler, owner, "Which queue do we drain first at peak?", "Yes", "No")
	embedWindowsAs(t, database, embedder.fakeEmbedder, "ask_part", "ask/"+nearer, angledVector(0.95, 2))
	textFree := createSearchAsk(t, handler, owner, "Do we drain the queue nightly?", "Yes", "No")
	answerSearchAsk(t, handler, textFree, map[string]any{"selected": []string{"Yes"}})
	embedWindowsAs(t, database, embedder.fakeEmbedder, "ask_part", "ask/"+textFree, angledVector(0.94, 3))
	offered := seedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.4, 4)
	processAllPending(t, database, embedder)

	suggestions := crossProjectCheckHeld(t, deps, "XDEPTH")
	if suggestions.Search != relatedMeaningAndKeywords || !slices.Contains(relatedOwnerKeys(suggestions.Related), target) {
		t.Fatalf("suggestions = %+v, want searched by meaning and keywords, listing %s", suggestions, target)
	}
	if ids := crossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{offered}) {
		t.Fatalf("offered %v, want %s, which stands behind two asks the leg must not offer", ids, offered)
	}
	t.Logf("measured: the unanswered ask (cosine 0.95) and the ask answered with no text (0.94) both stand above %s (0.40), "+
		"which the leg still offers; the statement asks for %d rows (contracts.SearchKindDepth) and filters those two "+
		"inside its candidate window rather than paging past them",
		offered, contracts.SearchKindDepth)
}

// TestALongQueueNamesNoHiddenItem: with the search items worker stopped and 1,000 rows and more
// waiting for it, a question's check names no item its reader may not read, though search_items and
// the vectors still hold each as the worker last wrote it. Three items match closer than any the
// reader may read: an answered question of a project bob never reads, one of a project he then
// loses, and a comment that is then deleted. The near-copy gate refuses his copy of an issue that
// still waits in the queue, and names that issue alone. The server is marked as running a worker,
// so no read drains the queue.
func TestALongQueueNamesNoHiddenItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const waiting = 1000
	embedder := newCrossProjectEmbedder()
	for _, text := range crossProjectQueryTexts() {
		embedder.vectors[text] = queryVector()
	}
	options := nearCopyVerdictOptions(t)
	options.embedder, options.relatedBound, options.searchItemsWorkerRuns = embedder, meaningVerdictBound(t), true
	handler, database, deps, _ := newRegisteredTestServer(t, options)
	seedMember(t, database, deps, "bob", "full", "")
	question := func(project, text string, similarity float64, axis int) string {
		t.Helper()
		createSuggestionProject(t, handler, project)
		return seedAnsweredQuestion(t, handler, database, embedder, createSearchIssue(t, handler, project, "Backlog runbook", "What to do when the backlog grows."),
			text, "The page store.", similarity, axis)
	}
	hide := func(project string) {
		t.Helper()
		accessWrite(t, database, "give "+project+" to alice and make it private", func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: "alice"}
			if _, _, err := access.SetOwner(ctx, tx, deps.Events, project, "alice", by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(ctx, tx, deps.Events, project, model.ProjectPrivate, by)
			return err
		})
	}
	never := question("XNEVER", "Which cache do we drop when the backlog grows?", 0.98, 2)
	lost := question("XLOST", "Which store do we empty first when the backlog grows?", 0.97, 3)
	hide("XNEVER")
	createSuggestionProject(t, handler, "XLONG")
	readable := createSearchIssue(t, handler, "XLONG", "Backlog planning", "Notes.")
	embedder.vectors[issueEmbeddingText("Backlog planning", "Notes.")] = angledVector(0.8, 4)
	host := createSearchIssue(t, handler, "XLONG", "Harbour lantern rota", "")
	comment := decodeBody[model.Comment](t, wantStatus(t, "comment on "+host, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+host+"/comments",
		map[string]any{"body": "Drop the page cache first when the backlog grows."}, "alice"), http.StatusCreated)).ID
	embedWindowsAs(t, database, embedder.fakeEmbedder, "comment_block", "comment/"+comment, angledVector(0.96, 5))
	processAllPending(t, database, embedder)
	drainSearchItems(t, ctx, database)
	named := func() []string {
		t.Helper()
		offered := crossRouteSuggestions(t, "bob's question", dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/XLONG/related",
			map[string]any{"title": crossProjectQuestion}, "bob"))
		return crossProjectItemIDs(slices.Concat(offered.Related, offered.OtherProjects))
	}
	if got := named(); !slices.Contains(got, readable) || !slices.Contains(got, comment) || !slices.Contains(got, lost) || slices.Contains(got, never) {
		t.Fatalf("control: with every item taken bob's question names %v, want %s, %s and %s and not %s", got, readable, comment, lost, never)
	}

	original := requireCreatedIssue(t, createIssueRequest(t, handler, duplicateCopyBody("XLONG")))
	seedExec(t, database, "rows that wait for the worker",
		`insert into search_items_queue (kind, item_id) select 'comment', gen_random_uuid()::text from generate_series(1, $1)`, waiting)
	wantStatus(t, "delete the comment", dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+comment, nil, "alice"), http.StatusOK)
	hide("XLOST")
	if got := named(); !slices.Contains(got, readable) || slices.Contains(got, comment) || slices.Contains(got, lost) || slices.Contains(got, never) {
		t.Errorf("with the queue long bob's question names %v, want %s and none of the deleted %s, %s of the lost XLOST and %s of XNEVER",
			got, readable, comment, lost, never)
	}
	refusal := requireDuplicateRefusal(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", duplicateCopyBody("XLONG"), "bob"))
	if len(refusal.Candidates) != 1 || refusal.Candidates[0].Key != original.Key {
		t.Errorf("with the queue long the gate names %+v, want %s alone, which still waits in the queue", refusal.Candidates, original.Key)
	}
	var rows int
	var deletionWaits, commentHeld bool
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from search_items_queue),
		       exists (select from search_items_queue where kind = 'comment' and item_id = $1),
		       exists (select from search_items where kind = 'comment' and id = $1 and length(search) > 0)`, comment).Scan(&rows, &deletionWaits, &commentHeld); err != nil ||
		rows < waiting || !deletionWaits || !commentHeld {
		t.Errorf("control: after the reads %d rows wait, the deletion among them %t, and search_items holds the comment's words %t (%v), want %d or more and both",
			rows, deletionWaits, commentHeld, err, waiting)
	}
}

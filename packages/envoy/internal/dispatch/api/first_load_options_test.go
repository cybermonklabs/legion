package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The first-load query options narrow what each view reads. The default-answer goldens hold
// the unchanged handlers' complete answers over the same fixture seed:
//
//   - TestFirstLoadOptionsLeaveTheDefaultAnswer holds each default's complete bytes.
//   - TestFirstLoadOptionsKeepTheirValidators keeps each option's validator and cached answer
//     separate from the unchanged default.
//   - TestFirstLoadOptionsAnswerTheirShape holds the retained fields and omission marks to
//     the default, and the populated answers to their committed wire fixtures.
//
// All three read one seed (seedFirstLoadWorld), each on a server and a database of its own.
//
// Every value of an answer that differs from one run of the seed to the next is still compared
// exactly, through a deterministic seed where the harness allows one and a placeholder where it
// does not (normalizeFirstLoad). Block ids, commits, sessions, their heartbeats, the issue's key,
// and each event's id and sequence (counters of a fresh clone that the seed's writes alone move,
// in the one order it writes them) are the seed's own. Postgres stamps every row with its
// transaction's now(), and no clock of the server's reaches those columns, so each time is
// written as a placeholder by the instant it names, numbered in order of first appearance, and
// each uuid, which the server draws at random, likewise; a value that recurs gets one
// placeholder, so an answer that names one comment twice still names it twice. The two ETags of
// these routes, the events feed's and the comment list's (eventFeedETag, commentListETag), hash
// nothing of a run but the issue's created_at beside counters the seed fixes, so the seed sets
// that one column to a fixed instant once it has written everything (firstLoadIssueBorn), and
// each golden holds its ETag verbatim.

// firstLoadGoldens is the directory of the goldens and of the options' fixtures, from this
// package's directory.
var firstLoadGoldens = filepath.Join("testdata", "first_load")

// firstLoadProject is the seed's project. Its first issue, the one every row reads, is FLD-1:
// each world is a database of its own, so the key is the same in every run.
const (
	firstLoadProject = "FLD"
	firstLoadIssue   = firstLoadProject + "-1"
	firstLoadRepo    = "acme/widgets"
	// firstLoadPullRequest is the open pull request of the issue whose head, headCommit, is the
	// basis every before-merge check compares with.
	firstLoadPullRequest = 7
)

// firstLoadIssueBorn is the created_at the seed gives its issue once it has written everything,
// so the validators that hash it (eventFeedETag, commentListETag) are the same in every run.
var firstLoadIssueBorn = time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC)

// The sessions of the stub listener's roster (firstLoadRoster), and the asking agent, which
// writes the seed's asks and agent notes as sessionActor().
const (
	firstLoadImplementer = "ses-implementer"
	firstLoadTester      = "ses-tester"
	firstLoadReviewer    = "ses-reviewer"
	firstLoadPlanner     = "ses-planner"
	firstLoadStalled     = "ses-stalled"
	firstLoadAsker       = "session-0123456789abcdef"
	firstLoadDaemon      = "legion-daemon:" + firstLoadProject
)

// firstLoadRoster is what the stub listener answers GET /v1/sessions with: several agents, each
// with the roles it holds, a fixed heartbeat and a state, two of them holding implementer.
var firstLoadRoster = []map[string]any{
	firstLoadSession(firstLoadImplementer, "Implementer of FLD-1", 6, "live", "implementer"),
	firstLoadSession(firstLoadTester, "Tester of FLD-1", 5, "live", "tester"),
	firstLoadSession(firstLoadReviewer, "Reviewer and merger of FLD-1", 4, "live", "reviewer", "merger"),
	firstLoadSession(firstLoadAsker, "Architect of FLD-1", 3, "live", "architect"),
	firstLoadSession(firstLoadPlanner, "Planner with no role", 2, "live"),
	firstLoadSession(firstLoadStalled, "Stalled implementer", 1, "unresponsive", "implementer"),
}

// firstLoadSession is one roster row, last seen beat milliseconds past 2026-01-01.
func firstLoadSession(id, title string, beat int64, state string, roles ...string) map[string]any {
	return map[string]any{
		"session_id": id, "title": title, "dir": "/work/" + id, "machine_id": "pod-a", "host": "pod-a",
		"roles": append([]string{}, roles...), "capabilities": []string{"aside", "btw", "steer"},
		"last_seen": time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli() + beat, "state": state,
	}
}

// The block ids of the seed's Verification document: k-drawn's newest result is retracted,
// k-retracted's results are all retracted, the result that decides k-older is older than its
// newest, k-moved's words moved after its results, and k-none has no result.
const (
	firstLoadDrawn     = "k-drawn"
	firstLoadRetracted = "k-retracted"
	firstLoadOlder     = "k-older"
	firstLoadMoved     = "k-moved"
	firstLoadNone      = "k-none"
)

// firstLoadSpec is the issue's spec: three requirements, each with links, two of them quoted by an
// anchor (an anchored comment and an anchored ask).
const firstLoadSpec = "# First load\n\n" +
	":::requirement{#r-one}\nEach view reads what it draws, as [the plan](https://example.com/first-load-plan) says.\n:::\n\n" +
	":::requirement{#r-two}\nEach narrowed answer marks what it left out, which dispatch://" + firstLoadIssue + "/spec#b-r-one names.\n:::\n\n" +
	":::requirement{#r-three}\nA requirement no check serves, with a link to https://example.com/no-check.\n:::\n"

// firstLoadVerification is the Verification document, before and after k-moved's rewording.
func firstLoadVerification(moved bool) string {
	serves := func(block string) string { return "dispatch://" + firstLoadIssue + "/spec#b-" + block }
	movedWords := "This check's words move after its results are recorded."
	if moved {
		movedWords = "This check's words moved after its results were recorded, so neither result stands for them."
	}
	check := func(id, served, words string) string {
		return ":::check{#" + id + " surface=\"cli\" run=\"go test -run " + id + " ./internal/dispatch/api/\"" +
			" negative_control=\"Answer the default and watch " + id + " fail.\" serves=\"" + served + "\"}\n" +
			words + "\n:::\n\n"
	}
	return check(firstLoadDrawn, serves("r-one"), "The drawn result is the newest one nobody withdrew.") +
		check(firstLoadRetracted, serves("r-one"), "Every result of this check was withdrawn.") +
		check(firstLoadOlder, serves("r-two"), "The result that decides this check is older than its newest.") +
		check(firstLoadMoved, serves("r-two"), movedWords) +
		check(firstLoadNone, serves("r-two"), "A check nobody has run yet.")
}

// firstLoadPlan is the issue's plan: one task serving r-one, so coverage names a plan task.
const firstLoadPlan = ":::plan_task{#t-cut serves=\"dispatch://" + firstLoadIssue + "/spec#b-r-one\"}\nCut each view's first load.\n:::\n"

// firstLoadCitingIssue is the seed's second issue, written once FLD-1 has settled. Its spec's one
// requirement, r-cites, cites FLD-1's r-two twice and r-three once, and writes its own issue's key
// bare; r-two cites r-one in turn (firstLoadSpec), and r-three cites no dispatch:// address.
const firstLoadCitingIssue = firstLoadProject + "-2"

// firstLoadCitingSpec is firstLoadCitingIssue's spec.
const firstLoadCitingSpec = "# Citing the first load\n\n" +
	":::requirement{#r-cites}\nEach first draw names dispatch://" + firstLoadIssue + "/spec#b-r-two and dispatch://" +
	firstLoadIssue + "/spec#b-r-three, as " + firstLoadCitingIssue + " asks, and dispatch://" + firstLoadIssue + "/spec#b-r-two once more.\n:::\n"

// firstLoadSpecBlock is the address of block of issue's spec.
func firstLoadSpecBlock(issue, block string) string {
	return "dispatch://" + issue + "/spec#b-" + block
}

// firstLoadCitingRefs are the addresses the names read rows ask for: r-cites of the second issue,
// and r-three of FLD-1, which r-cites cites too.
var firstLoadCitingRefs = []string{firstLoadSpecBlock(firstLoadCitingIssue, "r-cites"), firstLoadSpecBlock(firstLoadIssue, "r-three")}

// firstLoadReferenceTargets is GET /api/v1/reference-targets naming refs in their order, with
// option, a query of its own, after them where it is not "".
func firstLoadReferenceTargets(option string, refs ...string) string {
	query := url.Values{"ref": refs}.Encode()
	if option != "" {
		query += "&" + option
	}
	return "/api/v1/reference-targets?" + query
}

// firstLoadWorld is one server holding the seed, and the ids of what it wrote, by the names the
// seed gives them.
type firstLoadWorld struct {
	handler  http.Handler
	database *store.Store
	served   *server
	notes    string
	results  map[string]string
	comments map[string]string
	messages map[string]string
	asks     map[string]string
	// baselines caches response bytes only after the seed is complete and the world is read-only.
	// A nil map leaves reads uncached for helpers whose worlds can change.
	baselines map[string][]byte
}

// seedFirstLoadWorld starts a server whose Envoy listener holds firstLoadRoster and whose GitHub
// holds acme/widgets, and writes FLD-1, the issue every row's read of an issue reads:
//
//   - past one page of events (more than 200), the title patches first so the page of the
//     newest 200 holds the posts' events;
//   - results of five checks (firstLoadVerification): k-drawn's newest result retracted, every
//     result of k-retracted retracted, k-older's deciding pass older than its newest fail at
//     another commit, k-moved's words moved after both its results, and k-none with none;
//   - a plan, and notes.md with 13 versions and an approval of version 12, which is stale;
//   - comment, message and ask threads with replies, each with a reply whose reply_block holds
//     a quote: one whose parent is on no text and one whose parent is on text;
//   - a message thread a person wrote in, two untargeted agent notes alike but for whether a
//     person answered (agents-only.ts's isThreadsOnly), and a thread the Legion daemon began;
//   - an answered ask, an open anchored ask and a declined one;
//   - three requirements with links, two of them served by checks and one by a plan task.
//
// Once that issue has settled it writes a second, firstLoadCitingIssue, whose spec cites the
// first's blocks, for the names read's rows. It cites blocks and not the first issue itself, so
// it moves no count or answer of the first issue's reads, and its writes come after every one of
// the first's, so no counter the first issue's goldens hold moves either.
//
// It settles the server's detached work, waits until no document owes a settlement, and gives
// the first issue its fixed created_at.
func seedFirstLoadWorld(t *testing.T) *firstLoadWorld {
	t.Helper()
	options := resultsGitHubOptions(t, map[string]bool{firstLoadRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	options.envoyURL = firstLoadListener(t)
	handler, database, _, served := newRegisteredTestServer(t, options)
	w := &firstLoadWorld{
		handler: handler, database: database, served: served,
		results: map[string]string{}, comments: map[string]string{}, messages: map[string]string{}, asks: map[string]string{},
	}
	firstLoadWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": firstLoadProject, "name": "First load"}, "alice", http.StatusCreated)
	setDefaultRepository(t, handler, firstLoadProject, firstLoadRepo)
	created := decodeBody[model.Issue](t, firstLoadWrite(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": firstLoadProject, "title": "First load", "spec": firstLoadSpec, "force": true,
	}, "alice", http.StatusCreated))
	if created.Key != firstLoadIssue {
		t.Fatalf("the seed's issue is %s, want %s: every golden names it", created.Key, firstLoadIssue)
	}
	issue := "/api/v1/issues/" + firstLoadIssue
	for index := range 205 {
		firstLoadWrite(t, handler, http.MethodPatch, issue, map[string]any{"title": fmt.Sprintf("First load, retitled %d", index+1)}, "alice", http.StatusOK)
	}
	writeHead(t, database, firstLoadRepo, firstLoadPullRequest, headCommit, "open", firstLoadIssue)

	// The checks and their results.
	uploadDocument(t, handler, issue, "verification.md", firstLoadVerification(false))
	record := func(name, check, verdict, commit, role string, fields map[string]any) {
		t.Helper()
		body := resultBody(check, verdict, commit, fields)
		body["role"] = role
		recorded := recordResult(t, handler, firstLoadIssue, body)
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record %s: status=%d body=%s", name, recorded.Code, recorded.Body.String())
		}
		w.results[name] = decodeBody[recordedResult](t, recorded).Result.ID
	}
	observed := func(words string) map[string]any {
		return map[string]any{"surface": "cli", "run": "go test ./internal/dispatch/api/", "observed": words, "negative_control": "Broke the option and watched it fail."}
	}
	record("drawn/first", firstLoadDrawn, "pass", headCommit, "implementer", observed("The first run passed."))
	record("drawn/standing", firstLoadDrawn, "fail", headCommit, "tester", map[string]any{
		"surface": "cli", "run": "go test ./internal/dispatch/api/", "observed": "Two cases failed and one was skipped.",
		"failed": 2, "skipped": 1, "excluded": 1,
	})
	record("drawn/retracted", firstLoadDrawn, "pass", headCommit, "implementer", observed("A pass recorded at the wrong commit."))
	record("retracted/first", firstLoadRetracted, "fail", headCommit, "tester", map[string]any{"observed": "One case failed.", "failed": 1})
	record("retracted/second", firstLoadRetracted, "pass", headCommit, "implementer", observed("Withdrawn as well."))
	record("older/deciding", firstLoadOlder, "pass", headCommit, "tester", observed("It passed at the head."))
	record("older/newest", firstLoadOlder, "fail", strayCommit, "implementer", map[string]any{"observed": "Three cases failed at a stray commit.", "failed": 3})
	record("moved/first", firstLoadMoved, "fail", headCommit, "tester", map[string]any{"observed": "It failed before the rewording.", "failed": 1})
	record("moved/second", firstLoadMoved, "pass", headCommit, "implementer", observed("It passed before the rewording."))
	for _, name := range []string{"drawn/retracted", "retracted/first", "retracted/second"} {
		firstLoadWrite(t, handler, http.MethodPost, "/api/v1/results/"+w.results[name]+"/retract",
			map[string]any{"reason": "Withdrawn by the seed: " + name + "."}, "alice", http.StatusCreated)
	}
	uploadDocument(t, handler, issue, "verification.md", firstLoadVerification(true))
	uploadDocument(t, handler, issue, "plan.md", firstLoadPlan)

	// A document with a long history and a stale approval: approved at version 12 of 13.
	for number := 1; number <= 12; number++ {
		w.notes = uploadDocument(t, handler, issue, "notes.md", fmt.Sprintf("# Notes\n\nThe notes as version %d words them.\n", number)).Artifact.ID
	}
	reviewDocument(t, handler, w.notes, "alice", "approved", "")
	uploadDocument(t, handler, issue, "notes.md", "# Notes\n\nThe notes as version 13 words them, after the approval.\n")

	// Comment threads: one on no text, whose quoted reply begins a record of its own, one
	// anchored in the spec, whose quoted reply joins its record, and an agent's own.
	comment := func(name, login string, body map[string]any) {
		t.Helper()
		var response *httptest.ResponseRecorder
		if login == "" {
			body["actor"] = map[string]any{"kind": "session", "id": firstLoadAsker}
			response = sessionRequest(t, handler, http.MethodPost, issue+"/comments", body)
		} else {
			response = dispatchRequest(t, handler, http.MethodPost, issue+"/comments", body, login)
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("write comment %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		w.comments[name] = decodeBody[model.Comment](t, response).ID
	}
	comment("loose", "alice", map[string]any{"body": "Alpha.\n\nBeta."})
	comment("loose/plain", "bob", map[string]any{"body": "A plain reply to alpha.", "reply_to": w.comments["loose"]})
	comment("loose/quoted", "bob", map[string]any{
		"body": "Quoting beta, and saying more.", "reply_to": w.comments["loose"], "reply_to_block": "b2", "quote": "Beta",
	})
	comment("anchored", "alice", map[string]any{
		"body": "Gamma.\n\nDelta.", "anchor": map[string]any{"artifact": "spec", "quote": "reads what it draws"},
	})
	awaitSettledDocuments(t, database)
	comment("anchored/quoted", "bob", map[string]any{
		"body": "Quoting gamma on the anchored thread.", "reply_to": w.comments["anchored"], "reply_to_block": "b1", "quote": "Gamma",
	})
	comment("anchored/agent", "", map[string]any{"body": "An agent's reply on the anchored thread.", "reply_to": w.comments["anchored"]})
	comment("agent", "", map[string]any{"body": "An agent's own comment, which no person answered."})

	// Message threads.
	message := func(name, login, author string, body map[string]any) {
		t.Helper()
		var response *httptest.ResponseRecorder
		if login == "" {
			body["actor"] = map[string]any{"kind": "session", "id": author}
			response = sessionRequest(t, handler, http.MethodPost, issue+"/messages", body)
		} else {
			response = dispatchRequest(t, handler, http.MethodPost, issue+"/messages", body, login)
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("write message %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		w.messages[name] = decodeBody[model.Message](t, response).ID
	}
	message("person", "alice", "", map[string]any{"body": "One.\n\nTwo."})
	message("person/agent", "", firstLoadImplementer, map[string]any{"body": "An agent's answer to one and two.", "in_reply_to": w.messages["person"]})
	message("person/quoted", "bob", "", map[string]any{
		"body": "Quoting two, and adding three.", "in_reply_to": w.messages["person"], "in_reply_to_block": "b2", "quote": "Two",
	})
	message("person/quoted-again", "alice", "", map[string]any{
		"body": "Quoting the quote, which is on text already.", "in_reply_to": w.messages["person/quoted"], "in_reply_to_block": "b1", "quote": "Quoting two",
	})
	message("answered-note", "", firstLoadAsker, map[string]any{"body": "A note from the agent."})
	message("answered-note/person", "alice", "", map[string]any{"body": "A person answers the note.", "in_reply_to": w.messages["answered-note"]})
	message("unanswered-note", "", firstLoadAsker, map[string]any{"body": "A note from the agent."})
	message("unanswered-note/agent", "", firstLoadTester, map[string]any{"body": "Another agent answers the note.", "in_reply_to": w.messages["unanswered-note"]})
	message("daemon", "", firstLoadDaemon, map[string]any{"body": "The daemon's own note."})
	message("daemon/person", "alice", "", map[string]any{"body": "A person answers the daemon.", "in_reply_to": w.messages["daemon"]})

	// Asks: one on no text, answered, whose quoted comment begins a record of its own; one
	// anchored in the spec, whose quoted comment joins its record; one declined.
	ask := func(name string, body map[string]any) {
		t.Helper()
		body["actor"] = map[string]any{"kind": "session", "id": firstLoadAsker}
		response := sessionRequest(t, handler, http.MethodPost, issue+"/asks", body)
		if response.Code != http.StatusCreated {
			t.Fatalf("open ask %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		w.asks[name] = decodeBody[model.Ask](t, response).ID
	}
	ask("loose", map[string]any{"question": "Which day do we ship?", "options": []map[string]string{{"label": "Monday"}, {"label": "Tuesday"}}})
	comment("ask-loose/quoted", "alice", map[string]any{
		"body": "Monday, as the option says.", "ask_id": w.asks["loose"], "reply_to_block": "b2", "quote": "Monday",
	})
	comment("ask-loose/agent", "", map[string]any{"body": "A progress note on the day.", "ask_id": w.asks["loose"], "turn": "agent"})
	firstLoadWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.asks["loose"]+"/answer", map[string]any{"selected": []string{"Monday"}}, "alice", http.StatusOK)
	ask("anchored", map[string]any{
		"question": "Is one mark enough?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"anchor": map[string]any{"artifact": "spec", "quote": "marks what it left out"},
	})
	awaitSettledDocuments(t, database)
	comment("ask-anchored/quoted", "alice", map[string]any{
		"body": "Quoting the question under an anchored ask.", "ask_id": w.asks["anchored"], "reply_to_block": "b1", "quote": "one mark",
	})
	ask("declined", map[string]any{"question": "Should the summary read be cut too?", "options": []map[string]string{{"label": "Cut it"}, {"label": "Keep it"}}})
	firstLoadWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.asks["declined"]+"/decline", map[string]any{"note": "Not in this part."}, "alice", http.StatusOK)

	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	awaitSettledDocuments(t, database)
	citing := decodeBody[model.Issue](t, firstLoadWrite(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": firstLoadProject, "title": "Citing the first load", "spec": firstLoadCitingSpec, "force": true,
	}, "alice", http.StatusCreated))
	if citing.Key != firstLoadCitingIssue {
		t.Fatalf("the seed's second issue is %s, want %s: the names read's rows name it", citing.Key, firstLoadCitingIssue)
	}
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	awaitSettledDocuments(t, database)
	if _, err := database.Pool.Exec(context.Background(), `update issues set created_at = $2 where key = $1`, firstLoadIssue, firstLoadIssueBorn); err != nil {
		t.Fatalf("give %s its fixed created_at: %v", firstLoadIssue, err)
	}
	w.baselines = map[string][]byte{}
	return w
}

// firstLoadWrite sends one write of the seed as login and answers its response, failing t unless
// it is answered want.
func firstLoadWrite(t *testing.T, handler http.Handler, method, target string, body any, login string, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, method, target, body, login)
	if response.Code != want {
		t.Fatalf("%s %s as %s: status=%d body=%s, want %d", method, target, login, response.Code, response.Body.String(), want)
	}
	return response
}

// firstLoadListener is a stub Envoy listener whose roster is firstLoadRoster: the list, each
// session's record, and a send to any of them answered as sent.
func firstLoadListener(t *testing.T) string {
	t.Helper()
	encoded, err := json.Marshal(firstLoadRoster)
	if err != nil {
		t.Fatalf("encode the roster: %v", err)
	}
	sessions := string(encoded)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write(encoded)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, sessions, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"first-load-envelope","recipient":"` + firstLoadImplementer + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

// firstLoadAnswer is one answer as a row compares it: its status, its ETag ("" where it sends
// none) and its body's bytes.
type firstLoadAnswer struct {
	status int
	etag   string
	body   []byte
}

// firstLoadCaller is who sends a read: a signed-in person, as the page reads, or a session under
// the shared agent token.
type firstLoadCaller int

const (
	firstLoadPerson firstLoadCaller = iota
	firstLoadAgent
)

// read sends GET target as the page sends it, with Dispatch-Trees: 1, as caller, with the named
// headers beside it (an If-None-Match, or a Dispatch-Trees that is not 1, which asks for no tree).
func (w *firstLoadWorld) read(t *testing.T, caller firstLoadCaller, target string, headers map[string]string) firstLoadAnswer {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	switch caller {
	case firstLoadPerson:
		request.Header.Set("X-Dispatch-User", "alice")
	case firstLoadAgent:
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	request.Header.Set("Dispatch-Trees", "1")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	w.handler.ServeHTTP(response, request)
	return firstLoadAnswer{status: response.Code, etag: response.Header().Get("ETag"), body: bytes.Clone(response.Body.Bytes())}
}

// readOK reads target as the person with headers, failing t unless it is a 200.
func (w *firstLoadWorld) readOK(t *testing.T, target string, headers map[string]string) []byte {
	t.Helper()
	answer := w.read(t, firstLoadPerson, target, headers)
	if answer.status != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, answer.status, answer.body)
	}
	return answer.body
}

// decoded reads target as the person and answers its body decoded, failing t unless it is a 200.
// Read-only worlds keep the response bytes, but every call decodes fresh mutable objects.
func (w *firstLoadWorld) decoded(t *testing.T, target string) any {
	t.Helper()
	body, held := w.baselines[target]
	if !held {
		body = w.readOK(t, target, nil)
		if w.baselines != nil {
			w.baselines[target] = body
		}
	}
	return firstLoadDecode(t, target, body)
}

func TestFirstLoadDecodedCachesBytesWithoutSharingValues(t *testing.T) {
	t.Parallel()
	for _, readOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("read-only=%t", readOnly), func(t *testing.T) {
			reads := 0
			w := &firstLoadWorld{handler: http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
				reads++
				_, _ = response.Write([]byte(`{"rows":[{"text":"original"}]}`))
			})}
			if readOnly {
				w.baselines = map[string][]byte{}
			}
			first := firstLoadObject(t, "the first read", w.decoded(t, "/baseline"))
			firstLoadObject(t, "the first row", first["rows"].([]any)[0])["text"] = "changed"
			again := firstLoadObject(t, "the second read", w.decoded(t, "/baseline"))
			if text := firstLoadObject(t, "the second row", again["rows"].([]any)[0])["text"]; text != "original" {
				t.Fatalf("the second read gives text %v, want original: decoded objects were shared", text)
			}
			wantReads := 2
			if readOnly {
				wantReads = 1
			}
			if reads != wantReads {
				t.Fatalf("decoded sent %d requests, want %d", reads, wantReads)
			}
			w.decoded(t, "/another-baseline")
			if reads != wantReads+1 {
				t.Fatalf("a different target sent no new request: %d requests, want %d", reads, wantReads+1)
			}
		})
	}
}

// A named check moves to index zero before the past-time writer removes its fields.
// The first check is CI's, so its absent fields must not be attributed to the second check.
func TestFirstLoadResultsAtACutNarrowBeforeOmissions(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "FLCU")
	issue := "/api/v1/issues/" + world.issue
	uploadDocument(t, world.handler, issue, "verification.md",
		ciCheckBlock("first", ciCheckKept)+"\n"+ciCheckBlock("second", ciCheckOrdinary))
	recorded := recordResult(t, world.handler, world.issue, resultBody("second", "pass", headCommit,
		map[string]any{"role": "", "observed": "The second check's evidence."}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the second check's result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	cut := settledResultsCut(t, world.served.deps.Store, world.served)
	for _, mode := range []string{"", "&results=drawn", "&results=standing", "&results=none"} {
		t.Run("check=second"+mode, func(t *testing.T) {
			target := withAsOf(t, issue+"/results?check=second"+mode, cut)
			response := dispatchRequest(t, world.handler, http.MethodGet, target, nil, "alice")
			if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
				t.Fatalf("GET %s: status=%d headers=%v body=%s", target, response.Code, response.Header(), response.Body.String())
			}
			body := decodeBody[struct {
				Checks []map[string]any `json:"checks"`
			}](t, response)
			if len(body.Checks) != 1 || body.Checks[0]["block_id"] != "second" {
				t.Fatalf("the narrowed answer holds %v, want the second check alone", body.Checks)
			}
			check := body.Checks[0]
			for _, member := range []string{"pass_stands", "compared_with", "compared_nothing", "version", "sha256", "ci"} {
				if value, held := check[member]; held {
					t.Errorf("the second check gives %s=%v at the cut, want it omitted", member, value)
				}
			}
			namedAbsent := response.Header().Get(contracts.DispatchAsOfAbsentHeader)
			if strings.Contains(namedAbsent, "/checks/*/ci") {
				t.Errorf("the second check names CI absent (%s), but only the first check is CI's", namedAbsent)
			}
			for _, member := range []string{"pass_stands", "compared_with", "version"} {
				if !strings.Contains(namedAbsent, "/checks/*/"+member) {
					t.Errorf("the second check does not name %s absent: %s", member, namedAbsent)
				}
			}
			if mode != "&results=none" {
				results := firstLoadArray(t, "the second check's results", check["results"])
				if len(results) != 1 {
					t.Fatalf("the second check holds %d results, want its recorded result", len(results))
				}
				result := firstLoadObject(t, "the second check's result", results[0])
				for _, member := range []string{"commit_stands", "currency", "check_words_moved"} {
					if value, held := result[member]; held {
						t.Errorf("the second check's result gives %s=%v at the cut, want it omitted", member, value)
					}
				}
				if mode == "" || mode == "&results=drawn" {
					if result["observed"] != "The second check's evidence." {
						t.Errorf("the named check lost its evidence: %v", result)
					}
				}
			}
		})
	}
}

// firstLoadDefault is one default answer an option branches from: the golden it is held to
// (testdata/first_load/<name>.json) and the request the page sends for it.
type firstLoadDefault struct {
	name   string
	target string
}

// firstLoadIssuePath is the issue's route with suffix.
func firstLoadIssuePath(suffix string) string { return "/api/v1/issues/" + firstLoadIssue + suffix }

// firstLoadDefaults are the fourteen default answers, each with the query the page sends it with:
// the results; the issue read; agents; the events list as Threads pages it (threadEventsQuery,
// limit=200&order=desc) and the head Conversation reads (IssueReadMark, limit=1&order=desc); the
// comments list with no option and the comment thread page (listComments' shapedComments and
// readCommentThreadPage branches); the messages list with no outline and the message thread page
// (listIssueMessages' hydrateMessageThreads and readMessageThreadPage branches); the asks list
// (state=all) and the ask thread page (thread=1); coverage; the decisions read; and the names
// read of firstLoadCitingRefs, whose first block cites what the request does not name. The thread
// pages' queries are the ones thread-reads.ts sends through listCommentThreads,
// listMessageThreads and listAskThreads.
var firstLoadDefaults = []firstLoadDefault{
	{"results", firstLoadIssuePath("/results")},
	{"issue", firstLoadIssuePath("")},
	{"agents", "/api/v1/agents"},
	{"events", firstLoadIssuePath("/events?limit=200&order=desc")},
	{"events-head", firstLoadIssuePath("/events?limit=1&order=desc")},
	{"comments", firstLoadIssuePath("/comments")},
	{"comments-threads", firstLoadIssuePath("/comments?limit=20&person=in&order=activity")},
	{"messages", firstLoadIssuePath("/messages")},
	{"messages-threads", firstLoadIssuePath("/messages?limit=20&person=in&order=activity")},
	{"asks", firstLoadIssuePath("/asks?state=all")},
	{"asks-threads", firstLoadIssuePath("/asks?limit=20&thread=1&order=activity")},
	{"coverage", firstLoadIssuePath("/coverage")},
	{"decisions", firstLoadIssuePath("/decisions")},
	{"reference-targets", firstLoadReferenceTargets("", firstLoadCitingRefs...)},
}

// firstLoadDefaultNamed is the default row of that name.
func firstLoadDefaultNamed(t *testing.T, name string) firstLoadDefault {
	t.Helper()
	for _, row := range firstLoadDefaults {
		if row.name == name {
			return row
		}
	}
	t.Fatalf("no default row is named %s", name)
	return firstLoadDefault{}
}

// firstLoadVarying matches each value of an answer that differs from one run of the seed to the
// next: a uuid (group 1), and a time in RFC 3339, with or without a fraction (group 2).
var firstLoadVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))`)

// normalizeFirstLoad replaces each value of encoded that firstLoadVarying matches with a
// placeholder of the same kind, numbered in order of first appearance: the nth uuid is
// 00000000-0000-4000-8000-<n in 12 digits>, and the nth instant n seconds past
// 2000-01-01T00:00:00Z. A time is keyed by the instant it names, not by its text, since one
// instant is written in more than one form (RFC 3339 with its trailing zeros cut, and a thread
// page's cursor with six fixed digits), and the cut depends on the run. Every other byte is kept.
func normalizeFirstLoad(encoded []byte) []byte {
	epoch := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	uuids := map[string]string{}
	instants := map[int64]string{}
	texts := map[string]string{}
	var normalized []byte
	last := 0
	for _, match := range firstLoadVarying.FindAllSubmatchIndex(encoded, -1) {
		normalized = append(normalized, encoded[last:match[0]]...)
		value := string(encoded[match[0]:match[1]])
		var stand string
		switch {
		case match[2] >= 0:
			if known, held := uuids[value]; held {
				stand = known
			} else {
				stand = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(uuids)+1)
				uuids[value] = stand
			}
		default:
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				// A text of the form that is no time is kept apart by its text.
				if known, held := texts[value]; held {
					stand = known
				} else {
					stand = "unparsed-time-" + strconv.Itoa(len(texts)+1)
					texts[value] = stand
				}
				break
			}
			if known, held := instants[at.UnixNano()]; held {
				stand = known
			} else {
				stand = epoch.Add(time.Duration(len(instants)+1) * time.Second).Format(time.RFC3339)
				instants[at.UnixNano()] = stand
			}
		}
		normalized = append(normalized, stand...)
		last = match[1]
	}
	return append(normalized, encoded[last:]...)
}

// firstLoadGoldenText is the file one answer is held to: the request it answers, its status, its
// ETag verbatim (null where it sends none) and its body normalized (normalizeFirstLoad), indented
// without reordering or re-escaping anything, so the file is the answer's bytes but for the
// placeholders and the whitespace json.Indent adds between tokens. The web tests read the options'
// files as fixtures, so each is one JSON document.
func firstLoadGoldenText(t *testing.T, target string, caller firstLoadCaller, answer firstLoadAnswer) []byte {
	t.Helper()
	body := bytes.TrimSuffix(answer.body, []byte("\n"))
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, body); err != nil {
		t.Fatalf("GET %s answered a body that is no JSON: %v\n%s", target, err, body)
	}
	if !bytes.Equal(compacted.Bytes(), body) {
		t.Fatalf("GET %s answered a body with whitespace between its tokens, which the golden cannot hold", target)
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, normalizeFirstLoad(body), "  ", "  "); err != nil {
		t.Fatalf("indent the answer of GET %s: %v", target, err)
	}
	quote := func(value string) string {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(value); err != nil {
			t.Fatalf("encode %q: %v", value, err)
		}
		return strings.TrimSuffix(encoded.String(), "\n")
	}
	etag := "null"
	if answer.etag != "" {
		etag = quote(answer.etag)
	}
	as := "alice, signed in"
	if caller == firstLoadAgent {
		as = "a session under the shared agent token"
	}
	var text bytes.Buffer
	fmt.Fprintf(&text, "{\n  \"request\": %s,\n  \"as\": %s,\n  \"headers\": {\"Dispatch-Trees\": \"1\"},\n  \"status\": %d,\n  \"etag\": %s,\n  \"body\": %s\n}\n",
		quote("GET "+target), quote(as), answer.status, etag, indented.String())
	return text.Bytes()
}

// TestFirstLoadOptionsLeaveTheDefaultAnswer is the compatibility control of the first-load options:
// each of the fourteen default answers an option branches from (firstLoadDefaults), read
// over the seed as the page reads it (Dispatch-Trees: 1, as alice), answers its committed
// compatibility golden (testdata/first_load/<name>.json): its status, its ETag, and its body,
// ordering, paging fields and display trees included, every value that varies by run held as
// normalizeFirstLoad writes it. Each is read twice, and the two answers must be the same bytes
// under the same ETag. This includes the kept answers of the events feed and the comment list
// (listAnswers).
//
// The default goldens hold the unchanged handlers' answers, independently of the option
// fixtures. -update never rewrites them: recording defaults from the handlers being checked
// would replace the compatibility control with the output it is meant to check. It writes only
// option fixtures, after their behavioral checks pass (TestFirstLoadOptionsAnswerTheirShape). A
// default row is recorded once, on a commit whose handler of its route predates the option, with
// this file and a recorder of its own beside it in the working copy, and the recorder is then
// removed.
func TestFirstLoadOptionsLeaveTheDefaultAnswer(t *testing.T) {
	t.Parallel()
	w := seedFirstLoadWorld(t)
	for _, row := range firstLoadDefaults {
		t.Run(row.name, func(t *testing.T) {
			first := w.read(t, firstLoadPerson, row.target, nil)
			again := w.read(t, firstLoadPerson, row.target, nil)
			if first.status != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", row.target, first.status, first.body)
			}
			if again.status != first.status || again.etag != first.etag || !bytes.Equal(again.body, first.body) {
				t.Fatalf("GET %s read twice answered %d under %q and %d under %q, bodies equal=%t: two identical reads must answer the same",
					row.target, first.status, first.etag, again.status, again.etag, bytes.Equal(again.body, first.body))
			}
			requireFirstLoadGolden(t, row, first)
		})
	}
}

// requireFirstLoadGolden fails t unless answer, to the default row's request, is what its golden
// holds.
func requireFirstLoadGolden(t *testing.T, row firstLoadDefault, answer firstLoadAnswer) {
	t.Helper()
	requireFirstLoadFixture(t, row.name, row.target, firstLoadPerson, answer)
}

// requireFirstLoadFixture compares the exact normalized wire bytes and reports the first
// semantic difference separately from a change in encoding.
func requireFirstLoadFixture(t *testing.T, name, target string, caller firstLoadCaller, answer firstLoadAnswer) {
	t.Helper()
	path := filepath.Join(firstLoadGoldens, name+".json")
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the committed fixture %s: %v", path, err)
	}
	got := firstLoadGoldenText(t, target, caller, answer)
	if bytes.Equal(got, want) {
		return
	}
	gotGolden := firstLoadDecode(t, "this run's answer", got)
	wantGolden := firstLoadDecode(t, path, want)
	if difference := firstLoadDiff("$", gotGolden, wantGolden); difference != "" {
		t.Fatalf("GET %s differs from its committed fixture (%s): %s", target, path, difference)
	}
	t.Fatalf("GET %s answers its fixture's values in other bytes (%s):\ngot:\n%s\nwant:\n%s", target, path, got, want)
}

// firstLoadValidatorRow is one option beside the default it branches from.
type firstLoadValidatorRow struct {
	defaultRow string
	option     string
}

// firstLoadValidatorRows is one request of each option, beside its default: the events feed's
// two and the comment page's, which the server keeps by key and validates by ETag, and every
// other option, so one that comes to send an ETag is held to the same rule.
var firstLoadValidatorRows = []firstLoadValidatorRow{
	{"events", firstLoadIssuePath("/events?limit=200&order=desc&fields=marks")},
	{"events-head", firstLoadIssuePath("/events?limit=1&order=desc&fields=marks")},
	{"comments-threads", firstLoadIssuePath("/comments?limit=20&person=in&order=activity&replies=heads")},
	{"messages-threads", firstLoadIssuePath("/messages?limit=20&person=in&order=activity&replies=heads")},
	{"asks-threads", firstLoadIssuePath("/asks?limit=20&thread=1&order=activity&replies=heads")},
	{"results", firstLoadIssuePath("/results?results=drawn")},
	{"results", firstLoadIssuePath("/results?results=standing&check_words=none")},
	{"results", firstLoadIssuePath("/results?check=" + firstLoadDrawn + "&results=none")},
	{"issue", firstLoadIssuePath("?artifacts=brief")},
	{"messages", firstLoadIssuePath("/messages?outline=true")},
	{"agents", "/api/v1/agents?id=" + firstLoadPlanner + "&role=reviewer"},
	{"asks", firstLoadIssuePath("/asks?state=all&words=none")},
	{"coverage", firstLoadIssuePath("/coverage?words=none")},
	{"decisions", firstLoadIssuePath("/decisions?outline=true")},
	{"reference-targets", firstLoadReferenceTargets("cited=include", firstLoadCitingRefs...)},
}

// TestFirstLoadOptionsKeepTheirValidators holds each option (firstLoadValidatorRows) to a key and
// a validator of its own, beside the default's, which stays the base's: the events feed keeps an
// answer under listAnswerKeyFor(..., etag) (events.go) and so does the comment list
// (comment_queries.go), so an option the key or the ETag does not name is answered the bytes kept
// for the default, or 304 on its validator.
//
// On one server, each default is read and then its option: the default answers its golden, ETag
// and all (requireFirstLoadGolden), the option answers bytes of its own, and where either sends
// an ETag the two differ, each read with the other's ETag in If-None-Match answers 200 with its own
// bytes, never 304, and the option read with its own answers 304. Then a person's comment moves the
// issue's sequence and the comment list's counter, so no kept answer of the first pass answers the
// second, and each option is read before its default: the default again answers bytes of its own
// and not the option's, under the same rules.
func TestFirstLoadOptionsKeepTheirValidators(t *testing.T) {
	t.Parallel()
	w := seedFirstLoadWorld(t)
	pass := func(t *testing.T, optionFirst bool) {
		for _, row := range firstLoadValidatorRows {
			base := firstLoadDefaultNamed(t, row.defaultRow)
			t.Run(row.option, func(t *testing.T) {
				var whole, narrowed firstLoadAnswer
				if optionFirst {
					narrowed = w.read(t, firstLoadPerson, row.option, nil)
					whole = w.read(t, firstLoadPerson, base.target, nil)
				} else {
					whole = w.read(t, firstLoadPerson, base.target, nil)
					narrowed = w.read(t, firstLoadPerson, row.option, nil)
				}
				if whole.status != http.StatusOK || narrowed.status != http.StatusOK {
					t.Fatalf("GET %s answered %d %s and GET %s answered %d %s, want 200 each",
						base.target, whole.status, firstLoadAbbreviate(whole.body), row.option, narrowed.status, firstLoadAbbreviate(narrowed.body))
				}
				if !optionFirst {
					requireFirstLoadGolden(t, base, whole)
				}
				order := "after"
				if optionFirst {
					order = "before"
				}
				if bytes.Equal(whole.body, narrowed.body) {
					t.Fatalf("GET %s, read %s GET %s, answered the default's bytes: the option is ignored, or no part of the key its answer is kept under",
						row.option, order, base.target)
				}
				if whole.etag == "" && narrowed.etag == "" {
					return
				}
				if whole.etag == narrowed.etag {
					t.Fatalf("GET %s and GET %s answer the one ETag %s: the option is no part of its validator", row.option, base.target, whole.etag)
				}
				if whole.etag != "" {
					crossed := w.read(t, firstLoadPerson, row.option, map[string]string{"If-None-Match": whole.etag})
					if crossed.status != http.StatusOK || !bytes.Equal(crossed.body, narrowed.body) {
						t.Errorf("GET %s with the default's ETag %s answered %d (%s), want 200 with the option's own bytes",
							row.option, whole.etag, crossed.status, firstLoadAbbreviate(crossed.body))
					}
				}
				if narrowed.etag != "" {
					crossed := w.read(t, firstLoadPerson, base.target, map[string]string{"If-None-Match": narrowed.etag})
					if crossed.status != http.StatusOK || !bytes.Equal(crossed.body, whole.body) {
						t.Errorf("GET %s with the option's ETag %s answered %d (%s), want 200 with the default's own bytes",
							base.target, narrowed.etag, crossed.status, firstLoadAbbreviate(crossed.body))
					}
					own := w.read(t, firstLoadPerson, row.option, map[string]string{"If-None-Match": narrowed.etag})
					if own.status != http.StatusNotModified {
						t.Errorf("GET %s with its own ETag %s answered %d, want 304", row.option, narrowed.etag, own.status)
					}
				}
			})
		}
	}
	t.Run("the default first", func(t *testing.T) { pass(t, false) })
	firstLoadWrite(t, w.handler, http.MethodPost, firstLoadIssuePath("/comments"),
		map[string]any{"body": "A comment that moves the issue's sequence between the two passes."}, "alice", http.StatusCreated)
	t.Run("the option first", func(t *testing.T) { pass(t, true) })
}

// firstLoadOptionRow is one option on one branch, its request and expected answer. A row with
// a fixture compares its bytes on an ordinary run; -update writes only that option's fixture
// after its behavioral checks pass. headers are sent beside the request (firstLoadWorld.read); a
// row that sends any holds no fixture, whose file names Dispatch-Trees: 1 as the one header sent.
type firstLoadOptionRow struct {
	name    string
	fixture string
	caller  firstLoadCaller
	target  string
	headers map[string]string
	check   func(t *testing.T, w *firstLoadWorld, got firstLoadAnswer)
}

// TestFirstLoadOptionsAnswerTheirShape holds each option's retained values and omission marks
// to the default answer, refuses bad values, and compares populated answers with their committed
// wire fixtures. A separate -update run writes only option fixtures after their checks pass.
//
//	go -C packages/envoy test -count=1 -run '^TestFirstLoadOptionsAnswerTheirShape$' ./internal/dispatch/api -update
func TestFirstLoadOptionsAnswerTheirShape(t *testing.T) {
	t.Parallel()
	w := seedFirstLoadWorld(t)
	for _, row := range firstLoadOptionRows() {
		t.Run(row.name, func(t *testing.T) {
			if row.headers != nil && row.fixture != "" {
				t.Fatalf("the row sends headers of its own and names the fixture %s, whose file names Dispatch-Trees: 1 alone", row.fixture)
			}
			got := w.read(t, row.caller, row.target, row.headers)
			row.check(t, w, got)
			if row.fixture == "" || t.Failed() {
				return
			}
			if !*updateFixtures {
				requireFirstLoadFixture(t, row.fixture, row.target, row.caller, got)
				return
			}
			for _, pinned := range firstLoadDefaults {
				if row.fixture == pinned.name {
					t.Fatalf("an option fixture cannot overwrite the pinned default %s", pinned.name)
				}
			}
			path := filepath.Join(firstLoadGoldens, row.fixture+".json")
			if err := os.MkdirAll(firstLoadGoldens, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, firstLoadGoldenText(t, row.target, row.caller, got), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Logf("wrote %s", path)
		})
	}
}

// firstLoadOptionRows are the rows of TestFirstLoadOptionsAnswerTheirShape.
func firstLoadOptionRows() []firstLoadOptionRow {
	results := firstLoadIssuePath("/results")
	rows := []firstLoadOptionRow{
		// The results.
		{name: "results=drawn", fixture: "results.drawn", target: results + "?results=drawn", check: firstLoadWordsOnce(true, firstLoadResultsCheck(results, firstLoadDrawnResults))},
		{name: "results=standing", fixture: "results.standing", target: results + "?results=standing", check: firstLoadWordsOnce(true, firstLoadResultsCheck(results, firstLoadStandingResults))},
		// A caller that asks for no tree is answered each check's text, and no text_tree.
		{
			name: "results=drawn without trees", target: results + "?results=drawn", headers: firstLoadWithoutTrees,
			check: firstLoadWordsOnce(false, firstLoadResultsCheckAs(results, firstLoadWithoutTrees, firstLoadDrawnResults)),
		},
		{
			name: "results=standing without trees", target: results + "?results=standing", headers: firstLoadWithoutTrees,
			check: firstLoadWordsOnce(false, firstLoadResultsCheckAs(results, firstLoadWithoutTrees, firstLoadStandingResults)),
		},
		{name: "results=none", fixture: "results.none", target: results + "?results=none", check: firstLoadWordsOnce(true, firstLoadResultsCheck(results, firstLoadNoResults))},
		{name: "check_words=none", fixture: "results.check-words-none", target: results + "?check_words=none", check: firstLoadResultsCheck(results, firstLoadWithoutCheckWords)},
		{
			name: "results=standing&check_words=none", fixture: "results.standing.check-words-none", target: results + "?results=standing&check_words=none",
			check: firstLoadResultsCheck(results, func(t *testing.T, w *firstLoadWorld, checks []any) []any {
				return firstLoadWithoutCheckWords(t, w, firstLoadStandingResults(t, w, checks))
			}),
		},
		{name: "check=<block id>", fixture: "results.check", target: results + "?check=" + firstLoadDrawn, check: firstLoadWordsOnce(true, firstLoadResultsCheck(results, firstLoadOneCheck(false)))},
		{
			name: "check=<block id>&results=drawn", target: results + "?check=" + firstLoadDrawn + "&results=drawn",
			check: firstLoadWordsOnce(true, firstLoadResultsCheck(results, func(t *testing.T, w *firstLoadWorld, checks []any) []any {
				return firstLoadOneCheck(false)(t, w, firstLoadDrawnResults(t, w, checks))
			})),
		},
		{name: "check=<block id>&results=none", fixture: "results.check.none", target: results + "?check=" + firstLoadDrawn + "&results=none", check: firstLoadWordsOnce(true, firstLoadResultsCheck(results, firstLoadOneCheck(true)))},
		// The issue read.
		{name: "artifacts=brief", fixture: "issue.artifacts-brief", target: firstLoadIssuePath("?artifacts=brief"), check: firstLoadBriefIssue},
		// The messages outline.
		{name: "messages outline=true", fixture: "messages.outline", target: firstLoadIssuePath("/messages?outline=true"), check: firstLoadOutline},
		// Named sessions and roles.
		{name: "agents id=", fixture: "agents.id", target: "/api/v1/agents?id=" + firstLoadPlanner, check: firstLoadAgents(firstLoadPlanner)},
		{name: "agents role=", fixture: "agents.role", target: "/api/v1/agents?role=implementer", check: firstLoadAgents(firstLoadImplementer, firstLoadStalled)},
		{name: "agents id= and role=", fixture: "agents.id-role", target: "/api/v1/agents?id=" + firstLoadPlanner + "&role=reviewer", check: firstLoadAgents(firstLoadReviewer, firstLoadPlanner)},
		{name: "agents two ids", target: "/api/v1/agents?id=" + firstLoadTester + "&id=" + firstLoadPlanner, check: firstLoadAgents(firstLoadTester, firstLoadPlanner)},
		{name: "agents an id no session holds", target: "/api/v1/agents?id=ses-nobody", check: firstLoadAgents()},
		{
			name: "agents session= is the acting session beside id=", caller: firstLoadAgent,
			target: "/api/v1/agents?session=" + firstLoadPlanner + "&id=" + firstLoadTester, check: firstLoadAgents(firstLoadTester),
		},
		{
			name: "agents session= is the acting session beside role=", caller: firstLoadAgent,
			target: "/api/v1/agents?session=" + firstLoadPlanner + "&role=tester", check: firstLoadAgents(firstLoadTester),
		},
		{name: "agents session= alone reads the whole list", caller: firstLoadAgent, target: "/api/v1/agents?session=" + firstLoadPlanner, check: firstLoadWholeAgents},
		{name: "agents 100 ids and roles", target: "/api/v1/agents?" + firstLoadNamedSessions(99, 1).Encode(), check: firstLoadAgents(firstLoadPlanner, firstLoadStalled, firstLoadImplementer)},
		{name: "agents 101 ids", target: "/api/v1/agents?" + firstLoadNamedSessions(101, 0).Encode(), check: firstLoadRefused},
		{name: "agents 100 ids and a role", target: "/api/v1/agents?" + firstLoadNamedSessions(100, 1).Encode(), check: firstLoadRefused},
		// Event marks.
		{name: "events fields=marks", fixture: "events.fields-marks", target: firstLoadIssuePath("/events?limit=200&order=desc&fields=marks"), check: firstLoadEventMarks(firstLoadIssuePath("/events?limit=200&order=desc"))},
		{name: "events head fields=marks", fixture: "events-head.fields-marks", target: firstLoadIssuePath("/events?limit=1&order=desc&fields=marks"), check: firstLoadEventMarks(firstLoadIssuePath("/events?limit=1&order=desc"))},
		// Thread pages with reply heads.
		{name: "comments thread page replies=heads", fixture: "comments-threads.replies-heads", target: firstLoadIssuePath("/comments?limit=20&person=in&order=activity&replies=heads"), check: firstLoadCommentHeads},
		{name: "messages thread page replies=heads", fixture: "messages-threads.replies-heads", target: firstLoadIssuePath("/messages?limit=20&person=in&order=activity&replies=heads"), check: firstLoadMessageHeads},
		{name: "asks thread page replies=heads", fixture: "asks-threads.replies-heads", target: firstLoadIssuePath("/asks?limit=20&thread=1&order=activity&replies=heads"), check: firstLoadAskHeads},
		// Counts-sized reads.
		{name: "asks words=none", fixture: "asks.words-none", target: firstLoadIssuePath("/asks?state=all&words=none"), check: firstLoadAsksWithoutWords},
		{name: "coverage words=none", fixture: "coverage.words-none", target: firstLoadIssuePath("/coverage?words=none"), check: firstLoadCoverageWithoutWords},
		// The decisions outline.
		{name: "decisions outline=true", fixture: "decisions.outline", target: firstLoadIssuePath("/decisions?outline=true"), check: firstLoadDecisionsOutline},
		// The names read with what its blocks cite: r-cites cites r-two, then r-three, which the
		// request names and so is not answered again, then FLD-2 by its key written bare, then r-two
		// once more; r-two's own citation of r-one is not followed, and r-three cites no address.
		{
			name: "reference-targets cited=include", fixture: "reference-targets.cited-include",
			target: firstLoadReferenceTargets("cited=include", firstLoadCitingRefs...),
			check: firstLoadCitedTargets(firstLoadCitingRefs,
				[]string{firstLoadSpecBlock(firstLoadIssue, "r-two"), "dispatch://" + firstLoadCitingIssue}),
		},
		// A request naming r-two beside r-cites: r-cites' citations come first, r-two not among
		// them, and then r-two's own, r-one, since r-two is a block the request names.
		{
			name: "reference-targets cited=include of a block a ref names",
			target: firstLoadReferenceTargets("cited=include",
				firstLoadSpecBlock(firstLoadCitingIssue, "r-cites"), firstLoadSpecBlock(firstLoadIssue, "r-two")),
			check: firstLoadCitedTargets(
				[]string{firstLoadSpecBlock(firstLoadCitingIssue, "r-cites"), firstLoadSpecBlock(firstLoadIssue, "r-two")},
				[]string{firstLoadSpecBlock(firstLoadIssue, "r-three"), "dispatch://" + firstLoadCitingIssue, firstLoadSpecBlock(firstLoadIssue, "r-one")}),
		},
		// A block whose words cite no dispatch:// address answers the read without the option's
		// members, none of them cited, under an ETag of its own.
		{
			name:   "reference-targets cited=include of a block that cites nothing",
			target: firstLoadReferenceTargets("cited=include", firstLoadSpecBlock(firstLoadIssue, "r-three")),
			check:  firstLoadCitedTargets([]string{firstLoadSpecBlock(firstLoadIssue, "r-three")}, nil),
		},
		// What a block cites is read from its text_tree, which a caller that asks for no tree is
		// not given, so the option is refused it.
		{
			name: "refused reference-targets cited=include without trees", headers: firstLoadWithoutTrees,
			target: firstLoadReferenceTargets("cited=include", firstLoadCitingRefs...), check: firstLoadRefused,
		},
	}
	// A bad value of each option.
	for _, bad := range []struct{ name, target string }{
		{"results=bogus", results + "?results=bogus"},
		{"results named twice", results + "?results=drawn&results=standing"},
		{"check_words=bogus", results + "?check_words=bogus"},
		{"check= empty", results + "?check="},
		{"artifacts=bogus", firstLoadIssuePath("?artifacts=bogus")},
		{"outline=bogus", firstLoadIssuePath("/messages?outline=bogus")},
		{"agents id= empty", "/api/v1/agents?id="},
		{"agents role= empty", "/api/v1/agents?role="},
		{"events fields=bogus", firstLoadIssuePath("/events?limit=200&order=desc&fields=bogus")},
		{"events head fields=bogus", firstLoadIssuePath("/events?limit=1&order=desc&fields=bogus")},
		{"comments thread page replies=bogus", firstLoadIssuePath("/comments?limit=20&person=in&order=activity&replies=bogus")},
		{"messages thread page replies=bogus", firstLoadIssuePath("/messages?limit=20&person=in&order=activity&replies=bogus")},
		{"asks thread page replies=bogus", firstLoadIssuePath("/asks?limit=20&thread=1&order=activity&replies=bogus")},
		{"asks words=bogus", firstLoadIssuePath("/asks?state=all&words=bogus")},
		{"coverage words=bogus", firstLoadIssuePath("/coverage?words=bogus")},
		{"decisions outline=bogus", firstLoadIssuePath("/decisions?outline=bogus")},
		{"decisions outline named twice", firstLoadIssuePath("/decisions?outline=true&outline=true")},
		{"reference-targets cited=bogus", firstLoadReferenceTargets("cited=bogus", firstLoadCitingRefs...)},
		{"reference-targets cited named twice", firstLoadReferenceTargets("cited=include&cited=include", firstLoadCitingRefs...)},
	} {
		rows = append(rows, firstLoadOptionRow{name: "refused " + bad.name, target: bad.target, check: firstLoadRefused})
	}
	return rows
}

// firstLoadRefused fails t unless got is the refusal of a bad query, 400 INVALID_QUERY.
func firstLoadRefused(t *testing.T, _ *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	if got.status != http.StatusBadRequest {
		t.Fatalf("answered %d %s, want 400 INVALID_QUERY: the option is not read", got.status, firstLoadAbbreviate(got.body))
	}
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(got.body, &refusal); err != nil || refusal.Code != "INVALID_QUERY" {
		t.Fatalf("answered 400 %s, want the code INVALID_QUERY", got.body)
	}
}

// firstLoadNamedSessions is a query naming ids ids and roles roles: ses-planner first, then
// sessions no listener holds, and the role implementer, then roles nobody holds.
func firstLoadNamedSessions(ids, roles int) url.Values {
	query := url.Values{}
	for index := range ids {
		if index == 0 {
			query.Add("id", firstLoadPlanner)
			continue
		}
		query.Add("id", fmt.Sprintf("ses-unknown-%03d", index))
	}
	for index := range roles {
		if index == 0 {
			query.Add("role", "implementer")
			continue
		}
		query.Add("role", fmt.Sprintf("role-unknown-%03d", index))
	}
	return query
}

// firstLoadStandingFields are the standing fields a narrowed result keeps:
// what checkStanding, standsAtBasis and namedCommit read.
var firstLoadStandingFields = []string{
	"id", "commit_stands", "commit_sha", "check_words_moved", "verdict", "created_at", "retracted", "not_counted",
}

// firstLoadStandingLeftOut are the fields of a whole result a standing-only one leaves out though
// they name no words or counts: which check, wording, issue and event it was recorded under,
// which no standing reads of it.
var firstLoadStandingLeftOut = []string{
	"issue_key", "check_issue_key", "check_artifact_id", "check_block_id", "check_version", "check_sha256", "event_seq",
}

// firstLoadWithoutTrees is the header of a read that asks for no display tree, as a caller that
// sends no Dispatch-Trees: 1 does.
var firstLoadWithoutTrees = map[string]string{displayTreesHeader: "0"}

// firstLoadStandingOnly is result with its standing fields alone, those it carries, and
// standing_only: true.
func firstLoadStandingOnly(result map[string]any) map[string]any {
	standing := map[string]any{"standing_only": true}
	for _, field := range firstLoadStandingFields {
		if value, held := result[field]; held {
			standing[field] = value
		}
	}
	return standing
}

// firstLoadDrawnOf is the index of a check's drawn result among its results, newest first as the
// default answers them: the newest nobody withdrew and that counts for something, else the newest
// (statement-state.ts's checkReading); -1 where it has none.
func firstLoadDrawnOf(results []any) int {
	for index, result := range results {
		row := result.(map[string]any)
		if _, retracted := row["retracted"]; !retracted && (row["not_counted"] == nil || row["not_counted"] == "") {
			return index
		}
	}
	if len(results) == 0 {
		return -1
	}
	return 0
}

// The live-deploy comparison can leave the newest result uncounted. The narrowed
// read keeps that reason, draws the same older evidence whole, and keeps the newest
// result whole only when no evidence stands.
func TestFirstLoadResultsKeepUncountedStanding(t *testing.T) {
	t.Parallel()
	reason := "it was recorded before the current deploy of the program this check reads"
	newest := displaymodel.CheckResult{ID: "newest", NotCounted: reason}
	older := displaymodel.CheckResult{ID: "older"}
	encoded, err := json.Marshal(standingOf(newest))
	if err != nil {
		t.Fatal(err)
	}
	body := firstLoadObject(t, "standing-only result", firstLoadDecode(t, "standing-only result", encoded))
	if got := body["not_counted"]; got != reason {
		t.Fatalf("standing-only JSON not_counted = %v, want %q", got, reason)
	}
	for _, row := range []struct {
		name    string
		results []displaymodel.CheckResult
		drawn   int
	}{
		{"older evidence", []displaymodel.CheckResult{newest, older}, 1},
		{"none counts", []displaymodel.CheckResult{newest}, 0},
		{"none recorded", nil, -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := drawnResult(row.results); got != row.drawn {
				t.Fatalf("drawn result = %d, want %d", got, row.drawn)
			}
		})
	}
}

// The wordless routes retain the states the real node routes write, in their JSON
// answers rather than only in the projection's Go fields.
func TestFirstLoadWordlessReadsKeepNodeStates(t *testing.T) {
	t.Parallel()
	handler, _, documents := blockAskHandlerWithDocuments(t)
	issue := createInteractionIssue(t, handler, "WST", "Wordless node states",
		":::requirement{#r1}\nEvery read keeps the node state.\n:::\n\n"+
			":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nShip this week?\n\n- Ship: Now.\n- Hold: Later.\n:::\n")
	settleIssue(t, documents, issue.Key)
	askID := blockAskID(t, handler, issue.Key, "q1")
	addresses := []string{
		refs.BlockRef("dispatch://"+issue.Key+"/spec", "r1"),
		"dispatch://" + issue.Key + "/ask/" + askID,
	}
	readRow := func(t *testing.T, path, member string) map[string]any {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s, want 200", path, response.Code, response.Body.String())
		}
		body := firstLoadObject(t, path, firstLoadDecode(t, path, response.Body.Bytes()))
		rows := firstLoadArray(t, path+" "+member, body[member])
		if len(rows) != 1 {
			t.Fatalf("GET %s answers %d %s, want one: %s", path, len(rows), member, response.Body.String())
		}
		return firstLoadObject(t, path+" row", rows[0])
	}
	for _, state := range []string{
		graphstore.StateLive, graphstore.StateProposed, graphstore.StateSettled, graphstore.StateOvertaken,
	} {
		t.Run(state, func(t *testing.T) {
			for _, address := range addresses {
				var response *httptest.ResponseRecorder
				if state == graphstore.StateSettled {
					response = dispatchRequest(t, handler, http.MethodPost, statePath(issue.Key, address, "settle"), nil, "alice")
				} else {
					response = writeStateAs(t, handler, issue.Key, address, state, "alice")
				}
				if response.Code != http.StatusOK {
					t.Fatalf("write %s on %s: status=%d body=%s, want 200", state, address, response.Code, response.Body.String())
				}
			}
			for _, route := range []struct{ suffix, option, member string }{
				{"/coverage", "?words=none", "requirements"},
				{"/decisions", "?outline=true", "entries"},
			} {
				path := "/api/v1/issues/" + issue.Key + route.suffix
				whole := readRow(t, path, route.member)
				narrowed := readRow(t, path+route.option, route.member)
				for _, row := range []map[string]any{whole, narrowed} {
					if route.member == "requirements" {
						if row["block_id"] != "r1" {
							t.Fatalf("%s answers requirement %v, want r1", path, row["block_id"])
						}
					} else {
						node := firstLoadObject(t, path+" node", row["node"])
						if node["kind"] != graphstore.KindAsk || node["id"] != askID {
							t.Fatalf("%s answers node %v, want ask %s", path, node, askID)
						}
					}
				}
				if whole["state"] != state {
					t.Fatalf("GET %s state = %v, want %s", path, whole["state"], state)
				}
				if narrowed["state"] != whole["state"] {
					t.Errorf("GET %s%s state = %v, want default's %v", path, route.option, narrowed["state"], whole["state"])
				}
				if narrowed["words_omitted"] != true {
					t.Errorf("GET %s%s words_omitted = %v, want true", path, route.option, narrowed["words_omitted"])
				}
			}
		})
	}
}

// firstLoadResultsCheck holds an option's answer to the default's
// (GET results) with its checks as expect makes them of the default's.
func firstLoadResultsCheck(results string, expect func(t *testing.T, w *firstLoadWorld, checks []any) []any) func(*testing.T, *firstLoadWorld, firstLoadAnswer) {
	return firstLoadResultsCheckAs(results, nil, expect)
}

// firstLoadResultsCheckAs is firstLoadResultsCheck for an option read with headers beside it: the
// default it is held to is read with the same headers. Each check expect makes that holds a
// text_tree holds no text (firstLoadTextUnderTree).
func firstLoadResultsCheckAs(results string, headers map[string]string, expect func(t *testing.T, w *firstLoadWorld, checks []any) []any) func(*testing.T, *firstLoadWorld, firstLoadAnswer) {
	return func(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
		t.Helper()
		if got.status != http.StatusOK {
			t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
		}
		var read any
		if headers == nil {
			read = w.decoded(t, results)
		} else {
			read = firstLoadDecode(t, results, w.readOK(t, results, headers))
		}
		whole := firstLoadObject(t, "the default results", read)
		want := firstLoadCopy(whole)
		want["checks"] = firstLoadTextUnderTree(expect(t, w, firstLoadArray(t, "the default's checks", whole["checks"])))
		answer := firstLoadDecode(t, "the option's answer", got.body)
		if object, held := answer.(map[string]any); held {
			// An option that answers a check with no result may leave its results out or answer
			// them empty; the two are one answer here.
			for _, check := range firstLoadArrayOr(object["checks"]) {
				if check, held := check.(map[string]any); held && reflect.DeepEqual(check["results"], []any{}) && firstLoadHeld(want, check) {
					delete(check, "results")
				}
			}
		}
		requireFirstLoadShape(t, answer, want)
	}
}

// firstLoadTextUnderTree is checks as a narrowed answer carries them: each that holds a text_tree
// without its text, which a reader reads back from that tree, and each other as it is.
func firstLoadTextUnderTree(checks []any) []any {
	narrowed := make([]any, len(checks))
	for index, check := range checks {
		object, held := check.(map[string]any)
		if _, tree := object["text_tree"]; !held || !tree {
			narrowed[index] = check
			continue
		}
		object = firstLoadCopy(object)
		delete(object, "text")
		narrowed[index] = object
	}
	return narrowed
}

// firstLoadWordsOnce is check, and then requireFirstLoadWordsOnce of the answer, read with display
// trees (Dispatch-Trees: 1) where trees holds and without them otherwise.
func firstLoadWordsOnce(trees bool, check func(*testing.T, *firstLoadWorld, firstLoadAnswer)) func(*testing.T, *firstLoadWorld, firstLoadAnswer) {
	return func(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
		t.Helper()
		check(t, w, got)
		requireFirstLoadWordsOnce(t, got, trees)
	}
}

// requireFirstLoadWordsOnce fails t unless got, a narrowed results answer that carries the checks'
// words, carries each check's words once - its text_tree and no text where the read asked for
// display trees (trees), its text and no text_tree where it did not - and each standing-only
// result without any of firstLoadStandingLeftOut. An answer with no check fails too, so the rule
// is never held of nothing.
func requireFirstLoadWordsOnce(t *testing.T, got firstLoadAnswer, trees bool) {
	t.Helper()
	answer := firstLoadObject(t, "the option's answer", firstLoadDecode(t, "the option's answer", got.body))
	checks := firstLoadArray(t, "the option's checks", answer["checks"])
	if len(checks) == 0 {
		t.Fatal("the answer holds no check, so it shows nothing of how a check's words go")
	}
	want := "text and no text_tree"
	if trees {
		want = "text_tree and no text"
	}
	for _, check := range checks {
		check := firstLoadObject(t, "a check", check)
		_, text := check["text"]
		_, tree := check["text_tree"]
		if text == trees || tree != trees {
			t.Errorf("check %v carries text %t and text_tree %t, want %s: a check's words go once", check["block_id"], text, tree, want)
		}
		for _, result := range firstLoadArrayOr(check["results"]) {
			result := firstLoadObject(t, "a result", result)
			if result["standing_only"] != true {
				continue
			}
			for _, field := range firstLoadStandingLeftOut {
				if value, held := result[field]; held {
					t.Errorf("check %v's standing-only result %v carries %s=%v, which no standing reads", check["block_id"], result["id"], field, value)
				}
			}
		}
	}
}

// requireNarrowedResultComparisons reads one check through the full-evidence, standing and
// no-results paths. Rich result fixtures use it to keep repository and role comparisons equal.
func requireNarrowedResultComparisons(t *testing.T, handler http.Handler, issue, check string) {
	t.Helper()
	world := &firstLoadWorld{handler: handler}
	target := "/api/v1/issues/" + issue + "/results?check=" + url.QueryEscape(check)
	for _, mode := range []struct {
		name   string
		expect func(*testing.T, *firstLoadWorld, []any) []any
	}{
		{"standing", firstLoadStandingResults},
		{"none", firstLoadNoResults},
	} {
		t.Run(mode.name, func(t *testing.T) {
			answer := world.read(t, firstLoadPerson, target+"&results="+mode.name, nil)
			firstLoadResultsCheck(target, mode.expect)(t, world, answer)
		})
	}
}

// firstLoadHeld is whether check is one of want's checks that holds no results key.
func firstLoadHeld(want map[string]any, check map[string]any) bool {
	for _, expected := range firstLoadArrayOr(want["checks"]) {
		expected, _ := expected.(map[string]any)
		if expected["block_id"] == check["block_id"] {
			_, held := expected["results"]
			return !held
		}
	}
	return false
}

// firstLoadDrawnResults is results=drawn's checks: each check's drawn result whole and every
// other result standing-only. It first holds the seed to each case the selection rule reads.
func firstLoadDrawnResults(t *testing.T, w *firstLoadWorld, checks []any) []any {
	t.Helper()
	for block, want := range map[string]string{
		firstLoadDrawn:     w.results["drawn/standing"],
		firstLoadRetracted: w.results["retracted/second"],
		firstLoadOlder:     w.results["older/newest"],
		firstLoadMoved:     w.results["moved/second"],
	} {
		results := firstLoadArray(t, block+"'s results", firstLoadCheckNamed(t, checks, block)["results"])
		drawn := firstLoadDrawnOf(results)
		if drawn < 0 || results[drawn].(map[string]any)["id"] != want {
			t.Fatalf("the seed's %s draws result %d of %s, want %s", block, drawn, firstLoadAbbreviate(firstLoadEncode(results)), want)
		}
	}
	deciding := firstLoadResultNamed(t, firstLoadCheckNamed(t, checks, firstLoadOlder), w.results["older/deciding"])
	if stands, _ := deciding["commit_stands"].(map[string]any); stands["answer"] != model.CommitAtBasis {
		t.Fatalf("the seed's deciding result of %s stands %v, want %s: it must be older than the newest and decide the check", firstLoadOlder, deciding["commit_stands"], model.CommitAtBasis)
	}
	expected := make([]any, len(checks))
	for index, check := range checks {
		check := firstLoadCopy(check.(map[string]any))
		results := firstLoadArray(t, "results", check["results"])
		drawn := firstLoadDrawnOf(results)
		narrowed := make([]any, len(results))
		for position, result := range results {
			if position == drawn {
				narrowed[position] = result
				continue
			}
			narrowed[position] = firstLoadStandingOnly(result.(map[string]any))
		}
		check["results"] = narrowed
		expected[index] = check
	}
	return expected
}

// firstLoadStandingResults is results=standing's checks: every result standing-only.
func firstLoadStandingResults(t *testing.T, _ *firstLoadWorld, checks []any) []any {
	t.Helper()
	expected := make([]any, len(checks))
	for index, check := range checks {
		check := firstLoadCopy(check.(map[string]any))
		results := firstLoadArray(t, "results", check["results"])
		narrowed := make([]any, len(results))
		for position, result := range results {
			narrowed[position] = firstLoadStandingOnly(result.(map[string]any))
		}
		check["results"] = narrowed
		expected[index] = check
	}
	return expected
}

// firstLoadNoResults is results=none's checks: each check with no result.
func firstLoadNoResults(t *testing.T, _ *firstLoadWorld, checks []any) []any {
	t.Helper()
	expected := make([]any, len(checks))
	for index, check := range checks {
		check := firstLoadCopy(check.(map[string]any))
		delete(check, "results")
		expected[index] = check
	}
	return expected
}

// firstLoadCheckWords are a check's words, which check_words=none leaves out.
var firstLoadCheckWords = []string{"text", "text_tree", "run", "negative_control"}

// firstLoadWithoutCheckWords is check_words=none's checks: each check without its words, marked
// words_omitted, its results as they were.
func firstLoadWithoutCheckWords(t *testing.T, _ *firstLoadWorld, checks []any) []any {
	t.Helper()
	expected := make([]any, len(checks))
	for index, check := range checks {
		check := firstLoadCopy(check.(map[string]any))
		for _, field := range firstLoadCheckWords {
			delete(check, field)
		}
		check["words_omitted"] = true
		expected[index] = check
	}
	return expected
}

// firstLoadOneCheck is check=<block id>'s checks: k-drawn alone, with its results whole, or with
// results=none with its words alone.
func firstLoadOneCheck(noResults bool) func(*testing.T, *firstLoadWorld, []any) []any {
	return func(t *testing.T, _ *firstLoadWorld, checks []any) []any {
		t.Helper()
		check := firstLoadCopy(firstLoadCheckNamed(t, checks, firstLoadDrawn))
		if noResults {
			delete(check, "results")
		}
		return []any{check}
	}
}

// firstLoadCheckNamed is the check of checks with block id block.
func firstLoadCheckNamed(t *testing.T, checks []any, block string) map[string]any {
	t.Helper()
	for _, check := range checks {
		if check, held := check.(map[string]any); held && check["block_id"] == block {
			return check
		}
	}
	t.Fatalf("the default results hold no check %s", block)
	return nil
}

// firstLoadResultNamed is the result of check with that id.
func firstLoadResultNamed(t *testing.T, check map[string]any, id string) map[string]any {
	t.Helper()
	for _, result := range firstLoadArrayOr(check["results"]) {
		if result, held := result.(map[string]any); held && result["id"] == id {
			return result
		}
	}
	t.Fatalf("check %v holds no result %s", check["block_id"], id)
	return nil
}

// firstLoadBriefIssue is artifacts=brief's check: the issue read with each artifact as
// firstLoadBriefArtifact makes it of the whole read's. The seed's artifacts are documents alone;
// TestTheBriefIssueReadAnswersAFileAndAPictureWithWhatThePageDrawsAlone holds a file and a picture.
func firstLoadBriefIssue(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
	}
	whole := firstLoadObject(t, "the issue read", w.decoded(t, firstLoadIssuePath("")))
	want := firstLoadCopy(whole)
	artifacts := firstLoadArray(t, "the issue's artifacts", whole["artifacts"])
	brief := make([]any, len(artifacts))
	sawNotes := false
	for index, artifact := range artifacts {
		artifact := firstLoadObject(t, "an artifact", artifact)
		if artifact["id"] == w.notes {
			sawNotes = true
			approval, _ := artifact["approval"].(map[string]any)
			if versions := firstLoadArray(t, "versions", artifact["versions"]); len(versions) != 13 || approval["state"] != "stale" {
				t.Fatalf("the seed's notes.md holds %d versions and an approval %v, want 13 and a stale approval", len(versions), artifact["approval"])
			}
		}
		brief[index] = firstLoadBriefArtifact(t, artifact)
	}
	if !sawNotes {
		t.Fatalf("the issue read holds no notes.md (%s)", w.notes)
	}
	want["artifacts"] = brief
	requireFirstLoadShape(t, firstLoadDecode(t, "the option's answer", got.body), want)
}

// firstLoadFileBriefFields are a file's and a picture's fields artifacts=brief keeps, each
// the whole read's, beside its newest version's number and version_count.
var firstLoadFileBriefFields = []string{"id", "slug", "name", "kind", "primary"}

// firstLoadBriefArtifact is artifact, of the whole issue read, as artifacts=brief answers it: a
// document (kind doc) without created_by, its versions its newest version alone with no authors,
// and version_count, how many versions the whole read lists; a file or a picture with its
// firstLoadFileBriefFields, its versions its newest version's number alone, and version_count.
func firstLoadBriefArtifact(t *testing.T, artifact map[string]any) map[string]any {
	t.Helper()
	versions := firstLoadArray(t, "versions", artifact["versions"])
	newest := -1
	for position, version := range versions {
		number, _ := version.(map[string]any)["number"].(json.Number).Int64()
		if newest < 0 {
			newest = position
			continue
		}
		held, _ := versions[newest].(map[string]any)["number"].(json.Number).Int64()
		if number > held {
			newest = position
		}
	}
	count := json.Number(strconv.Itoa(len(versions)))
	if artifact["kind"] != "doc" {
		brief := map[string]any{"version_count": count, "versions": []any{}}
		for _, field := range firstLoadFileBriefFields {
			brief[field] = artifact[field]
		}
		if newest >= 0 {
			brief["versions"] = []any{map[string]any{"number": versions[newest].(map[string]any)["number"]}}
		}
		return brief
	}
	brief := firstLoadCopy(artifact)
	delete(brief, "created_by")
	brief["version_count"] = count
	if newest >= 0 {
		version := firstLoadCopy(versions[newest].(map[string]any))
		delete(version, "authors")
		brief["versions"] = []any{version}
	}
	return brief
}

// TestTheBriefIssueReadAnswersAFileAndAPictureWithWhatThePageDrawsAlone holds artifacts=brief to
// firstLoadBriefArtifact on an issue that holds each kind of artifact, which the first-load seed
// does not: its spec, a picture uploaded twice and a file. Each artifact of the brief read is the
// whole read's as that rule makes it - the picture with its second version's number and a count
// of two, the file with its first and a count of one, and neither with its hash, token, type,
// size, project, session, address key or creation - and the answer holds to the operation's 200
// schema in the committed /api/v1 document, a document and a file each to its own shape.
func TestTheBriefIssueReadAnswersAFileAndAPictureWithWhatThePageDrawsAlone(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createInteractionIssue(t, handler, "TEST", "Files", "A spec")
	path := "/api/v1/issues/" + issue.Key
	uploadImage(t, handler, issue.Key, "diagram.png", "first pixels")
	uploadImage(t, handler, issue.Key, "diagram.png", "second pixels")
	if response := multipartRequest(t, handler, path+"/artifacts", map[string]string{"name": "page.html"}, "page.html", "text/html", []byte("<p>A page.</p>"), "alice"); response.Code != http.StatusCreated {
		t.Fatalf("upload page.html: status=%d body=%s", response.Code, response.Body.String())
	}
	awaitSettledDocuments(t, database)
	read := func(target string) []byte {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return response.Body.Bytes()
	}
	whole := firstLoadObject(t, "the issue read", firstLoadDecode(t, "the issue read", read(path)))
	answer := read(path + "?artifacts=brief")
	artifacts := firstLoadArray(t, "the issue's artifacts", whole["artifacts"])
	kinds := map[string]int{}
	brief := make([]any, len(artifacts))
	for index, artifact := range artifacts {
		artifact := firstLoadObject(t, "an artifact", artifact)
		kind, _ := artifact["kind"].(string)
		kinds[kind]++
		brief[index] = firstLoadBriefArtifact(t, artifact)
		if kind == "image" && fmt.Sprint(brief[index].(map[string]any)["version_count"]) != "2" {
			t.Fatalf("the picture's whole read lists %v versions, want 2: its two uploads", artifact["versions"])
		}
	}
	if !maps.Equal(kinds, map[string]int{"doc": 1, "image": 1, "file": 1}) {
		t.Fatalf("the issue holds the artifacts %v, want its spec, the picture and the file", kinds)
	}
	want := firstLoadCopy(whole)
	want["artifacts"] = brief
	requireFirstLoadShape(t, firstLoadDecode(t, "the option's answer", answer), want)
	body, err := jsonschema.UnmarshalJSON(bytes.NewReader(answer))
	if err != nil {
		t.Fatalf("read the brief answer: %v", err)
	}
	newFirstLoadContract(t).holdBody(t, path+"?artifacts=brief", body)
}

// firstLoadOutline is messages?outline=true's check: unpaged, the threads person=in keeps
// less each Threads-only thread (agents-only.ts's isThreadsOnly), each as the default list
// answers it, in its order. The seed's person=in page holds the thread a person wrote in and
// both agent notes, and not the daemon's; of the notes, the one a person answered is kept and
// the one no person answered is not.
func firstLoadOutline(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
	}
	page := firstLoadObject(t, "the person=in page", w.decoded(t, firstLoadIssuePath("/messages?limit=100&person=in&order=activity")))
	held := map[string]bool{}
	for _, row := range firstLoadArray(t, "the person=in page's threads", page["threads"]) {
		held[firstLoadThreadRoot(t, row, "message")] = true
	}
	for name, want := range map[string]bool{"person": true, "answered-note": true, "unanswered-note": true, "daemon": false} {
		if held[w.messages[name]] != want {
			t.Fatalf("the seed's person=in page holds %s: %t, want %t", name, held[w.messages[name]], want)
		}
	}
	keep := map[string]bool{w.messages["person"]: true, w.messages["answered-note"]: true}
	var want []any
	for _, thread := range firstLoadArray(t, "the default messages", w.decoded(t, firstLoadIssuePath("/messages"))) {
		if keep[firstLoadThreadRoot(t, thread, "message")] {
			want = append(want, thread)
		}
	}
	answer := firstLoadDecode(t, "the option's answer", got.body)
	if threads, held := answer.([]any); held {
		ids := map[string]bool{}
		for _, thread := range threads {
			ids[firstLoadThreadRoot(t, thread, "message")] = true
		}
		if !ids[w.messages["answered-note"]] || ids[w.messages["unanswered-note"]] {
			t.Fatalf("outline=true holds the agent note a person answered: %t, and the one no person answered: %t; want true and false",
				ids[w.messages["answered-note"]], ids[w.messages["unanswered-note"]])
		}
	}
	requireFirstLoadShape(t, answer, want)
}

// firstLoadThreadRoot is the id of a thread row's root, under key (message or comment).
func firstLoadThreadRoot(t *testing.T, row any, key string) string {
	t.Helper()
	root, _ := firstLoadObject(t, "a thread", row)[key].(map[string]any)
	id, _ := root["id"].(string)
	if id == "" {
		t.Fatalf("a thread row names no %s: %s", key, firstLoadAbbreviate(firstLoadEncode(row)))
	}
	return id
}

// firstLoadAgents checks the default list's rows of the named sessions alone, in the
// default's order.
func firstLoadAgents(sessions ...string) func(*testing.T, *firstLoadWorld, firstLoadAnswer) {
	return func(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
		t.Helper()
		if got.status != http.StatusOK {
			t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
		}
		want := []any{}
		for _, row := range firstLoadArray(t, "the default agents", w.decoded(t, "/api/v1/agents")) {
			if id, _ := firstLoadObject(t, "an agents row", row)["session_id"].(string); slices.Contains(sessions, id) {
				want = append(want, row)
			}
		}
		if len(want) != len(sessions) {
			t.Fatalf("the default agents list holds %d of the sessions %v, want each", len(want), sessions)
		}
		answer := firstLoadDecode(t, "the option's answer", got.body)
		var answered, named []string
		for _, row := range firstLoadArrayOr(answer) {
			id, _ := firstLoadObject(t, "an agents row", row)["session_id"].(string)
			answered = append(answered, id)
		}
		for _, row := range want {
			id, _ := row.(map[string]any)["session_id"].(string)
			named = append(named, id)
		}
		if !slices.Equal(answered, named) {
			t.Fatalf("answers the sessions %v, want the named sessions and the holders of the named roles alone, %v", answered, named)
		}
		requireFirstLoadShape(t, answer, want)
	}
}

// firstLoadWholeAgents is the check of a read naming neither id nor role: the default list.
func firstLoadWholeAgents(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
	}
	requireFirstLoadShape(t, firstLoadDecode(t, "the option's answer", got.body), w.decoded(t, "/api/v1/agents"))
}

// firstLoadEventMarkFields are an event's fields fields=marks keeps, beside payload.id.
var firstLoadEventMarkFields = []string{"id", "seq", "type", "actor", "issue_key", "project", "artifact_id", "created_at"}

// firstLoadEventMarks checks the default page's events, in its order, each with its
// mark fields alone, each the default's, and of its payload its id alone.
func firstLoadEventMarks(whole string) func(*testing.T, *firstLoadWorld, firstLoadAnswer) {
	return func(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
		t.Helper()
		if got.status != http.StatusOK {
			t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
		}
		events := firstLoadArray(t, "the default events", w.decoded(t, whole))
		narrowed := firstLoadArray(t, "the option's events", firstLoadDecode(t, "the option's answer", got.body))
		if len(narrowed) != len(events) {
			t.Fatalf("fields=marks answers %d events, want the default's %d", len(narrowed), len(events))
		}
		withIDs := 0
		for index, event := range events {
			event := event.(map[string]any)
			marked := firstLoadObject(t, "an event", narrowed[index])
			place := fmt.Sprintf("$[%d]", index)
			for _, field := range slices.Sorted(maps.Keys(marked)) {
				if field != "payload" && !slices.Contains(firstLoadEventMarkFields, field) {
					t.Fatalf("%s (seq %v) keeps %s, which fields=marks leaves out: the option is ignored", place, event["seq"], field)
				}
			}
			for _, field := range firstLoadEventMarkFields {
				if difference := firstLoadDiff(place+"."+field, marked[field], event[field]); difference != "" {
					t.Fatalf("fields=marks: %s", difference)
				}
			}
			payload, _ := event["payload"].(map[string]any)
			id, held := payload["id"]
			if !held {
				if kept, _ := marked["payload"].(map[string]any); len(kept) != 0 {
					t.Fatalf("%s's payload under fields=marks is %s, want none of a payload that names no id", place, firstLoadAbbreviate(firstLoadEncode(marked["payload"])))
				}
				continue
			}
			withIDs++
			if difference := firstLoadDiff(place+".payload", marked["payload"], map[string]any{"id": id}); difference != "" {
				t.Fatalf("fields=marks keeps of a payload its id alone: %s", difference)
			}
		}
		if len(events) > 1 && withIDs == 0 {
			t.Fatalf("the seed's page of %d events holds no payload with an id", len(events))
		}
	}
}

// firstLoadThreadPart is one record of a thread as thread-records.ts's partsOf builds it: whether
// it is on text.
type firstLoadThreadPart struct{ onText bool }

// firstLoadWholeReplies is the ids of the replies of one thread that begin a record of their own,
// by the rule of thread-records.ts's partsOf: the replies read oldest first, a reply whose
// reply_block holds a quote and whose parent's record is on no text begins one, and every other
// reply joins its parent's record, a reply whose parent the thread does not hold joining the
// root's. Those are the replies replies=heads keeps whole.
func firstLoadWholeReplies(t *testing.T, rootID string, rootOnText bool, replies []any, answered func(map[string]any) string) map[string]bool {
	t.Helper()
	ordered := slices.Clone(replies)
	sort.SliceStable(ordered, func(left, right int) bool {
		return firstLoadTime(t, ordered[left].(map[string]any)["created_at"]).Before(firstLoadTime(t, ordered[right].(map[string]any)["created_at"]))
	})
	root := &firstLoadThreadPart{onText: rootOnText}
	partOf := map[string]*firstLoadThreadPart{rootID: root}
	whole := map[string]bool{}
	for _, reply := range ordered {
		reply := reply.(map[string]any)
		id, _ := reply["id"].(string)
		parent, held := partOf[answered(reply)]
		if !held {
			parent = root
		}
		if firstLoadQuote(reply) != "" && !parent.onText {
			whole[id] = true
			partOf[id] = &firstLoadThreadPart{onText: true}
			continue
		}
		partOf[id] = parent
	}
	return whole
}

// firstLoadQuote is the quote of a post's reply_block, "" where it holds none.
func firstLoadQuote(post map[string]any) string {
	block, _ := post["reply_block"].(map[string]any)
	quote, _ := block["quote"].(string)
	return quote
}

// firstLoadStringOr is value as a string, or otherwise where it is none.
func firstLoadStringOr(value any, otherwise string) string {
	if text, held := value.(string); held && text != "" {
		return text
	}
	return otherwise
}

// firstLoadTime is a JSON time.
func firstLoadTime(t *testing.T, value any) time.Time {
	t.Helper()
	text, _ := value.(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("read the time %v: %v", value, err)
	}
	return at
}

// firstLoadReplyIdentity are the fields of a reply replies=heads keeps whatever it leaves out of
// the reply's words: what thread-marks.ts and thread-row.ts read of each entry.
var firstLoadReplyIdentity = []string{"id", "author", "created_at", "deleted_at", "reply_to", "answers", "ask_id", "in_reply_to", "issue_key"}

// requireFirstLoadHeads fails t unless got, the replies of one thread under replies=heads, are
// replies, the default's: those in whole the same, and each other with exactly its retained
// identity and deletion fields and words_omitted:true.
func requireFirstLoadHeads(t *testing.T, place string, got any, replies []any, whole map[string]bool) {
	t.Helper()
	narrowed := firstLoadArray(t, place, got)
	if len(narrowed) != len(replies) {
		t.Fatalf("%s holds %d replies under replies=heads, want the default's %d", place, len(narrowed), len(replies))
	}
	for index, reply := range replies {
		reply := reply.(map[string]any)
		at := fmt.Sprintf("%s[%d]", place, index)
		if whole[reply["id"].(string)] {
			if difference := firstLoadDiff(at, narrowed[index], reply); difference != "" {
				t.Fatalf("replies=heads keeps whole a reply that begins a record of its own: %s", difference)
			}
			continue
		}
		want := map[string]any{"words_omitted": true}
		for _, field := range firstLoadReplyIdentity {
			if value, held := reply[field]; held {
				want[field] = value
			}
		}
		requireFirstLoadShape(t, narrowed[index], want)
	}
}

// requireFirstLoadSeedWhole fails t unless the replies the rule keeps whole in the seed's threads
// (wholes, one set for each of threads, whose replies repliesOf reads) are as named holds them:
// the seed holds each case of the heads rule, on the default page.
func requireFirstLoadSeedWhole(t *testing.T, threads []any, wholes []map[string]bool, repliesOf func(map[string]any) []any, named map[string]bool) {
	t.Helper()
	seen := map[string]bool{}
	held := map[string]bool{}
	for index, thread := range threads {
		for _, reply := range repliesOf(firstLoadObject(t, "a thread", thread)) {
			id, _ := firstLoadObject(t, "a reply", reply)["id"].(string)
			held[id] = true
			seen[id] = wholes[index][id]
		}
	}
	for id, want := range named {
		if !held[id] {
			t.Fatalf("the seed's reply %s is on no thread of the default page", id)
		}
		if seen[id] != want {
			t.Fatalf("the seed's reply %s begins a record of its own: %t, want %t", id, seen[id], want)
		}
	}
}

// requireFirstLoadPage fails t unless got, a page under replies=heads, is page, the default's,
// in every member but its threads, and holds as many threads, which it answers.
func requireFirstLoadPage(t *testing.T, got firstLoadAnswer, page map[string]any) []any {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
	}
	answer := firstLoadObject(t, "the option's page", firstLoadDecode(t, "the option's answer", got.body))
	rest, answerRest := firstLoadCopy(page), firstLoadCopy(answer)
	delete(rest, "threads")
	delete(answerRest, "threads")
	requireFirstLoadShape(t, answerRest, rest)
	threads := firstLoadArray(t, "the default page's threads", page["threads"])
	narrowed := firstLoadArray(t, "the option page's threads", answer["threads"])
	if len(narrowed) != len(threads) {
		t.Fatalf("replies=heads answers %d threads, want the default's %d", len(narrowed), len(threads))
	}
	return narrowed
}

// firstLoadCommentHeads is replies=heads' check on the comment thread page: each thread's
// root and activity the default's, and its replies by requireFirstLoadHeads, a root on text when it
// is anchored or quotes (thread-records.ts's commentRecords).
func firstLoadCommentHeads(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	page := firstLoadObject(t, "the default page", w.decoded(t, firstLoadIssuePath("/comments?limit=20&person=in&order=activity")))
	threads := firstLoadArray(t, "the default page's threads", page["threads"])
	wholes := make([]map[string]bool, len(threads))
	for index, thread := range threads {
		thread := firstLoadObject(t, "a thread", thread)
		root := firstLoadObject(t, "a thread's comment", thread["comment"])
		rootID, _ := root["id"].(string)
		wholes[index] = firstLoadWholeReplies(t, rootID, root["anchor"] != nil || firstLoadQuote(root) != "", firstLoadArrayOr(thread["replies"]),
			func(reply map[string]any) string { return firstLoadStringOr(reply["answers"], rootID) })
	}
	requireFirstLoadSeedWhole(t, threads, wholes, func(thread map[string]any) []any { return firstLoadArrayOr(thread["replies"]) }, map[string]bool{
		w.comments["loose/quoted"]: true, w.comments["loose/plain"]: false,
		w.comments["anchored/quoted"]: false, w.comments["anchored/agent"]: false,
	})
	narrowed := requireFirstLoadPage(t, got, page)
	for index, thread := range threads {
		thread := thread.(map[string]any)
		place := fmt.Sprintf("$.threads[%d]", index)
		kept := firstLoadCopy(firstLoadObject(t, place, narrowed[index]))
		requireFirstLoadHeads(t, place+".replies", kept["replies"], firstLoadArrayOr(thread["replies"]), wholes[index])
		delete(kept, "replies")
		rest := firstLoadCopy(thread)
		delete(rest, "replies")
		if difference := firstLoadDiff(place, kept, rest); difference != "" {
			t.Fatalf("replies=heads keeps each thread's root whole: %s", difference)
		}
	}
}

// firstLoadMessageHeads is replies=heads' check on the message thread page: a message
// thread's root is on no text (thread-records.ts's messageRecords), and a reply answers the
// message its in_reply_to names.
func firstLoadMessageHeads(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	page := firstLoadObject(t, "the default page", w.decoded(t, firstLoadIssuePath("/messages?limit=20&person=in&order=activity")))
	threads := firstLoadArray(t, "the default page's threads", page["threads"])
	wholes := make([]map[string]bool, len(threads))
	for index, thread := range threads {
		thread := firstLoadObject(t, "a thread", thread)
		root := firstLoadObject(t, "a thread's message", thread["message"])
		rootID, _ := root["id"].(string)
		wholes[index] = firstLoadWholeReplies(t, rootID, false, firstLoadArrayOr(thread["replies"]),
			func(reply map[string]any) string { return firstLoadStringOr(reply["in_reply_to"], rootID) })
	}
	requireFirstLoadSeedWhole(t, threads, wholes, func(thread map[string]any) []any { return firstLoadArrayOr(thread["replies"]) }, map[string]bool{
		w.messages["person/quoted"]: true, w.messages["person/quoted-again"]: false,
		w.messages["person/agent"]: false, w.messages["answered-note/person"]: false,
	})
	narrowed := requireFirstLoadPage(t, got, page)
	for index, thread := range threads {
		thread := thread.(map[string]any)
		place := fmt.Sprintf("$.threads[%d]", index)
		kept := firstLoadCopy(firstLoadObject(t, place, narrowed[index]))
		requireFirstLoadHeads(t, place+".replies", kept["replies"], firstLoadArrayOr(thread["replies"]), wholes[index])
		delete(kept, "replies")
		rest := firstLoadCopy(thread)
		delete(rest, "replies")
		if difference := firstLoadDiff(place, kept, rest); difference != "" {
			t.Fatalf("replies=heads keeps each thread's root whole: %s", difference)
		}
	}
}

// firstLoadAskHeads is replies=heads' check on the ask thread page: an ask's record is on
// text when the ask is anchored, and a comment answers the comment its answers names, else the ask
// (thread-records.ts's askRecords). Every member of each row but its thread's replies is the
// default's.
func firstLoadAskHeads(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	page := firstLoadObject(t, "the default page", w.decoded(t, firstLoadIssuePath("/asks?limit=20&thread=1&order=activity")))
	threads := firstLoadArray(t, "the default page's threads", page["threads"])
	repliesOf := func(row map[string]any) []any {
		thread, _ := row["thread"].(map[string]any)
		return firstLoadArrayOr(thread["replies"])
	}
	wholes := make([]map[string]bool, len(threads))
	for index, row := range threads {
		row := firstLoadObject(t, "an ask row", row)
		askID, _ := row["id"].(string)
		wholes[index] = firstLoadWholeReplies(t, askID, row["anchor"] != nil, repliesOf(row),
			func(reply map[string]any) string { return firstLoadStringOr(reply["answers"], askID) })
	}
	requireFirstLoadSeedWhole(t, threads, wholes, repliesOf, map[string]bool{
		w.comments["ask-loose/quoted"]: true, w.comments["ask-loose/agent"]: false, w.comments["ask-anchored/quoted"]: false,
	})
	narrowed := requireFirstLoadPage(t, got, page)
	for index, row := range threads {
		row := row.(map[string]any)
		place := fmt.Sprintf("$.threads[%d]", index)
		kept := firstLoadCopy(firstLoadObject(t, place, narrowed[index]))
		keptThread := firstLoadCopy(firstLoadObject(t, place+".thread", kept["thread"]))
		requireFirstLoadHeads(t, place+".thread.replies", keptThread["replies"], repliesOf(row), wholes[index])
		delete(keptThread, "replies")
		kept["thread"] = keptThread
		rest := firstLoadCopy(row)
		restThread := firstLoadCopy(firstLoadObject(t, place+".thread", row["thread"]))
		delete(restThread, "replies")
		rest["thread"] = restThread
		if difference := firstLoadDiff(place, kept, rest); difference != "" {
			t.Fatalf("replies=heads keeps each ask and its thread but the replies' words: %s", difference)
		}
	}
}

// firstLoadAskKept are an ask's fields words=none keeps, each the default's, beside its
// answer's presence and option ids, its resolution's kind, and words_omitted.
var firstLoadAskKept = []string{"id", "issue_key", "kind", "state", "block_id", "block_artifact", "created_at"}

// firstLoadAsksWithoutWords is asks?words=none's check: the default's asks, in its order,
// each with the fields it keeps the default's, words_omitted, no other field, and none of the
// words the default row holds: its question, its answer's text, its resolution's reason and its
// last reply's body.
func firstLoadAsksWithoutWords(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
	}
	asks := firstLoadArray(t, "the default asks", w.decoded(t, firstLoadIssuePath("/asks?state=all")))
	want := make([]any, len(asks))
	for index, ask := range asks {
		ask := firstLoadObject(t, "a default ask", ask)
		marked := map[string]any{"words_omitted": true, "options": nil, "answer": nil}
		for _, field := range firstLoadAskKept {
			if value, held := ask[field]; held {
				marked[field] = value
			}
		}
		if ask["options"] != nil {
			options := firstLoadArray(t, "the default ask's options", ask["options"])
			ids := make([]any, len(options))
			for position, option := range options {
				id := map[string]any{}
				if value, held := firstLoadObject(t, "a default option", option)["id"]; held {
					id["id"] = value
				}
				ids[position] = id
			}
			marked["options"] = ids
		}
		if answer, held := ask["answer"].(map[string]any); held {
			kept := map[string]any{"selected": answer["selected"]}
			if id, held := answer["id"]; held {
				kept["id"] = id
			}
			marked["answer"] = kept
		}
		if resolution, held := ask["resolution"].(map[string]any); held {
			marked["resolution"] = map[string]any{"kind": resolution["kind"]}
		}
		want[index] = marked
	}
	requireFirstLoadShape(t, firstLoadDecode(t, "the option's answer", got.body), want)
}

// firstLoadCoverageWithoutWords is coverage?words=none's check: the default's coverage with
// each requirement without text and text_tree, marked words_omitted.
func firstLoadCoverageWithoutWords(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
	}
	coverage := firstLoadObject(t, "the default coverage", w.decoded(t, firstLoadIssuePath("/coverage")))
	requirements := firstLoadArray(t, "the requirements", coverage["requirements"])
	if len(requirements) != 3 {
		t.Fatalf("the seed's spec holds %d requirements, want 3", len(requirements))
	}
	want := firstLoadCopy(coverage)
	narrowed := make([]any, len(requirements))
	for index, requirement := range requirements {
		requirement := firstLoadCopy(requirement.(map[string]any))
		delete(requirement, "text")
		delete(requirement, "text_tree")
		requirement["words_omitted"] = true
		narrowed[index] = requirement
	}
	want["requirements"] = narrowed
	requireFirstLoadShape(t, firstLoadDecode(t, "the option's answer", got.body), want)
}

// firstLoadEntryWords are an entry's words, which outline=true leaves out of an ask's entry that
// shaped no spec node and holds no reading.
var firstLoadEntryWords = []string{"text", "text_tree", "question", "options", "answer", "answer_tree", "selected", "resolution", "declined_note"}

// firstLoadDecisionsOutlineOf is the decisions read under outline=true as the default read whole
// makes it: its entries alone, no open_questions, document or decisions, in their order, each
// whole but an ask's entry with no shaped link and no reading, which keeps every field but
// firstLoadEntryWords and carries words_omitted: true. It answers too how many entries it left the
// words of out.
func firstLoadDecisionsOutlineOf(t *testing.T, whole map[string]any) (map[string]any, int) {
	t.Helper()
	entries := firstLoadArray(t, "the decisions read's entries", whole["entries"])
	outlined := make([]any, len(entries))
	omitted := 0
	for index, entry := range entries {
		entry := firstLoadCopy(firstLoadObject(t, "an entry", entry))
		node, _ := entry["node"].(map[string]any)
		if node["kind"] == "ask" && len(firstLoadArrayOr(entry["shaped"])) == 0 && len(firstLoadArrayOr(entry["readings"])) == 0 {
			for _, field := range firstLoadEntryWords {
				delete(entry, field)
			}
			entry["words_omitted"] = true
			omitted++
		}
		outlined[index] = entry
	}
	return map[string]any{"entries": outlined}, omitted
}

// firstLoadDecisionsOutline is decisions?outline=true's check: the default read's entries as
// firstLoadDecisionsOutlineOf makes them. The seed's three entries are its asks - the open, the
// answered and the declined one - none of which shaped a spec node or holds a reading, so each
// comes without its words; TestTheDecisionsOutlineKeepsWholeEachEntryAViewDrawsByItsOwnWords holds
// the entries that stay whole.
func firstLoadDecisionsOutline(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
	t.Helper()
	if got.status != http.StatusOK {
		t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
	}
	whole := firstLoadObject(t, "the decisions read", w.decoded(t, firstLoadIssuePath("/decisions")))
	want, omitted := firstLoadDecisionsOutlineOf(t, whole)
	if omitted != 3 {
		t.Fatalf("the seed's decisions read holds %d entries outline=true leaves the words of out, want its three asks", omitted)
	}
	requireFirstLoadShape(t, firstLoadDecode(t, "the option's answer", got.body), want)
}

// firstLoadCitedTargets is reference-targets?cited=include's check, for a request naming refs: the
// members the read without the option answers for refs, in their order, each as it answers it and
// unmarked, and then one member for each of cited, in its order, each as the read without the
// option answers that address alone and marked cited: true; under an ETag that is not the one the
// read without the option answers for refs.
func firstLoadCitedTargets(refs, cited []string) func(*testing.T, *firstLoadWorld, firstLoadAnswer) {
	return func(t *testing.T, w *firstLoadWorld, got firstLoadAnswer) {
		t.Helper()
		if got.status != http.StatusOK {
			t.Fatalf("answered %d %s, want 200", got.status, firstLoadAbbreviate(got.body))
		}
		named := firstLoadReferenceTargets("", refs...)
		want := slices.Clone(firstLoadArray(t, named, firstLoadObject(t, named, w.decoded(t, named))["targets"]))
		if len(cited) > 0 {
			alone := firstLoadReferenceTargets("", cited...)
			for _, member := range firstLoadArray(t, alone, firstLoadObject(t, alone, w.decoded(t, alone))["targets"]) {
				marked := firstLoadCopy(firstLoadObject(t, alone, member))
				marked["cited"] = true
				want = append(want, marked)
			}
		}
		requireFirstLoadShape(t, firstLoadDecode(t, "the option's answer", got.body), map[string]any{"targets": want})
		if without := w.read(t, firstLoadPerson, named, nil); got.etag == "" || got.etag == without.etag {
			t.Fatalf("answered under the ETag %q, and the read without the option under %q: want a tag of its own", got.etag, without.etag)
		}
	}
}

// requireFirstLoadShape fails t unless got is want, naming first a mark want holds that got does
// not (firstLoadMissingMark), then the first place they differ.
func requireFirstLoadShape(t *testing.T, got, want any) {
	t.Helper()
	if missing := firstLoadMissingMark("$", got, want); missing != "" {
		t.Fatalf("the answer carries no mark of what the option leaves out or adds: %s", missing)
	}
	if difference := firstLoadDiff("$", got, want); difference != "" {
		t.Fatalf("the answer is not the narrowed default the option names: %s", difference)
	}
}

// firstLoadMarks are the marks an answer under an option carries of what it left out, and cited,
// the mark of a member it added.
var firstLoadMarks = []string{"standing_only", "words_omitted", "version_count", "cited"}

// firstLoadMissingMark names the first place where want holds a mark (firstLoadMarks) that got
// does not hold with the same value, walking both from path, or answers "".
func firstLoadMissingMark(path string, got, want any) string {
	switch want := want.(type) {
	case map[string]any:
		object, _ := got.(map[string]any)
		for _, mark := range firstLoadMarks {
			if expected, held := want[mark]; held && !reflect.DeepEqual(object[mark], expected) {
				return fmt.Sprintf("%s.%s is %s, want %s", path, mark, firstLoadAbbreviate(firstLoadEncode(object[mark])), firstLoadEncode(expected))
			}
		}
		keys := make([]string, 0, len(want))
		for key := range want {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if missing := firstLoadMissingMark(path+"."+key, object[key], want[key]); missing != "" {
				return missing
			}
		}
	case []any:
		array, _ := got.([]any)
		for index := range min(len(array), len(want)) {
			if missing := firstLoadMissingMark(fmt.Sprintf("%s[%d]", path, index), array[index], want[index]); missing != "" {
				return missing
			}
		}
	}
	return ""
}

// firstLoadDiff names the first place got and want differ, walking objects by sorted key and
// arrays by index from path, or answers "" where they are equal.
func firstLoadDiff(path string, got, want any) string {
	switch want := want.(type) {
	case map[string]any:
		object, held := got.(map[string]any)
		if !held {
			return fmt.Sprintf("%s is %s, want an object %s", path, firstLoadAbbreviate(firstLoadEncode(got)), firstLoadAbbreviate(firstLoadEncode(want)))
		}
		keys := make([]string, 0, len(want)+len(object))
		for key := range want {
			keys = append(keys, key)
		}
		for key := range object {
			if _, held := want[key]; !held {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		for _, key := range keys {
			value, gotHeld := object[key]
			expected, wantHeld := want[key]
			switch {
			case !gotHeld:
				return fmt.Sprintf("%s.%s is absent, want %s", path, key, firstLoadAbbreviate(firstLoadEncode(expected)))
			case !wantHeld:
				return fmt.Sprintf("%s.%s is %s, want no %s", path, key, firstLoadAbbreviate(firstLoadEncode(value)), key)
			}
			if difference := firstLoadDiff(path+"."+key, value, expected); difference != "" {
				return difference
			}
		}
		return ""
	case []any:
		array, held := got.([]any)
		if !held {
			return fmt.Sprintf("%s is %s, want an array of %d", path, firstLoadAbbreviate(firstLoadEncode(got)), len(want))
		}
		for index := range min(len(array), len(want)) {
			if difference := firstLoadDiff(fmt.Sprintf("%s[%d]", path, index), array[index], want[index]); difference != "" {
				return difference
			}
		}
		if len(array) != len(want) {
			return fmt.Sprintf("%s holds %d entries, want %d", path, len(array), len(want))
		}
		return ""
	default:
		if !reflect.DeepEqual(got, want) {
			return fmt.Sprintf("%s is %s, want %s", path, firstLoadAbbreviate(firstLoadEncode(got)), firstLoadAbbreviate(firstLoadEncode(want)))
		}
		return ""
	}
}

// firstLoadDecode is a JSON text as a tree, each number kept as the text it was written as.
func firstLoadDecode(t *testing.T, what string, text []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		t.Fatalf("decode %s: %v\n%s", what, err, firstLoadAbbreviate(string(text)))
	}
	return tree
}

// firstLoadObject is value as an object, failing t where it is none.
func firstLoadObject(t *testing.T, what string, value any) map[string]any {
	t.Helper()
	object, held := value.(map[string]any)
	if !held {
		t.Fatalf("%s is %s, want an object", what, firstLoadAbbreviate(firstLoadEncode(value)))
	}
	return object
}

// firstLoadArray is value as an array, failing t where it is none.
func firstLoadArray(t *testing.T, what string, value any) []any {
	t.Helper()
	array, held := value.([]any)
	if !held {
		t.Fatalf("%s is %s, want an array", what, firstLoadAbbreviate(firstLoadEncode(value)))
	}
	return array
}

// firstLoadArrayOr is value as an array, or none where it is no array.
func firstLoadArrayOr(value any) []any {
	array, _ := value.([]any)
	return array
}

// firstLoadCopy is a shallow copy of object, so a check can change its members.
func firstLoadCopy(object map[string]any) map[string]any {
	copied := make(map[string]any, len(object))
	for key, value := range object {
		copied[key] = value
	}
	return copied
}

// firstLoadEncode is value as compact JSON.
func firstLoadEncode(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprintf("%#v", value)
	}
	return string(encoded)
}

// firstLoadAbbreviate is text cut to what a failure prints.
func firstLoadAbbreviate[T string | []byte](text T) string {
	const most = 600
	if len(text) <= most {
		return string(text)
	}
	return string(text[:most]) + "…"
}

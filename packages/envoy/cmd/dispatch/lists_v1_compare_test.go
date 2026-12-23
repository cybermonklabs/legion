//go:build basebuild

package main

// lists_v1_compare_test.go holds c-v1-same of dispatch://INFRA-7293 (R4): each /api/v1 read this
// issue changes answers the bytes the base build answers, read by both builds off one database.
// It is a per-change tool of the basebuild tag (store_census_test.go says what that tag holds and
// why no CI job runs it): it builds the server at the commit BASELINE_SHA names (baseBuild), so it
// runs from a git clone that holds that commit, by name, as
//
//	BASELINE_SHA=<the head's merge base with main> go test -tags basebuild ./cmd/dispatch/ -run '^TestEveryChangedV1ReadAnswersTheBaseBytes$' -count=1 -v
//
// With V1_SAME_NEGATIVE_CONTROL=1 it runs its negative control: one comment's text is changed
// between the head's reads and the base's, and the comparison must name the bodies that carry it.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
)

// v1SameNegativeControl is the variable whose value 1 runs the negative control.
const v1SameNegativeControl = "V1_SAME_NEGATIVE_CONTROL"

// v1SameSigningKey is the one DISPATCH_SIGNING_KEY every process of the run carries: the two
// builds serve one database at once, and a process whose key a live peer does not share refuses
// to start (processes.Register).
const v1SameSigningKey = "lists-v1-same-signing-key"

// v1SameSubjects is how many people, issues and documents each read of the matrix is made for.
const v1SameSubjects = 30

// v1SameProject is the project of the issues and documents the head's API writes beside the
// seed's, so each comment list of the matrix holds comments a writer of the server wrote, with
// their events, which a read at the cut finds (the seed writes comments with no event, which no
// cut finds: asof's comments shadow).
const v1SameProject = "VS"

// v1SameSizes are the sizes the run seeds (listseed.Seed): 5,000 roster sessions, read whole by
// GET /api/v1/agents; 30 people, person-0 with 5,000 direct threads to 10 sessions and 2,000 issue
// marks, person-1 with 3,000 threads to 3,000 sessions, person-2 with 10 threads to 10 sessions,
// and 27 more with a little of everything; an issue with 5,000 comments and 2,000 events, and a
// document with 5,000 comments. The largest of each kind is large and the run stays within an
// issue pod's 8 GiB beside the two processes it boots: a fifth to a half of the page tests'
// TestSizes.
func v1SameSizes() listseed.Sizes {
	few := listseed.Person{Threads: 20, ThreadSessions: 10, IssueMarks: 20, DocumentMarks: 20, ThreadMarks: 20, MessageMarks: 5, AskMarks: 20}
	people := []listseed.Person{
		{Threads: 5000, ThreadSessions: 10, IssueMarks: 2000, DocumentMarks: 200, ThreadMarks: 200, MessageMarks: 200, AskMarks: 200},
		{Threads: 3000, ThreadSessions: 3000, IssueMarks: 20, DocumentMarks: 20, ThreadMarks: 20, MessageMarks: 5, AskMarks: 20},
		{Threads: 10, ThreadSessions: 10, IssueMarks: 20, DocumentMarks: 20, ThreadMarks: 20, MessageMarks: 5, AskMarks: 20},
	}
	for len(people) < v1SameSubjects {
		people = append(people, few)
	}
	return listseed.Sizes{
		Sessions:         5000,
		SessionEvents:    3000,
		Asks:             500,
		IssueComments:    5000,
		IssueEvents:      2000,
		DocumentComments: 5000,
		People:           people,
	}
}

// v1SameSubject is one of the 30 a read of the matrix is made for: its name in the report, the
// credential the read presents and its name, and the issue and document the read's path names.
type v1SameSubject struct {
	name       string
	credential string
	header     http.Header
	// key is the issue, artifact the document: the one ?artifact= names on an issue's list, and
	// the document whose list GET /api/v1/artifacts/{id}/comments reads.
	key, artifact string
}

// v1SameRead is one row of R4's matrix: a changed /api/v1 read (plan, "Each route of this issue
// (R3) and each changed /api/v1 read (R4)") in one shape, made for the 30 subjects of its kind,
// each with and without Dispatch-Trees: 1, at the present and at the cut. present is the status
// the head answers at the present and atACut the status it answers at the cut: 200 for a read
// that serves history, 400 for one whose as_of gate refuses a cut (AS_OF_NOT_SERVED), whose
// refusal the base's is compared with as an answer is, and 0 for GET /auth/whoami, which no as_of
// gate reads. A read the head answers with another status fails the run, so a cut that missed
// the history it was meant to read, or a present read that answered a refusal, cannot pass as two
// equal answers.
type v1SameRead struct {
	route    string
	shape    string
	subjects func(*v1SameFixtures) []v1SameSubject
	path     func(v1SameSubject) string
	present  int
	atACut   int
}

// v1SameReads is R4's matrix. Any other /api/v1 GET whose handler or statement this issue's diff
// changes, task 10's fixes among them, must be added here as a row of its own: the reviewer holds
// this table to the diff.
var v1SameReads = []v1SameRead{
	{
		route: "GET /api/v1/agents", shape: "the roster's every session",
		subjects: (*v1SameFixtures).peopleSubjects, path: func(v1SameSubject) string { return "/api/v1/agents" },
		present: http.StatusOK, atACut: http.StatusBadRequest,
	},
	{
		route: "GET /api/v1/me/agents/state", shape: "the reader's every session",
		subjects: (*v1SameFixtures).peopleSubjects, path: func(v1SameSubject) string { return "/api/v1/me/agents/state" },
		present: http.StatusOK, atACut: http.StatusBadRequest,
	},
	{
		route: "GET /api/v1/me/state", shape: "the reader's every issue, a control: its code does not change",
		subjects: (*v1SameFixtures).peopleSubjects, path: func(v1SameSubject) string { return "/api/v1/me/state" },
		present: http.StatusOK, atACut: http.StatusBadRequest,
	},
	{
		route: "GET /api/v1/issues/{key}/comments", shape: "unpaged",
		subjects: (*v1SameFixtures).issueSubjects, path: func(s v1SameSubject) string { return "/api/v1/issues/" + s.key + "/comments" },
		present: http.StatusOK, atACut: http.StatusOK,
	},
	{
		route: "GET /api/v1/issues/{key}/comments", shape: "artifact=, the issue's document",
		subjects: (*v1SameFixtures).issueSubjects,
		path: func(s v1SameSubject) string {
			return "/api/v1/issues/" + s.key + "/comments?artifact=" + url.QueryEscape(s.artifact)
		},
		present: http.StatusOK, atACut: http.StatusOK,
	},
	{
		route: "GET /api/v1/issues/{key}/comments", shape: "order=activity, a page of threads",
		subjects: (*v1SameFixtures).issueSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/issues/" + s.key + "/comments?order=activity" },
		present:  http.StatusOK, atACut: http.StatusBadRequest,
	},
	{
		route: "GET /api/v1/artifacts/{id}/comments", shape: "a document no issue holds",
		subjects: (*v1SameFixtures).documentSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/artifacts/" + s.artifact + "/comments" },
		present:  http.StatusOK, atACut: http.StatusOK,
	},
	{
		route: "GET /api/v1/whoami", shape: "a person signed in",
		subjects: (*v1SameFixtures).peopleSubjects, path: func(v1SameSubject) string { return "/api/v1/whoami" },
		present: http.StatusOK, atACut: http.StatusBadRequest,
	},
	{
		route: "GET /api/v1/whoami", shape: "a person's personal token",
		subjects: (*v1SameFixtures).tokenSubjects, path: func(v1SameSubject) string { return "/api/v1/whoami" },
		present: http.StatusOK, atACut: http.StatusBadRequest,
	},
	{
		route: "GET /auth/whoami", shape: "a person signed in",
		subjects: (*v1SameFixtures).peopleSubjects, path: func(v1SameSubject) string { return "/auth/whoami" },
		present: http.StatusOK,
	},
}

// v1SameOwner is one issue of the matrix and the document its ?artifact= names.
type v1SameOwner struct{ key, artifact string }

// v1SameFixtures is what the two builds read: the 30 people's personal tokens, the 30 issues
// (BigIssue, the largest, first) and the 30 documents no issue holds (the big document first) the
// comment lists are read on, and the cut, the database's clock between the two rounds of comments
// the head's API wrote.
type v1SameFixtures struct {
	tokens    []string
	issues    []v1SameOwner
	documents []string
	cut       string
}

// v1SameReader is the n'th person, by the header identity every process of this package trusts,
// and that credential's name.
func v1SameReader(n int) (string, http.Header) {
	login := listseed.Login(n % v1SameSubjects)
	return login + "'s header identity", asUser(login)
}

// peopleSubjects are the 30 people, each reading as itself.
func (f *v1SameFixtures) peopleSubjects() []v1SameSubject {
	subjects := make([]v1SameSubject, v1SameSubjects)
	for n := range subjects {
		credential, header := v1SameReader(n)
		subjects[n] = v1SameSubject{name: listseed.Login(n), credential: credential, header: header}
	}
	return subjects
}

// tokenSubjects are the 30 people, each reading with its personal token.
func (f *v1SameFixtures) tokenSubjects() []v1SameSubject {
	subjects := make([]v1SameSubject, v1SameSubjects)
	for n := range subjects {
		subjects[n] = v1SameSubject{
			name: listseed.Login(n), credential: listseed.Login(n) + "'s personal token",
			header: http.Header{"Authorization": {"Bearer " + f.tokens[n]}},
		}
	}
	return subjects
}

// issueSubjects are the 30 issues, each read by a person of its own.
func (f *v1SameFixtures) issueSubjects() []v1SameSubject {
	subjects := make([]v1SameSubject, len(f.issues))
	for n, issue := range f.issues {
		credential, header := v1SameReader(n)
		subjects[n] = v1SameSubject{name: "issue " + issue.key, credential: credential, header: header, key: issue.key, artifact: issue.artifact}
	}
	return subjects
}

// documentSubjects are the 30 documents no issue holds, each read by a person of its own.
func (f *v1SameFixtures) documentSubjects() []v1SameSubject {
	subjects := make([]v1SameSubject, len(f.documents))
	for n, document := range f.documents {
		credential, header := v1SameReader(n)
		subjects[n] = v1SameSubject{name: "document " + document, credential: credential, header: header, artifact: document}
	}
	return subjects
}

// v1SameListener is the Envoy listener both processes are given (ENVOY_URL). It stands in for
// startFakeListener, which the multiprocess tag holds (multiprocess_test.go) and whose sessions
// carry no last_seen, state or host: it answers GET /v1/sessions with the sessions it holds, none
// until the seed has run and the seed's after, counts each read it answers once it holds them,
// and answers every other request 404.
type v1SameListener struct {
	server *httptest.Server

	mu       sync.Mutex
	sessions []envoy.Session
	reads    int
}

func startV1SameListener(t *testing.T) *v1SameListener {
	t.Helper()
	listener := &v1SameListener{}
	listener.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		listener.mu.Lock()
		sessions := listener.sessions
		if sessions != nil {
			listener.reads++
		}
		listener.mu.Unlock()
		if sessions == nil {
			sessions = []envoy.Session{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(sessions)
	}))
	t.Cleanup(listener.server.Close)
	return listener
}

// hold makes sessions the listener's from now on.
func (l *v1SameListener) hold(sessions []envoy.Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions = sessions
}

// readsOfTheSeedsSessions is how many reads the listener answered with the seed's sessions.
func (l *v1SameListener) readsOfTheSeedsSessions() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads
}

// v1SameComment posts body as a comment through route as header's caller, with the other members
// of input, and answers the comment's id.
func v1SameComment(t *testing.T, head *dispatchProcess, route string, header http.Header, body string, input map[string]any) string {
	t.Helper()
	if input == nil {
		input = map[string]any{}
	}
	input["body"] = body
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("encode the comment: %v", err)
	}
	answer := head.send(t, http.MethodPost, route, string(encoded), header)
	var comment struct {
		ID string `json:"id"`
	}
	if answer.status != http.StatusCreated || json.Unmarshal(answer.body, &comment) != nil || comment.ID == "" {
		t.Fatalf("POST %s %s: %s, want 201 with the comment", route, encoded, answer)
	}
	return comment.ID
}

// writeV1SameFixtures writes, through the head's API, what the matrix reads beside the seed: 29
// issues of v1SameProject with their specs and 28 documents of its own, comments on each and on
// the seed's big issue and documents in two rounds, the cut between them, and each person's
// personal token. The first round is a person's comment on every issue, a comment anchored in the
// spec on every third and a session's on every third after, and a comment on every document; the
// second is a reply to each issue's first comment, by another person, a second comment on every
// other issue and on every other document. So each list holds comments of persons and sessions,
// anchored ones and replies, and the list at the cut holds the first round alone.
func writeV1SameFixtures(t *testing.T, head *dispatchProcess, conn *pgx.Conn, corpus listseed.Corpus) *v1SameFixtures {
	t.Helper()
	ctx := context.Background()
	fixtures := &v1SameFixtures{}
	head.createProject(t, v1SameProject, "The v1 comparison")
	fixtures.issues = append(fixtures.issues, v1SameOwner{key: listseed.BigIssue, artifact: corpus.AnchorDocument})
	for n := 1; len(fixtures.issues) < v1SameSubjects; n++ {
		key, spec := head.createIssueIn(t, v1SameProject, fmt.Sprintf("Issue %d of the comparison", n),
			fmt.Sprintf("# Spec %d\n\nThe first line of issue %d.\n\nThe second line of issue %d.\n", n, n, n))
		fixtures.issues = append(fixtures.issues, v1SameOwner{key: key, artifact: spec})
	}
	fixtures.documents = append(fixtures.documents, corpus.BigDocument, corpus.AskDocuments[1])
	for n := 1; len(fixtures.documents) < v1SameSubjects; n++ {
		fixtures.documents = append(fixtures.documents, censusProjectDocument(t, head, v1SameProject,
			fmt.Sprintf("notes-%d.md", n), fmt.Sprintf("# Notes %d\n\nA document of the comparison's own.\n", n)))
	}

	firsts := make([]string, len(fixtures.issues))
	for n, issue := range fixtures.issues {
		route := "/api/v1/issues/" + issue.key + "/comments"
		_, header := v1SameReader(n)
		firsts[n] = v1SameComment(t, head, route, header, fmt.Sprintf("The first comment on %s.", issue.key), nil)
		switch {
		case n > 0 && n%3 == 1:
			v1SameComment(t, head, route, header, "On the first line.", map[string]any{
				"anchor": map[string]any{"artifact": "spec", "quote": fmt.Sprintf("The first line of issue %d.", n)},
			})
		case n%3 == 2:
			censusSessionComment(t, head, issue.key, fmt.Sprintf("A session's comment on %s.", issue.key))
		}
	}
	for n, document := range fixtures.documents {
		_, header := v1SameReader(n)
		v1SameComment(t, head, "/api/v1/artifacts/"+document+"/comments", header, fmt.Sprintf("The first comment on document %d.", n), nil)
	}
	var cut time.Time
	if err := conn.QueryRow(ctx, `select now()`).Scan(&cut); err != nil {
		t.Fatalf("read the database's clock for the cut: %v", err)
	}
	fixtures.cut = cut.UTC().Format(time.RFC3339Nano)
	for n, issue := range fixtures.issues {
		route := "/api/v1/issues/" + issue.key + "/comments"
		_, header := v1SameReader(n + 1)
		v1SameComment(t, head, route, header, fmt.Sprintf("A reply on %s, after the cut.", issue.key), map[string]any{"reply_to": firsts[n]})
		if n%2 == 0 {
			v1SameComment(t, head, route, header, fmt.Sprintf("A second comment on %s, after the cut.", issue.key), nil)
		}
	}
	for n, document := range fixtures.documents {
		if n%2 == 0 {
			_, header := v1SameReader(n + 1)
			v1SameComment(t, head, "/api/v1/artifacts/"+document+"/comments", header, fmt.Sprintf("A second comment on document %d, after the cut.", n), nil)
		}
	}
	for n := range v1SameSubjects {
		fixtures.tokens = append(fixtures.tokens, head.personalToken(t, listseed.Login(n)))
	}
	return fixtures
}

// v1SameCell is one comparison of the matrix: one row's read for one subject, with or without
// Dispatch-Trees: 1, at the present or at the cut.
type v1SameCell struct {
	// row is the read's index in v1SameReads.
	row     int
	read    v1SameRead
	subject v1SameSubject
	trees   bool
	atCut   bool
}

// v1SameCells is every comparison of the matrix, in the order each build is read: each row, for
// each of its 30 subjects, at the present and at the cut, each without and with Dispatch-Trees: 1.
func v1SameCells(t *testing.T, fixtures *v1SameFixtures) []v1SameCell {
	t.Helper()
	var cells []v1SameCell
	for row, read := range v1SameReads {
		subjects := read.subjects(fixtures)
		if len(subjects) != v1SameSubjects {
			t.Fatalf("%s (%s) is read for %d subjects, want %d", read.route, read.shape, len(subjects), v1SameSubjects)
		}
		for _, subject := range subjects {
			for _, atCut := range []bool{false, true} {
				for _, trees := range []bool{false, true} {
					cells = append(cells, v1SameCell{row: row, read: read, subject: subject, trees: trees, atCut: atCut})
				}
			}
		}
	}
	return cells
}

// target is the cell's path and query: at the cut, with as_of naming it.
func (c v1SameCell) target(cut string) string {
	target := c.read.path(c.subject)
	if !c.atCut {
		return target
	}
	separator := "?"
	if strings.Contains(target, "?") {
		separator = "&"
	}
	return target + separator + "as_of=" + url.QueryEscape(cut)
}

// header is the cell's credential, and Dispatch-Trees: 1 where the cell asks for display trees.
func (c v1SameCell) header() http.Header {
	header := c.subject.header.Clone()
	if c.trees {
		header.Set("Dispatch-Trees", "1")
	}
	return header
}

// want is the status the head must answer the cell, 0 where none is held.
func (c v1SameCell) want() int {
	if c.atCut {
		return c.read.atACut
	}
	return c.read.present
}

// describe names the cell as the report does: its route and shape, its path and query, its
// subject and credential, and whether it asked for display trees.
func (c v1SameCell) describe(cut string) string {
	trees := "without Dispatch-Trees"
	if c.trees {
		trees = "with Dispatch-Trees: 1"
	}
	return fmt.Sprintf("%s (%s), GET %s for %s as %s, %s", c.read.route, c.read.shape, c.target(cut), c.subject.name, c.subject.credential, trees)
}

// clipped is body as a failure quotes it: its first 300 bytes.
func clipped(body []byte) string {
	if len(body) > 300 {
		return fmt.Sprintf("%q… (%d bytes)", body[:300], len(body))
	}
	return fmt.Sprintf("%q", body)
}

// v1SameDifference says how base's answer differs from head's: their statuses, and the first
// byte at which the bodies differ, with each body's byte there and 40 bytes around it.
func v1SameDifference(headStatus int, head []byte, baseStatus int, base []byte) string {
	offset := 0
	for offset < len(head) && offset < len(base) && head[offset] == base[offset] {
		offset++
	}
	byteAt := func(body []byte) string {
		if offset >= len(body) {
			return fmt.Sprintf("the end of its %d bytes", len(body))
		}
		return fmt.Sprintf("%q", body[offset:offset+1])
	}
	window := func(body []byte) string {
		return fmt.Sprintf("%q", body[max(0, offset-40):min(len(body), offset+40)])
	}
	return fmt.Sprintf("statuses base %d, head %d (%d and %d bytes); the first differing byte is at offset %d: base %s, head %s; around it base %s, head %s",
		baseStatus, headStatus, len(base), len(head), offset, byteAt(base), byteAt(head), window(base), window(head))
}

// storedRosterSentAt is the sent_at of the route_roster row, the roster every process reads while
// it is fresh.
func storedRosterSentAt(t *testing.T, conn *pgx.Conn) time.Time {
	t.Helper()
	var sentAt time.Time
	if err := conn.QueryRow(context.Background(), `select sent_at from route_roster`).Scan(&sentAt); err != nil {
		t.Fatalf("read the stored roster's sent_at: %v", err)
	}
	return sentAt
}

// TestEveryChangedV1ReadAnswersTheBaseBytes holds c-v1-same (dispatch://INFRA-7293, R4): on one
// seeded database, each /api/v1 read this issue changes answers the head build's reader the bytes
// the base build's reader is answered, over R4's matrix (v1SameReads): each read for 30 people,
// issues or documents, the largest among them, with and without Dispatch-Trees: 1, at the present
// and at a cut, a refusal where the read serves no history.
//
// It holds under two builds on one database, as a rolling release runs them: this tree's build
// boots first on an empty database and migrates it, and stops; listseed.Seed writes the corpus
// (v1SameSizes) on the migrated database, every kept value of this tree's migrations written by
// their triggers as on a deployment; this tree's build boots again and its API writes the rest of
// the fixtures (writeV1SameFixtures); then the base's build (baseBuild) boots on the same database
// beside it and serves the schema this tree's migrations made, which a migration the base cannot
// serve fails. Both processes read one stored roster: the route_roster row the seed writes, fresh
// for ten years (listseed's rosterTTL), so neither asks the listener, which the run checks twice -
// the row's sent_at is the seed's before the first read and after the last, and the listener both
// processes are given (v1SameListener, serving the seed's sessions) answered no read of them.
//
// The head's answers are read first, each body kept in a file, and then the base's, each compared
// byte for byte with the head's; the run reports the count of comparisons the matrix expects and
// the count of identical bodies, and for each body that differs its route, query and credential
// and the first differing byte, with a window around it. With V1_SAME_NEGATIVE_CONTROL=1, one
// comment of the seed's big issue is given other text between the head's reads and the base's, and
// the run must fail naming the bodies that carry it.
//
//nolint:paralleltest // it starts the base build's Dispatch while the head's runs, and reserves no slots (process_slots_test.go).
func TestEveryChangedV1ReadAnswersTheBaseBytes(t *testing.T) {
	ctx := context.Background()
	started := time.Now()
	older := baseBuild(t)
	databaseURL := storetest.Empty(t)
	listener := startV1SameListener(t)
	options := dispatchOptions{SigningKey: v1SameSigningKey, Env: map[string]string{"ENVOY_URL": listener.server.URL}}

	// ───── this tree's build migrates the empty database, and stops ─────
	migrating := startDispatchProcessWith(t, databaseURL, options)
	migrating.waitHealthy(t)
	migrating.Terminate(t)
	migrating.WaitExit(t, "SIGTERM")

	// ───── the seed, on the migrated database, with no process serving it ─────
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect to the run's database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	seeding := time.Now()
	corpus, err := listseed.Seed(ctx, conn, v1SameSizes())
	if err != nil {
		t.Fatalf("seed the corpus: %v", err)
	}
	t.Logf("listseed.Seed wrote %d sessions, %d people, %d asks, %d and %d comments and %d events in %v",
		corpus.Sizes.Sessions, len(corpus.Sizes.People), corpus.Sizes.Asks, corpus.Sizes.IssueComments,
		corpus.Sizes.DocumentComments, corpus.Sizes.IssueEvents, time.Since(seeding).Round(time.Millisecond))
	listener.hold(corpus.Sessions)

	// ───── this tree's build again, its API's fixtures, and the base's build beside it ─────
	head := startDispatchProcessWith(t, databaseURL, options)
	head.waitHealthy(t)
	fixtures := writeV1SameFixtures(t, head, conn, corpus)
	baseOptions := options
	baseOptions.Binary = older
	base := startDispatchProcessWith(t, databaseURL, baseOptions)
	base.waitHealthy(t)
	if sentAt := storedRosterSentAt(t, conn); !sentAt.Equal(corpus.RosterSentAt) {
		t.Fatalf("the stored roster was sent at %v before the first read, want the seed's %v: a process replaced it", sentAt, corpus.RosterSentAt)
	}
	cells := v1SameCells(t, fixtures)
	expected := len(v1SameReads) * v1SameSubjects * 2 * 2
	if len(cells) != expected {
		t.Fatalf("the matrix holds %d comparisons, want %d", len(cells), expected)
	}
	t.Logf("the matrix: %d reads × %d subjects × with and without Dispatch-Trees × the present and the cut %s = %d comparisons; the fixtures were ready after %v",
		len(v1SameReads), v1SameSubjects, fixtures.cut, expected, time.Since(started).Round(time.Second))

	// ───── the head's answers, each kept in a file ─────
	kept := t.TempDir()
	headStatuses := make([]int, len(cells))
	// largest is, for each row, its largest answer at the present and at the cut, so the report
	// says how much each row compares.
	largest := make([][2]int, len(v1SameReads))
	var unexpected []string
	reading := time.Now()
	for index, cell := range cells {
		answer := head.send(t, http.MethodGet, cell.target(fixtures.cut), "", cell.header())
		headStatuses[index] = answer.status
		if want := cell.want(); want != 0 && answer.status != want {
			unexpected = append(unexpected, fmt.Sprintf("%s: the head answered %d %s, want %d", cell.describe(fixtures.cut), answer.status, clipped(answer.body), want))
		}
		at := 0
		if cell.atCut {
			at = 1
		}
		largest[cell.row][at] = max(largest[cell.row][at], len(answer.body))
		if err := os.WriteFile(filepath.Join(kept, strconv.Itoa(index)), answer.body, 0o600); err != nil {
			t.Fatalf("keep the head's answer to %s: %v", cell.describe(fixtures.cut), err)
		}
	}
	t.Logf("the head answered the %d reads in %v", len(cells), time.Since(reading).Round(time.Millisecond))
	for row, read := range v1SameReads {
		t.Logf("%s (%s): the largest of its answers holds %d bytes at the present and %d at the cut", read.route, read.shape, largest[row][0], largest[row][1])
	}
	if len(unexpected) > 0 {
		t.Errorf("%d of the head's %d answers have another status than the matrix names:\n%s", len(unexpected), len(cells), strings.Join(unexpected, "\n"))
	}

	if os.Getenv(v1SameNegativeControl) == "1" {
		changed := corpus.IssueComments[0]
		tag, err := conn.Exec(ctx, `update comments set body = body || ' Changed between the two reads.' where id = $1::uuid`, changed)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("the negative control's change of comment %s: %d rows, %v", changed, tag.RowsAffected(), err)
		}
		t.Logf("the negative control gave comment %s of %s other text between the two reads", changed, listseed.BigIssue)
	}

	// ───── the base's answers, each compared with the head's ─────
	var differences []string
	identical := 0
	reading = time.Now()
	for index, cell := range cells {
		answer := base.send(t, http.MethodGet, cell.target(fixtures.cut), "", cell.header())
		headBody, err := os.ReadFile(filepath.Join(kept, strconv.Itoa(index)))
		if err != nil {
			t.Fatalf("read the head's answer to %s back: %v", cell.describe(fixtures.cut), err)
		}
		if answer.status == headStatuses[index] && bytes.Equal(answer.body, headBody) {
			identical++
			continue
		}
		differences = append(differences, cell.describe(fixtures.cut)+": "+v1SameDifference(headStatuses[index], headBody, answer.status, answer.body))
	}
	t.Logf("the base answered the %d reads in %v", len(cells), time.Since(reading).Round(time.Millisecond))
	if sentAt := storedRosterSentAt(t, conn); !sentAt.Equal(corpus.RosterSentAt) {
		t.Errorf("the stored roster was sent at %v after the last read, want the seed's %v: a process replaced it between the reads", sentAt, corpus.RosterSentAt)
	}
	if reads := listener.readsOfTheSeedsSessions(); reads != 0 {
		t.Errorf("the listener answered %d reads of the seed's sessions: a process read the roster from the listener rather than the stored row", reads)
	}
	t.Logf("c-v1-same: %d comparisons expected, %d made, %d identical bodies, %d different; both builds read the roster the seed stored at %v, and neither asked the listener for it",
		expected, len(cells), identical, len(differences), corpus.RosterSentAt.UTC().Format(time.RFC3339Nano))
	if identical != expected {
		t.Errorf("%d of the %d bodies differ between the base build and this one:\n%s", len(differences), expected, strings.Join(differences, "\n"))
	}
}

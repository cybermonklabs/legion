//go:build basebuild

package main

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

const v1SameNegativeControl = "V1_SAME_NEGATIVE_CONTROL"

const v1SameSigningKey = "lists-v1-same-signing-key"

const v1SameSubjects = 30

const v1SameProject = "VS"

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

type v1SameSubject struct {
	name          string
	credential    string
	header        http.Header
	key, artifact string
	query         string
	sessions      []int
	limit, offset int
	dependency    *v1SameDependency
	eventIDs      []int64
	eventCutIDs   []int64
}

type v1SameRead struct {
	route    string
	shape    string
	subjects func(*v1SameFixtures) []v1SameSubject
	path     func(v1SameSubject) string
	present  int
	atACut   int
	assert   func(*testing.T, v1SameCell, []byte)
}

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
	{
		route: "GET /api/v1/events/log", shape: "bounded global pages before and after the cut",
		subjects: (*v1SameFixtures).eventSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/events/log?" + s.query },
		present:  http.StatusOK, atACut: http.StatusOK, assert: assertV1SameEvents,
	},
	{
		route: "GET /api/v1/agents/{session_id}/answers", shape: "full recent published answers with a fixed since and no max_chars",
		subjects: (*v1SameFixtures).answerSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/agents/" + s.dependency.session + "/answers?" + s.query },
		present:  http.StatusOK, atACut: http.StatusOK, assert: assertV1SameAnswers,
	},
	{
		route: "GET /api/v1/agents/{session_id}/answers", shape: "changes and removals after the shared valid cursor",
		subjects: (*v1SameFixtures).answerChangeSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/agents/" + s.dependency.session + "/answers?" + s.query },
		present:  http.StatusOK, atACut: http.StatusOK, assert: assertV1SameAnswerChanges,
	},
	{
		route: "GET /api/v1/references", shape: "source-sequenced mentions since an actual event",
		subjects: (*v1SameFixtures).dependencySubjects,
		path:     func(s v1SameSubject) string { return s.dependency.referenceRead },
		present:  http.StatusOK, atACut: http.StatusBadRequest, assert: assertV1SameReferences,
	},
	{
		route: "GET /api/v1/reference-reads", shape: "since-reference and routed-ask members",
		subjects: (*v1SameFixtures).referenceBatchSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/reference-reads?" + s.query },
		present:  http.StatusOK, atACut: http.StatusBadRequest, assert: assertV1SameReferenceBatch,
	},
	{
		route: "GET /api/v1/issues", shape: "routed and session-claimed issue sets",
		subjects: (*v1SameFixtures).routedIssueSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/issues?" + s.query },
		present:  http.StatusOK, atACut: http.StatusOK, assert: assertV1SameIssueList,
	},
	{
		route: "GET /api/v1/issues/{key}", shape: "routed and session-claimed issues",
		subjects: (*v1SameFixtures).dependencySubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/issues/" + s.key },
		present:  http.StatusOK, atACut: http.StatusOK, assert: assertV1SameIssue,
	},
	{
		route: "GET /api/v1/inbox", shape: "open asks on routed issues for every recipient",
		subjects: (*v1SameFixtures).dependencySubjects,
		path:     func(v1SameSubject) string { return "/api/v1/inbox?assignee=me" },
		present:  http.StatusOK, atACut: http.StatusOK, assert: assertV1SameInbox,
	},
	{
		route: "GET /api/v1/asks/{id}", shape: "routed issue asks with replies",
		subjects: (*v1SameFixtures).dependencySubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/asks/" + s.dependency.ask },
		present:  http.StatusOK, atACut: http.StatusOK, assert: assertV1SameAsk,
	},
	{
		route: "GET /api/v1/issues/{key}/asks", shape: "thread=1 with actual ask replies and route reach",
		subjects: (*v1SameFixtures).dependencySubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/issues/" + s.key + "/asks?thread=1" },
		present:  http.StatusOK, atACut: http.StatusOK, assert: assertV1SameAskThreads,
	},
}

type v1SameOwner struct{ key, artifact string }

type v1SameFixtures struct {
	tokens       []string
	issues       []v1SameOwner
	documents    []string
	cut          string
	dependencies []v1SameDependency
	answerSince  string
	answerCursor string
	eventAfter   []int64
	eventPresent [][]int64
	eventAtCut   [][]int64
	sourceEvent  int64
}

func v1SameReader(n int) (string, http.Header) {
	login := listseed.Login(n % v1SameSubjects)
	return login + "'s header identity", asUser(login)
}

func (f *v1SameFixtures) peopleSubjects() []v1SameSubject {
	subjects := make([]v1SameSubject, v1SameSubjects)
	for n := range subjects {
		credential, header := v1SameReader(n)
		subjects[n] = v1SameSubject{name: listseed.Login(n), credential: credential, header: header}
	}
	return subjects
}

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

func (f *v1SameFixtures) issueSubjects() []v1SameSubject {
	subjects := make([]v1SameSubject, len(f.issues))
	for n, issue := range f.issues {
		credential, header := v1SameReader(n)
		subjects[n] = v1SameSubject{name: "issue " + issue.key, credential: credential, header: header, key: issue.key, artifact: issue.artifact}
	}
	return subjects
}

func (f *v1SameFixtures) documentSubjects() []v1SameSubject {
	subjects := make([]v1SameSubject, len(f.documents))
	for n, document := range f.documents {
		credential, header := v1SameReader(n)
		subjects[n] = v1SameSubject{name: "document " + document, credential: credential, header: header, artifact: document}
	}
	return subjects
}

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

func (l *v1SameListener) hold(sessions []envoy.Session) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions = sessions
}

func (l *v1SameListener) readsOfTheSeedsSessions() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads
}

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
	writeV1SameDependencies(t, head, conn, fixtures, corpus)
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
		fixtures.tokens = append(fixtures.tokens, head.personalToken(t, listseed.Login(n), "person"))
	}
	finishV1SameDependencies(t, head, conn, fixtures)
	return fixtures
}

type v1SameCell struct {
	row     int
	read    v1SameRead
	subject v1SameSubject
	trees   bool
	atCut   bool
}

func v1SameCells(t *testing.T, fixtures *v1SameFixtures, reads []v1SameRead) []v1SameCell {
	t.Helper()
	var cells []v1SameCell
	for row, read := range reads {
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

func (c v1SameCell) header() http.Header {
	header := c.subject.header.Clone()
	if c.trees {
		header.Set("Dispatch-Trees", "1")
	}
	return header
}

func (c v1SameCell) want() int {
	if c.atCut {
		return c.read.atACut
	}
	return c.read.present
}

func (c v1SameCell) describe(cut string) string {
	trees := "without Dispatch-Trees"
	if c.trees {
		trees = "with Dispatch-Trees: 1"
	}
	return fmt.Sprintf("%s (%s), GET %s for %s as %s, %s", c.read.route, c.read.shape, c.target(cut), c.subject.name, c.subject.credential, trees)
}

func clipped(body []byte) string {
	if len(body) > 300 {
		return fmt.Sprintf("%q… (%d bytes)", body[:300], len(body))
	}
	return fmt.Sprintf("%q", body)
}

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

func storedRosterSentAt(t *testing.T, conn *pgx.Conn) time.Time {
	t.Helper()
	var sentAt time.Time
	if err := conn.QueryRow(context.Background(), `select sent_at from route_roster`).Scan(&sentAt); err != nil {
		t.Fatalf("read the stored roster's sent_at: %v", err)
	}
	return sentAt
}

//nolint:paralleltest // it starts the base build's Dispatch while the head's runs, and reserves no slots (process_slots_test.go).
func TestEveryChangedV1ReadAnswersTheBaseBytes(t *testing.T) {
	mode := os.Getenv("V1_SAME_READS")
	if mode != "" && mode != "roster" && mode != "catalog" {
		t.Fatalf("V1_SAME_READS=%q is invalid. Use roster, catalog, or an empty value for all reads.", mode)
	}
	if mode == "catalog" && os.Getenv(v1SameNegativeControl) == "1" {
		t.Fatal("V1_SAME_NEGATIVE_CONTROL changes a comment or a pod reading. Select the full matrix or roster reads.")
	}
	if mode != "" {
		databaseVariable := storetest.DatabaseURLEnv
		if from := os.Getenv(storetest.DatabaseURLFromEnv); from != "" && os.Getenv(from) != "" {
			databaseVariable = from
		}
		if os.Getenv(databaseVariable) == "" {
			t.Fatalf("%s is unset. The selected v1 comparison requires an isolated PostgreSQL server.", databaseVariable)
		}
	}
	ctx := context.Background()
	started := time.Now()
	listener := startV1SameListener(t)
	options := dispatchOptions{SigningKey: v1SameSigningKey, Env: map[string]string{"ENVOY_URL": listener.server.URL}}
	var older string
	var pods *v1SamePods
	var podHead, podBase string
	if mode == "" || mode == "roster" {
		pods = startV1SamePods(t)
		podHead, podBase = v1SamePodBuilds(t)
	}
	if mode == "roster" {
		options.Binary, older = podHead, podBase
		options.Env["DISPATCH_POD_VIEW_PROJECT"] = "example-project"
		options.Env["DISPATCH_POD_VIEW_LOCATIONS"] = "example-cluster/example-sessions"
		options.Env["V1_SAME_MONITORING_API"] = pods.server.URL
	} else {
		older = baseBuild(t)
	}
	databaseURL := storetest.Empty(t)

	migrating := startDispatchProcessWith(t, databaseURL, options)
	migrating.waitHealthy(t)
	migrating.Terminate(t)
	migrating.WaitExit(t, "SIGTERM")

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

	head := startV1SameProcessForFixtures(t, databaseURL, options)
	head.waitHealthy(t)
	fixtures := writeV1SameFixtures(t, head, conn, corpus)
	head.Terminate(t)
	head.WaitExit(t, "SIGTERM after publishing the comparison fixtures")
	head = startDispatchProcessWith(t, databaseURL, options)
	head.waitHealthy(t)
	baseOptions := options
	baseOptions.Binary = older
	base := startDispatchProcessWith(t, databaseURL, baseOptions)
	base.waitHealthy(t)
	pair := v1SamePair{head: head, base: base, conn: conn, listener: listener, fixtures: fixtures, corpus: corpus}
	t.Logf("the shared fixtures were ready after %v", time.Since(started).Round(time.Second))
	if mode != "roster" {
		if mode != "catalog" {
			prepareV1SameDependencyReads(t, head, base, conn, fixtures)
			pair.compare(t, "ordinary", v1SameReads, func() {
				changed := corpus.IssueComments[0]
				tag, err := conn.Exec(ctx, `update comments set body = body || ' Changed between the two reads.' where id = $1::uuid`, changed)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("the negative control's change of comment %s: %d rows, %v", changed, tag.RowsAffected(), err)
				}
				t.Logf("the negative control gave comment %s of %s other text between the two reads", changed, listseed.BigIssue)
			})
		}
		pair.compare(t, "catalog", v1SameCatalogReads, nil)
		if mode == "catalog" {
			return
		}
		head.Terminate(t)
		head.WaitExit(t, "SIGTERM")
		base.Terminate(t)
		base.WaitExit(t, "SIGTERM")
		options.Binary = podHead
		options.Env["DISPATCH_POD_VIEW_PROJECT"] = "example-project"
		options.Env["DISPATCH_POD_VIEW_LOCATIONS"] = "example-cluster/example-sessions"
		options.Env["V1_SAME_MONITORING_API"] = pods.server.URL
		pair.head = startDispatchProcessWith(t, databaseURL, options)
		pair.head.waitHealthy(t)
		options.Binary = podBase
		pair.base = startDispatchProcessWith(t, databaseURL, options)
		pair.base.waitHealthy(t)
	}
	var negative func()
	if mode == "roster" {
		negative = func() {
			pods.changed.Store(true)
			t.Log("the negative control changed the CPU series from 0.25 to 9.5 between the two reads")
		}
	}
	pair.compare(t, "roster", v1SameRosterReads, negative)
}

type v1SamePair struct {
	head, base *dispatchProcess
	conn       *pgx.Conn
	listener   *v1SameListener
	fixtures   *v1SameFixtures
	corpus     listseed.Corpus
}

func (p v1SamePair) compare(t *testing.T, group string, reads []v1SameRead, negative func()) {
	t.Helper()
	if sentAt := storedRosterSentAt(t, p.conn); !sentAt.Equal(p.corpus.RosterSentAt) {
		t.Fatalf("the stored roster was sent at %v before the first read, want the seed's %v: a process replaced it", sentAt, p.corpus.RosterSentAt)
	}
	cells := v1SameCells(t, p.fixtures, reads)
	expected := len(reads) * v1SameSubjects * 2 * 2
	if len(cells) != expected {
		t.Fatalf("the matrix holds %d comparisons, want %d", len(cells), expected)
	}
	t.Logf("the %s matrix: %d reads × %d subjects × with and without Dispatch-Trees × the present and the cut %s = %d comparisons",
		group, len(reads), v1SameSubjects, p.fixtures.cut, expected)

	kept := t.TempDir()
	if directory := v1SameEvidenceDir(); directory != "" {
		if !filepath.IsAbs(directory) {
			t.Fatal("V1_SAME_EVIDENCE_DIR must be an absolute path")
		}
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatalf("create the response evidence directory: %v", err)
		}
		var err error
		kept, err = os.MkdirTemp(directory, group+"-")
		if err != nil {
			t.Fatalf("create the %s response evidence directory: %v", group, err)
		}
	}
	t.Logf("the %s raw response bodies and statuses are stored in %s", group, kept)
	headStatuses := make([]int, len(cells))
	largest := make([][2]int, len(reads))
	var unexpected []string
	reading := time.Now()
	for index, cell := range cells {
		answer := p.head.send(t, http.MethodGet, cell.target(p.fixtures.cut), "", cell.header())
		headStatuses[index] = answer.status
		if want := cell.want(); want != 0 && answer.status != want {
			unexpected = append(unexpected, fmt.Sprintf("%s: the head answered %d %s, want %d", cell.describe(p.fixtures.cut), answer.status, clipped(answer.body), want))
		}
		if group == "roster" && !cell.atCut && answer.status == http.StatusOK {
			assertV1SameRosterAnswer(t, cell, answer.body, p.corpus)
		}
		at := 0
		if cell.atCut {
			at = 1
		}
		largest[cell.row][at] = max(largest[cell.row][at], len(answer.body))
		if err := os.WriteFile(filepath.Join(kept, strconv.Itoa(index)+".head.body"), answer.body, 0o600); err != nil {
			t.Fatalf("keep the head's answer to %s: %v", cell.describe(p.fixtures.cut), err)
		}
		if cell.read.assert != nil && answer.status == http.StatusOK {
			cell.read.assert(t, cell, answer.body)
		}
	}
	t.Logf("the head answered the %d reads in %v", len(cells), time.Since(reading).Round(time.Millisecond))
	for row, read := range reads {
		t.Logf("%s (%s): the largest of its answers holds %d bytes at the present and %d at the cut", read.route, read.shape, largest[row][0], largest[row][1])
	}
	if len(unexpected) > 0 {
		t.Errorf("%d of the head's %d answers have another status than the matrix names:\n%s", len(unexpected), len(cells), strings.Join(unexpected, "\n"))
	}

	if os.Getenv(v1SameNegativeControl) == "1" && negative != nil {
		negative()
	}

	var differences []string
	identical, permitted := 0, 0
	var lastCatalogBase, lastCatalogHead []byte
	lastCatalogDiff := ""
	reading = time.Now()
	for index, cell := range cells {
		answer := p.base.send(t, http.MethodGet, cell.target(p.fixtures.cut), "", cell.header())
		headBody, err := os.ReadFile(filepath.Join(kept, strconv.Itoa(index)+".head.body"))
		if err != nil {
			t.Fatalf("read the head's answer to %s back: %v", cell.describe(p.fixtures.cut), err)
		}
		if err := os.WriteFile(filepath.Join(kept, strconv.Itoa(index)+".base.body"), answer.body, 0o600); err != nil {
			t.Fatalf("keep the base's answer to %s: %v", cell.describe(p.fixtures.cut), err)
		}
		statuses := fmt.Sprintf("head=%d\nbase=%d\n%s\n", headStatuses[index], answer.status, cell.describe(p.fixtures.cut))
		if err := os.WriteFile(filepath.Join(kept, strconv.Itoa(index)+".status"), []byte(statuses), 0o600); err != nil {
			t.Fatalf("keep the statuses of %s: %v", cell.describe(p.fixtures.cut), err)
		}
		if cell.read.assert != nil && answer.status == http.StatusOK {
			cell.read.assert(t, cell, answer.body)
		}
		rawIdentical := bytes.Equal(answer.body, headBody)
		catalog := group == "catalog" && !cell.atCut && cell.read.route == "GET /api/v1" &&
			answer.status == http.StatusOK && headStatuses[index] == http.StatusOK
		if catalog && !rawIdentical {
			if !bytes.Equal(answer.body, lastCatalogBase) || !bytes.Equal(headBody, lastCatalogHead) {
				name := strconv.Itoa(index)
				diff, err := v1SameCatalogRawDiff(answer.body, headBody, name)
				if err != nil {
					t.Fatalf("diff the raw catalog bodies for %s: %v", cell.describe(p.fixtures.cut), err)
				}
				lastCatalogDiff = filepath.Join(kept, name+".raw.diff")
				if err := os.WriteFile(lastCatalogDiff, []byte(diff), 0o600); err != nil {
					t.Fatalf("keep the raw catalog diff for %s: %v", cell.describe(p.fixtures.cut), err)
				}
				t.Logf("complete raw catalog diff for %s, stored in %s:\n%s", cell.describe(p.fixtures.cut), lastCatalogDiff, diff)
				lastCatalogBase, lastCatalogHead = answer.body, headBody
			} else {
				t.Logf("%s has the same complete raw catalog diff as %s", cell.describe(p.fixtures.cut), lastCatalogDiff)
			}
		}
		if catalog {
			if difference := v1SameCatalogDifference(answer.body, headBody); difference != "" {
				differences = append(differences, cell.describe(p.fixtures.cut)+": "+difference)
			} else if rawIdentical {
				identical++
			} else {
				permitted++
			}
			continue
		}
		if answer.status == headStatuses[index] && rawIdentical {
			identical++
			continue
		}
		differences = append(differences, cell.describe(p.fixtures.cut)+": "+v1SameDifference(headStatuses[index], headBody, answer.status, answer.body))
	}
	t.Logf("the base answered the %d reads in %v", len(cells), time.Since(reading).Round(time.Millisecond))
	if group == "ordinary" {
		var newest int64
		if err := p.conn.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
			t.Fatalf("read the source position after the paired reads: %v", err)
		}
		if newest != p.fixtures.sourceEvent {
			t.Errorf("the event source moved from %d to %d during the paired reads", p.fixtures.sourceEvent, newest)
		}
	}
	if sentAt := storedRosterSentAt(t, p.conn); !sentAt.Equal(p.corpus.RosterSentAt) {
		t.Errorf("the stored roster was sent at %v after the last read, want the seed's %v: a process replaced it between the reads", sentAt, p.corpus.RosterSentAt)
	}
	if read := p.listener.readsOfTheSeedsSessions(); read != 0 {
		t.Errorf("the listener answered %d reads of the seed's sessions: a process read the roster from the listener rather than the stored row", read)
	}
	t.Logf("c-v1-same %s: %d comparisons expected, %d made, %d raw-identical bodies, %d catalog bodies differing by exactly D, %d unexpected differences; both builds read the roster the seed stored at %v, and neither asked the listener for it",
		group, expected, len(cells), identical, permitted, len(differences), p.corpus.RosterSentAt.UTC().Format(time.RFC3339Nano))
	if identical+permitted != expected {
		t.Errorf("%d of the %d %s bodies differ between the base build and this one:\n%s", len(differences), expected, group, strings.Join(differences, "\n"))
	}
}

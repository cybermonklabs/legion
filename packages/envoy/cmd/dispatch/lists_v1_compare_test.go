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
}

type v1SameRead struct {
	route    string
	shape    string
	subjects func(*v1SameFixtures) []v1SameSubject
	path     func(v1SameSubject) string
	present  int
	atACut   int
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
}

type v1SameOwner struct{ key, artifact string }

type v1SameFixtures struct {
	tokens    []string
	issues    []v1SameOwner
	documents []string
	cut       string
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
	return fixtures
}

type v1SameCell struct {
	row     int
	read    v1SameRead
	subject v1SameSubject
	trees   bool
	atCut   bool
}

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

	kept := t.TempDir()
	headStatuses := make([]int, len(cells))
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

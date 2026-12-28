package api

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	eightSavesProject = "WRITE"
	eightSavesAbroad  = "ABROAD"
	eightSavesBlocks  = 1000
	eightSavesMiddle  = 169
	// eightSavesLinked is how many issues of another project stand ready to be linked to.
	eightSavesLinked = 2000
	// So many documents of so many blocks stand on one issue, and an uploaded document of another project has so many blocks that
	// each cite one of theirs.
	eightSavesCited         = 40
	eightSavesCitedBlocks   = 50
	eightSavesLinkingBlocks = 20
)

// eightSavesSessions says, by the fourth part of their ids, how many rows of the graph name a session before its first use
// (background.sql writes them). Over 200 the write leaves those rows to a later pass, so 200 is the most that it rewrites itself.
var eightSavesSessions = map[int]string{1: "a session's first use", 2: "a session's first use, 200 graph rows name it", 3: "a session's first use, 1,000 graph rows name it"}

func eightSavesSession(group, run int) string {
	return fmt.Sprintf("00000000-0000-4000-800%d-%012d", group, run)
}

// eightSaves is a server on one of the databases that the driver made (.measure/eight-saves/drive.py). Its documents settle
// after the test, so no settlement runs beside a request. The file compiles on trees with and without a key fill.
type eightSaves struct {
	handler  http.Handler
	database *store.Store
	server   *httptest.Server
	rig      *brokerTokenRig
	caller   *brokerCaller
	keys     map[string]string
	linked   []string
	cited    []string
}

func eightSavesOpen(t *testing.T) *store.Store {
	t.Helper()
	address := os.Getenv("EIGHT_SAVES_DATABASE")
	if address == "" {
		t.Skip("EIGHT_SAVES_DATABASE names no database")
	}
	database, err := store.Open(t.Context(), address)
	if err != nil {
		t.Fatalf("open the measured database: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	return database
}

func eightSavesNumber(t *testing.T, name string) int {
	t.Helper()
	number, err := strconv.Atoi(os.Getenv(name))
	if err != nil || number < 1 {
		t.Fatalf("%s is %q, want a number above 0", name, os.Getenv(name))
	}
	return number
}

func newEightSaves(t *testing.T, database *store.Store) *eightSaves {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{store: database, settle: time.Hour})
	return &eightSaves{handler: rig.handler, database: database, rig: rig, caller: newBrokerCaller(t)}
}

type eightSavesFiller interface {
	FillKeys(ctx context.Context, log *slog.Logger) error
	KeyFillsDone(ctx context.Context) (bool, error)
}

// eightSavesMigrate brings the database to this tree's schema, with what a server makes at its start (storetest.Open does the same):
// the search indexes and the partition of the documents' trees. A side without them would write without their upkeep.
func eightSavesMigrate(t *testing.T, database *store.Store) {
	t.Helper()
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the database: %v", err)
	}
	if _, err := database.BuildSearchIndexes(t.Context()); err != nil {
		t.Fatalf("build the search indexes: %v", err)
	}
	if _, err := database.RetireIndexes(t.Context()); err != nil {
		t.Fatalf("retire the indexes: %v", err)
	}
	if err := store.EnsureTextTreePartition(t.Context(), database.Pool, pmdoc.DisplayTreeVersion); err != nil {
		t.Fatalf("make the partition of the documents' trees: %v", err)
	}
}

// eightSavesFill ends the key fill, where the tree has one. A batch gives up within half of deadlock_timeout, so it tries again.
func eightSavesFill(t *testing.T, database *store.Store) {
	t.Helper()
	filler, fills := any(database).(eightSavesFiller)
	if !fills {
		return
	}
	for try := 1; ; try++ {
		err := filler.FillKeys(t.Context(), testServerLogger(t))
		done, unread := filler.KeyFillsDone(t.Context())
		if err == nil && unread == nil && done {
			return
		}
		if try == 20 {
			t.Fatalf("after %d tries the key fill is done: %t, %v", try, done, errors.Join(err, unread))
		}
	}
}

// each runs work for every number below count, eight at a time. It prepares, and measures nothing.
func (*eightSaves) each(t *testing.T, count int, work func(at int) error) {
	t.Helper()
	var group sync.WaitGroup
	numbers, faults := make(chan int), make(chan error, 1)
	for range 8 {
		group.Go(func() {
			for at := range numbers {
				if err := work(at); err != nil {
					select {
					case faults <- err:
					default:
					}
				}
			}
		})
	}
	for at := range count {
		numbers <- at
	}
	close(numbers)
	group.Wait()
	select {
	case err := <-faults:
		t.Fatalf("prepare: %v", err)
	default:
	}
}

// post creates what target creates and answers its key, or its id where it has no key.
func (s *eightSaves) post(t *testing.T, target string, body map[string]any) (string, error) {
	t.Helper()
	response := dispatchRequest(t, s.handler, http.MethodPost, target, body, "alice")
	if response.Code != http.StatusCreated {
		return "", fmt.Errorf("POST %s before the clock starts: %d %.500s", target, response.Code, response.Body.String())
	}
	var created struct {
		Key string `json:"key"`
		ID  string `json:"id"`
	}
	err := json.Unmarshal(response.Body.Bytes(), &created)
	return cmp.Or(created.Key, created.ID), err
}

func (s *eightSaves) document(t *testing.T, issue, name, text string) error {
	t.Helper()
	_, err := s.post(t, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": name, "content": text})
	return err
}

func (s *eightSaves) load(t *testing.T) {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), `select key, title from issues order by number, project_key`)
	if err != nil {
		t.Fatal(err)
	}
	type named struct{ Key, Title string }
	issues, err := pgx.CollectRows(rows, pgx.RowToStructByPos[named])
	if err != nil {
		t.Fatal(err)
	}
	s.keys, s.linked, s.cited = map[string]string{}, nil, nil
	for _, issue := range issues {
		s.keys[issue.Title] = issue.Key
		if strings.HasPrefix(issue.Title, "Linked ") {
			s.linked = append(s.linked, issue.Key)
		}
	}
	if len(s.linked) != eightSavesLinked {
		t.Fatalf("there are %d issues to link to, want %d", len(s.linked), eightSavesLinked)
	}
}

// loadCited reads the addresses of the blocks that an upload links to.
func (s *eightSaves) loadCited(t *testing.T) {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), `
		select a.issue_key || '/artifact/' || a.slug || '#b-' || b.block_id
		from document_blocks b join artifacts a on a.id = b.artifact_id
		where a.issue_key = $1 and starts_with(a.name, 'cited-') and b.parent_block_id is null order by a.slug, b.block_id`, s.keys["Cited"])
	if err != nil {
		t.Fatal(err)
	}
	if s.cited, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if len(s.cited) != eightSavesCited*eightSavesCitedBlocks {
		t.Fatalf("there are %d blocks to link to, want %d", len(s.cited), eightSavesCited*eightSavesCitedBlocks)
	}
}

func (s *eightSaves) work(run int) string { return s.keys[fmt.Sprintf("Work %d", run)] }

func eightSavesText(paragraphs int, issue func(paragraph int) string) string {
	var text strings.Builder
	for paragraph := range paragraphs {
		fmt.Fprintf(&text, "Paragraph %d cites dispatch://%s and creates a graph block.\n\n", paragraph, issue(paragraph))
	}
	return text.String()
}

func eightSavesCiting(paragraphs int, issue string) string {
	return eightSavesText(paragraphs, func(int) string { return issue })
}

// linkingText is a document whose blocks each cite a block of the documents that stand on one issue. Each run cites the next ones.
func (s *eightSaves) linkingText(run int) string {
	return eightSavesText(eightSavesLinkingBlocks, func(paragraph int) string {
		return s.cited[(run*eightSavesLinkingBlocks+paragraph)%len(s.cited)]
	})
}

// TestEightSavesData writes what the measured requests need into an empty database.
//
//nolint:paralleltest // it runs alone, for the processes after it.
func TestEightSavesData(t *testing.T) {
	database := eightSavesOpen(t)
	counted := eightSavesNumber(t, "EIGHT_SAVES_COUNTED")
	large, small := eightSavesNumber(t, "EIGHT_SAVES_LARGE")+1+counted, eightSavesNumber(t, "EIGHT_SAVES_SMALL")+1+counted
	began := time.Now()
	// The server runs without autovacuum, so nothing else gives the planner the size of a table that grows from empty.
	done := func(what string) {
		seedExec(t, database, "the statistics after "+what, `analyze`)
		fmt.Printf("PROGRESS %s after %.0fs\n", what, time.Since(began).Seconds())
	}
	eightSavesMigrate(t, database)
	eightSavesFill(t, database)
	done("the schema")
	s := newEightSaves(t, database)
	for _, project := range []string{eightSavesProject, eightSavesAbroad} {
		if _, err := s.post(t, "/api/v1/projects", map[string]any{"key": project, "name": "Saves of " + project}); err != nil {
			t.Fatal(err)
		}
	}
	issue := func(project, title string) error {
		_, err := s.post(t, "/api/v1/issues", map[string]any{"project": project, "title": title, "spec": "A spec.\n", "force": true})
		return err
	}
	s.each(t, eightSavesLinked, func(at int) error { return issue(eightSavesAbroad, fmt.Sprintf("Linked %d", at)) })
	done("the issues to link to")
	runs := max(large, small)
	s.each(t, runs+2, func(at int) error {
		if at >= runs {
			return issue(eightSavesProject, []string{"Background", "Cited"}[at-runs])
		}
		return issue(eightSavesProject, fmt.Sprintf("Work %d", at))
	})
	s.load(t)
	s.each(t, runs, func(at int) error {
		target := "/api/v1/issues/" + s.work(at)
		if _, err := s.post(t, target+"/comments", map[string]any{"body": "A comment to link to."}); err != nil {
			return err
		}
		_, err := s.post(t, target+"/asks", map[string]any{"question": "Which machine builds the release?"})
		return err
	})
	done("the issues, comments and questions")
	s.each(t, 2*large, func(at int) error {
		key := s.work(at / 2)
		return s.document(t, key, []string{"whole.md", "one.md"}[at%2], eightSavesCiting(eightSavesBlocks, key))
	})
	done("the documents to edit")
	for document := range eightSavesCited {
		if err := s.document(t, s.keys["Cited"], fmt.Sprintf("cited-%d.md", document), eightSavesText(eightSavesCitedBlocks, func(int) string { return s.keys["Cited"] })); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.document(t, s.keys["Background"], "model.md", eightSavesText(eightSavesBlocks, func(paragraph int) string { return s.linked[paragraph] })); err != nil {
		t.Fatal(err)
	}
	s.nameSessions(t, runs)
	done("the cited documents, the model and the sessions")
	awaitQuietDatabase(t, database, false)
}

// nameSessions writes the first graph row that names each session of the groups that some name, and background.sql copies it.
func (s *eightSaves) nameSessions(t *testing.T, runs int) {
	t.Helper()
	comment, err := s.post(t, "/api/v1/issues/"+s.keys["Background"]+"/comments", map[string]any{"body": "A comment of many sessions."})
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), s.database.Pool, func(tx pgx.Tx) error {
		return store.RunWrite(t.Context(), tx, func(b *store.WriteBatch) error {
			for run := range runs {
				for _, group := range []int{2, 3} {
					if err := graphstore.QueueAuthored(b, graphstore.KindComment, comment, model.Actor{Kind: "session", ID: eightSavesSession(group, run)}, time.Now(), graphstore.NoEvent); err != nil {
						return err
					}
				}
			}
			return nil
		})
	}); err != nil {
		t.Fatalf("name the sessions in the graph: %v", err)
	}
}

// TestEightSavesRelease brings a database of the older build to this tree's schema, as a release does: the key fill, where the tree
// has one, is paused. With EIGHT_SAVES_FILL set it then ends the key fill.
//
//nolint:paralleltest // it runs alone, for the processes after it.
func TestEightSavesRelease(t *testing.T) {
	database := eightSavesOpen(t)
	filler, fills := any(database).(eightSavesFiller)
	if os.Getenv("EIGHT_SAVES_FILL") != "" {
		if !fills {
			t.Fatal("this tree has no key fill to end")
		}
		seedExec(t, database, "the key fill runs", `update key_fill_control set paused = false`)
		eightSavesFill(t, database)
		return
	}
	eightSavesMigrate(t, database)
	if !fills {
		return
	}
	seedExec(t, database, "the pause of the key fill", `update key_fill_control set paused = true`)
	if done, err := filler.KeyFillsDone(t.Context()); err != nil || done {
		t.Fatalf("after the migration the key fills are done: %t, %v, want rows without keys", done, err)
	}
}

// An eightSavesKind is one kind of save. prepare writes or checks what must hold before the clock starts, and missing says what a
// request left unwritten though it answered status.
type eightSavesKind struct {
	name    string
	status  int
	prepare func(run int) error
	request func(run int) *http.Request
	missing func(run int, response *httptest.ResponseRecorder) string
}

// send sends made over a connection of its own to the server and answers how long the whole answer took.
func (s *eightSaves) send(t *testing.T, made *http.Request) (*httptest.ResponseRecorder, time.Duration, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), made.Method, s.server.URL+made.URL.RequestURI(), made.Body)
	if err != nil {
		return nil, 0, err
	}
	request.Header, request.ContentLength, request.Host = made.Header, made.ContentLength, made.Host
	began := time.Now()
	answer, err := s.server.Client().Do(request)
	if err != nil {
		return nil, 0, err
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	took := time.Since(began)
	return &httptest.ResponseRecorder{Code: answer.StatusCode, HeaderMap: answer.Header, Body: bytes.NewBuffer(body)}, took, err
}

func (s *eightSaves) kinds(t *testing.T) []eightSavesKind {
	t.Helper()
	post := func(target string, body map[string]any) *http.Request {
		return newDispatchRequest(t, http.MethodPost, "/api/v1"+target, body, "alice")
	}
	one := func(query string, args ...any) (string, error) {
		var found string
		err := s.database.Pool.QueryRow(t.Context(), query, args...).Scan(&found)
		return found, err
	}
	count := func(want int64, what, query string, args ...any) string {
		if found := countRows(t, s.database, query, args...); found != want {
			return fmt.Sprintf("left %d %s, want %d", found, what, want)
		}
		return ""
	}
	fault := func(text string) error {
		if text == "" {
			return nil
		}
		return errors.New(text)
	}
	upload := func(name string, paragraphs, links int, to string, document func(run int) (issue, name, text string)) eightSavesKind {
		return eightSavesKind{name: name, status: http.StatusCreated,
			request: func(run int) *http.Request {
				issue, file, text := document(run)
				return post("/issues/"+issue+"/artifacts", map[string]any{"name": file, "content": text})
			},
			missing: func(run int, _ *httptest.ResponseRecorder) string {
				issue, file, _ := document(run)
				unwritten := count(int64(paragraphs), "blocks with words", `select count(*) from document_block_texts b join artifacts a on a.id = b.artifact_id where a.issue_key = $1 and a.name = $2`, issue, file)
				return cmp.Or(unwritten, count(int64(links), "links to a "+to, `select count(*) from block_refs b join artifacts a on a.id = b.artifact_id where a.issue_key = $1 and a.name = $2 and b.to_kind = $3`, issue, file, to))
			},
		}
	}
	first := func(name, file string, paragraphs int) eightSavesKind {
		return upload(name, paragraphs, paragraphs, "issue", func(run int) (string, string, string) {
			return s.work(run), file, eightSavesCiting(paragraphs, s.work(run))
		})
	}
	links := func(name, file string, paragraphs, each int) eightSavesKind {
		return upload(name, paragraphs, paragraphs*each, "issue", func(run int) (string, string, string) {
			return s.work(run), file, eightSavesText(paragraphs, func(paragraph int) string {
				return strings.Join(s.linked[paragraph*each:(paragraph+1)*each], " and dispatch://")
			})
		})
	}
	recorded := `select count(*) from session_owners where session_id = $1`
	if countRows(t, s.database, `select count(*) from pg_class where oid = to_regclass('public.agent_sessions')`) == 1 {
		recorded = `select count(*) from agent_sessions where id = $1`
	}
	use := func(group int) eightSavesKind {
		return eightSavesKind{name: eightSavesSessions[group], status: http.StatusOK,
			prepare: func(run int) error {
				rows := map[int]int64{1: 0, 2: 200, 3: 1000}[group]
				return errors.Join(fault(count(rows, "graph rows that name the session", `select count(*) from graph_tuples where to_kind = 'session' and to_id = $1`, eightSavesSession(group, run))),
					fault(count(0, "records of its use before its first use", recorded, eightSavesSession(group, run))))
			},
			request: func(run int) *http.Request {
				answer := personScopedTokenAnswer(s.caller.jkt)
				answer.Session = eightSavesSession(group, run)
				s.rig.broker.Says("use-"+answer.Session, answer)
				return s.caller.presenting(t, http.MethodGet, "/api/v1/whoami", "use-"+answer.Session, nil)
			},
			missing: func(run int, _ *httptest.ResponseRecorder) string {
				return count(1, "records of the session's use", recorded, eightSavesSession(group, run))
			},
		}
	}
	return []eightSavesKind{
		use(1), use(2), use(3),
		upload("an upload of a document that links into 40 others", eightSavesLinkingBlocks, eightSavesLinkingBlocks, "block", func(run int) (string, string, string) {
			return s.linked[run], "linking.md", s.linkingText(run)
		}),
		links("a new document with 50 links to another project", "links-50.md", 50, 1),
		links("a new document with 300 links to another project", "links-300.md", 300, 1),
		// A document of more than 2,000 blocks leaves its links to a later pass, so each block has two.
		links("a new document with 2,000 links to another project", "links-2000.md", eightSavesBlocks, 2),
		s.edit(t, "a change of all 1,000 blocks", "whole.md", eightSavesBlocks),
		first("a new document of 1,000 blocks", "first-1000.md", eightSavesBlocks),
		first("a new document of 169 blocks", "first-169.md", eightSavesMiddle),
		s.edit(t, "a change of one block of 1,000", "one.md", 1),
		{name: "a comment without links", status: http.StatusCreated,
			request: func(run int) *http.Request {
				return post("/issues/"+s.work(run)+"/comments", map[string]any{"body": "The build passes on both machines."})
			},
			missing: func(run int, _ *httptest.ResponseRecorder) string {
				return count(1, "comments", `select count(*) from comments where issue_key = $1 and body = 'The build passes on both machines.'`, s.work(run))
			},
		},
		{name: "a comment", status: http.StatusCreated,
			request: func(run int) *http.Request {
				other := s.work((run + 1) % s.runs())
				comment, err := one(`select id::text from comments where issue_key = $1 and body = 'A comment to link to.'`, other)
				if err != nil {
					t.Fatalf("find the comment that run %d links to: %v", run, err)
				}
				return post("/issues/"+s.work(run)+"/comments", map[string]any{"body": fmt.Sprintf("See dispatch://%[1]s and dispatch://%[1]s/spec and dispatch://%[1]s/comment/%[2]s.", other, comment)})
			},
			missing: func(run int, _ *httptest.ResponseRecorder) string {
				return count(3, "links", `select count(*) from refs r join comments c on r.from_kind = 'comment' and r.from_id = c.id::text where c.issue_key = $1 and starts_with(c.body, 'See ')`, s.work(run))
			},
		},
		{name: "an answer to a question", status: http.StatusOK,
			request: func(run int) *http.Request {
				ask, err := one(`select id::text from asks where issue_key = $1`, s.work(run))
				if err != nil {
					t.Fatalf("find the question that run %d answers: %v", run, err)
				}
				return post("/asks/"+ask+"/answer", map[string]any{"text": "The second one, as dispatch://" + s.work((run+1)%s.runs()) + " says."})
			},
			missing: func(run int, _ *httptest.ResponseRecorder) string {
				return count(1, "answered questions", `select count(*) from asks where issue_key = $1 and state = 'answered'`, s.work(run))
			},
		},
		{name: "a new issue", status: http.StatusCreated,
			request: func(run int) *http.Request {
				return post("/issues", map[string]any{"project": eightSavesProject, "title": fmt.Sprintf("Opened %d", run), "spec": "The build fails since dispatch://" + s.work(run) + ".\n", "force": true})
			},
			missing: func(run int, _ *httptest.ResponseRecorder) string {
				return count(1, "new issues", `select count(*) from issues where title = $1`, fmt.Sprintf("Opened %d", run))
			},
		},
		{name: "a message", status: http.StatusCreated,
			request: func(run int) *http.Request {
				return post(fmt.Sprintf("/agents/00000000-0000-4000-8000-%012d/messages", run), map[string]any{"body": "Please check dispatch://" + s.work(run) + ".", "delivery": "btw"})
			},
			missing: func(run int, _ *httptest.ResponseRecorder) string {
				return count(1, "messages", `select count(*) from messages where body = $1`, "Please check dispatch://"+s.work(run)+".")
			},
		},
	}
}

func (s *eightSaves) runs() int {
	runs := 0
	for title := range s.keys {
		if strings.HasPrefix(title, "Work ") {
			runs++
		}
	}
	return runs
}

// edit gives the middle paragraphs of a document of the other build, changed of them, other words and a link to another issue. An
// edit of its first paragraph runs just before, so the measured request finds the document loaded, as while somebody works on it.
func (s *eightSaves) edit(t *testing.T, name, file string, changed int) eightSavesKind {
	t.Helper()
	change := func(paragraph int, from, to string) map[string]any {
		return map[string]any{"op": "replace", "find": fmt.Sprintf("Paragraph %d %s", paragraph, from), "with": fmt.Sprintf("Paragraph %d %s", paragraph, to)}
	}
	loading := []map[string]any{change(0, "cites", "now cites")}
	other := func(run int) string { return s.work((run + 1) % s.runs()) }
	document := func(run int) (string, error) {
		var id string
		err := s.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = $2`, s.work(run), file).Scan(&id)
		return id, err
	}
	send := func(id string, ops []map[string]any) *http.Request {
		return newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", map[string]any{"ops": ops}, "alice")
	}
	unwritten := func(response *httptest.ResponseRecorder, ops int) string {
		var edited editArtifactResponse
		if err := json.Unmarshal(response.Body.Bytes(), &edited); err != nil {
			return err.Error()
		}
		if edited.Applied != ops || !edited.Changed || edited.Version == nil {
			return fmt.Sprintf("applied %d edits, changed the document: %t, and wrote a version: %t, want %d, true and true", edited.Applied, edited.Changed, edited.Version != nil, ops)
		}
		return ""
	}
	return eightSavesKind{name: name, status: http.StatusOK,
		prepare: func(run int) error {
			id, err := document(run)
			if err != nil {
				return err
			}
			response := httptest.NewRecorder()
			s.handler.ServeHTTP(response, send(id, loading))
			if response.Code != http.StatusOK {
				return fmt.Errorf("the edit that loads the document answers %d %.500s", response.Code, response.Body.String())
			}
			if fault := unwritten(response, len(loading)); fault != "" {
				return fmt.Errorf("the edit that loads the document %s", fault)
			}
			return nil
		},
		request: func(run int) *http.Request {
			id, err := document(run)
			if err != nil {
				t.Fatalf("find the document of run %d: %v", run, err)
			}
			var ops []map[string]any
			for paragraph := (eightSavesBlocks - changed + 1) / 2; len(ops) < changed; paragraph++ {
				from := "cites"
				if paragraph == 0 {
					from = "now cites"
				}
				ops = append(ops, change(paragraph, from+" dispatch://"+s.work(run)+" and", "then cites dispatch://"+other(run)+" and"))
			}
			return send(id, ops)
		},
		missing: func(run int, response *httptest.ResponseRecorder) string {
			id, err := document(run)
			if err != nil {
				return err.Error()
			}
			if links := countRows(t, s.database, `select count(*) from block_refs where artifact_id = $1::uuid and to_kind = 'issue' and to_id = $2`, id, other(run)); links != int64(changed) {
				return fmt.Sprintf("left %d links to %s, want %d", links, other(run), changed)
			}
			return unwritten(response, changed)
		},
	}
}

func eightSavesSay(t *testing.T, line map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("@%s\n", encoded)
}

// measure sends the request of run and answers its time and the bytes that the server's log grew by. That covers what the server
// wrote for the request after its answer, and what other databases of the server wrote meanwhile, so nothing may run beside it.
func (s *eightSaves) measure(t *testing.T, kind eightSavesKind, run int) map[string]any {
	t.Helper()
	if kind.prepare != nil {
		if err := kind.prepare(run); err != nil {
			return map[string]any{"error": err.Error()}
		}
	}
	request := kind.request(run)
	awaitQuietDatabase(t, s.database, false)
	var before string
	if err := s.database.Pool.QueryRow(t.Context(), `select pg_current_wal_insert_lsn()::text`).Scan(&before); err != nil {
		return map[string]any{"error": err.Error()}
	}
	response, took, err := s.send(t, request)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	awaitQuietDatabase(t, s.database, false)
	var written int64
	if err := s.database.Pool.QueryRow(t.Context(), `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::text::pg_lsn)::bigint`, before).Scan(&written); err != nil {
		return map[string]any{"error": err.Error()}
	}
	if response.Code != kind.status {
		return map[string]any{"error": fmt.Sprintf("answers %d %.500s, want %d", response.Code, response.Body.String(), kind.status)}
	}
	if fault := kind.missing(run, response); fault != "" {
		return map[string]any{"error": fault}
	}
	return map[string]any{"ms": float64(took.Microseconds()) / 1000, "log": written}
}

// TestEightSaves sends the requests that the driver orders on its standard input, one line of JSON for each.
//
//nolint:paralleltest // it measures times
func TestEightSaves(t *testing.T) {
	database := eightSavesOpen(t)
	s := newEightSaves(t, database)
	s.server = httptest.NewServer(s.handler)
	t.Cleanup(s.server.Close)
	s.load(t)
	s.loadCited(t)
	kinds := map[string]eightSavesKind{}
	var names []string
	for _, kind := range s.kinds(t) {
		kinds[kind.name] = kind
		names = append(names, kind.name)
	}
	state := "none in this tree"
	if filler, fills := any(database).(eightSavesFiller); fills {
		done, err := filler.KeyFillsDone(t.Context())
		if err != nil {
			t.Fatalf("read the state of the key fill: %v", err)
		}
		state = map[bool]string{true: "done", false: "not done"}[done]
	}
	// The role that a request of a build of step 1 gets: none is the tables' owner, whom no policy holds.
	role := "none"
	if countRows(t, database, `select count(*) from pg_proc where oid = to_regproc('public.dispatch_role_for_build')`) == 1 {
		if err := database.Pool.QueryRow(t.Context(), `select public.dispatch_role_for_build(1)`).Scan(&role); err != nil {
			t.Fatalf("read the role of a request: %v", err)
		}
	}
	eightSavesSay(t, map[string]any{"kinds": names, "key_fill": state, "role": role,
		"not_public": countRows(t, database, `select count(*) from projects where visibility <> 'public'`)})
	orders := bufio.NewScanner(os.Stdin)
	for orders.Scan() {
		var order struct {
			Kind string `json:"kind"`
			Run  int    `json:"run"`
		}
		if err := json.Unmarshal(orders.Bytes(), &order); err != nil {
			t.Fatalf("read an order: %v", err)
		}
		kind, known := kinds[order.Kind]
		if !known {
			t.Fatalf("there is no kind %q", order.Kind)
		}
		eightSavesSay(t, s.measure(t, kind, order.Run))
	}
}

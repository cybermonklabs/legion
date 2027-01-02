package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type treeStory struct {
	t                *testing.T
	board            *scratchDispatch
	db               *pgxpool.Pool
	listed, unlisted string
	daemon           *dispatch.HTTPClient
	controllers      map[string]*http.Client
	workers          map[string]*http.Client
}

type treeWriter string

const (
	asThePerson     treeWriter = "person"
	asTheController treeWriter = "controller"
	asAWorker       treeWriter = "worker"
)

type storyIssue struct {
	Key      string     `json:"key"`
	Title    string     `json:"title"`
	Status   string     `json:"status"`
	Parent   *string    `json:"parent"`
	Labels   []string   `json:"labels"`
	ClosedAt *time.Time `json:"closed_at"`
	LastSeq  int64      `json:"last_seq"`
}

func (i storyIssue) parent() string {
	if i.Parent == nil {
		return ""
	}
	return *i.Parent
}

type storyEvent struct {
	ID      int64           `json:"id"`
	Seq     int64           `json:"seq"`
	Type    string          `json:"type"`
	Actor   scratchActor    `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

func (e storyEvent) field(name string) string {
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(e.Payload, &payload)
	var text string
	if json.Unmarshal(payload[name], &text) == nil {
		return text
	}
	return string(payload[name])
}

func (e storyEvent) changed() []string {
	var payload struct {
		Changed []string `json:"changed"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	slices.Sort(payload.Changed)
	return payload.Changed
}

func newTreeStory(t *testing.T, listed, unlisted string, options scratchDispatchOptions) *treeStory {
	t.Helper()
	s := &treeStory{t: t, board: startScratchDispatchOn(t, options), listed: listed, unlisted: unlisted,
		controllers: map[string]*http.Client{}, workers: map[string]*http.Client{}}
	db, err := pgxpool.New(t.Context(), s.board.database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	t.Cleanup(db.Close)
	s.db = db
	for _, project := range []string{listed, unlisted} {
		scratchProject(t, s.board.base, project, "acme/widgets")
	}
	s.daemon = dispatch.New(s.board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, listed, nil))
	return s
}

func (s *treeStory) list(projects ...string) {
	s.t.Helper()
	if !s.board.stop() {
		s.t.Fatalf("stop scratch Dispatch before it lists %v", projects)
	}
	s.board.env = slices.DeleteFunc(s.board.env, func(entry string) bool {
		return strings.HasPrefix(entry, "DISPATCH_PARENT_STATUS_RULE_PROJECTS=")
	})
	if len(projects) > 0 {
		s.board.env = append(s.board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+strings.Join(projects, ","))
	}
	s.board.start()
}

func (s *treeStory) signedClient(session, project string) *http.Client {
	s.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		s.t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, project, false, keyThumbprint(s.t, key))
	return &http.Client{Transport: &signedNoticeTransport{token: token, next: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}}
}

func (s *treeStory) controllerOf(project string) *http.Client {
	s.t.Helper()
	if client := s.controllers[project]; client != nil {
		return client
	}
	session := "controller-" + strings.ToLower(project) + "-" + uuid.NewString()[:8]
	daemon := s.daemon
	if project != s.listed {
		daemon = dispatch.New(s.board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(s.t, project, nil))
	}
	proof, err := daemon.PutProjectController(s.t.Context(), project, dispatch.ProjectControllerPublication{StatusSession: &session, Revision: 1})
	if err != nil || proof.StatusSession == nil || *proof.StatusSession != session {
		s.t.Fatalf("publish the controller session of %s: %+v, %v", project, proof, err)
	}
	s.controllers[project] = s.signedClient(session, project)
	return s.controllers[project]
}

func (s *treeStory) workerOf(project string) *http.Client {
	s.t.Helper()
	if client := s.workers[project]; client != nil {
		return client
	}
	s.workers[project] = s.signedClient("worker-"+strings.ToLower(project)+"-"+uuid.NewString()[:8], project)
	return s.workers[project]
}

func (s *treeStory) call(writer treeWriter, project, method, path string, body any) (int, []byte) {
	s.t.Helper()
	status, answer, err := s.send(writer, project, method, path, body)
	if err != nil {
		s.t.Fatalf("%s %s as the %s: %v", method, path, writer, err)
	}
	return status, answer
}

func (s *treeStory) send(writer treeWriter, project, method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, s.board.base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	client := scratchDispatchClient
	switch writer {
	case asThePerson:
		signedInAsThePerson(request)
	case asTheController:
		client = s.controllerOf(project)
	case asAWorker:
		client = s.workerOf(project)
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, answer, err
}

func (s *treeStory) file(project, title, parent string, labels ...string) string {
	s.t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	if len(labels) > 0 {
		body["labels"] = labels
	}
	status, answer := s.call(asThePerson, project, http.MethodPost, "/api/v1/issues", body)
	var created storyIssue
	if status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" {
		s.t.Fatalf("create %q under %q in %s as the person: status=%d body=%.600s", title, parent, project, status, answer)
	}
	return created.Key
}

func (s *treeStory) move(key, status string) {
	s.t.Helper()
	code, answer := s.call(asThePerson, "", http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": status})
	if code != http.StatusOK {
		s.t.Fatalf("move %s to %s as the person: status=%d body=%.600s", key, status, code, answer)
	}
}

func (s *treeStory) issue(key string) storyIssue {
	s.t.Helper()
	code, answer := s.call(asThePerson, "", http.MethodGet, "/api/v1/issues/"+key, nil)
	var read storyIssue
	if code != http.StatusOK || json.Unmarshal(answer, &read) != nil {
		s.t.Fatalf("read %s: status=%d body=%.600s", key, code, answer)
	}
	return read
}

func (s *treeStory) events(key string) []storyEvent {
	s.t.Helper()
	code, answer := s.call(asThePerson, "", http.MethodGet, "/api/v1/issues/"+key+"/events?limit=200", nil)
	var events []storyEvent
	if code != http.StatusOK || json.Unmarshal(answer, &events) != nil {
		s.t.Fatalf("read the events of %s: status=%d body=%.600s", key, code, answer)
	}
	return events
}

func (s *treeStory) eventsAfter(key string, seq int64) []storyEvent {
	s.t.Helper()
	return slices.DeleteFunc(s.events(key), func(event storyEvent) bool { return event.Seq <= seq })
}

type treeWant struct{ status, parent string }

func (s *treeStory) require(what string, want map[string]treeWant, order ...string) {
	s.t.Helper()
	if len(order) == 0 {
		for key := range want {
			order = append(order, key)
		}
		slices.Sort(order)
	}
	for _, key := range order {
		got, wanted := s.issue(key), want[key]
		if got.Status != wanted.status || got.parent() != wanted.parent {
			s.t.Errorf("%s is %s under %q, want %s under %q (%s)", key, got.Status, got.parent(), wanted.status, wanted.parent, what)
		}
	}
}

func (s *treeStory) requireRuleHeld(what string, keys ...string) {
	s.t.Helper()
	read := map[string]storyIssue{}
	for _, key := range keys {
		read[key] = s.issue(key)
	}
	for _, key := range keys {
		issue := read[key]
		if issue.Status == "done" {
			continue
		}
		for above := issue.parent(); above != ""; {
			parent, known := read[above]
			if !known {
				parent = s.issue(above)
			}
			if parent.Status == "done" && strings.HasPrefix(above, s.listed+"-") {
				s.t.Errorf("%s: %s is done over the open %s (%s)", what, above, key, issue.Status)
			}
			above = parent.parent()
		}
	}
}

func (s *treeStory) fingerprint() string {
	s.t.Helper()
	var print string
	if err := s.db.QueryRow(s.t.Context(), `
		select coalesce(string_agg(concat_ws('|', key, status, parent_key, closed_at, last_seq, updated_at), E'\n' order by key), '') ||
			E'\nevents ' || (select coalesce(max(id), 0) from events)
		from issues`).Scan(&print); err != nil {
		s.t.Fatalf("read the issues of scratch Dispatch: %v", err)
	}
	return print
}

type treeHold struct {
	s   *treeStory
	tx  pgx.Tx
	pid uint32
}

func (s *treeStory) holdDependencies() *treeHold {
	s.t.Helper()
	ctx := s.t.Context()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		s.t.Fatalf("begin the test's write: %v", err)
	}
	s.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	held := &treeHold{s: s, tx: tx}
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&held.pid); err != nil {
		s.t.Fatalf("read the test's backend: %v", err)
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`); err != nil {
		s.t.Fatalf("take the deployment's dependency lock: %v", err)
	}
	return held
}

func (h *treeHold) exec(what, sql string, args ...any) {
	h.s.t.Helper()
	if _, err := h.tx.Exec(h.s.t.Context(), sql, args...); err != nil {
		h.s.t.Fatalf("%s in the test's transaction: %v", what, err)
	}
}

type treeAnswer struct {
	status int
	body   []byte
	err    error
}

func (h *treeHold) race(writer treeWriter, project, method, path string, body any, first func()) (treeAnswer, bool) {
	h.s.t.Helper()
	answered := make(chan treeAnswer, 1)
	go func() {
		status, answer, err := h.s.send(writer, project, method, path, body)
		answered <- treeAnswer{status: status, body: answer, err: err}
	}()
	var early treeAnswer
	queued := testwait.Until(h.s.t, fmt.Sprintf("%s %s to queue behind the test's transaction, or to answer", method, path), func() (bool, bool) {
		select {
		case early = <-answered:
			return false, true
		default:
		}
		var waiting bool
		if err := h.s.db.QueryRow(context.Background(),
			`select exists (select 1 from pg_stat_activity where $1::integer = any(pg_blocking_pids(pid)))`, h.pid).Scan(&waiting); err != nil {
			h.s.t.Fatalf("read the backends that wait on the test's transaction: %v", err)
		}
		return true, waiting
	})
	if !queued {
		return early, false
	}
	first()
	if err := h.tx.Commit(h.s.t.Context()); err != nil {
		h.s.t.Fatalf("commit the test's transaction: %v", err)
	}
	answer := testwait.Receive(h.s.t, method+" "+path+" to answer", answered)
	if answer.err != nil {
		h.s.t.Fatalf("%s %s: %v", method, path, answer.err)
	}
	return answer, true
}

func (s *treeStory) takeNumber(project string) string {
	s.t.Helper()
	var number int
	if err := s.db.QueryRow(s.t.Context(), `update projects set next_number = next_number + 1 where key = $1 returning next_number - 1`,
		project).Scan(&number); err != nil {
		s.t.Fatalf("take the next number of %s: %v", project, err)
	}
	return fmt.Sprintf("%s-%d", project, number)
}

func (s *treeStory) children(parent string) []string {
	s.t.Helper()
	rows, err := s.db.Query(s.t.Context(), `select key from issues where parent_key = $1 order by key`, parent)
	if err != nil {
		s.t.Fatalf("read the children of %s: %v", parent, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		s.t.Fatalf("read the children of %s: %v", parent, err)
	}
	return keys
}

type treeRefusal struct {
	Code   string `json:"code"`
	Error  string `json:"error"`
	Issues []struct {
		Key      string `json:"key"`
		Status   string `json:"status"`
		Relation string `json:"relation"`
	} `json:"issues"`
}

func treeRefusalOf(body []byte) (treeRefusal, error) {
	var answer treeRefusal
	if err := json.Unmarshal(body, &answer); err != nil {
		return treeRefusal{}, err
	}
	if answer.Code == "" {
		return treeRefusal{}, errors.New("the answer names no code")
	}
	return answer, nil
}

func (r treeRefusal) names() []string {
	var keys []string
	for _, issue := range r.Issues {
		keys = append(keys, issue.Key)
	}
	slices.Sort(keys)
	return keys
}

func (s *treeStory) lastEvent() int64 {
	s.t.Helper()
	var last int64
	if err := s.db.QueryRow(s.t.Context(), `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
		s.t.Fatalf("read the last event: %v", err)
	}
	return last
}

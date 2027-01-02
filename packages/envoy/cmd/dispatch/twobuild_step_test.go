//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const rollbackFloorBuildVariable = "DISPATCH_ROLLBACK_FLOOR_BUILD"

const rollbackFloorRelease = "328134a6d8647e883f0ed6560cbe0c73fed35528"

func openRollbackFloorBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, rollbackFloorBuildVariable, rollbackFloorRelease, "rollback floor", "rollbackFloorRelease")
}

func forEachEarlierBuild(t *testing.T, check func(*testing.T, previousBuild)) {
	t.Helper()
	t.Run("previous-release", func(t *testing.T) { check(t, openPreviousBuild(t)) })
	t.Run("rollback-floor", func(t *testing.T) { check(t, openRollbackFloorBuild(t)) })
}

func unmigratedPair(t *testing.T, earlier previousBuild) *twoBuilds {
	t.Helper()
	return &twoBuilds{
		dispatchPair: newPairOn(t, openReleaseDB(t, storetest.Empty(t))),
		build:        earlier, executable: twoBuildCurrentBeside(t, earlier),
	}
}

const laneReadProjects = "/api/v1/projects"

//nolint:paralleltest // it starts this tree's process while the earlier build's runs.
func TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe(t *testing.T) {
	t6Scenario(t, openPreviousBuild(t))
}

//nolint:paralleltest // it starts this tree's process while the earlier build's runs.
func TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated(t *testing.T) {
	t6Scenario(t, openRollbackFloorBuild(t))
}

const (
	t6Kinds  = `('anchored_to','owned_by','followed_by')`
	t6Secret = "SECRET"
)

type t6World struct {
	b                 *twoBuilds
	issue, spec       string
	notes, notesRef   string
	notesKey, specKey string
	mu                sync.Mutex
	edges             map[string]bool
	asks              []string
}

func t6Edge(ask, kind, toKind, to string) string { return ask + " " + kind + " " + toKind + " " + to }

func (w *t6World) set(edge string, stands bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if stands {
		w.edges[edge] = true
	} else {
		delete(w.edges, edge)
	}
}

func t6Agent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func (w *t6World) ask(p *dispatchProcess, path, kind, target, asker string, more map[string]any) (string, error) {
	body := map[string]any{"question": "Which one?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}, "actor": seedSession(asker)}
	maps.Copy(body, more)
	encoded, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	answer, err := p.trySend(http.MethodPost, path, string(encoded), t6Agent())
	if err != nil {
		return "", err
	}
	var made struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &made); err != nil || answer.status != http.StatusCreated || made.ID == "" {
		return "", fmt.Errorf("POST %s: %s", path, answer)
	}
	w.set(t6Edge(made.ID, kind, "artifact", target), true)
	w.set(t6Edge(made.ID, "followed_by", "session", asker), true)
	w.mu.Lock()
	w.asks = append(w.asks, made.ID)
	w.mu.Unlock()
	return made.ID, nil
}

func (w *t6World) askSpec(p *dispatchProcess) (string, error) {
	return w.ask(p, "/api/v1/issues/"+w.issue+"/asks", "anchored_to", w.specKey, seedAsker,
		map[string]any{"anchor": map[string]string{"artifact": "spec", "quote": "Before"}})
}

func (w *t6World) askNotes(p *dispatchProcess) (string, error) {
	return w.ask(p, "/api/v1/artifacts/"+w.notes+"/asks", "owned_by", w.notesKey, seedAsker, nil)
}

func (w *t6World) follow(p *dispatchProcess, method, ask, session string) error {
	path := "/api/v1/asks/" + ask + "/followers/" + session
	answer, err := p.trySend(method, path, `{"actor":{"kind":"session","id":"`+session+`"}}`, t6Agent())
	if err != nil {
		return err
	}
	if answer.status != http.StatusNoContent {
		return fmt.Errorf("%s %s: %s", method, path, answer)
	}
	w.set(t6Edge(ask, "followed_by", "session", session), method == http.MethodPut)
	return nil
}

func t6Must[T any](t *testing.T) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

func t6OK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func t6Diff(got, want []string) string {
	var out []string
	for _, edge := range got {
		if !slices.Contains(want, edge) {
			out = append(out, "+"+edge)
		}
	}
	for _, edge := range want {
		if !slices.Contains(got, edge) {
			out = append(out, "-"+edge)
		}
	}
	if len(out) > 12 {
		out = append(out[:12], fmt.Sprintf("and %d more", len(out)-12))
	}
	return strings.Join(out, "\n\t")
}

func (w *t6World) requireEdges(t *testing.T, stage string, processes ...*dispatchProcess) {
	t.Helper()
	w.mu.Lock()
	want := slices.Sorted(maps.Keys(w.edges))
	w.mu.Unlock()
	got := migrateRead[[]string](t, w.b.database, `select coalesce(array_agg(from_id || ' ' || kind || ' ' || to_kind || ' ' || to_id), '{}')
		from graph_edges where from_kind = 'ask' and kind in `+t6Kinds)
	if diff := t6Diff(got, want); diff != "" {
		t.Errorf("T6 %s: the view answers other edges of asks than the writes made:\n\t%s", stage, diff)
	}
	apart := migrateRead[[]string](t, w.b.database, `select coalesce(array_agg(line), '{}') from (
		(select 'only-new ' || e::text from graph_edges e except all select 'only-new ' || e::text from t6.edges_before e)
		union all
		(select 'only-old ' || e::text from t6.edges_before e except all select 'only-old ' || e::text from graph_edges e)) d (line)`)
	if len(apart) > 0 {
		t.Errorf("T6 %s: the view before the change answers other rows: %s", stage, strings.Join(apart, "\n\t"))
	}
	rows := migrateRead[[]string](t, w.b.database, `select coalesce(array_agg(ask_id || ' followed_by session ' || session_id), '{}') from ask_followers`)
	var follows []string
	for _, edge := range got {
		if strings.Contains(edge, " followed_by ") {
			follows = append(follows, edge)
		}
	}
	if diff := t6Diff(follows, rows); diff != "" {
		t.Errorf("T6 %s: followed_by answers other follows than ask_followers holds:\n\t%s", stage, diff)
	}
	var answers []string
	for _, p := range processes {
		answers = append(answers, w.answers(t, stage, p))
	}
	for i, answer := range answers[1:] {
		if answer != answers[0] {
			t.Errorf("T6 %s: %s and %s answer apart:\n%s\n%s", stage, w.b.buildName(processes[0]), w.b.buildName(processes[i+1]), answers[0], answer)
		}
	}
	t.Logf("T6 %s: %d edges of asks as written, same rows as the view before, on %d servers", stage, len(got), len(processes))
}

func (w *t6World) answers(t *testing.T, stage string, p *dispatchProcess) string {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	build := w.b.buildName(p)
	var out strings.Builder
	for _, target := range []struct{ ref, kind, key string }{{"dispatch://" + w.issue + "/spec", "anchored_to", w.specKey}, {w.notesRef, "owned_by", w.notesKey}} {
		answer := readBothReferencesRoutes(t, build, p, dispatchTestLogin, url.Values{"to": {target.ref}})
		var got, want []string
		for _, edge := range answer.Edges {
			if edge.Node.Kind == "ask" && edge.Kind == target.kind {
				got = append(got, edge.Node.ID)
			}
		}
		for edge := range w.edges {
			if id, ok := strings.CutSuffix(edge, " "+target.kind+" artifact "+target.key); ok {
				want = append(want, id)
			}
		}
		if diff := t6Diff(got, want); diff != "" {
			t.Errorf("T6 %s: %s, GET references to %s (status %d):\n\t%s", stage, build, target.ref, answer.Status, diff)
		}
		slices.Sort(got)
		fmt.Fprintf(&out, "to %s: %v\n", target.ref, got)
	}
	for _, ask := range w.asks {
		for _, base := range []string{"dispatch://" + w.issue, w.notesRef} {
			answer := readBothReferencesRoutes(t, build, p, dispatchTestLogin, url.Values{"from": {base + "/ask/" + ask}})
			var got []string
			for _, edge := range answer.Edges {
				got = append(got, edge.Kind+" "+edge.Node.Kind+" "+edge.Node.ID)
			}
			slices.Sort(got)
			fmt.Fprintf(&out, "from %s/ask/%s: %d %v\n", base, ask, answer.Status, got)
		}
	}
	for _, path := range []string{"/api/v2/issues/" + w.issue + "?include=referenced_by_count,open_asks", "/api/v1/issues/" + w.issue} {
		var read any
		getJSON(t, p, path, &read)
		fmt.Fprintf(&out, "%s: counts %v\n", path, t6Counts(read, ""))
	}
	return out.String()
}

func t6Counts(value any, at string) []string {
	var out []string
	switch read := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(read)) {
			if name == "referenced_by_count" {
				out = append(out, fmt.Sprintf("%s=%v", at, read[name]))
			}
			out = append(out, t6Counts(read[name], at+"/"+name)...)
		}
	case []any:
		for i, each := range read {
			out = append(out, t6Counts(each, fmt.Sprintf("%s/%d", at, i))...)
		}
	}
	return out
}

type t6Signal struct{ channel, payload string }

func t6Listen(t *testing.T, db *store.Store) func(after string) []t6Signal {
	t.Helper()
	conn, err := pgx.ConnectConfig(testwait.Context(t), db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, channel := range []string{"dispatch_workflow_runs", "dispatch_legion_state"} {
		if _, err := conn.Exec(testwait.Context(t), "listen "+channel); err != nil {
			t.Fatal(err)
		}
	}
	return func(after string) []t6Signal {
		t.Helper()
		if _, err := db.Pool.Exec(testwait.Context(t), `select pg_notify('dispatch_workflow_runs', 't6-marker')`); err != nil {
			t.Fatal(err)
		}
		var heard []t6Signal
		for {
			signal, err := conn.WaitForNotification(testwait.Context(t))
			if err != nil {
				t.Fatalf("T6 %s: wait for the signals: %v", after, err)
			}
			if signal.Payload == "t6-marker" {
				t.Logf("T6 %s: signals %v", after, heard)
				return heard
			}
			heard = append(heard, t6Signal{signal.Channel, signal.Payload})
			if _, err := strconv.ParseInt(signal.Payload, 10, 64); err != nil && signal.Payload != "" {
				t.Errorf("T6 %s: a payload that is neither a number nor empty: %q on %s", after, signal.Payload, signal.Channel)
			}
		}
	}
}

type t6Live struct {
	mu     sync.Mutex
	frames []string
}

func t6OpenLive(t *testing.T, p *dispatchProcess, issue string) *t6Live {
	t.Helper()
	conn := p.dialLive(t)
	live := &t6Live{}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			_, message, err := conn.ReadMessage()
			if err != nil {
				return
			}
			live.mu.Lock()
			if !strings.Contains(string(message), `"type":"heartbeat"`) {
				live.frames = append(live.frames, string(message))
			}
			live.mu.Unlock()
		}
	}()
	t.Cleanup(func() { _ = conn.Close(); <-ended })
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "i", "view": map[string]string{"kind": "legion_issue", "issue": issue}}); err != nil {
		t.Fatal(err)
	}
	live.next(t, 0, "the legion_issue view's first answer", "configured")
	return live
}

func (l *t6Live) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.frames)
}

func (l *t6Live) next(t *testing.T, from int, what, holding string) {
	t.Helper()
	began := time.Now()
	frame := testwait.Until(t, what, func() (string, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, frame := range l.frames[from:] {
			if strings.Contains(frame, holding) {
				return frame, true
			}
		}
		return strings.Join(l.frames, "\n"), false
	})
	t.Logf("T6 %s after %v: %.300s", what, time.Since(began).Round(time.Millisecond), frame)
}

type t6Longest struct {
	mu   sync.Mutex
	n    int
	took time.Duration
	what string
	errs []string
}

func (l *t6Longest) run(what string, do func() error) {
	began := time.Now()
	err := do()
	took := time.Since(began)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.n++
	if took > l.took {
		l.took, l.what = took, what
	}
	if err != nil {
		l.errs = append(l.errs, what+": "+err.Error())
	}
}

func (w *t6World) migrateUnderLoad(t *testing.T, old *dispatchProcess) {
	t.Helper()
	db := w.b.database
	reader, err := db.Pool.Begin(testwait.Context(t))
	t6OK(t, err)
	defer func() { _ = reader.Rollback(context.Background()) }()
	if _, err := reader.Exec(testwait.Context(t), `select count(*) from graph_edges`); err != nil {
		t.Fatal(err)
	}
	var writes, reads t6Longest
	done := make(chan struct{})
	var loops sync.WaitGroup
	loop := func(do func(int)) {
		loops.Add(1)
		go func() {
			defer loops.Done()
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				default:
					do(i)
				}
			}
		}()
	}
	loop(func(i int) {
		var ask string
		writes.run("ask", func() (err error) {
			if i%2 == 0 {
				ask, err = w.askSpec(old)
			} else {
				ask, err = w.askNotes(old)
			}
			return err
		})
		writes.run("follow", func() error { return w.follow(old, http.MethodPut, ask, seedFollower) })
		if i%3 == 0 {
			writes.run("unfollow", func() error { return w.follow(old, http.MethodDelete, ask, seedFollower) })
		}
		time.Sleep(150 * time.Millisecond)
	})
	read := func(path string) func(int) {
		return func(int) {
			reads.run("GET "+path, func() error { _, err := old.tryCall(http.MethodGet, path, "", http.StatusOK); return err })
			time.Sleep(20 * time.Millisecond)
		}
	}
	loop(read("/api/v2/references?to=" + url.QueryEscape("dispatch://"+w.issue+"/spec")))
	loop(read("/api/v2/references?to=" + url.QueryEscape(w.notesRef)))
	loop(read("/api/v1/issues/" + w.issue))

	page := lanePage(t)
	step := startLaneMigrate(t, w.b.executable, w.b.databaseURL(t), page, nil)
	tries := 0
	waiting := false
	began := time.Now()
	for tries < 3 {
		now := migrateRead[bool](t, db, `select exists (select from pg_locks where relation = 'graph_edges'::regclass and mode = 'AccessExclusiveLock' and not granted)`)
		if now && !waiting {
			tries++
		}
		waiting = now
		select {
		case <-step.Process.Exited:
			t.Fatalf("T6 migrate ended while a read held the view:\n%s", step.Process.Output.String())
		default:
		}
		if time.Since(began) > 60*time.Second {
			t.Fatalf("T6 migrate waited for the view %d times in a minute:\n%s", tries, step.Process.Output.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	t6OK(t, reader.Rollback(testwait.Context(t)))
	requireLaneMigrate(t, db, page, step)
	time.Sleep(500 * time.Millisecond)
	close(done)
	loops.Wait()
	for what, l := range map[string]*t6Longest{"writes": &writes, "reads": &reads} {
		t.Logf("T6 migrate under load: %d %s by the %s, the longest %v (%s), refused %d; migrate waited for the view %d times before the reader left",
			l.n, what, w.b.previousName(), l.took.Round(time.Millisecond), l.what, len(l.errs), tries)
		if len(l.errs) > 0 || l.took >= 3*time.Second || l.n < 5 {
			t.Errorf("T6 migrate under load: %s refused or slow: longest %v, errors %q", what, l.took, l.errs)
		}
	}
	if tables := migrateRead[int](t, db, `select count(*) from pg_class where relname in ('merge_bot_tree_checks', 'github_read_claims')`); tables != 0 {
		t.Errorf("T6 after migrate, %d of the two tables stand", tables)
	}
}

func (w *t6World) crossWrites(t *testing.T, stage string, old, current *dispatchProcess) {
	t.Helper()
	for _, pair := range [][2]*dispatchProcess{{old, current}, {current, old}} {
		one, other := pair[0], pair[1]
		onSpec := t6Must[string](t)(w.askSpec(one))
		onNotes := t6Must[string](t)(w.askNotes(one))
		t6OK(t, w.follow(one, http.MethodPut, onSpec, seedFollower))
		t6OK(t, w.follow(one, http.MethodPut, onNotes, seedFollower))
		w.requireEdges(t, stage+": "+w.b.buildName(one)+" asked and followed", old, current)
		t6OK(t, w.follow(other, http.MethodDelete, onSpec, seedFollower))
		t6OK(t, w.follow(other, http.MethodDelete, onNotes, seedAsker))
		t6OK(t, w.follow(other, http.MethodPut, onSpec, seedCommenter))
		w.requireEdges(t, stage+": "+w.b.buildName(other)+" unfollowed that and followed", old, current)
		t6OK(t, w.follow(one, http.MethodPut, onSpec, seedFollower))
		t6OK(t, w.follow(one, http.MethodDelete, onSpec, seedCommenter))
		w.requireEdges(t, stage+": "+w.b.buildName(one)+" followed again", old, current)
	}
}

func (w *t6World) race(t *testing.T, old, current *dispatchProcess) {
	t.Helper()
	ask := t6Must[string](t)(w.askSpec(old))
	for round := range 15 {
		var both sync.WaitGroup
		errs := make([]error, 2)
		for i, p := range []*dispatchProcess{old, current} {
			method := http.MethodPut
			if (round+i)%2 == 1 {
				method = http.MethodDelete
			}
			both.Add(1)
			go func() {
				defer both.Done()
				errs[i] = w.follow(p, method, ask, seedFollower)
			}()
		}
		both.Wait()
		for _, err := range errs {
			if err != nil {
				t.Errorf("T6 race round %d: %v", round, err)
			}
		}
		stands := migrateRead[bool](t, w.b.database, `select exists (select from ask_followers where ask_id::text = $1 and session_id = $2)`, ask, seedFollower)
		w.set(t6Edge(ask, "followed_by", "session", seedFollower), stands)
		shown := migrateRead[bool](t, w.b.database, `select exists (select from graph_edges where from_kind = 'ask' and from_id = $1 and kind = 'followed_by' and to_id = $2)`, ask, seedFollower)
		if shown != stands {
			t.Errorf("T6 race round %d: ask_followers holds the follow %t, graph_edges answers it %t", round, stands, shown)
		}
	}
	w.requireEdges(t, "after both builds raced on one follow", old, current)
}

func (w *t6World) removeDocuments(t *testing.T, old, current *dispatchProcess) {
	t.Helper()
	for i, pair := range [][2]*dispatchProcess{{old, current}, {current, old}} {
		document := seedProjectDocument(t, pair[1], seedProject, fmt.Sprintf("gone-%d.md", i), "# Gone\n\nIt goes.\n")
		key := migrateRead[string](t, w.b.database, `select ref_key from artifacts where id = $1::uuid`, document)
		ask, err := w.ask(pair[1], "/api/v1/artifacts/"+document+"/asks", "owned_by", key, seedAsker, nil)
		t6OK(t, err)
		answer := pair[0].send(t, http.MethodDelete, "/api/v1/artifacts/"+document, "", asUser(dispatchTestLogin))
		t.Logf("T6 %s deletes a document that holds an ask: %.300s", w.b.buildName(pair[0]), answer)
		if answer.status == http.StatusNoContent {
			w.mu.Lock()
			for edge := range w.edges {
				if strings.HasPrefix(edge, ask+" ") {
					delete(w.edges, edge)
				}
			}
			w.asks = slices.DeleteFunc(w.asks, func(id string) bool { return id == ask })
			w.mu.Unlock()
		}
		w.requireEdges(t, w.b.buildName(pair[0])+" was asked to delete a document with an ask", old, current)
	}
}

func (w *t6World) privateProject(t *testing.T, processes ...*dispatchProcess) {
	t.Helper()
	p := processes[0]
	p.createProject(t, t6Secret, "A private project")
	key, _ := p.createIssueIn(t, t6Secret, "A private issue", "# Private\n\nBefore the move.\n")
	specKey := migrateRead[string](t, w.b.database, `select ref_key from artifacts where issue_key = $1`, key)
	ask, err := w.ask(p, "/api/v1/issues/"+key+"/asks", "anchored_to", specKey, seedFollower, map[string]any{"anchor": map[string]string{"artifact": "spec", "quote": "Before"}})
	t6OK(t, err)
	w.mu.Lock()
	w.asks = slices.DeleteFunc(w.asks, func(id string) bool { return id == ask })
	w.mu.Unlock()
	migrateSQL(t, w.b.database, `update projects set owner = $2, visibility = 'private' where key = $1`, t6Secret, dispatchTestLogin)
	for _, p := range processes {
		for _, query := range []url.Values{{"to": {"dispatch://" + key + "/spec"}}, {"from": {"dispatch://" + key + "/ask/" + ask}}} {
			owner := readBothReferencesRoutes(t, w.b.buildName(p), p, dispatchTestLogin, query)
			outsider := readBothReferencesRoutes(t, w.b.buildName(p), p, "mallory", query)
			if owner.Status != http.StatusOK || len(owner.Edges) == 0 || len(outsider.Edges) != 0 || outsider.Status == http.StatusOK {
				t.Errorf("T6 private project on %s, %v: the owner reads %d with %d edges, an outsider %d with %d", w.b.buildName(p), query, owner.Status, len(owner.Edges), outsider.Status, len(outsider.Edges))
			} else {
				t.Logf("T6 private project on %s, %v: the owner reads %d edges, an outsider gets %d", w.b.buildName(p), query, len(owner.Edges), outsider.Status)
			}
		}
	}
}

func (w *t6World) legionState(t *testing.T) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /legion/v1/state", func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(rw, `{"daemon":{"project":%q,"schemaVersion":%d,"stateSeq":1,"stateId":%q,"stateRun":%q},
			"settings":{"dispatch_url":"http://dispatch.internal.example"},
			"issues":{%q:{"key":%q,"phase":"planning","tree":%q,"status":"doing","slot":{"index":0}}}}`,
			seedProject, 20261126163320, "3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47", "5f0c7a3e-2b9d-4e61-8c47-1d3a9b6e2f80", w.issue, w.issue, w.issue)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	migrateSQL(t, w.b.database, `insert into legion_settings (project, state_url, created_by) values ($1, $2, '{"kind":"user","id":"alice"}')`, seedProject, server.URL)
	migrateSQL(t, w.b.database, `select pg_notify('dispatch_legion_settings', '')`)
	testwait.Eventually(t, "a server to read the daemon's state", func() bool {
		return migrateRead[bool](t, w.b.database, `select exists (select from legion_reads where project = $1 and ok)`, seedProject)
	})
}

func (w *t6World) requireCleanLog(t *testing.T, stage string, p *dispatchProcess) {
	t.Helper()
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if strings.Contains(line, "does not exist") || strings.Contains(line, "merge_bot_tree_checks") || strings.Contains(line, "github_read_claims") ||
			strings.Contains(line, "SQLSTATE") || strings.Contains(line, "panic") {
			t.Errorf("T6 %s: %s logs %.400s", stage, w.b.buildName(p), line)
		}
	}
}

func t6Scenario(t *testing.T, earlier previousBuild) {
	b := unmigratedPair(t, earlier)
	old := b.startPrevious(t, nil)
	started := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Minute)
	issue := seedLaneStepIssue(t, old, started)
	w := &t6World{b: b, issue: issue, edges: map[string]bool{}}
	w.notes = seedProjectDocument(t, old, seedProject, "notes.md", "# Notes\n\nA passage of the notes.\n")
	w.notesKey = migrateRead[string](t, b.database, `select ref_key from artifacts where id = $1::uuid`, w.notes)
	w.notesRef = "dispatch://" + seedProject + "/artifact/" + migrateRead[string](t, b.database, `select slug from artifacts where id = $1::uuid`, w.notes)
	w.specKey = migrateRead[string](t, b.database, `select ref_key from artifacts where issue_key = $1`, issue)
	migrateSQL(t, b.database, `create schema t6`)
	before := migrateRead[string](t, b.database, `select pg_get_viewdef('graph_edges'::regclass)`)
	migrateSQL(t, b.database, `create view t6.edges_before with (security_invoker = on) as `+strings.TrimSuffix(strings.TrimSpace(before), ";"))
	heard := t6Listen(t, b.database)

	first := t6Must[string](t)(w.askSpec(old))
	t6Must[string](t)(w.askNotes(old))
	t6OK(t, w.follow(old, http.MethodPut, first, seedFollower))
	t6OK(t, w.follow(old, http.MethodPut, first, seedCommenter))
	t6OK(t, w.follow(old, http.MethodDelete, first, seedCommenter))
	w.requireEdges(t, "before migrate", old)

	w.migrateUnderLoad(t, old)
	w.requireEdges(t, "after migrate, the earlier build alone", old)

	current := b.startCurrent(t, nil)
	w.requireEdges(t, "the head started beside it", old, current)
	w.crossWrites(t, "both serve", old, current)
	w.race(t, old, current)
	w.removeDocuments(t, old, current)
	w.privateProject(t, current, old)
	w.requireEdges(t, "a project is private", old, current)

	heard("before the live pages")
	pages := map[*dispatchProcess]*t6Live{old: t6OpenLive(t, old, issue), current: t6OpenLive(t, current, issue)}
	for i, writer := range []*dispatchProcess{old, current} {
		from := map[*dispatchProcess]int{old: pages[old].count(), current: pages[current].count()}
		writeLaneRun(t, writer, issue, laneRun{ID: fmt.Sprintf("f8aafcf0-621a-4061-9c72-6b5027d4138%d", i), Result: "passed"}, started.Add(time.Duration(i+1)*time.Minute))
		for reader, page := range pages {
			page.next(t, from[reader], "a run written by "+b.buildName(writer)+" reaches the open page of "+b.buildName(reader), "runs_revision")
		}
		if signals := heard("a run written by " + b.buildName(writer)); !slices.ContainsFunc(signals, func(s t6Signal) bool { return s.channel == "dispatch_workflow_runs" }) {
			t.Errorf("T6 no signal of a run written by %s", b.buildName(writer))
		}
	}
	from := map[*dispatchProcess]int{old: pages[old].count(), current: pages[current].count()}
	w.legionState(t)
	for reader, page := range pages {
		page.next(t, from[reader], "the daemon's state reaches the open page of "+b.buildName(reader), `"planning"`)
	}
	if signals := heard("a read of the daemon's state"); !slices.ContainsFunc(signals, func(s t6Signal) bool { return s.channel == "dispatch_legion_state" && s.payload != "" }) {
		t.Errorf("T6 no signal of the daemon's state")
	}
	w.requireCleanLog(t, "both served", old)
	w.requireCleanLog(t, "both served", current)

	stop(t, old, current)
	old = b.startPrevious(t, nil)
	w.requireEdges(t, "the earlier build started alone again", old)
	requireLaneStepReadsAtLeast(t, old, issue, 3)
	again := t6Must[string](t)(w.askSpec(old))
	t6Must[string](t)(w.askNotes(old))
	t6OK(t, w.follow(old, http.MethodPut, again, seedFollower))
	t6OK(t, w.follow(old, http.MethodDelete, first, seedFollower))
	w.requireEdges(t, "the earlier build wrote alone", old)
	w.requireCleanLog(t, "alone", old)
	current = b.startCurrent(t, nil)
	w.requireEdges(t, "the head came back", old, current)
}

func requireLaneStepReadsAtLeast(t *testing.T, p *dispatchProcess, issue string, want int) {
	t.Helper()
	var detail struct {
		Total int `json:"total"`
	}
	getJSON(t, p, "/api/v2/issues/"+issue+"/steps", &detail)
	if detail.Total != want {
		t.Errorf("T6 %s lists %d runs of %s, want %d", p.address(), detail.Total, issue, want)
	}
}

type laneRun struct {
	ID     string `json:"id"`
	Result string `json:"result"`
}

var (
	laneRunBeforeMigration = laneRun{ID: "0222c585-0989-4895-998b-416a52f57e84", Result: "passed"}
	laneRunAfterMigration  = laneRun{ID: "f8aafcf0-621a-4061-9c72-6b5027d41389", Result: "failed"}
)

func seedLaneStepIssue(t *testing.T, p *dispatchProcess, started time.Time) string {
	t.Helper()
	p.createProject(t, seedProject, "Workflow steps across migration")
	issue, _ := p.createIssueIn(t, seedProject, "The issue whose steps survive migration", "# Steps\n\nBefore, during and after the migrations.\n")
	writeLaneRun(t, p, issue, laneRunBeforeMigration, started)
	return issue
}

func writeLaneRun(t *testing.T, p *dispatchProcess, issue string, run laneRun, started time.Time) {
	t.Helper()
	seedAgentCall(t, p, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+run.ID, map[string]any{
		"actor": seedSession("legion-daemon:" + seedProject),
		"task":  "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation", "generation": 1,
		"started_at": started, "ended_at": started.Add(time.Second), "result": run.Result,
	}, http.StatusOK)
}

func requireLaneStepReads(t *testing.T, p *dispatchProcess, issue string, want ...laneRun) {
	t.Helper()
	check := func(path, countMember string, count *int, got []laneRun) {
		t.Helper()
		if count == nil {
			t.Fatalf("GET %s for %s omitted %s", path, issue, countMember)
		}
		if *count != len(want) || !slices.Equal(got, want) {
			t.Fatalf("GET %s for %s gave %s=%d and runs %+v, want %d and %+v", path, issue, countMember, *count, got, len(want), want)
		}
	}

	detailPath := "/api/v2/issues/" + issue + "/steps"
	var detail struct {
		Total *int      `json:"total"`
		Items []laneRun `json:"items"`
	}
	getJSON(t, p, detailPath, &detail)
	check(detailPath, "total", detail.Total, detail.Items)

	for _, path := range []string{
		"/api/v2/issues?project=" + seedProject + "&include=steps",
		"/api/v2/projects/" + seedProject + "/issues?include=steps",
	} {
		var list struct {
			Items []struct {
				Key       string    `json:"key"`
				Steps     []laneRun `json:"steps"`
				StepCount *int      `json:"step_count"`
			} `json:"items"`
		}
		getJSON(t, p, path, &list)
		if len(list.Items) != 1 || list.Items[0].Key != issue {
			t.Fatalf("GET %s listed %+v, want only %s", path, list.Items, issue)
		}
		row := list.Items[0]
		check(path, "step_count", row.StepCount, row.Steps)
	}
}

func askOnTheSpec(t *testing.T, p *dispatchProcess, issue, quote string) string {
	t.Helper()
	return seededID(t, "the ask on the spec", seedAgentCall(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": quote + "?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"anchor":   map[string]string{"artifact": "spec", "quote": quote},
		"actor":    seedSession(seedAsker),
	}, http.StatusCreated))
}

func requireAsksOnTheSpec(t *testing.T, build string, p *dispatchProcess, issue string, want []string) {
	t.Helper()
	answer := readBothReferencesRoutes(t, build, p, dispatchTestLogin, url.Values{"to": {"dispatch://" + issue + "/spec"}})
	var got []string
	for _, edge := range answer.Edges {
		if edge.Kind == "anchored_to" && edge.Node.Kind == "ask" {
			got = append(got, edge.Node.ID)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the %s answers the asks %v on the spec (status %d), want %v", build, got, answer.Status, want)
	}
}

func laneRegistry(t *testing.T, db *store.Store) []string {
	t.Helper()
	return migrateRead[[]string](t, db, `select coalesce(array_agg(instance::text order by instance), '{}') from server_processes`)
}

func readLaneProjects(p *dispatchProcess, want string) (int, error) {
	answer, err := p.trySend(http.MethodGet, laneReadProjects, "", asUser(dispatchTestLogin))
	if err != nil {
		return 0, err
	}
	if answer.status != http.StatusOK || !strings.Contains(string(answer.body), want) {
		return answer.status, fmt.Errorf("GET %s = %s, want HTTP 200 containing %q", laneReadProjects, answer, want)
	}
	return answer.status, nil
}

func TestAPlantedMigrationThePreviousBuildCannotReadFailsThePair(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openPreviousBuild(t))
	old := b.startPrevious(t, nil)
	if _, err := readLaneProjects(old, "[]"); err != nil {
		t.Fatal(err)
	}
	binary := candidateWithLaneMigration(t, "unreadable", `alter table projects rename column name to lane_project_name;`)
	b.migrateLane(t, binary)
	if code, err := readLaneProjects(old, "[]"); code != http.StatusInternalServerError || err == nil {
		t.Fatalf("pair verdict after renaming projects.name = %d, %v; want the earlier build's HTTP 500", code, err)
	}
}

func TestTheLaneRecordsThePreviousBuildThenTheCandidatesStep(t *testing.T) {
	t.Parallel()
	_, commit := twoBuildCurrentSource(t)
	binary := cmdtest.BuildStamped(t, "envoy-dispatch", commit, serverTag)
	standIn := twoBuildExecutable{path: binary}
	boot, step := laneStep{standIn, "boot"}, laneStep{standIn, "migrate"}
	for _, row := range []struct {
		name  string
		steps []laneStep
	}{
		{"boot then migrate", []laneStep{boot, step}},
		{"migrate omitted", []laneStep{boot}},
		{"migrate first", []laneStep{step, boot}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dsn := storetest.Empty(t)
			migrateInOrder(t, dsn, row.steps...)
			db := openReleaseDB(t, dsn)
			if row.name == "boot then migrate" {
				requireEarlierBuildFirst(t, db, commit)
			} else if err := earlierBuildFirst(t.Context(), db, commit); err == nil || !strings.Contains(err.Error(), "want successful boot") {
				t.Fatalf("order verdict = %v, want a refusal of %s", err, row.name)
			}
		})
	}
}

const plantedMigrationBuildsVariable = "DISPATCH_PLANTED_MIGRATION_BUILDS"

func candidateWithLaneMigration(t *testing.T, name, sql string) twoBuildExecutable {
	t.Helper()
	file := "20991231235959_twobuild_" + name + ".up.sql"
	dir, commit := twoBuildCurrentSource(t)
	candidate := twoBuildExecutable{input: twoBuildInput{Directory: dir, CheckoutCommit: commit,
		Control: "migration-overlay " + file}}
	if builds, declared := os.LookupEnv(plantedMigrationBuildsVariable); declared {
		variant := filepath.Join(builds, file)
		got, err := os.ReadFile(filepath.Join(variant, file))
		if err != nil {
			t.Fatalf("%s holds no build planting %s: %v", plantedMigrationBuildsVariable, file, err)
		}
		if string(got) != sql+"\n" {
			t.Fatalf("the declared build's %s is not the migration this row plants:\n%s\nwant:\n%s", file, got, sql)
		}
		candidate.path = filepath.Join(variant, "envoy-dispatch")
		return candidate
	}
	checkout, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(checkout, "..", "..", "internal", "dispatch", "store", "migrations", file)
	tmp := t.TempDir()
	migration, overlay := filepath.Join(tmp, file), filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(migration, []byte(sql+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]map[string]string{"Replace": {source: migration}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	candidate.path = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Flags: []string{"-tags", serverTag, "-overlay", overlay}})
	return candidate
}

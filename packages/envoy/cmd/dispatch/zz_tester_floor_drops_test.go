//go:build twobuild && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ztBound = 3 * time.Second

var ztMissing = regexp.MustCompile(`(?i)sqlstate[" :=()]+(42P01|42703|42883|42P07)|does not exist|undefined (table|column|function)`)

// ztOfMain is what main's own removals leave to a release before them: a column of the older search upkeep, and the table ci_merged_head_runs.
var ztOfMain = regexp.MustCompile(`"dispatch: an index build failed","index":"public\.(embeddings_(window_unembedded_since|window_embedded_since|dead_model)".*column \\"dead\\" does not exist|ci_merged_head_runs_pull_request","table":"public\.ci_merged_head_runs","sqlstate":"42P01")`)

func ztNamesMissing(line string) bool {
	return ztMissing.MatchString(line) && !ztOfMain.MatchString(line)
}

func ztCleanLog(t *testing.T, name string, p *dispatchProcess) {
	t.Helper()
	if ofMain := len(ztOfMain.FindAllString(p.Output.String(), -1)); ofMain != 0 {
		t.Logf("the log of the %s holds %d lines of what main dropped: the column embeddings.dead or the table ci_merged_head_runs", name, ofMain)
	}
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if ztNamesMissing(line) {
			t.Errorf("the log of the %s holds: %.600s", name, line)
		}
	}
}

var ztSQLState = regexp.MustCompile(`(?i)sqlstate["\\ :=()]+[0-9A-Z]{5}|^panic:|"severity":"(CRITICAL|ALERT|EMERGENCY)"`)

// ztDatabaseErrors reports each line of a log that names an error of the database, or a panic, beside what main itself removed.
func ztDatabaseErrors(t *testing.T, name string, p *dispatchProcess) {
	t.Helper()
	ztCleanLog(t, name, p)
	errorLines := 0
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if strings.Contains(line, `"severity":"ERROR"`) {
			if errorLines++; errorLines <= 6 {
				t.Logf("ERROR LINE of the %s: %.420s", name, line)
			}
		}
		if ztSQLState.MatchString(line) && !ztOfMain.MatchString(line) && !ztNamesMissing(line) {
			t.Errorf("the log of the %s holds a database error: %.600s", name, line)
		}
	}
	t.Logf("the log of the %s holds %d lines of severity ERROR", name, errorLines)
}

func ztEachEarlierBuild(t *testing.T, check func(*testing.T, previousBuild)) {
	t.Helper()
	t.Run("previous-release", func(t *testing.T) { check(t, openPreviousBuild(t)) })
	t.Run("rollback-floor", func(t *testing.T) { check(t, openRollbackFloorBuild(t)) })
}

// ztPair is an earlier build on a database that none of the change's migrations has reached. The rollback floor gets one
// that the newer release migrated, as production's is: this tree's build refuses one that only the floor migrated, once
// its baseline covers versions that the floor lacks.
func ztPair(t *testing.T, earlier previousBuild) *twoBuilds {
	t.Helper()
	b := unmigratedPair(t, earlier)
	if strings.Contains(t.Name(), "/rollback-floor") {
		newer := openPreviousBuild(t)
		finishLaneMigrate(t, startLaneMigrate(t, newer.executable(), b.databaseURL(t), newer.path("web"), nil), 0)
	}
	return b
}

func ztBesideADrop(t *testing.T, what, project string, builds map[string]*dispatchProcess) {
	t.Helper()
	load := &ztLoad{longest: map[string]time.Duration{}, count: map[string]int{}, stop: make(chan struct{})}
	for name, p := range builds {
		load.each("create issue on "+name, func(i int) error {
			_, _, err := p.tryCreateIssueIn(project, fmt.Sprintf("%s %s %d", what, name, i), "A spec.\n")
			return err
		})
	}
	time.Sleep(4 * time.Second)
	load.finish(t, what)
}

func ztIndexLines(t *testing.T, name string, p *dispatchProcess) {
	t.Helper()
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if strings.Contains(line, "events_repo_project") || strings.Contains(line, "retire") && strings.Contains(line, "index") {
			t.Logf("%s: %.400s", name, line)
		}
	}
}

func ztOne[T any](t *testing.T, b *twoBuilds, sql string, args ...any) T {
	t.Helper()
	var value T
	if err := b.database.Pool.QueryRow(testwait.Context(t), sql, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return value
}

// ztTables are the tables that the change deletes.
var ztTables = []string{
	"repo_projects", "project_role_holder_marks", "ci_loss_interior_scan",
	"merge_bot_runner_events", "merge_bot_runner_events_parked", "merge_bot_runner_event_positions", "merge_bot_runner_event_failures",
}

func ztGone(t *testing.T, b *twoBuilds, table string) bool {
	t.Helper()
	return ztOne[bool](t, b, `select to_regclass('public.' || $1::text) is null`, table)
}

func ztStanding(t *testing.T, b *twoBuilds) int {
	t.Helper()
	return ztOne[int](t, b, `select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = any($1)`, ztTables)
}

var ztChange = []int{20270101142001, 20270101142003, 20270101142004, 20270101142006}

// ztOthers applies each pending migration of other changes, so that the step under attack runs the change's alone, below
// newer ones that stand already. One of the others waits up to ten minutes for each older transaction.
func ztOthers(t *testing.T, b *twoBuilds) {
	t.Helper()
	applied, err := storetest.WithBuildDeadline(b.database).MigrateLoaded(t.Context(), store.EmbeddedMigrations, func(version int) bool { return !slices.Contains(ztChange, version) })
	if err != nil {
		t.Fatalf("apply the other changes' migrations: %v", err)
	}
	if stand, recorded := ztStanding(t, b), ztOne[int](t, b, `select count(*) from schema_migrations where version = any($1)`, ztChange); stand != len(ztTables) || recorded != 0 {
		t.Fatalf("%d tables stand and %d of the change's migrations are recorded, want %d and 0", stand, recorded, len(ztTables))
	}
	t.Logf("%d migrations of other changes applied beside the serving earlier build; newest version %d", len(applied), ztOne[int64](t, b, `select max(version) from schema_migrations`))
}

// ztSeed fills each table that goes, as a production database has them filled.
func ztSeed(t *testing.T, b *twoBuilds, project, document string) {
	t.Helper()
	for _, statement := range []string{
		`insert into repo_projects (repo, project, created_by, is_default) select 'acme/old-' || n, $1, '{"kind":"user","id":"alice"}', n = 1 from generate_series(1, 43) n where $2::text <> ''`,
		`insert into project_role_holder_marks (project_key) select $1 where $2::text <> ''`,
		`insert into merge_bot_runner_events (run_id, event) select 'run-' || n, '{}' from generate_series(1, 20) n where $1::text <> $2::text`,
		`insert into merge_bot_runner_event_positions (durable, stream_sequence, stream_id) select 'runner', 5, 's' where $1::text <> $2::text`,
		`insert into merge_bot_runner_event_failures (durable, stream_id, stream_sequence, failures) select 'runner', 's', 6, 2 where $1::text <> $2::text`,
		`insert into merge_bot_runner_events_parked (stream_id, stream_sequence, subject, payload, last_error, deliveries) select 's', 7, 'subject', 'x'::bytea, 'an error', 3 where $1::text <> $2::text`,
		`insert into ci_loss_interior_scan (stream_epoch, through_seq, after_raw, after_receipt, after_guid) select 1, 2, 3, 4, '' where $1::text <> $2::text`,
		`insert into events (project_key, seq, type, actor, payload, notify, published_at) select $1, 0, 'settings.repo_project.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('mapping', jsonb_build_object('repo', 'acme/old-1', 'project', $1::text, 'default', false)), false, now() where $2::text <> ''`,
	} {
		if gone := !ztOne[bool](t, b, `select exists (select from information_schema.columns where table_schema = 'public' and table_name = 'events' and column_name = 'published_at')`); gone {
			statement = strings.Replace(strings.Replace(statement, ", published_at)", ")", 1), "false, now() where", "false where", 1)
		}
		if _, err := b.database.Pool.Exec(testwait.Context(t), statement, project, document); err != nil {
			t.Logf("SEED %.90s: %v", statement, err)
			t.Fail()
		}
	}
}

func ztEdit(p *dispatchProcess, document, token, find, with string) (httpAnswer, error) {
	body, _ := json.Marshal(map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}, "precondition": map[string]string{"document": token},
	})
	return p.trySend(http.MethodPost, "/api/v1/artifacts/"+document+"/edits", string(body), asUser(dispatchTestLogin))
}

func ztToken(p *dispatchProcess, document string) (string, error) {
	answer, err := p.tryCall(http.MethodGet, "/api/v1/artifacts/"+document+"/text", "", http.StatusOK)
	if err != nil {
		return "", err
	}
	var text struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(answer, &text); err != nil || text.Token == "" {
		return "", fmt.Errorf("no token: %v: %s", err, answer)
	}
	return text.Token, nil
}

type ztLoad struct {
	mu      sync.Mutex
	longest map[string]time.Duration
	count   map[string]int
	ended   map[string]time.Time
	failed  []string
	stop    chan struct{}
	running sync.WaitGroup
}

func (l *ztLoad) each(name string, act func(i int) error) {
	l.running.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-l.stop:
				return
			case <-time.After(15 * time.Millisecond):
			}
			began := time.Now()
			err := act(i)
			took := time.Since(began)
			l.mu.Lock()
			l.count[name]++
			if took > l.longest[name] {
				if l.ended == nil {
					l.ended = map[string]time.Time{}
				}
				l.longest[name], l.ended[name] = took, time.Now()
			}
			if err != nil && len(l.failed) < 20 {
				l.failed = append(l.failed, fmt.Sprintf("%s %d after %s: %v", name, i, took, err))
			}
			l.mu.Unlock()
		}
	})
}

// ztStartLoad sends each kind of request that reads or writes artifacts, projects or events.
func ztStartLoad(t *testing.T, p *dispatchProcess, project, issue string, documents ...string) *ztLoad {
	t.Helper()
	l := &ztLoad{longest: map[string]time.Duration{}, count: map[string]int{}, stop: make(chan struct{})}
	for n, document := range documents {
		l.each(fmt.Sprintf("edit-%d", n), func(i int) error {
			token, err := ztToken(p, document)
			if err != nil {
				return err
			}
			answer, err := ztEdit(p, document, token, fmt.Sprintf("Edit %d.", i), fmt.Sprintf("Edit %d.", i+1))
			if err == nil && answer.status != http.StatusOK {
				err = errors.New(answer.String())
			}
			return err
		})
	}
	expect := func(method, path, body string, status int) error {
		_, err := p.tryCall(method, path, body, status)
		return err
	}
	l.each("create issue", func(i int) error {
		_, _, err := p.tryCreateIssueIn(project, fmt.Sprintf("Load %d", i), "A spec.\n")
		return err
	})
	l.each("comment", func(i int) error {
		return expect(http.MethodPost, "/api/v1/issues/"+issue+"/comments", fmt.Sprintf(`{"body":"Comment %d"}`, i), http.StatusCreated)
	})
	l.each("project default repository", func(i int) error {
		return expect(http.MethodPatch, "/api/v2/projects/"+project, fmt.Sprintf(`{"default_repository":"acme/load-%d"}`, i%7), http.StatusOK)
	})
	l.each("read projects", func(int) error { return expect(http.MethodGet, "/api/v1/projects", "", http.StatusOK) })
	l.each("read issue", func(int) error { return expect(http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK) })
	return l
}

func (l *ztLoad) finish(t *testing.T, what string) {
	t.Helper()
	close(l.stop)
	l.running.Wait()
	for name, took := range l.longest {
		t.Logf("%s: %s: %d requests, longest %s, which ended %s", what, name, l.count[name], took, l.ended[name].Format("15:04:05.000"))
		if took > ztBound {
			t.Errorf("%s: %s: a request took %s, over %s", what, name, took, ztBound)
		}
	}
	for _, failure := range l.failed {
		t.Errorf("%s: REFUSED %.500s", what, failure)
	}
}

// ztHold keeps a reader's transaction open on a relation, as a long read or a dump does.
func ztHold(t *testing.T, b *twoBuilds, relation string) (release func()) {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), b.databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{"begin isolation level repeatable read", "select count(*) from " + relation} {
		if _, err := conn.Exec(testwait.Context(t), statement); err != nil {
			t.Fatal(err)
		}
	}
	release = sync.OnceFunc(func() { _ = conn.Close(context.WithoutCancel(t.Context())) })
	t.Cleanup(release)
	return release
}

const ztWaiting = `select exists (select from pg_locks l join pg_class c on c.oid = l.relation
	where l.database = (select oid from pg_database where datname = current_database()) and not l.granted and l.mode = 'AccessExclusiveLock' and c.relname = $1)`

// ztTries counts the waits of the migrations for a relation, and answers as the last of them begins.
func ztTries(t *testing.T, b *twoBuilds, relation string, want int) {
	t.Helper()
	deadline, waiting, seen := time.Now().Add(2*time.Minute), false, 0
	for time.Now().Before(deadline) {
		now := ztOne[bool](t, b, ztWaiting, relation)
		if now && !waiting {
			if seen++; seen == want {
				return
			}
		}
		waiting = now
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the migrations waited %d times for %s, want %d", seen, relation, want)
}

func ztPublish(t *testing.T, p *dispatchProcess, project, issue string, holders []map[string]string) {
	t.Helper()
	answer := p.send(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set", roleHolderBody(t, "legion-daemon:"+project, map[string]any{"holders": holders}), roleHolderAgent())
	if answer.status != http.StatusOK {
		t.Fatalf("the daemon of %s publishes %v on %s: %s", project, holders, issue, answer)
	}
}

type ztWritten struct{ tag, project, repository, issue, spec, notes, moved string }

// ztWrite does on one build each write that touched a dropped table once.
func ztWrite(t *testing.T, b *twoBuilds, p *dispatchProcess, tag string) ztWritten {
	t.Helper()
	low := strings.ToLower(tag)
	w := ztWritten{tag: tag, project: uniqueProjectKey(t, "ZT"), repository: "acme/" + low}
	p.createProject(t, w.project, "Project "+tag)
	p.call(t, http.MethodPatch, "/api/v2/projects/"+w.project, jsonBody(t, map[string]string{"default_repository": w.repository}), http.StatusOK)
	w.issue = createLegionIssue(t, p, w.project, "Issue "+tag)
	ztPublish(t, p, w.project, w.issue, []map[string]string{{"role": "architect", "session": "ses-" + tag}})
	p.call(t, http.MethodPost, "/api/v1/issues/"+w.issue+"/comments", jsonBody(t, map[string]string{"body": "Comment of " + tag + "."}), http.StatusCreated)
	_, w.spec = createDocument(t, p, w.project, "Document "+tag, "# Document\n\nBefore.\n")
	token, err := ztToken(p, w.spec)
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := ztEdit(p, w.spec, token, "Before.", "After "+tag+"."); err != nil || answer.status != http.StatusOK {
		t.Errorf("%s: edit with a precondition: %v %s", tag, err, answer)
	}
	if answer, err := ztEdit(p, w.spec, token, "After "+tag+".", "Lost."); err != nil || answer.status != http.StatusConflict || answer.code() != "PRECONDITION_FAILED" {
		t.Errorf("%s: an edit with a token that no longer holds: %v %s, want 409 PRECONDITION_FAILED", tag, err, answer)
	}
	upload := func(owner, name string) string {
		var uploaded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		answer := p.call(t, http.MethodPost, "/api/v1/"+owner+"/artifacts", jsonBody(t, map[string]string{"name": name, "content": "# Notes\n\nWords of " + tag + ".\n"}), http.StatusCreated)
		if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
			t.Fatalf("upload: %v: %s", err, answer)
		}
		return uploaded.Artifact.ID
	}
	w.notes, w.moved = upload("projects/"+w.project, "notes-"+low+".md"), uniqueProjectKey(t, "ZM")
	p.createProject(t, w.moved, "Target of "+tag)
	p.call(t, http.MethodPatch, "/api/v1/artifacts/"+w.notes, jsonBody(t, map[string]string{"name": "renamed-" + low + ".md"}), http.StatusOK)
	if _, err := b.database.Pool.Exec(testwait.Context(t), `update artifacts set project_key = $2 where id = $1::uuid`, w.notes, w.moved); err != nil {
		t.Errorf("%s: move a document to another project: %v", tag, err)
	} else if strayed := ztOne[int](t, b, `select count(*) from artifact_versions where artifact_id = $1::uuid and project_key is distinct from $2`, w.notes, w.moved); strayed != 0 {
		t.Errorf("%s: %d versions of the moved document keep the earlier project", tag, strayed)
	}
	removeTypedDocument(t, p, b.buildName(p), makeTypedDocument(t, p, b.buildName(p), w.issue, "Gone "+tag+".md"))
	return w
}

func ztRead(t *testing.T, b *twoBuilds, p *dispatchProcess, writes ...ztWritten) {
	t.Helper()
	projects := string(p.call(t, http.MethodGet, "/api/v2/projects", "", http.StatusOK))
	for _, w := range writes {
		name := "the " + b.buildName(p) + " reads " + w.tag
		if !strings.Contains(projects, `"`+w.repository+`"`) {
			t.Errorf("%s: no default repository %s", name, w.repository)
		}
		if got := string(p.call(t, http.MethodGet, "/api/v1/issues/"+w.issue+"/role-holders", "", http.StatusOK)); !strings.Contains(got, "ses-"+w.tag) {
			t.Errorf("%s: role holders %s", name, got)
		}
		if got := string(p.call(t, http.MethodGet, "/api/v1/issues/"+w.issue+"/comments", "", http.StatusOK)); !strings.Contains(got, "Comment of "+w.tag+".") {
			t.Errorf("%s: no comment of it: %.400s", name, got)
		}
		testwait.Eventually(t, name+": the edit", func() bool { return strings.Contains(p.documentText(t, w.spec), "After "+w.tag+".") })
		if got := string(p.call(t, http.MethodGet, "/api/v1/artifacts/"+w.notes, "", http.StatusOK)); !strings.Contains(got, "renamed-"+strings.ToLower(w.tag)) || !strings.Contains(got, w.moved) {
			t.Errorf("%s: the renamed and moved document: %s", name, got)
		}
	}
}

func ztOldEvent(t *testing.T, b *twoBuilds, p *dispatchProcess) {
	t.Helper()
	got := string(p.call(t, http.MethodGet, "/api/v1/events/log?limit=1000", "", http.StatusOK))
	if !strings.Contains(got, "settings.repo_project.updated") || !strings.Contains(got, "acme/old-1") {
		t.Errorf("the %s reads the event log without the old mapping event: %.300s", b.buildName(p), got)
	}
}

// ztRace sends edits with one token through both builds at once: one holds, each other is refused.
func ztRace(t *testing.T, project string, builds ...*dispatchProcess) {
	t.Helper()
	for round := range 5 {
		_, document := createDocument(t, builds[round%len(builds)], project, fmt.Sprintf("Race %d", round), "# Race\n\nStart.\n")
		token, err := ztToken(builds[0], document)
		if err != nil {
			t.Fatal(err)
		}
		const edits = 8
		answers, failures := make([]httpAnswer, edits), make([]error, edits)
		var running sync.WaitGroup
		for n := range edits {
			running.Go(func() {
				answers[n], failures[n] = ztEdit(builds[n%len(builds)], document, token, "Start.", fmt.Sprintf("Winner %d.", n))
			})
		}
		running.Wait()
		won, winner := 0, -1
		for n, answer := range answers {
			switch {
			case failures[n] != nil:
				t.Errorf("race %d, edit %d: %v", round, n, failures[n])
			case answer.status == http.StatusOK:
				won, winner = won+1, n
			case answer.status != http.StatusConflict || answer.code() != "PRECONDITION_FAILED":
				t.Errorf("race %d, edit %d: %s", round, n, answer)
			}
		}
		if won != 1 {
			t.Errorf("race %d: %d edits held, want one: %v", round, won, answers)
			continue
		}
		for _, p := range builds {
			testwait.Eventually(t, "each build to read the winner", func() bool {
				return strings.Contains(p.documentText(t, document), fmt.Sprintf("Winner %d.", winner))
			})
		}
	}
}

// TestZZTesterTablesGoUnderHeldLocks: two migrate steps at once, beside a loaded earlier build, while readers hold artifacts
// and projects through the first tries.
func TestZZTesterTablesGoUnderHeldLocks(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := ztPair(t, earlier)
		old := b.startPrevious(t, nil)
		before := ztWrite(t, b, old, "Before")
		project := uniqueProjectKey(t, "ZL")
		old.createProject(t, project, "Load")
		issue := createLegionIssue(t, old, project, "Load")
		_, first := createDocument(t, old, project, "First", "# First\n\nEdit 0.\n")
		_, second := createDocument(t, old, project, "Second", "# Second\n\nEdit 0.\n")
		ztSeed(t, b, project, first)
		ztOthers(t, b)
		t.Logf("before: %d tables stand, %d versions", ztStanding(t, b), ztOne[int](t, b, `select count(*) from schema_migrations`))

		releaseProjects, releaseMapping, releaseRunner := ztHold(t, b, "projects"), ztHold(t, b, "repo_projects"), ztHold(t, b, "merge_bot_runner_events")
		load := ztStartLoad(t, old, project, issue, first, second)
		page, otherPage := lanePage(t), lanePage(t)
		began := time.Now()
		one, two := startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil), startLaneMigrate(t, b.executable, b.databaseURL(t), otherPage, nil)
		ztTries(t, b, "projects", 3)
		time.Sleep(900 * time.Millisecond)
		releaseProjects()
		t.Logf("projects released after %s", time.Since(began))
		testwait.Eventually(t, "the first table to go", func() bool { return ztGone(t, b, "project_role_holder_marks") })
		time.Sleep(4 * time.Second)
		if ztGone(t, b, "repo_projects") {
			t.Error("repo_projects went while a reader held it")
		}
		releaseMapping()
		testwait.Eventually(t, "repo_projects to go", func() bool { return ztGone(t, b, "repo_projects") })
		time.Sleep(time.Second)
		if stand := ztStanding(t, b); stand != 5 {
			t.Errorf("%d tables stand while a reader holds one of the last five, want 5", stand)
		}
		releaseRunner()
		t.Logf("each table released after %s", time.Since(began))
		finishLaneMigrate(t, one, 0)
		finishLaneMigrate(t, two, 0)
		t.Logf("both steps ended after %s", time.Since(began))
		load.finish(t, "while the migrations ran")
		if stand := ztStanding(t, b); stand != 0 {
			t.Errorf("%d of the tables stand after the migrations", stand)
		}
		if ztGone(t, b, "doc_conditional_edit_queue") {
			t.Error("doc_conditional_edit_queue went, which this change leaves")
		}
		ztRead(t, b, old, before)
		ztDatabaseErrors(t, "earlier build while the tables went", old)

		current := b.startCurrent(t, nil)
		byOld, byNew := ztWrite(t, b, old, "Older"), ztWrite(t, b, current, "Newer")
		for _, p := range []*dispatchProcess{old, current} {
			ztRead(t, b, p, before, byOld, byNew)
			ztOldEvent(t, b, p)
		}
		ztRace(t, project, old, current)
		stop(t, old, current)
		ztDatabaseErrors(t, "earlier build", old)
		ztDatabaseErrors(t, "current build", current)
		ztIndexLines(t, "current build", current)

		// The rollback: the earlier release's own migrate step, and then its server alone.
		finishLaneMigrate(t, startLaneMigrate(t, b.build.executable(), b.databaseURL(t), b.build.path("web"), nil), 0)
		again := b.startPrevious(t, nil)
		ztRead(t, b, again, before, byOld, byNew)
		ztOldEvent(t, b, again)
		ztRead(t, b, again, ztWrite(t, b, again, "Return"))
		t.Logf("after the return: %d tables stand; key_fills not done: %d", ztStanding(t, b), ztOne[int](t, b, `select count(*) from key_fills where done_at is null`))
		if open := ztOne[int](t, b, `select count(*) from key_fills where done_at is null and table_name = 'project_role_holder_marks'`); open != 0 {
			t.Errorf("after the return the key fill waits for %d of the tables that went", open)
		}
		stop(t, again)
		ztDatabaseErrors(t, "earlier build after the return", again)
	})
}

// TestZZTesterAMigrateStepKilledHalfWay: the step dies between two drops, the earlier build goes on and starts again there,
// and a later step ends the work. Then the background drop of the index is cut short, and the next start ends it.
func TestZZTesterAMigrateStepKilledHalfWay(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := ztPair(t, earlier)
		old := b.startPrevious(t, nil)
		before := ztWrite(t, b, old, "Before")
		ztSeed(t, b, before.project, before.spec)
		ztOthers(t, b)
		releaseMapping := ztHold(t, b, "repo_projects")
		step := startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil)
		testwait.Eventually(t, "the first table to go", func() bool { return ztGone(t, b, "project_role_holder_marks") })
		if err := step.Cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-step.Exited
		releaseMapping()
		t.Logf("killed between two drops: %d tables stand, newest version %d", ztStanding(t, b), ztOne[int64](t, b, `select max(version) from schema_migrations`))
		if stand := ztStanding(t, b); stand != len(ztTables)-1 {
			t.Errorf("%d tables stand, want %d", stand, len(ztTables)-1)
		}
		half := ztWrite(t, b, old, "Half")
		stop(t, old)
		ztCleanLog(t, "earlier build over half of the migrations", old)
		old = b.startPrevious(t, nil)
		halfAgain := ztWrite(t, b, old, "HalfAgain")
		ztRead(t, b, old, before, half, halfAgain)

		b.migrateLane(t, b.executable)
		if stand := ztStanding(t, b); stand != 0 {
			t.Errorf("%d tables stand after the second step", stand)
		}
		const index = `select coalesce((select case when i.indisvalid and i.indisready and i.indislive then 'usable' else 'not usable' end
			from pg_index i where i.indexrelid = to_regclass('public.events_repo_project')), 'gone')`
		t.Logf("the index after the migrations: %s", ztOne[string](t, b, index))
		definition := ztOne[string](t, b, `select pg_get_indexdef('public.events_repo_project'::regclass)`)
		releaseFirst := ztHold(t, b, "events")
		builder := b.startCurrent(t, nil)
		ztBesideADrop(t, "while the first start met a long read", before.project, map[string]*dispatchProcess{"earlier": old, "current": builder})
		t.Logf("the index with the long read still open: %s", ztOne[string](t, b, index))
		releaseFirst()
		ended := time.Now()
		for ztOne[string](t, b, index) != "gone" && time.Since(ended) < 3*time.Minute {
			time.Sleep(50 * time.Millisecond)
		}
		t.Logf("%s after the read ended the index is %s", time.Since(ended), ztOne[string](t, b, index))
		if state := ztOne[string](t, b, index); state != "gone" {
			t.Errorf("the first start left the index %s", state)
		}
		const buildsOwed = `select not exists (select from pg_index where indexrelid = to_regclass('public.search_items_author') and indisvalid and pg_get_indexdef(indexrelid) like '%written_at%')
			or exists (select from pg_stat_progress_create_index where datname = current_database())
			or exists (select from pg_index where not indisvalid)
			or exists (select from pg_locks where locktype = 'advisory' and classid = x'52455449'::int and objid = x'52454958'::int and database = (select oid from pg_database where datname = current_database()))`
		waiting, quiet := time.Now(), 0
		for quiet < 20 && time.Since(waiting) < 3*time.Minute {
			if quiet++; ztOne[bool](t, b, buildsOwed) {
				quiet = 0
			}
			time.Sleep(50 * time.Millisecond)
		}
		if quiet < 20 {
			t.Fatal("the first start still owes an index build after three minutes")
		}
		t.Logf("the first start's index builds ended %s after the drop", time.Since(waiting))
		stop(t, builder)
		ztIndexLines(t, "first start", builder)
		ztCleanLog(t, "first start", builder)
		// The earlier build still owes the index and can build it again while it serves (store/README.md, "Retired indexes").
		t.Logf("before the second start the index is %s", ztOne[string](t, b, index))
		if _, err := b.database.Pool.Exec(testwait.Context(t), strings.Replace(definition, "CREATE INDEX ", "CREATE INDEX IF NOT EXISTS ", 1)); err != nil {
			t.Fatal(err)
		}

		releaseEvents := ztHold(t, b, "events")
		current := b.startCurrent(t, nil)
		const dropping = `select coalesce((select pid from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
			and query ~* 'drop index concurrently.*events_repo_project' and state = 'active' and wait_event_type = 'Lock' limit 1), 0)`
		var pid int
		testwait.Eventually(t, "the background drop to wait for the reader of events", func() bool { pid = ztOne[int](t, b, dropping); return pid != 0 })
		ztBesideADrop(t, "while the index drop waited", before.project, map[string]*dispatchProcess{"earlier": old, "current": current})
		ztOne[bool](t, b, `select pg_terminate_backend($1)`, pid)
		if err := current.Cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-current.Exited
		ztIndexLines(t, "current build, killed in the drop", current)
		t.Logf("the index after the cut: %s", ztOne[string](t, b, index))
		ztWrite(t, b, old, "AfterCut")
		releaseEvents()
		next := b.startCurrent(t, nil)
		began := time.Now()
		testwait.Eventually(t, "the next start to end the drop", func() bool { return ztOne[string](t, b, index) == "gone" })
		t.Logf("the next start dropped the index after %s", time.Since(began))
		byNext := ztWrite(t, b, next, "Next")
		for _, p := range []*dispatchProcess{old, next} {
			ztRead(t, b, p, before, half, halfAgain, byNext)
			ztOldEvent(t, b, p)
		}
		stop(t, old, next)
		ztIndexLines(t, "next start", next)
		ztCleanLog(t, "earlier build", old)
		ztCleanLog(t, "next start", next)
	})
}

//go:build twobuild

package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

type wayBackModel struct {
	env  map[string]string
	hold atomic.Bool
	held atomic.Int64
}

func wayBackIndex(text string) int {
	sum := sha256.Sum256([]byte(text))
	return int(binary.BigEndian.Uint32(sum[:4]) % embed.Dimension)
}

func newWayBackModel(t *testing.T) *wayBackModel {
	t.Helper()
	m := &wayBackModel{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Texts []string `json:"texts"`
		}
		if !readModelRequest(t, w, r, &request) {
			return
		}
		for m.hold.Load() && strings.Contains(strings.Join(request.Texts, "\n"), heldUpkeepWord) {
			m.held.Add(1)
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
		vectors := make([]string, len(request.Texts))
		for i, text := range request.Texts {
			at := wayBackIndex(text)
			vectors[i] = "[" + strings.Repeat("0,", at) + "1" + strings.Repeat(",0", embed.Dimension-1-at) + "]"
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"embeddings":{"float":[%s]}}`, strings.Join(vectors, ","))
	}))
	t.Cleanup(s.Close)
	m.env = upkeepModelEnv(s.URL)
	m.env[blockIndexWakeSetting] = "1"
	return m
}

type wayBackText struct {
	name, key, comment, artifact string
	want                         string
	named                        string
}

const wayBackCommon = " tells how a server that starts again takes over the texts which another build stored or left waiting before it stopped, word for word: "

func (x *wayBackText) write(t *testing.T, p *dispatchProcess, text string) {
	t.Helper()
	x.want = x.name + wayBackCommon + text
	body := "The first paragraph of " + x.name + " never changes, so its window keeps its name.\n\n" + x.want
	if x.key == "" {
		var issue model.Issue
		request, err := json.Marshal(map[string]any{"project": upkeepFixtureProject, "title": "Way back " + x.name, "spec": body, "force": true})
		upkeepRequire(t, err)
		upkeepRequire(t, json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues", string(request), http.StatusCreated), &issue))
		x.key, x.artifact = issue.Key, issue.PrimaryArtifactID
		var post model.Comment
		upkeepRequire(t, json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues/"+x.key+"/comments", fmt.Sprintf(`{"body":%q}`, body), http.StatusCreated), &post))
		x.comment = post.ID
		return
	}
	upkeepVersion(t, p, x.key, body)
	p.call(t, http.MethodPatch, "/api/v1/comments/"+x.comment, fmt.Sprintf(`{"body":%q}`, body), http.StatusOK)
}

func (x *wayBackText) faults(t *testing.T, db *store.Store) []string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `with owned as (
			select kind, id, text_snapshot, embedded_hash, embedding::text as vector from embeddings
			where (kind = 'issue' and id = $1) or (kind = 'document_block' and split_part(id, '#', 1) = $2)
				or (kind = 'comment_block' and split_part(id, '#', 1) = $3)
		), queued as (
			select kind, id, content_hash, dead from embedding_queue
			where (kind = 'issue' and id = $1) or (kind = 'document_block' and split_part(id, '#', 1) = $2)
				or (kind = 'comment_block' and split_part(id, '#', 1) = $3)
		)
		select k.kind, coalesce(o.id, ''), coalesce(o.text_snapshot, ''), coalesce(o.vector, ''),
			coalesce(o.embedded_hash = encode(sha256(convert_to(o.text_snapshot, 'UTF8')), 'hex'), false),
			q.id is not null, coalesce(q.dead, false),
			k.kind <> 'issue' or coalesce(o.embedded_hash = (select `+upkeepIssueTextHash+` from issues i where i.key = $1), false)
		from (values ('issue'), ('document_block'), ('comment_block')) k(kind)
		left join (owned o full join queued q using (kind, id)) on coalesce(o.kind, q.kind) = k.kind`, x.key, x.artifact, "comment/"+x.comment)
	upkeepRequire(t, err)
	var faults []string
	holds := map[string]int{}
	var kind, id, text, vector string
	var ofText, queued, dead, ofSource bool
	_, err = pgx.ForEachRow(rows, []any{&kind, &id, &text, &vector, &ofText, &queued, &dead, &ofSource}, func() error {
		what := fmt.Sprintf("%s %s %s: text %q", x.name, kind, id, text)
		switch {
		case !strings.Contains(text, x.want):
			faults = append(faults, fmt.Sprintf("%s; the source wants %q (queued %t, dead %t)", what, x.want, queued, dead))
		case vector == "" || !ofText || !ofSource:
			faults = append(faults, fmt.Sprintf("%s has no vector of itself: vector %t, hash of the text %t, hash of the source %t, queued %t, dead %t", what, vector != "", ofText, ofSource, queued, dead))
		case queued:
			faults = append(faults, what+" has its vector and still waits")
		default:
			components := strings.Split(strings.Trim(vector, "[]"), ",")
			if len(components) != embed.Dimension || strings.TrimLeft(components[wayBackIndex(text)], "0") == "" {
				faults = append(faults, what+" holds the vector of another text")
				return nil
			}
			holds[kind]++
		}
		return nil
	})
	upkeepRequire(t, err)
	for _, kind := range []string{"issue", "document_block", "comment_block"} {
		if len(faults) == 0 && holds[kind] != 1 {
			faults = append(faults, fmt.Sprintf("%s holds %d items of kind %s with their vector; want 1", x.name, holds[kind], kind))
		}
	}
	return faults
}

const wayBackSettled = `select ` + noOwnerOwedWindows + `
	and not exists (select from search_upkeep_marks where source = any($1))
	and not exists (select from embedding_queue where not dead and text_snapshot not like '%' || $2 || '%')`

func wayBackSettle(t *testing.T, db *store.Store) {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for !upkeepSQLBool(t, db, wayBackSettled, upkeep.OwnSources, heldUpkeepWord) {
		if time.Now().After(deadline) {
			t.Fatalf("not every text that the model does not hold is stored after 45 s:\n%s", wayBackOpen(t, db))
		}
		upkeepExec(t, db, `select pg_notify('dispatch_test_block_index', '')`)
		time.Sleep(100 * time.Millisecond)
	}
}

// wayBackOpen lists the work that the servers still owe, and the sessions that wait for a lock.
func wayBackOpen(t *testing.T, db *store.Store) string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select format('queue %s %s dead=%s attempts=%s next=%s: %s', kind, id, dead, attempt_count, next_attempt_at - now(), text_snapshot) from embedding_queue
		union all select format('mark %s %s %s %s xid=%s', id, source, kind, key, xid) from search_upkeep_marks where source = any($1)
		union all select format('document %s version=%s windows owed=%s', artifact_id, version, windows_owed_at) from document_block_versions where version is null or windows_owed_at is not null
		union all select format('comment %s owed=%s windows owed=%s', comment_id, owed_at, windows_owed_at) from comment_block_state where owed_at is not null or windows_owed_at is not null
		union all select format('session %s %s waits for %s %s behind %s: %s', pid, state, wait_event_type, wait_event, pg_blocking_pids(pid), left(query, 160)) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0`, upkeep.OwnSources)
	upkeepRequire(t, err)
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	upkeepRequire(t, err)
	return strings.Join(lines, "\n")
}

// keepsName fails where the document's one window has another name than before: then no text returns to
// a window that holds a vector, and the case proves nothing.
func (x *wayBackText) keepsName(t *testing.T, db *store.Store) {
	t.Helper()
	var ids []string
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(id order by id), '{}') from (
		select id from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1
		union select id from embedding_queue where kind = 'document_block' and split_part(id, '#', 1) = $1) w`, x.artifact).Scan(&ids))
	if len(ids) != 1 || x.named != "" && x.named != ids[0] {
		t.Fatalf("%s: its window was named %q and its windows are %q now: this case proves nothing", x.name, x.named, ids)
	}
	x.named = ids[0]
}

var wayBackRepaired = regexp.MustCompile(`"?repaired"?[=:]\s*([0-9]+)`)

type wayBackBreak struct{ name, sql string }

func wayBack(t *testing.T, broken *wayBackBreak) {
	b := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	db := b.database
	m := newWayBackModel(t)
	stage := time.Now()
	say := func(what string) {
		t.Logf("%6.1fs %s", time.Since(stage).Seconds(), what)
	}

	older := b.startPrevious(t, m.env)
	if upkeepSQLBool(t, db, `select exists (select from `+releaseBeforeProcesses+`)`) {
		t.Fatal("the earlier build has no protocol of the queue")
	}
	prepareUpkeepProject(t, db, older)
	x := map[string]*wayBackText{}
	keepsName := func(names ...string) {
		t.Helper()
		for _, name := range names {
			x[name].keepsName(t, db)
		}
	}
	names := []string{"changed", "returned-alone", "returned-across", "returned-waiting", "waiting", "waiting-first", "returned-twice", "rewritten-by-head", "untouched", "returned-in-head", "written-first-by-older"}
	for _, name := range names {
		x[name] = &wayBackText{name: name}
	}
	x["returned-twice"].write(t, older, "alpha")
	x["rewritten-by-head"].write(t, older, "alpha")
	x["untouched"].write(t, older, "alpha")
	wayBackSettle(t, db)
	keepsName("returned-twice", "rewritten-by-head", "untouched")
	say("the earlier build wrote three texts and is stopped")
	stop(t, older)

	head := b.startCurrent(t, m.env)
	waitForUpkeepGate(t, db, true)
	for _, name := range []string{"changed", "returned-alone", "returned-across", "returned-waiting", "waiting", "returned-in-head"} {
		x[name].write(t, head, "alpha")
	}
	wayBackSettle(t, db)
	keepsName("changed", "returned-alone", "returned-across", "returned-waiting", "waiting", "returned-in-head")
	for _, name := range []string{"returned-across", "returned-twice", "rewritten-by-head"} {
		x[name].write(t, head, "beta")
	}
	wayBackSettle(t, db)
	keepsName("returned-across", "returned-twice", "rewritten-by-head")
	m.hold.Store(true)
	for _, name := range []string{"returned-waiting", "waiting", "waiting-first", "returned-in-head"} {
		x[name].write(t, head, "beta "+heldUpkeepWord)
	}
	wayBackSettle(t, db)
	keepsName("returned-waiting", "waiting", "waiting-first", "returned-in-head")
	x["returned-in-head"].write(t, head, "alpha")
	wayBackSettle(t, db)
	keepsName("returned-in-head")
	const waits = `select count(*) from embedding_queue where not dead`
	var waiting int
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), waits).Scan(&waiting))
	if waiting != 9 {
		t.Fatalf("%d texts wait when the new build stops; want 9, three kinds of three texts", waiting)
	}
	for _, name := range []string{"changed", "returned-alone", "returned-across", "returned-twice", "rewritten-by-head", "untouched", "returned-in-head"} {
		if faults := x[name].faults(t, db); len(faults) != 0 {
			t.Fatalf("before the new build stops:\n%s", strings.Join(faults, "\n"))
		}
	}
	stop(t, head)
	upkeepRequire(t, db.Pool.QueryRow(t.Context(), waits).Scan(&waiting))
	say(fmt.Sprintf("the new build is stopped; %d texts wait", waiting))
	if waiting != 9 {
		t.Fatalf("%d texts wait after the new build stopped; want 9", waiting)
	}
	if broken != nil {
		upkeepExec(t, db, broken.sql)
		say("broken: " + broken.name)
	}

	older = b.startPrevious(t, m.env)
	say("the earlier build serves alone")
	gate, err := upkeep.ReadGate(t.Context(), db.Pool)
	upkeepRequire(t, err)
	t.Logf("the gate as the earlier build starts: %+v", gate)
	settledBy := func(within time.Duration) bool {
		for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if upkeepSQLBool(t, db, wayBackSettled, upkeep.OwnSources, "no text holds this") {
				return true
			}
			upkeepExec(t, db, `update embedding_queue set next_attempt_at = now() where not dead and next_attempt_at > now()`)
			upkeepExec(t, db, `select pg_notify('dispatch_embeddings', ''), pg_notify('dispatch_test_block_index', '')`)
		}
		return false
	}
	for _, name := range []string{"returned-across", "returned-twice", "returned-waiting"} {
		x[name].write(t, older, "alpha")
	}
	x["changed"].write(t, older, "beta")
	x["written-first-by-older"].write(t, older, "alpha")
	m.hold.Store(false)
	var lost []string
	collect := func(when string) {
		if !settledBy(40 * time.Second) {
			lost = append(lost, when+": not every text settled within 40 s")
		}
		for _, name := range names {
			for _, fault := range x[name].faults(t, db) {
				lost = append(lost, when+": "+fault)
			}
		}
	}
	x["returned-alone"].want = "returned-alone" + wayBackCommon + "alpha"
	collect("after the first writes")
	if len(lost) == 0 || broken != nil {
		x["returned-alone"].write(t, older, "beta")
		collect("after the text that will return was changed")
		x["returned-alone"].write(t, older, "alpha")
		collect("after it returned")
	}
	say(fmt.Sprintf("%d faults with the earlier build alone", len(lost)))
	if len(lost) != 0 {
		t.Logf("still open:\n%s", wayBackOpen(t, db))
	} else {
		keepsName(names...)
	}
	output := fmt.Sprint(older.Output)
	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, "coverage pass") {
			continue
		}
		t.Log(line)
		if found := wayBackRepaired.FindStringSubmatch(line); found != nil && found[1] != "0" {
			lost = append(lost, "a coverage pass repaired lost texts: "+line)
		}
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "level=ERROR") || strings.Contains(line, `"level":"ERROR"`) || strings.Contains(line, "panic") {
			t.Logf("error line of the earlier build: %s", line)
		}
	}
	if broken != nil {
		if len(lost) == 0 {
			t.Errorf("control %q wrongly succeeded", broken.name)
			return
		}
		t.Logf("control %q is seen, %d faults:\n%s", broken.name, len(lost), strings.Join(lost, "\n"))
		return
	}
	if len(lost) != 0 {
		t.Fatalf("with the earlier build alone:\n%s\n%s", strings.Join(lost, "\n"), older.Output)
	}
	for _, path := range upkeepCoveragePaths {
		report := readUpkeepCoverage(t, older, path)
		body, err := json.Marshal(report)
		upkeepRequire(t, err)
		t.Logf("%s of the earlier build: %s", path, body)
	}
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), older)
	before := requireUpkeepItemsMatchSource(t, db, headShape)
	windows := upkeepWindows(t, db, headShape)
	found := older.send(t, http.MethodGet, "/api/v1/search?q=returned-across&project="+upkeepFixtureProject, "", upkeepAgent())
	if found.status != http.StatusOK || !strings.Contains(string(found.body), x["returned-across"].key) {
		t.Fatalf("the earlier build's search does not find %s: %s", x["returned-across"].key, found)
	}
	say("the earlier build answers both coverage routes and a search")
	stop(t, older)

	head = b.startCurrent(t, m.env)
	waitForUpkeepGate(t, db, true)
	x["changed"].write(t, head, "gamma")
	wayBackSettle(t, db)
	for _, name := range names {
		if faults := x[name].faults(t, db); len(faults) != 0 {
			t.Errorf("after the new build returned:\n%s", strings.Join(faults, "\n"))
		}
	}
	touched := []string{x["changed"].key, "document_block:" + x["changed"].artifact, "comment_block:comment/" + x["changed"].comment}
	requireUpkeepItemsKept(t, before, requireUpkeepItemsMatchSource(t, db, headShape), touched...)
	requireUpkeepWindowsKept(t, windows, upkeepWindows(t, db, headShape), touched...)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	say("the new build returned and kept every text")
}

func TestWayBackKeepsEveryText(t *testing.T) { wayBack(t, nil) }

func TestWayBackControlNoMarks(t *testing.T) {
	wayBack(t, &wayBackBreak{"no mark of a written issue, version or window", `do $$ declare r record; begin
		for r in select g.tgname, g.tgrelid::regclass as rel from pg_trigger g join pg_proc p on p.oid = g.tgfoid
			where not g.tgisinternal and g.tgname like 'search_upkeep_%' and g.tgrelid in ('issues'::regclass, 'artifact_versions'::regclass)
		loop execute format('alter table %s disable trigger %I', r.rel, r.tgname); end loop; end $$`})
}

func TestWayBackControlAnyVectorCounts(t *testing.T) {
	wayBack(t, &wayBackBreak{"a window counts as stored with the vector of an earlier text", `do $$ declare d text; begin
		d := pg_get_functiondef('public.embedding_windows_enqueue(text,text,jsonb)'::regprocedure);
		if position('and e.embedding is not null and e.embedded_hash = w.hash) as stored' in d) = 0 then raise exception 'no such text'; end if;
		execute replace(d, 'and e.embedding is not null and e.embedded_hash = w.hash) as stored', 'and e.embedding is not null) as stored'); end $$`})
}

func TestWayBackControlQueueEmptied(t *testing.T) {
	wayBack(t, &wayBackBreak{"the waiting texts are gone from the queue", `delete from embedding_queue`})
}

// firstActivation lets the earlier build start alone on the new build's schema, where search upkeep
// was never switched on, with texts from before, and answers what is missing afterwards.
func firstActivation(t *testing.T, broken *wayBackBreak) []string {
	b := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	db := b.database
	m := newWayBackModel(t)
	const switched = `select exists (select from search_upkeep_switched)`
	upkeepExec(t, db, `update search_upkeep_state set marking = false, activated_at = null, ages_filled_at = null where id`)
	upkeepExec(t, db, `delete from search_upkeep_switched`)
	if upkeepSQLBool(t, db, `select marking or activated_at is not null from search_upkeep_state where id`) || upkeepSQLBool(t, db, switched) {
		t.Fatal("search upkeep was switched on before any server ran")
	}
	upkeepExec(t, db, `insert into projects (key, name, default_assignee) values ('EARL', 'Before the activation', 'alice')`)
	upkeepExec(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'EARL-' || n, 'EARL', n, 'A title from before the activation ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, 20) n`)
	const owner = "written-before-activation"
	upkeepExec(t, db, `select embedding_windows_enqueue('document_block', $1, '[{"suffix":"S","text":"A window from before the activation","covers":["S"]}]')`, owner)
	if !upkeepSQLBool(t, db, `select count(*) = 21 from embeddings where embedding is null and (kind = 'issue' and id like 'EARL-%' or kind = 'document_block' and split_part(id, '#', 1) = $1)`, owner) {
		t.Fatal("the texts from before the activation do not wait in the old shape")
	}
	if broken != nil {
		upkeepExec(t, db, broken.sql)
		t.Logf("broken: %s", broken.name)
	}
	older := b.startPrevious(t, m.env)
	waitForUpkeepGate(t, db, true)
	var missing []string
	if !upkeepSQLBool(t, db, switched) || !upkeepSQLBool(t, db, `select search_upkeep_has_switched()`) {
		missing = append(missing, "search_upkeep_switched holds no row after the earlier build's activation")
	}
	deadline := time.Now().Add(60 * time.Second)
	stored := `select (select count(*) from issues i join embeddings e on e.kind = 'issue' and e.id = i.key
			where i.project_key = 'EARL' and e.embedding is not null and e.embedded_hash = ` + upkeepIssueTextHash + `)
		+ (select count(*) from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 and embedding is not null
			and embedded_hash = encode(sha256(convert_to(text_snapshot, 'UTF8')), 'hex'))`
	var have int
	for {
		upkeepRequire(t, db.Pool.QueryRow(t.Context(), stored, owner).Scan(&have))
		if have == 21 || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if have != 21 {
		missing = append(missing, fmt.Sprintf("%d of 21 texts from before the activation have their vector", have))
	}
	t.Logf("the earlier build %s activated search upkeep on the new schema; %d of 21 earlier texts have their vector", shortCommit(b.build.commit), have)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), older)
	stop(t, older)
	head := b.startCurrent(t, m.env)
	waitForUpkeepGate(t, db, true)
	assertUpkeepRoutes(t, db, upkeepCoverageSource(t), head)
	return missing
}

func TestFirstActivationByTheReleaseBefore(t *testing.T) {
	if missing := firstActivation(t, nil); len(missing) != 0 {
		t.Fatal(strings.Join(missing, "\n"))
	}
}

func TestFirstActivationControlNoTrigger(t *testing.T) {
	missing := firstActivation(t, &wayBackBreak{"no trigger records the switch", `drop trigger search_upkeep_state_switched on search_upkeep_state`})
	if len(missing) != 1 || !strings.Contains(missing[0], "search_upkeep_switched") {
		t.Fatalf("the control is not seen as it must be: %v", missing)
	}
	t.Logf("the control is seen: %s", missing[0])
}

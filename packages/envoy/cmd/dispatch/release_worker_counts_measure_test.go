//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseBeforeCounts is PREVIOUS_RELEASE_COMMIT of packages/envoy/scripts/dispatch-build-pins.txt
// at the counts head: the release that serves beside the counts' first release while it rolls.
const releaseBeforeCounts = "854c264ee3aa8477c7c4077acd9e76796c06094d"

// releaseCountsOwedQuery and releaseCountsKeptQuery are wordCountsOwedQuery and wordCountsKeptQuery
// of internal/dispatch/store/search_word_counts_test.go, word for word: a test constant of package
// store is not visible here, and the counts must be read by the rule the store's tests hold them to.
const releaseCountsOwedQuery = `
	with held as (
	  select s.project_key, s.search
	    from search_items s
	    left join search_word_projects p on p.project_key = s.project_key
	   where s.project_key = any($1)
	     and (p.listed is not true or (p.cursor_kind is not null and (s.kind, s.id) <= (p.cursor_kind, p.cursor_id)))
	)
	select h.project_key, '', count(*) from held h where length(h.search) > 0 group by h.project_key
	union all
	select h.project_key, w.word, count(*) from held h cross join lateral unnest(tsvector_to_array(h.search)) as w (word)
	 group by h.project_key, w.word`

const releaseCountsKeptQuery = `
	select project_key, '', items from search_word_projects where project_key = any($1) and items <> 0
	union all
	select project_key, word, items from search_word_counts where project_key = any($1) and items <> 0`

// TestMeasureTheReleaseBeforeKeepsTheWordCounts prints, as COUNTS_RELEASE_MEASUREMENT JSON lines,
// the kept word counts beside a count of the search_items rows they hold, after each drain of the
// previous release's own worker running alone on the head's schema, then after the head's walk.
// It fails only where a phase cannot be reached; whether the counts are exact is read from the lines.
//
//nolint:paralleltest // it starts one process at a time with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestMeasureTheReleaseBeforeKeepsTheWordCounts(t *testing.T) {
	if _, set := os.LookupEnv(previousBuildVariable); !set {
		t.Fatalf("could not run: %s is unset, and a skip measures nothing. Build it with packages/envoy/scripts/build-dispatch-build.sh --commit %s --out <dir>, then set %s=<dir>.",
			previousBuildVariable, releaseBeforeCounts, previousBuildVariable)
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("could not run: %s is unset, and a skip measures nothing. Set it to a disposable test Postgres server.", storetest.DatabaseURLEnv)
	}
	builds := newTwoBuildsOf(t, openPinnedBuild(t, previousBuildVariable, releaseBeforeCounts, "release before the counts", "releaseBeforeCounts"))
	m := &releaseMeasure{t: t, builds: builds, projects: []string{seedProject}}
	m.emit("lane-migrated", nil)

	previous := builds.startPrevious(t, map[string]string{"PGAPPNAME": "counts measure previous"})
	m.output = previous.Output
	m.drained("the previous build's worker to empty the queue the lane left")
	m.emit("previous-booted", map[string]any{"previous_healthz_commit": defectsServerCommit(t, previous)})

	offList := uniqueProjectKey(t, "RCM")
	m.write(previous, http.MethodPost, "/api/v1/projects", jsonBody(t, map[string]string{"key": offList, "name": "Created after the counts migration"}), http.StatusCreated)
	m.projects = append(m.projects, offList)
	m.drained("the previous build's worker to empty the queue after the project's create")
	m.emit("off-list-project-created", nil)

	fixtures := []*releaseFixture{{project: seedProject, role: "listed"}, {project: offList, role: "offlist"}}
	var wants []releaseWant
	for _, f := range fixtures {
		wants = append(wants, m.create(previous, f)...)
	}
	m.drained("the previous build's worker to write every created item", wants...)
	m.emit("creates-drained", nil)

	wants = nil
	for _, f := range fixtures {
		wants = append(wants, m.edit(previous, f)...)
	}
	m.drained("the previous build's worker to write every edit", wants...)
	m.emit("edits-drained", nil)

	wants = nil
	for _, f := range fixtures {
		wants = append(wants, m.remove(previous, f)...)
	}
	m.drained("the previous build's worker to write every delete", wants...)
	m.emit("deletes-drained", nil)

	moved := fixtures[0]
	before := m.issueProject(moved.issue)
	path := "/api/v1/issues/" + moved.issue
	answer := previous.send(t, http.MethodPatch, path, jsonBody(t, map[string]string{"project": offList}), asUser(dispatchTestLogin))
	m.record(fmt.Sprintf("%s %s %d", http.MethodPatch, path, answer.status))
	after := m.issueProject(moved.issue)
	move := map[string]any{"issue": moved.issue, "asked_project": offList, "status": answer.status, "code": answer.code(),
		"project_before": before, "project_after": after}
	if after == before {
		m.drained("the previous build's worker to empty the queue after the move it was asked for")
		m.emit("project-move-not-made", map[string]any{"move": move})
	} else {
		m.drained("the previous build's worker to write the moved issue's project", releaseWant{kind: "issue", id: moved.issue, project: after})
		m.emit("project-move-drained", map[string]any{"move": move})
	}

	stop(t, previous)
	m.emit("previous-stopped", nil)

	current := builds.startCurrent(t, map[string]string{"PGAPPNAME": "counts measure head"})
	m.output = current.Output
	testwait.Until(t, "the head's walk to take every project off the list and its worker to empty the queue", func() (withOutput[[]string], bool) {
		var listed []string
		var queued int64
		if err := builds.database.Pool.QueryRow(testwait.Context(t), `
			select coalesce((select array_agg(project_key order by project_key) from search_word_projects where listed), '{}'),
			       (select count(*) from search_items_queue)`).Scan(&listed, &queued); err != nil {
			t.Fatalf("could not reach the walk's phase: read the list and the queue: %v", err)
		}
		left := listed
		if queued > 0 {
			left = append(left, fmt.Sprintf("search_items_queue holds %d rows", queued))
		}
		return readWith(left, m.output), len(left) == 0
	})
	m.emit("head-walk-filled", map[string]any{"head_healthz_commit": defectsServerCommit(t, current)})
	stop(t, current)
}

type releaseMeasure struct {
	t        *testing.T
	builds   *twoBuilds
	projects []string
	output   fmt.Stringer
	wrote    []string
}

// releaseFixture is one project's items, each written through the previous build's routes, with a
// word of its own in each text so a row can be told to hold that write.
type releaseFixture struct {
	project, role          string
	issue, spec            string
	comment, doomedComment string
	ask                    string
	message, doomedMessage string
	untouched              typedDocument
}

func (f *releaseFixture) word(step string) string { return "rcm" + f.role + step }

// releaseWant is the state of one search_items row a phase waits for: its text holds each of
// words, it holds no word (empty), it is absent (gone), and its project is project where set.
type releaseWant struct {
	kind, id    string
	words       []string
	empty, gone bool
	project     string
}

func (m *releaseMeasure) record(write string) { m.wrote = append(m.wrote, write) }

func (m *releaseMeasure) write(p *dispatchProcess, method, path, body string, status int) []byte {
	m.t.Helper()
	answer := p.send(m.t, method, path, body, asUser(dispatchTestLogin))
	if answer.status != status {
		m.t.Fatalf("could not reach the phase: the %s answers %s %s with %s, want %d", m.builds.buildName(p), method, path, answer, status)
	}
	m.record(fmt.Sprintf("%s %s %d", method, path, answer.status))
	return answer.body
}

func (m *releaseMeasure) create(p *dispatchProcess, f *releaseFixture) []releaseWant {
	t := m.t
	t.Helper()
	created := m.write(p, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": f.project, "title": "Release counts " + f.word("title0"), "spec": "- " + f.word("spec0") + "\n", "force": true,
	}), http.StatusCreated)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("could not reach the phase: decode the issue the previous build created in %s: %v: %s", f.project, err, created)
	}
	f.issue, f.spec = issue.Key, issue.PrimaryArtifactID
	issuePath := "/api/v1/issues/" + f.issue
	post := func(path, what string, body any) string {
		t.Helper()
		return seededID(t, what, m.write(p, http.MethodPost, path, jsonBody(t, body), http.StatusCreated))
	}
	f.comment = post(issuePath+"/comments", "the comment", map[string]string{"body": "A comment " + f.word("comment0")})
	f.doomedComment = post(issuePath+"/comments", "the comment to delete", map[string]string{"body": "A comment " + f.word("doomedcomment")})
	f.ask = post(issuePath+"/asks", "the ask", map[string]any{
		"question": "Is " + f.word("ask0") + " kept?", "options": []map[string]string{{"label": "Kept"}, {"label": "Lost"}},
	})
	f.message = post(issuePath+"/messages", "the message", map[string]string{"body": "A message " + f.word("message0")})
	f.doomedMessage = post(issuePath+"/messages", "the message to delete", map[string]string{"body": "A message " + f.word("doomedmessage")})
	f.untouched = makeTypedDocument(t, p, m.builds.previousName(), f.issue, f.word("untouched")+".md")
	m.record(fmt.Sprintf("%s %s/artifacts %d", http.MethodPost, issuePath, http.StatusCreated))
	return []releaseWant{
		{kind: "issue", id: f.issue, words: []string{f.word("title0")}},
		{kind: "document", id: f.spec, words: []string{f.word("spec0")}},
		{kind: "comment", id: f.comment, words: []string{f.word("comment0")}},
		{kind: "comment", id: f.doomedComment, words: []string{f.word("doomedcomment")}},
		{kind: "ask", id: f.ask, words: []string{f.word("ask0")}},
		{kind: "message", id: f.message, words: []string{f.word("message0")}},
		{kind: "message", id: f.doomedMessage, words: []string{f.word("doomedmessage")}},
	}
}

func (m *releaseMeasure) edit(p *dispatchProcess, f *releaseFixture) []releaseWant {
	t := m.t
	t.Helper()
	m.write(p, http.MethodPatch, "/api/v1/issues/"+f.issue, jsonBody(t, map[string]string{"title": "Release counts " + f.word("title1")}), http.StatusOK)
	m.write(p, http.MethodPost, "/api/v1/artifacts/"+f.spec+"/edits", paragraphEdit(t, "- "+f.word("spec1")), http.StatusOK)
	m.write(p, http.MethodPatch, "/api/v1/comments/"+f.comment, jsonBody(t, map[string]string{"body": "A comment " + f.word("comment1")}), http.StatusOK)
	m.write(p, http.MethodPatch, "/api/v1/asks/"+f.ask, jsonBody(t, map[string]string{"question": "Is " + f.word("ask1") + " kept?"}), http.StatusOK)
	m.write(p, http.MethodPatch, "/api/v1/messages/"+f.message, jsonBody(t, map[string]string{"body": "A message " + f.word("message1")}), http.StatusOK)
	return []releaseWant{
		{kind: "issue", id: f.issue, words: []string{f.word("title1")}},
		{kind: "document", id: f.spec, words: []string{f.word("spec0"), f.word("spec1")}},
		{kind: "comment", id: f.comment, words: []string{f.word("comment1")}},
		{kind: "ask", id: f.ask, words: []string{f.word("ask1")}},
		{kind: "message", id: f.message, words: []string{f.word("message1")}},
	}
}

// remove deletes through the previous build's routes. Its one delete of a search_items row is the
// removal of an untouched document, whose row holds no word; the build's answer to it is recorded
// rather than required, so a refusal leaves the measurement's later phases to run.
func (m *releaseMeasure) remove(p *dispatchProcess, f *releaseFixture) []releaseWant {
	m.t.Helper()
	m.write(p, http.MethodDelete, "/api/v1/comments/"+f.doomedComment, "", http.StatusOK)
	m.write(p, http.MethodDelete, "/api/v1/messages/"+f.doomedMessage, "", http.StatusOK)
	wants := []releaseWant{
		{kind: "comment", id: f.doomedComment, empty: true},
		{kind: "message", id: f.doomedMessage, empty: true},
	}
	path := "/api/v1/artifacts/" + f.untouched.id
	answer := p.send(m.t, http.MethodDelete, path, "", asUser(dispatchTestLogin))
	m.record(fmt.Sprintf("%s %s %d %s", http.MethodDelete, path, answer.status, answer.code()))
	if answer.status == http.StatusNoContent {
		wants = append(wants, releaseWant{kind: "document", id: f.untouched.id, gone: true})
	}
	return wants
}

func (m *releaseMeasure) issueProject(key string) string {
	m.t.Helper()
	var project string
	if err := m.builds.database.Pool.QueryRow(testwait.Context(m.t), `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
		m.t.Fatalf("could not reach the phase: read the project of %s: %v", key, err)
	}
	return project
}

// drained waits for the queue to be empty and for each of wants: a queue that is empty only shows
// that every committed queue row was taken, and a document's edit reaches document_search, and so
// the queue, only once its settlement runs.
func (m *releaseMeasure) drained(what string, wants ...releaseWant) {
	m.t.Helper()
	testwait.Until(m.t, what, func() (withOutput[[]string], bool) {
		left := m.unmet(wants)
		return readWith(left, m.output), len(left) == 0
	})
}

func (m *releaseMeasure) unmet(wants []releaseWant) []string {
	t := m.t
	t.Helper()
	ctx := testwait.Context(t)
	pool := m.builds.database.Pool
	var left []string
	var queued int64
	if err := pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queued); err != nil {
		t.Fatalf("could not reach the phase: read the queue: %v", err)
	}
	if queued > 0 {
		left = append(left, fmt.Sprintf("search_items_queue holds %d rows", queued))
	}
	for _, want := range wants {
		var held bool
		var text, project string
		var words int
		if err := pool.QueryRow(ctx, `
			select count(*) > 0, coalesce(max(text), ''), coalesce(max(project_key), ''), coalesce(max(length(search)), 0)
			  from search_items where kind = $1 and id = $2`, want.kind, want.id).Scan(&held, &text, &project, &words); err != nil {
			t.Fatalf("could not reach the phase: read the search item %s %s: %v", want.kind, want.id, err)
		}
		item := want.kind + " " + want.id
		switch {
		case want.gone && held:
			left = append(left, item+" is still in search_items")
		case want.empty && words > 0:
			left = append(left, fmt.Sprintf("%s holds %d words", item, words))
		case !want.gone && !want.empty && !held:
			left = append(left, item+" is not in search_items")
		}
		for _, word := range want.words {
			if !strings.Contains(text, word) {
				left = append(left, item+" has no "+word)
			}
		}
		if want.project != "" && project != want.project {
			left = append(left, fmt.Sprintf("%s is in project %q, want %q", item, project, want.project))
		}
	}
	return left
}

// counts runs query, releaseCountsOwedQuery or releaseCountsKeptQuery, on tx for the measured
// projects and answers each count by "<project> <word>", "<project> (items)" for the item count.
func (m *releaseMeasure) counts(tx pgx.Tx, query string) map[string]int64 {
	t := m.t
	t.Helper()
	rows, err := tx.Query(testwait.Context(t), query, m.projects)
	if err != nil {
		t.Fatalf("could not reach the phase: read the word counts of %v: %v", m.projects, err)
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var project, word string
		var count int64
		if err := rows.Scan(&project, &word, &count); err != nil {
			t.Fatalf("could not reach the phase: read a word count: %v", err)
		}
		key := project + " " + word
		if word == "" {
			key = project + " (items)"
		}
		counts[key] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("could not reach the phase: read the word counts of %v: %v", m.projects, err)
	}
	return counts
}

func releaseCountDifferences(owed, kept map[string]int64) []string {
	differ := []string{}
	for key, count := range owed {
		if kept[key] != count {
			differ = append(differ, fmt.Sprintf("%s: kept %d, the rows hold %d", key, kept[key], count))
		}
	}
	for key, count := range kept {
		if _, held := owed[key]; !held {
			differ = append(differ, fmt.Sprintf("%s: kept %d, the rows hold 0", key, count))
		}
	}
	slices.Sort(differ)
	return differ
}

func (m *releaseMeasure) emit(phase string, extra map[string]any) {
	t := m.t
	t.Helper()
	ctx := testwait.Context(t)
	// One snapshot for every read of the line, so a batch that commits between two of them cannot
	// show as a difference between the kept counts and the rows.
	tx, err := m.builds.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("could not reach the phase %s: open its snapshot: %v", phase, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	owed := m.counts(tx, releaseCountsOwedQuery)
	kept := m.counts(tx, releaseCountsKeptQuery)
	var processes, projects, items json.RawMessage
	var queued int64
	var fillDone *bool
	if err := tx.QueryRow(ctx, `
		select (select coalesce(jsonb_agg(jsonb_build_object('commit', commit, 'instance', instance) order by started_at), '[]'::jsonb)
		          from server_processes),
		       (select count(*) from search_items_queue),
		       (select done from search_items_fill),
		       (select coalesce(jsonb_agg(to_jsonb(p) order by p.project_key), '[]'::jsonb)
		          from search_word_projects p where p.listed or p.relists > 0 or p.project_key = any($1)),
		       (select coalesce(jsonb_agg(jsonb_build_object('kind', s.kind, 'id', s.id, 'project', s.project_key,
		                                                     'words', tsvector_to_array(s.search)) order by s.kind, s.id), '[]'::jsonb)
		          from search_items s where s.project_key = any($1))`, m.projects).Scan(&processes, &queued, &fillDone, &projects, &items); err != nil {
		t.Fatalf("could not reach the phase %s: read the state: %v", phase, err)
	}
	writes := m.wrote
	if writes == nil {
		writes = []string{}
	}
	line := map[string]any{
		"phase": phase, "observed_at": time.Now().UTC(), "previous_build": m.builds.build.commit, "projects": m.projects,
		"processes": processes, "queue_rows": queued, "search_items_fill_done": fillDone, "word_projects": projects,
		"owed": owed, "kept": kept, "differences": releaseCountDifferences(owed, kept), "items": items, "writes": writes,
	}
	maps.Copy(line, extra)
	out, err := json.Marshal(line)
	if err != nil {
		t.Fatalf("could not reach the phase %s: encode its line: %v", phase, err)
	}
	t.Logf("COUNTS_RELEASE_MEASUREMENT %s", out)
	m.wrote = nil
}

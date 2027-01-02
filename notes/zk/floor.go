//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

var zzDropped = []string{
	"repo_projects", "project_role_holder_marks", "ci_loss_interior_scan",
	"merge_bot_runner_events", "merge_bot_runner_events_parked", "merge_bot_runner_event_positions", "merge_bot_runner_event_failures",
}

func zzEdit(p *dispatchProcess, document, find, with string) (time.Duration, error) {
	began := time.Now()
	answer, err := p.tryCall(http.MethodGet, "/api/v1/artifacts/"+document+"/text", "", http.StatusOK)
	if err != nil {
		return time.Since(began), err
	}
	var text struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(answer, &text); err != nil || text.Token == "" {
		return time.Since(began), fmt.Errorf("no token: %v: %s", err, answer)
	}
	body, _ := json.Marshal(map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}, "precondition": map[string]string{"document": text.Token},
	})
	began = time.Now()
	_, err = p.tryCall(http.MethodPost, "/api/v1/artifacts/"+document+"/edits", string(body), http.StatusOK)
	return time.Since(began), err
}

func zzPublishRoleHolders(t *testing.T, p *dispatchProcess, project, issue string, holders []map[string]string) {
	t.Helper()
	answer := p.send(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set",
		roleHolderBody(t, "legion-daemon:"+project, map[string]any{"holders": holders}), roleHolderAgent())
	if answer.status != http.StatusOK {
		t.Fatalf("the daemon of %s publishes %v on %s: %s", project, holders, issue, answer)
	}
}

// zzWrites does each kind of write that a dropped table took once, on one build, and reads it on each.
func zzWrites(t *testing.T, builds *twoBuilds, writer *dispatchProcess, readers []*dispatchProcess, project, tag string) {
	t.Helper()
	repository := "acme/" + strings.ToLower(tag)
	writer.call(t, http.MethodPatch, "/api/v2/projects/"+project, jsonBody(t, map[string]string{"default_repository": repository}), http.StatusOK)
	issue := createLegionIssue(t, writer, project, "Issue "+tag)
	zzPublishRoleHolders(t, writer, project, issue, []map[string]string{{"role": "architect", "session": "ses-" + tag}})
	_, spec := createDocument(t, writer, project, "Document "+tag, "# Document\n\nBefore the edit.\n")
	if _, err := zzEdit(writer, spec, "Before the edit.", "After the edit "+tag+"."); err != nil {
		t.Errorf("%s: the edit with a precondition on the %s: %v", tag, builds.buildName(writer), err)
	}
	private := uniqueProjectKey(t, "PV")
	writer.createProject(t, private, "The first project of a document "+tag)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	answer := writer.call(t, http.MethodPost, "/api/v1/projects/"+private+"/artifacts",
		jsonBody(t, map[string]string{"name": "notes-" + strings.ToLower(tag) + ".md", "content": "# Notes\n\nA document of the project.\n"}), http.StatusCreated)
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("read the upload back: %v: %s", err, answer)
	}
	notes := uploaded.Artifact.ID
	writer.call(t, http.MethodPatch, "/api/v1/artifacts/"+notes, jsonBody(t, map[string]string{"name": "renamed-" + strings.ToLower(tag) + ".md"}), http.StatusOK)
	// No request moves a document to another project, so this statement stands for it: it passes the new key on.
	if _, err := builds.database.Pool.Exec(testwait.Context(t), `update artifacts set project_key = $2 where id = $1::uuid`, notes, project); err != nil {
		t.Errorf("%s: move the document to another project: %v", tag, err)
	}
	for _, reader := range readers {
		name := tag + ": the " + builds.buildName(reader)
		if got := string(reader.call(t, http.MethodGet, "/api/v2/projects", "", http.StatusOK)); !strings.Contains(got, repository) {
			t.Errorf("%s reads the project without %s: %s", name, repository, got)
		}
		if got := string(reader.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/role-holders", "", http.StatusOK)); !strings.Contains(got, "ses-"+tag) {
			t.Errorf("%s reads the role holders without ses-%s: %s", name, tag, got)
		}
		testwait.Eventually(t, name+" to read the edit", func() bool { return strings.Contains(reader.documentText(t, spec), "After the edit "+tag+".") })
		if got := string(reader.call(t, http.MethodGet, "/api/v1/artifacts/"+notes, "", http.StatusOK)); !strings.Contains(got, "renamed-"+strings.ToLower(tag)) {
			t.Errorf("%s reads the renamed document as %s", name, got)
		}
	}
}

var zzMissing = regexp.MustCompile(`(?i)sqlstate[" :=]+(42P01|42703|42883)|does not exist`)

func zzRequireNoMissingRelation(t *testing.T, name string, p *dispatchProcess) {
	t.Helper()
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		if strings.Contains(line, "ci_merged_head_runs_pull_request") {
			t.Logf("the log of the %s names the index that INFRA-10506 dropped with its table: %.200s", name, line)
			continue
		}
		if sign := zzMissing.FindString(line); sign != "" {
			t.Errorf("the log of the %s holds %q: %s", name, sign, line)
		}
	}
}

func TestZZAnEarlierBuildServesWhileTheUnusedTablesGo(t *testing.T) {
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := unmigratedPair(t, earlier)
		old := b.startPrevious(t, nil)
		t.Cleanup(func() { zzRequireNoMissingRelation(t, "earlier build, at the end of the test", old) })
		requireTables := func(when string, want int) {
			t.Helper()
			var stand int
			if err := b.database.Pool.QueryRow(testwait.Context(t), `select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = any($1)`, zzDropped).Scan(&stand); err != nil || stand != want {
				t.Fatalf("%s, %d of the dropped tables stand (%v), want %d", when, stand, err, want)
			}
		}
		requireTables("before the migrations", len(zzDropped))
		project := uniqueProjectKey(t, "DR")
		old.createProject(t, project, "Writes while tables go")
		zzWrites(t, b, old, []*dispatchProcess{old}, project, "Before")
		_, steady := createDocument(t, old, project, "Edited while the migrations run", "# Steady\n\nEdit 0.\n")

		stopWrites, done := make(chan struct{}), make(chan struct{})
		var edits int
		var longest time.Duration
		var failed error
		go func() {
			defer close(done)
			for {
				select {
				case <-stopWrites:
					return
				default:
				}
				took, err := zzEdit(old, steady, fmt.Sprintf("Edit %d.", edits), fmt.Sprintf("Edit %d.", edits+1))
				if err != nil {
					failed = fmt.Errorf("edit %d: %w", edits+1, err)
					return
				}
				edits, longest = edits+1, max(longest, took)
			}
		}()
		reads := startLaneReadStream(t, old, laneReadProjects, 5*time.Millisecond)
		stopAll := sync.OnceFunc(func() { close(stopWrites) })
		t.Cleanup(stopAll)
		b.migrateLane(t, b.executable)
		requireTables("after the migrations", 0)
		stopAll()
		<-done
		if failed != nil {
			t.Errorf("while the migrations ran, %v", failed)
		}
		if longest > 3*time.Second {
			t.Errorf("an edit waited %s", longest)
		}
		t.Logf("commit %s: %d edits with a precondition while the migrations ran, the longest took %s", earlier.commit, edits, longest)
		reads.finish(t, 3*time.Second)
		if text := old.documentText(t, steady); failed == nil && !strings.Contains(text, fmt.Sprintf("Edit %d.", edits)) {
			t.Errorf("the last edit is not in the text: %s", text)
		}

		current := b.startCurrent(t, nil)
		both := []*dispatchProcess{old, current}
		zzWrites(t, b, old, both, project, "Older")
		zzWrites(t, b, current, both, project, "Newer")
		stop(t, old, current)
		zzRequireNoMissingRelation(t, "earlier build", old)
		zzRequireNoMissingRelation(t, "current build", current)

		index := func() bool {
			t.Helper()
			var stands bool
			if err := b.database.Pool.QueryRow(testwait.Context(t), `select to_regclass('public.events_repo_project') is not null`).Scan(&stands); err != nil {
				t.Fatal(err)
			}
			return stands
		}
		t.Logf("after both builds served, the index events_repo_project stands: %t", index())
		if _, err := b.database.Pool.Exec(testwait.Context(t), `create index if not exists events_repo_project on events (created_at) where type = 'settings.repo_project.updated'`); err != nil || !index() {
			t.Fatalf("build the index as an older server can: %v", err)
		}
		alone, began := b.startCurrent(t, nil), time.Now()
		for index() && time.Since(began) < 180*time.Second {
			time.Sleep(20 * time.Millisecond)
		}
		for line := range strings.SplitSeq(alone.Output.String(), "\n") {
			if strings.Contains(line, "retire") {
				t.Logf("the log of that start: %s", line)
			}
		}
		if index() {
			t.Errorf("the next start of the current build left events_repo_project for %s", time.Since(began))
		}
		t.Logf("the next start of the current build dropped events_repo_project after %s", time.Since(began))
		stop(t, alone)
		zzRequireNoMissingRelation(t, "current build that dropped the index", alone)

		again := b.startPrevious(t, nil)
		waitReadyz(t, again)
		zzWrites(t, b, again, []*dispatchProcess{again}, project, "Return")
		if text := again.documentText(t, steady); failed == nil && !strings.Contains(text, fmt.Sprintf("Edit %d.", edits)) {
			t.Errorf("after the return the last edit is not in the text: %s", text)
		}
		stop(t, again)
		zzRequireNoMissingRelation(t, "earlier build after the return", again)
	})
}

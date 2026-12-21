//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// sizeSession is the session the shared agent bearer writes this file's documents as.
const sizeSession = "ses_two_builds_plan_task_size"

// sizeOpener is the opening line of a plan_task the stored text writes, its id and its size.
var sizeOpener = regexp.MustCompile(`:::plan_task\{#([^\s}]+)(?: size="([^"]*)")?\}`)

func requireSizeBuilds(t *testing.T) (*twoBuilds, *dispatchProcess, *dispatchProcess) {
	t.Helper()
	build := openPreviousBuild(t)
	previous := readManifest(t, build.path("pmdoc", "schema", "blocks.json"))
	previousSize, declared := previous.declared()["plan_task.size"]
	since, creatableSince := previousSize.numbers()
	if !declared || previous.Version < since {
		t.Skipf("the previous build (%s) at block schema %d does not read plan_task.size", shortCommit(build.commit), previous.Version)
	}
	if previous.Version >= creatableSince {
		t.Skipf("the previous build (%s) at block schema %d already creates plan_task.size (since %d)", shortCommit(build.commit), previous.Version, creatableSince)
	}
	current := readManifest(t, filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "schema", "blocks.json"))
	currentSize, declared := current.declared()["plan_task.size"]
	if _, creatableSince := currentSize.numbers(); !declared || current.Version < creatableSince {
		t.Skipf("this tree at block schema %d does not create plan_task.size", current.Version)
	}
	builds := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)
	return builds, builds.startPrevious(t, nil), builds.startCurrent(t, nil)
}

// sizeIssue creates an issue through p, as the agent's session, and answers its key.
func sizeIssue(t *testing.T, p *dispatchProcess, title string) string {
	t.Helper()
	project := uniqueProjectKey(t, "SIZE")
	p.createProject(t, project, "Plan task sizes two builds read")
	created := p.send(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": project, "title": title, "spec": "A spec.\n", "force": true,
		"actor": map[string]string{"kind": "session", "id": sizeSession},
	}), agentBearer())
	var issue struct {
		Key string `json:"key"`
	}
	if created.status != http.StatusCreated || json.Unmarshal(created.body, &issue) != nil || issue.Key == "" {
		t.Fatalf("the agent's create of the issue: %s", created)
	}
	return issue.Key
}

// sizeUpload uploads content as the issue's document name through p, as the agent's session,
// replacing the document of that name where the issue holds one (its token as the precondition).
// It answers the answer and the document's id ("" where the upload was refused).
func sizeUpload(t *testing.T, p *dispatchProcess, issue, name, content string) (httpAnswer, string) {
	t.Helper()
	owner := "/api/v1/issues/" + issue + "/artifacts"
	body := map[string]any{"name": name, "content": content, "actor": map[string]string{"kind": "session", "id": sizeSession}}
	if base := p.uploadBase(t, owner, name); base != nil {
		body["precondition"] = base
	}
	answer := p.send(t, http.MethodPost, owner, jsonBody(t, body), agentBearer())
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if answer.status == http.StatusCreated {
		_ = json.Unmarshal(answer.body, &created)
	}
	return answer, created.Artifact.ID
}

// sizeText is the text p's GET /api/v1/artifacts/{id}/text answers, failing t unless it answers
// 200.
func sizeText(t *testing.T, p *dispatchProcess, name, artifactID string) string {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", "", asUser(dispatchTestLogin))
	var text struct {
		Markdown string `json:"markdown"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &text) != nil {
		t.Fatalf("the %s's text read of the document: %s", name, answer)
	}
	return text.Markdown
}

// writtenSizes is each plan_task's minute count, by task ID ("" for none).
func writtenSizes(markdown string) map[string]string {
	sizes := map[string]string{}
	for _, opener := range sizeOpener.FindAllStringSubmatch(markdown, -1) {
		sizes[opener[1]] = strings.TrimSuffix(opener[2], "m")
	}
	return sizes
}

func requireWrittenSizes(t *testing.T, what, markdown string, want map[string]string) {
	t.Helper()
	got := writtenSizes(markdown)
	if !maps.Equal(got, want) {
		t.Errorf("%s writes plan_task sizes %v, want %v:\n%s", what, got, want, markdown)
	}
}

// listedSizes is each plan_task's size, in whole minutes as digits, that p's GET target lists,
// by the block's id ("" for none): a build that creates no size lists it as the string it wrote
// (`90m`), and a later one as the JSON number. It fails t unless the read answers 200.
func listedSizes(t *testing.T, p *dispatchProcess, name, target string) map[string]string {
	t.Helper()
	answer := p.send(t, http.MethodGet, target, "", asUser(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("the %s's read GET %s: %s", name, target, answer)
	}
	type listedBlock struct {
		ID         string `json:"id"`
		Type       string `json:"type"`
		Attributes []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"attributes"`
	}
	var blocks []listedBlock
	if err := json.Unmarshal(answer.body, &blocks); err != nil {
		var wrapped struct {
			Blocks *[]listedBlock `json:"blocks"`
		}
		if err := json.Unmarshal(answer.body, &wrapped); err != nil || wrapped.Blocks == nil {
			t.Fatalf("the %s's read GET %s lists no blocks: %s", name, target, answer)
		}
		blocks = *wrapped.Blocks
	}
	sizes := map[string]string{}
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		sizes[block.ID] = ""
		for _, attribute := range block.Attributes {
			if attribute.Name != "size" {
				continue
			}
			var written string
			if json.Unmarshal(attribute.Value, &written) != nil {
				written = string(attribute.Value)
			}
			sizes[block.ID] = strings.TrimSuffix(written, "m")
		}
	}
	return sizes
}

// requireListedSizes fails t unless p's reads that list a document's blocks, of its newest
// version and of its live document, each list want's tasks with want's minutes.
func requireListedSizes(t *testing.T, builds *twoBuilds, p *dispatchProcess, artifactID string, number int, want map[string]string) {
	t.Helper()
	name := builds.buildName(p)
	for _, target := range []string{
		"/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number) + "?blocks=true",
		"/api/v1/artifacts/" + artifactID + "/blocks",
	} {
		got := listedSizes(t, p, name, target)
		if !maps.Equal(got, want) {
			t.Errorf("the %s's GET %s lists plan_task sizes %v, want %v", name, target, got, want)
		}
	}
}

func createSizedPlan(t *testing.T, current *dispatchProcess, size string) (issue, plan string) {
	t.Helper()
	issue = sizeIssue(t, current, "Plan task sizes across builds")
	answer, plan := sizeUpload(t, current, issue, "plan.md",
		":::plan_task{#sized size=\""+size+"\"}\nSized task.\n:::\n\n:::plan_task{#unsized}\nUnsized task.\n:::\n\nNotes.\n")
	if answer.status != http.StatusCreated || plan == "" {
		t.Fatalf("the current build's upload with size %s: %s, want 201 and a document ID", size, answer)
	}
	return issue, plan
}

func requireSavedPlanSize(t *testing.T, builds *twoBuilds, current *dispatchProcess, plan, notes, size string) {
	t.Helper()
	waitForNoSettlementOwed(t, context.Background(), builds, plan)
	live := sizeText(t, current, builds.currentName(), plan)
	number, saved := latestVersionOf(t, current, plan)
	want := map[string]string{"sized": size, "unsized": ""}
	requireWrittenSizes(t, "the current build's live text after the previous build saved", live, want)
	requireWrittenSizes(t, "the current build's version text after the previous build saved", saved, want)
	if !strings.Contains(live, notes) || !strings.Contains(saved, notes) {
		t.Errorf("the current build did not read the previous build's changed notes %q in both texts:\nlive: %s\nversion: %s", notes, live, saved)
	}
	requireListedSizes(t, builds, current, plan, number, want)
}

func TestASizeThisBuildWritesSurvivesThePreviousBuildsUpload(t *testing.T) {
	t.Parallel()
	builds, previous, current := requireSizeBuilds(t)
	issue, plan := createSizedPlan(t, current, "90")
	waitForNoSettlementOwed(t, context.Background(), builds, plan)

	text := sizeText(t, previous, builds.previousName(), plan)
	minutes := map[string]string{"sized": "90", "unsized": ""}
	requireWrittenSizes(t, "the "+builds.previousName()+"'s text read", text, minutes)
	number, _ := latestVersionOf(t, previous, plan)
	requireListedSizes(t, builds, previous, plan, number, minutes)

	const notes = "Notes saved by the previous build."
	answer, id := sizeUpload(t, previous, issue, "plan.md", strings.Replace(text, "Notes.", notes, 1))
	if answer.status != http.StatusCreated || id != plan {
		t.Fatalf("the %s's replacement of plan %s: %s (document %s), want 201 and the same document", builds.previousName(), plan, answer, id)
	}
	requireSavedPlanSize(t, builds, current, plan, notes, "90")
}

func TestASizeThePreviousBuildKeepsOnEditReadsOnThisBuild(t *testing.T) {
	t.Parallel()
	builds, previous, current := requireSizeBuilds(t)
	_, plan := createSizedPlan(t, current, "120")
	waitForNoSettlementOwed(t, context.Background(), builds, plan)
	requireWrittenSizes(t, "the "+builds.previousName()+"'s text read",
		sizeText(t, previous, builds.previousName(), plan), map[string]string{"sized": "120", "unsized": ""})

	const notes = "Notes edited by the previous build."
	answer := previous.send(t, http.MethodPost, "/api/v1/artifacts/"+plan+"/edits", jsonBody(t, map[string]any{
		"actor": map[string]string{"kind": "session", "id": sizeSession},
		"ops":   []map[string]string{{"op": "replace", "find": "Notes.", "with": notes}},
	}), agentBearer())
	if answer.status != http.StatusOK {
		t.Fatalf("the %s's edit of the notes: %s, want 200", builds.previousName(), answer)
	}
	requireSavedPlanSize(t, builds, current, plan, notes, "120")
}

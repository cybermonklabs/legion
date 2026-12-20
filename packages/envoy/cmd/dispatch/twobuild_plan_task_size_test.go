//go:build twobuild

// The plan task size half of the two-build suite: a size one build writes, and what the other
// build reads and saves of it, on the database both share (twobuild_harness_test.go holds the
// harness both builds start with). A build that reads plan_task's size but cannot create it yet
// writes each size as its count followed by one `m` (size="90m"), the form a build of block schema
// version 16 stores and reads, and takes a size written in that build's grammar (45m, 2h, 1h30m).

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sizeSession is the session the shared agent bearer writes this file's documents as.
const sizeSession = "ses_two_builds_plan_task_size"

// sizeOpener is the opening line of a plan_task the stored text writes, its id and its size.
var sizeOpener = regexp.MustCompile(`:::plan_task\{#([^\s}]+)(?: size="([^"]*)")?\}`)

// requireSizeBuilds skips the row unless the previous build reads plan_task's size and this tree
// reads it without creating it, the window in which this tree writes a size in the form a build of
// version 16 stores. It answers the pair, started.
func requireSizeBuilds(t *testing.T) (*twoBuilds, *dispatchProcess, *dispatchProcess) {
	t.Helper()
	build := openPreviousBuild(t)
	previous := readManifest(t, build.path("pmdoc", "schema", "blocks.json"))
	if _, held := previous.declared()["plan_task.size"]; !held {
		t.Skipf("the previous build (%s) reads block schema version %d, which declares no plan_task size", shortCommit(build.commit), previous.Version)
	}
	current := readManifest(t, filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "schema", "blocks.json"))
	if _, creatableSince := current.declared()["plan_task.size"].numbers(); creatableSince <= current.Version {
		t.Skipf("this tree (block schema version %d) creates plan_task's size, so it writes the plain integer", current.Version)
	}
	builds := newTwoBuildsOf(t, build)
	dispatchSlots.reserve(t, 2)
	return builds, builds.startPrevious(t, nil), builds.startCurrent(t, nil)
}

// refusalWords is the words of answer's refusal ({"error": ...}), or "" for an answer that holds
// none.
func refusalWords(answer httpAnswer) string {
	var refusal struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(answer.body, &refusal)
	return refusal.Error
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

// writtenSizes is each plan_task's size as markdown writes it, by the task's id ("" for none).
func writtenSizes(markdown string) map[string]string {
	sizes := map[string]string{}
	for _, opener := range sizeOpener.FindAllStringSubmatch(markdown, -1) {
		sizes[opener[1]] = opener[2]
	}
	return sizes
}

// requireWrittenSizes fails t unless markdown writes each task of want with the size want gives it.
func requireWrittenSizes(t *testing.T, what, markdown string, want map[string]string) {
	t.Helper()
	got := writtenSizes(markdown)
	for id, size := range want {
		if got[id] != size {
			t.Errorf("%s writes task %s with size %q, want %q:\n%s", what, id, got[id], size, markdown)
		}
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
func requireListedSizes(t *testing.T, builds *twoBuilds, p *dispatchProcess, artifactID string, want map[string]string) {
	t.Helper()
	ctx := context.Background()
	var number int
	if err := builds.database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1::uuid`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the newest version of %s: %v", artifactID, err)
	}
	name := builds.buildName(p)
	for _, target := range []string{
		"/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(number) + "?blocks=true",
		"/api/v1/artifacts/" + artifactID + "/blocks",
	} {
		got := listedSizes(t, p, name, target)
		for id, minutes := range want {
			if got[id] != minutes {
				t.Errorf("the %s's GET %s lists task %s with size %q minutes, want %q (all: %v)", name, target, id, got[id], minutes, got)
			}
		}
	}
}

// newestText is the markdown of the document's newest version.
func newestText(t *testing.T, builds *twoBuilds, artifactID string) string {
	t.Helper()
	var markdown string
	if err := builds.database.Pool.QueryRow(context.Background(),
		`select markdown from artifact_versions where artifact_id = $1::uuid order by number desc limit 1`, artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read the newest version of %s: %v", artifactID, err)
	}
	return markdown
}

// sizedPlan is a plan of tasks a to d, each holding the size sizes gives it in markdown's
// spelling, none where it gives "", and a closing paragraph saying notes.
func sizedPlan(sizes map[string]string, notes string) string {
	var plan strings.Builder
	for _, id := range []string{"a", "b", "c", "d"} {
		plan.WriteString(":::plan_task{#" + id)
		if size := sizes[id]; size != "" {
			plan.WriteString(` size="` + size + `"`)
		}
		plan.WriteString("}\nTask " + id + ".\n:::\n\n")
	}
	plan.WriteString(notes + "\n")
	return plan.String()
}

// Through this tree an agent writes sizes in every way the previous build takes them: an upload of
// a new plan whose tasks spell 90m, 1h30m and 2h, a retype of a task giving it 45 minutes, and an
// insert of a task of 30m. The stored version writes each as its count followed by one `m`, the
// form a build of version 16 writes, and the previous build reads it: its text read and both reads
// that list the blocks answer 200, no 409 DOC_SCHEMA, with each size's minutes. The previous build
// then saves the text it read with another paragraph changed, 201.
//
// Negative control: a tree that reads size but cannot create it, and writes it only as its store's
// manifest allows, with no write in the version-16 build's grammar, refuses the upload, 400
// INVALID_MARKDOWN: its parse takes no size spelled 1h30m or 2h, and its check no first size.
func TestASizeThisBuildWritesReadsOnThePreviousBuild(t *testing.T) {
	t.Parallel()
	builds, previous, current := requireSizeBuilds(t)
	issue := sizeIssue(t, current, "Sizes this tree writes")

	uploaded, plan := sizeUpload(t, current, issue, "plan.md", sizedPlan(map[string]string{"a": "90m", "b": "1h30m", "c": "2h"}, "Notes."))
	if uploaded.status != http.StatusCreated {
		t.Fatalf("the %s's upload of a plan whose tasks spell 90m, 1h30m and 2h: %s, want 201", builds.currentName(), uploaded)
	}
	edit := func(what string, op map[string]any) {
		t.Helper()
		answer := current.send(t, http.MethodPost, "/api/v1/artifacts/"+plan+"/edits", jsonBody(t, map[string]any{
			"actor": map[string]string{"kind": "session", "id": sizeSession}, "ops": []map[string]any{op},
		}), agentBearer())
		if answer.status != http.StatusOK {
			t.Fatalf("the %s's edit %s: %s, want 200", builds.currentName(), what, answer)
		}
	}
	edit("retyping task d with size 45", map[string]any{"op": "retype", "block": "d", "type": "plan_task", "attributes": map[string]any{"size": 45}})
	edit("inserting task e of size 30m", map[string]any{"op": "insert", "after": "end", "markdown": ":::plan_task{#e size=\"30m\"}\nTask e.\n:::\n"})
	waitForNoSettlementOwed(t, context.Background(), builds, plan)

	written := map[string]string{"a": "90m", "b": "90m", "c": "120m", "d": "45m", "e": "30m"}
	minutes := map[string]string{"a": "90", "b": "90", "c": "120", "d": "45", "e": "30"}
	requireWrittenSizes(t, "the newest stored version", newestText(t, builds, plan), written)
	text := sizeText(t, previous, builds.previousName(), plan)
	requireWrittenSizes(t, "the "+builds.previousName()+"'s text read", text, written)
	requireListedSizes(t, builds, previous, plan, minutes)

	saved, _ := sizeUpload(t, previous, issue, "plan.md", strings.Replace(text, "Notes.", "More notes.", 1))
	if saved.status != http.StatusCreated {
		t.Fatalf("the %s's upload of the text it read, another paragraph changed: %s, want 201", builds.previousName(), saved)
	}
}

// previousPageSetsSize opens a page of the previous build on the previous build's socket for the
// document, with the page parameters that build's web app sends (documentSides), once its copy
// renders want, and sets the size of the top-level plan_task id to minutes, as a person's edit in
// that page does. The room takes a browser's update with no element check, on every build, so this
// is how a first size reaches a document while the store creates none.
func previousPageSetsSize(t *testing.T, builds *twoBuilds, artifactID, want, id string, minutes float64) {
	t.Helper()
	page := builds.documentSides(t)[0].page
	address := "ws://127.0.0.1:" + strconv.Itoa(builds.previous().port) + "/ws/doc/" + artifactID + "?" + page.query.Encode()
	editor := docstest.Dial(t, address, http.Header{"X-Dispatch-User": {dispatchTestLogin}}, artifactID, crdt.New())
	if scope, err := editor.AwaitAuthentication(t, page.token); err != nil || scope != writableScope {
		t.Fatalf("the %s's page on its own socket: scope %q, %v; want %q", builds.previousName(), scope, err, writableScope)
	}
	if err := editor.AwaitText(t, markdown, want); err != nil {
		t.Fatal(err)
	}
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	found := false
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		for _, child := range fragment.Children() {
			if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == "plan_task" {
				if value, _ := element.GetAttributeValue(pmdoc.BlockIDAttr); value == id {
					element.SetAttributeValue(txn, "size", minutes)
					found = true
					return
				}
			}
		}
	}); err != nil || !found {
		t.Fatalf("the %s's page setting task %s's size: %v (task found %t)", builds.previousName(), id, err, found)
	}
}

// The previous build cannot give a size to a document that holds none once this tree's migrations
// have made the store create size from 19: its own check refuses the first size of a document
// (refuseUncreatable), 400 INVALID_MARKDOWN. That is the cost this tree cannot remove, and the row
// checks it first, for a previous build whose own manifest creates size. A page of the previous
// build then gives task a of a plan this tree wrote with no size 30 minutes, as a person does, and
// the previous build uploads the plan with task a spelled 1h30m and task b 90m, which it takes,
// since the document now holds a size; its text read writes both as 90m. This tree reads the
// document: its text read writes both as 90m and both reads that list the blocks give each 90
// minutes. Then this tree takes, 201, each upload a client of the previous build makes of that
// text: the text as read with another paragraph changed; the text with task a spelled 1h30m again,
// as its writer spelled it; the text giving task c 45m and changing task b to 2h; and the text as a
// new document. Each stored version writes every size as its count followed by one `m`, which the
// previous build reads back.
//
// A previous build whose own manifest does not create size yet writes a size only as its code
// does: one with the bridge this tree carries takes the spelling 1h30m, and one without it, such as
// a release cut after size was declared and before the bridge, refuses it, so it writes no size
// this tree could read. The row asks that build's markdown round trip (POST
// /api/v2/markdown-round-trips) about a plan whose task spells 1h30m, which reads no row of the
// store, and skips, saying so, only where it is refused 400 INVALID_MARKDOWN naming attribute
// "size"; any other answer but 200 fails the row.
//
// Negative control: a tree that reads size but cannot create it, and writes it only as its store's
// manifest allows, with no write in the version-16 build's grammar, takes only the first upload,
// and refuses the other three, 400 INVALID_MARKDOWN.
func TestASizeThePreviousBuildWritesReadsAndSavesOnThisBuild(t *testing.T) {
	t.Parallel()
	builds, previous, current := requireSizeBuilds(t)
	previousManifest := readManifest(t, builds.build.path("pmdoc", "schema", "blocks.json"))
	_, creatableSince := previousManifest.declared()["plan_task.size"].numbers()
	if creatableSince > previousManifest.Version {
		probe := previous.send(t, http.MethodPost, "/api/v2/markdown-round-trips",
			jsonBody(t, map[string]any{"markdown": sizedPlan(map[string]string{"a": "1h30m"}, "Notes.")}), asUser(dispatchTestLogin))
		switch {
		case probe.status == http.StatusOK:
			t.Logf("the %s's manifest (version %d) creates size only from %d, and its round trip takes a size spelled 1h30m, so it writes sizes in the version-16 build's grammar; no refusal of a first size to check",
				builds.previousName(), previousManifest.Version, creatableSince)
		case probe.status == http.StatusBadRequest && probe.code() == "INVALID_MARKDOWN" && strings.Contains(refusalWords(probe), `attribute "size"`):
			t.Skipf("the %s's manifest (version %d) creates size only from %d, and its round trip refuses a size spelled 1h30m (%s): it writes no size in the grammar of the build that stored the `m` form, so it has no write of a size for this tree to read",
				builds.previousName(), previousManifest.Version, creatableSince, probe)
		default:
			t.Fatalf("the %s's round trip of a plan whose task spells 1h30m: %s, want 200 or 400 INVALID_MARKDOWN naming attribute \"size\"", builds.previousName(), probe)
		}
	}
	issue := sizeIssue(t, current, "Sizes the previous build writes")

	if creatableSince <= previousManifest.Version {
		first, _ := sizeUpload(t, previous, issue, "first.md", sizedPlan(map[string]string{"a": "90m"}, "Notes."))
		if first.status != http.StatusBadRequest || first.code() != "INVALID_MARKDOWN" || !strings.Contains(refusalWords(first), `reads attribute "size" of typed block "plan_task" but cannot write it yet`) {
			t.Errorf("the %s's upload of a new document whose task a spells 90m, on the store this tree migrated: %s; want 400 INVALID_MARKDOWN, the first size of a document refused", builds.previousName(), first)
		} else {
			t.Logf("leftover: the %s refuses the first size of a new document on the store this tree migrated: %s", builds.previousName(), first)
		}
	}

	seeded, plan := sizeUpload(t, current, issue, "plan.md", sizedPlan(nil, "Notes."))
	if seeded.status != http.StatusCreated {
		t.Fatalf("the %s's upload of a plan with no size: %s, want 201", builds.currentName(), seeded)
	}
	waitForNoSettlementOwed(t, context.Background(), builds, plan)
	previousPageSetsSize(t, builds, plan, newestText(t, builds, plan), "a", 30)
	testwait.Until(t, "a version holding the size the "+builds.previousName()+"'s page set", func() (string, bool) {
		stored := newestText(t, builds, plan)
		return stored, writtenSizes(stored)["a"] == "30m"
	})
	waitForNoSettlementOwed(t, context.Background(), builds, plan)

	uploaded, _ := sizeUpload(t, previous, issue, "plan.md", sizedPlan(map[string]string{"a": "1h30m", "b": "90m"}, "Notes."))
	if uploaded.status != http.StatusCreated {
		t.Fatalf("the %s's upload of the plan with tasks spelling 1h30m and 90m: %s, want 201", builds.previousName(), uploaded)
	}
	waitForNoSettlementOwed(t, context.Background(), builds, plan)
	read := sizeText(t, previous, builds.previousName(), plan)
	requireWrittenSizes(t, "the "+builds.previousName()+"'s text read", read, map[string]string{"a": "90m", "b": "90m", "c": ""})

	requireWrittenSizes(t, "the "+builds.currentName()+"'s text read", sizeText(t, current, builds.currentName(), plan), map[string]string{"a": "90m", "b": "90m", "c": ""})
	requireListedSizes(t, builds, current, plan, map[string]string{"a": "90", "b": "90", "c": ""})

	for _, save := range []struct {
		what, name, content string
		written             map[string]string
	}{
		{"the text as read, another paragraph changed", "plan.md",
			strings.Replace(read, "Notes.", "Notes, saved.", 1), map[string]string{"a": "90m", "b": "90m", "c": ""}},
		{"the text with task a spelled 1h30m", "plan.md",
			strings.Replace(strings.Replace(read, `{#a size="90m"}`, `{#a size="1h30m"}`, 1), "Notes.", "Notes, respelled.", 1), map[string]string{"a": "90m", "b": "90m", "c": ""}},
		{"the text giving task c 45m and changing task b to 2h", "plan.md",
			strings.NewReplacer(`{#b size="90m"}`, `{#b size="2h"}`, "{#c}", `{#c size="45m"}`).Replace(read), map[string]string{"a": "90m", "b": "120m", "c": "45m"}},
		{"the text as a new document", "copy.md", read, map[string]string{"a": "90m", "b": "90m", "c": ""}},
	} {
		answer, document := sizeUpload(t, current, issue, save.name, save.content)
		if answer.status != http.StatusCreated {
			t.Errorf("the %s's upload of %s: %s, want 201", builds.currentName(), save.what, answer)
			continue
		}
		waitForNoSettlementOwed(t, context.Background(), builds, document)
		requireWrittenSizes(t, "the version "+save.what+" stored", newestText(t, builds, document), save.written)
		requireWrittenSizes(t, "the "+builds.previousName()+"'s text read after "+save.what, sizeText(t, previous, builds.previousName(), document), save.written)
	}
}

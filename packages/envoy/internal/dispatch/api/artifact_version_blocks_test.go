package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// versionBlocksAnswer is what a version read with ?blocks=true answers, as a reader of the plan
// at a version reads it: the version's markdown and the blocks whose byte ranges index it.
type versionBlocksAnswer struct {
	Markdown string                 `json:"markdown"`
	Number   int                    `json:"number"`
	SHA256   *string                `json:"sha256"`
	Size     *int                   `json:"size"`
	Blocks   *[]model.ArtifactBlock `json:"blocks"`
}

// A version read with ?blocks=true carries the blocks of that version's own text, not the live
// document's: each typed block under the id its opening line writes, with its attributes and the
// byte range of its rendering in the markdown the same answer carries. Two versions of a plan
// task therefore compare by the id of its block, the comparison a plan's later version rests on.
func TestAVersionReadCarriesThatVersionsBlocks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)

	plan := createIssueDocument(t, handler, issue.Key, "plan.md", ":::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n:::\n")
	editToVersion(t, handler, plan.ID, 2, map[string]any{
		"op": "replace", "find": "Do the change.", "with": ":::plan_task{#a steps=\"planner implementer\"}\nDo it again.\n:::",
	})
	v1 := readVersionBlocks(t, handler, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true")
	v2 := readVersionBlocks(t, handler, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true")
	assertPlanTask(t, v1, "a", "implementer reviewer", "Do the change.")
	assertPlanTask(t, v2, "a", "planner implementer", "Do it again.")
	bySlug := readVersionBlocks(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts/plan-md/versions/1?blocks=true")
	assertPlanTask(t, bySlug, "a", "implementer reviewer", "Do the change.")
	// Only the typed block is listed: the paragraph inside it writes no id into the stored text, so
	// its id is named from the version's text and its place, and moves with any other change of it.
	for _, answer := range []versionBlocksAnswer{v1, v2} {
		if len(*answer.Blocks) != 1 {
			t.Fatalf("version %d lists %+v, want its one plan task alone", answer.Number, *answer.Blocks)
		}
	}

	// A plan task written with no id gets one when it is first stored, and keeps it in each later
	// version: the stored markdown names it, so every read of every version finds the same one.
	unnamed := createIssueDocument(t, handler, issue.Key, "unnamed.md", ":::plan_task{steps=\"implementer\"}\nX\n:::\n")
	first := readVersionBlocks(t, handler, "/api/v1/artifacts/"+unnamed.ID+"/versions/1?blocks=true")
	minted := onlyBlock(t, first, "plan_task").ID
	if minted == "" {
		t.Fatalf("version 1 of a plan task written with no id lists it with none: %+v", first)
	}
	if again := onlyBlock(t, readVersionBlocks(t, handler, "/api/v1/artifacts/"+unnamed.ID+"/versions/1?blocks=true"), "plan_task").ID; again != minted {
		t.Fatalf("version 1 read twice names its plan task %q, then %q", minted, again)
	}
	editToVersion(t, handler, unnamed.ID, 2, map[string]any{
		"op": "retype", "block": minted, "type": "plan_task", "attributes": map[string]any{"steps": "implementer reviewer"},
	})
	second := readVersionBlocks(t, handler, "/api/v1/artifacts/"+unnamed.ID+"/versions/2?blocks=true")
	if got := onlyBlock(t, second, "plan_task").ID; got != minted {
		t.Fatalf("a task block changed its id between versions: %q in version 1, %q in version 2\nversion 2's markdown: %q", minted, got, second.Markdown)
	}
	assertPlanTask(t, first, minted, "implementer", "X")
	assertPlanTask(t, second, minted, "implementer reviewer", "X")

	// Control: a read that asks for no blocks has no "blocks" key, whatever else it sends, and the
	// live text's blocks are version 2's, so the version reads above did not read the live tree.
	for _, query := range []string{"", "?blocks=false", "?blocks=1", "?blocks="} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1"+query, nil, "alice")
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"blocks"`) {
			t.Fatalf("GET version 1%s: status=%d body=%s, want the version with no blocks key", query, response.Code, response.Body.String())
		}
	}
	live := decodeBody[versionBlocksAnswer](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/text?blocks=true", nil, "alice"))
	assertPlanTask(t, live, "a", "planner implementer", "Do it again.")
}

// A version written by a build that creates merges lists the attribute when this build reads it.
//
//nolint:paralleltest // the writer installs a process-wide manifest at the version that creates merges.
func TestAVersionReadListsATaskThatMerges(t *testing.T) {
	merges, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "merges"}.Versions()
	if !declared {
		t.Fatal("this build's manifest does not declare plan_task's merges")
	}
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	next, err := pmdoc.ManifestAsOfForTest(merges.CreatableSince)
	if err != nil {
		t.Fatalf("build the manifest at version %d: %v", merges.CreatableSince, err)
	}
	restore, err := pmdoc.UseManifestForTest(next)
	if err != nil {
		t.Fatalf("install the manifest at version %d: %v", merges.CreatableSince, err)
	}
	testcleanup.Add(t, restore)
	writer, stopWriter := versionBlocksProcess(t, database)
	issue := createArtifactIssue(t, writer)
	plan := createIssueDocument(t, writer, issue.Key, "plan.md", ":::plan_task{#b merges=\"true\" steps=\"implementer reviewer\"}\nDo the change.\n:::\n")
	stopWriter()
	restore()

	reader, _ := versionBlocksProcess(t, database)
	version := readVersionBlocks(t, reader, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true")
	block := onlyBlock(t, version, "plan_task")
	if block.ID != "b" {
		t.Fatalf("version 1 lists task %q, want b", block.ID)
	}
	if !slices.ContainsFunc(block.Attributes, func(attribute model.BlockAttributeValue) bool {
		return attribute.Name == "merges" && attribute.Value == "true"
	}) {
		t.Fatalf("version 1 lists task b with attributes %+v, want merges=\"true\"", block.Attributes)
	}
}

// The blocks of a version index the markdown its answer carries. A version an earlier renderer
// stored can render otherwise today; its answer then carries the rendering the blocks were read
// from, and the digest and size of that text, so a reader slicing the markdown at a block's range
// reads that block.
func TestAVersionsBlocksIndexTheMarkdownItsAnswerCarries(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", "Intro.\n\n:::plan_task{#a steps=\"implementer\"}\nBody.\n:::\n")
	// The stored text as a renderer that kept the blank lines between blocks would have written it.
	stored := "Intro.\n\n\n\n:::plan_task{#a steps=\"implementer\"}\nBody.\n:::\n"
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, plan.ID, stored); err != nil {
		t.Fatalf("store version 1's older rendering: %v", err)
	}
	plain := decodeBody[versionBlocksAnswer](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1", nil, "alice"))
	if plain.Markdown != stored {
		t.Fatalf("version 1 without blocks = %q, want the stored %q", plain.Markdown, stored)
	}
	answer := readVersionBlocks(t, handler, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true")
	if answer.Markdown == stored {
		t.Fatalf("version 1 with blocks answers the stored %q, which no block indexes", stored)
	}
	assertPlanTask(t, answer, "a", "implementer", "Body.")
	digest := sha256.Sum256([]byte(answer.Markdown))
	if answer.SHA256 == nil || *answer.SHA256 != hex.EncodeToString(digest[:]) || answer.Size == nil || *answer.Size != len(answer.Markdown) {
		t.Fatalf("version 1 with blocks: sha256=%v size=%v, want those of the markdown it carries (%q)", answer.SHA256, answer.Size, answer.Markdown)
	}
}

// A plan document can define a role with a plan_role block, and a version read lists it beside the
// plan's tasks: the role's name as the block's id, its type and model as its attributes, and a
// byte range whose markdown holds its body, the role's prompt, headings and lists included. This
// build reads plan_role from version 13 and creates it (pmdoc/schema/blocks.json), so it takes the
// upload and the read is proved on the version it wrote. The build before the one that creates it
// reads the same block and refuses that upload: 400 INVALID_MARKDOWN, saying it cannot write it
// yet.
//
//nolint:paralleltest // the build before the raise installs a process-wide manifest.
func TestAVersionReadListsAPlanRoleWithItsAttributes(t *testing.T) {
	const role = ":::plan_role{#prober type=\"testing\" model=\"listed-model\"}\n# Prober\n\nProbe the change.\n\n- one\n- two\n:::\n"
	const planText = role + "\n:::plan_task{#a steps=\"implementer prober\"}\nDo it.\n:::\n"
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	handler, stop := versionBlocksProcess(t, database)
	issue := createArtifactIssue(t, handler)
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", planText)
	answer := readVersionBlocks(t, handler, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true")
	assertPlanTask(t, answer, "a", "implementer prober", "Do it.")
	listed := onlyBlock(t, answer, "plan_role")
	if listed.ID != "prober" {
		t.Fatalf("version 1 lists the plan_role %q, want prober (markdown %q)", listed.ID, answer.Markdown)
	}
	if attributes := blockAttributes(listed); attributes["type"] != "testing" || attributes["model"] != "listed-model" {
		t.Fatalf("the plan_role prober carries attributes %+v, want type testing and model listed-model", listed.Attributes)
	}
	if listed.From < 0 || listed.To > len(answer.Markdown) || listed.To < listed.From {
		t.Fatalf("the plan_role %+v does not index the markdown it came with (%q)", listed, answer.Markdown)
	}
	rendering := answer.Markdown[listed.From:listed.To]
	if !strings.HasPrefix(rendering, ":::plan_role{") || !strings.Contains(rendering, "# Prober") || !strings.Contains(rendering, "- two") || !strings.HasSuffix(rendering, ":::") {
		t.Fatalf("the plan_role prober spans %q, want its opening line, its prompt with its heading and its list, and its closing fence", rendering)
	}
	stop()

	before := theBuildBefore(t, database, pmdoc.Element{Kind: pmdoc.TypedBlockElement, Name: "plan_role"})
	refused := postUpload(t, before, issue.Key, map[string]any{"name": "role.md", "content": planText})
	expectRefusal(t, "the upload of a plan that defines a role, at the build before the one that creates it", refused,
		http.StatusBadRequest, "INVALID_MARKDOWN", `this Dispatch build reads typed block "plan_role" but cannot write it yet`)
}

// createIssueDocument uploads a markdown document onto an issue as version 1.
func createIssueDocument(t *testing.T, handler http.Handler, issueKey, name, content string) model.Artifact {
	t.Helper()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{
		"name": name, "content": content,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", name, created.Code, created.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
}

// editToVersion applies one edit operation to a document and requires that it wrote version.
func editToVersion(t *testing.T, handler http.Handler, artifactID string, version int, op map[string]any) {
	t.Helper()
	if edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]any{op},
	}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit %+v: status=%d body=%s", op, edited.Code, edited.Body.String())
	}
	written := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(version), nil, "alice")
	if written.Code != http.StatusOK {
		t.Fatalf("the edit %+v wrote no version %d: status=%d body=%s", op, version, written.Code, written.Body.String())
	}
}

// readVersionBlocks reads a version with its blocks and requires the key.
func readVersionBlocks(t *testing.T, handler http.Handler, target string) versionBlocksAnswer {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	answer := decodeBody[versionBlocksAnswer](t, response)
	if answer.Blocks == nil {
		t.Fatalf("GET %s answers no blocks key: %s", target, response.Body.String())
	}
	return answer
}

// onlyBlock is the one block of type typ an answer lists.
func onlyBlock(t *testing.T, answer versionBlocksAnswer, typ string) model.ArtifactBlock {
	t.Helper()
	var found []model.ArtifactBlock
	for _, block := range *answer.Blocks {
		if block.Type == typ {
			found = append(found, block)
		}
	}
	if len(found) != 1 {
		t.Fatalf("blocks %+v hold %d %s blocks, want one (markdown %q)", *answer.Blocks, len(found), typ, answer.Markdown)
	}
	return found[0]
}

// blockAttributes is the value of each attribute block carries, by the attribute's name.
func blockAttributes(block model.ArtifactBlock) map[string]string {
	attributes := make(map[string]string, len(block.Attributes))
	for _, attribute := range block.Attributes {
		attributes[attribute.Name] = attribute.Value
	}
	return attributes
}

// assertPlanTask requires the answer to list the plan_task block id with that steps attribute,
// its range to be its rendering in the answer's markdown (the opening line, the body, the closing
// fence), and its body to be body.
func assertPlanTask(t *testing.T, answer versionBlocksAnswer, id, steps, body string) {
	t.Helper()
	for _, block := range *answer.Blocks {
		if block.ID != id {
			continue
		}
		if block.Type != "plan_task" {
			t.Fatalf("block %s is a %s, want a plan_task", id, block.Type)
		}
		if blockAttributes(block)["steps"] != steps {
			t.Fatalf("block %s carries attributes %+v, want steps %q", id, block.Attributes, steps)
		}
		if block.From < 0 || block.To > len(answer.Markdown) || block.To < block.From {
			t.Fatalf("block %+v does not index the markdown it came with (%q)", block, answer.Markdown)
		}
		rendering := answer.Markdown[block.From:block.To]
		opening, rest, cut := strings.Cut(rendering, "\n")
		closing := strings.LastIndex(rest, "\n")
		if !cut || !strings.HasPrefix(opening, ":::plan_task{") || closing < 0 || rest[closing+1:] != ":::" {
			t.Fatalf("block %s spans %q, want its opening line, its body and its closing fence", id, rendering)
		}
		if got := rest[:closing]; got != body {
			t.Fatalf("block %s's body = %q, want %q", id, got, body)
		}
		return
	}
	t.Fatalf("no block %s among %+v (markdown %q)", id, *answer.Blocks, answer.Markdown)
}

// GET /api/v2/artifacts/{id}/versions/{number} carries the blocks of that version's own text with
// include=blocks, the form the parent's R1.9 gives an object's other forms, as GET /api/v1's
// ?blocks=true carries them (dispatch://INFRA-4071/spec R10: a behaviour of a route holds on
// /api/v2 too). A read that names no include carries no blocks key, and /api/v2 refuses the
// /api/v1 spelling, blocks=true, as a query key it does not declare.
func TestAV2VersionReadCarriesThatVersionsBlocksWithIncludeBlocks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", ":::plan_task{#a steps=\"implementer reviewer\"}\nDo the change.\n:::\n")
	editToVersion(t, handler, plan.ID, 2, map[string]any{
		"op": "replace", "find": "Do the change.", "with": ":::plan_task{#a steps=\"planner implementer\"}\nDo it again.\n:::",
	})
	v1 := readVersionBlocks(t, handler, "/api/v2/artifacts/"+plan.ID+"/versions/1?include=blocks")
	v2 := readVersionBlocks(t, handler, "/api/v2/artifacts/"+plan.ID+"/versions/2?include=blocks")
	assertPlanTask(t, v1, "a", "implementer reviewer", "Do the change.")
	assertPlanTask(t, v2, "a", "planner implementer", "Do it again.")
	if v1.SHA256 == nil || v1.Size == nil || *v1.Size != len(v1.Markdown) {
		t.Fatalf("version 1 read with include=blocks answers sha256 %v and size %v for %d bytes of markdown", v1.SHA256, v1.Size, len(v1.Markdown))
	}
	plain := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1", nil, "alice")
	if plain.Code != http.StatusOK || strings.Contains(plain.Body.String(), `"blocks"`) {
		t.Fatalf("GET /api/v2 version 1 with no include: status=%d body=%s, want the version with no blocks key", plain.Code, plain.Body.String())
	}
	spelledAsV1 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	if code := responseCode(t, spelledAsV1); spelledAsV1.Code != http.StatusBadRequest || code != "QUERY_KEY_UNKNOWN" {
		t.Fatalf("GET /api/v2 version 1?blocks=true: status=%d code=%s, want 400 QUERY_KEY_UNKNOWN", spelledAsV1.Code, code)
	}
}

func TestSelectedPlanBlockIDsUseStoredHistory(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	const tasks = ":::plan_task{#steady steps=\"tester\"}\nReview this change.\n:::\n\n" +
		":::plan_task{#retyped steps=\"tester\"}\nTest this change.\n:::\n"
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", tasks)
	retyped := strings.Replace(tasks, `plan_task{#retyped steps="tester"}`, "requirement{#retyped}", 1)
	// Leave these versions out of the graph index, and leave version 5 out of storage entirely.
	seedExec(t, database, "unindexed plan history with a gap", `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1, 2, $2), ($1, 3, $3), ($1, 4, $4), ($1, 6, $4)
	`, plan.ID, strings.Replace(tasks, "Review this change.", "Review the new diff.", 1), retyped, tasks)

	for _, test := range []struct {
		path, steady, retyped string
	}{
		{"/api/v1/artifacts/%s/versions/2?blocks=true&task-identities=true", "@1", "@1"},
		{"/api/v1/artifacts/%s/versions/3?blocks=true&task-identities=true", "@1", ""},
		{"/api/v1/artifacts/%s/versions/4?blocks=true&task-identities=true", "@1", "@4"},
		{"/api/v2/artifacts/%s/versions/6?include=blocks&task-identities=true", "@6", "@6"},
		{"/api/v1/artifacts/%s/versions/4?blocks=true", "", ""},
	} {
		target := fmt.Sprintf(test.path, plan.ID)
		answer := readVersionBlocks(t, handler, target)
		got := make(map[string]string, len(*answer.Blocks))
		for _, block := range *answer.Blocks {
			got[block.ID] = block.BlockID
		}
		want := map[string]string{"steady": "", "retyped": ""}
		if test.steady != "" {
			want["steady"] = plan.RefKey + "#steady" + test.steady
		}
		if test.retyped != "" {
			want["retyped"] = plan.RefKey + "#retyped" + test.retyped
		}
		if !maps.Equal(got, want) {
			t.Errorf("GET %s: block IDs %v, want %v", target, got, want)
		}
	}
}

// versionBlocksFixtures holds, from this package's directory, the answers
// TestAVersionsBlocksCarryTheParentOfATaskBlock, TestAVersionsBlocksCarryTheOwnerOfATaskBlock and
// TestAVersionReadListsRequirementsAndChecksThatHoldAList commit, which -update (updateFixtures)
// rewrites: a version read that lists each task block's parent, an older build's refusal of it, a
// version read that lists a task block's owner beside the parents of its parts, version reads that
// list requirements and checks holding a list, and an older build's refusal of one. The daemon's
// tests read them through its real Dispatch client: client_plan_test.go in
// packages/daemon/internal/dispatch, servedVersion in packages/daemon/internal/api/plan_test.go,
// and the tests of the gate basis and of the re-parent read.
var versionBlocksFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks")

// manifestAsOf is the embedded manifest as the build at version reads it
// (pmdoc.ManifestAsOfForTest), failing t where it cannot be built.
func manifestAsOf(t *testing.T, version int) []byte {
	t.Helper()
	manifest, err := pmdoc.ManifestAsOfForTest(version)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

// theBuildBefore is one Dispatch process on database whose manifest is this build's as of the
// version before the one that creates element (pmdoc.ManifestAsOfForTest): the build that reads
// element and creates it not yet, so it refuses a write that brings it into a document holding none
// of it, or, for a `minutes` attribute, writes it as the version-16 build that stored its `m` form
// does. The manifest is the process's, so a test that calls it is not parallel, and it stops the
// process it had (versionBlocksProcess's stop) first, since nothing may read the manifest while
// another is installed.
func theBuildBefore(t *testing.T, database *store.Store, element pmdoc.Element) http.Handler {
	t.Helper()
	versions, declared := element.Versions()
	if !declared {
		t.Fatalf("this build's manifest does not declare %s", element)
	}
	restore, err := pmdoc.UseManifestForTest(manifestAsOf(t, versions.CreatableSince-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", versions.CreatableSince-1, err)
	}
	testcleanup.Add(t, restore)
	handler, _ := versionBlocksProcess(t, database)
	return handler
}

// A plan's task blocks stand under their task by parent, which one release reads and the next one
// creates. N is the version that first reads parent, read off the manifest, and each build here is
// the embedded manifest as of its version (pmdoc.ManifestAsOfForTest), so the test holds whether
// this build is N or later. Three Dispatch processes share one database, one after another, each
// with a document service of its own, so no service runs while another manifest is installed:
// pmdoc's readers do not lock the manifest. The build at N+1 writes plan.md of ACME-1, default and
// t1, t2 and t3 under it. The build at N reads that version and lists each task block with its
// parent. It writes a later version of the plan, a fourth block under default included, since the
// plan holds parent already. It refuses a version that puts parent into a plan that holds none,
// and writes no version of that plan. The build at N-1, whose manifest declares no parent, answers
// the plan's version 409 DOC_NEWER_CONTENT: the version declares schema version N, the one that
// reads parent, and that build refuses the declaration before it parses the version
// (pmdoc.AdmitDeclared), naming parent, the attribute it does not know, and then the declaration
// and the version it reads. The test changes the manifest, a package variable, so it stays serial.
//
//nolint:paralleltest // it changes pmdoc's schema manifest, a package variable, for the whole process.
func TestAVersionsBlocksCarryTheParentOfATaskBlock(t *testing.T) {
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	const parent = "dispatch://ACME-1/artifact/plan-md#b-default"
	under := func(id, text string) string {
		return ":::plan_task{#" + id + " parent=\"" + parent + "\"}\n" + text + "\n:::\n"
	}
	planText := ":::plan_task{#default}\nShip the parser.\n:::\n\n" + under("t1", "Read the grammar.") + "\n" +
		under("t2", "Write the parser.") + "\n" + under("t3", "Test the parser.")
	placed := map[string]string{"default": "", "t1": parent, "t2": parent, "t3": parent}
	versions, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "parent"}.Versions()
	if !declared || versions.CreatableSince != versions.Since+1 {
		t.Fatalf("plan_task.parent = %+v, %t; want it declared, created one version after it is read", versions, declared)
	}
	n := versions.Since

	restoreNewer, err := pmdoc.UseManifestForTest(manifestAsOf(t, n+1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n+1, err)
	}
	testcleanup.Add(t, restoreNewer)
	newer, stopNewer := versionBlocksProcess(t, database)
	if created := dispatchRequest(t, newer, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", created.Code, created.Body.String())
	}
	filed := dispatchRequest(t, newer, http.MethodPost, "/api/v1/issues", map[string]string{"project": "ACME", "title": "A plan under its task"}, "alice")
	if filed.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", filed.Code, filed.Body.String())
	}
	issue := decodeBody[model.Issue](t, filed)
	if issue.Key != "ACME-1" {
		t.Fatalf("the issue is %s, want ACME-1, which the plan's parents name", issue.Key)
	}
	plan := createIssueDocument(t, newer, issue.Key, "plan.md", planText)
	stopNewer()
	restoreNewer()

	restoreCurrent, err := pmdoc.UseManifestForTest(manifestAsOf(t, n))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n, err)
	}
	testcleanup.Add(t, restoreCurrent)
	current, stopCurrent := versionBlocksProcess(t, database)
	read := dispatchRequest(t, current, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("this build reading version 1 of the plan the newer build wrote: status=%d body=%s", read.Code, read.Body.String())
	}
	requireTaskAttribute(t, "version 1, read by this build", decodeBody[versionBlocksAnswer](t, read), "parent", pmdoc.BlockAttributeBlockList, placed)
	uploadIssueDocument(t, current, issue.Key, "plan.md", planText+"\n"+under("t4", "Ship it."))
	placed["t4"] = parent
	requireTaskAttribute(t, "version 2, which this build wrote beside them", readVersionBlocks(t, current, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true"), "parent", pmdoc.BlockAttributeBlockList, placed)

	const notesText = ":::plan_task{#n1}\nNote it.\n:::\n"
	notes := createIssueDocument(t, current, issue.Key, "notes.md", notesText)
	artifacts := "/api/v1/issues/" + issue.Key + "/artifacts"
	refused := dispatchRequest(t, current, http.MethodPost, artifacts, map[string]any{
		"name":         "notes.md",
		"content":      notesText + "\n:::plan_task{#n2 parent=\"dispatch://ACME-1/artifact/notes-md#b-n1\"}\nUnder it.\n:::\n",
		"precondition": uploadBaseNamed(t, current, artifacts, "notes.md"),
	}, "alice")
	expectRefusal(t, "this build putting parent into a plan that holds none", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		`this Dispatch build reads attribute "parent" of typed block "plan_task" but cannot write it yet`)
	if second := dispatchRequest(t, current, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/versions/2", nil, "alice"); second.Code != http.StatusNotFound {
		t.Fatalf("the refused write left version 2 of the plan that holds no parent: status=%d body=%s", second.Code, second.Body.String())
	}
	stopCurrent()
	restoreCurrent()

	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, n-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n-1, err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	newerContent := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	expectRefusal(t, "a build of the release before reading version 1 of the plan", newerContent, http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "parent"; the version declares schema version %d, and this build reads schema version %d and below`, n, n-1))

	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-parent.json", read.Body.Bytes(), sameVersionRead)
	requireCommittedFixture(t, versionBlocksFixtures, "older-build-newer-content.json", newerContent.Body.Bytes(), func(fixture, answer []byte) bool {
		var held, served any
		return json.Unmarshal(fixture, &held) == nil && json.Unmarshal(answer, &served) == nil && reflect.DeepEqual(held, served)
	})
}

// A task names the role of its sub-owner in owner, which one release reads and the next one
// creates, and each part of that task stands under it by parent. N is the version that first reads
// owner, read off the manifest, and each build here is the embedded manifest as of its version
// (pmdoc.ManifestAsOfForTest), so the test holds whether this build is N or later. Three Dispatch
// processes share one database, one after another, as in
// TestAVersionsBlocksCarryTheParentOfATaskBlock. The build at N+1 writes plan.md of ACME-1: task f,
// whose owner is architect, and f1 and f2 under it. The build at N reads that version and lists f
// with its owner, a string, and f1 and f2 with their parent. It writes a later version of the plan,
// a task g with an owner of its own included, since the plan holds owner already. It refuses a
// version that puts owner into a plan that holds none, and writes no version of that plan. The
// build at N-1, whose manifest declares no owner, answers the plan's version 409
// DOC_NEWER_CONTENT: the version declares schema version N, the one that reads owner, and that
// build refuses the declaration before it parses the version (pmdoc.AdmitDeclared), naming owner,
// the attribute it does not know, and then the declaration and the version it reads. The test
// changes the manifest, a package variable, so it stays serial.
//
//nolint:paralleltest // it changes pmdoc's schema manifest, a package variable, for the whole process.
func TestAVersionsBlocksCarryTheOwnerOfATaskBlock(t *testing.T) {
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	const parent = "dispatch://ACME-1/artifact/plan-md#b-f"
	under := func(id, text string) string {
		return ":::plan_task{#" + id + " parent=\"" + parent + "\"}\n" + text + "\n:::\n"
	}
	planText := ":::plan_task{#f owner=\"architect\"}\nShip the parser.\n:::\n\n" + under("f1", "Read the grammar.") + "\n" +
		under("f2", "Write the parser.")
	owners := map[string]string{"f": "architect", "f1": "", "f2": ""}
	parents := map[string]string{"f": "", "f1": parent, "f2": parent}
	versions, declared := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "owner"}.Versions()
	if !declared || versions.CreatableSince != versions.Since+1 {
		t.Fatalf("plan_task.owner = %+v, %t; want it declared, created one version after it is read", versions, declared)
	}
	n := versions.Since

	restoreNewer, err := pmdoc.UseManifestForTest(manifestAsOf(t, n+1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n+1, err)
	}
	testcleanup.Add(t, restoreNewer)
	newer, stopNewer := versionBlocksProcess(t, database)
	issue := createPlainIssue(t, newer, "ACME")
	if issue != "ACME-1" {
		t.Fatalf("the issue is %s, want ACME-1, which the plan's parents name", issue)
	}
	plan := createIssueDocument(t, newer, issue, "plan.md", planText)
	stopNewer()
	restoreNewer()

	restoreCurrent, err := pmdoc.UseManifestForTest(manifestAsOf(t, n))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n, err)
	}
	testcleanup.Add(t, restoreCurrent)
	current, stopCurrent := versionBlocksProcess(t, database)
	read := dispatchRequest(t, current, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("this build reading version 1 of the plan the newer build wrote: status=%d body=%s", read.Code, read.Body.String())
	}
	first := decodeBody[versionBlocksAnswer](t, read)
	requireTaskAttribute(t, "version 1, read by this build", first, "owner", pmdoc.BlockAttributeString, owners)
	requireTaskAttribute(t, "version 1, read by this build", first, "parent", pmdoc.BlockAttributeBlockList, parents)
	uploadIssueDocument(t, current, issue, "plan.md", planText+"\n:::plan_task{#g owner=\"implementer\"}\nShip it.\n:::\n")
	owners["g"], parents["g"] = "implementer", ""
	second := readVersionBlocks(t, current, "/api/v1/artifacts/"+plan.ID+"/versions/2?blocks=true")
	requireTaskAttribute(t, "version 2, which this build wrote beside them", second, "owner", pmdoc.BlockAttributeString, owners)
	requireTaskAttribute(t, "version 2, which this build wrote beside them", second, "parent", pmdoc.BlockAttributeBlockList, parents)

	const notesText = ":::plan_task{#n1}\nNote it.\n:::\n"
	notes := createIssueDocument(t, current, issue, "notes.md", notesText)
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	refused := dispatchRequest(t, current, http.MethodPost, artifacts, map[string]any{
		"name":         "notes.md",
		"content":      ":::plan_task{#n1 owner=\"architect\"}\nNote it.\n:::\n",
		"precondition": uploadBaseNamed(t, current, artifacts, "notes.md"),
	}, "alice")
	expectRefusal(t, "this build putting owner into a plan that holds none", refused, http.StatusBadRequest, "INVALID_MARKDOWN",
		`this Dispatch build reads attribute "owner" of typed block "plan_task" but cannot write it yet`)
	if again := dispatchRequest(t, current, http.MethodGet, "/api/v1/artifacts/"+notes.ID+"/versions/2", nil, "alice"); again.Code != http.StatusNotFound {
		t.Fatalf("the refused write left version 2 of the plan that holds no owner: status=%d body=%s", again.Code, again.Body.String())
	}
	stopCurrent()
	restoreCurrent()

	restoreOlder, err := pmdoc.UseManifestForTest(manifestAsOf(t, n-1))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", n-1, err)
	}
	testcleanup.Add(t, restoreOlder)
	older, _ := versionBlocksProcess(t, database)
	newerContent := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1?blocks=true", nil, "alice")
	expectRefusal(t, "a build of the release before reading version 1 of the plan", newerContent, http.StatusConflict, "DOC_NEWER_CONTENT",
		fmt.Sprintf(`typed block "plan_task" does not declare attribute "owner"; the version declares schema version %d, and this build reads schema version %d and below`, n, n-1))

	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-owner.json", read.Body.Bytes(), sameVersionRead)
}

// paragraphsOnlyManifest is the last manifest version whose requirement and check blocks hold
// paragraphs alone, as this build reads it (pmdoc.ManifestAsOfForTest): its build refuses a version
// whose requirement holds a list, whichever manifest this build embeds.
const paragraphsOnlyManifest = 19

// manifestHoldingAnyBlockIn is the manifest at paragraphsOnlyManifest as the build one version
// above it declares it where each of types holds any block (`block+`), a list among them.
func manifestHoldingAnyBlockIn(t *testing.T, types ...string) []byte {
	t.Helper()
	var manifest map[string]any
	if err := json.Unmarshal(manifestAsOf(t, paragraphsOnlyManifest), &manifest); err != nil {
		t.Fatalf("decode the manifest at version %d: %v", paragraphsOnlyManifest, err)
	}
	declared, typed := manifest["types"].([]any)
	if !typed {
		t.Fatalf("the manifest at version %d declares no types array", paragraphsOnlyManifest)
	}
	manifest["version"] = paragraphsOnlyManifest + 1
	held := 0
	for _, entry := range declared {
		typ, ok := entry.(map[string]any)
		if name, named := typ["name"].(string); ok && named && slices.Contains(types, name) {
			typ["content"] = string(pmdoc.BlockContentBlocks)
			held++
		}
	}
	if held != len(types) {
		t.Fatalf("the manifest at version %d declares %d of the typed blocks %v", paragraphsOnlyManifest, held, types)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}
	return encoded
}

// A requirement and a check that each hold a bullet list are listed by a version read of a build
// whose manifest lets them hold one (manifestHoldingAnyBlockIn): each under the id its opening line
// writes, the check with the requirement it serves, and each block's byte range indexing its list.
// ACME-1's primary document marks, at version 2, p2 and p:4, whose id a reference percent-encodes,
// each holding a list; the verification.md of ACME-2, under ACME-1, holds, at version 1, k1
// serving p2 and k2 serving p:4, each holding a list. The build at paragraphsOnlyManifest, on the
// same database after it, answers the read of ACME-1's version 2 409 DOC_SCHEMA. Both builds are
// fixed versions of the manifest, so the answers hold whether this build embeds that manifest or a
// later one. The Legion daemon's tests read the answers through its own Dispatch client
// (packages/daemon/internal/api/gate_basis_test.go and
// packages/daemon/internal/daemon/hash_gate_seed_test.go): a reader of the version's Markdown with a
// reader of the build at paragraphsOnlyManifest drops each of the four blocks.
func TestAVersionReadListsRequirementsAndChecksThatHoldAList(t *testing.T) {
	// Not parallel: it changes pmdoc's schema manifest, a package variable, for the whole process.
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	restore, err := pmdoc.UseManifestForTest(manifestHoldingAnyBlockIn(t, "requirement", "check"))
	if err != nil {
		t.Fatalf("install the manifest whose requirement and check hold any block: %v", err)
	}
	testcleanup.Add(t, restore)
	handler, stop := versionBlocksProcess(t, database)
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", response.Code, response.Body.String())
	}
	// issue files an issue of ACME, holding spec, with the fields of extra; a check of ACME-2 serves a
	// requirement of ACME-1 only where ACME-1 stands above it.
	issue := func(title, spec string, extra map[string]any) model.Issue {
		t.Helper()
		fields := map[string]any{"project": "ACME", "title": title, "spec": spec}
		maps.Copy(fields, extra)
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", title, created.Code, created.Body.String())
		}
		return decodeBody[model.Issue](t, created)
	}
	billing := issue("Invoices name their customer", "# Billing\n\n:::requirement{#p2}\n**P2.** Each invoice names its customer:\n\n- by the account's legal name;\n- by its billing address.\n:::\n", nil)
	if billing.Key != "ACME-1" || billing.PrimaryArtifactID == "" {
		t.Fatalf("the issue is %s with primary document %q, want ACME-1, which the checks name, with one", billing.Key, billing.PrimaryArtifactID)
	}
	editToVersion(t, handler, billing.PrimaryArtifactID, 2, map[string]any{"op": "insert", "after": "end",
		"markdown": ":::requirement{#p:4}\n**P4.** A refund names what it returns:\n\n- the invoice it refunds;\n- the amount.\n:::\n"})
	view := issue("Read invoices back", "# Read invoices back\n", map[string]any{"parent": billing.Key, "force": true})
	verification := createIssueDocument(t, handler, view.Key, "verification.md", "# Verification\n\n"+
		":::check{#k1 serves=\"dispatch://ACME-1/spec#b-p2\" surface=\"api\"}\nRead an invoice back:\n\n- its customer's legal name;\n- its billing address.\n:::\n\n"+
		":::check{#k2 serves=\"dispatch://ACME-1/spec#b-p%3A4\" surface=\"api\"}\nRead a refund back:\n\n- the invoice it refunds;\n- the amount.\n:::\n")

	for _, read := range []struct {
		what, target, fixture string
		want                  map[string]string
	}{
		{what: "version 2 of ACME-1's primary document", target: "/api/v1/artifacts/" + billing.PrimaryArtifactID + "/versions/2?blocks=true",
			fixture: "requirements-holding-lists.json", want: map[string]string{"p2": "requirement", "p:4": "requirement"}},
		{what: "version 1 of ACME-2's verification.md", target: "/api/v1/artifacts/" + verification.ID + "/versions/1?blocks=true",
			fixture: "checks-holding-lists.json", want: map[string]string{"k1": "check dispatch://ACME-1/spec#b-p2", "k2": "check dispatch://ACME-1/spec#b-p%3A4"}},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", read.what, response.Code, response.Body.String())
		}
		answer := decodeBody[versionBlocksAnswer](t, response)
		listed := map[string]string{}
		for _, block := range *answer.Blocks {
			listed[block.ID] = strings.TrimSpace(block.Type + " " + blockAttributes(block)["serves"])
			if rendering := answer.Markdown[block.From:block.To]; !strings.Contains(rendering, "\n\n- ") {
				t.Errorf("%s lists block %s over %q, want the rendering of a block that holds a list", read.what, block.ID, rendering)
			}
		}
		if !maps.Equal(listed, read.want) {
			t.Fatalf("%s lists the blocks %v, want %v (markdown %q)", read.what, listed, read.want, answer.Markdown)
		}
		requireCommittedFixture(t, versionBlocksFixtures, read.fixture, response.Body.Bytes(), sameVersionRead)
	}
	stop()
	restore()

	restore, err = pmdoc.UseManifestForTest(manifestAsOf(t, paragraphsOnlyManifest))
	if err != nil {
		t.Fatalf("install the manifest of the build at version %d: %v", paragraphsOnlyManifest, err)
	}
	testcleanup.Add(t, restore)
	older, _ := versionBlocksProcess(t, database)
	refused := dispatchRequest(t, older, http.MethodGet, "/api/v1/artifacts/"+billing.PrimaryArtifactID+"/versions/2?blocks=true", nil, "alice")
	expectRefusal(t, "the build at version 19 reading version 2 of ACME-1's primary document", refused, http.StatusConflict, "DOC_SCHEMA", "requirement")
	requireCommittedFixture(t, versionBlocksFixtures, "older-build-list-refusal.json", refused.Body.Bytes(), func(fixture, answer []byte) bool {
		var held, served any
		return json.Unmarshal(fixture, &held) == nil && json.Unmarshal(answer, &served) == nil && reflect.DeepEqual(held, served)
	})
}

// versionBlocksProcess is one Dispatch process on database, with a document service of its own,
// as one build of a release serves. stop ends its routes' background work and shuts its service
// down, so nothing of it reads the manifest once stop returns, and the caller may install another
// (pmdoc.UseManifestForTest). The test's end stops a process the test did not.
func versionBlocksProcess(t *testing.T, database *store.Store) (http.Handler, func()) {
	t.Helper()
	service := docs.New(docs.Deps{Store: database, Origins: testOrigins, Settle: 20 * time.Millisecond})
	deps, err := NewDeps(DepsInput{
		Store:       database,
		Identity:    headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs:        service,
		ServerURL:   testServerURL,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	lifetime, end := context.WithCancel(t.Context())
	mux := http.NewServeMux()
	background := Register(mux, lifetime, deps)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			end()
			background.Wait()
			if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
				t.Errorf("shut down the process's document service: %v", err)
			}
		})
	}
	testcleanup.Add(t, stop)
	return mux, stop
}

// requireTaskAttribute requires answer to list exactly the task blocks want names, each with the
// value want gives it of the attribute name, carried as an attribute of kind, and with none where
// want gives "".
func requireTaskAttribute(t *testing.T, what string, answer versionBlocksAnswer, name string, kind pmdoc.BlockAttributeKind, want map[string]string) {
	t.Helper()
	got := map[string]string{}
	for _, block := range *answer.Blocks {
		if block.Type != "plan_task" {
			continue
		}
		got[block.ID] = ""
		for _, attribute := range block.Attributes {
			if attribute.Name != name {
				continue
			}
			if attribute.Kind != string(kind) {
				t.Errorf("%s: block %s carries %s as a %q attribute, want %s", what, block.ID, name, attribute.Kind, kind)
			}
			got[block.ID] = attribute.Value
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("%s lists the task blocks and their %s %v, want %v (markdown %q)", what, name, got, want, answer.Markdown)
	}
}

// blocksBesideTheirTokens is blocks with no token: what a fixture of a version read holds to
// this build's answer, beside the markdown.
func blocksBesideTheirTokens(blocks []model.ArtifactBlock) []model.ArtifactBlock {
	stripped := make([]model.ArtifactBlock, len(blocks))
	for index, block := range blocks {
		block.Token = ""
		stripped[index] = block
	}
	return stripped
}

// sameVersionRead is whether fixture and answer, each a version read with its blocks, are the
// same answer: the same markdown and the same blocks beside their tokens.
func sameVersionRead(fixture, answer []byte) bool {
	var held, served versionBlocksAnswer
	if json.Unmarshal(fixture, &held) != nil || json.Unmarshal(answer, &served) != nil || held.Blocks == nil || served.Blocks == nil {
		return false
	}
	return held.Markdown == served.Markdown && reflect.DeepEqual(blocksBesideTheirTokens(*held.Blocks), blocksBesideTheirTokens(*served.Blocks))
}

// requireCommittedFixture writes answer, a JSON value, to the fixture name in dir under -update
// (updateFixtures), indented and ending in one line feed, and otherwise requires the committed
// fixture and that written form to be the same answer by same. The answer's own trailing white
// space, the line feed a JSON encoder ends a body with, is dropped before the indent, which would
// keep it.
func requireCommittedFixture(t *testing.T, dir, name string, answer []byte, same func(fixture, answer []byte) bool) {
	t.Helper()
	path := filepath.Join(dir, name)
	var indented bytes.Buffer
	if err := json.Indent(&indented, bytes.TrimSpace(answer), "", "  "); err != nil {
		t.Fatalf("indent the answer for %s: %v", name, err)
	}
	indented.WriteByte('\n')
	if *updateFixtures {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("make the fixture directory %s: %v", dir, err)
		}
		if err := os.WriteFile(path, indented.Bytes(), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		t.Logf("wrote %s", path)
		return
	}
	fixture, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s, which -update writes: %v", path, err)
	}
	if !same(fixture, indented.Bytes()) {
		t.Fatalf("%s is not what this build answers. Write it again with -update.\nfixture: %s\nanswer:  %s", path, fixture, indented.Bytes())
	}
}

// sizedPlanLists is the skills and docs attributes of the task of each plan sizedPlanText writes.
const sizedPlanLists = " skills=\"[&#x22;developing-ci&#x22;]\" docs=\"[&#x22;README.md&#x22;]\""

// sizedPlanText is a plan.md whose one task, task, holds size and sizedPlanLists.
func sizedPlanText(size string) string {
	return ":::plan_task{#task size=\"" + size + "\"" + sizedPlanLists + "}\nBody.\n:::\n"
}

// Each read that lists a typed block's attributes gives a task's size as the JSON number of whole
// minutes the plan document spells (size="90"), and every other attribute as a JSON string: GET
// /api/v1/artifacts/{id}/blocks, GET /api/v1/artifacts/{id}/versions/{n}?blocks=true, and /api/v2's
// version and document reads with include=blocks. This build reads size from version 16 and
// creates it (pmdoc/schema/blocks.json), so it takes the upload of a task sized as a base-10
// integer from 1 to contracts.MinutesAttributeMax, 90 and the most among them, each read as its
// count, and refuses, naming size, every other size: a unit (90m, 1h30m, 2d), a fraction, a sign,
// zero and more than the most. The build before the one that creates size takes an upload of a
// size as the version-16 build of the release before does, 1h30m among them, and writes it as that
// build does (size="90m").
//
//nolint:paralleltest // the build before the raise installs a process-wide manifest.
func TestAVersionReadListsTaskSizeSkillsAndDocs(t *testing.T) {
	database := storetest.Open(t)
	seedPeople(t, database, "alice")
	handler, stop := versionBlocksProcess(t, database)
	issue := createArtifactIssue(t, handler)
	for _, size := range []string{"90m", "1h30m", "2d", "1.5", "+5", "-5", "0", fmt.Sprint(contracts.MinutesAttributeMax + 1), "30s", "-1", "0m"} {
		refused := postUpload(t, handler, issue.Key, map[string]any{"name": "plan.md", "content": sizedPlanText(size)})
		expectRefusal(t, "the upload of a task of size "+size, refused, http.StatusBadRequest, "INVALID_MARKDOWN", fmt.Sprintf(`attribute "size" must be a whole number of minutes from 1 to %d`, contracts.MinutesAttributeMax))
	}
	sized := func(size string) map[string]string {
		return map[string]string{"size": size, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
	}
	for name, size := range map[string]string{"plan.md": "90", "most.md": fmt.Sprint(contracts.MinutesAttributeMax)} {
		plan := createIssueDocument(t, handler, issue.Key, name, sizedPlanText(size))
		for _, target := range []string{
			"/api/v1/artifacts/" + plan.ID + "/blocks",
			"/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true",
			"/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks",
			"/api/v2/artifacts/" + plan.ID + "?include=blocks",
		} {
			if got, want := servedTaskAttributes(t, handler, target), sized(size); !maps.Equal(got, want) {
				t.Errorf("GET %s of the plan written with size=%q lists the task's attributes %v, want %v", target, size, got, want)
			}
		}
	}
	want := sized("90")
	stop()

	before := theBuildBefore(t, database, pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "size"})
	bridged := createIssueDocument(t, before, issue.Key, "plan-before-the-raise.md", sizedPlanText("1h30m"))
	if live, _ := documentTexts(t, before, bridged.ID); !strings.Contains(live, ` size="90m" `) {
		t.Errorf("the text read, at the build before the raise, of the plan uploaded with size=\"1h30m\" answers:\n%s\nwant the size written as size=\"90m\"", live)
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + bridged.ID + "/blocks",
		"/api/v1/artifacts/" + bridged.ID + "/versions/1?blocks=true",
	} {
		if got := servedTaskAttributes(t, before, target); !maps.Equal(got, want) {
			t.Errorf("GET %s, at the build before the raise, lists the task's attributes %v, want %v", target, got, want)
		}
	}
}

// A plan a build of block schema version 16 to 18 stored, at that build's renderer version, 10,
// holds its task's size as the total minutes followed by one `m` (size="90m"), any whole count
// (pmdoc's parseStoredTypedAttributeValue). Each read of that version lists the size as the JSON
// number of the count it spells, a count outside 1 to contracts.MinutesAttributeMax among them: GET
// /api/v1/artifacts/{id}/versions/{n}?blocks=true and /api/v2's version read with include=blocks.
// The text read is no part of this: it answers the document's live room where one is open, which
// this test's write left holding the size it wrote, so what it spells depends on the room's life
// (docs' TestStoredTextReadRendersAStoredUnitFormSizeAsThePlainInteger holds the text read).
func TestAStoredUnitFormSizeReadsAsTheCountItSpells(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createArtifactIssue(t, handler)
	// The renderer version the shipped builds of block schema 16 to 18 stamp.
	stamp := 10
	for _, count := range []string{"90", "0", "12000"} {
		plan := createIssueDocument(t, handler, issue.Key, "plan-"+count+".md", sizedPlanText("90"))
		written := versionText(t, database, plan.ID, 1)
		stored := strings.Replace(written, `size="90"`, `size="`+count+`m"`, 1)
		if stored == written {
			t.Fatalf("version 1 of the plan holds no size=\"90\" to store in the unit form:\n%s", written)
		}
		storeVersionAs(t, database, plan.ID, 1, stored, &stamp)
		want := map[string]string{"size": count, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
		for _, target := range []string{
			"/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true",
			"/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks",
		} {
			if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
				t.Errorf("GET %s of the version stored with size=\"%sm\" lists the task's attributes %v, want %v", target, count, got, want)
			}
		}
	}
}

// A stored version holds a task's size as the plain count this build's rendering writes
// (size="90"), or as the total minutes followed by one `m` that the version-16 build and
// legion-envoy-v37.0.0 wrote (size="90m"). A version read lists either spelling as the one JSON
// number of minutes it counts: GET /api/v1/artifacts/{id}/versions/{n}?blocks=true answers 90 for
// both. This build creates size, so it writes each plan itself.
func TestAStoredSizeInEitherSpellingReadsAsOneNumber(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createArtifactIssue(t, handler)
	stamp := pmdoc.RendererVersion
	want := map[string]string{"size": `90`, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
	for _, spelling := range []string{"90", "90m"} {
		plan := createIssueDocument(t, handler, issue.Key, "plan-"+spelling+".md", sizedPlanText("90"))
		stored := strings.Replace(versionText(t, database, plan.ID, 1), `size="90"`, `size="`+spelling+`"`, 1)
		if !strings.Contains(stored, ` size="`+spelling+`" `) {
			t.Fatalf("version 1 of the plan holds no size to store as %q:\n%s", spelling, stored)
		}
		storeVersionAs(t, database, plan.ID, 1, stored, &stamp)
		target := "/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true"
		if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
			t.Errorf("GET %s of the version stored with size=%q lists the task's attributes %v, want %v", target, spelling, got, want)
		}
	}
}

// servedTaskAttributes is each attribute of the one plan_task block the answer to GET target
// lists, by its name, as the raw JSON of its value. The answer is a list of blocks, or an object
// whose blocks member is one.
func servedTaskAttributes(t *testing.T, handler http.Handler, target string) map[string]string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	type servedBlock struct {
		Type       string `json:"type"`
		Attributes []struct {
			Name  string          `json:"name"`
			Value json.RawMessage `json:"value"`
		} `json:"attributes"`
	}
	body := response.Body.Bytes()
	var blocks []servedBlock
	if err := json.Unmarshal(body, &blocks); err != nil {
		var wrapped struct {
			Blocks *[]servedBlock `json:"blocks"`
		}
		if err := json.Unmarshal(body, &wrapped); err != nil || wrapped.Blocks == nil {
			t.Fatalf("GET %s answers %s, which lists no blocks: %v", target, body, err)
		}
		blocks = *wrapped.Blocks
	}
	attributes := map[string]string{}
	tasks := 0
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		tasks++
		for _, attribute := range block.Attributes {
			attributes[attribute.Name] = string(attribute.Value)
		}
	}
	if tasks != 1 {
		t.Fatalf("GET %s lists %d plan_task blocks, want one: %s", target, tasks, body)
	}
	return attributes
}

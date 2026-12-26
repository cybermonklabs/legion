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
	"net/url"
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
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	for _, answer := range []versionBlocksAnswer{v1, v2} {
		if len(*answer.Blocks) != 1 {
			t.Fatalf("version %d lists %+v, want its one plan task alone", answer.Number, *answer.Blocks)
		}
	}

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
	if !slices.ContainsFunc(block.Attributes, func(attribute blockwire.BlockAttributeValue) bool {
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

func blockAttributes(block model.ArtifactBlock) map[string]string {
	attributes := make(map[string]string, len(block.Attributes))
	for _, attribute := range block.Attributes {
		attributes[attribute.Name] = attribute.Value
	}
	return attributes
}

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

func TestAPlanVersionWriteRecordsTaskRunStarts(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	plan := createIssueDocument(t, handler, issue.Key, "plan.md",
		":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n")
	check := func(version int, want string) {
		t.Helper()
		var held string
		err := database.Pool.QueryRow(testwait.Context(t), `
			select coalesce((to_jsonb(f)->'task_run_starts')::text, 'missing')
			from artifact_versions v join artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = $1 and v.number = $2`, plan.ID, version).Scan(&held)
		if err != nil {
			t.Fatalf("read the stored run starts of version %d: %v", version, err)
		}
		if held != want {
			t.Errorf("version %d stored task run starts %s, want %s", version, held, want)
		}
	}
	check(1, `{"review": 1}`)
	editToVersion(t, handler, plan.ID, 2, map[string]any{
		"op": "replace", "find": "Review the change.", "with": "Review both changes.",
	})
	check(2, `{"review": 1}`)
	editToVersion(t, handler, plan.ID, 3, map[string]any{"op": "delete", "block": "review"})
	check(3, `{}`)
	editToVersion(t, handler, plan.ID, 4, map[string]any{
		"op": "insert", "after": "end", "markdown": ":::plan_task{#review steps=\"tester\"}\nReview the new change.\n:::\n",
	})
	check(4, `{"review": 4}`)
	editToVersion(t, handler, plan.ID, 5, map[string]any{
		"op": "replace", "find": "Review the new change.", "with": "Review the previous publisher's draft.",
	})
	check(5, `{"review": 4}`)
	seedExec(t, database, "leave version 5 with only the text available to the earlier publisher", `
		delete from artifact_version_forms f using artifact_versions v
		where v.artifact_id = $1 and v.number = 5 and f.version_id = v.id`, plan.ID)
	editToVersion(t, handler, plan.ID, 6, map[string]any{
		"op": "replace", "find": "Review the previous publisher's draft.", "with": "Review the final draft.",
	})
	check(6, `{"review": 4}`)
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestSavedPlanVersionConcealsANowPrivateQualifiedNeed(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	privateIssue := rig.issue(t, privateTestProject, "Producer that will become private", nil)
	publicIssue := rig.issue(t, brokerTestProject, "Producer that will stay public", nil)
	consumer := rig.issue(t, brokerTestProject, "Consumer of both tasks", nil)
	const privateTask = "later-private-build"
	createIssueDocument(t, rig.handler, privateIssue, "plan.md",
		":::plan_task{#"+privateTask+" role=\"implementer\"}\nBuild the first input.\n:::\n")
	createIssueDocument(t, rig.handler, publicIssue, "plan.md",
		":::plan_task{#public-build role=\"implementer\"}\nBuild the second input.\n:::\n")
	privateRef := "dispatch://" + privateIssue + "/artifact/plan-md#b-" + privateTask
	publicRef := "dispatch://" + publicIssue + "/artifact/plan-md#b-public-build"
	const introduction = "The delivery plan stays public."
	const taskBody = "Assemble both inputs for delivery."
	plan := createIssueDocument(t, rig.handler, consumer, "plan.md",
		introduction+"\n\n:::plan_task{#assemble role=\"implementer\" needs=\""+privateRef+" "+publicRef+"\"}\n"+taskBody+"\n:::\n")
	editToVersion(t, rig.handler, plan.ID, 2, map[string]any{
		"op": "replace", "find": taskBody, "with": "Deliver the assembled result.",
	})

	producerPath := "/api/v1/issues/" + privateIssue
	requireTaken(t, "outsider can read the producer before it becomes private",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusOK)

	v1 := "/api/v1/artifacts/" + plan.ID + "/versions/1"
	v2 := "/api/v2/artifacts/" + plan.ID + "/versions/1"
	reads := []struct {
		name, target           string
		blocks, tree, download bool
	}{
		{name: "v1-markdown-by-slug", target: "/api/v1/issues/" + consumer + "/artifacts/plan-md/versions/1"},
		{name: "v1-blocks", target: v1 + "?blocks=true", blocks: true},
		{name: "v1-download", target: v1 + "?download=true", download: true},
		{name: "v2-markdown", target: v2},
		{name: "v2-blocks", target: v2 + "?include=blocks", blocks: true},
		{name: "v2-display-tree", target: v2, tree: true},
		{name: "v2-download", target: v2 + "?download=true", download: true},
	}

	readVersions := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				request := rig.caller.presenting(t, http.MethodGet, read.target, token, nil)
				if read.tree {
					request.Header.Set("Dispatch-Trees", "1")
				}
				response := rig.serve(request)
				requireTaken(t, "read the saved plan version", response, http.StatusOK)
				checkText := func(part, text string) {
					t.Helper()
					for _, kept := range []string{introduction, taskBody, publicRef} {
						if !strings.Contains(text, kept) {
							t.Errorf("%s lost %q: %s", part, kept, text)
						}
					}
					if seesPrivate {
						if !strings.Contains(text, privateRef) {
							t.Errorf("%s lost the authorized producer pointer %q: %s", part, privateRef, text)
						}
					} else if strings.Contains(text, privateIssue) || strings.Contains(text, privateTask) {
						t.Errorf("%s discloses the now-private producer pointer %q: %s", part, privateRef, text)
					}
				}
				if read.download {
					if got := response.Header().Get("Content-Type"); got != "text/markdown; charset=utf-8" {
						t.Fatalf("download content type = %q, want Markdown", got)
					}
					checkText("download", response.Body.String())
					return
				}
				answer := decodeBody[struct {
					versionBlocksAnswer
					Tree json.RawMessage `json:"markdown_tree"`
				}](t, response)
				if answer.Number != 1 {
					t.Fatalf("read version %d, want the originally saved version 1", answer.Number)
				}
				checkText("markdown", answer.Markdown)
				if read.tree {
					checkText("display tree", string(answer.Tree))
				}
				if read.blocks {
					if answer.Blocks == nil {
						t.Fatal("the saved version has no blocks")
					}
					block := onlyBlock(t, answer.versionBlocksAnswer, "plan_task")
					attributes := blockAttributes(block)
					if block.ID != "assemble" || attributes["role"] != "implementer" {
						t.Errorf("consumer task changed: %+v", block)
					}
					wantNeeds := publicRef
					if seesPrivate {
						wantNeeds = privateRef + " " + publicRef
					}
					if got := attributes["needs"]; got != wantNeeds {
						t.Errorf("consumer task needs = %q, want %q", got, wantNeeds)
					}
					if block.From < 0 || block.To > len(answer.Markdown) || block.From >= block.To ||
						!strings.Contains(answer.Markdown[block.From:block.To], taskBody) {
						t.Errorf("consumer task byte range [%d,%d) does not span its body in %q", block.From, block.To, answer.Markdown)
					}
				}
				if !seesPrivate && (strings.Contains(response.Body.String(), privateIssue) ||
					strings.Contains(response.Body.String(), privateTask)) {
					t.Errorf("version response discloses the now-private producer pointer %q", privateRef)
				}
			})
		}
	}
	if !t.Run("before-privacy-change", func(t *testing.T) { readVersions(t, scopedToken, true) }) {
		return
	}
	rig.makePrivate(t)
	requireTaken(t, "outsider can no longer read the producer",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	requireTaken(t, "reader with access can still read the producer",
		rig.send(t, namingToken, http.MethodGet, producerPath, nil), http.StatusOK)

	t.Run("authorized-after-privacy-change", func(t *testing.T) { readVersions(t, namingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { readVersions(t, scopedToken, false) })
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestHistoricalPlanReadsConcealANowPrivateQualifiedNeed(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	producer := rig.issue(t, privateTestProject, "Historical producer", nil)
	public := rig.issue(t, brokerTestProject, "Still-visible producer", nil)
	consumer := rig.issue(t, brokerTestProject, "Historical consumer", nil)
	createIssueDocument(t, rig.handler, producer, "plan.md",
		":::plan_task{#private-build role=\"implementer\"}\nBuild the first input.\n:::\n")
	createIssueDocument(t, rig.handler, public, "plan.md",
		":::plan_task{#public-build role=\"implementer\"}\nBuild the second input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-private-build"
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-build"
	producerPath := "/api/v1/issues/" + producer
	requireTaken(t, "outsider can initially read the producer",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusOK)

	const introduction = "The delivery plan is public."
	const oldBody = "Combine the original inputs."
	const newBody = "Use the remaining input."
	const task = ":::plan_task{#assemble role=\"implementer\" needs=\"%s\"}\n%s\n:::\n"
	owner := "/api/v1/issues/" + consumer
	plan := createIssueDocument(t, rig.handler, consumer, "plan.md",
		introduction+"\n\n"+fmt.Sprintf(task, privateRef+" "+publicRef, oldBody))
	requireIndexedAt(t, rig.database, plan.ID, 1)
	settleServed(t, rig.served)
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	updated := uploadDocument(t, rig.handler, owner, "plan.md",
		introduction+"\n\n"+fmt.Sprintf(task, publicRef, newBody))
	if updated.Artifact.ID != plan.ID || updated.Version.Number != 2 {
		t.Fatalf("the second upload answered artifact %s version %d, want %s version 2",
			updated.Artifact.ID, updated.Version.Number, plan.ID)
	}
	requireIndexedAt(t, rig.database, plan.ID, 2)
	settleServed(t, rig.served)

	pinnedRef := "dispatch://" + consumer + "/artifact/plan-md#b-assemble@v1"
	textPath := "/api/v1/artifacts/" + plan.ID + "/text"
	reads := []struct{ name, path string }{
		{"text-at-cut", withAsOf(t, textPath, cut)},
		{"text-with-blocks-at-cut", withAsOf(t, textPath+"?blocks=true", cut)},
		{"blocks-at-cut", withAsOf(t, owner+"/artifacts/plan-md/blocks", cut)},
		{"pinned-block", "/api/v1/references?view=node&to=" + url.QueryEscape(pinnedRef)},
		{"pinned-reference-target", referenceTargetsOf(pinnedRef)},
	}
	var savedToken string
	checkReads := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				response := rig.send(t, token, http.MethodGet, read.path, nil)
				requireTaken(t, "read saved plan content", response, http.StatusOK)
				checkText := func(text string) {
					t.Helper()
					if !strings.Contains(text, oldBody) || !strings.Contains(text, publicRef) || strings.Contains(text, newBody) {
						t.Errorf("the historical text lost the old body or visible dependency: %q", text)
					}
					if seesPrivate && !strings.Contains(text, privateRef) {
						t.Errorf("the historical text lost the authorized pointer %q: %q", privateRef, text)
					}
				}
				checkBlocks := func(blocks []model.ArtifactBlock) {
					t.Helper()
					block := onlyBlock(t, versionBlocksAnswer{Blocks: &blocks}, "plan_task")
					attrs := blockAttributes(block)
					wantNeeds := publicRef
					if seesPrivate {
						wantNeeds = privateRef + " " + publicRef
					}
					if block.ID != "assemble" || attrs["role"] != "implementer" || attrs["needs"] != wantNeeds {
						t.Errorf("historical task block = %+v, want assemble with role implementer and needs %q", block, wantNeeds)
					}
				}
				switch read.name {
				case "text-at-cut", "text-with-blocks-at-cut":
					answer := decodeBody[artifactText](t, response)
					if answer.Version == nil || *answer.Version != 1 || !strings.Contains(answer.Markdown, introduction) {
						t.Errorf("read at the cut lost the original version or introduction: %s", response.Body)
					}
					if savedToken == "" && token == scopedToken && seesPrivate {
						savedToken = answer.Token
					}
					if savedToken == "" || answer.Token != savedToken {
						t.Errorf("read at the cut changed the original document token: got %q, want %q", answer.Token, savedToken)
					}
					checkText(answer.Markdown)
					if read.name == "text-with-blocks-at-cut" {
						if answer.Blocks == nil {
							t.Fatal("historical text carries no blocks")
						}
						checkBlocks(*answer.Blocks)
					}
				case "blocks-at-cut":
					checkBlocks(decodeBody[[]model.ArtifactBlock](t, response))
				case "pinned-block":
					node := decodeBody[model.GraphReferences](t, response).Node
					if node.BlockID != "assemble" || node.Pin == nil || node.Pin.Ref != pinnedRef ||
						node.Pin.Version != 1 || node.Pin.State != "changed" || !strings.Contains(node.Text, newBody) {
						t.Fatalf("read lost the pin or current identity of the same task: %+v", node)
					}
					checkText(node.Pin.Text)
				case "pinned-reference-target":
					targets := decodeBody[displaymodel.ReferenceTargets](t, response).Targets
					if len(targets) != 1 || targets[0].Ref != pinnedRef || targets[0].Gone || targets[0].Pin == nil {
						t.Fatalf("read lost the address of the pinned task: %+v", targets)
					}
					checkText(targets[0].Pin.Text)
				}
				if !seesPrivate && (strings.Contains(response.Body.String(), producer) ||
					strings.Contains(response.Body.String(), "private-build")) {
					t.Errorf("historical response discloses the now-private producer pointer %q: %s", privateRef, response.Body)
				}
			})
		}
	}
	if !t.Run("before-privacy-change", func(t *testing.T) { checkReads(t, scopedToken, true) }) {
		return
	}
	rig.makePrivate(t)
	settleServed(t, rig.served)
	requireTaken(t, "outsider can no longer read the producer",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	requireTaken(t, "reader with access can still read the producer",
		rig.send(t, namingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { checkReads(t, namingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { checkReads(t, scopedToken, false) })
	t.Run("current-block-in-pinned-read", func(t *testing.T) {
		const currentBody = "Recombine both inputs for a later delivery."
		latest := uploadDocument(t, rig.handler, owner, "plan.md",
			introduction+"\n\n"+fmt.Sprintf(task, privateRef+" "+publicRef, currentBody))
		if latest.Artifact.ID != plan.ID || latest.Version.Number != 3 {
			t.Fatalf("the third upload answered artifact %s version %d, want %s version 3",
				latest.Artifact.ID, latest.Version.Number, plan.ID)
		}
		requireIndexedAt(t, rig.database, plan.ID, 3)
		for _, reader := range []struct {
			name, token string
			seesPrivate bool
		}{
			{"authorized", namingToken, true},
			{"outsider", scopedToken, false},
		} {
			t.Run(reader.name, func(t *testing.T) {
				request := rig.caller.presenting(t, http.MethodGet,
					"/api/v1/references?view=node&to="+url.QueryEscape(pinnedRef), reader.token, nil)
				request.Header.Set("Dispatch-Trees", "1")
				response := rig.serve(request)
				requireTaken(t, "read current and saved text beside the pin", response, http.StatusOK)
				node := decodeBody[graphReferencesRead](t, response).Node
				if node.BlockID != "assemble" || node.Pin == nil || node.Pin.Ref != pinnedRef ||
					node.Pin.Version != 1 || node.Pin.State != "changed" {
					t.Fatalf("current read changed the saved pin's identity: %s", response.Body)
				}
				for _, part := range []struct{ name, text, body string }{
					{"current text", node.Text, currentBody},
					{"current tree", string(node.TextTree), currentBody},
					{"pinned text", node.Pin.Text, oldBody},
					{"pinned tree", string(node.Pin.TextTree), oldBody},
				} {
					if !strings.Contains(part.text, part.body) || !strings.Contains(part.text, publicRef) {
						t.Errorf("%s lost the body or visible dependency: %s", part.name, part.text)
					}
					if reader.seesPrivate {
						if !strings.Contains(part.text, privateRef) {
							t.Errorf("%s lost the authorized pointer %q: %s", part.name, privateRef, part.text)
						}
					} else if strings.Contains(part.text, producer) || strings.Contains(part.text, "private-build") {
						t.Errorf("%s discloses the now-private producer pointer %q: %s", part.name, privateRef, part.text)
					}
				}
			})
		}
	})
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestCurrentBlockAndPastSearchConcealANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour, searchAddedIssues: true})
	rig.database.TextVersionsReachMargin = asOfReachMargin
	producer := rig.issue(t, privateTestProject, "Producer for the search fixture", nil)
	public := rig.issue(t, brokerTestProject, "Public producer for the search fixture", nil)
	consumer := rig.issue(t, brokerTestProject, "Public document with historical search terms", nil)
	createIssueDocument(t, rig.handler, producer, "plan.md",
		":::plan_task{#private-material role=\"implementer\"}\nPrepare the first input.\n:::\n")
	createIssueDocument(t, rig.handler, public, "plan.md",
		":::plan_task{#public-material role=\"implementer\"}\nPrepare the second input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-private-material"
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-material"
	const oldBody = "Record the orrery ledger before assembly."
	const oldWords = "ledger before assembly."
	const currentBody = "Use the newer checklist before delivery."
	const task = ":::plan_task{#make role=\"implementer\" needs=\"%s %s\"}\n%s\n:::\n"
	owner := "/api/v1/issues/" + consumer
	plan := createIssueDocument(t, rig.handler, consumer, "plan.md", fmt.Sprintf(task, privateRef, publicRef, oldBody))
	settleServed(t, rig.served)
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	updated := uploadDocument(t, rig.handler, owner, "plan.md", fmt.Sprintf(task, privateRef, publicRef, currentBody))
	if updated.Artifact.ID != plan.ID || updated.Version.Number != 2 {
		t.Fatalf("the second upload answered artifact %s version %d, want %s version 2",
			updated.Artifact.ID, updated.Version.Number, plan.ID)
	}
	requireIndexedAt(t, rig.database, plan.ID, 2)
	settleServed(t, rig.served)
	fillTextVersionsPast(t, rig.database, cut)

	producerPath := "/api/v1/issues/" + producer
	requireTaken(t, "outsider can initially read the producer",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusOK)
	blockRef := "dispatch://" + consumer + "/artifact/plan-md#b-make"
	blockPath := "/api/v1/references?view=node&to=" + url.QueryEscape(blockRef)
	searchPath := withAsOf(t, "/api/v1/search/results?q=orrery&kind=document&keywords_only=true", cut)
	check := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		checkText := func(t *testing.T, name, text, body string) {
			t.Helper()
			if !strings.Contains(text, body) || !strings.Contains(text, publicRef) {
				t.Errorf("%s lost the intended body or visible dependency: %s", name, text)
			}
			if seesPrivate {
				if !strings.Contains(text, privateRef) {
					t.Errorf("%s lost the authorized pointer %q: %s", name, privateRef, text)
				}
			} else if strings.Contains(text, producer) || strings.Contains(text, "private-material") {
				t.Errorf("%s discloses the now-private producer pointer %q: %s", name, privateRef, text)
			}
		}
		t.Run("unpinned-current-block", func(t *testing.T) {
			request := rig.caller.presenting(t, http.MethodGet, blockPath, token, nil)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.serve(request)
			requireTaken(t, "read the unpinned current block", response, http.StatusOK)
			node := decodeBody[graphReferencesRead](t, response).Node
			if node.Ref != blockRef || node.BlockID != "make" || node.Pin != nil {
				t.Fatalf("read changed the current block's identity: %s", response.Body)
			}
			checkText(t, "current block text", node.Text, currentBody)
			checkText(t, "current block tree", string(node.TextTree), currentBody)
		})
		t.Run("past-search", func(t *testing.T) {
			request := rig.caller.presenting(t, http.MethodGet, searchPath, token, nil)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.serve(request)
			requireTaken(t, "search for the public document at the cut", response, http.StatusOK)
			if got := response.Header().Get(contracts.DispatchAsOfHeader); got != cut.String() {
				t.Fatalf("search cut = %q, want %q", got, cut.String())
			}
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if len(answer.Results) != 1 || answer.Results[0].ID != plan.ID || answer.Results[0].Kind != "document" {
				t.Fatalf("the historical search did not find the one published document %s: %s", plan.ID, response.Body)
			}
			hit := answer.Results[0]
			checkText(t, "historical search snippet", hit.Snippet, oldWords)
			checkText(t, "historical search snippet tree", string(hit.SnippetTree), oldWords)
		})
		t.Run("current-search", func(t *testing.T) {
			request := rig.caller.presenting(t, http.MethodGet,
				"/api/v1/search/results?q=newer&kind=document&keywords_only=true", token, nil)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.serve(request)
			requireTaken(t, "search for the current public document", response, http.StatusOK)
			if got := response.Header().Get(contracts.DispatchAsOfHeader); got != "" {
				t.Fatalf("current search answered as of %q", got)
			}
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if len(answer.Results) != 1 || answer.Results[0].ID != plan.ID || answer.Results[0].Kind != "document" {
				t.Fatalf("the current search did not find the one published document %s: %s", plan.ID, response.Body)
			}
			hit := answer.Results[0]
			checkText(t, "current search snippet", hit.Snippet, "checklist before delivery.")
			checkText(t, "current search snippet tree", string(hit.SnippetTree), "checklist before delivery.")
		})
		t.Run("current-issue-search", func(t *testing.T) {
			request := rig.caller.presenting(t, http.MethodGet,
				"/api/v1/search/results?q=newer&keywords_only=true", token, nil)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.serve(request)
			requireTaken(t, "search for the issue and its matching plan", response, http.StatusOK)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			issueHit := searchResultOf(answer, "issue", consumer)
			if issueHit == nil || searchResultOf(answer, "document", plan.ID) == nil {
				t.Fatalf("search must return issue %s and matching plan %s on one page: %s", consumer, plan.ID, response.Body)
			}
			checkText(t, "issue's borrowed snippet", issueHit.Snippet, "checklist before delivery.")
			checkText(t, "issue's borrowed snippet tree", string(issueHit.SnippetTree), "checklist before delivery.")
		})
	}
	t.Run("before-privacy-change", func(t *testing.T) { check(t, scopedToken, true) })
	rig.makePrivate(t)
	settleServed(t, rig.served)
	requireTaken(t, "outsider can no longer read the producer",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	requireTaken(t, "reader with access can still read the producer",
		rig.send(t, namingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { check(t, namingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { check(t, scopedToken, false) })
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestCurrentDocumentReadsConcealANowPrivatePlanBinding(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	producer := rig.issue(t, privateTestProject, "Producer for the live document", nil)
	public := rig.issue(t, brokerTestProject, "Visible producer for the live document", nil)
	consumer := rig.issue(t, brokerTestProject, "Live document and companion", nil)
	const privateTask = "umbraflint-seaquis"
	createIssueDocument(t, rig.handler, producer, "plan.md",
		":::plan_task{#"+privateTask+" role=\"implementer\"}\nPrepare a private input.\n:::\n")
	createIssueDocument(t, rig.handler, public, "plan.md",
		":::plan_task{#public-input role=\"implementer\"}\nPrepare a public input.\n:::\n")
	privateRef := "dispatch://" + producer + "/artifact/plan-md#b-" + privateTask
	publicRef := "dispatch://" + public + "/artifact/plan-md#b-public-input"
	const intro = "The current delivery plan is public."
	const body = "Inspect the juniper copper rivets."
	const siblingBody = "The companion document stays visible."
	plan := createIssueDocument(t, rig.handler, consumer, "plan.md",
		intro+"\n\n:::plan_task{#assemble role=\"implementer\" needs=\""+privateRef+" "+publicRef+"\"}\n"+body+"\n:::\n")
	sibling := createIssueDocument(t, rig.handler, consumer, "notes.md",
		":::requirement{#companion}\n"+siblingBody+"\n:::\n")
	settleServed(t, rig.served)

	type liveDocument struct {
		ID        string                 `json:"id"`
		Markdown  *string                `json:"markdown"`
		Tree      json.RawMessage        `json:"markdown_tree"`
		Token     string                 `json:"token"`
		Version   *int                   `json:"version"`
		Unsettled *bool                  `json:"unsettled"`
		Blocks    *[]model.ArtifactBlock `json:"blocks"`
	}
	v1 := "/api/v1/artifacts/" + plan.ID
	v2 := "/api/v2/artifacts/" + plan.ID
	bulk := "/api/v2/issues/" + consumer + "/artifacts"
	reads := []struct {
		name, target                                      string
		markdown, blocks, asks, list, standaloneBlockList bool
	}{
		{name: "single-text", target: v1 + "/text", markdown: true},
		{name: "single-text-with-blocks", target: v1 + "/text?blocks=true", markdown: true, blocks: true, asks: true},
		{name: "single-blocks", target: v1 + "/blocks", blocks: true, standaloneBlockList: true},
		{name: "single-v2-text-with-blocks", target: v2 + "?include=text,blocks", markdown: true, blocks: true},
		{name: "bulk-text", target: bulk + "?include=text", markdown: true, list: true},
		{name: "bulk-text-with-blocks", target: bulk + "?include=text,blocks", markdown: true, blocks: true, asks: true, list: true},
		{name: "bulk-blocks", target: bulk + "?include=blocks", blocks: true, list: true},
	}
	var documentToken, taskToken string
	checkReads := func(t *testing.T, token string, seesPrivate bool) {
		t.Helper()
		for _, read := range reads {
			t.Run(read.name, func(t *testing.T) {
				request := rig.caller.presenting(t, http.MethodGet, read.target, token, nil)
				if read.asks {
					request.Header.Set(contracts.DispatchAsksHeader, "1")
				}
				if read.markdown {
					request.Header.Set("Dispatch-Trees", "1")
				}
				response := rig.serve(request)
				requireTaken(t, "read the current document", response, http.StatusOK)
				var document liveDocument
				switch {
				case read.list:
					items := decodeBody[page[liveDocument]](t, response).Items
					planIndex := slices.IndexFunc(items, func(item liveDocument) bool { return item.ID == plan.ID })
					siblingIndex := slices.IndexFunc(items, func(item liveDocument) bool { return item.ID == sibling.ID })
					if planIndex < 0 || siblingIndex < 0 {
						t.Fatalf("bulk response needs both requested documents: %s", response.Body)
					}
					other := items[siblingIndex]
					if read.markdown && (other.Markdown == nil || !strings.Contains(*other.Markdown, siblingBody)) {
						t.Errorf("the bulk response changed the companion text: %s", response.Body)
					}
					if read.blocks && (other.Blocks == nil || !slices.ContainsFunc(*other.Blocks, func(block model.ArtifactBlock) bool {
						return block.ID == "companion" && block.Type == "requirement"
					})) {
						t.Errorf("the bulk response lost the companion block: %s", response.Body)
					}
					document = items[planIndex]
				case read.standaloneBlockList:
					blocks := decodeBody[[]model.ArtifactBlock](t, response)
					document.Blocks = &blocks
				default:
					document = decodeBody[liveDocument](t, response)
				}
				checkText := func(part, text string) {
					t.Helper()
					for _, expected := range []string{intro, body, publicRef} {
						if !strings.Contains(text, expected) {
							t.Errorf("%s lost %q: %s", part, expected, text)
						}
					}
					if seesPrivate && !strings.Contains(text, privateRef) {
						t.Errorf("%s lost the authorized pointer %q: %s", part, privateRef, text)
					}
				}
				if read.markdown {
					if document.Markdown == nil || document.Version == nil || *document.Version != 1 ||
						document.Unsettled == nil || *document.Unsettled {
						t.Fatalf("read lost the current saved document version: %s", response.Body)
					}
					if documentToken == "" && seesPrivate {
						documentToken = document.Token
					}
					if documentToken == "" || document.Token != documentToken {
						t.Errorf("current document token = %q, want %q", document.Token, documentToken)
					}
					checkText("markdown", *document.Markdown)
					checkText("display tree", string(document.Tree))
				} else if document.Markdown != nil {
					t.Error("the blocks-only read unexpectedly carries markdown")
				}
				if read.blocks {
					if document.Blocks == nil {
						t.Fatal("the current read carries no blocks")
					}
					block := onlyBlock(t, versionBlocksAnswer{Blocks: document.Blocks}, "plan_task")
					attrs := blockAttributes(block)
					wantNeeds := publicRef
					if seesPrivate {
						wantNeeds = privateRef + " " + publicRef
					}
					if taskToken == "" && seesPrivate {
						taskToken = block.Token
					}
					if block.ID != "assemble" || taskToken == "" || block.Token != taskToken ||
						attrs["role"] != "implementer" || attrs["needs"] != wantNeeds {
						t.Errorf("current plan task = %+v, want assemble with its original token, role implementer and needs %q", block, wantNeeds)
					}
					if markdown := document.Markdown; markdown != nil && (block.From < 0 || block.To > len(*markdown) ||
						block.From >= block.To || !strings.Contains((*markdown)[block.From:block.To], body)) {
						t.Errorf("the task range [%d,%d) does not cover its body in the returned Markdown", block.From, block.To)
					}
				}
				if !seesPrivate && (strings.Contains(response.Body.String(), producer) ||
					strings.Contains(response.Body.String(), privateTask)) {
					t.Errorf("current document response discloses the now-private producer pointer %q: %s", privateRef, response.Body)
				}
			})
		}
	}
	producerPath := "/api/v1/issues/" + producer
	requireTaken(t, "outsider can initially read the producer",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("before-privacy-change", func(t *testing.T) { checkReads(t, scopedToken, true) })
	rig.makePrivate(t)
	requireTaken(t, "outsider can no longer read the producer",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	requireTaken(t, "reader with access can still read the producer",
		rig.send(t, namingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("authorized-after-privacy-change", func(t *testing.T) { checkReads(t, namingToken, true) })
	t.Run("outsider-after-privacy-change", func(t *testing.T) { checkReads(t, scopedToken, false) })
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestCurrentSearchOmitsStructuredPlanBindingsForEveryReader(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	producer := rig.issue(t, privateTestProject, "Input for the indexed plan", nil)
	consumer := rig.issue(t, brokerTestProject, "Plan and prose searched together", nil)
	const task = "umbraflint-seaquis"
	const visible = "Inspect the juniper copper rivets."
	createIssueDocument(t, rig.handler, producer, "plan.md",
		":::plan_task{#"+task+" role=\"implementer\"}\nPrepare the input.\n:::\n")
	ref := "dispatch://" + producer + "/artifact/plan-md#b-" + task
	plan := createIssueDocument(t, rig.handler, consumer, "plan.md",
		":::plan_task{#assemble role=\"implementer\" needs=\""+ref+"\"}\n"+visible+"\n:::\n")
	prose := createIssueDocument(t, rig.handler, consumer, "notes.md", "The recorded word is "+task+".")
	settleServed(t, rig.served)
	readsPlan := func(t *testing.T, token string) {
		t.Helper()
		for _, probe := range []struct {
			phrase string
			want   string
		}{{task, prose.ID}, {"juniper copper rivets", plan.ID}} {
			path := "/api/v1/search/results?" + url.Values{
				"q": {strconv.Quote(probe.phrase)}, "kind": {"document"},
				"project": {brokerTestProject}, "keywords_only": {"true"},
			}.Encode()
			response := rig.send(t, token, http.MethodGet, path, nil)
			requireTaken(t, "search the public documents", response, http.StatusOK)
			answer := decodeBody[displaymodel.SearchResponse](t, response)
			if answer.Total != 1 || answer.Reachable != 1 || len(answer.Results) != 1 || answer.Results[0].ID != probe.want {
				t.Errorf("search for %q returned total %d, reachable %d and %d results, want only document %s",
					probe.phrase, answer.Total, answer.Reachable, len(answer.Results), probe.want)
			}
		}
	}
	t.Run("before-privacy-change", func(t *testing.T) { readsPlan(t, scopedToken) })
	rig.makePrivate(t)
	producerPath := "/api/v1/issues/" + producer
	requireTaken(t, "outsider can no longer read the producer",
		rig.send(t, scopedToken, http.MethodGet, producerPath, nil), http.StatusNotFound)
	requireTaken(t, "authorized reader can still read the producer",
		rig.send(t, namingToken, http.MethodGet, producerPath, nil), http.StatusOK)
	t.Run("outsider-after-privacy-change", func(t *testing.T) { readsPlan(t, scopedToken) })
	t.Run("authorized-after-privacy-change", func(t *testing.T) {
		readsPlan(t, namingToken)
		document := rig.send(t, namingToken, http.MethodGet, "/api/v1/artifacts/"+plan.ID+"/versions/1", nil)
		requireTaken(t, "read the authorized binding", document, http.StatusOK)
		if markdown := decodeBody[versionBlocksAnswer](t, document).Markdown; !strings.Contains(markdown, ref) {
			t.Fatalf("authorized plan read lost the original binding %q", ref)
		}
	})
}

func TestSelectedPlanBlockIDsUseStoredHistory(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	const tasks = ":::plan_task{#steady steps=\"tester\"}\nReview this change.\n:::\n\n" +
		":::plan_task{#retyped steps=\"tester\"}\nTest this change.\n:::\n"
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", tasks)
	retyped := strings.Replace(tasks, `plan_task{#retyped steps="tester"}`, "requirement{#retyped}", 1)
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

var versionBlocksFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks")

func manifestAsOf(t *testing.T, version int) []byte {
	t.Helper()
	manifest, err := pmdoc.ManifestAsOfForTest(version)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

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
// (pmdoc.AdmitDeclared), naming the declaration and the version it reads. The test changes the
// manifest, a package variable, so it stays serial.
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
		fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", n, n-1))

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
// build refuses the declaration before it parses the version (pmdoc.AdmitDeclared), naming the
// declaration and the version it reads. The test changes the manifest, a package variable, so it
// stays serial.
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
		fmt.Sprintf("the version declares schema version %d, and this build reads schema version %d and below", n, n-1))

	requireCommittedFixture(t, versionBlocksFixtures, "plan-with-owner.json", read.Body.Bytes(), sameVersionRead)
}

const paragraphsOnlyManifest = 19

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

func blocksBesideTheirTokens(blocks []model.ArtifactBlock) []model.ArtifactBlock {
	stripped := make([]model.ArtifactBlock, len(blocks))
	for index, block := range blocks {
		block.Token = ""
		stripped[index] = block
	}
	return stripped
}

func sameVersionRead(fixture, answer []byte) bool {
	var held, served versionBlocksAnswer
	if json.Unmarshal(fixture, &held) != nil || json.Unmarshal(answer, &served) != nil || held.Blocks == nil || served.Blocks == nil {
		return false
	}
	return held.Markdown == served.Markdown && reflect.DeepEqual(blocksBesideTheirTokens(*held.Blocks), blocksBesideTheirTokens(*served.Blocks))
}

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

const sizedPlanLists = " skills=\"[&#x22;developing-ci&#x22;]\" docs=\"[&#x22;README.md&#x22;]\""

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

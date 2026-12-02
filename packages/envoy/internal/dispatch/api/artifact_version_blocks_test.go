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

// versionBlocksFixtures holds, from this package's directory, the answers
// TestAVersionsBlocksCarryTheParentOfATaskBlock and TestAVersionsBlocksCarryTheOwnerOfATaskBlock
// commit, which -update (updateFixtures) rewrites: a version read that lists each task block's
// parent, an older build's refusal of it, and a version read that lists a task block's owner beside
// the parents of its parts. The daemon's tests read them through its real Dispatch client
// (packages/daemon/internal/dispatch/client_plan_test.go, and servedVersion in
// packages/daemon/internal/api/plan_test.go).
var versionBlocksFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks")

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
// version and document reads with include=blocks. This build, at block schema version 18, reads
// size from version 16 and creates it in the integer form only from 19 (pmdoc/schema/blocks.json),
// so it takes an upload of a size as the version-16 build of the release before does, 1h30m among
// them, and writes it as that build does (size="90m"). The same server, once the process creates
// what its manifest stages (pmdoc.CreateStagedForTest), as the build that creates size would,
// refuses a size that is no whole number of minutes from 1 to contracts.MinutesAttributeMax, the
// unit form among them, and writes the plain integer.
func TestAVersionReadListsTaskSizeSkillsAndDocs(t *testing.T) {
	// Not parallel: the hook that lets the second upload create size is process-wide.
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	want := map[string]string{"size": `90`, "skills": `"[\"developing-ci\"]"`, "docs": `"[\"README.md\"]"`}
	before := createIssueDocument(t, handler, issue.Key, "plan-before-the-raise.md", sizedPlanText("1h30m"))
	if live, _ := documentTexts(t, handler, before.ID); !strings.Contains(live, ` size="90m" `) {
		t.Errorf("the text read of the plan uploaded with size=\"1h30m\" answers:\n%s\nwant the size written as size=\"90m\"", live)
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + before.ID + "/blocks",
		"/api/v1/artifacts/" + before.ID + "/versions/1?blocks=true",
	} {
		if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
			t.Errorf("GET %s lists the task's attributes %v, want %v", target, got, want)
		}
	}
	testcleanup.Add(t, pmdoc.CreateStagedForTest())
	for _, size := range []string{"90m", "1h30m", "30s", "1.5", "-1", "+5", "0", fmt.Sprint(contracts.MinutesAttributeMax + 1)} {
		refused := postUpload(t, handler, issue.Key, map[string]any{"name": "plan.md", "content": sizedPlanText(size)})
		expectRefusal(t, "the upload of a task of size "+size, refused, http.StatusBadRequest, "INVALID_MARKDOWN", fmt.Sprintf("must be a whole number of minutes from 1 to %d", contracts.MinutesAttributeMax))
	}
	plan := createIssueDocument(t, handler, issue.Key, "plan.md", sizedPlanText("90"))
	for _, target := range []string{
		"/api/v1/artifacts/" + plan.ID + "/blocks",
		"/api/v1/artifacts/" + plan.ID + "/versions/1?blocks=true",
		"/api/v2/artifacts/" + plan.ID + "/versions/1?include=blocks",
		"/api/v2/artifacts/" + plan.ID + "?include=blocks",
	} {
		if got := servedTaskAttributes(t, handler, target); !maps.Equal(got, want) {
			t.Errorf("GET %s lists the task's attributes %v, want %v", target, got, want)
		}
	}
}

// A plan a build of block schema version 16 of the release before stored, at renderer version 9,
// holds its task's size as the total minutes followed by one `m` (size="90m"), any whole count
// (pmdoc's parseStoredTypedAttributeValue). Each read of that version lists the size as the JSON
// number of the count it spells, a count outside 1 to contracts.MinutesAttributeMax among them: GET
// /api/v1/artifacts/{id}/versions/{n}?blocks=true and /api/v2's version read with include=blocks.
// This build cannot create size yet, so it writes a size the document holds back in that stored
// form, and the document's text read spells it so, whether it serves the stored text or renders
// the document.
func TestAStoredUnitFormSizeReadsAsTheCountItSpells(t *testing.T) {
	// Not parallel: the hook that lets the upload create size is process-wide.
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createArtifactIssue(t, handler)
	stamp := pmdoc.RendererVersion
	for _, count := range []string{"90", "0", "12000"} {
		// Only a build that creates size writes one; the reads below are this build's.
		restore := pmdoc.CreateStagedForTest()
		testcleanup.Add(t, restore)
		plan := createIssueDocument(t, handler, issue.Key, "plan-"+count+".md", sizedPlanText("90"))
		restore()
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
		if count != "90" {
			continue
		}
		if live, _ := documentTexts(t, handler, plan.ID); !strings.Contains(live, ` size="90m" `) {
			t.Errorf("the text read of the plan stored with size=\"90m\" answers:\n%s\nwant the size written back as size=\"90m\"", live)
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

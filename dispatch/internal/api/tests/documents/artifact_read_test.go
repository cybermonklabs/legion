//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/files/filestest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

type artifactParts struct {
	ID              string
	IssueKey        *string `json:"issue_key"`
	Kind            string
	Markdown        *string
	Token           *string
	Asks            *json.RawMessage
	LatestVersion   *int               `json:"latest_version"`
	SelectedVersion *model.Version     `json:"selected_version"`
	Blocks          *[]json.RawMessage `json:"blocks"`
}

func readPartsOf(t *testing.T, handler http.Handler, id, query string) artifactParts {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+id+"?"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("?%s: %d %s", query, response.Code, response.Body)
	}
	return apitest.DecodeBody[artifactParts](t, response)
}

func uploadPicture(t *testing.T, handler http.Handler, owner, name string) model.Artifact {
	t.Helper()
	upload := apitest.MultipartRequest(t, handler, owner+"/artifacts", map[string]string{"name": name}, name, "image/png", apitest.PngBytes(name), "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload %s: %d %s", name, upload.Code, upload.Body)
	}
	return apitest.DecodeBody[struct{ Artifact model.Artifact }](t, upload).Artifact
}

func TestAnArtifactReadAnswersTheOneThingThatItIsAskedFor(t *testing.T) {
	t.Parallel()
	const secondText = ":::callout{kind=\"note\" title=\"\"}\nSecond.\n:::\n"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Files: filestest.NewMemory()})
	apitest.CreateReferenceAPIProject(t, handler, "READ")
	issue := apitest.CreateSpecIssue(t, handler, "READ", "The spec.\n")
	notes := testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", "First.\n")
	testserver.UploadIssueDocument(t, handler, issue.Key, "notes.md", secondText)
	testserver.SettlePendingDocuments(t, database, served)
	picture := uploadPicture(t, handler, "/api/v1/issues/"+issue.Key, "shot.png")

	read := func(query string) artifactParts {
		t.Helper()
		return readPartsOf(t, handler, notes.ID, query)
	}
	if live := read("include=text"); live.ID != notes.ID || live.Markdown == nil || !strings.Contains(*live.Markdown, "Second.") || live.Token == nil ||
		live.SelectedVersion != nil || live.Blocks != nil {
		t.Errorf("the live text: %+v, want the newest text with its token and no other part", live)
	}
	first := read("version=1&include=text")
	if first.Markdown == nil || *first.Markdown != "First.\n" || first.SelectedVersion == nil || first.SelectedVersion.Number != 1 ||
		first.LatestVersion == nil || *first.LatestVersion != 2 || first.Token != nil || first.Asks != nil {
		t.Errorf("version 1: %+v, want its own text and its record beside the row of today, and no token", first)
	}
	if bare := read("version=1"); bare.Markdown != nil || bare.SelectedVersion == nil || bare.SelectedVersion.Number != 1 {
		t.Errorf("version 1 with nothing asked of it: %+v, want its record alone", bare)
	}
	if both := read("version=2&include=text,blocks"); both.Markdown == nil || !strings.Contains(*both.Markdown, "Second.") || both.Blocks == nil || len(*both.Blocks) != 1 {
		t.Errorf("version 2: %+v, want its text and its one block", both)
	}

	for _, refused := range []struct {
		document, query string
		status          int
		code            apicode.Code
		names           string
	}{
		{notes.ID, "include=task_identities&version=1", 400, apicode.InvalidInput, "include=blocks"},
		{notes.ID, "include=task_identities,blocks", 400, apicode.InvalidInput, "version"},
		{notes.ID, "version=0", 400, apicode.InvalidQuery, "version"},
		{notes.ID, "version=3", 404, apicode.VersionNotFound, "3"},
		{picture.ID, "version=2", 404, apicode.VersionNotFound, "2"},
		{apitest.MissingDocument, "version=1", 404, apicode.ArtifactNotFound, ""},
	} {
		requireReadRefused(t, handler, refused.document, refused.query, refused.status, refused.code, refused.names)
	}
}

func requireReadRefused(t *testing.T, handler http.Handler, id, query string, status int, code apicode.Code, names string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+id+"?"+query, nil, "alice")
	if refusal := apitest.GateRefusalOf(response); response.Code != status || refusal.Code != code.Name() || !strings.Contains(response.Body.String(), names) {
		t.Errorf("?%s: %d %s, want %d %s that names %q", query, response.Code, response.Body, status, code.Name(), names)
	}
}

// TestAPlainArtifactReadHoldsNoPartThatWasNotAskedFor: a caller that sends none of the keys for a
// part reads the row that the lists of artifacts hold, and no member beside it.
func TestAPlainArtifactReadHoldsNoPartThatWasNotAskedFor(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	apitest.CreateReferenceAPIProject(t, handler, "PLAIN")
	issue := apitest.CreateSpecIssue(t, handler, "PLAIN", "The spec.\n")
	picture := uploadPicture(t, handler, "/api/v1/issues/"+issue.Key, "shot.png")
	row := reflect.TypeFor[documentkit.ArtifactV2]()
	var members []string
	for index := range row.NumField() {
		name, _, _ := strings.Cut(row.Field(index).Tag.Get("json"), ",")
		members = append(members, name)
	}
	for _, id := range []string{issue.PrimaryArtifactID, picture.ID} {
		for _, query := range []string{"", "include=text", "include=blocks", "include=text,blocks"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+id+"?"+query, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("?%s: %d %s", query, response.Code, response.Body)
			}
			for member := range apitest.DecodeBody[map[string]json.RawMessage](t, response) {
				if !slices.Contains(members, member) {
					t.Errorf("?%s: the answer holds %q, which no row of an artifact has", query, member)
				}
			}
		}
	}
}

// TestAPlanIsReadWithItsIssueAndItsBlocksInOneRequest holds the read of the Legion daemon, which
// slices the Markdown at the ranges of the blocks and takes each name below.
func TestAPlanIsReadWithItsIssueAndItsBlocksInOneRequest(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	const tasks = "Intro.\n\n:::plan_task{#steady steps=\"tester\"}\nReview this change.\n:::\n\n" +
		":::plan_task{#retyped steps=\"tester\"}\nTest this change.\n:::\n"
	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md", tasks)
	apitest.SeedExec(t, database, "plan history with a gap", `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2), ($1, 3, $3), ($1, 5, $4)
	`, plan.ID, strings.Replace(tasks, "Review this change.", "Review the new diff.", 1),
		strings.Replace(tasks, `plan_task{#retyped steps="tester"}`, "requirement{#retyped}", 1), tasks)
	type planBlock struct {
		ID         string
		BlockID    string `json:"block_id"`
		Type       string
		From, To   int
		Attributes []struct{ Name, Value string }
	}
	type versionOfToday struct {
		Number   int
		Markdown string
		Blocks   []json.RawMessage
	}
	identified := 0
	for _, number := range []int{1, 2, 3, 5} {
		read := readPartsOf(t, handler, plan.ID, fmt.Sprintf("version=%d&include=text,blocks,task_identities", number))
		today := apitest.DecodeBody[versionOfToday](t, apitest.DispatchRequest(t, handler, http.MethodGet,
			fmt.Sprintf("/api/v2/artifacts/%s/versions/%d?include=blocks&task-identities=true", plan.ID, number), nil, "alice"))
		if read.SelectedVersion == nil || read.SelectedVersion.Number != number || read.IssueKey == nil || *read.IssueKey != issue.Key || read.Kind != "doc" {
			t.Errorf("version %d: selected_version %+v, issue_key %v, kind %q: want the version that was asked for, and the issue %s of a doc", number, read.SelectedVersion, read.IssueKey, read.Kind, issue.Key)
		}
		if read.Markdown == nil || *read.Markdown != today.Markdown || read.Blocks == nil || len(*read.Blocks) != 2 || !reflect.DeepEqual(*read.Blocks, today.Blocks) {
			t.Fatalf("version %d: markdown %v, blocks %s, want those of the version's own address: %q %s", number, read.Markdown, read.Blocks, today.Markdown, today.Blocks)
		}
		for _, raw := range *read.Blocks {
			var block planBlock
			if err := json.Unmarshal(raw, &block); err != nil {
				t.Fatalf("version %d: decode the block %s: %v", number, raw, err)
			}
			if held := (*read.Markdown)[block.From:block.To]; !strings.HasPrefix(held, ":::"+block.Type+"{#"+block.ID) || !strings.HasSuffix(strings.TrimRight(held, "\n"), ":::") {
				t.Errorf("version %d: the range of block %s holds %q, want that block alone", number, block.ID, held)
			}
			if block.Type != "plan_task" {
				continue
			}
			identified++
			if !strings.HasPrefix(block.BlockID, plan.RefKey+"#"+block.ID+"@") || len(block.Attributes) == 0 || block.Attributes[0].Name != "steps" || block.Attributes[0].Value != "tester" {
				t.Errorf("version %d: the task %s, want its address with the version that its run began at, and its steps as a name and a value", number, raw)
			}
		}
	}
	if identified != 7 {
		t.Errorf("%d plan tasks were read, want 7", identified)
	}
	requireReadRefused(t, handler, plan.ID, "version=4&include=text,blocks,task_identities", 404, apicode.VersionNotFound, "4")
}

// TestAVersionWithNoBlocksIsToldFromOneThatCannotHaveThem: an empty list is a document that holds no
// typed block, and a picture has neither member, so a reader does not take the one for the other.
func TestAVersionWithNoBlocksIsToldFromOneThatCannotHaveThem(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	apitest.CreateReferenceAPIProject(t, handler, "BLOCKS")
	issue := apitest.CreateSpecIssue(t, handler, "BLOCKS", "The spec.\n")
	picture := uploadPicture(t, handler, "/api/v1/issues/"+issue.Key, "shot.png")
	const query = "version=1&include=text,blocks"
	if prose := readPartsOf(t, handler, issue.PrimaryArtifactID, query); prose.Markdown == nil || prose.Blocks == nil || len(*prose.Blocks) != 0 {
		t.Errorf("a document with no typed block: markdown %v, blocks %v, want its text and an empty list", prose.Markdown, prose.Blocks)
	}
	shot := readPartsOf(t, handler, picture.ID, query)
	if shot.Kind != "image" || shot.Markdown != nil || shot.Blocks != nil || shot.SelectedVersion == nil || shot.SelectedVersion.Number != 1 ||
		shot.IssueKey == nil || *shot.IssueKey != issue.Key {
		t.Errorf("a picture: %+v, want its version and its issue, with no markdown and no blocks", shot)
	}
}

func TestAnArtifactReadAtAPastTimeHoldsTheVersionsOfThatTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "PAST", "A document at a cut", "The spec.\n")
	notes := testserver.UploadIssueDocument(t, rig.Handler, issue.Key, "notes.md", "First.\n").ID
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	testserver.UploadIssueDocument(t, rig.Handler, issue.Key, "notes.md", "Second.\n")
	rig.Settle(t)
	reader, token := rig.Callers(t)[1], rig.CutCaller(t, cut)
	for _, sent := range []struct {
		query       string
		status      int
		code, tells string
	}{
		{"include=text", 200, "", "First."},
		{"version=1&include=text", 200, "", "First."},
		{"version=2&include=text", 404, apicode.VersionNotFound.Name(), ""},
	} {
		target := "/api/v2/artifacts/" + notes + "?" + sent.query
		for who, answer := range map[string]apitest.AsOfAnswer{
			"with as_of":       rig.Read(t, reader, testserver.WithAsOf(t, target, cut), false),
			"with a cut token": rig.Read(t, token, target, false),
		} {
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal(answer.Body, &refusal)
			if answer.Status != sent.status || refusal.Code != sent.code || !strings.Contains(string(answer.Body), sent.tells) {
				t.Errorf("%s %s: %d %s, want %d %s that tells %q", target, who, answer.Status, answer.Body, sent.status, sent.code, sent.tells)
			}
		}
	}
}

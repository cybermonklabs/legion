//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type VersionBlocksAnswer struct {
	Markdown string                 `json:"markdown"`
	Number   int                    `json:"number"`
	SHA256   *string                `json:"sha256"`
	Size     *int                   `json:"size"`
	Blocks   *[]model.ArtifactBlock `json:"blocks"`
}

func EditToVersion(t *testing.T, handler http.Handler, artifactID string, version int, op map[string]any) {
	t.Helper()
	EditToVersionFrom(t, handler, artifactID, version, nil, op)
}

// EditToVersionFrom is EditToVersion with the precondition that the caller read.
func EditToVersionFrom(t *testing.T, handler http.Handler, artifactID string, version int, precondition map[string]string, op map[string]any) {
	t.Helper()
	body := map[string]any{"ops": []map[string]any{op}}
	if precondition != nil {
		body["precondition"] = precondition
	}
	if edited := EditDocument(t, handler, artifactID, body); edited.Code != http.StatusOK {
		t.Fatalf("edit %+v: status=%d body=%s", op, edited.Code, edited.Body.String())
	}
	written := DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID+"/versions/"+strconv.Itoa(version), nil, "alice")
	if written.Code != http.StatusOK {
		t.Fatalf("the edit %+v wrote no version %d: status=%d body=%s", op, version, written.Code, written.Body.String())
	}
}

// DocumentBlocks is every block of the live document, in the order of the document.
func DocumentBlocks(t testing.TB, handler http.Handler, artifactID, login string) []model.ArtifactBlock {
	t.Helper()
	path := "/api/v2/artifacts/" + artifactID + "?include=blocks"
	response := DispatchRequest(t, handler, http.MethodGet, path, nil, login)
	read := DecodeBody[struct {
		ID     string                 `json:"id"`
		Blocks *[]model.ArtifactBlock `json:"blocks"`
	}](t, response)
	if response.Code != http.StatusOK || read.ID != artifactID || read.Blocks == nil {
		t.Fatalf("GET %s: status=%d body=%s, want 200 with the document and its blocks", path, response.Code, response.Body.String())
	}
	return *read.Blocks
}

func ReadVersionBlocks(t *testing.T, handler http.Handler, target string) VersionBlocksAnswer {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	answer := DecodeBody[VersionBlocksAnswer](t, response)
	if answer.Blocks == nil {
		t.Fatalf("GET %s answers no blocks key: %s", target, response.Body.String())
	}
	return answer
}

func OnlyBlock(t *testing.T, answer VersionBlocksAnswer, typ string) model.ArtifactBlock {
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

func RequireTaskAttribute(t *testing.T, what string, answer VersionBlocksAnswer, name string, kind pmdoc.BlockAttributeKind, want map[string]string) {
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

func RequireCommittedFixture(t *testing.T, dir, name string, answer []byte, same func(fixture, answer []byte) bool) {
	t.Helper()
	path := filepath.Join(dir, name)
	var indented bytes.Buffer
	if err := json.Indent(&indented, bytes.TrimSpace(answer), "", "  "); err != nil {
		t.Fatalf("indent the answer for %s: %v", name, err)
	}
	indented.WriteByte('\n')
	if *UpdateFixtures {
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

func ManifestAsOf(t *testing.T, version int) []byte {
	t.Helper()
	manifest, err := pmdoc.ManifestAsOfForTest(version)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

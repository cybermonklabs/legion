//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	savedBlock   = "r1"
	removedBlock = "removed"
)

type blockHistory struct {
	issue, artifact string
	texts           []string
}

func savedBlockText(words string) string {
	return ":::requirement{#" + savedBlock + "}\n" + words + "\n:::"
}

// save writes the document's next version through p, with the block saying words, or without the
// block for removedBlock.
func (h *blockHistory) save(t *testing.T, p *dispatchProcess, database *store.Store, project, words string) {
	t.Helper()
	version := len(h.texts) + 1
	markdown, text := fmt.Sprintf("# A block saved in turn\n\nVersion %d.\n", version), removedBlock
	if words != removedBlock {
		text = savedBlockText(words)
		markdown += "\n" + text + "\n"
	}
	if h.issue == "" {
		h.issue, h.artifact = createDocument(t, p, project, "Saved in turn: "+words, markdown)
	} else {
		owner := "/api/v1/issues/" + h.issue + "/artifacts"
		if _, number := uploadText(t, p, owner, "spec.md", markdown, p.uploadBase(t, owner, "spec.md")); number != version {
			t.Fatalf("the save of %s wrote version %d, want %d", h.issue, number, version)
		}
	}
	h.texts = append(h.texts, text)
	testwait.Until(t, fmt.Sprintf("version %d of %s to be indexed", version, h.issue), func() (bool, bool) {
		var indexed bool
		if err := database.Pool.QueryRow(testwait.ReadingContext(t),
			`select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $2)`, h.artifact, version).Scan(&indexed); err != nil {
			t.Fatalf("read whether version %d of %s is indexed: %v", version, h.issue, err)
		}
		return indexed, indexed
	})
}

func (h *blockHistory) requireRead(t *testing.T, p *dispatchProcess, reader string, version int) {
	t.Helper()
	ref := fmt.Sprintf("dispatch://%s/spec#b-%s@v%d", h.issue, savedBlock, version)
	answer := p.send(t, http.MethodGet, "/api/v1/references?"+url.Values{"to": {ref}}.Encode(), "", asUser(dispatchTestLogin))
	got := ""
	switch {
	case answer.status == http.StatusOK:
		var read struct {
			Node struct {
				Pin struct {
					Text string `json:"text"`
				} `json:"pin"`
			} `json:"node"`
		}
		if err := json.Unmarshal(answer.body, &read); err != nil {
			t.Fatalf("decode the %s's answer for %s: %v: %s", reader, ref, err, answer.body)
		}
		got = read.Node.Pin.Text
	case answer.status == http.StatusNotFound && strings.Contains(string(answer.body), fmt.Sprintf("at version %d", version)):
		got = removedBlock
	default:
		t.Fatalf("the %s's read of %s: %s", reader, ref, answer)
	}
	if want := h.texts[version-1]; got != want {
		t.Errorf("the %s reads %s as\n%s\nwant\n%s", reader, ref, got, want)
	}
}

// TestTwoBuildsSaveTheBlocksOfADocumentInTurn: the previous release writes a block's text to the
// table and this build writes it through document_block_text_store. Each build saves, changes,
// removes and restores the block after the other, and both read each version's text. Then the table
// takes the view's name and column, as a later release gives it, and this build still saves.
func TestTwoBuildsSaveTheBlocksOfADocumentInTurn(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	env := map[string]string{blockIndexWakeSetting: "1"}
	previous, current := builds.startPrevious(t, env), builds.startCurrent(t, env)
	servers := []*dispatchProcess{previous, current}
	project := uniqueProjectKey(t, "BT")
	previous.createProject(t, project, "Blocks saved in turn")

	const documents, saves = 20, 10
	t.Run("in turn", func(t *testing.T) {
		for document := range documents {
			t.Run(fmt.Sprintf("document %d", document), func(t *testing.T) {
				t.Parallel()
				var history blockHistory
				for save := range saves {
					words := fmt.Sprintf("Document %d says %d.", document, save)
					if save%4 == 2 {
						words = removedBlock
					}
					history.save(t, servers[(document+save)%len(servers)], builds.database, project, words)
					for _, reader := range servers {
						history.requireRead(t, reader, builds.buildName(reader), save+1)
						history.requireRead(t, reader, builds.buildName(reader), save/2+1)
					}
				}
			})
		}
	})

	previous.Terminate(t)
	previous.WaitExit(t, "SIGTERM")
	if _, err := builds.database.Pool.Exec(testwait.Context(t), `
		begin;
		drop view document_block_text_store;
		alter table document_block_texts rename to document_block_text_store;
		alter table document_block_text_store rename column text to kept_text;
		commit`); err != nil {
		t.Fatalf("give the table the name and the column of the view: %v", err)
	}
	var history blockHistory
	for _, words := range []string{"Saved after the rename.", "Changed after the rename.", removedBlock, "Restored after the rename."} {
		history.save(t, current, builds.database, project, words)
	}
	current.call(t, http.MethodPost, "/api/v1/artifacts/"+history.artifact+"/_test/block-cut",
		jsonBody(t, map[string]string{"block_id": savedBlock, "excerpt": "Cut", "text": savedBlockText("Cut after the rename.")}), http.StatusOK)
	history.texts[len(history.texts)-1] = savedBlockText("Cut after the rename.")
	for version := range history.texts {
		history.requireRead(t, current, builds.currentName(), version+1)
	}
}

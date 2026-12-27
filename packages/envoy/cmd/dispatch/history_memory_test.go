//go:build memory

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	historyVersions     = 64
	historyVersionBytes = 1_000_000
)

func TestAStoredHistoryCostsAColdReadOnlyTheDocumentItLeaves(t *testing.T) {
	t.Parallel()
	requireMemoryLinux(t)
	words := make([]string, 0, 600)
	for index := range 600 {
		words = append(words, fmt.Sprintf("w%03d", index))
	}
	spec := "Before sentinel.\n\n" + strings.Join(words, " ") + "\n"
	histories := []struct {
		name  string
		write func(t *testing.T, server *memoryServer) createdIssue
		rest  func(t *testing.T, memory *memoryHarness, issue createdIssue)
		holds func(t *testing.T, marks map[string]any)
		live  bool
	}{
		{
			name: "five hundred 400-byte replies to one anchored comment",
			write: func(t *testing.T, server *memoryServer) createdIssue {
				issue := server.createIssue(t, "History of replies", spec)
				var root struct{ ID string }
				created := server.comment(t, issue.Key, map[string]any{"body": "root", "anchor": map[string]any{"artifact": "spec", "quote": words[0]}})
				if err := json.Unmarshal(created.body, &root); err != nil || root.ID == "" {
					t.Fatalf("decode the root comment: %v %.300s", err, created.body)
				}
				for index := range 500 {
					server.comment(t, issue.Key, map[string]any{"body": strings.Repeat("r", 396) + fmt.Sprintf("%04d", index), "reply_to": root.ID})
				}
				return issue
			},
			holds: func(t *testing.T, marks map[string]any) {
				for _, value := range marks {
					record, _ := value.(map[string]any)
					if replies, _ := record["replies"].([]any); len(replies) == 500 {
						return
					}
				}
				t.Fatalf("no margin record holds the thread's 500 replies: %d records", len(marks))
			},
		},
		{
			name: "sixty-four 1 MB versions of one document",
			write: func(t *testing.T, server *memoryServer) createdIssue {
				issue := server.createIssue(t, "History of versions", "Before sentinel.\n")
				server.uploadHistoryVersion(t, issue, 0)
				return issue
			},
			rest: func(t *testing.T, memory *memoryHarness, issue createdIssue) {
				artifactID := issue.PrimaryArtifactID
				memory.appendHistoryVersions(t, artifactID, 1, historyVersions-1)
				writer := memory.startWriter(t, "GOGC=200")
				writer.uploadHistoryVersion(t, issue, historyVersions-1)
				memory.waitForSettled(t, artifactID)
				writer.kill(t)
				updates, stored := memory.storedUpdates(t, artifactID), memory.storedUpdateBytes(t, artifactID)
				if updates < historyVersions || stored < historyVersions*historyVersionBytes {
					t.Fatalf("the log holds %d updates of %d bytes, want at least the %d versions of %d bytes each", updates, stored, historyVersions, historyVersionBytes)
				}
			},
			holds: func(*testing.T, map[string]any) {},
		},
		{
			name: "thirty-two suggestions of 28 KB",
			write: func(t *testing.T, server *memoryServer) createdIssue {
				issue := server.createIssue(t, "History of suggestions", spec)
				replacement := strings.Repeat("word ", 5_600)
				for index := range 32 {
					server.comment(t, issue.Key, map[string]any{
						"body": "s", "anchor": map[string]any{"artifact": "spec", "quote": words[index]},
						"suggestion": map[string]any{"replace_with": replacement},
					})
				}
				return issue
			},
			holds: func(t *testing.T, marks map[string]any) {
				suggestions := 0
				for _, value := range marks {
					record, _ := value.(map[string]any)
					if content, _ := record["content"].(string); len(content) == 28_000 {
						suggestions++
					}
				}
				if suggestions != 32 {
					t.Fatalf("%d margin records hold a suggestion's 28 KB replace_with, want 32", suggestions)
				}
			},
			live: true,
		},
	}
	for _, history := range histories {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			run := memorySnapshotRunKey(t)
			writes := memorySnapshotFromSeed(t, "writes "+history.name+" "+run, func(t *testing.T, memory *memoryHarness) createdIssue {
				t.Logf("building the log of the history %q", history.name)
				writer := memory.startWriter(t, "GOGC=200")
				issue := history.write(t, writer)
				artifactID := issue.PrimaryArtifactID
				memory.waitForSettled(t, artifactID)
				writer.kill(t)
				if history.rest != nil {
					history.rest(t, memory, issue)
				}
				t.Logf("stored before reading: %d bytes", memory.storedUpdateBytes(t, artifactID))
				return issue
			})
			textDB, issue := writes.open(t)
			artifactID := issue.PrimaryArtifactID
			dispatchSlots.reserve(t, 2)

			recordRead := func(name string, peak int64) {
				t.Logf("a cold %s: %d MiB above idle", name, peak>>20)
				if !history.live && peak > requestMemoryBound {
					t.Errorf("a cold %s held %d MiB above idle, want at most %d MiB", name, peak>>20, requestMemoryBound>>20)
				}
			}
			group := atOnce(t)
			textRead := &memoryWindow{
				name: "GET /text", harness: textDB, kill: true,
				during: func(p *memoryServer) error {
					_, err := p.tryText(artifactID)
					return err
				},
			}
			group.start(textRead)
			afterWebsocket := memorySnapshot(t, "after websocket "+run, &writes.built, func(t *testing.T, memory *memoryHarness) struct{} {
				cold := memory.start(t)
				peak := cold.peakAboveIdle(t, func() { cold.loadOverWebsocket(t, artifactID) })
				cold.kill(t)
				recordRead("a websocket load", peak)
				return struct{}{}
			})
			memory, _ := afterWebsocket.open(t)
			edit := &memoryWindow{
				name: "a one-word edit", harness: memory, kill: true,
				during: func(p *memoryServer) error {
					answer, err := p.tryEdit(artifactID, sentinelEdit)
					if err != nil {
						return err
					}
					if answer.status != http.StatusOK {
						return fmt.Errorf("edit: status %d body %.300s", answer.status, answer.body)
					}
					return memory.tryWaitForSettled(p.waitCtx, p.testName, artifactID)
				},
			}
			group.start(edit)
			group.waitFor(edit)
			recordRead(edit.name, edit.peak)

			holder := memory.start(t)
			holder.loadOverWebsocket(t, artifactID)
			text := holder.text(t, artifactID)
			if !strings.HasPrefix(text, "Before marker.") {
				t.Fatalf("the edited document reads %.80q, want it to open with the edit", text)
			}
			memory.backdateUpdates(t, artifactID)
			holder.stop(t)
			stored := memory.storedUpdateBytes(t, artifactID)
			state, marks := memory.foldedState(t, artifactID)
			t.Logf("stored after compaction: %d bytes; the document's state: %d bytes", stored, state)
			if bound := state + state/10 + 64<<10; stored > bound {
				t.Errorf("compaction left %d bytes stored, want about the document's %d-byte state, at most %d", stored, state, bound)
			}
			reader := memory.start(t)
			if got := reader.text(t, artifactID); got != text {
				t.Fatalf("the compacted document reads %.80q, want %.80q", got, text)
			}
			reader.kill(t)
			history.holds(t, marks)
			group.wait()
			recordRead(textRead.name, textRead.peak)
		})
	}
}

func historyVersion(index int) string {
	markdown := "Before sentinel.\n\n" + strings.Repeat(fmt.Sprintf("v%03d ", index), historyVersionBytes/5)
	return markdown[:historyVersionBytes]
}

func (p *memoryServer) uploadHistoryVersion(t *testing.T, issue createdIssue, index int) {
	t.Helper()
	upload, err := p.tryUploadNamed("json", issue.Key, "spec.md", historyVersion(index))
	if err != nil {
		t.Fatal(err)
	}
	if upload.status != http.StatusCreated {
		t.Fatalf("upload %d: status %d body %.300s", index, upload.status, upload.body)
	}
}

// appendHistoryVersions stores the versions from first up to end in the log and among the saved
// versions, as uploads do. It leaves out the events, block texts and search rows of an upload,
// which take most of its time and which no cold read loads. No server may hold the document open.
func (h *memoryHarness) appendHistoryVersions(t *testing.T, artifactID string, first, end int) {
	t.Helper()
	ctx := t.Context()
	versioned := docs.NewPgVersioned(h.database)
	loaded, err := versioned.Load(ctx, artifactID)
	if err != nil {
		t.Fatalf("load the document before its versions: %v", err)
	}
	document := crdt.New()
	if err := crdt.ApplyUpdateV1(document, loaded.Update, nil); err != nil {
		t.Fatalf("decode the document before its versions: %v", err)
	}
	fragment := document.GetXmlFragment("prosemirror")
	for index := first; index < end; index++ {
		tree, err := pmdoc.Parse(historyVersion(index))
		if err != nil {
			t.Fatalf("parse version %d: %v", index, err)
		}
		markdown, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("render version %d: %v", index, err)
		}
		before := document.StateVector()
		if err := document.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			t.Fatalf("write version %d: %v", index, err)
		}
		if _, err := versioned.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(document, before)); err != nil {
			t.Fatalf("append version %d: %v", index, err)
		}
		if _, err := h.database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown)
			select $1, max(number) + 1, $2 from artifact_versions where artifact_id = $1
		`, artifactID, markdown); err != nil {
			t.Fatalf("save version %d: %v", index, err)
		}
	}
}

func (p *memoryServer) comment(t *testing.T, issue string, body map[string]any) response {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the comment: %v", err)
	}
	answer := p.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", "application/json", bytes.NewReader(encoded), http.Header{"X-Dispatch-User": {"alice"}})
	if answer.status != http.StatusCreated {
		t.Fatalf("comment: status %d body %.300s", answer.status, answer.body)
	}
	return answer
}

func (p *memoryServer) kill(t *testing.T) {
	t.Helper()
	if err := p.tryEnd(t, true); err != nil {
		t.Fatal(err)
	}
}

func (h *memoryHarness) storedUpdates(t *testing.T, artifactID string) int {
	t.Helper()
	var updates int
	if err := h.database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&updates); err != nil {
		t.Fatalf("count the stored updates: %v", err)
	}
	return updates
}

func (h *memoryHarness) storedUpdateBytes(t *testing.T, artifactID string) int {
	t.Helper()
	var stored int
	if err := h.database.Pool.QueryRow(context.Background(),
		`select coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1`, artifactID,
	).Scan(&stored); err != nil {
		t.Fatalf("measure the stored update log: %v", err)
	}
	return stored
}

func (h *memoryHarness) backdateUpdates(t *testing.T, artifactID string) {
	t.Helper()
	if _, err := h.database.Pool.Exec(context.Background(),
		`update doc_updates set created_at = now() - interval '1 hour' where artifact_id = $1`, artifactID,
	); err != nil {
		t.Fatalf("backdate the document's rows: %v", err)
	}
}

func (h *memoryHarness) foldedState(t *testing.T, artifactID string) (int, map[string]any) {
	t.Helper()
	rows, err := h.database.Pool.Query(context.Background(),
		`select update from doc_updates where artifact_id = $1 order by version`, artifactID)
	if err != nil {
		t.Fatalf("read the stored update log: %v", err)
	}
	defer rows.Close()
	doc := crdt.New()
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			t.Fatalf("scan a stored update: %v", err)
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("apply a stored update: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored update log: %v", err)
	}
	return len(crdt.EncodeStateAsUpdateV1(doc, nil)), doc.GetMap("marks").Entries()
}

//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestAStoredHistoryCostsAColdReadOnlyTheDocumentItLeaves(t *testing.T) {
	t.Parallel()
	requireMemoryLinux(t)
	words := make([]string, 0, 600)
	for index := range 600 {
		words = append(words, fmt.Sprintf("w%03d", index))
	}
	spec := "Before sentinel.\n\n" + strings.Join(words, " ") + "\n"
	// Each history declares the updates and the bytes its log must reach, and the row below
	// fails the build under either. Both floors are over the 32 MiB a fold buffers
	// (foldBufferBytes in //packages/envoy/internal/dispatch/docs:fold.go), so a cold read and
	// a compaction of these logs take the streamed branch of foldRead, which is the branch a
	// stored history of this size meets in production. Lowering a floor under 32 MiB moves
	// both off that branch.
	histories := []struct {
		name    string
		updates int
		bytes   int
		write   func(t *testing.T, memory *memoryHarness) createdIssue
		holds   func(t *testing.T, marks map[string]any)
		live    bool
	}{
		{
			name:    "four hundred 400-byte replies to one anchored comment",
			updates: 400, bytes: 34_000_000,
			write: func(t *testing.T, memory *memoryHarness) createdIssue {
				var root struct{ ID string }
				issue := memory.writeThroughServer(t, func(server *memoryServer) createdIssue {
					issue := server.createIssue(t, "History of replies", spec)
					created := server.comment(t, issue.Key, map[string]any{"body": "root", "anchor": map[string]any{"artifact": "spec", "quote": words[0]}})
					if err := json.Unmarshal(created.body, &root); err != nil || root.ID == "" {
						t.Fatalf("decode the root comment: %v %.300s", err, created.body)
					}
					server.comment(t, issue.Key, map[string]any{"body": replyBody(0), "reply_to": root.ID})
					return issue
				})
				memory.appendReplies(t, issue, 1, 399)
				return memory.writeThroughServer(t, func(server *memoryServer) createdIssue {
					server.comment(t, issue.Key, map[string]any{"body": replyBody(399), "reply_to": root.ID})
					return issue
				})
			},
			holds: func(t *testing.T, marks map[string]any) {
				for _, value := range marks {
					record, _ := value.(map[string]any)
					if replies, _ := record["replies"].([]any); len(replies) == 400 {
						return
					}
				}
				t.Fatalf("no margin record holds the thread's 400 replies: %d records", len(marks))
			},
		},
		{
			name:    "thirty-six 1 MB versions of one document",
			updates: 36, bytes: 36_000_000,
			write: func(t *testing.T, memory *memoryHarness) createdIssue {
				issue := memory.writeThroughServer(t, func(server *memoryServer) createdIssue {
					issue := server.createIssue(t, "History of versions", "Before sentinel.\n")
					server.uploadHistoryVersion(t, issue, 0)
					return issue
				})
				memory.appendHistoryVersions(t, issue.PrimaryArtifactID, 1, 35)
				return memory.writeThroughServer(t, func(server *memoryServer) createdIssue {
					server.uploadHistoryVersion(t, issue, 35)
					return issue
				})
			},
			holds: func(*testing.T, map[string]any) {},
		},
		{
			name: "thirty-two suggestions of 28 KB",
			write: func(t *testing.T, memory *memoryHarness) createdIssue {
				return memory.writeThroughServer(t, func(server *memoryServer) createdIssue {
					issue := server.createIssue(t, "History of suggestions", spec)
					replacement := strings.Repeat("word ", 5_600)
					for index := range 32 {
						server.comment(t, issue.Key, map[string]any{
							"body": "s", "anchor": map[string]any{"artifact": "spec", "quote": words[index]},
							"suggestion": map[string]any{"replace_with": replacement},
						})
					}
					return issue
				})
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
				issue := history.write(t, memory)
				updates, stored := memory.storedLog(t, issue.PrimaryArtifactID)
				t.Logf("stored before reading: %d updates, %d bytes", updates, stored)
				if updates < history.updates || stored < history.bytes {
					t.Fatalf("the log holds %d updates of %d bytes, want at least %d of %d bytes", updates, stored, history.updates, history.bytes)
				}
				return issue
			})
			textDB, issue := writes.open(t)
			artifactID := issue.PrimaryArtifactID
			dispatchSlots.reserve(t, 2)

			// What this catches is a read that retains the history behind the document, and
			// such a defect costs the read copies of the LOG, so the bound falls with the log
			// the row stores. Production's 256 MiB request bound stays the ceiling; three
			// times the row's declared log is tighter for both of the shortened rows, and
			// tighter at the old sizes too. The measured peaks are 13 to 32 MiB.
			holdBound := int64(requestMemoryBound)
			if history.bytes > 0 && int64(history.bytes)*3 < holdBound {
				holdBound = int64(history.bytes) * 3
			}
			recordRead := func(name string, peak int64) {
				t.Logf("a cold %s: %d MiB above idle", name, peak>>20)
				if !history.live && peak > holdBound {
					t.Errorf("a cold %s held %d MiB above idle, want at most %d MiB: production's request bound is %d MiB and this row's log is %d bytes, so a read that holds the history rather than the document it leaves is caught here", name, peak>>20, holdBound>>20, requestMemoryBound>>20, history.bytes)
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
			_, stored := memory.storedLog(t, artifactID)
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

func (h *memoryHarness) writeThroughServer(t *testing.T, write func(server *memoryServer) createdIssue) createdIssue {
	t.Helper()
	server := h.startWriter(t, "GOGC=200")
	issue := write(server)
	h.waitForSettled(t, issue.PrimaryArtifactID)
	server.kill(t)
	return issue
}

func replyBody(index int) string { return strings.Repeat("r", 396) + fmt.Sprintf("%04d", index) }

func (h *memoryHarness) appendReplies(t *testing.T, issue createdIssue, first, end int) {
	t.Helper()
	h.appendUpdates(t, issue.PrimaryArtifactID, end-first, func(document *crdt.Doc, index int) error {
		body := replyBody(first + index)
		if _, err := h.database.Pool.Exec(t.Context(), `
			insert into comments (issue_key, author, body, reply_to)
			select issue_key, author, $2, reply_to from comments
			where issue_key = $1 and reply_to is not null limit 1
		`, issue.Key, body); err != nil {
			return err
		}
		marks := document.GetMap("marks")
		for id, value := range marks.Entries() {
			record, _ := value.(map[string]any)
			replies, _ := record["replies"].([]any)
			if len(replies) == 0 {
				continue
			}
			reply := maps.Clone(replies[0].(map[string]any))
			reply["text"] = body
			record = maps.Clone(record)
			record["replies"] = append(slices.Clone(replies), reply)
			document.Transact(func(txn *crdt.Transaction) { marks.Set(txn, id, record) })
			return nil
		}
		return errors.New("no margin record holds a reply")
	})
}

func historyVersion(index int) string {
	longWordCheapToIndex := fmt.Sprintf("v%03d", index) + strings.Repeat("a", 35) + " "
	return ("Before sentinel.\n\n" + strings.Repeat(longWordCheapToIndex, 1_000_000/len(longWordCheapToIndex)))[:1_000_000]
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

func (h *memoryHarness) appendHistoryVersions(t *testing.T, artifactID string, first, end int) {
	t.Helper()
	h.appendUpdates(t, artifactID, end-first, func(document *crdt.Doc, index int) error {
		tree, err := pmdoc.Parse(historyVersion(first + index))
		if err != nil {
			return err
		}
		markdown, err := pmdoc.Render(tree)
		if err != nil {
			return err
		}
		fragment := document.GetXmlFragment("prosemirror")
		if err := document.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			return err
		}
		statement, args, err := dispatchversions.Insert(dispatchversions.InsertParams{
			Columns: "artifact_id, number", Values: "$1::uuid, max(number) + 1",
			From: "artifact_versions where artifact_id = $1::uuid", Args: []any{artifactID},
			Markdown: markdown, SchemaVersion: pmdoc.DocumentSince(tree), TaskRunStarts: map[string]int{},
		})
		if err != nil {
			return err
		}
		_, err = h.database.Pool.Exec(t.Context(), statement, args...)
		return err
	})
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

func (h *memoryHarness) appendUpdates(t *testing.T, artifactID string, count int, write func(document *crdt.Doc, index int) error) {
	t.Helper()
	versioned := docs.NewPgVersioned(h.database)
	loaded, err := versioned.Load(t.Context(), artifactID)
	if err != nil {
		t.Fatalf("load the document before its updates: %v", err)
	}
	document := crdt.New()
	if err := crdt.ApplyUpdateV1(document, loaded.Update, nil); err != nil {
		t.Fatalf("decode the document before its updates: %v", err)
	}
	for index := range count {
		before := document.StateVector()
		if err := write(document, index); err != nil {
			t.Fatalf("write update %d: %v", index, err)
		}
		if _, err := versioned.AppendUpdate(t.Context(), artifactID, crdt.EncodeStateAsUpdateV1(document, before)); err != nil {
			t.Fatalf("append update %d: %v", index, err)
		}
	}
}

func (h *memoryHarness) storedLog(t *testing.T, artifactID string) (updates, bytes int) {
	t.Helper()
	if err := h.database.Pool.QueryRow(context.Background(),
		`select count(*), coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1`, artifactID,
	).Scan(&updates, &bytes); err != nil {
		t.Fatalf("measure the stored update log: %v", err)
	}
	return updates, bytes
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

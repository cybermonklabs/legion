//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const gapParagraph = "The browser's marked paragraph."
const gapBlock = "browser-gap-block"
const gapCommentMark = "gap-comment-mark"
const gapAskMark = "gap-ask-mark"
const gapSummary = "The version queued behind the failed commit"

func holdGapRoom(t *testing.T, room string) (func(string), <-chan struct{}, func()) {
	t.Helper()
	reached, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	var once sync.Once
	return func(name string) {
		if name == room {
			once.Do(func() { close(reached); <-held })
		}
	}, reached, release
}

func gapRequest(t *testing.T, issue, artifact, kind string) *http.Request {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/" + kind + "s"
	var body any
	switch kind {
	case "comment":
		body = map[string]any{"body": "The queued comment remains readable.", "anchor": map[string]any{"artifact": artifact, "mark_id": gapCommentMark}}
	case "ask":
		body = map[string]any{"question": "Does the queued ask remain readable?", "anchor": map[string]any{"artifact": artifact, "mark_id": gapAskMark}}
	case "version":
		path = "/api/v1/artifacts/" + artifact + "/versions"
		body = map[string]any{"summary": gapSummary}
	default:
		t.Fatalf("unknown queued request %q", kind)
	}
	return withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), brokerTestPerson)
}

func typeGapParagraph(t *testing.T, peer *syncedPeer, withID bool) {
	t.Helper()
	peer.edit(t, func(tree *pmdoc.Node) error {
		paragraph, err := pmdoc.Parse(gapParagraph + "\n")
		if err != nil {
			return err
		}
		block := paragraph.Children[0]
		if withID {
			block.Attrs.BlockID = pmdoc.Some(gapBlock)
		} else {
			block.Attrs.BlockID = pmdoc.Attr[string]{}
		}
		block.Children[0].Marks = []pmdoc.Mark{
			{Type: string(docs.MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(gapCommentMark), By: pmdoc.Some("user:alice")}}},
			{Type: string(docs.MarkAsk), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(gapAskMark), By: pmdoc.Some("user:alice")}}},
		}
		tree.Children = append(tree.Children, block)
		return nil
	})
	peer.barrier(t)
}

func failGapCommit(t *testing.T, database *store.Store, artifact string, pid uint32) {
	t.Helper()
	seedExec(t, database, "install the deferred commit failure", `
		create function fail_gap_commit() returns trigger language plpgsql as $$
		begin
			if new.artifact_id::text = TG_ARGV[0] and pg_backend_pid()::text = TG_ARGV[1] then
				raise exception 'the served gap test fails this commit';
			end if;
			return new;
		end $$`)
	seedExec(t, database, "arm the deferred commit failure", fmt.Sprintf(`
		create constraint trigger fail_gap_commit after insert on doc_updates
		deferrable initially deferred for each row execute function fail_gap_commit('%s', '%d')`, artifact, pid))
}

func gapIDs(tree *pmdoc.Node) map[string]bool {
	ids := map[string]bool{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			ids[id] = true
		}
		return true
	})
	return ids
}

func requireGapRecords(t *testing.T, rig *refusedWriteRig, issue, artifact, kind string, answer *httptest.ResponseRecorder) {
	t.Helper()
	stored := loadStoredDocument(t, rig.database, artifact)
	text := renderDocument(t, stored)
	if !strings.Contains(text, "Stored before the commit.") || strings.Contains(text, "Only the failed live write.") {
		t.Errorf("stored document reads %q, want the original text and none of the failed live write", text)
	}
	ids := gapIDs(documentTree(t, stored))
	for _, table := range []string{"comments", "asks"} {
		rows, err := rig.database.Pool.Query(context.Background(), `select id::text, anchor from `+table+` where issue_key = $1 and anchor is not null`, issue)
		if err != nil {
			t.Fatal(err)
		}
		type anchoredRow struct {
			id     string
			anchor []byte
		}
		records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (anchoredRow, error) {
			var record anchoredRow
			err := row.Scan(&record.id, &record.anchor)
			return record, err
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			var anchor model.Anchor
			if err := json.Unmarshal(record.anchor, &anchor); err != nil {
				t.Fatal(err)
			}
			if anchor.BlockID != nil && !ids[*anchor.BlockID] {
				t.Errorf("STORED_UNSTORED_ID %s %s stores block %q absent from stored document", table, record.id, *anchor.BlockID)
			}
			read := rig.asPerson(t, http.MethodGet, "/api/v1/"+table+"/"+record.id, nil)
			if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "queued") {
				t.Errorf("read stored %s %s: status=%d body=%s", table, record.id, read.Code, read.Body.String())
			}
			t.Logf("stored %s %s anchor=%s", table, record.id, record.anchor)
		}
		if kind+"s" == table && answer.Code == http.StatusCreated && len(records) != 1 {
			t.Errorf("created %s has %d stored rows, want one", kind, len(records))
		}
	}
	rows, err := rig.database.Pool.Query(context.Background(), `select number, markdown, summary from artifact_versions where artifact_id = $1 order by number`, artifact)
	if err != nil {
		t.Fatal(err)
	}
	type versionRow struct {
		number   int
		markdown string
		summary  *string
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (versionRow, error) {
		var version versionRow
		err := row.Scan(&version.number, &version.markdown, &version.summary)
		return version, err
	})
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	for _, version := range versions {
		if version.summary == nil || *version.summary != gapSummary {
			continue
		}
		named++
		tree, err := pmdoc.Parse(version.markdown)
		if err != nil {
			t.Fatal(err)
		}
		for id := range gapIDs(tree) {
			if !ids[id] {
				t.Errorf("STORED_UNSTORED_ID version %d stores block %q absent from stored document", version.number, id)
			}
		}
		read := rig.asPerson(t, http.MethodGet, fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", artifact, version.number), nil)
		if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "Stored before the commit.") {
			t.Errorf("read stored version %d: status=%d body=%s", version.number, read.Code, read.Body.String())
		}
		t.Logf("stored version %d markdown=%q", version.number, version.markdown)
	}
	if kind == "version" && answer.Code == http.StatusCreated && named != 1 {
		t.Errorf("created named version has %d stored rows, want one", named)
	}
	t.Logf("queued %s answered %d %s; stored document=%q", kind, answer.Code, answer.Body.String(), text)
}

func TestServedRequestsQueuedBehindAFailedLiveWriteKeepStoredBlockIDs(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"refused", "failed"} {
		for _, kind := range []string{"comment", "ask", "version"} {
			t.Run(outcome+"/"+kind, func(t *testing.T) {
				rig := newRefusedWriteRig(t)
				issue := rig.issues[fenceTestProject]
				artifact := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "gap.md", "Stored before the commit.\n").Artifact.ID
				peer := connectBrowserPeer(t, rig.documents, artifact)
				testcleanup.Add(t, peer.close)
				if err := rig.documents.HoldRoomPersistenceUntilFlush(artifact, time.Hour); err != nil {
					t.Fatal(err)
				}
				typeGapParagraph(t, peer, true)
				writer, writerPID := rig.oneConnectionServer(t)
				waiting, waitingPID := rig.oneConnectionServer(t)
				if outcome == "failed" {
					failGapCommit(t, rig.database, artifact, writerPID)
				}
				if err := rig.documents.ArmLiveWritePause(artifact, docs.PauseAfterFirstAppend); err != nil {
					t.Fatal(err)
				}
				releaseWrite := sync.OnceFunc(func() { _, _ = rig.documents.ReleaseLiveWritePause(artifact, docs.PauseAfterFirstAppend) })
				testcleanup.Add(t, releaseWrite)
				failed := sentThrough(writer, rig.daemonWrite(t, http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", 2, map[string]any{
					"ops":   []model.EditOp{{Op: "insert", Markdown: "Only the failed live write.", After: "Stored before the commit."}},
					"actor": daemonSessionOf(fenceTestProject),
				}))
				if err := rig.documents.AwaitLiveWriteParked(testwait.Context(t), artifact, docs.PauseAfterFirstAppend); err != nil {
					t.Fatal(err)
				}
				var afterHook, evictionHook func(string)
				var atFailure <-chan struct{}
				var resumeFailure, reload func()
				afterHook, atFailure, resumeFailure = holdGapRoom(t, artifact)
				evictionHook, _, reload = holdGapRoom(t, artifact)
				rig.documents.AfterCommitFailedForTest(afterHook)
				rig.documents.BeforeFailedEvictionForTest(evictionHook)
				queued := sentThrough(waiting, gapRequest(t, issue, artifact, kind))
				awaitFenceLockWait(t, rig.database, waitingPID, store.OwnerLockNamespace, "the queued "+kind, queued)
				if outcome == "refused" {
					requireFenceAnswer(t, "raise before the live write's commit", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
				}
				releaseWrite()
				testwait.Receive(t, "the failed live write to release its room state", atFailure)
				testwait.Eventually(t, "the queued request to take the released owner lock", func() bool {
					var holds bool
					if err := rig.database.Pool.QueryRow(context.Background(), `select exists(select from pg_locks where pid=$1 and granted and locktype='advisory' and classid=$2::integer::oid and database=(select oid from pg_database where datname=current_database()))`, waitingPID, store.OwnerLockNamespace).Scan(&holds); err != nil {
						t.Fatal(err)
					}
					return holds
				})
				resumeFailure()
				answer := testwait.Receive(t, "the queued "+kind, queued)
				if answer.Code != http.StatusServiceUnavailable && answer.Code != http.StatusCreated {
					t.Errorf("queued %s: status=%d body=%s", kind, answer.Code, answer.Body.String())
				}
				writeAnswer := testwait.Receive(t, "the failed live write", failed)
				if outcome == "refused" {
					requireFenceRefusal(t, "the live write", writeAnswer, http.StatusConflict, contracts.StaleEpochCode, "")
				} else if writeAnswer.Code < 500 {
					t.Errorf("failed live write: status=%d body=%s", writeAnswer.Code, writeAnswer.Body.String())
				}
				requireGapRecords(t, rig, issue, artifact, kind, answer)
				reload()
			})
		}
	}
}

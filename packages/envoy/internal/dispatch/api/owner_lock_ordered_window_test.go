package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func TestKeepDecisionWaitsForIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, heading := range []bool{false, true} {
		name := "node"
		if heading {
			name = "compatibility-heading"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holdWriterBehindOwnerLock(t, "keepDecision "+name, readyDecisionKeepOwnerWindow(t, heading))
		})
	}
}

func readyDecisionKeepOwnerWindow(t *testing.T, heading bool) lockedItemWrite {
	t.Helper()
	fixture := routeFixture{}.issue(t, "Keep decision")
	ctx := context.Background()
	var artifactID, blockID string
	if heading {
		documents := fixture.deps.Docs.(*docs.Service)
		artifactID = seedDecisionsDocument(t, fixture.database, documents, fixture.issueKey,
			"# Decisions\n\n## Transport\n\nHTTP it is.\n")
		documents.SettleNow(artifactID)
		blockID = blockIDsByText(t, fixture.handler, artifactID)["## Transport"]
		if blockID == "" {
			t.Fatal("the compatibility decisions document has no Transport heading block")
		}
	} else {
		requireAgentWrite(t, "the agent's decisions", sessionRequest(t, fixture.handler, http.MethodPost,
			"/api/v1/issues/"+fixture.issueKey+"/artifacts", map[string]any{
				"name": "choices.md", "content": keptDocument, "actor": sessionActor(),
			}), http.StatusCreated)
		artifactID = readDecisionDocument(t, fixture.database, fixture.issueKey, "choices-md").id
		blockID = "d1"
	}
	awaitSettledDocuments(t, fixture.database)
	document, err := fixture.served.loadArtifact(ctx, fixture.database.Pool, artifactID)
	if err != nil {
		t.Fatalf("load the decision document: %v", err)
	}
	actor := model.Actor{Kind: "user", ID: "alice", Proven: true}
	decision, onNode, err := fixture.served.keptDecision(ctx, actor, document, blockID)
	if err != nil || onNode == heading {
		t.Fatalf("read the intended decision branch: node=%t heading=%t error=%v", onNode, heading, err)
	}
	var baseline int64
	write := fixture.routeWrite(t, "the decision's Keep and decision.kept event",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/blocks/"+blockID+"/keep",
				map[string]any{"text_sha256": decision.TextSHA256}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("keep the decision after owner release: status=%d body=%s", answer.Code, answer.Body.String())
			}
			kept := decodeBody[model.DecisionKeep](t, answer)
			if kept.ArtifactID != artifactID || kept.BlockID != blockID ||
				kept.ChangedVersion != decision.ChangedVersion || kept.KeptBy != "alice" || kept.KeptAt.IsZero() {
				t.Fatalf("Keep answered %+v, want %s#%s at sum %s version %d kept by alice", kept,
					artifactID, blockID, decision.TextSHA256, decision.ChangedVersion)
			}
			var stored model.DecisionKeep
			if err := fixture.database.Pool.QueryRow(ctx, `
				select text_sha256, changed_version, kept_by, kept_at
				from decision_keeps where artifact_id = $1::uuid and block_id = $2
			`, artifactID, blockID).Scan(&stored.TextSHA256, &stored.ChangedVersion, &stored.KeptBy, &stored.KeptAt); err != nil {
				t.Fatalf("read the stored Keep: %v", err)
			}
			if stored.TextSHA256 != decision.TextSHA256 || stored.ChangedVersion != kept.ChangedVersion ||
				stored.KeptBy != kept.KeptBy || !stored.KeptAt.Equal(kept.KeptAt) ||
				fixture.rowCount(t, `select count(*) from decision_keeps where artifact_id = $1::uuid`, artifactID) != 1 {
				t.Fatalf("stored Keep %+v does not match the sole answered Keep %+v", stored, kept)
			}
			if !heading {
				after, found, err := fixture.served.readDecisionNode(ctx, fixture.database.Pool, actor, document, blockID)
				if err != nil || !found || after.WaitingReview || after.Kept == nil ||
					after.Kept.KeptBy != "alice" || after.Kept.TextSHA256 != decision.TextSHA256 {
					t.Fatalf("kept decision node = %+v, found=%t error=%v, want alice's Keep and no review waiting", after, found, err)
				}
			}
			awaitSettledDocuments(t, fixture.database)
			requireOrderedWindowEvent(t, fixture.database, baseline, store.IssueOwner(fixture.issueKey), "decision.kept", actor,
				map[string]any{"artifact_id": artifactID, "block_id": blockID, "changed_version": decision.ChangedVersion})
		})
	write.meanwhile = func(t *testing.T, holder pgx.Tx) {
		requireOrderedOwnerWait(t, holder, write.pid, write.owner)
	}
	awaitSettledDocuments(t, fixture.database)
	baseline = orderedWindowEventID(t, fixture.database)
	return write
}

func TestPutAskSnoozeWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, document := range []bool{false, true} {
		name := "issue"
		if document {
			name = "project-document"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holdWriterBehindOwnerLock(t, "putAskSnooze "+name, readyAskSnoozeOwnerWindow(t, false, document))
		})
	}
}

func TestDeleteAskSnoozeWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, document := range []bool{false, true} {
		name := "issue"
		if document {
			name = "project-document"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holdWriterBehindOwnerLock(t, "deleteAskSnooze "+name, readyAskSnoozeOwnerWindow(t, true, document))
		})
	}
}

func readyAskSnoozeOwnerWindow(t *testing.T, deleting, document bool) lockedItemWrite {
	t.Helper()
	fixture := routeFixture{}.issue(t, "Ask snooze")
	target := "/api/v1/issues/" + fixture.issueKey + "/asks"
	if document {
		artifact := createProjectDocument(t, fixture.handler, "LOCK", "Snooze notes", "# Snooze notes\n")
		target = "/api/v1/artifacts/" + artifact.ID + "/asks"
	}
	askID := createSnoozeAsk(t, fixture.handler, target, "When should this be considered?")
	until := databaseNow(t, fixture.database.Pool).Add(3 * time.Hour).UTC().Truncate(time.Millisecond)
	path := "/api/v1/me/asks/" + askID + "/snooze"
	method, status := http.MethodPut, http.StatusOK
	var input any = map[string]any{"snoozed_until": until.Format(time.RFC3339Nano)}
	if deleting {
		seeded := dispatchRequest(t, fixture.handler, http.MethodPut, path, input, "alice")
		if seeded.Code != http.StatusOK || !parseTimestamp(t, decodeBody[userAskSnooze](t, seeded).SnoozedUntil).Equal(until) {
			t.Fatalf("seed the snooze to delete: status=%d body=%s", seeded.Code, seeded.Body.String())
		}
		method, status, input = http.MethodDelete, http.StatusNoContent, nil
	}
	var baseline int64
	write := fixture.routeWrite(t, "the ask's personal snooze and project user_state.updated event",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, method, path, input, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != status {
				t.Fatalf("change the ask snooze after owner release: status=%d body=%s, want %d", answer.Code, answer.Body.String(), status)
			}
			if deleting {
				if count := fixture.rowCount(t, `select count(*) from user_ask_snooze where ask_id = $1`, askID); count != 0 {
					t.Fatalf("the deleted snooze has %d stored rows, want none", count)
				}
			} else {
				if got := decodeBody[userAskSnooze](t, answer); !parseTimestamp(t, got.SnoozedUntil).Equal(until) {
					t.Fatalf("snooze answered %s, want %s", got.SnoozedUntil, until.Format(time.RFC3339Nano))
				}
				var stored time.Time
				if err := fixture.database.Pool.QueryRow(context.Background(), `
					select snoozed_until from user_ask_snooze where login = 'alice' and ask_id = $1
				`, askID).Scan(&stored); err != nil || !stored.Equal(until) {
					t.Fatalf("stored snooze = %s error=%v, want %s", stored, err, until)
				}
				if count := fixture.rowCount(t, `select count(*) from user_ask_snooze where ask_id = $1`, askID); count != 1 {
					t.Fatalf("the snoozed ask has %d stored rows, want alice's one", count)
				}
			}
			awaitSettledDocuments(t, fixture.database)
			requireOrderedWindowEvent(t, fixture.database, baseline, store.ProjectOwner("LOCK"), "user_state.updated",
				model.Actor{Kind: "user", ID: "alice", Proven: true}, map[string]any{"login": "alice", "changed": []string{"snoozed"}})
		})
	write.owner = store.ProjectOwner("LOCK")
	write.meanwhile = func(t *testing.T, holder pgx.Tx) {
		requireOrderedOwnerWait(t, holder, write.pid, write.owner)
	}
	awaitSettledDocuments(t, fixture.database)
	baseline = orderedWindowEventID(t, fixture.database)
	return write
}

func TestPutProjectGatedStepsWaitsForProjectOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	holdWriterBehindOwnerLock(t, "putProjectGatedSteps", readyProjectGatedSteps(t, routeFixture{}))
}

func requireOrderedOwnerWait(t *testing.T, holder pgx.Tx, pid uint32, owner store.Owner) {
	t.Helper()
	var xid *string
	var granted, target bool
	var owners int
	if err := holder.QueryRow(context.Background(), `
		select a.backend_xid::text,
		       exists (select 1 from pg_locks where pid = a.pid and locktype = 'transactionid' and granted),
		       (select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted
		        and database = (select oid from pg_database where datname = current_database())`+advisorystore.WithoutRequestKeyHolder+`),
		       exists (
		           select 1 from pg_locks held join pg_locks waiting
		             on waiting.locktype = held.locktype and waiting.database = held.database
		            and waiting.classid = held.classid and waiting.objid = held.objid and waiting.objsubid = held.objsubid
		           where held.pid = pg_backend_pid() and held.locktype = 'advisory' and held.granted
		             and held.mode = 'ExclusiveLock' and held.classid = ($2::bigint & 4294967295)::oid
		             and held.objid = (hashtext($3)::bigint & 4294967295)::oid and held.objsubid = 2
		             and held.database = (select oid from pg_database where datname = current_database())
		             and waiting.pid = a.pid and not waiting.granted
		       )
		from pg_stat_activity a where a.pid = $1 and a.datname = current_database()
	`, pid, store.OwnerLockNamespace, owner.LockKey()).Scan(&xid, &granted, &owners, &target); err != nil {
		t.Fatalf("read operation backend %d and its owner holder in this database: %v", pid, err)
	}
	if xid != nil || granted {
		t.Fatalf("operation backend %d waits for %s with backend_xid=%v granted transactionid=%t, want neither", pid, owner.LockKey(), xid, granted)
	}
	if owners != 1 || !target {
		t.Fatalf("operation backend %d waits on the target=%t while its holder has %d advisory locks, want only %s", pid, target, owners, owner.LockKey())
	}
}

func orderedWindowEventID(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("capture the settled event baseline: %v", err)
	}
	return id
}

func requireOrderedWindowEvent(t *testing.T, database *store.Store, baseline int64, owner store.Owner, eventType string, actor model.Actor, payload any) {
	t.Helper()
	var issue, project *string
	switch owner.Kind {
	case store.OwnerIssue:
		issue = &owner.Key
	case store.OwnerProject:
		project = &owner.Key
	default:
		t.Fatalf("unsupported ordered-window event owner %s", owner.LockKey())
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode the expected event actor: %v", err)
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the expected event payload: %v", err)
	}
	var total, matching int
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(to_jsonb(events)::text, E'\n' order by id), ''), count(*), count(*) filter (
		    where type = $2 and issue_key is not distinct from $3::text and artifact_id is null
		      and project_key is not distinct from $4::text and actor = $5::jsonb and payload = $6::jsonb
		)
		from events where id > $1
	`, baseline, eventType, issue, project, actorJSON, payloadJSON).Scan(&stored, &total, &matching); err != nil {
		t.Fatalf("read all events after the settled baseline: %v", err)
	}
	if total != 1 || matching != 1 {
		t.Fatalf("operation appended %d events, %d matching %s owned by %s actor=%s payload=%s; want exactly that event once, got:\n%s",
			total, matching, eventType, owner.LockKey(), actorJSON, payloadJSON, stored)
	}
}

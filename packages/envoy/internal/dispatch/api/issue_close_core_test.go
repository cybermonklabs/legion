package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEngineCloseWritesOrdinaryCloseEffects(t *testing.T) {
	t.Parallel()
	for _, refuseSecondAction := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed", true: "rolled_back"}[refuseSecondAction], func(t *testing.T) {
			rig, caller, parent, _ := newWorkLedgerRig(t)
			child := createdIssue(t, "create child under the managing parent",
				createIssueUnder(t, rig.handler, "WORK", "Unfinished child", parent, nil)).Key
			claimIssueFor(t, rig.database, child, "worker")
			readChild := func() model.Issue {
				read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+child, nil, "alice")
				requireTaken(t, "read child issue", read, http.StatusOK)
				return decodeBody[model.Issue](t, read)
			}
			registerTwoBuilds(t, rig.database)
			document := uploadDocument(t, rig.handler, "/api/v1/issues/"+child, "decision.md", closeDecision).Artifact.ID
			ctx := t.Context()
			if err := rig.deps.Docs.SettleIssueDocuments(ctx, child); err != nil {
				t.Fatal(err)
			}
			ask := requireBlockAsk(t, rig.handler, child, document, "close-decision")
			requireLiveText(t, rig.handler, document, `#close-decision state="open"`)
			documentHead := func() int64 {
				var head int64
				if err := rig.database.Pool.QueryRow(ctx, `select coalesce(max(version),0) from doc_updates where artifact_id=$1`, document).Scan(&head); err != nil {
					t.Fatal(err)
				}
				return head
			}
			documentBefore := documentHead()
			before := readChild()
			if before.Claim == nil || documentBefore == 0 || askEventCount(t, rig.database, ask, "ask.opened") != 1 {
				t.Fatal("fixture must start with a claim, a document history and one open ask")
			}
			parentBefore := readIssueDetail(t, rig.handler, parent)
			body := workLedgerBody(int64(parentBefore.LastSeq))
			reason := "The parent will do this work instead."
			actions := []engineevent.EngineCloseAction{{ActionID: uuid.NewString(), Kind: "close", Result: "cancelled", TargetIssue: child, Reason: &reason}}
			if refuseSecondAction {
				actions = append(actions, engineevent.EngineCloseAction{ActionID: uuid.NewString(), Kind: "close", Result: "cancelled", TargetIssue: parent, Reason: &reason})
			}
			body["actions"] = actions
			response := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+parent+"/work-record/decisions", "architect", body))
			var answer engineevent.EngineHTTPAnswer
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatalf("close result: HTTP %d %s", response.Code, response.Body)
			}
			after := readChild()
			if refuseSecondAction {
				if answer.Answer != "refused" || answer.Reason == nil || *answer.Reason != "writer_not_permitted" {
					t.Fatalf("invalid second close: HTTP %d %s", response.Code, response.Body)
				}
				if after.Status != before.Status || after.Claim == nil || after.LastSeq != before.LastSeq || !after.UpdatedAt.Equal(before.UpdatedAt) {
					t.Fatalf("rolled-back child status=%q claim=%+v seq=%d updated=%v", after.Status, after.Claim, after.LastSeq, after.UpdatedAt)
				}
				if got := readBlockAsk(t, rig.handler, ask); got.State != "open" || got.Resolution != nil {
					t.Fatalf("rolled-back close changed the ask: %+v", got)
				}
				requireLiveText(t, rig.handler, document, `#close-decision state="open"`)
				if got := documentHead(); got != documentBefore {
					t.Fatalf("rolled-back close moved document head from %d to %d", documentBefore, got)
				}
				var kinds []string
				if err := rig.database.Pool.QueryRow(ctx, `select array_agg(type order by seq) from events where issue_key=$1 and seq>$2`, parent, parentBefore.LastSeq).Scan(&kinds); err != nil || len(kinds) != 1 || kinds[0] != "request.answered" {
					t.Fatalf("parent events after refusal = %v, %v; want only the durable answer", kinds, err)
				}
				return
			}
			if answer.Answer != "committed" {
				t.Fatalf("cancel child: HTTP %d %s", response.Code, response.Body)
			}
			if after.Status != "done" || after.Claim != nil || after.ClosedAt == nil || !after.UpdatedAt.After(before.UpdatedAt) {
				t.Errorf("closed child status=%q claim=%+v closed=%v updated=%v, previous updated=%v", after.Status, after.Claim, after.ClosedAt, after.UpdatedAt, before.UpdatedAt)
			}
			if got := readBlockAsk(t, rig.handler, ask); got.State != "resolved" || got.Resolution == nil {
				t.Errorf("close left the ask unresolved: %+v", got)
			} else {
				requireWithdrawn(t, rig.handler, child, ask, model.Actor{
					ID: "architect", Kind: "session", Owner: new("alice"), Project: new("WORK"), Proven: true,
				})
			}
			var released, notice, fact, receipt int64
			var closedRevision, engineRevision int
			var updatedAt, eventAt time.Time
			if err := rig.database.Pool.QueryRow(ctx, `select
				coalesce((select id from events where issue_key=$1 and type='issue.released' and payload->>'reason'='closed' and actor->>'id'='architect'),0),
				coalesce((select id from events where issue_key=$2 and type='child.status' and payload->>'child_key'=$1 and payload->>'to'='done'),0),
				coalesce(sideband.id,0), coalesce((sideband.engine_payload->>'revision')::integer,0),
				coalesce((select id from events where issue_key=$2 and type='request.answered' and payload->'payload'->>'request_id'=$3),0),
				i.updated_at, e.created_at, e.seq
				from issues i join events e on e.issue_key=i.key and e.type='issue.closed'
				left join events sideband on sideband.engine_issue_key=i.key and sideband.type='issue.status_changed'
					and sideband.engine_payload->'payload'->>'reason'='cancelled_by_parent'
					and sideband.engine_payload->'payload'->>'writer_kind'='architect'
					and sideband.engine_payload->'payload'->>'request_id'=$3
				where i.key=$1`,
				child, parent, body["request_id"]).Scan(&released, &notice, &fact, &engineRevision, &receipt, &updatedAt, &eventAt, &closedRevision); err != nil {
				t.Fatal(err)
			}
			if fact == 0 || released <= fact || notice <= released || receipt <= notice {
				t.Errorf("close fact=%d release=%d parent notice=%d durable answer=%d; want all four in that order", fact, released, notice, receipt)
			}
			if engineRevision != closedRevision {
				t.Errorf("engine close revision = %d, want the ordinary close revision %d", engineRevision, closedRevision)
			}
			if !updatedAt.After(eventAt) {
				t.Errorf("updated_at = %v, close event created_at = %v; want the write's stamp, not its transaction start", updatedAt, eventAt)
			}
			requireLiveText(t, rig.handler, document, `#close-decision state="resolved"`)
			if got := documentHead(); got <= documentBefore {
				t.Errorf("closed document head = %d; want a write after %d", got, documentBefore)
			}
		})
	}
}

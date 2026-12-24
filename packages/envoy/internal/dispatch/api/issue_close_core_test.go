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
			if _, err := rig.database.Pool.Exec(ctx, `
				create table engine_event_write_trace (event_id text primary key, writer xid8 not null);
				create function trace_engine_event_write() returns trigger language plpgsql as $$
				begin
					insert into engine_event_write_trace values (new.event_id, pg_current_xact_id());
					return new;
				end $$;
				create trigger trace_engine_event_write after insert on engine_events for each row
				execute function trace_engine_event_write();
				create function require_engine_fact_before_release() returns trigger language plpgsql as $$
				begin
					if not exists (select 1 from engine_events
						where issue_key=new.issue_key and owner_event_id is null and type='issue.status_changed'
						and payload->'payload'->>'reason'='cancelled_by_parent') then
						raise exception 'the close released its worker before storing the engine fact';
					end if;
					return new;
				end $$;
				create trigger require_engine_fact_before_release before insert on events for each row
				when (new.type='issue.released' and new.payload->>'reason'='closed')
				execute function require_engine_fact_before_release()
			`); err != nil {
				t.Fatal(err)
			}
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
				var childFacts int
				if err := rig.database.Pool.QueryRow(ctx, `select count(*) from engine_events
					where issue_key=$1 and type='issue.status_changed' and payload->'payload'->>'request_id'=$2`,
					child, body["request_id"]).Scan(&childFacts); err != nil || childFacts != 0 {
					t.Fatalf("rolled-back close left %d child engine facts, want none (%v)", childFacts, err)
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
			var released, notice, fact, receipt, receiptSequence int64
			var closedRevision, engineRevision int
			var sameWrite bool
			var updatedAt, eventAt time.Time
			if err := rig.database.Pool.QueryRow(ctx, `select
				coalesce((select id from events where issue_key=$1 and type='issue.released' and payload->>'reason'='closed' and actor->>'id'='architect'),0),
				coalesce((select id from events where issue_key=$2 and type='child.status' and payload->>'child_key'=$1 and payload->>'to'='done'),0),
				coalesce(sideband.event_seq,0), coalesce((sideband.payload->>'revision')::integer,0),
				coalesce(r.id,0), coalesce(proof.event_seq,0),
				coalesce(fact_write.writer=receipt_write.writer,false),
				i.updated_at, e.created_at, e.seq
				from issues i join events e on e.issue_key=i.key and e.type='issue.closed'
				left join engine_events sideband on sideband.issue_key=i.key and sideband.owner_event_id is null
					and sideband.type='issue.status_changed' and sideband.payload->'payload'->>'reason'='cancelled_by_parent'
					and sideband.payload->'payload'->>'writer_kind'='architect' and sideband.payload->'payload'->>'request_id'=$3
				left join events r on r.issue_key=$2 and r.type='request.answered' and r.payload->'payload'->>'request_id'=$3
				left join engine_events proof on proof.owner_event_id=r.id and proof.project=sideband.project
				left join engine_event_write_trace fact_write on fact_write.event_id=sideband.event_id
				left join engine_event_write_trace receipt_write on receipt_write.event_id=proof.event_id
				where i.key=$1`,
				child, parent, body["request_id"]).Scan(&released, &notice, &fact, &engineRevision, &receipt, &receiptSequence, &sameWrite, &updatedAt, &eventAt, &closedRevision); err != nil {
				t.Fatal(err)
			}
			if released == 0 || notice <= released || receipt <= notice || fact == 0 || receiptSequence <= fact || !sameWrite {
				t.Errorf("release=%d parent notice=%d receipt=%d engine fact seq=%d receipt seq=%d same transaction=%t; want both streams ordered and committed together",
					released, notice, receipt, fact, receiptSequence, sameWrite)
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

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestANodeStateJudgmentCannotCommitAfterItsBlockBecomesWaiting(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "SCHEMA", "A block becomes waiting", ":::ask{#q-state urgency=\"med\" multiple=\"false\"}\nShould it stay live?\n:::\n")
	address := "dispatch://" + issue.Key + "/spec#b-q-state"
	before := storedStateOf(t, database, address)
	ties := stateTupleCount(t, database)
	events := lastEventID(t, database)
	checks := installAtDirectCommit(t, waiting)
	response := writeStateAs(t, handler, issue.Key, address, graphstore.StateProposed, "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "ASK_HOLDS_STATE" {
		t.Fatalf("state response=%d %s, want 409 ASK_HOLDS_STATE", response.Code, response.Body.String())
	}
	if *checks != 1 || !pmdoc.TypeWaitsOnPerson("ask") {
		t.Fatalf("commit checks=%d waiting ask=%t, want the installed schema's second judgment", *checks, pmdoc.TypeWaitsOnPerson("ask"))
	}
	if after := storedStateOf(t, database, address); after != before {
		t.Fatalf("the refused state changed the node from %+v to %+v", before, after)
	}
	if after := stateTupleCount(t, database); after != ties {
		t.Fatalf("the refused state appended %d state tuples", after-ties)
	}
	if after := lastEventID(t, database); after != events {
		t.Fatalf("the refused state appended an event after %d: %d", events, after)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestDecisionKeepKindsCommitNothingAfterTwoSchemaMoves(t *testing.T) {
	for _, kind := range []string{"node", "heading"} {
		t.Run(kind, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
			issue := createInteractionIssue(t, handler, "SCHEMA", "Keep under one schema", "Plain spec.")
			var document, block, digest string
			if kind == "node" {
				upload := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "choices.md", keptDocument)
				document, block = upload.Artifact.ID, "d1"
				artifact, err := served.loadArtifact(context.Background(), database.Pool, document)
				if err != nil {
					t.Fatal(err)
				}
				decision, found, err := served.readDecisionNode(context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, artifact, block)
				if err != nil || !found {
					t.Fatalf("read decision: found=%t error=%v", found, err)
				}
				digest = decision.TextSHA256
			} else {
				document = seedDecisionsDocument(t, database, deps.Docs.(*docs.Service), issue.Key, "# Decisions\n\n## A stable choice\n\nKeep this choice.\n")
				block = blockIDsByText(t, handler, document)["## A stable choice"]
				heading, found, err := deps.Docs.DecisionHeading(context.Background(), database.Pool, document, block)
				if err != nil || !found {
					t.Fatalf("read heading: found=%t error=%v", found, err)
				}
				digest = heading.TextSHA256
			}
			before := lastEventID(t, database)
			installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/blocks/"+block+"/keep", map[string]any{"text_sha256": digest}, "alice")
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s Keep=%d %s, want 503", kind, response.Code, response.Body.String())
			}
			var keeps, ties int
			if err := database.Pool.QueryRow(context.Background(), `select
				(select count(*) from decision_keeps where artifact_id = $1),
				(select count(*) from graph_tuples where from_id = (select ref_key || '#' || $2 from artifacts where id = $1) and kind = 'kept_by')`, document, block).Scan(&keeps, &ties); err != nil {
				t.Fatal(err)
			}
			if keeps != 0 || ties != 0 || lastEventID(t, database) != before {
				t.Fatalf("%s Keep stored keeps=%d ties=%d or an event", kind, keeps, ties)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAResultStoresNoResolvedCheckOrEventAfterTwoSchemaMoves(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "SCHEMA", "Result under one schema", "Plain spec.")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	before := lastEventID(t, database)
	installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	body := resultBody("dispatch://"+issue.Key+"/artifact/verification-md#b-k1", "pass", headCommit, nil)
	body["role"] = ""
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", body, "alice")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("result=%d %s, want 503", response.Code, response.Body.String())
	}
	var results int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&results); err != nil {
		t.Fatal(err)
	}
	if results != 0 || lastEventID(t, database) != before {
		t.Fatalf("the refused result stored %d rows or an event", results)
	}
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("results read=%d %s", read.Code, read.Body.String())
	}
	for _, check := range decodeBody[struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
	}](t, read).Checks {
		if len(check.Results) != 0 {
			t.Fatalf("refused result appeared in the public results: %+v", check.Results)
		}
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestDirectNodeStateRoutesCommitNothingAfterTwoSchemaMoves(t *testing.T) {
	for _, route := range []string{"state", "settle"} {
		t.Run(route, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			rig := newReasoningRigOn(t, testServerOptions{settle: time.Hour})
			if route == "settle" {
				rig.writeState(rig.requirement, graphstore.StateProposed)
			}
			before := storedStateOf(t, rig.database, rig.requirement)
			tuples := stateTupleCount(t, rig.database)
			events := lastEventID(t, rig.database)
			var input any
			wantState := graphstore.StateSettled
			if route == "state" {
				input = map[string]any{"state": graphstore.StateProposed}
				wantState = graphstore.StateProposed
			}
			checks := installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			path := statePath(rig.issue, rig.requirement, route)
			response := dispatchRequest(t, rig.handler, http.MethodPost, path, input, "alice")
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "DOC_SERVICE_UNAVAILABLE" {
				t.Fatalf("%s response=%d %s, want 503 DOC_SERVICE_UNAVAILABLE", route, response.Code, response.Body.String())
			}
			if *checks != 2 {
				t.Fatalf("%s reached %d commit checks, want both schema-dependent attempts", route, *checks)
			}
			if after := storedStateOf(t, rig.database, rig.requirement); after != before {
				t.Fatalf("%s changed the node from %+v to %+v", route, before, after)
			}
			if after := stateTupleCount(t, rig.database); after != tuples {
				t.Fatalf("%s appended %d state tuples", route, after-tuples)
			}
			if after := lastEventID(t, rig.database); after != events {
				t.Fatalf("%s appended an event after %d: %d", route, events, after)
			}
			docs.OnTransactionSchemaCheckForTest(nil)
			response = dispatchRequest(t, rig.handler, http.MethodPost, path, input, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("repeat %s=%d %s, want 200", route, response.Code, response.Body.String())
			}
			if after := storedStateOf(t, rig.database, rig.requirement); after.state != wantState || after.tuples != before.tuples+1 {
				t.Fatalf("repeat %s stored %+v, want %s with one new tuple", route, after, wantState)
			}
		})
	}
}

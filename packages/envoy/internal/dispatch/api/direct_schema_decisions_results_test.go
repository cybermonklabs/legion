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
	if got := checks.Load(); got != 1 || !pmdoc.TypeWaitsOnPerson("ask") {
		t.Fatalf("commit checks=%d waiting ask=%t, want the installed schema's second judgment", got, pmdoc.TypeWaitsOnPerson("ask"))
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

// Each kind of Keep that two installs overtake stores what the same Keep made after both
// installs stores.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestDecisionKeepKindsTwoInstallsOvertakeStoreOneKeep(t *testing.T) {
	type kept struct{ status, keeps, ties, events int }
	keep := func(t *testing.T, kind string, installs ...pmdoc.BlockSchema) (kept, int32) {
		t.Helper()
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
		checks := installAtDirectCommit(t, installs...)
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/blocks/"+block+"/keep", map[string]any{"text_sha256": digest}, "alice")
		stored := kept{status: response.Code}
		if err := database.Pool.QueryRow(context.Background(), `select
			(select count(*) from decision_keeps where artifact_id = $1),
			(select count(*) from graph_tuples where kind = 'kept_by'),
			(select count(*) from events where type = 'decision.kept')`, document).Scan(&stored.keeps, &stored.ties, &stored.events); err != nil {
			t.Fatal(err)
		}
		return stored, checks.Load()
	}
	for _, kind := range []string{"node", "heading"} {
		t.Run(kind, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			overtaken, checks := keep(t, kind, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			if checks < 3 {
				t.Fatalf("%s Keep reached %d commit checks, want a third attempt after its second install", kind, checks)
			}
			undisturbed, _ := keep(t, kind)
			if undisturbed.status != http.StatusOK || undisturbed.keeps != 1 || undisturbed.events != 1 {
				t.Fatalf("%s Keep after the installs stored %+v, want 200 with one Keep and one event", kind, undisturbed)
			}
			if overtaken != undisturbed {
				t.Fatalf("%s Keep two installs overtook stored %+v, want what the Keep after them stores, %+v", kind, overtaken, undisturbed)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestAResultTwoInstallsOvertakeIsStoredOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "SCHEMA", "Result under one schema", "Plain spec.")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	checks := installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
	body := resultBody("dispatch://"+issue.Key+"/artifact/verification-md#b-k1", "pass", headCommit, nil)
	body["role"] = ""
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("result=%d %s, want 201", response.Code, response.Body.String())
	}
	if got := checks.Load(); got < 3 {
		t.Fatalf("the result reached %d commit checks, want a third attempt after its second install", got)
	}
	var results, events int
	if err := database.Pool.QueryRow(context.Background(), `select
		(select count(*) from check_results where issue_key = $1),
		(select count(*) from events where issue_key = $1 and type = 'result.recorded')`, issue.Key).Scan(&results, &events); err != nil {
		t.Fatal(err)
	}
	if results != 1 || events != 1 {
		t.Fatalf("the result stored %d rows and %d events, want one of each", results, events)
	}
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("results read=%d %s", read.Code, read.Body.String())
	}
	shown := 0
	for _, check := range decodeBody[struct {
		Checks []displaymodel.CheckBlock `json:"checks"`
	}](t, read).Checks {
		shown += len(check.Results)
	}
	if shown != 1 {
		t.Fatalf("the public results show %d results, want the one recorded", shown)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestDirectNodeStateRoutesTwoInstallsOvertakeStateTheNodeOnce(t *testing.T) {
	for _, route := range []string{"state", "settle"} {
		t.Run(route, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			rig := newReasoningRigOn(t, testServerOptions{settle: time.Hour})
			if route == "settle" {
				rig.writeState(rig.requirement, graphstore.StateProposed)
			}
			before := storedStateOf(t, rig.database, rig.requirement)
			var input any
			wantState := graphstore.StateSettled
			if route == "state" {
				input = map[string]any{"state": graphstore.StateProposed}
				wantState = graphstore.StateProposed
			}
			checks := installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			response := dispatchRequest(t, rig.handler, http.MethodPost, statePath(rig.issue, rig.requirement, route), input, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s response=%d %s, want 200", route, response.Code, response.Body.String())
			}
			if got := checks.Load(); got != 3 {
				t.Fatalf("%s reached %d commit checks, want one for each of three attempts", route, got)
			}
			if after := storedStateOf(t, rig.database, rig.requirement); after.state != wantState || after.tuples != before.tuples+1 {
				t.Fatalf("%s stored %+v, want %s with one new tuple after %+v", route, after, wantState, before)
			}
		})
	}
}

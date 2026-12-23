package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

var decisionCensusKinds = []string{
	refs.TupleShaped, refs.TupleFromAsk, graphstore.TupleDecidedBy, graphstore.TupleFollowedBy,
	"reading_parent", "ask_parent", "ask_anchor", "ask_answer",
}

var decisionEdgeCensusKinds = []string{
	refs.TupleShaped + "_edge", refs.TupleFromAsk + "_edge", graphstore.TupleDecidedBy + "_edge",
	graphstore.TupleFollowedBy + "_edge", "ask_parent_edge", "ask_anchor_edge",
}

const (
	decisionCensusSession  = "ses_decision_census_agent"
	decisionCensusFollower = "ses_decision_census_follower"
	decisionCensusRole     = "decision-census-reader"
)

func agentBearer() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func censusBody(t *testing.T, body any) string {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode a request body: %v", err)
	}
	return string(encoded)
}

func storeCensusOf(t *testing.T, databaseURL, when string) (int, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := census(context.Background(), []string{"--store"}, databaseURL, &out, &errOut)
	t.Logf("census --store %s exited %d:\n%s%s", when, code, out.String(), errOut.String())
	return code, out.String()
}

// The store census over a database the server wrote holds every decision tie kind to
// its projection with zero differences, and reads a difference once one shaped tuple reaches the
// wrong node. The server is this build, serving a database of its own and publishing to a NATS of
// the test's own, and every row is written through its API, as a deployment's are: a spec of three
// requirements; an ask a person asks in a document of the issue, shaping the first requirement,
// which another person answers and a session follows; a reading inside that answered ask; a copy
// of that ask on another document; an agent's decision shaping the first two requirements,
// settling the ask (from_ask) and holding a reading of its own; and a note citing the issue. The
// issue is routed to a role and commented on, as the store's own census run addresses one
// (addressTheRole), so every kind the store held before holds rows too - the note's mention the
// block_ref kind's, which holds no decision's shaped - and the census has no empty kind to
// refuse. `census --store` then
// prints one line for each of the eight kinds, each with rows and nodes or tuples and no difference
// in either direction, the store-only lines for copied_from and moved_to, and exits 0. One shaped
// tuple of the decision is then moved by SQL from the second requirement to the third, which no
// row of block_refs names: with both sides still counting three, the census names the row of the
// second that no tuple states and the tuple into the third that no row projects, and nothing of
// the first, and exits 1.
func TestTheStoreCensusHoldsThisChildsKindsToAServerSeededDatabase(t *testing.T) {
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	ctx := context.Background()
	_, natsURL := testnats.Start(t)
	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{NATSURL: natsURL, SettleDelay: 200 * time.Millisecond})
	process.waitHealthy(t)

	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"CENS","name":"Census"}`, http.StatusCreated)
	var created struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(process.call(t, http.MethodPost, "/api/v1/issues", censusBody(t, map[string]any{
		"project": "CENS", "title": "The decisions census",
		"spec": ":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n:::requirement{#r3}\nThree.\n:::\n",
	}), http.StatusCreated), &created); err != nil || created.Key == "" {
		t.Fatalf("read the issue: %v", err)
	}
	issue := created.Key
	pointer := func(block string) string { return "dispatch://" + issue + "/spec#b-" + block }
	upload := func(header http.Header, name, content string, actor any) {
		t.Helper()
		artifacts := "/api/v1/issues/" + issue + "/artifacts"
		body := map[string]any{"name": name, "content": content}
		if actor != nil {
			body["actor"] = actor
		}
		if base := process.uploadBase(t, artifacts, name); base != nil {
			body["precondition"] = base
		}
		if answer := process.send(t, http.MethodPost, artifacts, censusBody(t, body), header); answer.status != http.StatusCreated {
			t.Fatalf("upload %s: %s", name, answer)
		}
	}

	const question = "Which transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n"
	askBlock := "::::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"" + pointer("r1") + "\"}\n" + question
	upload(asUser(dispatchTestLogin), "asks.md", askBlock+"::::\n", nil)
	askID := awaitBlockAsk(t, process, issue, "a1")
	if answer := process.send(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		`{"selected":["REST"],"text":"Plain HTTP for now.","expected_edited_at":null}`, asUser("bob")); answer.status != http.StatusOK {
		t.Fatalf("bob answers the ask: %s", answer)
	}
	if answer := process.send(t, http.MethodPut, "/api/v1/asks/"+askID+"/followers/"+decisionCensusFollower,
		censusBody(t, map[string]any{"actor": map[string]any{"kind": "session", "id": decisionCensusFollower}}), agentBearer()); answer.status != http.StatusNoContent {
		t.Fatalf("a session follows the ask: %s", answer)
	}
	upload(asUser(dispatchTestLogin), "asks.md", askBlock+"\n:::reading{#g1}\nThe agent reads it as REST for every service.\n:::\n::::\n", nil)
	upload(asUser(dispatchTestLogin), "copy.md", "::::ask{#a1 urgency=\"med\" multiple=\"false\"}\n"+question+
		"\n:::reading{#g2}\nThe agent reads the copied answer as REST.\n:::\n::::\n", nil)
	upload(agentBearer(), "choices.md", "::::decision{#d1 shaped=\""+pointer("r1")+" "+pointer("r2")+"\" from_ask=\"dispatch://"+issue+"/ask/"+askID+"\"}\n"+
		"REST for every service this quarter.\n\n:::reading{#g3}\nThe agent reads it so.\n:::\n::::\n",
		map[string]any{"kind": "session", "id": decisionCensusSession})
	upload(asUser(dispatchTestLogin), "notes.md", "The notes cite dispatch://"+issue+".\n", nil)
	process.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"route":"role:`+decisionCensusRole+`"}`, http.StatusOK)
	process.mention(t, issue, "A comment on the routed issue, so the role is a destination.")
	awaitSettledCopy(t, database, askID)
	awaitRolePublished(t, database, decisionCensusRole)

	code, printed := storeCensusOf(t, databaseURL, "over the seeded database")
	if code != 0 {
		t.Fatalf("census --store over the seeded database exited %d, want 0", code)
	}
	requireCensusLine(t, printed, "block_ref", true)
	for _, name := range decisionCensusKinds {
		requireCensusLine(t, printed, name, true)
	}
	for _, name := range decisionEdgeCensusKinds {
		if name != "ask_parent_edge" {
			requireCensusLine(t, printed, name, true)
		}
	}
	for _, line := range []string{
		"census: store-only kind=copied_from tuples=1 unresolved=0 left_out=0\n",
		"census: store-only kind=moved_to tuples=0 unresolved=0 left_out=0\n",
		"census: store kind=ask_parent unmarked_rows=0 ",
		"census: store kind=followed_by unmarked_rows=0 ",
		"census: store kind=shaped tuples=3 rows=3 table=block_refs rows_without_a_tuple=0 tuples_without_a_row=0 ",
	} {
		if !strings.Contains(printed, line) {
			t.Errorf("census --store over the seeded database printed no line %q", line)
		}
	}

	decision := issue + "/choices-md#d1"
	tag, err := database.Pool.Exec(ctx, `
		update graph_tuples set to_id = $3
		where from_kind = 'block' and from_id = $1 and kind = 'shaped' and to_kind = 'block' and to_id = $2
	`, decision, issue+"/spec#r2", issue+"/spec#r3")
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the decision's shaped tuple to the third requirement: %d rows, %v", tag.RowsAffected(), err)
	}
	code, printed = storeCensusOf(t, databaseURL, "once a shaped tuple reaches the wrong node")
	if code != 1 {
		t.Fatalf("census --store once a shaped tuple reaches the wrong node exited %d, want 1", code)
	}
	requireCensusLine(t, printed, refs.TupleShaped, false)
	for _, want := range []string{
		"census: store kind=shaped tuples=3 rows=3 table=block_refs rows_without_a_tuple=1 tuples_without_a_row=1 ",
		"census: store kind=shaped difference at block_ref " + decision + " shaped -> block " + issue + "/spec#r2: a row no tuple states\n",
		"census: store kind=shaped difference at block:" + decision + " shaped -> block:" + issue + "/spec#r3: a tuple no row projects\n",
		"census: store kind=shaped_edge difference at block:" + decision + " shaped -> block:" + issue + "/spec#r3: a tuple no row projects\n",
		"census: store REFUSED (3 difference(s))\n",
	} {
		if !strings.Contains(printed, want) {
			t.Errorf("census --store once a shaped tuple reaches the wrong node printed no line holding %q", want)
		}
	}
	if unchanged := " difference at block_ref " + decision + " shaped -> block " + issue + "/spec#r1"; strings.Contains(printed, unchanged) {
		t.Errorf("census --store once a shaped tuple reaches the wrong node printed a line holding %q, whose row and tuple agree", unchanged)
	}
}

func awaitRolePublished(t *testing.T, database *store.Store, role string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var held int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from graph_nodes where (kind = $1 and id = $2) or (kind = $3 and id = $4)
		`, graphstore.KindRole, role, graphstore.KindPage, graphstore.RolePageID(role)).Scan(&held); err != nil {
			t.Fatalf("read the role's node and page: %v", err)
		}
		if held == 2 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the publisher wrote no node and page of the role %s", role)
}

func requireCensusLine(t *testing.T, printed, name string, agrees bool) {
	t.Helper()
	for _, line := range strings.Split(printed, "\n") {
		if !strings.HasPrefix(line, "census: store kind="+name+" nodes=") && !strings.HasPrefix(line, "census: store kind="+name+" tuples=") {
			continue
		}
		fields := map[string]string{}
		for _, field := range strings.Fields(strings.TrimPrefix(line, "census: store ")) {
			if key, value, found := strings.Cut(field, "="); found {
				fields[key] = value
			}
		}
		side, rowsMissing, sideMissing := "nodes", "rows_without_a_node", "nodes_without_a_row"
		if _, triples := fields["tuples"]; triples {
			side, rowsMissing, sideMissing = "tuples", "rows_without_a_tuple", "tuples_without_a_row"
		}
		if fields["rows"] == "0" || fields[side] == "0" {
			t.Errorf("the census line of %s reads %q, which compared nothing", name, line)
		}
		differs := fields[rowsMissing] != "0" || fields[sideMissing] != "0"
		if differs == agrees {
			t.Errorf("the census line of %s reads %q, want differences %t", name, line, !agrees)
		}
		return
	}
	t.Errorf("the census printed no line for kind %s", name)
}

func awaitBlockAsk(t *testing.T, process *dispatchProcess, issue, blockID string) string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var asks []struct {
			ID      string  `json:"id"`
			BlockID *string `json:"block_id"`
		}
		if err := json.Unmarshal(process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", "", http.StatusOK), &asks); err != nil {
			t.Fatalf("read the asks of %s: %v", issue, err)
		}
		for _, ask := range asks {
			if ask.BlockID != nil && *ask.BlockID == blockID {
				return ask.ID
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no settlement opened the ask of block %s on %s:\n%s", blockID, issue, process.Output.String())
	return ""
}

func awaitSettledCopy(t *testing.T, database *store.Store, askID string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var copied, owed int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3 and asserted),
			       (select count(*) from document_block_versions where version is null)
		`, graphstore.TupleCopiedFrom, graphstore.KindAsk, askID).Scan(&copied, &owed); err != nil {
			t.Fatalf("read the copy's tuple and the owed block indexes: %v", err)
		}
		if copied == 1 && owed == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no settlement stated the copy's copied_from to ask %s, or a block index is still owed", askID)
}

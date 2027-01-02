//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const typedNodesSession = "ses_two_builds_typed_nodes"

const typedNodesSpec = "The spec opens with prose.\n\n" +
	":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n" +
	":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n" +
	":::ask{#a2 urgency=\"med\" multiple=\"false\"}\nWhich store?\n\n- Postgres: Relational\n- Redis: In memory\n:::\n"

func typedNodesMarkdown(key, askID string, later bool) string {
	pointer := func(block string) string { return "dispatch://" + key + "/spec#b-" + block }
	fromAsk := "dispatch://" + key + "/ask/" + askID
	storeShaped, secondReading, secondDecision := "", "", ""
	if later {
		storeShaped = ` shaped="` + pointer("r2") + `"`
		secondReading = "\n:::reading{#g2}\nThe agent reads REST as the transport of the store's clients too.\n:::\n"
		secondDecision = "\n:::decision{#d2 shaped=\"" + pointer("r2") + "\" from_ask=\"" + fromAsk +
			"\" uncertainty=\"low\" uncertainty_reason=\"A store that needs streams would change it.\"}\nPostgres for every service.\n:::\n"
	}
	return "The spec opens with prose.\n\n" +
		":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n" +
		":::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"" + pointer("r1") + "\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n" +
		":::ask{#a2 urgency=\"med\" multiple=\"false\"" + storeShaped + "}\nWhich store?\n\n- Postgres: Relational\n- Redis: In memory\n:::\n\n" +
		"::::decision{#d1 shaped=\"" + pointer("r1") + "\" from_ask=\"" + fromAsk +
		"\" uncertainty=\"low\" uncertainty_reason=\"A client that needs streaming would change it.\"}\nREST for every service.\n\n" +
		":::reading{#g1}\nThe agent reads REST as the transport of every service.\n:::\n" + secondReading + "::::\n" + secondDecision
}

func typedNodesActor() map[string]string {
	return map[string]string{"kind": "session", "id": typedNodesSession}
}

func uploadTypedSpec(t *testing.T, p *dispatchProcess, issue, content string) {
	t.Helper()
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	body := map[string]any{"name": "spec.md", "content": content, "actor": typedNodesActor(), "precondition": p.uploadBase(t, artifacts, "spec.md")}
	if answer := p.send(t, http.MethodPost, artifacts, jsonBody(t, body), agentBearer()); answer.status != http.StatusCreated {
		t.Fatalf("the agent's upload of the spec of %s: %s", issue, answer)
	}
}

type typedNodesReads struct {
	t      *testing.T
	builds *twoBuilds
}

func (r typedNodesReads) supertag(address string) string {
	r.t.Helper()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), r.builds.database.Pool, refs.BlockNodeKind, address)
	if err != nil {
		r.t.Fatalf("read the node of %s: %v", address, err)
	}
	if !held {
		return noDocumentNode
	}
	return node.Type.Supertag()
}

func (r typedNodesReads) ties(kind, id, tuple string) []string {
	r.t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), r.builds.database.Pool, kind, id, []string{tuple})
	if err != nil {
		r.t.Fatalf("read the %s of %s %s: %v", tuple, kind, id, err)
	}
	far := make([]string, len(held))
	for index, one := range held {
		far[index] = one.ToKind + ":" + one.ToID
	}
	return far
}

func (r typedNodesReads) links(kind, id, link string) []string {
	r.t.Helper()
	held, err := refs.Edges(context.Background(), r.builds.database.Pool, model.ServerReader, refs.Query{Direction: "out", Kind: kind, ID: id, Kinds: []string{link}})
	if err != nil {
		r.t.Fatalf("read the %s of %s %s: %v", link, kind, id, err)
	}
	far := make([]string, len(held))
	for index, one := range held {
		far[index] = one.Node.Kind + ":" + one.Node.ID
	}
	return far
}

func (r typedNodesReads) value(address, attribute string) string {
	r.t.Helper()
	value, _, err := graphstoretest.CurrentValue(context.Background(), r.builds.database.Pool, refs.BlockNodeKind, address, attribute)
	if err != nil {
		r.t.Fatalf("read %s of %s: %v", attribute, address, err)
	}
	return value
}

func (r typedNodesReads) requireTies(what, kind, id, tuple string, want ...string) {
	r.t.Helper()
	if held := r.ties(kind, id, tuple); strings.Join(held, " ") != strings.Join(want, " ") {
		r.t.Errorf("%s: %s %s states the %s %q, want %q", what, kind, id, tuple, held, want)
	}
}

func (r typedNodesReads) requireLinks(what, kind, id, link string, want ...string) {
	r.t.Helper()
	if held := r.links(kind, id, link); strings.Join(held, " ") != strings.Join(want, " ") {
		r.t.Errorf("%s: %s %s links as %s to %q, want %q", what, kind, id, link, held, want)
	}
}

func TestADecisionBlockThePreviousBuildAddsGetsItsNodeAndItsLinks(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	builds.startCurrent(t, nil)
	current := builds.current()
	ctx := context.Background()

	project := uniqueProjectKey(t, "TYP")
	current.createProject(t, project, "Typed nodes two builds write")
	created := current.send(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": project, "title": "A spec of decisions two builds write", "spec": typedNodesSpec, "force": true, "actor": typedNodesActor(),
	}), agentBearer())
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if created.status != http.StatusCreated || json.Unmarshal(created.body, &issue) != nil || issue.Key == "" {
		t.Fatalf("the agent's create of the issue: %s", created)
	}
	var refKey string
	if err := builds.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, issue.PrimaryArtifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the spec's ref_key: %v", err)
	}
	address := func(block string) string { return refKey + "#" + block }
	transportAsk, storeAsk := blockAskOf(t, current, issue.Key, "a1"), blockAskOf(t, current, issue.Key, "a2")
	if answer := current.send(t, http.MethodPost, "/api/v1/asks/"+transportAsk+"/answer",
		`{"selected":["REST"],"text":"Plain HTTP for now.","expected_edited_at":null}`, asUser("bob")); answer.status != http.StatusOK {
		t.Fatalf("bob answers a1: %s", answer)
	}
	uploadTypedSpec(t, current, issue.Key, typedNodesMarkdown(issue.Key, transportAsk, false))
	waitForSettlementOwed(t, builds.database, issue.PrimaryArtifactID, false)
	builds.startPrevious(t, nil)
	previous := builds.previous()
	stop(t, current)
	uploadTypedSpec(t, previous, issue.Key, typedNodesMarkdown(issue.Key, transportAsk, true))
	waitForSettlementOwed(t, builds.database, issue.PrimaryArtifactID, false)
	read := typedNodesReads{t: t, builds: builds}
	session := graphstore.KindSession + ":" + typedNodesSession
	decision, reading, store := address("d2"), address("g2"), address("a2")

	const when = "after the previous build's write"
	if supertag := read.supertag(decision); supertag != refs.DecisionSupertag {
		t.Fatalf("the decision block %s that the previous build added is not a decision node %s: its supertag is %s", decision, when, supertag)
	}
	read.requireTies(when, refs.BlockNodeKind, decision, graphstore.TupleDecidedBy, session)
	if value := read.value(decision, refs.ValueUncertainty); value != "low" {
		t.Errorf("%s the uncertainty of %s is %q, want low", when, decision, value)
	}
	if value := read.value(decision, refs.ValueUncertaintyReason); value != "A store that needs streams would change it." {
		t.Errorf("%s the uncertainty_reason of %s is %q, want the one its block states", when, decision, value)
	}
	read.requireLinks(when, refs.BlockNodeKind, decision, graphstore.TupleFromAsk, graphstore.KindAsk+":"+transportAsk)
	read.requireLinks(when, refs.BlockNodeKind, decision, graphstore.TupleShaped, refs.BlockNodeKind+":"+address("r2"))
	if supertag := read.supertag(reading); supertag != refs.ReadingSupertag {
		t.Errorf("the reading block %s that the previous build added is not a reading node %s: its supertag is %s", reading, when, supertag)
	}
	read.requireTies(when, refs.BlockNodeKind, reading, graphstore.TupleAuthoredBy, session)
	read.requireLinks(when, graphstore.KindAsk, storeAsk, graphstore.TupleShaped, refs.BlockNodeKind+":"+address("r2"))
	read.requireLinks(when, refs.BlockNodeKind, store, graphstore.TupleShaped)
	read.requireTies(when, refs.BlockNodeKind, address("d1"), graphstore.TupleDecidedBy, session)
	read.requireLinks(when, refs.BlockNodeKind, address("d1"), graphstore.TupleFromAsk, graphstore.KindAsk+":"+transportAsk)
}

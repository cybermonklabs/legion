//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	return node.Supertag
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

func decisionsFormsOwed(t *testing.T, builds *twoBuilds, artifactID string) (owed, marked bool) {
	t.Helper()
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from refs_decisions_forms_owed where kind = 'artifact' and id = $1::uuid),
		       coalesce((select store_owed_at is not null from document_block_versions where artifact_id = $1::uuid), false)
	`, artifactID).Scan(&owed, &marked); err != nil {
		t.Fatalf("read what the live queue and the block index owe %s: %v", artifactID, err)
	}
	return owed, marked
}

func TestADecisionBlockABuildWithoutTheTypedNodePassAddedGetsItsNodeFromThisBuildsTick(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	manifest := readManifest(t, build.path("pmdoc", "schema", "blocks.json"))
	reads, creates := true, true
	declared := manifest.declared()
	for _, element := range []string{"decision", "reading", "ask.shaped", "decision.shaped", "decision.from_ask", "decision.uncertainty", "decision.uncertainty_reason"} {
		versions, held := declared[element]
		since, creatableSince := versions.numbers()
		reads = reads && held && since <= manifest.Version
		creates = creates && held && creatableSince <= manifest.Version
	}
	if !reads {
		t.Skipf("the previous build (%s) reads block schema version %d, which does not declare decision, reading and ask's shaped readable: it refuses every write of this test",
			shortCommit(build.commit), manifest.Version)
	}
	builds := newTwoBuildsOf(t, build)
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
	transportAsk, storeAsk := waitForBlockAsk(t, current, issue.Key, "a1"), waitForBlockAsk(t, current, issue.Key, "a2")
	if answer := current.send(t, http.MethodPost, "/api/v1/asks/"+transportAsk+"/answer",
		`{"selected":["REST"],"text":"Plain HTTP for now.","expected_edited_at":null}`, asUser("bob")); answer.status != http.StatusOK {
		t.Fatalf("bob answers a1: %s", answer)
	}
	uploadTypedSpec(t, current, issue.Key, typedNodesMarkdown(issue.Key, transportAsk, false))
	settled := func(what string) {
		testwait.Until(t, what, func() (string, bool) {
			var owed bool
			if err := builds.database.Pool.QueryRow(ctx, `select exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid)`,
				issue.PrimaryArtifactID).Scan(&owed); err != nil {
				t.Fatalf("read the spec's pending settlement: %v", err)
			}
			return fmt.Sprintf("the spec owes a settlement %t", owed), !owed
		})
	}
	settled("this build's settlement of its write of the spec")
	builds.startPrevious(t, nil)
	previous := builds.previous()
	stop(t, current)
	t.Logf("the %s, at block schema version %d, creates decision, reading and ask's shaped: %t", builds.previousName(), manifest.Version, creates)
	uploadTypedSpec(t, previous, issue.Key, typedNodesMarkdown(issue.Key, transportAsk, true))
	settled("the previous build's settlement of its write of the spec")
	var version int
	if err := builds.database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1::uuid`,
		issue.PrimaryArtifactID).Scan(&version); err != nil {
		t.Fatalf("read the version the previous build's write made: %v", err)
	}
	t.Logf("the %s wrote version %d of the spec", builds.previousName(), version)
	read := typedNodesReads{t: t, builds: builds}
	session := graphstore.KindSession + ":" + typedNodesSession
	decision, reading, store := address("d2"), address("g2"), address("a2")

	when := "after this build's drain"
	if creates {
		when = "after the previous build's own write"
	} else {
		if supertag := read.supertag(decision); supertag != refs.BlockSupertag {
			t.Fatalf("the %s left the decision block %s it added with the supertag %s, want block: a build without the typed-node pass tags every block's node block, so this row proves nothing",
				builds.previousName(), decision, supertag)
		}
		for _, attribute := range []string{refs.ValueUncertainty, refs.ValueUncertaintyReason} {
			if value := read.value(decision, attribute); value != "" {
				t.Errorf("the %s's write left %s of %s at %q, want none", builds.previousName(), attribute, decision, value)
			}
		}
		read.requireTies("the previous build's write", refs.BlockNodeKind, decision, graphstore.TupleDecidedBy)
		read.requireTies("the previous build's write", refs.BlockNodeKind, decision, refs.TupleFromAsk)
		if supertag := read.supertag(reading); supertag != refs.BlockSupertag {
			t.Errorf("the %s left the reading block %s it added with the supertag %s, want block", builds.previousName(), reading, supertag)
		}
		read.requireTies("the previous build's write", refs.BlockNodeKind, reading, graphstore.TupleAuthoredBy)
		read.requireTies("the previous build's write", refs.BlockNodeKind, store, refs.TupleShaped, refs.BlockNodeKind+":"+address("r2"))
		read.requireTies("the previous build's write", graphstore.KindAsk, storeAsk, refs.TupleShaped)
		if owed, _ := decisionsFormsOwed(t, builds, issue.PrimaryArtifactID); !owed {
			t.Errorf("the %s's write of version %d left no row of the live queue for the spec, which its settle of refs_forms_owed relays: this row proves nothing", builds.previousName(), version)
		}
		if t.Failed() {
			t.FailNow()
		}

		builds.startCurrent(t, nil)
		stop(t, previous)
		testwait.Until(t, fmt.Sprintf("this build's drain of the live queue to index version %d of the spec", version), func() (string, bool) {
			owed, marked := decisionsFormsOwed(t, builds, issue.PrimaryArtifactID)
			return fmt.Sprintf("the live queue owes the spec %t, the spec marked %t", owed, marked), !owed && !marked
		})
		var latest int
		if err := builds.database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1::uuid`,
			issue.PrimaryArtifactID).Scan(&latest); err != nil {
			t.Fatalf("read the spec's latest version: %v", err)
		}
		if latest != version {
			t.Fatalf("this build wrote version %d of the spec after the previous build's version %d: its own write states the typed facts, so this row proves nothing of the catch-up",
				latest, version)
		}
	}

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
	read.requireTies(when, refs.BlockNodeKind, decision, refs.TupleFromAsk, graphstore.KindAsk+":"+transportAsk)
	read.requireTies(when, refs.BlockNodeKind, decision, refs.TupleShaped, refs.BlockNodeKind+":"+address("r2"))
	if supertag := read.supertag(reading); supertag != refs.ReadingSupertag {
		t.Errorf("the reading block %s that the previous build added is not a reading node %s: its supertag is %s", reading, when, supertag)
	}
	read.requireTies(when, refs.BlockNodeKind, reading, graphstore.TupleAuthoredBy, session)
	read.requireTies(when, graphstore.KindAsk, storeAsk, refs.TupleShaped, refs.BlockNodeKind+":"+address("r2"))
	read.requireTies(when, refs.BlockNodeKind, store, refs.TupleShaped)
	var nodeKind, nodeAddress string
	if err := builds.database.Pool.QueryRow(ctx, `
		select coalesce(node_kind, ''), coalesce(node_address, '') from block_refs
		where artifact_id = $1::uuid and block_id = 'a2' and kind = $2 and to_kind = $3 and to_id = $4
	`, issue.PrimaryArtifactID, refs.TupleShaped, refs.BlockNodeKind, address("r2")).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the block_refs row of a2's shaped: %v", err)
	}
	if nodeKind != graphstore.KindAsk || nodeAddress != storeAsk {
		t.Errorf("%s the block_refs row of a2's shaped names the node (%s, %s), want the ask's node (%s, %s)", when, nodeKind, nodeAddress, graphstore.KindAsk, storeAsk)
	}
	read.requireTies(when, refs.BlockNodeKind, address("d1"), graphstore.TupleDecidedBy, session)
	read.requireTies(when, refs.BlockNodeKind, address("d1"), refs.TupleFromAsk, graphstore.KindAsk+":"+transportAsk)
}

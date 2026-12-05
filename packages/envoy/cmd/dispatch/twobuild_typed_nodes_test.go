//go:build twobuild

// The typed-node half of the two-build suite: what this build's drain of the live queue
// (refs_decisions_forms_owed) gives a version that a build without the typed-node pass wrote of a
// document holding decisions, readings and an ask's shaped (twobuild_harness_test.go holds the
// harness every half starts its builds with).

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// typedNodesSession is the session the shared agent bearer writes this file's spec as, through
// each build: the author of every decision and reading the agent adds.
const typedNodesSession = "ses_two_builds_typed_nodes"

// typedNodesSpec is the spec this file's issue is created with: prose, the requirements r1 and r2
// a shaped names, and the ask blocks a1 and a2, neither giving a shaped yet.
const typedNodesSpec = "The spec opens with prose.\n\n" +
	":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n" +
	":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n" +
	":::ask{#a2 urgency=\"med\" multiple=\"false\"}\nWhich store?\n\n- Postgres: Relational\n- Redis: In memory\n:::\n"

// typedNodesMarkdown is the spec as the agent writes it on the issue key once a1's ask, askID,
// holds an answer: a1 gives shaped to r1, and the decision d1, settling a1 and shaping r1 with a
// level and a reason, holds the reading g1. later adds what a build without the typed-node pass
// accepts beside them, since the document already holds each element (pmdoc's refuseUncreatable):
// a2's shaped to r2, the reading g2 in d1, and the decision d2, whose level is d1's, so that build
// creates no enum value the document does not hold.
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

// typedNodesActor is the body member that names the agent's session on a request of the shared
// agent bearer (agentBearer).
func typedNodesActor() map[string]string {
	return map[string]string{"kind": "session", "id": typedNodesSession}
}

// uploadTypedSpec uploads content as the issue's spec through p, as the agent's session, over the
// version the spec holds now as p reads it.
func uploadTypedSpec(t *testing.T, p *dispatchProcess, issue, content string) {
	t.Helper()
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	body := map[string]any{"name": "spec.md", "content": content, "actor": typedNodesActor(), "precondition": p.uploadBase(t, artifacts, "spec.md")}
	if answer := p.send(t, http.MethodPost, artifacts, jsonBody(t, body), agentBearer()); answer.status != http.StatusCreated {
		t.Fatalf("the agent's upload of the spec of %s: %s", issue, answer)
	}
}

// typedNodesReads is what the store holds of one node, read off the pair's database.
type typedNodesReads struct {
	t      *testing.T
	builds *twoBuilds
}

// supertag is the supertag of the block node at address, "(no node)" where the store holds none.
func (r typedNodesReads) supertag(address string) string {
	r.t.Helper()
	node, held, err := graphstore.ReadNode(context.Background(), r.builds.database.Pool, refs.BlockNodeKind, address)
	if err != nil {
		r.t.Fatalf("read the node of %s: %v", address, err)
	}
	if !held {
		return noDocumentNode
	}
	return node.Supertag
}

// ties is what the node kind/id states now under the tuple kind (graphstore.CurrentOut), each as
// kind:id of its far end.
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

// value is the value the block node at address holds now of attribute, "" for none.
func (r typedNodesReads) value(address, attribute string) string {
	r.t.Helper()
	value, _, err := graphstore.CurrentValue(context.Background(), r.builds.database.Pool, refs.BlockNodeKind, address, attribute)
	if err != nil {
		r.t.Fatalf("read %s of %s: %v", attribute, address, err)
	}
	return value
}

// requireTies fails unless the node kind/id states exactly want under the tuple kind, each kind:id.
func (r typedNodesReads) requireTies(what, kind, id, tuple string, want ...string) {
	r.t.Helper()
	if held := r.ties(kind, id, tuple); strings.Join(held, " ") != strings.Join(want, " ") {
		r.t.Errorf("%s: %s %s states the %s %q, want %q", what, kind, id, tuple, held, want)
	}
}

// decisionsFormsOwed reports whether the live queue of the Decisions page's reading
// (refs_decisions_forms_owed) owes the document artifactID, and whether the document holds a
// block-index mark (store_owed_at) that a pass has still to clear.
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

// A build without the typed-node pass - the release main runs, which reads decision, reading and
// ask's shaped from block schema version 12 and, below version 15, creates none of them - accepts
// each of them in a document that already holds that element, and its block index writes each
// block's node with the supertag block and none of their typed facts, while it moves store_version
// to the version as this build's index does. It settles the document's row of refs_forms_owed as it
// indexes the version, which the relay of migration 20261126040100 turns into a row of the live
// queue of the Decisions page's reading, refs_decisions_forms_owed, and this build's drain of that
// queue indexes the document with its own pass, which states them.
//
// Through this build, started beside the previous build as a rolling update starts it, an agent
// creates the issue and writes a spec holding the decision d1 with the reading g1 in it and the ask
// block a1 giving shaped. An issue is born converted only while every live process announces the
// issue room (R5 of this branch's spec), and a build before the issue room reads every edit of an
// issue born converted as empty, so the spec such a build edits after a rollback is one created
// while a process of it was live. Once this build has settled that write, this build stops, as a
// rollback to the previous build does, and through the previous build the agent adds the decision
// d2, the reading g2 inside d1 and shaped on the ask block a2. Once the previous build has settled
// that write, the test reads the version the spec stands at: d2's node is tagged block, with no
// value of its attributes and no decided_by or from_ask; g2's node is tagged block, with no
// authored_by; a2's block node holds the shaped tuple the previous build's pointer pass writes,
// and a2's ask node none; and the live queue owes the spec. This build then starts again, its issue
// room step held, and the previous build stops, as the roll forward does: once the previous build
// has left, the step would convert the issue into its room (R6), moving each block's node to the
// room's address, so it is held and the test reads what the drain alone gives. The test waits for
// this build's drain of that queue to index the spec, and requires that this build wrote no version
// of the spec since. d2's node is then tagged decision, with its decided_by, both values, its
// from_ask and its shaped; g2's node is tagged reading, with its authored_by; one shaped runs into
// r2 from a2's ask node and none from a2's block node, and the row of that shaped names the ask's
// node. d1's decided_by and from_ask stand, which the previous build's index of the version, whose
// pairs hold neither, retracts. The author of each is the agent's session, the one writer of the
// version that first holds the block.
//
// Each build settles its own writes before the other serves alone. A write queues a settlement of
// the spec, which writes a version of its own where the document changed after the write, and the
// build that claims it states that version's typed facts with its own pass: a version this build
// wrote after the previous build's write would state them through this build's own write, and
// prove nothing of the catch-up.
//
// Beside a previous build that creates the three elements, such as this tree built as the previous
// build, its own write states every one of those facts, and the test reads them right after it.
// Beside one that announces the issue room, such as this tree, the issue is born converted, and its
// blocks' nodes, their block_refs rows and its settlement are keyed by its issue's room
// (refs.DocumentRoomSQL), which the test reads them under. A previous build that does not read them
// refuses every write of this test, and the test skips, naming its block schema version.
func TestADecisionBlockABuildWithoutTheTypedNodePassAddedGetsItsNodeFromThisBuildsTick(t *testing.T) {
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
	// The previous build starts first and this build beside it, as a rolling update starts this
	// build, and this build writes first: an issue this build created alone would be born converted
	// (R5 of this branch's spec), and a build before the issue room reads its every edit as empty.
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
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
	// The room the spec is edited in (documentRoom): the spec itself where the issue is not born
	// converted, and its issue's room where it is, beside a previous build that announces the issue
	// room. That room keys the blocks' nodes, their block_refs rows and the spec's settlement.
	room := documentRoom(t, builds.database, issue.PrimaryArtifactID)
	var refKey string
	if err := builds.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, room).Scan(&refKey); err != nil {
		t.Fatalf("read the ref_key of the spec's room: %v", err)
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
				room).Scan(&owed); err != nil {
				t.Fatalf("read the spec's pending settlement: %v", err)
			}
			return fmt.Sprintf("the spec owes a settlement %t", owed), !owed
		})
	}
	settled("this build's settlement of its write of the spec")
	stopProcess(t, current)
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
		// The version as the previous build left it, read while this build is stopped: no pass of
		// this build has read it yet.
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

		// The issue room step held: it would convert the issue once the previous build has left.
		builds.startCurrent(t, map[string]string{"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_HOLD_ISSUE_ROOM_STEP": "1"})
		stopProcess(t, previous)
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
	`, room, refs.TupleShaped, refs.BlockNodeKind, address("r2")).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the block_refs row of a2's shaped: %v", err)
	}
	if nodeKind != graphstore.KindAsk || nodeAddress != storeAsk {
		t.Errorf("%s the block_refs row of a2's shaped names the node (%s, %s), want the ask's node (%s, %s)", when, nodeKind, nodeAddress, graphstore.KindAsk, storeAsk)
	}
	read.requireTies(when, refs.BlockNodeKind, address("d1"), graphstore.TupleDecidedBy, session)
	read.requireTies(when, refs.BlockNodeKind, address("d1"), refs.TupleFromAsk, graphstore.KindAsk+":"+transportAsk)
}

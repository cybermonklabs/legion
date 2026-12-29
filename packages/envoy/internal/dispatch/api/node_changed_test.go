package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type nodeChangedRow struct {
	actor   model.Actor
	notify  bool
	quiet   bool
	bytes   int
	payload model.NodeChangedEventPayload
}

func nodeChangedEvents(t *testing.T, database *store.Store, issue string) []nodeChangedRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, actor, notify, issue_key, payload::text from events where issue_key = $1 and type = $2 order by seq
	`, issue, model.NodeChangedEventType)
	if err != nil {
		t.Fatalf("read the node.changed events of %s: %v", issue, err)
	}
	defer rows.Close()
	var found []nodeChangedRow
	for rows.Next() {
		var row nodeChangedRow
		var kind, key, payload string
		var actor []byte
		if err := rows.Scan(&kind, &actor, &row.notify, &key, &payload); err != nil {
			t.Fatalf("read a node.changed event: %v", err)
		}
		if err := json.Unmarshal(actor, &row.actor); err != nil {
			t.Fatalf("decode a node.changed actor: %v", err)
		}
		if err := json.Unmarshal([]byte(payload), &row.payload); err != nil {
			t.Fatalf("decode a node.changed payload %s: %v", payload, err)
		}
		row.bytes = len(payload)
		row.quiet = events.Quiet(model.Event{IssueKey: &key, Type: kind, Actor: row.actor, Payload: row.payload})
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the node.changed events: %v", err)
	}
	return found
}

func describeChanged(node model.ChangedNode) string {
	before := "none"
	if node.StateBefore != nil {
		before = *node.StateBefore
	}
	return node.Act + " " + node.Kind + " " + before + "->" + node.StateAfter + " under " + node.Under
}

func describeAll(nodes []model.ChangedNode) []string {
	described := make([]string, len(nodes))
	for index, node := range nodes {
		described[index] = describeChanged(node)
	}
	return described
}

// A write batch of requirements and checks appends one node.changed on the issue in its own
// transaction, naming each node it changed in the order its ops first name it; a batch that
// changes nothing, and a refused one, append none. A person's act notifies, and an agent's is
// quiet: it wakes nobody, and only the pages open on the issue read it.
func TestANodeWriteBatchAppendsOneNodeChangedEvent(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	messageID := source[len(source)-36:]

	proposed := rig.write("an agent proposes two requirements", nodeOperationsAgent,
		map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source},
		map[string]any{"op": "create", "kind": "requirement", "text": "A write is read back at once.", "under": source},
	)
	logged := nodeChangedEvents(t, rig.database, rig.issue)
	if len(logged) != 1 {
		t.Fatalf("the agent's batch appended %d node.changed events, want 1", len(logged))
	}
	first := logged[0]
	under := "dispatch://" + rig.issue + "/message/" + messageID
	if got, want := describeAll(first.payload.Nodes), []string{
		"proposed requirement none->proposed under " + under,
		"proposed requirement none->proposed under " + under,
	}; !slices.Equal(got, want) {
		t.Fatalf("the agent's batch names %q, want %q", got, want)
	}
	for index, node := range first.payload.Nodes {
		if node.Address != proposed[index].Address {
			t.Errorf("node %d is %s, want %s, in the order of the ops", index, node.Address, proposed[index].Address)
		}
		if node.Author.Kind != "session" || node.Author.ID != "session-0123456789abcdef" {
			t.Errorf("node %d's author is %+v, want the agent's session", index, node.Author)
		}
	}
	if first.payload.Nodes[0].Text != "Writes keep their order." || first.payload.Nodes[0].TextCut {
		t.Errorf("the first node carries %q (cut %v), want its words whole", first.payload.Nodes[0].Text, first.payload.Nodes[0].TextCut)
	}
	if first.actor.Kind != "session" || first.notify || !first.quiet {
		t.Errorf("the agent's event is by %+v, notify %v, quiet %v; want the agent's, not notifying and quiet", first.actor, first.notify, first.quiet)
	}

	rig.write("alice accepts one and rejects the other", "alice", nodeOp("settle", proposed[0]), nodeOp("delete", proposed[1]))
	logged = nodeChangedEvents(t, rig.database, rig.issue)
	if len(logged) != 2 {
		t.Fatalf("after alice's batch the issue holds %d node.changed events, want 2", len(logged))
	}
	verdict := logged[1]
	if got, want := describeAll(verdict.payload.Nodes), []string{
		"accepted requirement proposed->settled under " + under,
		"rejected requirement proposed->gone under " + under,
	}; !slices.Equal(got, want) {
		t.Fatalf("alice's batch names %q, want %q", got, want)
	}
	if verdict.actor.Kind != "user" || verdict.actor.ID != "alice" || !verdict.notify || verdict.quiet {
		t.Errorf("alice's event is by %+v, notify %v, quiet %v; want alice's, notifying and not quiet", verdict.actor, verdict.notify, verdict.quiet)
	}

	unchanged := rig.write("alice writes the settled requirement's words as they stand", "alice",
		map[string]any{"op": "text", "node": proposed[0].Address, "text": "Writes keep their order."})
	if unchanged[0].State != graphstore.StateSettled {
		t.Fatalf("the unchanged requirement answers %+v, want it settled", unchanged[0])
	}
	if got := len(nodeChangedEvents(t, rig.database, rig.issue)); got != 2 {
		t.Fatalf("a batch that changes no node left %d node.changed events, want still 2", got)
	}

	rig.refused("a batch whose second op is refused", rig.send("alice",
		map[string]any{"op": "create", "kind": "requirement", "text": "Never written.", "under": source},
		map[string]any{"op": "settle", "node": proposed[0].Address},
	), http.StatusConflict, "NODE_NOT_PROPOSED")
	if got := len(nodeChangedEvents(t, rig.database, rig.issue)); got != 2 {
		t.Fatalf("a refused batch left %d node.changed events, want still 2", got)
	}
}

// Each node a write changed is named with what the write did to it: a person's own requirement is
// accepted from the start, an edit of its words or a check's fields is edited, a new parent is
// moved, an undo of a delete is restored, an undo of an accept makes it a proposal again, a delete
// by its author is withdrawn and by anyone else rejected. The node's place is the canonical
// reference of its parent, whatever form the write named it in.
func TestANodeChangedNamesWhatTheWriteDidToEachNode(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	other := rig.comment("alice", map[string]any{"body": "And the retries?"})
	last := func(name string) []string {
		t.Helper()
		logged := nodeChangedEvents(t, rig.database, rig.issue)
		if len(logged) == 0 {
			t.Fatalf("%s: no node.changed event", name)
		}
		return describeAll(logged[len(logged)-1].payload.Nodes)
	}
	want := func(name string, wanted ...string) {
		t.Helper()
		if got := last(name); !slices.Equal(got, wanted) {
			t.Fatalf("%s names %q, want %q", name, got, wanted)
		}
	}

	requirement := rig.requirement("alice", source)
	want("alice writes a requirement", "accepted requirement none->settled under "+source)
	check := rig.check("alice", requirement.Address)
	want("alice writes a check", "accepted check none->settled under "+requirement.Address)

	words := rig.write("alice edits the requirement's words", "alice", nodeOp("text", requirement, "text", "Writes keep the order they were sent in."))[0]
	want("alice's edit", "edited requirement settled->settled under "+source)
	if node := nodeChangedEvents(t, rig.database, rig.issue); node[len(node)-1].payload.Nodes[0].Text != "Writes keep the order they were sent in." {
		t.Fatalf("the edit carries %q, want the new words", node[len(node)-1].payload.Nodes[0].Text)
	}
	fields := rig.write("alice changes the check's surface", "alice", nodeOp("set", check, "fields", map[string]string{"surface": "api"}))[0]
	want("alice's field change", "edited check settled->settled under "+requirement.Address)
	moved := rig.write("alice moves the requirement", "alice", nodeOp("move", words, "under", other))[0]
	want("alice's move", "moved requirement settled->settled under "+other)
	unsettled := rig.write("alice undoes her accept", "alice", nodeOp("unsettle", moved))[0]
	want("alice's undo of an accept", "proposed requirement settled->proposed under "+other)
	settledAgain := rig.write("alice accepts it again", "alice", nodeOp("settle", unsettled))[0]
	gone := rig.write("alice deletes her requirement and its check", "alice", nodeOp("delete", fields), nodeOp("delete", settledAgain))
	want("alice's delete of her own", "withdrawn check settled->gone under "+requirement.Address, "withdrawn requirement settled->gone under "+other)
	rig.write("alice restores them", "alice", nodeOp("restore", gone[1]), nodeOp("restore", gone[0]))
	want("alice's undo of a delete", "restored requirement gone->settled under "+other, "restored check gone->settled under "+requirement.Address)

	agent := personalTokenOwnedBy(t, rig.database, "alice")
	own := rig.requirement(agent, source)
	want("an agent's proposal", "proposed requirement none->proposed under "+source)
	edited := rig.write("the agent edits its proposal", agent, nodeOp("text", own, "text", "Writes keep their order, always."))[0]
	want("the agent's edit", "edited requirement proposed->proposed under "+source)
	rig.write("bob rejects the agent's proposal", "bob", nodeOp("delete", edited))
	want("bob's delete of the agent's proposal", "rejected requirement proposed->gone under "+source)
}

// The v1 settle and state routes on a requirement or a check queue their node.changed through the
// one hook (queueNodeStateChanged): the state the node held before the write and the one it holds
// after, and nothing where the write moved no state.
func TestAStateWriteOfARequirementQueuesOneNodeChanged(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}
	source := rig.source()
	proposal := rig.requirement(nodeOperationsAgent, source)
	id := proposal.Address[len(proposal.Address)-36:]
	alice := model.BrowserActor("alice")
	write := func(name, state string) []model.Event {
		t.Helper()
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		node, found, err := graphstore.ReadAnyNode(ctx, tx, graphstore.KindRequirement, id)
		if err != nil || !found {
			t.Fatalf("%s: read the requirement: found=%v err=%v", name, found, err)
		}
		previous := node.State
		if previous != state {
			if _, err := graphstore.WriteState(ctx, tx, []graphstore.Node{node}, state, time.Now().UTC(), alice); err != nil {
				t.Fatalf("%s: write the state: %v", name, err)
			}
		}
		changed, err := served.queueNodeStateChanged(ctx, tx, alice, issue.Key, graphstore.KindRequirement, id, previous)
		if err != nil {
			t.Fatalf("%s: queue the event: %v", name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if changed := write("alice settles it", graphstore.StateSettled); len(changed) != 1 {
		t.Fatalf("a settle queued %d events, want 1", len(changed))
	}
	if changed := write("alice settles it again", graphstore.StateSettled); len(changed) != 0 {
		t.Fatalf("a write of the state the node holds queued %d events, want none", len(changed))
	}
	write("alice deletes it", graphstore.StateGone)
	logged := nodeChangedEvents(t, database, issue.Key)
	if len(logged) != 3 {
		t.Fatalf("the issue holds %d node.changed events, want the agent's, the settle's and the delete's", len(logged))
	}
	if got, want := describeChanged(logged[1].payload.Nodes[0]), "accepted requirement proposed->settled under "+source; got != want {
		t.Fatalf("the settle names %q, want %q", got, want)
	}
	if got := logged[2].payload.Nodes[0]; got.Act != model.NodeActRejected || got.StateBefore == nil || *got.StateBefore != graphstore.StateSettled {
		t.Fatalf("the delete names %s, want the agent's settled proposal rejected", describeChanged(got))
	}
}

type nodeWriteRecipients struct {
	Recipients model.WriteRecipients `json:"write_recipients"`
}

func sessionsOf(recipients model.WriteRecipients) []string {
	var sessions []string
	for _, item := range recipients.Items {
		if item.Kind == "session" {
			sessions = append(sessions, item.ID+" "+item.State)
		}
	}
	slices.Sort(sessions)
	return sessions
}

// A person's act wakes whom a person's comment on the issue wakes - the session that holds the
// issue's claim among them - and the author session of each proposal it judged, which holds no
// claim; an agent's own act wakes nobody, itself included.
func TestANodeChangedWakesWhomAPersonsCommentWakesAndTheProposalsAuthor(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: database}, ids)
	}
	issue := createInteractionIssue(t, handler, "TREE", "A conversation tree", "The quick brown fox jumps.\n")
	rig := nodeOperationsRig{t: t, handler: handler, database: database, issue: issue.Key}
	const claimant, author = "ses_tree_claimant", "session-0123456789abcdef"
	claimIssueFor(t, database, issue.Key, claimant)
	source := rig.source()

	asAgent := rig.send(nodeOperationsAgent, map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": source})
	if asAgent.Code != http.StatusOK {
		t.Fatalf("the agent's proposal: status=%d body=%s", asAgent.Code, asAgent.Body.String())
	}
	if got := decodeBody[nodeWriteRecipients](t, asAgent).Recipients; len(got.Items) != 0 || len(got.EventIDs) != 1 {
		t.Fatalf("the agent's proposal reaches %+v, want nobody, from one event", got)
	}

	proposal := decodeBody[nodeOperationsAnswer](t, asAgent).Nodes[0]
	comment := rig.send("alice", map[string]any{"op": "settle", "node": proposal.Address, "revision": proposal.Revision})
	if comment.Code != http.StatusOK {
		t.Fatalf("alice's accept: status=%d body=%s", comment.Code, comment.Body.String())
	}
	got := decodeBody[nodeWriteRecipients](t, comment).Recipients
	if want := []string{claimant + " routed", author + " routed"}; !slices.Equal(sessionsOf(got), want) || len(got.EventIDs) != 1 {
		t.Fatalf("alice's accept reaches %q (events %v), want %q", sessionsOf(got), got.EventIDs, want)
	}

	personal := rig.comment("alice", map[string]any{"body": "And the retries?"})
	own := rig.send("alice", map[string]any{"op": "create", "kind": "requirement", "text": "Reads see writes.", "under": personal})
	if own.Code != http.StatusOK {
		t.Fatalf("alice's own requirement: status=%d body=%s", own.Code, own.Body.String())
	}
	got = decodeBody[nodeWriteRecipients](t, own).Recipients
	if want := []string{claimant + " routed"}; !slices.Equal(sessionsOf(got), want) || len(got.EventIDs) != 1 {
		t.Fatalf("alice's own requirement reaches %q (events %v), want %q: she wrote it, so no session is its author", sessionsOf(got), got.EventIDs, want)
	}
}

// The words of a batch's nodes together ride under one comment body's bound: a node's words ride
// whole while they fit their share, and the rest are cut at a line and marked, so a batch of 100
// long nodes stays far inside the bus's payload.
func TestANodeChangedCutsTheWordsOfABatchToOneEventBody(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	long := strings.Repeat("A requirement long enough to share the bound.\n", 20)
	ops := make([]map[string]any, 100)
	for index := range ops {
		ops[index] = map[string]any{"op": "create", "kind": "requirement", "text": long, "under": source}
	}
	ops[0]["text"] = "Short."
	rig.write("alice writes 100 requirements", "alice", ops...)
	logged := nodeChangedEvents(t, rig.database, rig.issue)
	if len(logged) != 1 || len(logged[0].payload.Nodes) != 100 {
		t.Fatalf("the batch appended %d events, want one of 100 nodes", len(logged))
	}
	total := 0
	for index, node := range logged[0].payload.Nodes {
		units := len(utf16.Encode([]rune(node.Text)))
		total += units
		switch {
		case index == 0 && (node.Text != "Short." || node.TextCut):
			t.Fatalf("the short node carries %q (cut %v), want it whole", node.Text, node.TextCut)
		case index > 0 && (!node.TextCut || !strings.HasPrefix(long, node.Text) || !strings.HasSuffix(node.Text, ".")):
			t.Fatalf("node %d carries %d units (cut %v), want a cut at a line of its words", index, units, node.TextCut)
		}
	}
	if total > contracts.DispatchEventBodyMax {
		t.Fatalf("the batch carries %d units of words, past the %d of one event body", total, contracts.DispatchEventBodyMax)
	}
	if logged[0].bytes > 256*1024 {
		t.Fatalf("the payload is %d bytes, want well inside the bus's 1 MiB", logged[0].bytes)
	}
}

// What a write did to a node follows from its state and content before and after the write and
// from its writer: an agent's delete of its own proposal, which it may make without approve, is
// withdrawn, as a person's delete of what she wrote is, and a delete by a writer that holds
// approve of another's node is rejected.
func TestANodesActFollowsItsStatesItsContentAndItsWriter(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "ses_tree_writer01"}
	alice := model.BrowserActor("alice")
	proposal := nodeSnapshot{state: graphstore.StateProposed, text: "Writes keep their order.", underKind: graphstore.KindMessage, underID: "m-1", revision: "1", author: agent}
	with := func(change func(*nodeSnapshot)) nodeSnapshot {
		node := proposal
		node.revision = "2"
		change(&node)
		return node
	}
	for _, tc := range []struct {
		name   string
		was    *nodeSnapshot
		now    nodeSnapshot
		writer model.Actor
		want   string
	}{
		{"an agent's new node", nil, proposal, agent, model.NodeActProposed},
		{"a person's new node", nil, with(func(n *nodeSnapshot) { n.state = graphstore.StateSettled }), alice, model.NodeActAccepted},
		{"a node created and deleted in one write", nil, with(func(n *nodeSnapshot) { n.state = graphstore.StateGone }), agent, ""},
		{"a write that left the node as it was", &proposal, proposal, alice, ""},
		{"an agent's delete of its own proposal", &proposal, with(func(n *nodeSnapshot) { n.state = graphstore.StateGone }), agent, model.NodeActWithdrawn},
		{"a person's delete of an agent's proposal", &proposal, with(func(n *nodeSnapshot) { n.state = graphstore.StateGone }), alice, model.NodeActRejected},
		{"a person's accept", &proposal, with(func(n *nodeSnapshot) { n.state = graphstore.StateSettled }), alice, model.NodeActAccepted},
		{"a new parent", &proposal, with(func(n *nodeSnapshot) { n.underKind, n.underID = graphstore.KindComment, "c-1" }), agent, model.NodeActMoved},
		{"new words and a new parent", &proposal, with(func(n *nodeSnapshot) { n.text, n.underID = "Reads see writes.", "m-2" }), agent, model.NodeActEdited},
		{"a change of fields or serves alone", &proposal, with(func(*nodeSnapshot) {}), agent, model.NodeActEdited},
	} {
		if got := nodeAct(tc.was, tc.now, tc.writer); got != tc.want {
			t.Errorf("%s: act %q, want %q", tc.name, got, tc.want)
		}
	}
	settled := with(func(n *nodeSnapshot) { n.state = graphstore.StateSettled })
	gone := with(func(n *nodeSnapshot) { n.state = graphstore.StateGone })
	if got := nodeAct(&settled, with(func(*nodeSnapshot) {}), alice); got != model.NodeActProposed {
		t.Errorf("an undo of an accept: act %q, want proposed", got)
	}
	if got := nodeAct(&gone, settled, alice); got != model.NodeActRestored {
		t.Errorf("an undo of a delete: act %q, want restored", got)
	}
}

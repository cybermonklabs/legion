package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const runCloseSpec = "Context\n\n" +
	":::ask{#deleted-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func changedByRunInto(t *testing.T, database *store.Store, run string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select from_kind || '/' || from_id from graph_tuples
		where kind = $1 and to_kind = $2 and to_id = $3
		order by 1
	`, graphstore.TupleChangedByRun, graphstore.KindInteraction, run)
	if err != nil {
		t.Fatalf("read the changed_by_run tuples to run %s: %v", run, err)
	}
	var from []string
	for rows.Next() {
		var node string
		if err := rows.Scan(&node); err != nil {
			rows.Close()
			t.Fatalf("read a changed_by_run tuple to run %s: %v", run, err)
		}
		from = append(from, node)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the changed_by_run tuples to run %s: %v", run, err)
	}
	return from
}

func changedByRunOutOf(t *testing.T, database *store.Store, kind, id string) []string {
	t.Helper()
	edges, err := refs.Edges(context.Background(), database.Pool, recordedReader(t, database.Pool, runDocumentAuthor), refs.Query{Direction: "out", Kind: kind, ID: id})
	if err != nil {
		t.Fatalf("read alice's ?from= of %s/%s: %v", kind, id, err)
	}
	var to []string
	for _, edge := range edges {
		if edge.Kind == graphstore.TupleChangedByRun {
			to = append(to, edge.Node.Kind+"/"+edge.Node.ID)
		}
	}
	slices.Sort(to)
	return to
}

func storedBlockNodes(t *testing.T, database *store.Store, refKey string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, state from graph_nodes where kind = $1 and starts_with(id, $2)
	`, refs.BlockNodeKind, refKey+"#")
	if err != nil {
		t.Fatalf("read the block nodes of %s: %v", refKey, err)
	}
	nodes := map[string]string{}
	for rows.Next() {
		var address, state string
		if err := rows.Scan(&address, &state); err != nil {
			rows.Close()
			t.Fatalf("read a block node of %s: %v", refKey, err)
		}
		nodes[address] = state
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block nodes of %s: %v", refKey, err)
	}
	return nodes
}

// on the request's own context, which carries the run (withinGoingRun), and that settlement is
func TestACloseMadeForARunSettlesTheIssuesDocumentsForNoRun(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name, method string
		path         func(string) string
		body         map[string]any
		notes        bool
	}{
		{"PATCH", http.MethodPatch, func(key string) string { return "/api/v1/issues/" + key }, map[string]any{"status": "done"}, false},
		{"PUT state", http.MethodPut, issueStatePath, map[string]any{"state": "done", "reason": "Closed for the run."}, true},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
			documentService := deps.Docs.(*docs.Service)
			ctx := context.Background()
			issue := createInteractionIssue(t, handler, "RCL", "A close made for a run", runCloseSpec)
			spec := readDecisionDocument(t, database, issue.Key, "spec")
			settleIssue(t, documentService, issue.Key)
			awaitSettled(t, database, spec.id)
			ask := requireBlockAsk(t, handler, issue.Key, spec.id, "deleted-decision")

			const reworded, appended = "Context, reworded in the browser", "Added in the browser."
			added, err := pmdoc.Parse(appended + "\n")
			if err != nil {
				t.Fatalf("parse the browser's paragraph: %v", err)
			}
			peer := connectBrowserPeer(t, documentService, spec.id)
			testcleanup.Add(t, peer.close)
			stored := storedUpdateCount(t, database, spec.id)
			peer.edit(t, func(tree *pmdoc.Node) error {
				kept := slices.DeleteFunc(slices.Clone(tree.Children), func(child *pmdoc.Node) bool {
					return child.ID() == "deleted-decision"
				})
				if len(kept) == len(tree.Children) {
					return fmt.Errorf("the document holds no block %q to delete", "deleted-decision")
				}
				tree.Children = append(kept, added.Children...)
				return replaceFirstParagraph("Context", reworded)(tree)
			})
			peer.barrier(t)
			awaitStoredUpdates(t, database, spec.id, stored+1)
			awaitOwedSettlement(t, database, spec.id)
			if before := readBlockAsk(t, handler, ask); before.State != "open" {
				t.Fatalf("the decision whose block the browser deleted reads %s before the close, want open: no settlement may have run yet", before.State)
			}

			run, err := directServer(deps).recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "alice"}, "", "Close the issue for me.")
			if err != nil {
				t.Fatalf("record alice's run: %v", err)
			}
			runWindowAhead(t, database, run.ID)
			closed := requestForRun(t, handler, route.method, route.path(issue.Key), route.body, "alice", run.ID)
			t.Logf("alice's close of %s under run %s: status=%d body=%s", issue.Key, run.ID, closed.Code, closed.Body.String())
			if closed.Code != http.StatusOK {
				t.Fatalf("close %s under run %s's header: status=%d body=%s", issue.Key, run.ID, closed.Code, closed.Body.String())
			}
			if status, _ := (ruleRig{database: database}).issue(t, issue.Key); status != "done" {
				t.Fatalf("the close under run %s left %s %s, want done", run.ID, issue.Key, status)
			}

			retracted := readBlockAsk(t, handler, ask)
			if resolution := retracted.Resolution; retracted.State != "resolved" || resolution == nil || resolution.Kind != "retracted" ||
				!resolution.Actor.SameAs(docs.SettlementActor) || !strings.HasPrefix(resolution.Reason, docs.SettlementRetractionReason) {
				t.Fatalf("the decision whose block the browser deleted reads %s with %+v after the close, want retracted by %+v: the close's settlement did not save the update",
					retracted.State, resolution, docs.SettlementActor)
			}
			if _, version := documentTexts(t, handler, spec.id); !strings.Contains(version, reworded) || !strings.Contains(version, appended) ||
				strings.Contains(version, "#deleted-decision") {
				t.Fatalf("the spec's latest version reads:\n%s\nwant the browser's update saved", version)
			}
			ids := blockIDsByText(t, handler, spec.id)
			if ids[reworded] == "" || ids[appended] == "" {
				t.Fatalf("the spec's blocks by text are %v, want the reworded and the added paragraph", ids)
			}
			blocks := storedBlockNodes(t, database, spec.refKey)
			t.Logf("the block nodes of %s after the close: %v", spec.refKey, blocks)
			for _, moved := range []struct{ what, address, state string }{
				{"deleted ask block", spec.address("deleted-decision"), graphstore.StateGone},
				{"reworded paragraph", spec.address(ids[reworded]), graphstore.StateLive},
				{"added paragraph", spec.address(ids[appended]), graphstore.StateLive},
			} {
				if state := blocks[moved.address]; state != moved.state {
					t.Fatalf("the node block/%s of the %s is %q after the close, want %s: the close's settlement did not index it", moved.address, moved.what, state, moved.state)
				}
			}

			if held := changedByRunCount(t, database, graphstore.KindAsk, ask, run.ID); held != 0 {
				t.Errorf("the node ask/%s, which the close's settlement retracted, holds %d changed_by_run tuples to run %s, want none: the settlement is made for no run",
					ask, held, run.ID)
			}
			if read := changedByRunOutOf(t, database, graphstore.KindAsk, ask); len(read) != 0 {
				t.Errorf("alice's ?from= of the node ask/%s, which the close's settlement retracted, lists the changed_by_run edges to %v, want none, to run %s or any other",
					ask, read, run.ID)
			}
			for _, address := range slices.Sorted(maps.Keys(blocks)) {
				if held := changedByRunCount(t, database, refs.BlockNodeKind, address, run.ID); held != 0 {
					t.Errorf("the node block/%s (%s), which the close's settlement indexed, holds %d changed_by_run tuples to run %s, want none: the settlement is made for no run",
						address, blocks[address], held, run.ID)
				}
				if read := changedByRunOutOf(t, database, refs.BlockNodeKind, address); len(read) != 0 {
					t.Errorf("alice's ?from= of the node block/%s (%s), which the close's settlement indexed, lists the changed_by_run edges to %v, want none, to run %s or any other",
						address, blocks[address], read, run.ID)
				}
			}

			if held := changedByRunCount(t, database, graphstore.KindIssue, issue.Key, run.ID); held != 1 {
				t.Errorf("the node issue/%s holds %d changed_by_run tuples to run %s after the close made for it, want the one the close's own write appends",
					issue.Key, held, run.ID)
			}
			if read, want := changedByRunOutOf(t, database, graphstore.KindIssue, issue.Key), []string{graphstore.KindInteraction + "/" + run.ID}; !slices.Equal(read, want) {
				t.Errorf("alice's ?from= of the node issue/%s lists the changed_by_run edges to %v, want %v, the close's own", issue.Key, read, want)
			}
			own := []string{graphstore.KindIssue + "/" + issue.Key}
			if route.notes {
				var note string
				if err := database.Pool.QueryRow(ctx, `select id::text from messages where issue_key = $1`, issue.Key).Scan(&note); err != nil {
					t.Fatalf("read the note of the close's reason: %v", err)
				}
				own = append(own, graphstore.KindMessage+"/"+note)
			}
			if into := changedByRunInto(t, database, run.ID); !slices.Equal(into, own) {
				t.Errorf("the nodes %v hold a changed_by_run tuple to run %s, want only %v, the close's own writes", into, run.ID, own)
			}
			readers := runDocumentRig{handler: handler, database: database, issue: issue.Key, run: run.ID}
			want := make([]string, len(own))
			for index, node := range own {
				want[index] = graphstore.TupleChangedByRun + " " + node
			}
			if read := readers.intoRun(t, "after the close"); !slices.Equal(read, want) {
				t.Errorf("alice's ?to= of run %s lists %v, want %v, the close's own writes alone", run.ID, read, want)
			}
		})
	}
}

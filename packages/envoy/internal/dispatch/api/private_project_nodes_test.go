// private_project_nodes_test.go holds a node of the reference graph, named in the path or the body
// of a write under an issue its caller reads, to the project rule private_project_items_test.go
// holds the item the path names to: a lens, an issue's node or an ask's node of a project the caller
// does not read answers as a node no row holds, and the write reads nothing of it.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// privateLens is the lens TestANodeOfAPrivateProjectAnswersAsAMissingNodeUnderAPublicIssue writes
// on the private project's issue, and missingLens one no row holds.
const (
	privateLens = "3f1c9a2e-6b7d-4e8f-9a0b-1c2d3e4f5a6b"
	missingLens = "4a2d0b3f-7c8e-4f90-8b1c-2d3e4f5a6b7c"
)

// nodeWrites are writes under the public project's issue that name a node of another issue: in the
// path ({node}) or in the body ({lens}, {spec}). Each is sent once naming the private project's node
// and once naming the missing one.
var nodeWrites = []struct{ name, method, path, body string }{
	{"a finding under a lens", http.MethodPost, "/api/v1/issues/{public}/nodes/{node}/findings", `{"text":"The import holds a lock."}`},
	{"a pointer out of a lens", http.MethodPost, "/api/v1/issues/{public}/nodes/{node}/pointers",
		`{"kind":"has_kind","action":"retarget","from":"trade-off","to":"botec"}`},
	{"a node's state", http.MethodPost, "/api/v1/issues/{public}/nodes/{issueNode}/state", `{"state":"live"}`},
	{"an ask node's state", http.MethodPost, "/api/v1/issues/{public}/nodes/{askNode}/state", `{"state":"live"}`},
	{"a risk under a lens", http.MethodPost, "/api/v1/issues/{public}/risks",
		`{"lens":"dispatch://lens/{lens}","heading":"The import stalls.","early_warning":"Rows stop.","prevention":"Batch it."}`},
	{"a lens on a spec", http.MethodPost, "/api/v1/issues/{public}/lenses", `{"on":"dispatch://{issue}/spec","kind":"trade-off"}`},
}

// TestANodeOfAPrivateProjectAnswersAsAMissingNodeUnderAPublicIssue: each write of nodeWrites, by the
// unlisted person under the public project's issue, answers a node of the private project exactly as
// it answers a node no row holds, status, body and headers, and the handler sends no statement that
// names the private project's lens, issue or ask, but the one that asks whether the node stands
// under the path's issue (nodeStandsUnderIssueQuery), which reads no more than that. The control
// sends the finding as the private project's owner under the private issue, and the same
// instrument sees that handler read the lens.
func TestANodeOfAPrivateProjectAnswersAsAMissingNodeUnderAPublicIssue(t *testing.T) {
	t.Parallel()
	reads := &hiddenRowReads{}
	rig := newPrivateItemRig(t, testServerOptions{store: storetest.TracedStore(t, storetest.Open(t), reads)})
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the private lens's write: %v", err)
	}
	owner := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, err := writeReasoningNodes(ctx, tx, reasoningWrite{
		reasoningCaller: reasoningCaller{proving: owner, recorded: owner}, issue: rig.private.issue, at: time.Now(),
		nodes: []reasoningNode{newLens(privateLens, "trade-off", storedEnd{kind: graphstore.KindIssue, id: rig.private.issue}, "", nil)},
	}); err != nil {
		t.Fatalf("write the private lens: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the private lens: %v", err)
	}
	hidden := []string{privateLens, rig.private.issue, rig.private.ask}
	fill := func(text, lens, issue, ask string) string {
		return strings.NewReplacer("{public}", rig.public.issue, "{lens}", lens, "{issue}", issue,
			"{node}", url.PathEscape(graphstore.KindLens+"/"+lens), "{issueNode}", url.PathEscape(graphstore.KindIssue+"/"+issue),
			"{askNode}", url.PathEscape("ask/"+ask)).Replace(text)
	}
	routes := map[string]apiRoute{}
	for _, route := range rig.served.routes() {
		routes[route.Method+" "+route.Pattern] = route
	}
	serve := func(name string, request *http.Request) (*httptest.ResponseRecorder, []sentStatement) {
		route, held := routes[name]
		if !held {
			t.Fatalf("no route %s", name)
		}
		own := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			own(w, r.WithContext(context.WithValue(r.Context(), handlerStatementsKey{}, true)))
		}
		mux := http.NewServeMux()
		mux.Handle(name, rig.served.routeHandler(route))
		reads.take()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response, reads.take()
	}
	for nth, write := range nodeWrites {
		pattern := strings.NewReplacer("{public}", "{key}", "{node}", "{id}", "{issueNode}", "{id}", "{askNode}", "{id}").Replace(write.path)
		name := write.method + " " + pattern
		send := func(lens, issue, ask, as string) (*httptest.ResponseRecorder, []sentStatement) {
			request := rawDispatchRequest(write.method, fill(write.path, lens, issue, ask), fill(write.body, lens, issue, ask), unlistedPerson)
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("node-write-%d-%s", nth, as))
			return serve(name, request)
		}
		missing, _ := send(missingLens, missingIssue, missingAsk, "missing")
		answer, sent := send(privateLens, rig.private.issue, rig.private.ask, "hidden")
		private := strings.NewReplacer(missingLens, privateLens, missingIssue, rig.private.issue, missingAsk, rig.private.ask,
			fmt.Sprintf("node-write-%d-missing", nth), fmt.Sprintf("node-write-%d-hidden", nth))
		for _, difference := range answerDifferences(answer, missing, private) {
			t.Errorf("%s naming the private project's node: %s", write.name, difference)
		}
		for _, statement := range sent {
			if value, named := namesHidden(statement, hidden, nil); named && statement.sql != nodeStandsUnderIssueQuery {
				t.Errorf("%s naming the private project's node: its handler read %s: %s", write.name, value, strings.Join(strings.Fields(statement.sql), " "))
			}
		}
	}

	t.Run("control: the owner's finding under the private issue reads the lens", func(t *testing.T) {
		request := rawDispatchRequest(http.MethodPost, "/api/v1/issues/"+rig.private.issue+nodePath(graphstore.KindLens+"/"+privateLens, "findings"),
			`{"text":"The owner's finding."}`, brokerTestPerson)
		request.Header.Set(contracts.IdempotencyKeyHeader, "node-write-control")
		response, sent := serve("POST /api/v1/issues/{key}/nodes/{id}/findings", request)
		if response.Code != http.StatusCreated {
			t.Fatalf("the owner's finding: status=%d body=%s", response.Code, response.Body.String())
		}
		for _, statement := range sent {
			if _, named := namesHidden(statement, []string{privateLens}, nil); named && statement.sql != nodeStandsUnderIssueQuery {
				return
			}
		}
		t.Fatalf("the owner's finding sent %d statements and none named the lens %s", len(sent), privateLens)
	})
}

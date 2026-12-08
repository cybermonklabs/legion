package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The references read's in statement (refs' linksInQuery) leaves the issue's own nodes out of the
// nodes that link into them by an anti-join, under each plan-cache mode (explaintest's
// PlanCacheModes). Over the large issue of
// TestTheReferencesReadAnswersAnIssueLinkedIntoByTenThousandBlocks (seedLinkedIntoIssue with 40
// documents of its own and 500 that link into them), its plan, read by EXPLAIN (ANALYZE, BUFFERS),
// holds a join node of join type Anti whose condition names the own relation's columns, x.kind and
// x.id, and no node whose filter holds `ROW(...) <> ALL ((InitPlan n).col1)`: a test of each link
// row against an array of the own nodes.
//
// That test costs link rows × own nodes: Postgres does not hash an array an InitPlan reads, so it
// compares each link row with the own nodes in turn, here each of 10,000 link rows with the 2,042
// rows of targets. A bound on the read's time alone cannot fail on a fast machine, as the times
// oneRowPerNode's comment gives show; the plan shows which form the statement takes on any
// machine.
//
// The statement is the one the server builds and binds (referencesInStatement), explained as the
// planner plans it for the server, with no setting of its own (explaintest.ExplainBuffered), on
// the seed's request store (storetest.Request) under the reader's viewer, so the plan is the one
// the request role gets. Both plans are printed in text form.
//
// Negative control: with the array put back in oneRowPerNode,
// `not (row(f.node_kind, f.node_id) = any(array(...)))` over the in statement's list,
// `select row(t.kind, t.id) from targets t`, the plan holds no anti-join, and the Subquery Scan of
// each of the links' five arms filters by
// `ROW(r_n.node_kind, r_n.node_id) <> ALL ((InitPlan n).col1)` under each mode, so the test fails
// naming that filter.
func TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAnAntiJoin(t *testing.T) {
	t.Parallel()
	seed := seedLinkedIntoIssue(t, 40, 500)
	request := storetest.Request(t, seed.served)
	ctx, in := referencesInStatement(t, seed, request)
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("the in statement's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, request.Pool, in, mode, "text"))
		var antiJoins int
		var arrayFilters []string
		for _, node := range explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, request.Pool, in, mode, "json")) {
			conditions := node.HashCond + " " + node.MergeCond + " " + node.JoinFilter
			if node.JoinType == "Anti" && ownKind.MatchString(conditions) && ownID.MatchString(conditions) {
				antiJoins++
			}
			for _, filter := range [...]struct{ label, text string }{{"Filter", node.Filter}, {"Join Filter", node.JoinFilter}} {
				if arrayOfOwnNodes.MatchString(filter.text) {
					arrayFilters = append(arrayFilters, "  "+node.String()+": "+filter.label+": "+filter.text)
				}
			}
		}
		if antiJoins == 0 {
			t.Errorf("under %s the in statement's plan holds no anti-join node whose condition names x.kind and x.id, the own nodes' columns", mode)
		}
		if len(arrayFilters) > 0 {
			t.Errorf("under %s the in statement's plan tests each link row against an array of the own nodes:\n%s",
				mode, strings.Join(arrayFilters, "\n"))
		}
	}
}

// referencesInStatement is the in statement of the references read of seed's issue as the server
// builds and binds it, for the acting reader of the route's test request
// (issueReferencesQueryRequest's X-Dispatch-User: alice) as the server's actingReader resolves
// it, under the viewer withViewer resolves for the request. refs.Closure runs on the request
// store through RecordedTx; the in statement is the one holding `targets (kind, id)`.
func referencesInStatement(t *testing.T, seed linkedIntoIssue, request *store.Store) (context.Context, explaintest.Statement) {
	t.Helper()
	httpRequest := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+seed.key+"/references", nil)
	httpRequest.Header.Set("X-Dispatch-User", "alice")
	refused := httptest.NewRecorder()
	who, ok := seed.server.actingReader(refused, httpRequest)
	if !ok {
		t.Fatalf("resolve the reader of the references request: status=%d body=%s", refused.Code, refused.Body.String())
	}
	var viewer model.Viewer
	resolved := false
	viewed(seed.server, func(_ http.ResponseWriter, r *http.Request) {
		viewer, resolved = store.ViewerFrom(r.Context())
	})(httptest.NewRecorder(), httpRequest)
	if !resolved {
		t.Fatalf("the server resolved no viewer for the references request")
	}
	ctx := store.WithViewer(context.Background(), viewer)
	tx, err := request.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references read: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	recorded := &explaintest.RecordedTx{Tx: tx}
	if _, err := refs.Closure(ctx, recorded, who, seed.key, text.Origins{}); err != nil {
		t.Fatalf("read the references of %s: %v", seed.key, err)
	}
	return ctx, recorded.Holding(t, "targets (kind, id)")
}

// ownKind and ownID match a column of the own nodes as the in statement's anti-join names it, by
// the alias oneRowPerNode gives their relation; arrayOfOwnNodes matches the test of a row against
// the array an InitPlan reads, which is how the statement left the own nodes out before.
var (
	ownKind         = regexp.MustCompile(`\bx\.kind\b`)
	ownID           = regexp.MustCompile(`\bx\.id\b`)
	arrayOfOwnNodes = regexp.MustCompile(`ROW\(.*\) <> ALL \(\(InitPlan \d+\)\.col\d+\)`)
)

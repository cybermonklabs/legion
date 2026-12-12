package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lensAdmissionRow is one node of a kind the Lens control stands on: its name, its address, the
// issue whose lens route admits it - the issue it stands under, its canonical owning key - and an
// issue whose route refuses it, because the node stands under another one.
type lensAdmissionRow struct {
	name, on, owner, refusedUnder string

	result bool
}

// lensAdmissionRows writes one node of each kind a lens stands on on the rig's issue, a child of
// it and another issue, and answers each as a row: a block of the issue's spec, an ask, a comment,
// a message, a lens, a finding, a risk, a constraint, the child issue, a result of the rig's check
// and a comment of the other issue, which a view of the rig's issue draws on its own issue's key.
func lensAdmissionRows(t *testing.T, rig reasoningRig) []lensAdmissionRow {
	t.Helper()
	created := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusCreated {
			t.Fatalf("write %s: status=%d body=%s", what, code, body)
		}
	}
	ask := createReferenceAPIAsk(t, rig.handler, rig.issue, "Which region holds the store?")
	comment := createReferenceAPIComment(t, rig.handler, rig.issue, "One region holds the store.")
	posted := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{
		"body": "The region is settled.", "actor": sessionActor(),
	})
	created("a message", posted.Code, posted.Body.String())
	message := decodeBody[struct {
		ID string `json:"id"`
	}](t, posted)
	lens := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", map[string]any{"findings": []string{"A region can fail."}})
	risked := rig.post("/risks", map[string]any{
		"lens": lens.Address, "heading": "The region fails.", "early_warning": "Errors climb.", "prevention": "Keep a replica.",
	}, "alice")
	created("a risk", risked.Code, risked.Body.String())
	risk := decodeBody[riskWritten](t, risked)
	constrained := rig.post("/constraints", map[string]any{"standard": "One store", "reference": "The design rule"}, "alice")
	created("a constraint", constrained.Code, constrained.Body.String())
	constraint := decodeBody[constraintRead](t, constrained)
	childAnswer := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "RSN", "title": "A child of the reasoned work", "parent": rig.issue, "force": true,
	}, "alice")
	created("the child issue", childAnswer.Code, childAnswer.Body.String())
	child := decodeBody[model.Issue](t, childAnswer)
	other := createInteractionIssue(t, rig.handler, "OTHER", "Other work", "Other words.")
	otherComment := createReferenceAPIComment(t, rig.handler, other.Key, "A comment of another issue.")
	recorded := recordResult(t, rig.handler, rig.issue, resultBody(rig.check, "pass", headCommit, nil))
	created("a result", recorded.Code, recorded.Body.String())
	result := decodeBody[recordedResult](t, recorded).Result
	return []lensAdmissionRow{
		{"a block of the issue's documents", rig.paragraph, rig.issue, other.Key, false},
		{"an ask", "dispatch://" + rig.issue + "/ask/" + ask.ID, rig.issue, other.Key, false},
		{"a comment", "dispatch://" + rig.issue + "/comment/" + comment.ID, rig.issue, other.Key, false},
		{"a message", "dispatch://" + rig.issue + "/message/" + message.ID, rig.issue, other.Key, false},
		{"a lens", lens.Address, rig.issue, other.Key, false},
		{"a finding", lens.Findings[0].Address, rig.issue, other.Key, false},
		{"a risk", risk.Address, rig.issue, other.Key, false},
		{"a constraint", constraint.Address, rig.issue, other.Key, false},
		{"a child issue", "dispatch://" + child.Key, child.Key, rig.issue, false},
		{"a result", refs.StoreRef(refs.ResultNodeKind, result.ID), result.CheckIssueKey, other.Key, true},
		{"a node of another issue drawn here", "dispatch://" + other.Key + "/comment/" + otherComment.ID, other.Key, rig.issue, false},
	}
}

func (r reasoningRig) lensesV2Response(query url.Values, login string) *httptest.ResponseRecorder {
	r.t.Helper()
	target := "/api/v2/lenses"
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	return dispatchRequest(r.t, r.handler, http.MethodGet, target, nil, login)
}

func (r reasoningRig) lensesV2(query url.Values, login string) nodeLenses {
	r.t.Helper()
	response := r.lensesV2Response(query, login)
	if response.Code != http.StatusOK {
		r.t.Fatalf("GET /api/v2/lenses?%s as %s: status=%d body=%s", query.Encode(), login, response.Code, response.Body.String())
	}
	return decodeBody[nodeLenses](r.t, response)
}

// TestALensOnAResultAndOnAnotherIssuesNodeIsAdmittedOrRefusedByItsRule holds the lens write to
// the issue each node stands under, one row for each kind a lens stands on, through the real
// routes. Each node takes a lens through POST /api/v1/issues/{key}/lenses under its canonical
// owning key, reads it back through the lens read and the backlink counter (for a result through
// refs.WithResultNodes), and refuses the same invocation under another issue. Default graph reads
// without refs.WithResultNodes continue to omit result nodes so deployed clients see unchanged
// answers. A result's recorded row is immutable: state and settle routes refuse every write and
// the stored check_results record stays unchanged with no graph_nodes row written for it.
func TestALensOnAResultAndOnAnotherIssuesNodeIsAdmittedOrRefusedByItsRule(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	ctx := context.Background()
	rows := lensAdmissionRows(t, rig)
	var resultLens lensInvoked
	var result lensAdmissionRow
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{"on": row.on, "kind": "botec"}
			written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+row.owner+"/lenses", body, "alice")
			if written.Code != http.StatusCreated {
				t.Fatalf("invoke a lens on %s under %s: status=%d body=%s", row.on, row.owner, written.Code, written.Body.String())
			}
			lens := decodeBody[lensInvoked](t, written)
			if lens.On != row.on {
				t.Errorf("the lens on %s answers it stands on %s", row.on, lens.On)
			}
			if row.result {
				result = row
				resultLens = lens
			}
			read := lensNamed(t, rig.lenses(row.on, "alice").Lenses, lens.Address)
			if read.On == nil || *read.On != row.on {
				t.Errorf("the lens read of %s answers its lens standing on %v", row.on, read.On)
			}
			kind, id, ok := decodeNodeAddress(row.on)
			if !ok {
				t.Fatalf("decode %s failed", row.on)
			}
			counts, err := refs.BacklinkCounts(refs.WithResultNodes(ctx), rig.database.Pool, model.Actor{Kind: "user", ID: "alice"}, kind, []string{id}, nil)
			if err != nil || counts[id] < 1 {
				t.Errorf("the backlink count of %s is %v (%v), want the lens on it counted", row.on, counts, err)
			}
			refused := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+row.refusedUnder+"/lenses", body, "alice")
			requireRefusedNaming(t, "a lens on "+row.on+" under "+row.refusedUnder, refused, http.StatusNotFound, "NOT_FOUND", row.on)
		})
	}

	// A lens standing on a result belongs to that result's check issue: findings and follow-up
	// lenses under the canonical owning key succeed, and reading the lens itself names the result.
	_, resultID, _ := decodeNodeAddress(result.on)
	added := dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+result.owner+nodePath(resultLens.Address, "findings"),
		map[string]any{"text": "The check passed on the expected commit."}, "alice")
	if added.Code != http.StatusCreated {
		t.Fatalf("add a finding to the lens on a result: status=%d body=%s", added.Code, added.Body.String())
	}
	onResultLens := rig.lenses(resultLens.Address, "alice")
	if onResultLens.Lens == nil || onResultLens.Lens.On == nil || *onResultLens.Lens.On != result.on {
		t.Fatalf("reading the lens on a result directly answered on=%v, want %s", onResultLens.Lens, result.on)
	}

	// Default graph reads without refs.WithResultNodes omit result nodes so deployed strict readers
	// never receive an unexpected kind "result".
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, found, err := refs.Node(ctx, rig.database.Pool, alice, refs.ResultNodeKind, resultID, true); err != nil || found {
		t.Fatalf("default refs.Node without WithResultNodes returned found=%t err=%v, want false", found, err)
	}
	if node, found, err := refs.Node(refs.WithResultNodes(ctx), rig.database.Pool, alice, refs.ResultNodeKind, resultID, true); err != nil || !found || node.Ref != result.on {
		t.Fatalf("refs.Node with WithResultNodes returned %+v found=%t err=%v, want %s", node, found, err, result.on)
	}
	defaultRefs := referencesAt(t, rig.handler, "from", resultLens.Address, "alice")
	if defaultRefs.Code != http.StatusOK {
		t.Fatalf("default ?from= of lens on result: status=%d body=%s", defaultRefs.Code, defaultRefs.Body.String())
	}
	for _, edge := range decodeBody[model.GraphReferences](t, defaultRefs).Edges {
		if edge.Node.Kind == refs.ResultNodeKind {
			t.Errorf("default GET /api/v1/references?from=%s exposed kind %q to an unopted reader: %+v", resultLens.Address, edge.Node.Kind, edge)
		}
	}

	// Non-admitted kind keeps its refusal.
	requireRefusedNaming(t, "a lens on alice's person node", rig.post("/lenses", map[string]any{"on": "person/alice", "kind": "botec"}, "alice"),
		http.StatusNotFound, "NOT_FOUND", "person/alice")

	// Direct result state and settle writes are refused, each naming the node's kind, its state
	// and the value asked for, and leave the recorded result immutable, with no graph_nodes row
	// created for the result.
	beforeResult := resultRead(t, readResults(t, rig.handler, result.owner), "k1", resultID)
	for _, state := range []string{graphstore.StateGone, graphstore.StateOvertaken, graphstore.StateProposed} {
		moved := dispatchRequest(t, rig.handler, http.MethodPost,
			"/api/v1/issues/"+result.owner+nodePath(result.on, "state"), map[string]any{"state": state}, "alice")
		requireRefusedNaming(t, "a move of the result to "+state, moved, http.StatusConflict, "NODE_STATE_NOT_WRITABLE",
			refs.ResultNodeKind, result.on, graphstore.StateLive, state)
	}
	settled := dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+result.owner+nodePath(result.on, "settle"), map[string]any{}, "alice")
	requireRefusedNaming(t, "settling a result", settled, http.StatusConflict, "NODE_STATE_NOT_WRITABLE",
		refs.ResultNodeKind, result.on, graphstore.StateLive, graphstore.StateSettled)

	afterResult := resultRead(t, readResults(t, rig.handler, result.owner), "k1", resultID)
	if !reflect.DeepEqual(afterResult, beforeResult) {
		t.Fatalf("recorded result changed after refused state writes:\n got %+v\nwant %+v", afterResult, beforeResult)
	}
	var resultNodes int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = $1 and id = $2`, refs.ResultNodeKind, resultID).Scan(&resultNodes); err != nil {
		t.Fatalf("count graph_nodes for result %s: %v", resultID, err)
	}
	if resultNodes != 0 {
		t.Fatalf("graph_nodes holds %d row(s) for result %s, want 0 (no second result store)", resultNodes, resultID)
	}
	if read := rig.lenses(result.on, "alice"); len(read.Lenses) != 1 || read.Lenses[0].Address != resultLens.Address {
		t.Fatalf("lens read of result after refused state writes answered %+v, want %s", read.Lenses, resultLens.Address)
	}
}

// TestEachV2LensRouteAnswersAsItsV1RouteForEveryAdmittedKind holds the v2 lens routes to their v1
// rows: for every kind a lens stands on, POST /api/v2/issues/{key}/lenses and GET
// /api/v2/lenses?on= answer the same records as their /api/v1 counterparts, refused kinds answer
// the same 404 NOT_FOUND, and v1 answers link their /api/v2 successor.
func TestEachV2LensRouteAnswersAsItsV1RouteForEveryAdmittedKind(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	for _, row := range lensAdmissionRows(t, rig) {
		t.Run(row.name, func(t *testing.T) {
			body := map[string]any{"on": row.on, "kind": "trade-off", "verdict": "v1 verdict", "findings": []string{"v1 finding"}}

			v1Write := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+row.owner+"/lenses", body, "alice")
			if v1Write.Code != http.StatusCreated {
				t.Fatalf("v1 POST on %s: status=%d body=%s", row.on, v1Write.Code, v1Write.Body.String())
			}
			if got, want := v1Write.Header().Get("Link"), successorLinkOf("/api/v2/issues/"+row.owner+"/lenses"); got != want {
				t.Errorf("v1 POST Link = %q, want %q", got, want)
			}
			v2Write := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+row.owner+"/lenses", body, "alice")
			if v2Write.Code != http.StatusCreated {
				t.Fatalf("v2 POST on %s: status=%d body=%s", row.on, v2Write.Code, v2Write.Body.String())
			}
			a, b := decodeBody[lensInvoked](t, v1Write), decodeBody[lensInvoked](t, v2Write)
			if a.Kind != b.Kind || a.On != b.On || a.State != b.State || a.Visibility != b.Visibility ||
				!reflect.DeepEqual(a.Verdict, b.Verdict) || !reflect.DeepEqual(a.Author, b.Author) ||
				len(a.Findings) != len(b.Findings) || a.Findings[0].Text != b.Findings[0].Text {
				t.Errorf("v2 POST record differs from v1:\n  v1: %+v\n  v2: %+v", a, b)
			}

			v1Read := rig.lensesResponse(row.on, "alice")
			v2Read := rig.lensesV2Response(url.Values{"on": {row.on}}, "alice")
			if v1Read.Code != http.StatusOK || v2Read.Code != http.StatusOK {
				t.Fatalf("GET lenses on %s: v1=%d %s; v2=%d %s", row.on, v1Read.Code, v1Read.Body.String(), v2Read.Code, v2Read.Body.String())
			}
			if got, want := v1Read.Header().Get("Link"), successorLinkOf("/api/v2/lenses"); got != want {
				t.Errorf("v1 GET Link = %q, want %q", got, want)
			}
			if !jsonEqual(t, v2Read.Body.Bytes(), v1Read.Body.String()) {
				t.Errorf("GET /api/v2/lenses?on=%s differs from v1:\n  v1: %s\n  v2: %s", row.on, v1Read.Body.String(), v2Read.Body.String())
			}
		})
	}

	// Refused kind answers identical 404 NOT_FOUND on both versions.
	v1Refused := rig.lensesResponse("person/alice", "alice")
	v2Refused := rig.lensesV2Response(url.Values{"on": {"person/alice"}}, "alice")
	if v1Refused.Code != http.StatusNotFound || v2Refused.Code != http.StatusNotFound ||
		!jsonEqual(t, v2Refused.Body.Bytes(), v1Refused.Body.String()) {
		t.Fatalf("refused kind mismatch: v1=%d %s; v2=%d %s", v1Refused.Code, v1Refused.Body.String(), v2Refused.Code, v2Refused.Body.String())
	}

	// v2 refuses an unknown query key with 400 QUERY_KEY_UNKNOWN and names /api/v2/lens-kinds on unknown kind.
	unknownKey := rig.lensesV2Response(url.Values{"on": {rig.spec}, "extra": {"1"}}, "alice")
	requireRefusedNaming(t, "v2 lenses unknown query key", unknownKey, http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "extra")
	badKind := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/lenses",
		map[string]any{"on": rig.spec, "kind": "no-such-kind"}, "alice")
	requireRefusedNaming(t, "v2 unknown kind names v2 kinds read", badKind, http.StatusBadRequest, "INVALID_POINTER", "/api/v2/lens-kinds")
}

// TestAV2LensWriteAppendsNoEvent holds that invoking a lens through POST
// /api/v2/issues/{key}/lenses appends no event on the issue or in the global event log.
func TestAV2LensWriteAppendsNoEvent(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	ctx := context.Background()
	recorded := recordResult(t, rig.handler, rig.issue, resultBody(rig.check, "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := decodeBody[recordedResult](t, recorded).Result

	countEvents := func() (issueEvents, totalEvents int) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(ctx, `
			select (select count(*) from events where issue_key = $1), (select count(*) from events)
		`, rig.issue).Scan(&issueEvents, &totalEvents); err != nil {
			t.Fatalf("count events: %v", err)
		}
		return issueEvents, totalEvents
	}

	issueBefore, totalBefore := countEvents()
	for _, on := range []string{rig.spec, rig.paragraph, refs.StoreRef(refs.ResultNodeKind, result.ID)} {
		written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/lenses",
			map[string]any{"on": on, "kind": "botec", "findings": []string{"No event is written."}}, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("v2 lens on %s: status=%d body=%s", on, written.Code, written.Body.String())
		}
	}
	issueAfter, totalAfter := countEvents()
	if issueAfter != issueBefore || totalAfter != totalBefore {
		t.Fatalf("v2 lens writes appended events: issue %d->%d, total %d->%d", issueBefore, issueAfter, totalBefore, totalAfter)
	}
}

// lensReadQueryer wraps a store.Queryer and records every statement a lens read sends, with the
// length of each list of ids a statement binds past lensReadBatch.
type lensReadQueryer struct {
	inner      store.Queryer
	statements []string
	overBound  []int
}

func (q *lensReadQueryer) record(sql string, args []any) {
	q.statements = append(q.statements, sql)
	for _, arg := range args {
		if ids, ok := arg.([]string); ok && len(ids) > lensReadBatch {
			q.overBound = append(q.overBound, len(ids))
		}
	}
}

// sent is how many of the statements the read sent are sql.
func (q *lensReadQueryer) sent(sql string) int {
	count := 0
	for _, statement := range q.statements {
		if statement == sql {
			count++
		}
	}
	return count
}

func (q *lensReadQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.record(sql, args)
	return q.inner.Query(ctx, sql, args...)
}

func (q *lensReadQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.record(sql, args)
	return q.inner.QueryRow(ctx, sql, args...)
}

// TestTheV2ChainReadAnswersAWholeChainOfSixtyInOneRequest holds that GET
// /api/v2/lenses?chain=<lens> returns all 60 lenses of a 60-lens chain in invocation order with
// trigger links kept and stopped_at null, with every statement's batch bounded to lensReadBatch,
// while GET /api/v2/lenses?on= and GET /api/v1/lenses?on= keep the 50-lens cut and stopped_at.
func TestTheV2ChainReadAnswersAWholeChainOfSixtyInOneRequest(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)

	for _, shape := range []struct {
		name, on string
		stacked  bool
	}{
		{"stacked", rig.requirement, true},
		{"flat", rig.paragraph, false},
	} {
		t.Run(shape.name, func(t *testing.T) {
			chain := rig.invokeChain(shape.on, 60, shape.stacked)
			want := invokedAddresses(chain)

			// Reading from first, middle or last lens returns the same whole 60-lens chain.
			for _, pick := range []int{0, 29, 59} {
				read := rig.lensesV2(url.Values{"chain": {chain[pick].Address}}, "alice")
				if read.Lens == nil || read.Lens.Address != chain[pick].Address {
					t.Fatalf("pick %d: lens = %+v, want %s", pick, read.Lens, chain[pick].Address)
				}
				if len(read.Lenses) != 0 {
					t.Errorf("pick %d: chain read returned %d node lenses, want 0", pick, len(read.Lenses))
				}
				if len(read.Chains) != 1 {
					t.Fatalf("pick %d: got %d chains, want 1", pick, len(read.Chains))
				}
				got := read.Chains[0]
				if got.StoppedAt != nil {
					t.Errorf("pick %d: stopped_at = %v, want nil", pick, *got.StoppedAt)
				}
				if addresses := readAddresses(got.Lenses); !slices.Equal(addresses, want) {
					t.Fatalf("pick %d: got %d lenses, want all 60 in invocation order", pick, len(addresses))
				}
				for index, lens := range got.Lenses {
					if index > 0 && !slices.Equal(lens.TriggeredBy, []string{want[index-1]}) {
						t.Errorf("lens %d triggered_by = %v, want [%s]", index+1, lens.TriggeredBy, want[index-1])
					}
					if index < len(want)-1 && !slices.Equal(lens.Triggered, []string{want[index+1]}) {
						t.Errorf("lens %d triggered = %v, want [%s]", index+1, lens.Triggered, want[index+1])
					}
				}
				requireEveryLensOn(t, shape.name+" whole chain", read)
			}

			// Every SQL batch stays within lensReadBatch.
			spy := &lensReadQueryer{inner: rig.database.Pool}
			whole, err := readLenses(context.Background(), spy, model.Actor{Kind: "user", ID: "alice"}, chain[0].Address, true)
			if err != nil {
				t.Fatalf("readLenses whole chain: %v", err)
			}
			if len(whole.Chains) != 1 || len(whole.Chains[0].Lenses) != 60 || whole.Chains[0].StoppedAt != nil {
				t.Fatalf("spy read answered %d chains (%d lenses, stopped_at=%v)", len(whole.Chains), len(whole.Chains[0].Lenses), whole.Chains[0].StoppedAt)
			}
			if len(spy.overBound) > 0 {
				t.Errorf("whole-chain read sent batches over %d: %v", lensReadBatch, spy.overBound)
			}

			// Without chain, both v2 and v1 keep the 50-lens cut and stopped_at.
			for version, read := range map[string]nodeLenses{
				"v1": rig.lenses(shape.on, "alice"),
				"v2": rig.lensesV2(url.Values{"on": {shape.on}}, "alice"),
			} {
				if len(read.Chains) != 1 || len(read.Chains[0].Lenses) != lensChainDepth ||
					read.Chains[0].StoppedAt == nil || *read.Chains[0].StoppedAt != want[lensChainDepth] {
					t.Errorf("%s read without chain answered %d chains (%d lenses, stopped_at=%v), want 50 stopped at %s",
						version, len(read.Chains), len(read.Chains[0].Lenses), read.Chains[0].StoppedAt, want[lensChainDepth])
				}
			}
		})
	}

	// Refusal cases: standalone lens (in no chain), non-lens address, missing selector, both selectors.
	standalone := rig.invoke(rig.spec, "botec", "alice", nil)
	requireRefusedNaming(t, "standalone lens chain", rig.lensesV2Response(url.Values{"chain": {standalone.Address}}, "alice"),
		http.StatusNotFound, "NOT_FOUND", standalone.Address)
	requireRefusedNaming(t, "non-lens chain", rig.lensesV2Response(url.Values{"chain": {rig.spec}}, "alice"),
		http.StatusNotFound, "NOT_FOUND", rig.spec)
	requireRefusedNaming(t, "both on and chain", rig.lensesV2Response(url.Values{"on": {rig.spec}, "chain": {standalone.Address}}, "alice"),
		http.StatusBadRequest, "INVALID_QUERY", "on", "chain")
	requireRefusedNaming(t, "neither on nor chain", rig.lensesV2Response(url.Values{}, "alice"),
		http.StatusBadRequest, "INVALID_QUERY", "on", "chain")
}

// TestTheWholeChainReadSendsAFixedNumberOfStatements holds the whole-chain read of a straight
// chain of 60 lenses to a fixed count of statements, whatever the chain's depth: one recursive
// read of the chain's ids (lensChainQuery), and for each batch of lensReadBatch lenses one read of
// their rows, one of their findings and one of their risks, two of each for 60. Beside those it
// sends only the named lens's own read with its parent's, and for each batch the registry read of
// the lenses' places with their parents': at most 3 + 5 a batch, 13 for 60 lenses. The control
// walks the same chain one depth at a time, as a walk that loads each lens when it reaches it
// does: it sends a read of the lens rows for each of the 60 depths, and finds the same chain in
// the same order.
func TestTheWholeChainReadSendsAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	chain := rig.invokeChain(rig.paragraph, 60, false)
	want := invokedAddresses(chain)
	alice := model.Actor{Kind: "user", ID: "alice"}
	batches := (len(chain) + lensReadBatch - 1) / lensReadBatch

	spy := &lensReadQueryer{inner: rig.database.Pool}
	whole, err := readLenses(context.Background(), spy, alice, chain[0].Address, true)
	if err != nil {
		t.Fatalf("read the whole chain: %v", err)
	}
	if len(whole.Chains) != 1 || whole.Chains[0].StoppedAt != nil || !slices.Equal(readAddresses(whole.Chains[0].Lenses), want) {
		t.Fatalf("the whole-chain read answered %d chains, want one of all 60 lenses in invocation order with stopped_at null", len(whole.Chains))
	}
	for _, family := range []struct {
		name, sql string
		want      int
	}{
		{"recursive reads of the chain's ids", lensChainQuery, 1},
		{"reads of the lens rows", lensesByIDQuery, batches},
		{"reads of the findings", lensFindingsQuery, batches},
		{"reads of the risks", lensRisksQuery, batches},
	} {
		if got := spy.sent(family.sql); got != family.want {
			t.Errorf("the whole-chain read of %d lenses sent %d %s, want %d", len(chain), got, family.name, family.want)
		}
	}
	if bound := 3 + 5*batches; len(spy.statements) > bound {
		t.Errorf("the whole-chain read of %d lenses sent %d statements, want at most %d:\n%s",
			len(chain), len(spy.statements), bound, strings.Join(spy.statements, "\n----\n"))
	}
	if len(spy.overBound) > 0 {
		t.Errorf("the whole-chain read bound lists of %v ids, past %d", spy.overBound, lensReadBatch)
	}

	// The control: the same chain walked from the same lens one depth at a time, each lens loaded
	// when the walk reaches it.
	control := &lensReadQueryer{inner: rig.database.Pool}
	walk := lensWalk{ctx: context.Background(), q: control, viewer: refs.VisibilityArg(alice), rows: map[string]*lensRow{}, wholeChain: true}
	if err := walk.load([]string{chain[0].ID}); err != nil {
		t.Fatalf("load the named lens: %v", err)
	}
	walked, err := walk.chains([]string{chain[0].ID})
	if err != nil {
		t.Fatalf("walk the chain one depth at a time: %v", err)
	}
	if got := control.sent(lensesByIDQuery); got != len(chain) {
		t.Errorf("the depth-by-depth walk of %d lenses sent %d reads of the lens rows, want %d, one for each depth", len(chain), got, len(chain))
	}
	if len(walked) != 1 || !slices.Equal(lensAddresses(walked[0].ids), want) {
		t.Errorf("the depth-by-depth walk found %d chains, want the one chain the recursive read answered", len(walked))
	}
}

// TestAReferenceToARecordedResultResolvesItLive reads a recorded result by its own address through
// the two reads where a caller names it itself: GET /api/v1/reference-targets answers it with kind
// result and not gone, and GET /api/v1/references?to= answers 200 with the result as its live node.
// A result address nobody recorded is the control: gone on the first, 404 NOT_FOUND on the second.
func TestAReferenceToARecordedResultResolvesItLive(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	recorded := recordResult(t, rig.handler, rig.issue, resultBody(rig.check, "pass", headCommit, nil))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	result := refs.StoreRef(refs.ResultNodeKind, decodeBody[recordedResult](t, recorded).Result.ID)
	nobodysID := uuid.NewString()
	nobodys := refs.StoreRef(refs.ResultNodeKind, nobodysID)

	resolved := dispatchRequest(t, rig.handler, http.MethodGet,
		"/api/v1/reference-targets?"+url.Values{"ref": {result, nobodys}}.Encode(), nil, "alice")
	if resolved.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/reference-targets of %s and %s: status=%d body=%s", result, nobodys, resolved.Code, resolved.Body.String())
	}
	targets := decodeBody[displaymodel.ReferenceTargets](t, resolved).Targets
	if len(targets) != 2 {
		t.Fatalf("GET /api/v1/reference-targets answered %d members for 2 references: %+v", len(targets), targets)
	}
	if got := targets[0]; got.Ref != result || got.Kind != refs.ResultNodeKind || got.Gone {
		t.Errorf("GET /api/v1/reference-targets answered the recorded result %s as %+v, want kind %s and not gone", result, got, refs.ResultNodeKind)
	}
	if got := targets[1]; got.Ref != nobodys || !got.Gone {
		t.Errorf("GET /api/v1/reference-targets answered a result nobody recorded, %s, as %+v, want it gone", nobodys, got)
	}

	read := referencesAt(t, rig.handler, "to", result, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?to=%s: status=%d body=%s", result, read.Code, read.Body.String())
	}
	if node := decodeBody[model.GraphReferences](t, read).Node; node.Kind != refs.ResultNodeKind || node.Ref != result || node.State != graphstore.StateLive {
		t.Errorf("GET /api/v1/references?to=%s answered the node %+v, want the live result", result, node)
	}
	requireRefusedNaming(t, "references to a result nobody recorded", referencesAt(t, rig.handler, "to", nobodys, "alice"),
		http.StatusNotFound, "NOT_FOUND", nobodysID)
}

// TestTheV2ChainReadKeepsTheReadersVisibility proves that GET /api/v2/lenses?chain= omits every
// lens the reader may not see, never walks through a hidden lens, and answers a hidden lens byte
// for byte as a lens nobody wrote.
func TestTheV2ChainReadKeepsTheReadersVisibility(t *testing.T) {
	t.Parallel()
	rig := newReasoningRig(t)
	a := rig.invoke(rig.spec, "trade-off", "alice", nil)
	h := rig.invoke(rig.spec, "inversion", "alice", map[string]any{"triggered_by": a.Address, "visibility": graphstore.VisibilityAuthor})
	c := rig.invoke(rig.spec, "botec", "alice", map[string]any{"triggered_by": h.Address})
	d := rig.invoke(rig.requirement, "botec", "alice", map[string]any{"triggered_by": h.Address})
	e := rig.invoke(rig.spec, "reversibility", "alice", map[string]any{"triggered_by": c.Address})

	// Alice sees the whole 5-lens chain.
	alices := rig.lensesV2(url.Values{"chain": {a.Address}}, "alice")
	if len(alices.Chains) != 1 || alices.Chains[0].StoppedAt != nil ||
		!slices.Equal(readAddresses(alices.Chains[0].Lenses), invokedAddresses([]lensInvoked{a, h, c, d, e})) {
		t.Fatalf("alice's whole chain = %+v, want [A H C D E] with stopped_at nil", alices.Chains)
	}

	// Bob cannot see H (same 404 as a lens nobody wrote).
	nobodysID := uuid.NewString()
	nobodys := "dispatch://lens/" + nobodysID
	requireNobodysAnswer(t, "bob's chain read on hidden lens H",
		rig.lensesV2Response(url.Values{"chain": {h.Address}}, "bob"),
		rig.lensesV2Response(url.Values{"chain": {nobodys}}, "bob"),
		h.ID, nobodysID)

	// For Bob, A has no visible trigger links, so chain=A answers 404 NOT_FOUND.
	requireRefusedNaming(t, "bob's chain read on A isolated by hidden H",
		rig.lensesV2Response(url.Values{"chain": {a.Address}}, "bob"),
		http.StatusNotFound, "NOT_FOUND", a.Address)

	// For Bob, chain=C returns only [C, E] with C.TriggeredBy empty and no H, A or D.
	bobs := rig.lensesV2(url.Values{"chain": {c.Address}}, "bob")
	if len(bobs.Chains) != 1 || bobs.Chains[0].StoppedAt != nil ||
		!slices.Equal(readAddresses(bobs.Chains[0].Lenses), []string{c.Address, e.Address}) {
		t.Fatalf("bob's chain from C = %+v, want [C E] with stopped_at nil", bobs.Chains)
	}
	if len(bobs.Chains[0].Lenses[0].TriggeredBy) != 0 {
		t.Errorf("bob sees C.triggered_by = %v, want empty (H is hidden)", bobs.Chains[0].Lenses[0].TriggeredBy)
	}
}

// TestTheV2LensKindsReadAnswersTheCatalogueAsTheV1SchemaDoes holds that GET /api/v2/lens-kinds
// answers the same lens kinds, addresses, words and sources as GET /api/v1/schema/blocks'
// lens_kinds (with and without Dispatch-Trees: 1), picks up a kind added after start on the next
// request without moving the block schema version, and leaves the v1 schema answer unchanged.
func TestTheV2LensKindsReadAnswersTheCatalogueAsTheV1SchemaDoes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()

	readV1 := func(trees bool) blockSchemaRead {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/schema/blocks", nil)
		if trees {
			request.Header.Set("Dispatch-Trees", "1")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/schema/blocks: status=%d body=%s", response.Code, response.Body.String())
		}
		return decodeBody[blockSchemaRead](t, response)
	}
	readV2 := func(query string, trees bool) lensKindsRead {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/v2/lens-kinds"+query, nil)
		if trees {
			request.Header.Set("Dispatch-Trees", "1")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/lens-kinds%s: status=%d body=%s", query, response.Code, response.Body.String())
		}
		return decodeBody[lensKindsRead](t, response)
	}

	v1 := readV1(false)
	v2 := readV2("", false)
	if len(v2.Items) == 0 || v2.Total != len(v1.LensKinds) || v2.Limit != v2.Total || v2.Offset != 0 {
		t.Fatalf("v2 catalogue envelope = total:%d limit:%d offset:%d items:%d; v1 has %d",
			v2.Total, v2.Limit, v2.Offset, len(v2.Items), len(v1.LensKinds))
	}
	if !reflect.DeepEqual(v2.Items, v1.LensKinds) {
		t.Fatalf("v2 lens-kinds items differ from v1 schema lens_kinds:\n  v2: %+v\n  v1: %+v", v2.Items, v1.LensKinds)
	}

	// With Dispatch-Trees: 1 both carry identical display trees.
	v1Trees, v2Trees := readV1(true), readV2("", true)
	if !reflect.DeepEqual(v2Trees.Items, v1Trees.LensKinds) {
		t.Fatalf("v2 lens-kinds with Dispatch-Trees: 1 differs from v1")
	}

	// Paging works on the whole catalogue.
	paged := readV2("?limit=3&offset=2", false)
	if paged.Total != v2.Total || paged.Limit != 3 || paged.Offset != 2 || !reflect.DeepEqual(paged.Items, v2.Items[2:5]) {
		t.Fatalf("paged lens-kinds = %+v, want slice [2:5]", paged)
	}
	empty := readV2("?limit=3&offset=1000", true)
	if empty.Total != v2.Total || empty.Limit != 3 || empty.Offset != 1000 || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("empty lens-kinds page = %+v, want the same total and a non-nil empty items slice", empty)
	}

	// A kind written after start appears on the next request without moving the v1 schema version.
	added := graphstore.LensKind{
		ID: "v2-kinds-test", Words: "a lens kind written after start",
		Source: "A source after start", Reference: "Section 1",
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin add lens kind: %v", err)
	}
	sourceID, err := graphstore.AddLensKind(ctx, tx, added, time.Now().UTC())
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("add lens kind: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit add lens kind: %v", err)
	}

	v1After := readV1(false)
	v2After := readV2("", false)
	if v1After.Version != v1.Version {
		t.Errorf("v1 block schema version moved %d -> %d", v1.Version, v1After.Version)
	}
	if !reflect.DeepEqual(v2After.Items, v1After.LensKinds) {
		t.Fatalf("after add, v2 lens-kinds differs from v1 schema lens_kinds")
	}
	found := false
	for _, kind := range v2After.Items {
		if kind.ID == added.ID {
			found = true
			if kind.Ref != "dispatch://lens_kind/"+added.ID || kind.Words != added.Words ||
				len(kind.Sources) != 1 || kind.Sources[0].ID != sourceID ||
				kind.Sources[0].Standard != added.Source || kind.Sources[0].Reference != added.Reference {
				t.Errorf("added kind read back as %+v", kind)
			}
		}
	}
	if !found {
		t.Fatalf("added lens kind %q missing from next GET /api/v2/lens-kinds", added.ID)
	}
}

// Results have no graph_nodes row. A lens's part_of tuple and a reference to the result must
// therefore use its recorded issue and check issue, not the absence of a graph node or the
// all-public fast path. Exercise both versions' writes and the v2 node and whole-chain reads
// while a private project makes the request role apply those rules.
func TestResultLensRoutesKeepProjectVisibilityUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	world := newActorSightWorld(t)
	hiddenIssue := createdIssue(t, "file the private check's issue", world.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsHush, "title": "A check of the hidden project", "force": true,
	})).Key
	type resultLens struct{ issue, result, lens string }
	seed := func(issue string) resultLens {
		t.Helper()
		uploadDocument(t, world.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
		recorded := recordResult(t, world.handler, issue, resultBody("k1", "pass", headCommit, nil))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record %s's result: %d %s", issue, recorded.Code, recorded.Body.String())
		}
		result := refs.StoreRef(refs.ResultNodeKind, decodeBody[recordedResult](t, recorded).Result.ID)
		written := world.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+issue+"/lenses",
			map[string]any{"on": result, "kind": "botec"}, http.StatusCreated)
		return resultLens{issue: issue, result: result, lens: decodeBody[lensInvoked](t, written).Address}
	}
	open, hidden := seed(world.issue), seed(hiddenIssue)
	world.hush(t)
	for _, row := range []struct {
		resultLens
		login string
	}{{open, rlsMember}, {hidden, rlsOwner}} {
		written := world.asOK(t, row.login, http.MethodPost, "/api/v2/issues/"+row.issue+"/lenses",
			map[string]any{"on": row.result, "kind": "botec", "triggered_by": row.lens}, http.StatusCreated)
		added := decodeBody[lensInvoked](t, written)
		for _, query := range []url.Values{{"on": {row.result}}, {"chain": {row.lens}}} {
			read := world.asOK(t, row.login, http.MethodGet, "/api/v2/lenses?"+query.Encode(), nil, http.StatusOK)
			answer := decodeBody[nodeLenses](t, read)
			if len(answer.Chains) != 1 || len(answer.Chains[0].Lenses) != 2 ||
				answer.Chains[0].Lenses[1].Address != added.Address {
				t.Fatalf("%s's result lenses through %s = %+v, want both visible lenses in one chain", row.login, query.Encode(), answer)
			}
		}
	}
	missingResult := refs.StoreRef(refs.ResultNodeKind, uuid.NewString())
	missingLens := refs.StoreRef(graphstore.KindLens, uuid.NewString())
	for _, pair := range []struct{ hidden, missing string }{
		{"/api/v2/lenses?" + url.Values{"on": {hidden.result}}.Encode(), "/api/v2/lenses?" + url.Values{"on": {missingResult}}.Encode()},
		{"/api/v2/lenses?" + url.Values{"chain": {hidden.lens}}.Encode(), "/api/v2/lenses?" + url.Values{"chain": {missingLens}}.Encode()},
	} {
		secret := world.as(t, rlsMember, http.MethodGet, pair.hidden, nil)
		absent := world.as(t, rlsMember, http.MethodGet, pair.missing, nil)
		if secret.Code != http.StatusNotFound || absent.Code != secret.Code ||
			strings.ReplaceAll(strings.ReplaceAll(secret.Body.String(), hidden.result, missingResult), hidden.lens, missingLens) != absent.Body.String() {
			t.Fatalf("hidden result read %s answered %d %s, missing answered %d %s",
				pair.hidden, secret.Code, secret.Body.String(), absent.Code, absent.Body.String())
		}
	}
	// Name the visible issue in both writes so the refusal proves the target rule, not merely
	// the path's project gate.
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + open.issue + "/lenses"
		secret := world.as(t, rlsMember, http.MethodPost, path, map[string]any{"on": hidden.result, "kind": "botec"})
		absent := world.as(t, rlsMember, http.MethodPost, path, map[string]any{"on": missingResult, "kind": "botec"})
		if secret.Code != http.StatusNotFound || absent.Code != secret.Code ||
			strings.ReplaceAll(secret.Body.String(), hidden.result, missingResult) != absent.Body.String() {
			t.Fatalf("%s hidden result write answered %d %s, missing answered %d %s",
				version, secret.Code, secret.Body.String(), absent.Code, absent.Body.String())
		}
	}
}

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
)

// The issue read answers what it answered with the count's statement before this one. Over
// refstest's link seed - every arm of the count filled, the store's tuples among them, and
// sources only their author sees - the issue's whole answer under refs's statement equals its
// answer under today's (refstest.TodaysBacklinkCountSQL), byte for byte: for its author and for
// another reader, in a plain read and in a read at a past time, each with and without
// Dispatch-Trees: 1. The issue's own count and each open ask's count are the parts that differ
// where the statements count differently.
//
// The control is refs's statement with its block-tuples arm read twice, sent in place of refs's
// own while today's stays the oracle: its answer differs from today's in both live forms and
// equals it in both forms at a past time, since a read at a past time sends no count at all
// (readIssueParts and queueAskDetails leave the counts out at a cut).
func TestIssueReadAnswerUnchangedInEveryForm(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	ctx := context.Background()

	// The issues and the asks are made through the API, which writes the events a read at a past
	// time and an ask's read find them by; the links are the seed's rows. Each issue has a title
	// of its own, which the near-copy gate needs.
	createReferenceAPIProject(t, handler, "SEED")
	create := func(fields map[string]any) string {
		t.Helper()
		fields["project"] = "SEED"
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", fields, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %v: status=%d body=%s", fields["title"], response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response).Key
	}
	issue := create(map[string]any{"title": "Counted by every arm of its backlinks"})
	create(map[string]any{"title": "Child of the counted issue", "parent": issue})
	blocked := create(map[string]any{"title": "Waits on the counted issue"})
	if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocked, map[string]any{
		"blocked_by": []string{issue},
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block an issue on the counted one: status=%d body=%s", patched.Code, patched.Body.String())
	}
	issues := refstest.LinkSeedIssues{
		Project: "SEED", Issue: issue,
		Host:      create(map[string]any{"title": "Holds what cites the counted issue"}),
		CitedAsk:  createIssueAsk(t, handler, issue, "Is this ask cited?"),
		CitingAsk: createIssueAsk(t, handler, issue, "Does this ask cite the issue?"),
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	seed := refstest.WriteLinkSeed(t, tx, issues)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	cut := asof.CutAt(now)

	// Each rewrite that cannot answer fails the test and sends the statement it was given, so the
	// read still runs a statement and answers.
	today := refs.CountStatement(func(statement string, toKind string, excludeKinds []string, one bool) string {
		oracle, ok := refstest.TodaysBacklinkCountSQL(toKind, excludeKinds, one)
		if !ok {
			t.Errorf("the issue read counted %s excluding %v, a count today's statements do not hold", toKind, excludeKinds)
			return statement
		}
		return oracle
	})
	twice := refs.CountStatement(func(statement string, toKind string, _ []string, _ bool) string {
		doubled, ok := refstest.WithBlockTupleArmTwice(statement)
		if !ok {
			t.Errorf("the issue read's %s count holds no block-tuples arm to read twice", toKind)
			return statement
		}
		return doubled
	})
	// read is the issue's read in one form, as reader, with the count's statement rewritten by
	// rewrite where it is not nil.
	read := func(reader model.Actor, target string, trees bool, rewrite refs.CountStatement) string {
		t.Helper()
		request := newDispatchRequest(t, http.MethodGet, target, nil, reader.ID)
		if trees {
			request.Header.Set(displayTreesHeader, "1")
		}
		if rewrite != nil {
			request = request.WithContext(refs.WithCountStatement(request.Context(), rewrite))
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s (trees %v): status=%d body=%s", target, reader.ID, trees, response.Code, response.Body.String())
		}
		return response.Body.String()
	}

	for _, reader := range []model.Actor{seed.Author, seed.Reader} {
		for _, form := range []struct {
			name   string
			target string
			trees  bool
			live   bool
		}{
			{name: "a plain read", target: "/api/v1/issues/" + seed.Issue, live: true},
			{name: "a plain read with trees", target: "/api/v1/issues/" + seed.Issue, trees: true, live: true},
			{name: "a read at a past time", target: withAsOf(t, "/api/v1/issues/"+seed.Issue, cut)},
			{name: "a read at a past time with trees", target: withAsOf(t, "/api/v1/issues/"+seed.Issue, cut), trees: true},
		} {
			oracle := read(reader, form.target, form.trees, today)
			if got := read(reader, form.target, form.trees, nil); got != oracle {
				t.Errorf("%s as %s answered\n%s\nwhere today's statement answered\n%s", form.name, reader.ID, got, oracle)
			}
			control := read(reader, form.target, form.trees, twice)
			switch {
			case form.live && control == oracle:
				t.Errorf("%s as %s answered today's answer with the block-tuples arm read twice, so the comparison cannot tell a count that reads it once:\n%s",
					form.name, reader.ID, control)
			case !form.live && control != oracle:
				t.Errorf("%s as %s answered otherwise with the block-tuples arm read twice, though a read at a past time sends no count:\n%s\nwhere today's statement answered\n%s",
					form.name, reader.ID, control, oracle)
			}
		}
	}
}

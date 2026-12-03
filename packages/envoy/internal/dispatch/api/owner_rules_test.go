package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ownerRulesProbe is the text every statement of TestAnOwnerOperationTheRouteDoesNotNameFails's
// operations holds, which its tracer counts (ownerRulesTracer).
const ownerRulesProbe = "owner-rules-probe"

// ownerRulesProbeSQL is the statement each owner operation of the test sends as the owner.
const ownerRulesProbeSQL = `select '` + ownerRulesProbe + `'::text`

// ownerRulesLookupSQL is the statement of the test that calls an owner lookup in its own text,
// dispatch_issue_backlog_move, and reads issues, so that asof.Bind puts the issues shadow in front
// of it under a cut, which calls dispatch_issue_state_at, one of the as-of shadows' lookups.
const ownerRulesLookupSQL = `select '` + ownerRulesProbe + `'::text, count(*) from issues i
	cross join lateral public.dispatch_issue_backlog_move(i.key) moved`

// ownerRulesTracer counts the statements the server sends, alone or in a batch, whose text holds
// ownerRulesProbe.
type ownerRulesTracer struct{ sent atomic.Int64 }

func (r *ownerRulesTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, ownerRulesProbe) {
		r.sent.Add(1)
	}
	return ctx
}

func (r *ownerRulesTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *ownerRulesTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		if strings.Contains(queued.SQL, ownerRulesProbe) {
			r.sent.Add(1)
		}
	}
	return ctx
}

func (r *ownerRulesTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *ownerRulesTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// ownerRulesBeginner is the request pool as a value that opens a transaction and is neither a
// transaction nor a *store.Pool: the third arm of store.AsOwnerIn.
type ownerRulesBeginner struct{ *store.Pool }

// ownerRulesOperation is one owner operation the test makes through the request store: name says
// which, and run makes it on request, under the rule its helper's call names; the statement the
// lookups' operation sends names its own.
type ownerRulesOperation struct {
	name string
	run  func(ctx context.Context, request *store.Store) error
}

// ownerRulesOperations are the operations of the test: store.AsOwner, each arm of store.AsOwnerIn
// and a store.QueueAsOwner nested in another, each under store.OwnerProjectOf (the nested one's
// outer section under store.OwnerSessionTie), and a statement of the request pool under a cut that
// calls dispatch_issue_backlog_move and, through the shadow asof.Bind puts in front of it,
// dispatch_issue_state_at.
var ownerRulesOperations = []ownerRulesOperation{
	{"store.AsOwner", func(ctx context.Context, request *store.Store) error {
		return ownerRulesInTransaction(ctx, request, func(tx pgx.Tx) error {
			return store.AsOwner(ctx, tx, store.OwnerProjectOf, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, ownerRulesProbeSQL)
				return err
			})
		})
	}},
	{"store.AsOwnerIn on a transaction", func(ctx context.Context, request *store.Store) error {
		return ownerRulesInTransaction(ctx, request, func(tx pgx.Tx) error {
			return store.AsOwnerIn(ctx, tx, store.OwnerProjectOf, ownerRulesProbeRead(ctx))
		})
	}},
	{"store.AsOwnerIn on the request pool", func(ctx context.Context, request *store.Store) error {
		return store.AsOwnerIn(ctx, request.Pool, store.OwnerProjectOf, ownerRulesProbeRead(ctx))
	}},
	{"store.AsOwnerIn on what opens a transaction", func(ctx context.Context, request *store.Store) error {
		return store.AsOwnerIn(ctx, ownerRulesBeginner{request.Pool}, store.OwnerProjectOf, ownerRulesProbeRead(ctx))
	}},
	{"a store.QueueAsOwner nested in another", func(ctx context.Context, request *store.Store) error {
		return ownerRulesInTransaction(ctx, request, func(tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				store.QueueAsOwner(b, store.OwnerSessionTie, func(b *store.WriteBatch) {
					store.QueueAsOwner(b, store.OwnerProjectOf, func(b *store.WriteBatch) {
						b.Queue("the owner rules probe", ownerRulesProbeSQL)
					})
				})
				return nil
			})
		})
	}},
	{"a statement asof.Bind binds under a cut", func(ctx context.Context, request *store.Store) error {
		rows, err := request.Pool.Query(asof.WithCut(ctx, asof.CutAt(time.Now())), ownerRulesLookupSQL)
		if err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	}},
}

// ownerRulesInTransaction runs write in a transaction of the request store, and rolls it back.
func ownerRulesInTransaction(ctx context.Context, request *store.Store, write func(tx pgx.Tx) error) error {
	tx, err := request.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	return write(tx)
}

// ownerRulesProbeRead is a rule store.AsOwnerIn runs: the probe statement, read.
func ownerRulesProbeRead(ctx context.Context) func(q store.Queryer) error {
	return func(q store.Queryer) error {
		var probe string
		return q.QueryRow(ctx, ownerRulesProbeSQL).Scan(&probe)
	}
}

// TestAnOwnerOperationTheRouteDoesNotNameFails (R1 of dispatch://INFRA-7328/spec): an owner
// operation that the mounted route's declaration does not name fails when it runs, before any
// statement of it is sent, and one it names runs. Each operation of ownerRulesOperations runs inside
// the handler of a route mounted as register mounts one (routeHandler), and once with no owner
// rules on its context, as the server's own work:
//
//   - on a route that names each of its rules (store.OwnerProjectOf, store.OwnerSessionTie,
//     dispatch_issue_backlog_move's and store.OwnerAsOfShadows), it runs and sends its statement;
//   - on a second route that names them all too, it runs: the rules are each route's own;
//   - on a route that names store.OwnerSessionTie alone, it fails with store.ErrOwnerRuleNotNamed
//     naming the route and the rule it lacks, the nested section's included, and the tracer counts
//     no statement of it sent;
//   - on routes that name the lookup's rule but not the shadows', and the shadows' but not the
//     lookup's, the statement under a cut fails naming the one it lacks (a lookup of the as-of
//     shadows, which come first in the bound text, or dispatch_issue_backlog_move), and sends
//     nothing;
//   - with no owner rules on the context, it runs, checking nothing.
//
// Each holds both in a deployment whose every project is public, where store.AsOwner switches
// nothing (model.Viewer.ReadsEveryRow), and in one that holds a private project, where it switches.
func TestAnOwnerOperationTheRouteDoesNotNameFails(t *testing.T) {
	t.Parallel()
	tracer := &ownerRulesTracer{}
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: tracer})
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('OWNR', 'Owner rules', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	request := served.deps.Store
	bound, err := asof.Bind(ownerRulesLookupSQL, asof.CutAt(time.Now()))
	if err != nil {
		t.Fatalf("bind the lookups' statement under a cut: %v", err)
	}
	if !strings.Contains(bound, "dispatch_issue_backlog_move(") || !strings.Contains(bound, "dispatch_issue_state_at(") {
		t.Fatalf("the lookups' statement under a cut calls dispatch_issue_backlog_move and dispatch_issue_state_at, and asof.Bind bound it as:\n%s", bound)
	}
	// shadowLookups is the rules of the as-of shadows' lookups: the refusal of a statement whose
	// route lacks store.OwnerAsOfShadows names the first of them its bound text calls.
	shadowLookups := map[store.OwnerRule]bool{}
	for _, lookup := range store.OwnerLookups {
		if lookup.Shadow {
			shadowLookups[lookup.Rule] = true
		}
	}
	every := []store.OwnerRule{store.OwnerProjectOf, store.OwnerSessionTie, store.OwnerLookupIssueBacklogMove, store.OwnerAsOfShadows}
	type mountedRoute struct {
		pattern string
		rules   []store.OwnerRule
		// lacks is the rule an operation of the route fails on, by operation, "" where it runs;
		// store.OwnerAsOfShadows stands for a lookup of the as-of shadows.
		lacks func(operation string) store.OwnerRule
	}
	runs := func(string) store.OwnerRule { return "" }
	statementOnly := func(rule store.OwnerRule) func(string) store.OwnerRule {
		return func(operation string) store.OwnerRule {
			if operation == ownerRulesOperations[len(ownerRulesOperations)-1].name {
				return rule
			}
			return ""
		}
	}
	routes := []mountedRoute{
		{"/api/v2/_test/owner-rules/named", every, runs},
		{"/api/v2/_test/owner-rules/second", every, runs},
		{"/api/v2/_test/owner-rules/unnamed", []store.OwnerRule{store.OwnerSessionTie}, func(operation string) store.OwnerRule {
			if operation == ownerRulesOperations[len(ownerRulesOperations)-1].name {
				return store.OwnerAsOfShadows
			}
			return store.OwnerProjectOf
		}},
		{"/api/v2/_test/owner-rules/lookup-alone", []store.OwnerRule{store.OwnerProjectOf, store.OwnerSessionTie, store.OwnerLookupIssueBacklogMove},
			statementOnly(store.OwnerAsOfShadows)},
		{"/api/v2/_test/owner-rules/shadows-alone", []store.OwnerRule{store.OwnerProjectOf, store.OwnerSessionTie, store.OwnerAsOfShadows},
			statementOnly(store.OwnerLookupIssueBacklogMove)},
	}
	for _, deployment := range []struct {
		name, visibility string
	}{{"every project public", "public"}, {"a private project", "private"}} {
		if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = $1 where key = 'OWNR'`, deployment.visibility); err != nil {
			t.Fatalf("make the project %s: %v", deployment.visibility, err)
		}
		viewer := personViewer(t, database, "alice")
		if viewer.ReadsEveryRow() != (deployment.visibility == "public") {
			t.Fatalf("%s: alice's viewer reads every row: %v", deployment.name, viewer.ReadsEveryRow())
		}
		for _, operation := range ownerRulesOperations {
			for _, mounted := range routes {
				var ran error
				handler := served.routeHandler(apiRoute{routeRow: routeRow{
					Method: http.MethodGet, Pattern: mounted.pattern, Caller: callerRule{Kind: callerSignedIn}, OwnerRules: mounted.rules,
					Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
					Handler: func(w http.ResponseWriter, r *http.Request) {
						ran = operation.run(r.Context(), request)
						w.WriteHeader(http.StatusNoContent)
					},
				}, Version: apiV2})
				probe := httptest.NewRequest(http.MethodGet, mounted.pattern, nil)
				probe.Header.Set("X-Dispatch-User", "alice")
				before := tracer.sent.Load()
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, probe)
				sent := tracer.sent.Load() - before
				name := deployment.name + ": " + operation.name + " on GET " + mounted.pattern
				if response.Code != http.StatusNoContent {
					t.Errorf("%s: the route answered %d %s, want its handler's 204", name, response.Code, strings.TrimSpace(response.Body.String()))
					continue
				}
				lacks := mounted.lacks(operation.name)
				names := func(err error) bool {
					if !strings.Contains(err.Error(), "GET "+mounted.pattern) {
						return false
					}
					if lacks != store.OwnerAsOfShadows {
						return strings.Contains(err.Error(), strconv.Quote(string(lacks)))
					}
					for rule := range shadowLookups {
						if strings.Contains(err.Error(), strconv.Quote(string(rule))) {
							return true
						}
					}
					return false
				}
				switch {
				case lacks == "" && ran != nil:
					t.Errorf("%s: the route names every rule of the operation, and it failed: %v", name, ran)
				case lacks == "" && sent == 0:
					t.Errorf("%s: the operation ran and sent no statement of it", name)
				case lacks != "" && !errors.Is(ran, store.ErrOwnerRuleNotNamed):
					t.Errorf("%s: the route does not name %q, and the operation answered %v, want store.ErrOwnerRuleNotNamed", name, string(lacks), ran)
				case lacks != "" && !names(ran):
					t.Errorf("%s: the refusal %q names the route GET %s and the rule it lacks, %q", name, ran.Error(), mounted.pattern, string(lacks))
				case lacks != "" && sent != 0:
					t.Errorf("%s: the operation was refused, and %d statements of it were sent", name, sent)
				}
			}
			before := tracer.sent.Load()
			if err := operation.run(store.WithViewer(store.WithoutSystemWork(t.Context()), viewer), request); err != nil {
				t.Errorf("%s: %s with no owner rules on its context, the server's own work, failed: %v", deployment.name, operation.name, err)
			} else if tracer.sent.Load() == before {
				t.Errorf("%s: %s with no owner rules on its context ran and sent no statement of it", deployment.name, operation.name)
			}
		}
	}
}

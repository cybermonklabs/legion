package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type secondProjectRead struct {
	armed   atomic.Bool
	outside atomic.Int32
	inside  atomic.Int32
	before  func()
}

func (s *secondProjectRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !s.armed.Load() || !strings.Contains(data.SQL, "join public.projects p on p.key = i.project_key") {
		return ctx
	}
	if conn.PgConn().TxStatus() == 'I' {
		s.outside.Add(1)
	} else if s.inside.Add(1) == 1 {
		s.before()
	}
	return ctx
}

func (*secondProjectRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A status change whose issue's project turns private between the route's project check and the
// status change's own check under its locks is refused 403 PROJECT_SCOPE, as a problem, by the
// handler, and the route policy records no violation, since PATCH /api/v2/issues/{key} declares
// the code. The route's check reads the project on the pool, outside a transaction; the status
// change's own check reads it inside the transaction that holds its locks, and the project turns
// private just before that read.
func TestAProjectThatTurnsPrivateBeforeAStatusChangesOwnCheckAnswersItsDeclaredProjectScope(t *testing.T) {
	t.Parallel()
	reads := &secondProjectRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: reads})
	issue := rig.issue(t, privateTestProject, "A status change whose project turns private", nil)
	ctx := context.Background()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner write: %v", err)
	}
	if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, privateTestProject, brokerTestPerson, by); err != nil {
		t.Fatalf("give %s to %s: %v", privateTestProject, brokerTestPerson, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the owner write: %v", err)
	}
	reads.before = func() {
		if _, err := rig.database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, privateTestProject); err != nil {
			t.Errorf("turn %s private: %v", privateTestProject, err)
		}
	}
	reads.armed.Store(true)
	response := rig.serve(rig.caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+issue, scopedToken,
		map[string]any{"status": "in_progress", "dry_run": true}))
	if reads.outside.Load() < 1 || reads.inside.Load() < 1 {
		t.Fatalf("the status change read its issue's project %d times outside a transaction and %d times inside one, want the route's read outside and its own inside",
			reads.outside.Load(), reads.inside.Load())
	}
	code, _ := refusalOf(t, response)
	if response.Code != http.StatusForbidden || code != apicode.ProjectScope.Name() ||
		response.Header().Get("Content-Type") != apirefusal.ProblemContentType {
		t.Fatalf("answered %d %s under %q, want 403 PROJECT_SCOPE as a problem",
			response.Code, response.Body.String(), response.Header().Get("Content-Type"))
	}
	if violations := takeRoutePolicyViolations("PATCH /api/v2/issues/{key}"); len(violations) != 0 {
		t.Errorf("PATCH /api/v2/issues/{key} recorded %s", formatRoutePolicyViolations(violations))
	}
}

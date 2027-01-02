//go:build testhooks

package issuestatetest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type StatusChangeRig struct {
	testserver.RuleRig
	Served        *api.ServerForTest
	DocumentClock *clocktest.Fake
}

func NewStatusChangeRig(t *testing.T, on bool) StatusChangeRig {
	t.Helper()
	return NewStatusChangeRigWith(t, testserver.TestServerOptions{ParentStatusRuleProjects: ListedForTest(on, apitest.RuleProject)})
}

func NewStatusChangeRigWith(t *testing.T, options testserver.TestServerOptions) StatusChangeRig {
	t.Helper()
	documentClock := clocktest.New(time.Now())
	options.DocumentClock = documentClock
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, options)
	apitest.CreateTestProject(t, handler, apitest.RuleProject)
	return StatusChangeRig{RuleRig: testserver.RuleRig{Handler: handler, Database: database, Deps: deps}, Served: served, DocumentClock: documentClock}
}

func (rig StatusChangeRig) AfterStep(t *testing.T, hook func(ctx context.Context, step int)) {
	(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = hook
	testcleanup.Add(t, func() { (*api.ServerStatusChangeAfterStepForTest(rig.Served)) = nil })
}

func (rig StatusChangeRig) Quiet(t *testing.T) map[string]string {
	t.Helper()
	apitest.AwaitNoSettlementOwedOn(t, rig.Database, rig.DocumentClock)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	return apitest.DatabaseFingerprint(t, rig.Database)
}

func StoredComments(t *testing.T, database *store.Store, keys ...string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select issue_key || ' ' || (author ->> 'kind') || ':' || (author ->> 'id') || ': ' || body
		from comments where issue_key = any($1) order by created_at, id
	`, keys)
	if err != nil {
		t.Fatalf("read the comments: %v", err)
	}
	comments, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the comments: %v", err)
	}
	return comments
}

func IssueLastSeqs(t *testing.T, database *store.Store, keys ...string) map[string]int {
	t.Helper()
	seq := make(map[string]int, len(keys))
	for _, key := range keys {
		seq[key] = apitest.IssueLastSeq(t, database, key)
	}
	return seq
}

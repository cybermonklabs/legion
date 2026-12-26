package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestARunOfProviderErrorsSendsTheControllerNoNotice(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"
	t.Run("control", func(t *testing.T) {
		pool, w := providerErrorsRig(t)
		enqueueOutbox(t, pool, w.records, mustOutboxRow(t, "LEGION-1", record.Notice{
			Kind: record.ProviderErrorsNotice, Role: claim.RoleImplementer, Reason: reason,
		}, time.Now()))
		if got := providerErrorsRows(t, pool); len(got) != 1 {
			t.Fatalf("outage notice control had %d rows, want one", len(got))
		}
	})
	for _, tc := range []struct {
		name  string
		token claim.Token
		issue string
		role  claim.Role
	}{
		{name: "a phase worker's run", token: mustClaimToken(t, "LEGION-1", claim.RoleImplementer), issue: "LEGION-1", role: claim.RoleImplementer},
		{name: "a child's own architect's run", token: mustClaimToken(t, "LEGION-2", claim.RoleArchitect), issue: "LEGION-2", role: claim.RoleArchitect},
		{name: "a keyed agent's run on the tester's step", token: mustClaimToken(t, "LEGION-1", claim.RoleImplementer), issue: "LEGION-1", role: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, w := providerErrorsRig(t)
			w.providerErrorRunReached(supervise.Claim{Token: tc.token, Project: "legion", Tree: "LEGION-1", Issue: tc.issue,
				Role: tc.role, Generation: 1, ProviderErrorRun: 6}, reason)
			if testwait.Holds(time.Second, 10*time.Millisecond, func() bool {
				return len(providerErrorsRows(t, pool)) != 0
			}) {
				t.Fatalf("the run of %s queued %+v; want no provider-outage notice to either role",
					tc.token, providerErrorsRows(t, pool))
			}
		})
	}
}

func providerErrorsRig(t *testing.T) (*store.Pool, *workflowRuntime) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	token, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(ctx, token, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability: %v", err)
	}
	if ok, err := st.RegisterController(ctx, token, generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register the controller = %t, %v", ok, err)
	}
	log := quietLogger()
	projected := projectRecords{Store: records, project: "LEGION", log: log}
	engine := workflow.New(projected, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(projected, engine, 1, "LEGION", log)
	return pool, &workflowRuntime{pool: pool, records: projected, admission: admission, engine: engine,
		handlers: []intake.Handler{engine, admission}, dispatchProject: "LEGION", log: log}
}

func providerErrorsRows(t *testing.T, pool *store.Pool) []record.OutboxPayload {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `select id, kind, issue, payload from outbox
		where kind in ('notice', 'controller_notice') and payload->>'kind' = $1 order by id`,
		record.ProviderErrorsNotice)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	var got []record.OutboxPayload
	for rows.Next() {
		var row record.OutboxRow
		var stored string
		var payload []byte
		if err := rows.Scan(&row.ID, &stored, &row.Issue, &payload); err != nil {
			t.Fatalf("read the outbox: %v", err)
		}
		row.Kind, row.Payload = record.OutboxKind(stored), json.RawMessage(payload)
		decoded, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode outbox row %d: %v", row.ID, err)
		}
		got = append(got, decoded)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return got
}

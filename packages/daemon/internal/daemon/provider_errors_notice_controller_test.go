package daemon

import (
	"context"
	"encoding/json"
	"reflect"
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

// A provider outage sends the project's controller no notice. A run of provider-error turns tells
// the architect that narrows the work the provider keeps refusing, and nobody else: the
// controller's copy, a row of its own, is not queued. The controller here is registered, as one
// that would be told is (admit's wakeController), so a controller notice would be written if the
// daemon still wrote one. The architect's copy names no claim, whichever claim's turns erred,
// since the walk to the architect and the notice's text read the role. The cases are a phase
// worker's run, a child's own architect's run, whose notice the architect above the child hears
// (record.NoticeStartsAtParent), and a keyed agent's run on another role's step (here the agent of
// key a, `…-implementer`, on the tester's step of LEGION-1).
func TestARunOfProviderErrorsSendsTheControllerNoNotice(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"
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
			// The architect's row is the one row the run queues, written in one transaction with
			// any other it would queue, so once it is there every row of the run is.
			testwait.Eventually(t, "the architect's provider-errors notice to commit", func() bool {
				return len(providerErrorsRows(t, pool, record.OutboxKindNotice)) == 1
			})
			got := providerErrorsRows(t, pool, "")
			want := []record.OutboxPayload{record.Notice{Kind: record.ProviderErrorsNotice, Role: tc.role, Reason: reason}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the run of %s queued %+v, want the architect's notice alone, naming no claim, %+v: a provider outage sends the controller no notice",
					tc.token, got, want)
			}
		})
	}
}

// providerErrorsRig is the workflow runtime a run of provider errors is told through, over a
// database of its own that holds LEGION-1 and its child LEGION-2 (noticeTree) and the project's
// registered controller.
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

// providerErrorsRows is every provider-errors row the outbox holds, of kind, or of either notice
// kind where kind is "", decoded, in id order.
func providerErrorsRows(t *testing.T, pool *store.Pool, kind record.OutboxKind) []record.OutboxPayload {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `select id, kind, issue, payload from outbox
		where kind in ($1, $2) and ($3 = '' or kind = $3) and payload->>'kind' = $4 order by id`,
		string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice), string(kind), string(record.ProviderErrorsNotice))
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

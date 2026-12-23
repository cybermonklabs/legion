package daemon

import (
	"context"
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A run of provider errors of a phase worker's claim tells the issue's architect through one outbox
// row, a notice, whose lane is woken only once the row has committed; the controller is told
// nothing. The notice is written on a goroutine of its own, outside any fact
// (providerErrorRunReached), so its transaction has to open the commit scope itself. Without that
// scope the records' wake runs at the write, inside the transaction (projectRecords.wakeOnCommit):
// the lane looks before the row is there, finds nothing, and the notice waits for the outbox's
// sweep, which runs every outboxLease. The controller is registered, so a notice queued for it
// would be a second row.
func TestAProviderErrorsNoticeWakesItsLaneOnlyOnceItsRowCommits(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	// A controller that is registered, since an unregistered one is told nothing (admit's
	// wakeController).
	token, err := claim.ProjectToken("CAPTURE")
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

	notices := func() int {
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where (kind = $1 or kind = $2) and payload->>'kind' = 'provider-errors'`,
			string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice)).Scan(&rows); err != nil {
			t.Errorf("count the provider-errors notices: %v", err)
		}
		return rows
	}
	var mu sync.Mutex
	var seenAtWake []int
	log := slog.New(slog.DiscardHandler)
	records := projectRecords{Store: record.NewStore(), project: "CAPTURE", log: log, wake: func(string, record.OutboxKind) {
		// What the woken lane would find: the notices committed by the moment of the wake.
		visible := notices()
		mu.Lock()
		seenAtWake = append(seenAtWake, visible)
		mu.Unlock()
	}}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", log)
	w := &workflowRuntime{pool: pool, records: records, admission: admission, engine: engine,
		handlers: []intake.Handler{engine, admission}, dispatchProject: "CAPTURE", log: log}

	implementer, err := claim.NewToken(token, "CAPTURE-7", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	w.providerErrorRunReached(supervise.Claim{Token: implementer, Project: token, Tree: "CAPTURE-7", Issue: "CAPTURE-7",
		Role: claim.RoleImplementer, Generation: 1}, "three provider errors in a row")

	testwait.Eventually(t, "the provider-errors notice to commit and wake its lane", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seenAtWake) == 1 && notices() == 1
	})
	mu.Lock()
	defer mu.Unlock()
	if len(seenAtWake) != 1 || seenAtWake[0] != 1 || notices() != 1 {
		t.Fatalf("the lanes were woken %d times, seeing %v committed notices, want once, with the architect's one notice committed and none for the controller",
			len(seenAtWake), seenAtWake)
	}
}

// A run of provider errors of a phase worker reaches the issue's architect on its own role topic,
// as every notice of the issue does (deliverNotice), as `provider-errors on <issue>`: the
// architect is who narrows the work the provider keeps refusing. A run of the tree's architect's
// own claim reaches nobody: the notice would wake the very session the provider keeps refusing,
// for one more failing turn. A run of a child's own architect's claim reaches the architect above
// that child, here the root's, and never the child's own architect. No run reaches the project's
// controller, whose registered session holds its role here, so a notice to it would be published
// (TestARunOfProviderErrorsSendsTheControllerNoNotice).
func TestAProviderErrorsNoticeReachesTheIssuesArchitectAlone(t *testing.T) {
	t.Parallel()
	const reason = "6 turns in a row on claude-opus-4-8 ended in the provider's reasoning_extraction content filter"
	for _, tc := range []struct {
		name      string
		issue     string
		role      claim.Role
		architect string // whose architect topic hears it; "" for none
	}{
		{name: "a phase worker's run", issue: "LEGION-1", role: claim.RoleImplementer, architect: "LEGION-1"},
		{name: "the tree architect's own run", issue: "LEGION-1", role: claim.RoleArchitect},
		{name: "a child's own architect's run", issue: "LEGION-2", role: claim.RoleArchitect, architect: "LEGION-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool, w := providerErrorsRig(t)
			w.providerErrorRunReached(supervise.Claim{Token: mustClaimToken(t, tc.issue, tc.role), Project: "legion", Tree: "LEGION-1",
				Issue: tc.issue, Role: tc.role, Generation: 1}, reason)
			if tc.architect != "" {
				testwait.Eventually(t, "the provider-errors notice to commit", func() bool {
					return len(providerErrorsRows(t, pool, record.OutboxKindNotice)) == 1
				})
			} else if queued := providerErrorsRows(t, pool, ""); len(queued) != 0 {
				// The tree architect's own run returns before it starts the goroutine that writes a
				// notice (providerErrorRunReached), so nothing it queued can land later.
				t.Fatalf("the tree architect's own run queued %+v, want nothing", queued)
			}

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			if tc.issue != "LEGION-1" {
				architectClaim(t, sup, tc.issue, supervise.StateWorking)
			}
			publisher := &holderPublisher{}
			publisher.holds(legionController, "ses-controller")
			runner := &outbox{log: w.log, pool: pool, dispatchProject: "LEGION", records: w.records.(projectRecords).Store, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the notices: %v", err)
			}

			_, delivered := publisher.snapshot()
			var topics []string
			if tc.architect != "" {
				topics = append(topics, architectTopic(t, tc.architect))
			}
			if len(delivered) != len(topics) || outboxRows(t, pool) != 0 {
				t.Fatalf("delivered %+v with %d rows left, want one publish on each of %v, none on any other topic (the controller's among them), and no row left",
					delivered, outboxRows(t, pool), topics)
			}
			want := record.Notice{Kind: record.ProviderErrorsNotice, Role: tc.role, Reason: reason}
			for i, topic := range topics {
				published := delivered[i]
				if message := "provider-errors on " + tc.issue; published.topic != topic || published.message != message || !reflect.DeepEqual(published.payload, want) {
					t.Fatalf("the publish %+v, want %s on %s carrying %+v", published, message, topic, want)
				}
			}
		})
	}
}

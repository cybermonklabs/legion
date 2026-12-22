package daemon

import (
	"context"
	"fmt"
	"net/http"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// Over claims leave the supervisor, and the supervisor's memory does not grow with them: each
// claim is created queued with a 4 KiB pending task on an issue in the workflow, its issue is then
// done, and the operator stops it over HTTP, so the stop leaves it queued and over and its machine
// leaves. After 1,000 such claims the supervisor holds the 50 live claims alone, whose issues stay
// in the workflow, and its heap grew by at most what 50 machines take; once their issues are done
// and they are stopped too it holds none, and no goroutine is left behind.
//
//nolint:paralleltest // runtime.GC, runtime.ReadMemStats and goleak inspect the whole process.
func TestOverClaimsLeaveTheSupervisor(t *testing.T) {
	cfg := testConfig(t)
	ready := make(chan *supervisor, 1)
	o := fakeRuntime(memoryRuntime{fake.NewRuntime()}, &built{})
	o.bootSupervisor = func(s *supervisor) { ready <- s }
	d := startMemoryDaemon(t, cfg, o)
	sup := <-ready
	ctx := context.Background()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	const tree = "LEGION-998"
	if _, err := sup.store.OpenTreeLifecycle(ctx, project, tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	// The issues rows are written through the daemon's own pool, which the baseline below already
	// counts, so the test opens no pool whose goroutines goleak would see.
	pool := sup.store.Pool()
	baselineGoroutines := goleak.IgnoreCurrent()
	issueOf := func(i int) string { return fmt.Sprintf("LEGION-%d", 10000+i) }
	create := func(i int) claim.Token {
		t.Helper()
		issue := issueOf(i)
		putIssueRow(t, pool, cfg.Project, tree, issue, "in_progress")
		token, err := claim.NewToken(project, issue, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		pending := supervise.Delivery{ID: fmt.Sprintf("delivery-%d", i), Task: strings.Repeat("x", 4096), QueuedAt: time.Now()}
		_, release, created, err := sup.Create(ctx, supervise.Claim{Token: token, Project: project, Tree: tree,
			Issue: issue, Role: claim.RoleTester, State: supervise.StateQueued, Pending: &pending}, "")
		if err != nil || !created {
			t.Fatalf("create %s: created=%t err=%v", token, created, err)
		}
		if err := sup.store.PutDelivery(ctx, token, pending); err != nil {
			t.Fatal(err)
		}
		release()
		return token
	}
	// leave takes issue i out of the workflow for good: the store marks its queued claim over, and
	// the claim's machine learns it from the stop's write.
	leave := func(i int) {
		t.Helper()
		moveIssueRow(t, pool, issueOf(i), record.DoneStatus)
	}
	stop := func(token claim.Token) {
		t.Helper()
		status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true)
		if status != http.StatusOK {
			t.Fatalf("stop %s = %d; body %s", token, status, body)
		}
	}
	var live []claim.Token
	for i := range 50 {
		live = append(live, create(i))
	}
	// Warm the HTTP and Postgres paths before measuring supervisor growth.
	for i := 1050; i < 2050; i++ {
		token := create(i)
		leave(i)
		stop(token)
	}
	if got := sup.count(); got != len(live) {
		t.Fatalf("after warmup the supervisor holds %d machines, want %d", got, len(live))
	}
	goruntime.GC()
	var before goruntime.MemStats
	goruntime.ReadMemStats(&before)
	for i := 50; i < 1050; i++ {
		token := create(i)
		leave(i)
		stop(token)
	}
	if got := sup.count(); got != len(live) {
		t.Fatalf("after 1,000 over claims the supervisor holds %d machines, want %d", got, len(live))
	}
	for _, token := range live {
		if _, ok := sup.Machine(token); !ok {
			t.Errorf("live claim %s is no longer supervised", token)
		}
	}
	goruntime.GC()
	var after goruntime.MemStats
	goruntime.ReadMemStats(&after)
	// Heap in use per idle machine with a 4 KiB pending task, over 1,000 machines at S1's base
	// (c3d06c95:packages/daemon/internal/daemon/machine_heap_measure_test.go).
	const measuredMachine = 14049
	const bound = 50 * measuredMachine * 11 / 10
	growth := int64(after.HeapInuse) - int64(before.HeapInuse)
	t.Logf("heap in use before %d, after %d, growth %d bytes; bound %d", before.HeapInuse, after.HeapInuse, growth, bound)
	t.Logf("heap allocated before %d, after %d; objects before %d, after %d",
		before.HeapAlloc, after.HeapAlloc, before.HeapObjects, after.HeapObjects)
	if growth > bound {
		t.Errorf("heap grew %d bytes over 1,000 over claims, want at most %d", growth, bound)
	}
	for i, token := range live {
		leave(i)
		stop(token)
	}
	if got := sup.count(); got != 0 {
		t.Errorf("after every claim is over the supervisor holds %d machines", got)
	}
	d.transport.CloseIdleConnections()
	goleak.VerifyNone(t, baselineGoroutines)
}

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestARecoveredAdmissionAndArchitectKeepTheirOriginalWork(t *testing.T) {
	r := newArchitectFailureScenario(t)
	r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	r.cfg.Projects[r.cfg.Project] = config.Project{
		DefaultSteps: []planwords.Step{{Role: "implementer"}, {Role: "tester"}},
	}
	ctx := t.Context()
	records := record.NewStore()
	root := r.token(r.root, claim.RoleArchitect)
	rootTopic := notify.RoleTopicPrefix + string(root)
	setDispatchStatus(t, r.board.base, r.root, "todo")

	upstream, err := url.Parse(r.board.base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	committed := make(chan string, 1)
	var grantsMu sync.Mutex
	var grantKeys []string
	proxy.ModifyResponse = func(response *http.Response) error {
		key := response.Request.Header.Get(dispatch.IdempotencyKeyHeader)
		if response.Request.URL.Path != "/api/v2/issues/"+r.root || !strings.HasPrefix(key, "legion:admission:") || response.StatusCode != http.StatusOK {
			return nil
		}
		grantsMu.Lock()
		grantKeys = append(grantKeys, key)
		first := len(grantKeys) == 1
		grantsMu.Unlock()
		if first {
			committed <- key
			<-response.Request.Context().Done()
			return response.Request.Context().Err()
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	r.board.acceptProofsAt(front.URL)
	r.cfg.DispatchURL = front.URL
	var outboxOffset atomic.Int64
	outboxOffset.Store(int64(time.Minute))
	tune := func(o *overrides) {
		o.outboxNow = func() time.Time {
			return r.clock.Now().Add(time.Duration(outboxOffset.Load()))
		}
	}
	r.boot(tune)
	var granted string
	select {
	case granted = <-committed:
	case <-time.After(5 * time.Second):
		t.Fatal("Dispatch did not commit the root's admission grant before the daemon stopped")
	}
	before := readTypedPlan(t, r.client, r.root)
	reserved, err := store.ReadOnly(ctx, r.pool, "read reservation at the lost admission response", records.SlotReservations)
	if err != nil || len(reserved) != 1 || reserved[0].Issue != r.root || granted != "legion:admission:"+reserved[0].ID+":v2" || before.Status != "in_progress" {
		t.Fatalf("committed grant %q at Dispatch status %s, local reservations %+v (%v), want the root's original reserved slot", granted, before.Status, reserved, err)
	}
	var architectRows int
	if err := r.pool.QueryRow(ctx, `select count(*) from claims where issue = $1 and role = 'architect'`, r.root).Scan(&architectRows); err != nil || architectRows != 0 {
		t.Fatalf("the grant committed with %d architect rows (%v), want none at the interruption", architectRows, err)
	}

	r.restart(tune)
	if !testwait.Holds(5*time.Second, 10*time.Millisecond, func() bool { return len(r.runtime.launches(root)) != 0 }) {
		t.Fatal("no root architect started after the admission restart")
	}
	launch := r.launch(root, 1)
	const first = "ses_first_architect"
	shim, registered := r.connect(launch, first, api.DaemonAPIVersion())
	entry := shim.prompt()
	if entry.DeliveryID == "" || !strings.Contains(entry.Message, r.root) || !strings.Contains(entry.Message, workflow.ArchitectFreshTreeLabel) {
		t.Fatalf("root entry delivered to %s = %+v, want the new tree's work", first, entry)
	}
	shim.send(shimwire.Response{ID: entry.ID, Command: shimwire.TypePrompt, Success: true})
	shim.send(shimwire.AgentStart{DeliveryID: entry.DeliveryID})
	waitArchitectScenario(t, "the first architect to take its entry", func() bool {
		return r.stored(root).State == supervise.StateWorking
	})
	shim.send(shimwire.AgentEnd{})
	shim.send(shimwire.PromptResult{ID: entry.ID, AgentInvoked: true})
	waitArchitectScenario(t, "the first architect's entry turn to finish", func() bool {
		c := r.stored(root)
		return (c.State == supervise.StateIdle || c.State == supervise.StateReady) && c.Pending == nil
	})
	if err := r.pool.QueryRow(ctx, `select count(*) from claims where issue = $1 and role = 'architect'`, r.root).Scan(&architectRows); err != nil || architectRows != 1 || len(r.runtime.launches(root)) != 1 {
		t.Fatalf("root has %d architect claims and %d starts after admission (%v), want one of each", architectRows, len(r.runtime.launches(root)), err)
	}
	grantsMu.Lock()
	keys := slices.Clone(grantKeys)
	grantsMu.Unlock()
	slots, err := store.ReadOnly(ctx, r.pool, "read slot after the daemon recovered", records.Slots)
	if err != nil || len(slots) != 1 || slots[0] != reserved[0].Slot || len(keys) < 2 || slices.ContainsFunc(keys, func(key string) bool { return key != granted }) {
		t.Fatalf("after recovery the root has slots %+v (%v) and grant requests %v, want the original slot and replay of %s", slots, err, keys, granted)
	}
	var events []struct {
		Payload struct {
			Status  string   `json:"status"`
			Changed []string `json:"changed"`
		} `json:"payload"`
	}
	dispatchCall(t, r.board.base, http.MethodGet, "/api/v1/issues/"+r.root+"/events?after=0", nil, &events)
	moves := 0
	for _, e := range events {
		if e.Payload.Status == "in_progress" && slices.Contains(e.Payload.Changed, "status") {
			moves++
		}
	}
	if moves != 1 {
		t.Fatalf("Dispatch recorded %d admissions of %s, want one committed grant", moves, r.root)
	}

	view := readTypedPlan(t, r.client, r.root)
	runnable := slices.ContainsFunc(view.Tasks, func(task dispatch.WorkflowTaskSlot) bool {
		return task.Ready || task.LaunchReady || task.Attempt != ""
	})
	if !view.Open || !view.Labeled || view.Status != "in_progress" || runnable || len(view.Children) != 0 || len(view.Asks) != 0 ||
		(view.People != nil && (len(view.People.Asks) != 0 || len(view.People.Waits) != 0)) {
		t.Fatalf("the exiting architect's Dispatch issue has open work or is inactive: %+v", view)
	}
	if c := r.stored(root); c.Session != first || c.Pending != nil {
		t.Fatalf("the exiting architect %s has a request pending or the wrong session: %+v", root, c)
	}
	r.clock.advance(time.Second)

	const refusal = "provider rejected the architect launch"
	r.runtime.fail(root, refusal)
	r.listener.mu.Lock()
	delete(r.listener.holders, string(root))
	r.listener.mu.Unlock()
	if status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
		ClaimToken: root, SessionID: first, Secret: registered.Secret, Generation: registered.Generation,
		Reason: "the architect ended its session",
	}, false); status != http.StatusNoContent {
		t.Fatalf("the architect's exit returned %d %s, want 204", status, body)
	}
	waitArchitectScenario(t, "the unproductive exit to persist its failure", func() bool {
		c := r.stored(root)
		return c.LastStartFailure == supervise.UnproductiveExit && c.Budgets.LaunchFailures == 1
	})
	machine, ok := r.supervisor.Machine(root)
	if !ok {
		t.Fatal("the root lost its supervisor after the architect's exit")
	}
	for count := 2; count <= 6; count++ {
		waitArchitectScenario(t, fmt.Sprintf("the root's failed start %d to persist", count), func() bool {
			if len(r.runtime.launches(root)) < count && machine.LaunchParkedAt(machine.Published().Generation) {
				r.clock.fireNext()
			}
			c := r.stored(root)
			return c.Budgets.LaunchFailures >= count && c.LastStartFailure == refusal
		})
		if attempt := r.runtime.launches(root)[count-1]; attempt.Spec.Claim != root || attempt.Failure != refusal {
			t.Fatalf("root's start %d was %+v, want the recorded refusal on its architect", count, attempt)
		}
	}
	var exhausted bool
	if err := r.pool.QueryRow(ctx, `select exhausted_at is not null from claims where token = $1`, root).Scan(&exhausted); err != nil {
		t.Fatal(err)
	}
	if c := r.stored(root); c.State != supervise.StateLaunching || exhausted || len(r.runtime.launches(root)) != 6 {
		t.Fatalf("root stopped retrying after the old budget: claim %+v, starts %d", c, len(r.runtime.launches(root)))
	}

	failureMessage := "worker-died on " + r.root
	failureNoticesOn := func(topic string) []listenerPublish {
		return slices.DeleteFunc(r.listener.acceptedOn(topic), func(p listenerPublish) bool {
			return p.Message != failureMessage
		})
	}
	controllerTopic := notify.RoleTopicPrefix + string(r.controller)
	controllerFailures := func() []listenerPublish { return failureNoticesOn(controllerTopic) }
	if got := controllerNoticesOf(t, r.pool, r.root); got != 1 || len(controllerFailures()) != 0 {
		t.Fatalf("before recovery the vacant controller has %d queued root-start notices and %d deliveries, want one queued and none delivered", got, len(controllerFailures()))
	}
	type obligation struct {
		ID int64
		At time.Time
	}
	rows, err := r.pool.Query(ctx, `select id, created_at from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died' order by id`, r.root)
	if err != nil {
		t.Fatal(err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[obligation])
	if err != nil || len(owed) != 2 {
		t.Fatalf("outstanding root remedies before recovery = %+v (%v), want both failure notices", owed, err)
	}
	if got := failureNoticesOn(rootTopic); len(got) != 0 {
		t.Fatalf("the root's remedies reached its unavailable architect: %+v", got)
	}
	r.holdController("ses_recovery_controller")
	outboxOffset.Add(int64(2 * time.Minute))
	waitArchitectScenario(t, "the still-failing root's notice to reach the controller", func() bool {
		return len(controllerFailures()) >= 1 && controllerNoticesOf(t, r.pool, r.root) == 0
	})
	beforeRecovery := controllerFailures()
	if len(beforeRecovery) != 1 {
		t.Fatalf("the controller received %d root-start notices before recovery, want one", len(beforeRecovery))
	}

	r.daemon.stop()
	r.runtime.fail(root, "")
	rebindHeldPorts(t, &r.cfg)
	r.boot(tune)
	attempts := r.runtime.launches(root)
	if len(attempts) == 6 {
		r.retry(root)
	}
	recovered := r.launch(root, 7)
	r.connect(recovered, first, api.DaemonAPIVersion())
	if c := r.stored(root); c.Session != first || c.Generation != recovered.Generation || c.Generation <= launch.Generation {
		t.Fatalf("recovered architect registration = %s generation %d, want resumed session %s in successor generation %d", c.Session, c.Generation, first, recovered.Generation)
	}
	outboxOffset.Add(int64(2 * time.Minute))
	waitArchitectScenario(t, "the recovered architect to receive its failure remedies", func() bool {
		if len(failureNoticesOn(rootTopic)) >= len(owed) {
			return true
		}
		outboxOffset.Add(int64(noticeBehindRecheck / 4))
		return false
	})
	after := failureNoticesOn(rootTopic)
	seen := make(map[int64]bool)
	var failureCounts []int
	for _, message := range after {
		var notice record.Notice
		if err := json.Unmarshal([]byte(message.Payload), &notice); err != nil || notice.Role != claim.RoleArchitect ||
			notice.Failure == nil || notice.Failure.StartFailure != refusal || !record.LaunchesFailing(notice) {
			t.Fatalf("recovered root architect received %+v (%v), want its own recorded launch refusal", message, err)
		}
		failureCounts = append(failureCounts, notice.Failure.LaunchFailures.Count)
		id, at, _, valid := record.ParseOutboxKey(message.DedupeKey)
		for _, opened := range owed {
			if valid && id == opened.ID && at.Equal(opened.At) {
				if seen[opened.ID] {
					t.Fatalf("the recovered architect received original obligation %d twice", opened.ID)
				}
				seen[opened.ID] = true
			}
		}
	}
	slices.Sort(failureCounts)
	if len(seen) != len(owed) || !slices.Equal(failureCounts, []int{3, 6}) {
		t.Fatalf("recovered root read failure counts %v and original obligations %v, want counts 3 and 6 under the original IDs and owed times %+v", failureCounts, seen, owed)
	}
	if told := controllerFailures(); !slices.Equal(told, beforeRecovery) {
		t.Fatalf("the controller's root-start inbox changed on recovery: before %+v, after %+v", beforeRecovery, told)
	}
	var alert record.ControllerNotice
	if err := json.Unmarshal([]byte(beforeRecovery[0].Payload), &alert); err != nil || alert.Kind != "worker-died" || alert.Role != claim.RoleArchitect ||
		alert.Failure != nil || !strings.Contains(alert.Reason, r.root) || !strings.Contains(alert.Reason, refusal) {
		t.Fatalf("controller notice %+v (%v), want an architect start alert without the issue's failure payload", alert, err)
	}
	accepted, refused := r.allNotices()
	for _, published := range append(accepted, refused...) {
		if published.Message == failureMessage && published.Topic != rootTopic && published.Topic != controllerTopic {
			t.Fatalf("root failure was also published to %s", published.Topic)
		}
	}
	for _, line := range loggedLines(t, r.logs.String(), alertline.Message) {
		if line["issue"] == r.root && (line["kind"] == "worker-died" || line["kind"] == string(record.ProviderErrorsNotice)) {
			t.Fatalf("the root's failure also reached the deployment alert route: %+v", line)
		}
	}
}

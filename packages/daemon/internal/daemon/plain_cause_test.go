package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type toldNotice struct {
	outbox, kind string
	failure      *record.NoticeFailure
}

func TestPlainCauseTheNoticesOfAClaimItsDeathsFailSayWhatKilledIt(t *testing.T) {
	t.Parallel()
	const detail = "pod legion-legion-legion-208 (uid uid-pod-1) Failed: container roles terminated (OOMKilled, exit code 137)"
	const death = "the pod's roles container, which runs every role of this issue, was killed because it used more than its 19 GiB " +
		"memory limit. The runtime's detail: gone: " + detail
	for _, tc := range []struct {
		name  string
		role  claim.Role
		ended supervise.ClaimState
		want  []toldNotice
	}{
		{name: "a phase worker, whose failure holds nothing", role: claim.RolePlanner, ended: supervise.StateExhausted, want: []toldNotice{
			{outbox: string(record.OutboxKindNotice), kind: "worker-died"},
		}},
		// An architect that dies in its turn charges its deaths, not its failed launches, and the daemon launches
		// it again. Its deaths at the limit queue one notice, which for the tree's own architect stays on its issue.
		{name: "the tree's own architect, which the daemon keeps launching", role: claim.RoleArchitect, ended: supervise.StateLaunching, want: []toldNotice{
			{outbox: string(record.OutboxKindNotice), kind: "worker-died"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			ctx := context.Background()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "Workflow", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			w := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger(), limits: sup.deps.Limits}
			sup.OnDurableState(w.claimDurableState)
			st := outboxTreeStore(t, pool, issue.Tree)
			onTheClaimsStore(sup, st, false)
			st.PublishArchitectFailures(w.limits.LaunchFailures, w.queueArchitectFailure)
			token, err := claim.NewToken("legion", issue.Key, tc.role)
			if err != nil {
				t.Fatal(err)
			}
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: tc.role, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
				t.Fatalf("spawn the %s: %v", tc.role, err)
			}
			for death := 1; death <= sup.deps.Limits.LaunchFailures; death++ {
				generation := machine.Claim().Generation
				for _, ev := range []supervise.Event{
					supervise.StreamHello{Claim: token, Generation: generation},
					supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-1", SessionFile: "/tmp/ses-1.jsonl", CapabilityHash: []byte("capability")},
					supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-1"},
					supervise.StreamTurnStart{Claim: token},
				} {
					if err := machine.Handle(ctx, ev); err != nil {
						t.Fatalf("death %d: bring the %s into a turn: handle %T: %v", death, tc.role, ev, err)
					}
				}
				if err := machine.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
					Locator: *machine.Claim().Locator, Kind: runtime.Gone, At: time.Now(), Detail: detail, OutOfMemory: true,
					Cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 19 << 30},
				}}); err != nil {
					t.Fatalf("death %d of the %s: %v", death, tc.role, err)
				}
			}
			if got := machine.Claim(); got.State != tc.ended || cmp.Or(got.FailureCause, got.PendingCause) != supervise.CauseDied {
				t.Fatalf("after its deaths ran out the %s is %s with cause %q and pending cause %q, want %s for its deaths",
					tc.role, got.State, got.FailureCause, got.PendingCause, tc.ended)
			}
			if got := machine.Claim(); got.LastDeathCause != death || got.ArchitectExitStreak != 0 {
				t.Fatalf("after its deaths the %s keeps the death %q and the exit streak %d, want %q and no streak",
					tc.role, got.LastDeathCause, got.ArchitectExitStreak, death)
			}

			told := plainCauseNotices(t, pool)
			if len(tc.want) > 0 {
				testwait.Eventually(t, "the failure's notices to be written", func() bool {
					told = plainCauseNotices(t, pool)
					return len(told) >= len(tc.want)
				})
			}
			if len(told) != len(tc.want) {
				t.Fatalf("the failure wrote %+v, want the notices %+v", told, tc.want)
			}
			for i, want := range tc.want {
				got := told[i]
				if got.outbox != want.outbox || got.kind != want.kind {
					t.Errorf("notice %d is a %s %s, want a %s %s", i, got.outbox, got.kind, want.outbox, want.kind)
					continue
				}
				if got.failure == nil || got.failure.Death != death {
					t.Errorf("the %s %s carries the failure %+v, want failure.death %q", got.outbox, got.kind, got.failure, death)
				}
			}
		})
	}
}

func TestInfrastructureFailureStreakReachesTheLiveController(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issueA, issueB = "LEGION-208", "LEGION-209"
	const role = claim.RoleImplementer
	for _, key := range []string{issueA, issueB} {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Project: "LEGION", Tree: key,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Title: "Infrastructure refusal", Phase: phase.Implementing, Status: "in_progress", Rank: "U"})
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	st := outboxTreeStore(t, pool, issueA, issueB)
	onTheClaimsStore(sup, st, false)
	clock := &heldClock{at: fleetStart}
	sup.deps.Clock, rt.Now = clock, clock.Now
	sup.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return true, nil }
	sup.deps.TaskProcessHeld = func(context.Context, supervise.Claim) (bool, error) { return true, nil }
	worker := func(key string) *supervise.Machine {
		t.Helper()
		token := mustClaimToken(t, key, role)
		m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
			Token: token, Project: "legion", Tree: key, Issue: key, Role: role, State: supervise.StateQueued,
		})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	a, b := worker(issueA), worker(issueB)
	start := func(m *supervise.Machine, refusal error) {
		t.Helper()
		rt.OnSpawn = func(context.Context) error { return refusal }
		rt.OnResume = rt.OnSpawn
		err := m.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, nil)
		if (err == nil) != (refusal == nil) {
			t.Fatalf("%s: start returned %v with runtime refusal %v", m.Claim().Token, err, refusal)
		}
	}
	wantFailure := func(m *supervise.Machine, code string) bool {
		t.Helper()
		got, found, err := st.ReadClaim(ctx, m.Claim().Token)
		if err != nil {
			t.Fatal(err)
		}
		return found && got.State == supervise.StateQueued && got.Budgets == (supervise.Budgets{}) &&
			got.InfrastructureFailure != nil && got.InfrastructureFailure.Code == code
	}
	deadline := func(m *supervise.Machine) {
		t.Helper()
		c := m.Claim()
		loc := podUpdateLocator(c.Token, c.Issue, "registration-pod-"+c.Issue)
		loc.Sandbox.Generation = c.Generation + 1
		loc.Incarnation = runtime.SandboxIncarnation(loc.Sandbox.PodUID, loc.Sandbox.Generation)
		rt.ScriptSpawn(fake.SpawnResult{Locator: *loc})
		start(m, nil)
		clock.advance(2 * time.Second)
		if n := clock.fireKind(supervise.TimerRegistration); n != 1 {
			t.Fatalf("registration timers fired: %d, want one", n)
		}
		testwait.Eventually(t, "the uncharged registration timeout in PostgreSQL", func() bool {
			return wantFailure(m, "RegistrationTimeout")
		})
	}
	pending := func(want int) {
		t.Helper()
		var n int
		err := pool.QueryRow(ctx, `select count(*) from outbox where kind = $1 and payload->>'kind' = $2`,
			record.OutboxKindControllerNotice, record.InfrastructureFailuresNotice).Scan(&n)
		if err != nil || n != want {
			t.Fatalf("held controller notices: %d, %v; want %d", n, err, want)
		}
	}
	unscheduled := &fault.Error{Boundary: fault.KubernetesBoundary, Op: fault.LaunchWorker, Class: fault.Transient,
		Code: "Unschedulable", Err: errors.New("the pod has no room to schedule")}
	unavailable := apierrors.NewServiceUnavailable("the API server is not ready")
	for i, m := range []*supervise.Machine{a, b} {
		start(m, unscheduled)
		if !wantFailure(m, "Unschedulable") {
			t.Fatalf("%s's placement refusal was not saved without a retry charge", m.Claim().Token)
		}
		deadline(m)
		pending(0)
		start(m, unavailable)
		if !wantFailure(m, "ServiceUnavailable") {
			t.Fatalf("%s's Kubernetes refusal was not saved without a retry charge", m.Claim().Token)
		}
		pending(i)
	}
	start(a, unavailable)
	pending(1)

	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	const controllerSession = "ses_infrastructure_controller"
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", controllerSession)
	listener.answer(controllerSession, notify.StateLive)
	runner := &outbox{pool: pool, project: "legion", dispatchProject: "LEGION", records: records, log: quietLogger(),
		notices: notify.New(server.URL, ""), now: func() time.Time { return clock.Now().Add(time.Hour) },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	sent := listener.publishes()
	if len(sent) != 1 || sent[0].Topic != controllerRoleTopic || sent[0].DedupeKey == "" || sent[0].Payload == nil {
		t.Fatalf("controller received %+v, want only the held sixth-failure notice", sent)
	}
	var published struct{ Reason string }
	if err := json.Unmarshal([]byte(*sent[0].Payload), &published); err != nil ||
		!strings.Contains(published.Reason, "kubernetes, transient, ServiceUnavailable, launch_refused") {
		t.Fatalf("controller received reason %q (%v), want the failed boundary, class, code and cause", published.Reason, err)
	}

	start(b, nil)
	started := b.Claim()
	sup.deps.Conns.(*fake.Conns).Register(started.Token, fake.NewConn())
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: started.Token, Generation: started.Generation},
		supervise.RequestRegister{Claim: started.Token, Generation: started.Generation, Session: "ses_worker", SessionFile: "/sessions/worker.jsonl", CapabilityHash: []byte("capability")},
		supervise.RequestReady{Claim: started.Token, Generation: started.Generation, Session: "ses_worker"},
	} {
		if err := b.Handle(ctx, ev); err != nil {
			t.Fatalf("complete the successful launch: %T: %v", ev, err)
		}
	}
	for range 2 {
		start(a, unavailable)
		pending(0)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(listener.publishes()); got != 1 {
		t.Fatalf("the controller received %d notices; two failures after a successful launch send none", got)
	}
}

func plainCauseNotices(t *testing.T, pool *store.Pool) []toldNotice {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select id, kind, issue, payload from outbox where kind in ($1, $2) order by id",
		string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	defer rows.Close()
	var told []toldNotice
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a notice row: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode notice row %d: %v", row.ID, err)
		}
		var notice record.Notice
		switch p := payload.(type) {
		case record.Notice:
			notice = p
		case record.ControllerNotice:
			notice = record.Notice(p)
		default:
			t.Fatalf("notice row %d decodes as %T", row.ID, payload)
		}
		if notice.Kind == "held" || notice.Kind == "worker-died" {
			told = append(told, toldNotice{outbox: string(row.Kind), kind: string(notice.Kind), failure: notice.Failure})
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	return told
}

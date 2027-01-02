package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type answeredSendsRig struct {
	t    *testing.T
	s    *supervision
	mu   sync.Mutex
	rows map[string][]record.OutboxPayload
}

func newAnsweredSendsRig(t *testing.T) *answeredSendsRig {
	t.Helper()
	rig := &answeredSendsRig{t: t, rows: map[string][]record.OutboxPayload{}}
	rig.s = &supervision{
		cfg: config.Config{Project: "legion"}, log: quietLogger(),
		plan: plan{clock: stillClock{}, enqueue: func(_ context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.rows[issue] = append(rig.rows[issue], payloads...)
			return true, nil
		}},
		refreshGate: supervise.NewRefreshGate(0),
	}
	return rig
}

func (r *answeredSendsRig) claim(role claim.Role, issue string) supervise.Claim {
	r.t.Helper()
	project, err := claim.ProjectToken("legion")
	if err != nil {
		r.t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: role,
		Generation: 1, State: supervise.StateQueued}
}

func (r *answeredSendsRig) written(issue string) []record.OutboxPayload {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.rows[issue])
}

func TestATaskThatKeepsFailingWithAnAnswerIsToldAsAWorkerStalledNotice(t *testing.T) {
	t.Parallel()
	rig := newAnsweredSendsRig(t)
	c := rig.claim(claim.RoleImplementer, "LEGION-219")
	const reason = "The implementer claim did not get its task: 3 sends of this task have failed with an answer since it was queued."

	told, err := rig.s.promptAnswersReached(context.Background(), c, reason)
	if err != nil || !told {
		t.Fatalf("promptAnswersReached = %t, %v; want the notice told", told, err)
	}

	rows := rig.written("LEGION-219")
	if len(rows) != 1 {
		t.Fatalf("rows = %+v, want the one notice for the issue's architect", rows)
	}
	if n, ok := rows[0].(record.Notice); !ok || n.Kind != "worker-stalled" || n.Role != claim.RoleImplementer || n.Reason != reason {
		t.Fatalf("row = %+v, want a worker-stalled notice of the implementer carrying the machine's reason", rows[0])
	}
}

func TestTheDaemonsSupervisionTellsTheArchitectOfAnsweredSends(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, isolatedOutboxPool(t).Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	cfg := config.Config{Project: "T" + randomSuffix(t)[:9], StateDir: shortTempDir(t), Runtime: config.Runtime{Name: "tmux"},
		WorkerRPCTimeout: 5 * time.Second}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := strings.ToUpper(cfg.Project) + "-219"
	token, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	rows := map[string][]record.OutboxPayload{}
	var refuse error
	s, err := openSupervision(ctx, cfg, quietLogger(), plan{
		project: project, stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket),
		newRuntime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, release: &projectRelease{},
		enqueue: func(_ context.Context, key string, payloads ...record.OutboxPayload) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			if refuse != nil {
				return false, refuse
			}
			rows[key] = append(rows[key], payloads...)
			return true, nil
		},
	}, st, nil, nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		t.Fatalf("openSupervision: %v", err)
	}
	t.Cleanup(s.stop)

	answered := s.supervisor.deps.PromptAnswersReached
	if answered == nil {
		t.Fatalf("openSupervision leaves the machines' Deps.PromptAnswersReached nil: a pending task whose sends keep failing with an answer is told to nobody")
	}
	implementer := supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateQueued}
	d := supervise.Delivery{ID: "outbox:7", Task: "Implement " + issue + ".", Generation: 1, QueuedAt: time.Now().UTC(), AnsweredFailures: 3}
	if _, err := st.PutClaim(ctx, implementer); err != nil {
		t.Fatalf("put the claim: %v", err)
	}
	if err := st.PutDelivery(ctx, token, d); err != nil {
		t.Fatalf("put its pending task: %v", err)
	}
	storedTold := func() bool {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found || c.Pending == nil || c.Pending.ID != d.ID {
			t.Fatalf("read the claim = %+v, %t, %v; want it holding %s", c, found, err, d.ID)
		}
		return c.Pending.AnsweredTold
	}
	written := func() []record.OutboxPayload {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(rows[issue])
	}
	const reason = "The implementer claim did not get its task: 3 sends of this task have failed with an answer since it was queued."
	told := false
	tell := func() (bool, error) {
		return s.supervisor.deps.Store.TellAnsweredFailures(ctx, token, d, func(ctx context.Context) error {
			var err error
			told, err = answered(ctx, implementer, reason)
			return err
		})
	}

	refused := errors.New("the notice row was refused")
	mu.Lock()
	refuse = refused
	mu.Unlock()
	if marked, err := tell(); !errors.Is(err, refused) || marked {
		t.Fatalf("the tell over a refused notice row = %t, %v; want the refusal", marked, err)
	}
	if storedTold() {
		t.Fatal("the delivery is marked told though its notice row was refused: the notice would never be told again")
	}
	mu.Lock()
	refuse = nil
	mu.Unlock()

	for i := range 3 {
		told = false
		if marked, err := tell(); err != nil || marked != (i == 0) || told != (i == 0) {
			t.Fatalf("tell %d = marked %t, told %t, %v; want the first marked and told and none after it", i+1, marked, told, err)
		}
	}
	got := written()
	if len(got) != 1 {
		t.Fatalf("rows on %s = %+v, want exactly one notice for the life of the task", issue, got)
	}
	if n, ok := got[0].(record.Notice); !ok || n.Kind != stallBackstopNotice || n.Role != claim.RoleImplementer || n.Reason != reason {
		t.Fatalf("row = %+v, want a %s notice of the implementer carrying the machine's reason", got[0], stallBackstopNotice)
	}
	if !storedTold() {
		t.Fatal("the delivery is not marked told after its notice row was written")
	}
}

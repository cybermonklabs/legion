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

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	_ = rig.claim(claim.RoleImplementer, "LEGION-219")
	const reason = "The implementer claim did not get its task: 3 sends of this task have failed with an answer since it was queued."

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
	}, st, nil, nil, appauth.RoleApps{}, nil, nil, 0, nil)
	if err != nil {
		t.Fatalf("openSupervision: %v", err)
	}
	t.Cleanup(s.stop)

	implementer := supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateQueued}
	if _, err := st.PutClaim(ctx, implementer); err != nil {
		t.Fatalf("put the claim: %v", err)
	}
	written := func() []record.OutboxPayload {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(rows[issue])
	}
	const reason = "The implementer claim did not get its task: 3 sends of this task have failed with an answer since it was queued."

	refused := errors.New("the notice row was refused")
	mu.Lock()
	refuse = refused
	mu.Unlock()
	mu.Lock()
	refuse = nil
	mu.Unlock()

	for i := range 3 {
		told = false
	}
	got := written()
	if len(got) != 1 {
		t.Fatalf("rows on %s = %+v, want exactly one notice for the life of the task", issue, got)
	}
	if n, ok := got[0].(record.Notice); !ok || n.Role != claim.RoleImplementer || n.Reason != reason {
		t.Fatalf("row = %+v, want a notice of the implementer carrying the machine's reason", got[0])
	}
}

package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/sandboxmove"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const actorMoveKey = "runtime.actors.move_from"

// actorMoveSweepPause is how long the background sweep of the old Sandboxes waits before it tries
// again after a sweep left one standing.
const actorMoveSweepPause = 5 * time.Minute

// readActorMove reads the old cluster of a project that moves onto actors from the Agent Sandbox
// runtime, runtime.actors.move_from: nil for a block that names none.
func readActorMove(cfg config.Config, block *config.Actors) (*sandboxmove.Kubernetes, error) {
	from := block.MoveFrom
	if from == nil {
		return nil, nil
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", actorMoveKey, err)
	}
	rc, _, err := restConfigOf(from.Kubeconfig, from.Context, actorMoveKey)
	if err != nil {
		return nil, err
	}
	core, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("%s: the client of the old cluster: %w", actorMoveKey, err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("%s: the client of the old cluster: %w", actorMoveKey, err)
	}
	placement := sandboxmove.CopyPlacement{NodeSelector: maps.Clone(from.CopyPlacement.NodeSelector)}
	for _, t := range from.CopyPlacement.Tolerations {
		placement.Tolerations = append(placement.Tolerations, corev1.Toleration{
			Key: t.Key, Operator: corev1.TolerationOperator(t.Operator), Value: t.Value, Effect: corev1.TaintEffect(t.Effect),
		})
	}
	cluster := &sandboxmove.Kubernetes{
		Project: project, Namespace: from.Namespace, Config: rc, Core: core.CoreV1(), Dynamic: dyn,
		Image: from.CopyImage, Placement: placement,
	}
	if err := cluster.Check(); err != nil {
		return nil, fmt.Errorf("%s: %w", actorMoveKey, err)
	}
	return cluster, nil
}

// refuseUnfinishedMove refuses the boot of an actor runtime with no move_from while a move record
// of the project is unfinished: the old Sandbox it names would stand with no daemon to move it.
func refuseUnfinishedMove(ctx context.Context, st *store.Store, project string, block *config.Actors) error {
	if block.MoveFrom != nil {
		return nil
	}
	unfinished, err := st.HasUnfinishedSandboxMove(ctx, project)
	if err != nil {
		return fmt.Errorf("read whether a move off the Agent Sandbox runtime is unfinished: %w", err)
	}
	if unfinished {
		return fmt.Errorf("a move of project %s off the Agent Sandbox runtime is unfinished, and %s names no old cluster: set it again until `legion project move` lists no Sandbox and no unfinished move",
			project, actorMoveKey)
	}
	return nil
}

// actorMove is the actor runtime's MoveIn over the move of the project's old Sandboxes. It keeps
// the issues whose move it finished, or that had no old Sandbox, so that their next starts read
// neither the store nor the old cluster again.
type actorMove struct {
	mover      *sandboxmove.Mover
	store      *store.Store
	controller claim.Token
	dsnFile    string
	log        *slog.Logger

	mu   sync.Mutex
	done map[string]bool // "" is the controller
}

var _ actors.MoveIn = (*actorMove)(nil)

// newActorMove is the move over cluster, the old cluster of runtime.actors.move_from. tokens push a
// rescue with the implement App's token, as an issue's workspace provision clones with it.
func newActorMove(cfg config.Config, cluster *sandboxmove.Kubernetes, st *store.Store, tokens actors.ProvisionTokens, log *slog.Logger) (*actorMove, error) {
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		return nil, err
	}
	work := sandboxmove.GitSaver{TempDir: cfg.Runtime.Actors.MoveFrom.WorkDir, CAFile: cfg.GitOrigin.CAFile}
	if !cfg.GitOrigin.IsZero() {
		origin := cfg.GitOrigin
		work.Remote = func(repository string) string {
			repo, err := ghrepo.Parse("the copy's repository", repository)
			if err != nil {
				return repository
			}
			return origin.URL(repo)
		}
	}
	if tokens != nil {
		work.Token = func(ctx context.Context, repository string) (string, error) {
			repo, err := ghrepo.Parse("the copy's repository", repository)
			if err != nil {
				return "", err
			}
			return tokens.Token(ctx, repo)
		}
	}
	return &actorMove{
		mover: &sandboxmove.Mover{
			Project: cfg.Project, Store: sandboxmove.Records{Store: st}, Cluster: cluster, Work: work, Log: log,
			TempDir: cfg.Runtime.Actors.MoveFrom.WorkDir,
		},
		store: st, controller: claim.ControllerToken(project), dsnFile: cfg.Runtime.Actors.DaemonDSNFile, log: log,
		done: map[string]bool{},
	}, nil
}

func (a *actorMove) finished(key string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.done[key]
}

// settle keeps key done when its move finished or it had no old Sandbox, and answers the error that
// holds its start otherwise.
func (a *actorMove) settle(key string, rec sandboxmove.Record, err error) error {
	switch {
	case errors.Is(err, sandboxmove.ErrNoSandbox):
	case err != nil:
		return err
	case rec.Phase != sandboxmove.PhaseDeleted:
		return fmt.Errorf("the move of the old Sandbox %s stands at %s: %s", rec.Sandbox, rec.Phase, rec.Held)
	}
	a.mu.Lock()
	a.done[key] = true
	a.mu.Unlock()
	return nil
}

func (a *actorMove) Issue(ctx context.Context, issue string) error {
	if a.finished(issue) {
		return nil
	}
	rec, err := a.mover.Issue(ctx, issue)
	return a.settle(issue, rec, err)
}

func (a *actorMove) Controller(ctx context.Context, seed actors.Seeder) error {
	if a.finished("") {
		return nil
	}
	rec, err := a.mover.Controller(ctx, seed, a.controllerSession)
	return a.settle("", rec, err)
}

// controllerSession reads the controller's recorded session and whether the session store holds
// it: the controller actor continues that conversation, which its old disk does not hold.
func (a *actorMove) controllerSession(ctx context.Context) (string, bool, error) {
	c, found, err := a.store.ReadClaim(ctx, a.controller)
	if err != nil {
		return "", false, fmt.Errorf("read the controller's claim: %w", err)
	}
	if !found || c.Session == "" {
		return "", false, nil
	}
	conn, err := ompsessions.Connect(ctx, a.dsnFile)
	if err != nil {
		return c.Session, false, fmt.Errorf("open the session store: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	listed, err := ompsessions.List(ctx, conn)
	if err != nil {
		return c.Session, false, fmt.Errorf("list the session store: %w", err)
	}
	for _, session := range listed {
		d, ok, err := ompsessions.DescribeHead(ctx, conn, session.Path)
		if err != nil {
			return c.Session, false, fmt.Errorf("read the head of %s in the session store: %w", session.Path, err)
		}
		if ok && d.ID == c.Session {
			return c.Session, true, nil
		}
	}
	return c.Session, false, nil
}

// sweep moves every old Sandbox of the project but the controller's, and tries again after
// actorMoveSweepPause while one stands, until ctx ends.
func (a *actorMove) sweep(ctx context.Context) {
	for {
		records, err := a.mover.Sweep(ctx)
		standing := 0
		for _, rec := range records {
			if rec.Phase != sandboxmove.PhaseDeleted {
				standing++
			}
		}
		if err == nil && standing == 0 {
			a.log.Info("actor runtime: the sweep of the old Sandboxes left none but the controller's", "moved", len(records))
			return
		}
		a.log.Warn("actor runtime: the sweep of the old Sandboxes left some standing; it tries again",
			"standing", standing, "error", err, "retryAfter", actorMoveSweepPause)
		select {
		case <-ctx.Done():
			return
		case <-time.After(actorMoveSweepPause):
		}
	}
}

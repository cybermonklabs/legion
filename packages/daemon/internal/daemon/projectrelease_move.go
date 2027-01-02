package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/sandboxmove"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// releaseMove holds the move of the project off the Agent Sandbox runtime that this boot runs, in
// either of the project's two boots onto actors. Under the Sandbox runtime it is the move that
// `legion project release --move` runs: after the release stopped an issue pod's claims, and
// before it deletes the pod, the move saves the issue's work by a push or a rescue, with tar in the
// running pod, so an issue whose only disk goes with its pod loses nothing. Under the actor runtime
// with runtime.actors.move_from it is that runtime's move. Each step is a sandbox_moves record,
// which `legion project move` reads in either boot.
type releaseMove struct {
	mu    sync.Mutex
	mover *sandboxmove.Mover
	err   error
	// releases says the move is boot A's, which a release runs: under the actor runtime the move
	// runs before each first start in an actor, and a release moves nothing.
	releases bool
}

// set holds the actor runtime's move, which a release does not run.
func (m *releaseMove) set(mover *sandboxmove.Mover, err error) {
	m.hold(mover, err, false)
}

// setRelease holds the Sandbox runtime's move, which `legion project release --move` runs.
func (m *releaseMove) setRelease(mover *sandboxmove.Mover, err error) {
	m.hold(mover, err, true)
}

func (m *releaseMove) hold(mover *sandboxmove.Mover, err error, releases bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mover, m.err, m.releases = mover, err, releases
}

// current answers the move, nil when this boot runs none, or why it could not build one.
func (m *releaseMove) current() (*sandboxmove.Mover, error) {
	if m == nil {
		return nil, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.mover, m.err
}

// get answers the move for a release, or why this daemon cannot run one.
func (m *releaseMove) get() (*sandboxmove.Mover, error) {
	if m == nil {
		return nil, api.ErrProjectReleaseCannotMove
	}
	m.mu.Lock()
	mover, err, releases := m.mover, m.err, m.releases
	m.mu.Unlock()
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %v", api.ErrProjectReleaseCannotMove, err)
	case mover == nil:
		return nil, api.ErrProjectReleaseCannotMove
	case !releases:
		return nil, fmt.Errorf("%w: this daemon runs the actor runtime, which moves each old Sandbox before its first start in an actor", api.ErrProjectReleaseCannotMove)
	}
	return mover, nil
}

// ReadMove reads the project's move for `GET /legion/v1/operator/project/move`.
func (m *releaseMove) ReadMove(ctx context.Context) (api.ProjectMoveResponse, error) {
	mover, err := m.current()
	switch {
	case err != nil:
		return api.ProjectMoveResponse{}, fmt.Errorf("%w: it could not build its move: %v", api.ErrNoProjectMove, err)
	case mover == nil:
		return api.ProjectMoveResponse{}, api.ErrNoProjectMove
	}
	reading, err := mover.Read(ctx)
	if err != nil {
		return api.ProjectMoveResponse{}, err
	}
	return projectMoveView(reading)
}

// projectMoveView is the reading as the read route answers it.
func projectMoveView(reading sandboxmove.Reading) (api.ProjectMoveResponse, error) {
	view := api.ProjectMoveResponse{Records: []api.ProjectMoveRecord{}, Listed: []api.ProjectMoveSandbox{},
		Faults: reading.Faults(), Depends: reading.Depends()}
	if view.Faults == nil {
		view.Faults = []string{}
	}
	if view.Depends == nil {
		view.Depends = []string{}
	}
	for _, s := range reading.Listed {
		view.Listed = append(view.Listed, api.ProjectMoveSandbox{Name: s.Name, UID: s.UID, Kind: string(s.Kind), Issue: s.Issue})
	}
	for _, rec := range reading.Records {
		raw, err := json.Marshal(rec)
		if err != nil {
			return api.ProjectMoveResponse{}, err
		}
		line := api.ProjectMoveRecord{
			ProjectMoveSandbox: api.ProjectMoveSandbox{Name: rec.Sandbox, UID: rec.SandboxUID, Kind: string(rec.Kind), Issue: rec.Issue},
			Phase:              string(rec.Phase), Held: rec.Held, Record: raw,
		}
		if rec.Work != nil {
			line.Outcome = rec.Work.Outcome
		}
		if rec.Conversation != nil {
			line.Session = rec.Conversation.Session
		}
		view.Records = append(view.Records, line)
	}
	return view, nil
}

// newReleaseMover is the move over the daemon's own cluster, in place: the release stopped each
// pod's claims, so the move suspends nothing and tars the disk in the running pod. tokens push a
// rescue with the implement App's token, as the runtime's workspace provision clones with it.
func newReleaseMover(cfg config.Config, rc *rest.Config, opts sandbox.Options, st *store.Store, log *slog.Logger) (*sandboxmove.Mover, error) {
	core, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("the client of the daemon's cluster: %w", err)
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("the client of the daemon's cluster: %w", err)
	}
	cluster := &sandboxmove.Kubernetes{Project: opts.Project, Namespace: opts.Namespace, Config: rc, Core: core.CoreV1(), Dynamic: dyn, InPlace: true}
	if err := cluster.Check(); err != nil {
		return nil, err
	}
	work := sandboxmove.GitSaver{CAFile: cfg.GitOrigin.CAFile}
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
	if tokens := opts.Tokens; tokens != nil {
		work.Token = func(ctx context.Context, repository string) (string, error) {
			repo, err := ghrepo.Parse("the copy's repository", repository)
			if err != nil {
				return "", err
			}
			return tokens.Token(ctx, repo)
		}
	}
	return &sandboxmove.Mover{Project: opts.DispatchProject, Store: sandboxmove.Records{Store: st}, Cluster: cluster, Work: work, Log: log}, nil
}

// saveForMove saves the issue pod's work before the release deletes the pod. It answers the move's
// record, and why the release must leave the pod when the work is not saved or a saved report on
// its disk has no answer: only the pod's launcher can send that report.
func (r *projectReleaser) saveForMove(ctx context.Context, pod *releasePod) (sandboxmove.Record, string) {
	mover, err := r.move.get()
	if err != nil {
		return sandboxmove.Record{}, "its work could not be saved before its delete: " + err.Error()
	}
	rec, err := mover.SaveIssue(ctx, pod.sandbox.Issue)
	switch {
	case errors.Is(err, sandboxmove.ErrNoSandbox):
		return rec, "the move lists no Sandbox of its issue, so its work could not be saved before its delete"
	case err != nil:
		return rec, "its work could not be saved before its delete: " + err.Error()
	case rec.Phase != sandboxmove.PhaseSaved:
		return rec, fmt.Sprintf("its move stands at %s: %s", rec.Phase, rec.Held)
	}
	var unanswered []string
	for _, report := range rec.Reports {
		if !report.Answered {
			unanswered = append(unanswered, strings.TrimPrefix(report.Slot+"/"+report.Key, "/"))
		}
	}
	if len(unanswered) > 0 {
		return rec, "its work is saved, and its disk holds saved reports with no answer from Dispatch (" + strings.Join(unanswered, ", ") +
			"), which only its launcher can send: the release leaves it; run the release again once they are sent"
	}
	return rec, ""
}

// movedWords says what the move did with the issue's work, for the release's line of the pod.
func movedWords(rec sandboxmove.Record) string {
	if rec.Work == nil {
		return ""
	}
	switch rec.Work.Outcome {
	case sandboxmove.OutcomePushed:
		return "the move pushed its unpushed work to GitHub before the delete"
	case sandboxmove.OutcomeRescued:
		return "the move rescued its unpushed work to a branch on GitHub before the delete"
	case sandboxmove.OutcomeNothing:
		return "the move found no work that GitHub lacked"
	case sandboxmove.OutcomeNoDisk:
		return "the move found no disk to save"
	}
	return "the move recorded " + rec.Work.Outcome
}

// recordMovedDelete records the release's delete of the pod in the move's record.
func (r *projectReleaser) recordMovedDelete(ctx context.Context, run *releaseRun, pod *releasePod, rec sandboxmove.Record) {
	mover, err := r.move.get()
	if err == nil {
		_, err = mover.Deleted(ctx, rec)
	}
	if err != nil {
		r.log.Warn("project release: could not record the delete of a saved pod in its move record; `legion project move` reads it as a delete with no record",
			"release", run.id, "sandbox", pod.sandbox.Name, "error", err)
	}
}

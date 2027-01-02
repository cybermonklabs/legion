package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var _ = convertedStep{order: 95, name: "a_project_release_in_its_own_project_passes_its_bound", prepare: boundReleasePrepare, run: boundReleaseStep}.add()

const boundReleaseCameLine = "project release: the bound came while a role of the pod was in a turn or reported background work; the release stops the pod's roles, which cuts any turn"

var boundReleaseRuntimes sync.Map

func boundReleasePrepare(o *convertedOptions) {
	var mu sync.Mutex
	var seen []string
	ours := func(project string) bool {
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(seen, project) {
			seen = append(seen, project)
		}
		return len(seen) > 2 && seen[2] == project
	}
	o.wrapping(func(project string, inner runtime.Runtime) runtime.Runtime {
		if !ours(project) {
			return inner
		}
		program, ok := inner.(agentProgramRuntime)
		if !ok {
			program = agentProgramRuntime{Runtime: inner}
		}
		wrapped := &boundReleaseRuntime{agentProgramRuntime: program}
		boundReleaseRuntimes.Store(project, wrapped)
		return wrapped
	})
}

type boundReleaseRuntime struct {
	agentProgramRuntime
	mu        sync.Mutex
	sandboxes []runtime.ProjectSandbox
	suspended []string
}

func (r *boundReleaseRuntime) holdPod(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sandboxes = []runtime.ProjectSandbox{{Name: "legion-" + strings.ToLower(issue), Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue,
		PodUID: "pod-release-" + strings.ToLower(issue), ConfiguredImage: true}}
}

func (r *boundReleaseRuntime) suspendedIssues() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.suspended)
}

func (r *boundReleaseRuntime) ProjectSandboxes(context.Context) ([]runtime.ProjectSandbox, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sandboxes), nil
}

func (r *boundReleaseRuntime) ProjectSandboxesFromAPI(ctx context.Context) ([]runtime.ProjectSandbox, error) {
	return r.ProjectSandboxes(ctx)
}

func (r *boundReleaseRuntime) DeleteProjectSandbox(_ context.Context, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sandboxes = slices.DeleteFunc(r.sandboxes, func(s runtime.ProjectSandbox) bool { return s.Name == name })
	return nil
}

func (r *boundReleaseRuntime) ReleaseProjectController(context.Context, claim.Token) error {
	return nil
}

func (r *boundReleaseRuntime) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	authorized, err := authorize(ctx)
	if err != nil || !authorized {
		return err
	}
	read := func(context.Context, runtime.RecordedAct) (runtime.ActState, error) {
		var state runtime.ActState
		return state, errors.New("the pod records no act")
	}
	for _, s := range settle {
		if err := s(ctx, read); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.suspended = append(r.suspended, issue)
	r.sandboxes = slices.DeleteFunc(r.sandboxes, func(s runtime.ProjectSandbox) bool { return s.Issue == issue })
	return nil
}

func boundReleaseStep(s *convertedFeeds, t *testing.T) {
	c := s.project(s.a.options, s.a)
	held, ok := boundReleaseRuntimes.Load(c.name)
	if !ok {
		t.Fatalf("the daemon of %s runs on no runtime of this step", c.name)
	}
	rt := held.(*boundReleaseRuntime)
	c.tellController()
	key, _ := c.admitTeam("Release the idle pods")
	c.rig.ready(key)
	architect := c.rig.architects[key]
	if status, body := c.rig.d.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: architect.launch.Claim, SessionID: architect.session, Secret: architect.secret,
		Activity: claim.SessionActivity{At: time.Now().UTC(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}}},
	}, false); status/100 != 2 {
		t.Fatalf("report the background work of the architect of %s = %d %s", key, status, body)
	}
	rt.holdPod(key)

	q := &quietCheck{s: s, p: c}
	q.begin(t)
	var started api.ProjectReleaseResponse
	status, body := c.rig.d.request(http.MethodPost, api.ProjectReleaseRoute, api.ProjectReleaseRequest{Bound: "200ms"}, true)
	if status/100 != 2 {
		t.Fatalf("start the project release of %s = %d %s", c.name, status, body)
	}
	if err := json.Unmarshal(body, &started); err != nil {
		t.Fatalf("read the started release of %s: %v: %s", c.name, err, body)
	}
	testwait.Eventually(t, "the release of "+c.name+" to pass its bound while the pod of "+key+" is held", func() bool {
		return q.logged(boundReleaseCameLine, "legion-"+strings.ToLower(key))
	})
	var finished api.ProjectReleaseResponse
	testwait.Eventually(t, "the release of "+c.name+" to finish", func() bool {
		status, body := c.rig.d.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
		if status != http.StatusOK {
			return false
		}
		return json.Unmarshal(body, &finished) == nil && finished.FinishedAt != nil
	})
	if i := slices.IndexFunc(finished.Result.Sandboxes, func(line api.ReleasedSandbox) bool { return line.Issue == key }); i < 0 ||
		finished.Result.Sandboxes[i].Outcome != api.ReleaseDeleted || !slices.Contains(rt.suspendedIssues(), key) {
		t.Fatalf("the release %d of %s ended with sandboxes %+v and suspended %v, want the pod of %s deleted",
			started.ID, c.name, finished.Result.Sandboxes, rt.suspendedIssues(), key)
	}
	var queued []string
	if err := c.rig.pool.QueryRow(t.Context(), `select coalesce(array_agg(payload->>'kind' order by id), '{}') from outbox where kind = $1 and project = $2 and created_at >= $3`,
		string(record.OutboxKindControllerNotice), c.name, started.StartedAt).Scan(&queued); err != nil {
		t.Fatalf("read the controller notice rows of %s: %v", c.name, err)
	}
	if len(queued) != 0 {
		t.Fatalf("after a project release past its bound the controller of %s has the daemon notices %q queued for it, want none", c.name, queued)
	}
	q.quiet("a project release past its bound")
}

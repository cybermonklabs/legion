package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func withKeptPods(issues ...string) rigOption {
	return withOptions(func(o *Options) { o.KeptPods = issues })
}

func TestAPodAnEarlierDaemonLeftStaysThroughEveryActWhileItsIssueIsKept(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	for what, act := range map[string]func(*rig) error{
		"the sweep at a start, with the tree closed": func(g *rig) error {
			g.store.close(testTree)
			return g.r.ReconcileOrphans(g.ctx, nil, 0)
		},
		"the cleanup of its tree": func(g *rig) error { return g.r.CleanupTree(g.ctx, testTree) },
		"the close of its issue": func(g *rig) error {
			return g.r.SuspendIssue(g.ctx, testTree, testTree, authorized)
		},
		"the close that an earlier daemon had begun": func(g *rig) error {
			receipt := runtime.IssueSuspensionReceipt{Key: "7/1", SandboxUID: sandboxUID, SandboxGeneration: g.sandbox(name).Generation, Reauthorize: authorized}
			_, err := g.r.SuspendIssueWithReceipt(g.ctx, testTree, testTree, receipt, authorized)
			return err
		},
		"the replacement of an update round": func(g *rig) error {
			return g.r.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue)
		},
		"a request to delete the pod": func(g *rig) error {
			_, err := g.r.DeleteIssuePod(g.ctx, testTree, "the controller asked")
			return err
		},
		"the end of a pod whose launcher froze": func(g *rig) error {
			g.freeze(name, recorded)
			g.eventually("the daemon to read the frozen pod", func() bool { return g.r.frozen(g.r.storedPod(name)) })
			return g.r.endPodThatIs(g.ctx, g.r.frozen, rolesLocator(workerToken, recorded))
		},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			after := func(t *testing.T, options ...rigOption) (stays bool, err error) {
				labels := claimLabels(claim.RoleTester)
				pod := podObject(name, recorded, sandboxUID, labels, runningStatus())
				g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), pod}, options...)
				err = act(g)
				s, left := g.sandbox(name), g.pod(name)
				return s != nil && s.UID == sandboxUID && s.mode() == modeRunning && left != nil && left.UID == recorded, err
			}
			if stays, err := after(t, withKeptPods("LEGION-7", testTree)); !stays || err != nil && !errors.Is(err, runtime.ErrPodKept) {
				t.Errorf("the pod of a kept issue stays: %t, with the answer %v; want it to stay as it is", stays, err)
			}
			if stays, err := after(t, withKeptPods("LEGION-7")); stays || err != nil {
				t.Errorf("control: the pod of an issue that is not kept stays: %t, with the answer %v; want it ended", stays, err)
			}
		})
	}
}

func TestAKeptIssueStartsNoAgentAndMakesNoPod(t *testing.T) {
	t.Parallel()
	logs := &logBuffer{}
	g := newRig(t, nil, withKeptPods(labelledChild), withLog(logs))
	g.issueLaunchers(workerToken)
	g.clearActions()
	for what, start := range map[string]func(context.Context, runtime.SpawnSpec) (runtime.Locator, error){
		"a start": g.r.Spawn,
		"a resume": func(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
			spec.ResumeSession = resumeSession
			return g.r.Resume(ctx, nil, spec)
		},
	} {
		if _, err := start(g.ctx, childSpec(t)); !errors.Is(err, runtime.ErrPodKept) || !errors.Is(err, runtime.ErrNoProcessStarted) {
			t.Errorf("%s of a kept issue's agent = %v, want it refused with no process started", what, err)
		}
	}
	if writes := g.writes(); len(writes) != 0 || g.sandbox(SandboxName(childToken)) != nil {
		t.Errorf("the refused starts wrote %v, want nothing", writes)
	}
	if said := logs.String(); !strings.Contains(said, "kept_pods names these issues") || !strings.Contains(said, labelledChild) {
		t.Errorf("the runtime's log says %q, want it to name the kept issues at its start", said)
	}
	if loc := g.spawn(workerSpec(t)); loc.Sandbox == nil || loc.Sandbox.PodUID == "" {
		t.Errorf("control: an agent of an issue that is not kept started at %+v, want it in its pod", loc)
	}
}

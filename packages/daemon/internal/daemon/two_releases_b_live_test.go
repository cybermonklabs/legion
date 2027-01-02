//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const twoReleasesContract = 435

const twoReleasesOwnLaunchRefusal = "refused before sending: the record names no completionPhase"

var twoReleasesSlug = regexp.MustCompile(`artifact slug ([a-z0-9-]+)`)

func twoReleasesB(r *twoReleasesRun) {
	t := r.t
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/two-releases.sh")
	l := newOwnerStepsClientLive(t, proof, 1, false)
	key := l.issues[0].key
	r.earlierOn(l)
	l.on(key)
	architect := l.worker(claim.RoleArchitect)
	r.pinEarlierContract(l, architect)

	l.check("earlier-state", func() {
		state := l.older(architect, "state", map[string]any{"issue": key, "project": l.cfg.Project}, nil)
		if state.OK {
			if err := olderStateNames(state.Answer, key, architect.session); err != nil {
				t.Fatalf("the earlier client's state read of %s: %v", key, err)
			}
		}
		r.record(twoReleasesOp{ID: "legion-state", Daemon: "B", Outcome: earlierOutcome(state), Detail: state.String()})
	})
	var plan string
	l.check("earlier-plan-publication", func() {
		plan = r.publish(l, architect, key, "plan.md", twoReleasesSignOffPlan(key))
		r.record(twoReleasesOp{ID: "dispatch-artifact", Daemon: "B", Outcome: "ok", Detail: "artifact " + plan})
	})
	l.check("earlier-plan-selection", func() {
		outcome := l.older(architect, "register_plan", map[string]any{"issue": key, "artifactId": plan, "version": 1}, nil)
		r.record(twoReleasesOp{ID: "legion-plans-register", Daemon: "B", Outcome: earlierOutcome(outcome), Detail: outcome.String()})
		if err := earlierPlanTaken(outcome, 1, "a", twoReleasesAcceptance); err != nil {
			t.Fatal(err)
		}
		view := readTypedPlan(t, l.reads, key)
		if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != plan || view.Plan.Version == nil || *view.Plan.Version != 1 {
			t.Fatalf("Dispatch selects %+v for %s after the earlier client's register_plan, want version 1 of %s", view.Plan, key, plan)
		}
		approveTypedPlan(l.tasksRig)
	})
	var worker attestationTask
	l.check("earlier-plan-launch", func() {
		worker = l.take("a", claim.RoleImplementer, issuePlacement, 0)
		r.observed(twoReleasesLaunch{Daemon: "B", Issue: key, Task: "a", Attempt: worker.start.Run, Launch: int(worker.start.Launch),
			Session: worker.worker.session, Confirmed: true})
	})
	l.check("earlier-handoff-complete", func() {
		body := ownerStepsReport(key, l.heads[key], "finished through the earlier client")
		done := l.older(worker.worker, "handoff_complete", map[string]any{"summary": "implemented", "report": body}, nil)
		outcome := earlierOutcome(done)
		if !done.OK && done.Status == 0 && strings.Contains(done.Message, "names no completionPhase for this claim") {
			outcome = twoReleasesOwnLaunchRefusal
		}
		r.record(twoReleasesOp{ID: "legion-handoff-complete-own-launch", Daemon: "B", Outcome: outcome, Detail: done.String()})
		if got := readTypedPlan(t, l.reads, key); typedPlanSlot(t, got, "a").Attempt != worker.start.Run {
			t.Fatalf("the earlier tool's refused completion moved task a off attempt %s: %+v", worker.start.Run, typedPlanSlot(t, got, "a"))
		}
	})
	l.check("earlier-signoff-task-plan", func() {
		r.earlierSignOffRefused(l, architect, worker)
	})
	var wait api.WaitView
	l.check("earlier-declare-wait", func() {
		wait = r.earlierWait(l, worker)
	})
	l.check("earlier-wait-news", func() {
		r.earlierNews(l, worker, wait)
	})
	l.check("earlier-backward-move", func() {
		r.earlierBackward(l, architect, worker)
	})
	l.check("earlier-claims-register", func() {
		registered := l.older(architect, "register", map[string]any{"bootToken": architect.bootToken, "sessionId": architect.session,
			"ompSessionFile": "/sessions/" + architect.session + ".jsonl", "agentId": architect.session, "pluginContract": twoReleasesContract}, nil)
		r.record(twoReleasesOp{ID: "legion-claims-register", Daemon: "B", Outcome: earlierOutcome(registered), Detail: registered.String()})
	})
}

func earlierOutcome(o clientOutcome) string {
	if o.OK {
		return "ok"
	}
	code := o.Code
	if code == "" {
		code = "-"
	}
	return fmt.Sprintf("%d %s", o.Status, code)
}

func (r *twoReleasesRun) earlierOn(l *ownerStepsClientLive) {
	t := r.t
	t.Helper()
	printed := l.run(r.client(), "bash", "scripts/daemon-contract.sh")
	contract, err := strconv.Atoi(printed)
	if err != nil || contract != twoReleasesContract {
		t.Fatalf("the earlier tree %s reports plugin contract %q, want %d (legion-v40.10.15, commit %s)", r.client(), printed, twoReleasesContract, twoReleasesCommit)
	}
	floor, current := api.DaemonAPIFloor(), api.DaemonAPIVersion()
	if contract < floor || contract >= current {
		t.Fatalf("the earlier plugin's contract %d is outside the daemon's window [%d, %d)", contract, floor, current)
	}
	l.oldTree, l.oldContract = r.client(), contract
	l.note("earlier release set at %s (plugin contract %d), daemon B contract %d (floor %d), Dispatch %s", twoReleasesCommit, contract, current, floor, l.dispatch.base)
}

func (r *twoReleasesRun) pinEarlierContract(l *ownerStepsClientLive, c *stepClaimant) {
	t := r.t
	t.Helper()
	l.d.stop()
	l.exec("update claims set plugin_contract = $1 where token = $2", twoReleasesContract, string(c.token))
	rebindHeldPorts(t, &l.cfg)
	l.boot()
	for _, held := range l.claims {
		held.reconnect()
	}
	if got := l.d.claim(c.token).PluginContract; got != twoReleasesContract {
		t.Fatalf("the %s claim records plugin contract %d after the restart, want %d", c.role, got, twoReleasesContract)
	}
}

func (r *twoReleasesRun) earlierCLI(l *ownerStepsClientLive, c *stepClaimant, args ...string) (string, error) {
	t := r.t
	t.Helper()
	ctx := testwait.Context(t)
	cmd := exec.CommandContext(ctx, r.bun, filepath.Join(r.client(), "packages/envoy-client/bin/dispatch.ts"))
	cmd.Args = append(cmd.Args, args...)
	cmd.WaitDelay = time.Second
	cmd.Dir = l.workspaces[c.issue]
	cmd.Env = append(slices.Clone(l.fixture.Env),
		"DISPATCH_URL="+l.dispatch.base, "DISPATCH_TOKEN="+l.dispatch.token, "DISPATCH_HOST=omp",
		"DISPATCH_SESSION_ID="+c.session, "DISPATCH_STATE_DIR="+filepath.Join(l.home, "earlier-dispatch-state"),
		"ENVOY_CONFIG_FILE="+filepath.Join(l.home, "envoy.json"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		return out, fmt.Errorf("the earlier CLI %s: %v; stderr %q", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

func (r *twoReleasesRun) publish(l *ownerStepsClientLive, c *stepClaimant, issue, name, markdown string) string {
	t := r.t
	t.Helper()
	out, err := r.earlierCLI(l, c, "artifact", "--issue", issue, "--name", name, "--content", markdown)
	if err != nil {
		t.Fatalf("publish %s on %s through the earlier CLI: %v; stdout %q", name, issue, err, out)
	}
	slug := twoReleasesSlug.FindStringSubmatch(out)
	if slug == nil {
		t.Fatalf("the earlier CLI's upload of %s on %s names no artifact slug: %q", name, issue, out)
	}
	var artifact struct {
		ID string `json:"id"`
	}
	l.person(http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/"+slug[1], nil, http.StatusOK, &artifact)
	id := artifact.ID
	if id == "" {
		t.Fatalf("Dispatch names no artifact id for %s's %s, which the earlier CLI uploaded: %q", issue, slug[1], out)
	}
	return id
}

func earlierPlanTaken(outcome clientOutcome, version int, tasks ...string) error {
	if !outcome.OK {
		return fmt.Errorf("the earlier client's register_plan %s, want 200 with the plan", outcome)
	}
	var answer struct {
		Plan struct {
			Version int      `json:"version"`
			Added   []string `json:"added"`
			Tasks   []struct {
				ID    string   `json:"id"`
				Steps []string `json:"steps"`
			} `json:"tasks"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(outcome.Answer, &answer); err != nil {
		return fmt.Errorf("decode the earlier client's register_plan answer %s: %w", outcome.Answer, err)
	}
	var ids []string
	for _, task := range answer.Plan.Tasks {
		ids = append(ids, task.ID)
	}
	if answer.Plan.Version != version || !slices.Equal(answer.Plan.Added, tasks) || !slices.Equal(ids, tasks) {
		return fmt.Errorf("the earlier client's register_plan answered %s, want version %d adding and holding tasks %v", outcome.Answer, version, tasks)
	}
	return nil
}

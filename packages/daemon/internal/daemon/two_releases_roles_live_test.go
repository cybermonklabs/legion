//go:build e2e

package daemon

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/notify"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const twoReleasesUnlistedModel = "other-model"

const twoReleasesProberText = "Probe the change the issue asks for."

const twoReleasesProberTask = ":::plan_task{#a role=\"prober\"}\n" + twoReleasesProberText + "\n:::\n"

const twoReleasesEarlierServerEnv = "LEGION_E2E_TWO_RELEASES_EARLIER_SERVER"

const twoReleasesEarlierServed = "two-releases earlier server: "

const twoReleasesEarlierProbe = "task-form-probe"

type twoReleasesEarlierBlock struct {
	ID         string            `json:"id"`
	Type       string            `json:"type"`
	Attributes map[string]string `json:"attributes"`
	Text       string            `json:"text"`
}

type twoReleasesEarlierFixture struct {
	Name   string                    `json:"name"`
	Blocks []twoReleasesEarlierBlock `json:"blocks"`
}

type twoReleasesEarlierClaim struct {
	Fixture  string `json:"fixture"`
	Issue    string `json:"issue"`
	Artifact string `json:"artifact"`
	Token    string `json:"token"`
	Session  string `json:"session"`
	Secret   string `json:"secret"`
	Tree     string `json:"tree"`
}

type twoReleasesEarlierServer struct {
	URL      string                    `json:"url"`
	Contract int                       `json:"contract"`
	Models   []string                  `json:"models"`
	Claims   []twoReleasesEarlierClaim `json:"claims"`
	release  string
}

type twoReleasesRoleFixture struct {
	name          string
	plan          string
	typ           string
	model         string
	reason        func(issue string) string
	earlier       []twoReleasesEarlierBlock
	earlierReason string
}

var twoReleasesEarlierProberSteps = twoReleasesEarlierBlock{ID: "a", Type: stepplan.TaskBlockType,
	Attributes: map[string]string{"steps": "implementer " + string(planProber)}, Text: deploymentTaskText}

var twoReleasesRoleFixtures = []twoReleasesRoleFixture{
	{
		name: "control-no-role-block", plan: twoReleasesProberTask,
		reason:        func(issue string) string { return fmt.Sprintf("task role %q is undefined for %s", planProber, issue) },
		earlier:       []twoReleasesEarlierBlock{twoReleasesEarlierProberSteps},
		earlierReason: "step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines.",
	},
	{
		name: "model-not-listed", typ: "testing", model: twoReleasesUnlistedModel,
		plan: ":::plan_role{#prober type=\"testing\" model=\"" + twoReleasesUnlistedModel + "\"}\n" + planProberPrompt + "\n:::\n\n" + twoReleasesProberTask,
		reason: func(string) string {
			return fmt.Sprintf("task role %q uses unavailable model %q", planProber, twoReleasesUnlistedModel)
		},
		earlier: []twoReleasesEarlierBlock{
			{ID: string(planProber), Type: stepplan.RoleBlockType, Attributes: map[string]string{"type": "testing", "model": twoReleasesUnlistedModel}, Text: planProberPrompt},
			twoReleasesEarlierProberSteps,
		},
		earlierReason: "step 2 of task a names the role prober, whose model other-model the deployment does not list; it lists prober-model.",
	},
}

func twoReleasesRoles(r *twoReleasesRun) {
	t := r.t
	fixtureenv.Live(t)
	models := []string{planProberModel}
	fixtures := []twoReleasesEarlierFixture{{Name: twoReleasesEarlierProbe, Blocks: []twoReleasesEarlierBlock{
		{ID: "a", Type: stepplan.TaskBlockType, Attributes: map[string]string{"role": string(planProber)}, Text: twoReleasesProberText},
	}}}
	for _, fixture := range twoReleasesRoleFixtures {
		fixtures = append(fixtures, twoReleasesEarlierFixture{Name: fixture.name, Blocks: fixture.earlier})
	}
	ready := r.startEarlierServer(fixtures, models)
	proof := newLiveProof(t, "scripts/e2e/two-releases.sh")
	proof.cfg.Models = models
	proof.cfg.LaunchFailureLimit = 1
	l := newOwnerStepsClientLive(t, proof, len(twoReleasesRoleFixtures), false)
	r.earlierOn(l)
	var architects []*stepClaimant
	for _, issue := range l.issues {
		l.on(issue.key)
		architect := l.worker(claim.RoleArchitect)
		r.pinEarlierContract(l, architect)
		architects = append(architects, architect)
	}
	for _, architect := range architects {
		if got := l.d.claim(architect.token).PluginContract; got != twoReleasesContract {
			t.Fatalf("the architect of %s records plugin contract %d after the restarts, want %d", architect.issue, got, twoReleasesContract)
		}
	}
	l.note("the deployment lists the models %v, and %s defines no role in %s", l.cfg.Models, liveRepo, repositoryRolesDir)
	server := ready()
	l.note("the earlier release's own API server (%s, contract %d) serves %s with the models %v and a Dispatch stand-in that holds %d plans",
		server.release, server.Contract, server.URL, server.Models, len(server.Claims))
	l.check("earlier-server-task-form-probe", func() {
		c := server.claimOf(t, twoReleasesEarlierProbe)
		outcome := r.earlierServerCall(l, server, c, "register_plan", map[string]any{"issue": c.Issue, "artifactId": c.Artifact, "version": 1})
		l.note("probe: the earlier release's own server answers the earlier client's register_plan of the candidate's task form %q with %s",
			twoReleasesProberTask, outcome)
	})
	for i, fixture := range twoReleasesRoleFixtures {
		r.roleFixture(l, server, l.issues[i].key, architects[i], fixture)
	}
}

func (r *twoReleasesRun) roleFixture(l *ownerStepsClientLive, server *twoReleasesEarlierServer, key string, architect *stepClaimant, fixture twoReleasesRoleFixture) {
	t := r.t
	t.Helper()
	l.on(key)
	l.check(fixture.name+"-earlier-server", func() {
		c := server.claimOf(t, fixture.name)
		outcome := r.earlierServerCall(l, server, c, "register_plan", map[string]any{"issue": c.Issue, "artifactId": c.Artifact, "version": 1})
		r.record(twoReleasesOp{ID: "legion-plans-register-earlier-server", Daemon: "earlier", Outcome: earlierOutcome(outcome),
			Detail: fixture.name + " on the earlier server's " + c.Issue + ": " + outcome.String()})
		if outcome.OK || outcome.Status != http.StatusConflict || outcome.Code != "PLAN_REFUSED" || !strings.Contains(outcome.Message, fixture.earlierReason) {
			t.Fatalf("%s: the earlier release's own server (%s) did not refuse the earlier form %+v for its reason: the earlier client's register_plan %s, want 409 PLAN_REFUSED with %q",
				fixture.name, server.release, fixture.earlier, outcome, fixture.earlierReason)
		}
		l.note("%s: the earlier release's own server refuses the earlier form %+v: %q", fixture.name, fixture.earlier, fixture.earlierReason)
	})
	var plan string
	l.check(fixture.name+"-publication", func() {
		plan = r.publish(l, architect, key, "plan.md", fixture.plan)
		r.record(twoReleasesOp{ID: "dispatch-artifact", Daemon: "B", Outcome: "ok", Detail: fixture.name + " on " + key + ": artifact " + plan})
	})
	l.check(fixture.name+"-selection", func() {
		outcome := l.older(architect, "register_plan", map[string]any{"issue": key, "artifactId": plan, "version": 1}, nil)
		r.record(twoReleasesOp{ID: "legion-plans-register", Daemon: "B", Outcome: earlierOutcome(outcome), Detail: fixture.name + " on " + key + ": " + outcome.String()})
		if err := earlierPlanTaken(outcome, 1, "a"); err != nil {
			t.Fatalf("%s: the candidate did not select the plan of the earlier client's register_plan: %v", fixture.name, err)
		}
		view := readTypedPlan(t, l.reads, key)
		if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != plan || view.Plan.Version == nil || *view.Plan.Version != 1 ||
			!slices.ContainsFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
				return task.ID == "a" && task.Role == string(planProber) && task.Type == fixture.typ && task.Model == fixture.model
			}) {
			t.Fatalf("%s: the candidate did not select the plan of the earlier client's register_plan: Dispatch selects %+v for %s, want version 1 of %s with task a of the role %s (type %q, model %q)",
				fixture.name, view.Plan, key, plan, planProber, fixture.typ, fixture.model)
		}
		for _, attempt := range taskAttempts(view, "a") {
			if len(attempt.Launches) != 0 {
				t.Fatalf("%s: task a has the launches %+v before the plan's selection was observed", fixture.name, attempt.Launches)
			}
		}
		if starts := taskRoleRuntimeStarts(l.tasksRig, planProber); starts != 0 {
			t.Fatalf("%s: the %s role started %d processes before the plan's selection was observed", fixture.name, planProber, starts)
		}
		l.note("%s: Dispatch selects version %d of %s for %s with task a of the role %s (type %q, model %q), and task a has no launch",
			fixture.name, *view.Plan.Version, plan, key, planProber, fixture.typ, fixture.model)
	})
	l.check(fixture.name+"-launch-refused", func() {
		approveTypedPlan(l.tasksRig)
		reason := fixture.reason(key)
		topic := notify.RoleTopicPrefix + string(architect.token)
		var notice record.Notice
		testwait.Eventually(t, fixture.name+": the architect of "+key+" to receive the failed launch of task a", func() bool {
			if starts := taskRoleRuntimeStarts(l.tasksRig, planProber); starts != 0 {
				t.Fatalf("%s: the refused role %s started %d processes", fixture.name, planProber, starts)
			}
			for _, published := range l.notices.acceptedOn(topic) {
				if published.Message != "worker-died on "+key {
					continue
				}
				if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
					t.Fatalf("decode the architect's notice %q: %v", published.Payload, err)
				}
				return true
			}
			return false
		})
		if notice.Kind != "worker-died" || notice.Role != planProber || notice.Failure == nil ||
			notice.Failure.Cause != string(supervise.CauseLaunchRefused) || !strings.Contains(notice.Failure.Detail, reason) {
			t.Fatalf("%s: the architect of %s received %+v with failure %+v, want the launch of task a refused with %q", fixture.name, key, notice, notice.Failure, reason)
		}
		view := readTypedPlan(t, l.reads, key)
		slot := typedPlanSlot(t, view, "a")
		saved, found, err := l.st.LatestTaskLaunch(t.Context(), key, slot.Key, slot.Attempt)
		if err != nil || !found {
			t.Fatalf("%s: the daemon saved no launch of task a's attempt %s on %s: found %t, %v", fixture.name, slot.Attempt, key, found, err)
		}
		failed, found, err := l.st.ReadClaim(t.Context(), saved.Claim)
		if err != nil || !found || failed.State != supervise.StateExhausted || !strings.Contains(failed.LastStartFailure, reason) {
			t.Fatalf("%s: the claim %s of launch %d of task a is %s with start failure %q (found %t, %v), want it exhausted with %q",
				fixture.name, saved.Claim, saved.Launch, failed.State, failed.LastStartFailure, found, err, reason)
		}
		attempt := attestationAttempt(t, view, slot.Attempt)
		listed := slices.IndexFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool { return launch.Number == uint64(saved.Launch) })
		launch := twoReleasesLaunch{Daemon: "B", Issue: key, Task: "a", Attempt: slot.Attempt, Launch: int(saved.Launch), Confirmed: attempt.Current && listed >= 0}
		if listed >= 0 {
			launch.Launch = int(attempt.Launches[listed].Number)
		}
		r.observed(launch)
		if !launch.Confirmed {
			t.Fatalf("%s: Dispatch's current attempt of task a on %s is %+v, want it to list the failed launch %d", fixture.name, key, attempt, saved.Launch)
		}
		l.note("%s: launch %d of attempt %s of task a failed with no process, its claim %s is %s, and the architect of %s received %q with cause %s and detail %q",
			fixture.name, saved.Launch, slot.Attempt, saved.Claim, failed.State, key, notice.Reason, notice.Failure.Cause, notice.Failure.Detail)
	})
}

func (r *twoReleasesRun) startEarlierServer(fixtures []twoReleasesEarlierFixture, models []string) func() *twoReleasesEarlierServer {
	t := r.t
	t.Helper()
	dir := os.Getenv(twoReleasesEarlierServerEnv)
	if !filepath.IsAbs(dir) {
		t.Fatalf("%s must name the build of the earlier release's API server (//scripts:two_releases_earlier_server), commit %s", twoReleasesEarlierServerEnv, twoReleasesCommit)
	}
	built, err := os.ReadFile(filepath.Join(dir, "release"))
	release := strings.TrimSpace(string(built))
	if commit, _, _ := strings.Cut(release, " "); err != nil || commit != twoReleasesCommit {
		t.Fatalf("the earlier server %s was built from %q (%v), want commit %s", dir, release, err, twoReleasesCommit)
	}
	encoded, err := json.Marshal(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command(filepath.Join(dir, "api.test"), "-test.run=^TestTwoReleasesEarlierServer$", "-test.count=1", "-test.v", "-test.timeout=5m")
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "TMPDIR="+home, "TWO_RELEASES_EARLIER_FIXTURES="+string(encoded), "TWO_RELEASES_EARLIER_MODELS="+strings.Join(models, " "))
	output := &testlog.Buffer{}
	cmd.Stderr = output
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the earlier server %s: %v", dir, err)
	}
	served, read := make(chan twoReleasesEarlierServer, 1), make(chan struct{})
	go func() {
		defer close(read)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for scanner.Scan() {
			line := scanner.Text()
			_, _ = io.WriteString(output, line+"\n")
			if text, found := strings.CutPrefix(line, twoReleasesEarlierServed); found {
				var server twoReleasesEarlierServer
				if json.Unmarshal([]byte(text), &server) == nil {
					server.release = release
					served <- server
				}
			}
		}
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		ended := make(chan error, 1)
		go func() {
			<-read
			ended <- cmd.Wait()
		}()
		select {
		case err := <-ended:
			if err != nil {
				t.Errorf("the earlier server ended with %v:\n%s", err, output)
			}
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			t.Errorf("the earlier server did not end within 15s of its standard input closing:\n%s", output)
		}
	})
	return func() *twoReleasesEarlierServer {
		t.Helper()
		select {
		case server := <-served:
			return &server
		case <-read:
			t.Fatalf("the earlier server %s ended before it served:\n%s", dir, output)
		case <-time.After(45 * time.Second):
			t.Fatalf("the earlier server %s did not serve within 45s:\n%s", dir, output)
		}
		return nil
	}
}

func (s *twoReleasesEarlierServer) claimOf(t testing.TB, fixture string) twoReleasesEarlierClaim {
	t.Helper()
	for _, c := range s.Claims {
		if c.Fixture == fixture {
			return c
		}
	}
	t.Fatalf("the earlier server serves no plan of the fixture %s: %+v", fixture, s.Claims)
	return twoReleasesEarlierClaim{}
}

func (r *twoReleasesRun) earlierServerCall(l *ownerStepsClientLive, server *twoReleasesEarlierServer, c twoReleasesEarlierClaim, call string, args map[string]any) clientOutcome {
	t := r.t
	t.Helper()
	request, err := json.Marshal(map[string]any{
		"daemon": server.URL,
		"claim": map[string]any{"sessionID": c.Session, "tree": c.Tree, "issue": c.Issue, "role": string(claim.RoleArchitect),
			"secret": c.Secret, "claimToken": c.Token, "generation": 1},
		"call":  call,
		"args":  args,
		"state": filepath.Join(l.home, "earlier-server", c.Session),
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), r.bun, filepath.Join(r.client(), "scripts/e2e/owner-steps-client.ts"))
	cmd.WaitDelay = time.Second
	cmd.Dir = t.TempDir()
	cmd.Env = append(slices.Clone(l.fixture.Env), "ENVOY_CONFIG_FILE="+filepath.Join(l.home, "envoy.json"),
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID="+c.Session, "DISPATCH_STATE_DIR="+filepath.Join(l.home, "earlier-server-dispatch-state"),
		"LEGION_ISSUE="+c.Issue, "LEGION_WORKSPACE="+cmd.Dir, "LEGION_PROJECT="+l.cfg.Project,
		"OWNER_STEPS_CLIENT_REQUEST="+string(request), "OWNER_STEPS_CLIENT_ROOT="+r.client())
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the earlier client's %s against the earlier server: %v; stdout %q; stderr %q", call, err, out, stderr.String())
	}
	var last string
	for line := range strings.Lines(string(out)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "{") {
			last = line
		}
	}
	var outcome clientOutcome
	if err := json.Unmarshal([]byte(last), &outcome); err != nil {
		t.Fatalf("decode what the earlier client's %s against the earlier server printed, %q: %v (stderr %q)", call, out, err, stderr.String())
	}
	return outcome
}

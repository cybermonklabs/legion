package daemon

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const (
	planProber           claim.Role = "prober"
	planProberModel                 = "prober-model"
	planProberPrompt                = "# Prober\n\nProbe the change."
	planFuzzer           claim.Role = "fuzzer"
	planFuzzerPrompt                = "# Fuzzer\n\nFuzz the change."
	planFuzzerFile                  = "---\ntype: testing\nmodel: " + planProberModel + "\n---\n" + planFuzzerPrompt + "\n"
	planPodPartMarker               = "FIXTURE_PLAN_POD_PART"
	planCommonPartMarker            = "FIXTURE_PLAN_COMMON_PART"
)

const planRolesMigration = "_plan_roles.up.sql"

type planRolesRig struct {
	*ownerStepsRig
}

func newPlanRolesRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, configure ...func(*ownerStepsRig)) *planRolesRig {
	t.Helper()
	return &planRolesRig{ownerStepsRig: newOwnerStepsRig(t, proof, dispatch, issues, config.Project{}, configure...)}
}

func servingRoleFile(role claim.Role, text func() string) func(*ownerStepsRig) {
	return func(r *ownerStepsRig) {
		if r.roleFiles != nil {
			r.roleFiles[role] = text
			return
		}
		r.roleFiles = map[claim.Role]func() string{role: text}
		behind, err := url.Parse(r.github.url)
		if err != nil {
			r.t.Fatalf("parse the GitHub stand-in's address: %v", err)
		}
		proxy := httputil.NewSingleHostReverseProxy(behind)
		dir := "/repos/" + liveRepo + "/contents/" + repositoryRolesDir
		r.github.url = githubtest.Server(r.t, githubtest.Spec{Handle: func(w http.ResponseWriter, request *http.Request) {
			if request.Method != http.MethodGet {
				proxy.ServeHTTP(w, request)
				return
			}
			if request.URL.Path == dir {
				var entries []string
				for _, served := range slices.Sorted(maps.Keys(r.roleFiles)) {
					if text := r.roleFiles[served](); text != "" {
						entries = append(entries, fmt.Sprintf(`{"name":%q,"type":"file","size":%d}`, string(served)+".md", len(text)))
					}
				}
				if len(entries) == 0 {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"message":"Not Found"}`)
					return
				}
				_, _ = io.WriteString(w, "["+strings.Join(entries, ",")+"]")
				return
			}
			for served, text := range r.roleFiles {
				if request.URL.Path != "/repos/"+liveRepo+"/contents/"+repositoryRolePath(served) {
					continue
				}
				body := text()
				if body == "" {
					w.WriteHeader(http.StatusNotFound)
					body = `{"message":"Not Found"}`
				}
				_, _ = io.WriteString(w, body)
				return
			}
			proxy.ServeHTTP(w, request)
		}})
	}
}

func planWithProber(model string, block bool) string {
	text := deploymentPlanOf("implementer", string(planProber))
	if !block {
		return text
	}
	return ":::plan_role{#prober type=\"testing\" model=\"" + model + "\"}\n" + planProberPrompt + "\n:::\n\n" + text
}

type servedBlockSchema struct {
	Version int `json:"version"`
	Types   []struct {
		Name           string `json:"name"`
		CreatableSince int    `json:"creatable_since"`
	} `json:"types"`
}

func (r *planRolesRig) requirePlanRoleCreatable() {
	t := r.t
	t.Helper()
	var served servedBlockSchema
	if err := r.personRead("/api/v1/schema/blocks", &served); err != nil {
		t.Fatalf("read Dispatch's served block schema: %v", err)
	}
	for _, typ := range served.Types {
		if typ.Name != "plan_role" {
			continue
		}
		if creatable := max(typ.CreatableSince, 1); creatable > served.Version {
			t.Fatalf("Dispatch serves a schema at version %d that creates plan_role only from version %d", served.Version, creatable)
		}
		return
	}
	t.Fatalf("Dispatch serves a schema at version %d that declares no plan_role", served.Version)
}

func TestARoleThePlanDefinesRunsWithItsPromptAndModel(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Models = []string{planProberModel}
	fuzzerFile := atomic.Pointer[string]{}
	fuzzerFile.Store(new(planFuzzerFile))
	r := newPlanRolesRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 5,
		servingRoleFile(planFuzzer, func() string { return *fuzzerFile.Load() }))
	writeRolePartFixture(t, r.cfg.StateDir, "pod.md", planPodPartMarker)
	typed := markBuiltinRoleParts(t, r.cfg.StateDir)
	testingPart := typed[stepplan.TypeTesting]
	if testingPart == "" {
		t.Fatal("the built-in role catalog declares no testing prompt part")
	}
	writeRolePartFixture(t, r.cfg.StateDir, "common.md", planCommonPartMarker)
	walkTestingRole := func(role claim.Role, prompt string) error {
		return r.walkImplementerThen(role, planProberModel, planPodPartMarker, testingPart, prompt, planCommonPartMarker)
	}
	runs, otherModel, noBlock, fromFile, pinned := r.issues[0].key, r.issues[1].key, r.issues[2].key, r.issues[3].key, r.issues[4].key

	r.on(runs)
	r.requirePlanRoleCreatable()
	if status, body := r.registerPlan(r.document("plan.md", planWithProber(planProberModel, true)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan with the role block prober = %d %s, want 200", runs, status, body)
	}
	if err := walkTestingRole(planProber, planProberPrompt); err != nil {
		t.Fatal(err)
	}
	waitDeploymentSteps(r.stepRecordsRig, "a", true, []deploymentStepWant{
		{kind: "step", step: 1, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 2, role: string(planProber), typ: "testing", model: planProberModel},
		{kind: "retro", role: "implementer"},
		{kind: "merge", role: "merger"},
	})

	r.on(otherModel)
	status, body := r.registerPlan(r.document("plan.md", planWithProber("other-model", true)), 1)
	want := "step 2 of task a names the role prober, whose model other-model the deployment does not list; it lists prober-model."
	if status != http.StatusConflict || !strings.Contains(body, "PLAN_REFUSED") || !strings.Contains(body, want) {
		t.Fatalf("register_plan of prober on other-model = %d %s, want 409 PLAN_REFUSED saying %q", status, body, want)
	}

	r.on(fromFile)
	if status, body := r.registerPlan(r.document("plan.md", deploymentPlanOf("implementer", string(planFuzzer))), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan `implementer fuzzer`, with fuzzer's role file in the repository = %d %s, want 200", fromFile, status, body)
	}
	if err := walkTestingRole(planFuzzer, planFuzzerPrompt); err != nil {
		t.Fatal(err)
	}
	waitDeploymentSteps(r.stepRecordsRig, "a", true, []deploymentStepWant{
		{kind: "step", step: 1, role: "implementer", typ: "implementation", model: stepRecordsModel},
		{kind: "step", step: 2, role: string(planFuzzer), typ: "testing", model: planProberModel},
		{kind: "retro", role: "implementer"},
		{kind: "merge", role: "merger"},
	})

	r.on(noBlock)
	status, body = r.registerPlan(r.document("plan.md", planWithProber("", false)), 1)
	want = "step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."
	if status != http.StatusConflict || !strings.Contains(body, "PLAN_REFUSED") || !strings.Contains(body, want) {
		t.Fatalf("register_plan of `implementer prober` with no role block = %d %s, want 409 PLAN_REFUSED saying %q", status, body, want)
	}
	if err := r.walkImplementerProber(); err == nil || !strings.Contains(err.Error(), noBlock+"'s gate opened and its first step is planning") {
		t.Fatalf("the walk's assertion on %s, whose plan was refused, says %v; want it to say %q", noBlock, err, noBlock+"'s gate opened and its first step is planning")
	}

	r.on(pinned)
	needing := func(id, need string) string {
		return ":::plan_task{#" + id + " needs=\"dispatch://" + pinned + "/artifact/plan-md#b-" + need + "\" steps=\"implementer tester\"}\nWrite what " + id + " adds.\n:::\n"
	}
	document := r.document("plan.md", deploymentPlanOf("implementer", string(planFuzzer))+needing("b", "a"))
	if status, body := r.registerPlan(document, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan `implementer fuzzer` = %d %s, want 200", pinned, status, body)
	}
	if first := r.firstStep(); first != phase.Implementing {
		t.Fatalf("%s's gate opened and its first step is %s, want implementing", pinned, first)
	}
	r.runStep("implementer", answerPass, phase.Step)
	fuzzerFile.Store(new("---\ntype: review\nmodel: " + planProberModel + "\n---\n# Fuzzer, rewritten\n"))
	r.editPlan(document, map[string]any{"op": "insert", "after": "end", "markdown": needing("c", "b")}, 2)
	if status, body := r.registerPlan(document, 2); status != http.StatusOK {
		t.Fatalf("register_plan of %s's version 2, which adds task c beside running task a, after fuzzer's role file changed = %d %s, want 200", pinned, status, body)
	}
	held, found, err := planRoleOnPool(r.st.Pool())(context.Background(), pinned, planFuzzer)
	if err != nil || !found || strings.TrimSpace(held.Prompt) != planFuzzerPrompt || held.Type != stepplan.TypeTesting {
		t.Fatalf("the plan in force of %s defines fuzzer as %+v (found %t, %v), want the definition of version 1: type testing, prompt %q", pinned, held, found, err, planFuzzerPrompt)
	}
}

func TestAVersionThatDropsARoleBlockReadsTheRoleFile(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	const blockPrompt, filePrompt = "# Fuzzer by its block", "# Fuzzer by its file"
	fuzzerFile := atomic.Pointer[string]{}
	fuzzerFile.Store(new("---\ntype: review\n---\n" + filePrompt + "\n"))
	r := newPlanRolesRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 2,
		servingRoleFile(planFuzzer, func() string { return *fuzzerFile.Load() }))
	withFile, withoutFile := r.issues[0].key, r.issues[1].key
	r.requirePlanRoleCreatable()
	dropBlock := func(key string) (int, string, record.PlanRole) {
		r.on(key)
		document := r.document("plan.md", ":::plan_role{#fuzzer type=\"testing\"}\n"+blockPrompt+"\n:::\n\n"+deploymentPlanOf("implementer", "tester")+
			":::plan_task{#b needs=\"dispatch://"+key+"/artifact/plan-md#b-a\" steps=\"implementer fuzzer\"}\nWrite what b adds.\n:::\n")
		if status, body := r.registerPlan(document, 1); status != http.StatusOK {
			t.Fatalf("register_plan of %s's version 1, whose block defines fuzzer = %d %s, want 200", key, status, body)
		}
		r.editPlan(document, map[string]any{"op": "delete", "block": "fuzzer"}, 2)
		status, body := r.registerPlan(document, 2)
		held, found, err := planRoleOnPool(r.st.Pool())(context.Background(), key, planFuzzer)
		if err != nil || !found {
			t.Fatalf("the plan in force of %s defines no fuzzer after version 2 (found %t, %v)", key, found, err)
		}
		return status, body, held
	}

	status, body, held := dropBlock(withFile)
	if status != http.StatusOK || held.Type != stepplan.TypeReview || strings.TrimSpace(held.Prompt) != filePrompt {
		t.Fatalf("version 2 of %s, which drops fuzzer's block, with fuzzer's file in the repository = %d %s, fuzzer %+v; want 200 and the file's fuzzer: type review, prompt %q",
			withFile, status, body, held, filePrompt)
	}
	fuzzerFile.Store(new(""))
	status, body, held = dropBlock(withoutFile)
	want := "step 2 of task b names the role fuzzer, which neither Legion, the plan nor the repository's .legion/roles defines."
	if status != http.StatusConflict || !strings.Contains(body, want) || held.Type != stepplan.TypeTesting || strings.TrimSpace(held.Prompt) != blockPrompt {
		t.Fatalf("version 2 of %s, which drops fuzzer's block, with no file for fuzzer = %d %s, fuzzer %+v; want 409 saying %q and the block's fuzzer in force",
			withoutFile, status, body, held, want)
	}
}

func TestAnIssueThatRanBeforePlanRolesGoesOn(t *testing.T) {
	t.Parallel()
	r := newEarlierReleaseRig(t, planRolesMigration)
	r.work(claim.RoleTester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	if kind, position := r.taskPlace(); kind != "step" || position != 3 {
		t.Fatalf("after the tester's pass %s's task a stands at %s %d, want step 3", r.key, kind, position)
	}
	reviewer := r.worker(claim.RoleReviewer)
	if task := reviewer.take().Message; !strings.Contains(task, " Task: a. Step 3 of 3: reviewer.") {
		t.Fatalf("the reviewer's task is %q, want it to stand at step 3 of 3 of task a", task)
	}
	reviewer.endTurn()
	var roles int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from plan_roles where issue = $1`, r.key).Scan(&roles); err != nil {
		t.Fatalf("read the plan_roles rows of %s: %v", r.key, err)
	}
	if roles != 0 {
		t.Fatalf("plan_roles holds %d rows of %s, an issue whose plan defines no role, want none", roles, r.key)
	}
}

func (r *planRolesRig) walkImplementerProber() error {
	r.t.Helper()
	return r.walkImplementerThen(planProber, planProberModel, planProberPrompt)
}

func (r *planRolesRig) walkImplementerThen(role claim.Role, model string, promptParts ...string) error {
	r.t.Helper()
	if first := r.firstStep(); first != phase.Implementing {
		return fmt.Errorf("%s's gate opened and its first step is %s, want implementing, the first step of its plan", r.key, first)
	}
	r.runStep("implementer", answerPass, phase.Step)
	worker := r.worker(role)
	spec := lastLaunch(r.t, r.rt, worker.token)
	if spec.Model != model {
		return fmt.Errorf("the %s's spawn spec names the model %q, want %s", role, spec.Model, model)
	}
	composed, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		return fmt.Errorf("compose the %s's launch prompt: %w", role, err)
	}
	previous := -1
	for _, part := range promptParts {
		at := strings.Index(composed, part)
		if at <= previous {
			return fmt.Errorf("the %s launch prompt is missing %q or has it out of order", role, part)
		}
		previous = at
	}
	task := takeTask(worker)
	for _, want := range []string{r.key, deploymentTaskText, " Step 1 (implementer) reported:"} {
		if !strings.Contains(task, want) {
			return fmt.Errorf("the %s's task lacks %q:\n%s", role, want, task)
		}
	}
	r.finish(worker, "", api.HandoffCompleteRequest{Summary: "every probe holds", Commit: stepRecordsHead, Verdict: "pass"}, r.lastStepInto())
	r.retro()
	r.merge()
	return nil
}

func markBuiltinRoleParts(t *testing.T, stateDir string) map[stepplan.Type]string {
	t.Helper()
	roles := stepplan.BuiltinRoles()
	markers := make(map[stepplan.Type]string)
	for _, name := range prompts.ComposedRoles() {
		role, ok := roles[string(name)]
		if !ok {
			continue
		}
		marker := "FIXTURE_BUILTIN_ROLE_" + string(name)
		writeRolePartFixture(t, stateDir, string(name)+".md", marker)
		markers[role.Type] = marker
	}
	return markers
}

func writeRolePartFixture(t *testing.T, stateDir, name, marker string) {
	t.Helper()
	path := filepath.Join(stateDir, "prompts", "roles", name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatalf("open the daemon's prompt part %s: %v", path, err)
	}
	_, writeErr := file.WriteString(marker + "\n")
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("write the role prompt fixture %s: write: %v, close: %v", path, writeErr, closeErr)
	}
}

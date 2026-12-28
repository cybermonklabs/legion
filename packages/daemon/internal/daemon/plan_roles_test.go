package daemon

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	planProber       claim.Role = "prober"
	planProberModel             = "prober-model"
	planProberPrompt            = "# Prober\n\nProbe the change."
	planFuzzer       claim.Role = "fuzzer"
	planFuzzerPrompt            = "# Fuzzer\n\nFuzz the change."
	planFuzzerFile              = "---\ntype: testing\nmodel: " + planProberModel + "\n---\n" + planFuzzerPrompt + "\n"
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

func (r *planRolesRig) walkImplementerThen(role claim.Role, model, prompt string) error {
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
	if !strings.Contains(composed, prompt) {
		return fmt.Errorf("the %s's launch prompt lacks %q:\n%s", role, prompt, composed)
	}
	composer, err := prompts.New(r.cfg.StateDir)
	if err != nil {
		return fmt.Errorf("read the daemon's prompt snapshot: %w", err)
	}
	around := composer.ComposeStep("").RolePromptPaths
	before, after := around[0], around[len(around)-1]
	if paths := spec.Prompt.RolePromptPaths; len(paths) < 3 || paths[0] != before || paths[len(paths)-1] != after {
		return fmt.Errorf("the %s's role prompt paths = %q, want %s first and %s last, the parts Legion puts around a role's prompt", role, paths, before, after)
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

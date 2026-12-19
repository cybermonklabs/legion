// The whole daemon runs a role an owner's plan defines with a role block, and a role its issue's
// repository defines with a role file: the role's prompt, its model and a step record of its type.
// An issue that ran before a plan could define a role goes on.
//
// The file holds two tests. TestARoleThePlanDefinesRunsWithItsPromptAndModel boots the whole daemon
// over the rig of an owner's plan (newPlanRolesRig over newOwnerStepsRig, owner_steps_rig_test.go):
// the real store, the real outbox and the real Dispatch of this package's tests, each role's agent
// over the worker stream, the owner's plan given with register_plan. GitHub's REST API and the
// panes are stood in for, each pane answering with the model its launch's spec named; the GitHub
// stand-in holds the repository's role file .legion/roles/fuzzer.md. It lists the model
// prober-model. TestAnIssueThatRanBeforePlanRolesGoesOn boots it over the rig of an earlier
// release's store (newEarlierReleaseRig, deployment_roles_test.go), stopped below the migration of
// the roles a plan defines.
//
// Dispatch's block-schema manifest reads plan_role from version 13, its since, and creates it only
// from its creatable_since, above the manifest's own version (pmdoc/schema/blocks.json), so the
// release ships the daemon's read of the roles a stored plan defines, and Dispatch refuses a write
// that adds a role block. Each test that writes one first has that write refused (planRoleRefused:
// 400 INVALID_MARKDOWN saying planRoleRefusal), then writes creatable_since at the version Dispatch
// serves, on the plan_role node of Dispatch's store and waits until Dispatch serves plan_role as
// creatable (makePlanRoleCreatable), and runs its own assertions on that store. This models a
// store whose manifest creates plan_role at its own version, not a real build that creates it. The
// refusal's control, run by hand: set plan_role's creatable_since to the manifest's own version in
// the newest migration that writes it (20261201193844_graph_supertags_version_15.up.sql or a
// later one), in place of the value it writes on the node the server installs its schema from;
// the upload is then taken 201 and planRoleRefused fails naming that answer.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	// planProber is the role the owner's plan defines, of the type testing, with planProberModel,
	// the one model the deployment lists, and planProberPrompt, the block's text.
	planProber       claim.Role = "prober"
	planProberModel             = "prober-model"
	planProberPrompt            = "# Prober\n\nProbe the change."
	// planFuzzer is the role the issues' repository defines with its role file planFuzzerFile, of
	// the type testing, on planProberModel, with the prompt planFuzzerPrompt.
	planFuzzer       claim.Role = "fuzzer"
	planFuzzerPrompt            = "# Fuzzer\n\nFuzz the change."
	planFuzzerFile              = "---\ntype: testing\nmodel: " + planProberModel + "\n---\n" + planFuzzerPrompt + "\n"
)

// planRolesMigration ends the name of the migration of the roles a plan defines (plan_roles). It is
// found by its name rather than its number, as deploymentRolesMigration is.
const planRolesMigration = "_plan_roles.up.sql"

// planRolesRig is the walk's rig of an owner's plan (ownerStepsRig) under settings of the test's
// own: the listed models it is booted with.
type planRolesRig struct {
	*ownerStepsRig
}

// newPlanRolesRig is the rig of an owner's plan over issues issues (newOwnerStepsRig); each issue
// stands at admitted with no design gate and no pull request until its owner gives its plan and
// its gate opens. configure runs before boot, as newOwnerStepsRig's does.
func newPlanRolesRig(t *testing.T, proof liveProof, dispatch *scratchDispatch, issues int, configure ...func(*ownerStepsRig)) *planRolesRig {
	t.Helper()
	return &planRolesRig{ownerStepsRig: newOwnerStepsRig(t, proof, dispatch, issues, config.Project{}, configure...)}
}

// servingRoleFile has the rig's GitHub hold text's answer as liveRepo's role file for role at every
// commit, read at each request, and GitHub's 404 for a file the commit does not hold where text
// answers "", in front of the walk's stand-in (newStepRecordsGitHub), which answers every other
// request. The rig's GitHub lists the directory `.legion/roles` as GitHub does: each role file the
// rig serves (ownerStepsRig.roleFiles) whose text answers one, with its size, and 404 for the
// directory where none does (register_plan's read lists the directory before it reads a file). The
// first call puts the one stand-in in front; each later call adds its role to it. The daemon reads
// GitHub at the stand-in's url as it stands when the daemon boots.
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

// planWithProber is the text of a plan.md whose task a names `implementer prober`
// (deploymentPlanOf), after a role block of prober of the type testing on model, or with no role
// block where block is false.
func planWithProber(model string, block bool) string {
	text := deploymentPlanOf("implementer", string(planProber))
	if !block {
		return text
	}
	return ":::plan_role{#prober type=\"testing\" model=\"" + model + "\"}\n" + planProberPrompt + "\n:::\n\n" + text
}

// planRoleRefusal is what this build's Dispatch says of a write that adds a plan_role block to a
// document that holds none. Its manifest reads plan_role from block schema version 13 and creates
// it only from its creatable_since (pmdoc/schema/blocks.json), so the write is refused
// (pmdoc.refuseUncreatable), and an upload route answers that refusal 400 INVALID_MARKDOWN
// (docs.uploadedInput).
const planRoleRefusal = `this Dispatch build reads typed block "plan_role" but cannot write it yet`

// planRoleRefused is a person uploading markdown, which adds a plan_role block, as the document
// name onto the walk's issue through Dispatch's route (POST /api/v1/issues/{key}/artifacts), as
// document uploads one, and Dispatch refusing it at this build: 400 INVALID_MARKDOWN saying
// planRoleRefusal. It answers what Dispatch answered.
func (r *planRolesRig) planRoleRefused(name, markdown string) string {
	t := r.t
	t.Helper()
	encoded, err := json.Marshal(map[string]string{"name": name, "content": markdown})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/issues/" + r.key + "/artifacts"
	request, err := http.NewRequest(http.MethodPost, r.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "step-records")
	status, answer := r.send(request)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if status == http.StatusBadRequest {
		if err := json.Unmarshal(answer, &refusal); err != nil {
			t.Fatalf("decode Dispatch's refusal of %s on %s %q: %v", name, r.key, answer, err)
		}
	}
	if status != http.StatusBadRequest || refusal.Code != "INVALID_MARKDOWN" || !strings.Contains(refusal.Error, planRoleRefusal) {
		t.Fatalf("POST %s of %s, which adds a plan_role block, at this build = %d %s, want 400 INVALID_MARKDOWN saying %q",
			path, name, status, answer, planRoleRefusal)
	}
	return string(answer)
}

// makePlanRoleCreatable writes, on the plan_role supertag node of Dispatch's own store, the node the
// server builds its block schema from (pmdoc/schemanodes.Read), creatable_since at the version of
// schema Dispatch serves (GET /api/v1/schema/blocks), its embedded manifest's own version, and
// waits until Dispatch serves plan_role as a type this build creates. The write
// fires the store's trigger on the channel dispatch_block_schema (migration 20261109051232), on
// which the server's installer reads the nodes again (schemanodes.Installer) and installs them at
// that version (pmdoc.Install), where a creatable_since of that version is one this build creates;
// no restart and no interval is waited for. It answers the version it wrote. The version is read
// from Dispatch, since the daemon's module cannot import Dispatch's manifest.
func (r *planRolesRig) makePlanRoleCreatable() int {
	t := r.t
	t.Helper()
	var installed servedBlockSchema
	if err := r.personRead("/api/v1/schema/blocks", &installed); err != nil {
		t.Fatalf("read Dispatch's served block schema: %v", err)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	// This models a store whose manifest creates plan_role at its own version, not a real build that creates it.
	tag, err := conn.Exec(ctx, `update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', to_jsonb($1::int))
		where kind = 'supertag' and id = 'plan_role'`, installed.Version)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write creatable_since %d on Dispatch's plan_role supertag node: %d rows, %v", installed.Version, tag.RowsAffected(), err)
	}
	waitRead(r.stepRecordsRig, "plan_role created from version "+fmt.Sprint(installed.Version), "Dispatch's served block schema",
		50*time.Millisecond, func() (servedBlockSchema, error) {
			var served servedBlockSchema
			err := r.personRead("/api/v1/schema/blocks", &served)
			return served, err
		}, servedBlockSchema.planRoleCreatable)
	return installed.Version
}

// servedBlockSchema is what GET /api/v1/schema/blocks answers of the schema Dispatch installed:
// its version and, of each typed block, its name and from which version a build creates it.
type servedBlockSchema struct {
	Version int `json:"version"`
	Types   []struct {
		Name           string `json:"name"`
		CreatableSince int    `json:"creatable_since"`
	} `json:"types"`
}

// planRoleCreatable says whether served is a schema that creates plan_role: it declares the type,
// with a creatable_since (1 where it names none, as pmdoc's normalizeVersions reads it) at or
// below its version. The error names what it serves.
func (served servedBlockSchema) planRoleCreatable() error {
	for _, typ := range served.Types {
		if typ.Name != "plan_role" {
			continue
		}
		if creatable := max(typ.CreatableSince, 1); creatable > served.Version {
			return fmt.Errorf("the schema at version %d creates plan_role only from version %d", served.Version, creatable)
		}
		return nil
	}
	return fmt.Errorf("the schema at version %d declares no plan_role", served.Version)
}

// The deployment lists prober-model; the owner's plan defines prober (type testing,
// that model, a prompt) and task a with `implementer prober`. The prober starts after the
// implementer's step passed, with the plan's prompt between Legion's parts and the plan's model; its
// task holds the task block's text and the implementer's report; it completes with the verdict
// pass and its commit, as a step of a role outside Legion's six does, and the read of the issue's
// steps names step 2 prober, type testing, model prober-model, the model that answered, ended
// passed. A plan that gives
// prober another model is refused, naming the model and the list. A plan whose task a names
// `implementer fuzzer` with no role block is taken with the role the repository's file
// .legion/roles/fuzzer.md defines, and walks as the prober's plan does: the fuzzer starts with the
// file's prompt and its model, and its step record has the file's type. A role of a file is the
// plan's from the first version that names it: on an issue whose task a, `implementer fuzzer`,
// runs fuzzer's step while task b, which needs a, waits, the file changes, and version 2 of the
// plan, which adds task c, needing b, and leaves task a as it was, is taken (a running task's steps
// may not change), and the plan in force still defines fuzzer with the prompt and type the file held
// at version 1.
//
// Control (the check's own): the plan without its role block is refused, naming prober and the
// three places a role comes from, so no plan is in force and the issue's gate opens at planning,
// which the walk's assertion fails on.
func TestARoleThePlanDefinesRunsWithItsPromptAndModel(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Models = []string{planProberModel}
	fuzzerFile := atomic.Pointer[string]{}
	fuzzerFile.Store(new(planFuzzerFile))
	r := newPlanRolesRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 5,
		servingRoleFile(planFuzzer, func() string { return *fuzzerFile.Load() }))
	runs, otherModel, noBlock, fromFile, pinned := r.issues[0].key, r.issues[1].key, r.issues[2].key, r.issues[3].key, r.issues[4].key

	r.on(runs)
	r.planRoleRefused("plan.md", planWithProber(planProberModel, true))
	r.makePlanRoleCreatable()
	if status, body := r.registerPlan(r.document("plan.md", planWithProber(planProberModel, true)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan with the role block prober = %d %s, want 200", runs, status, body)
	}
	if err := r.walkImplementerProber(); err != nil {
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
	if err := r.walkImplementerThen(planFuzzer, planProberModel, planFuzzerPrompt); err != nil {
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

// A role a block of the plan in force defines is no role a role file gave it: a later version
// that drops the block reads the role's file, and is judged with the role the file defines, never
// with the block's role the plan in force records. On each of two issues, version 1 defines
// fuzzer by a block (type testing, the block's prompt) for task b, `implementer fuzzer`, which
// waits on task a, and version 2 drops the block. Where the repository's file defines fuzzer (type
// review, the file's prompt), version 2 is taken and the plan in force defines fuzzer as the file
// does. Where the repository holds no file for fuzzer, version 2 is refused, naming fuzzer and the
// three places a role comes from, and the plan in force still defines fuzzer as the block did.
func TestAVersionThatDropsARoleBlockReadsTheRoleFile(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	const blockPrompt, filePrompt = "# Fuzzer by its block", "# Fuzzer by its file"
	fuzzerFile := atomic.Pointer[string]{}
	fuzzerFile.Store(new("---\ntype: review\n---\n" + filePrompt + "\n"))
	r := newPlanRolesRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 2,
		servingRoleFile(planFuzzer, func() string { return *fuzzerFile.Load() }))
	withFile, withoutFile := r.issues[0].key, r.issues[1].key
	r.makePlanRoleCreatable()
	// dropBlock registers version 1 of key's plan, with fuzzer's block, then version 2 without it,
	// and answers register_plan's answer to version 2 and the fuzzer the plan in force then defines.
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

// proberLaunched says whether the latest launch of prober on the walk's issue names model, holds
// prompt in its launch prompt, commits as bot, the bot of the App it acts as, and says whether it
// is the role the issue's plan defines (planRole). The error names the first of them that does
// not hold.
func (r *planRolesRig) proberLaunched(model, prompt, bot string, planRole bool) error {
	r.t.Helper()
	spec := lastLaunch(r.t, r.rt, r.worker(planProber).token)
	if spec.PlanRole != planRole {
		return fmt.Errorf("the prober's spawn spec says it is the plan's role: %t, want %t", spec.PlanRole, planRole)
	}
	if spec.Model != model {
		return fmt.Errorf("the prober's spawn spec names the model %q, want %s", spec.Model, model)
	}
	composed, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		return fmt.Errorf("compose the prober's launch prompt: %w", err)
	}
	if !strings.Contains(composed, prompt) {
		return fmt.Errorf("the prober's launch prompt lacks %q:\n%s", prompt, composed)
	}
	if got := spec.Env["GIT_AUTHOR_NAME"]; got != bot {
		return fmt.Errorf("the prober commits as %q, want %s", got, bot)
	}
	return nil
}

// An issue that ran before a plan could define a role goes on under this release. The store holds
// every migration below plan_roles, applied by hand (storeBelow), and the record of one issue
// whose owner's plan `implementer tester reviewer` stands at step 2, the implementer's step done
// and the tester's claim a launch the earlier daemon began (seedEarlierReleaseIssue). This release's
// migrations then run on it, plan_roles among them, as a deploy runs them, and the whole daemon
// boots on it. The tester's pass moves task a to step 3, the reviewer starts with the task of step 3
// of 3, and plan_roles holds no row of the issue: the plan of the release before stays a plan that
// defines no role.
//
// The fault: a daemon that needs a plan_roles row of the plan in force could not read the issue's
// plan, since that plan has none, and the issue would not go on. The control is a mutation of the
// release's code, run by hand: record.Postgres.Plan failing where the generation's plan has no
// plan_roles row; the daemon's boot then fails at its read of the issue's plan, and the test fails
// before the tester's pass.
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

// walkImplementerProber is the walk of `implementer prober` on the walk's issue, with the role
// block's model and prompt (walkImplementerThen).
func (r *planRolesRig) walkImplementerProber() error {
	r.t.Helper()
	return r.walkImplementerThen(planProber, planProberModel, planProberPrompt)
}

// walkImplementerThen is the walk of `implementer <role>` on the walk's issue: its gate opens at
// implementing, the implementer works its step, role launches with model and a prompt that holds
// prompt between the two parts Legion puts around the prompt of a role outside Legion's six
// (prompts.Composer.ComposeStep), its task names the issue, the task's text and the implementer's
// report, and its completion, the verdict pass with its commit, as every role outside Legion's six
// reports its step, moves the issue to merging with the retro beside the merge (lastStepInto), and
// the retro and the merge then run to done. The error names the first thing that does not hold.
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
	// The part ComposeStep puts before a role's prompt and the part it puts after it, in the
	// snapshot the daemon booted from below its state directory, which this read leaves as it is
	// (prompts.New writes no part that already holds its text).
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

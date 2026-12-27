package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	planDoc  = "6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80"
	childDoc = "7b2e1d4f-3c8e-4f6b-8d92-4e5f6a7b8c91"
)

func taskBlock(id, steps string) dispatch.DocumentBlock {
	attributes := map[string]string{}
	if steps != "" {
		attributes["steps"] = steps
	}
	return dispatch.DocumentBlock{ID: id, Type: plan.TaskBlockType, Attributes: attributes, Text: "Do the change."}
}

func planHarness(t *testing.T, adjust ...func(*Options)) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h, facts, statuses := newArchitectHarnessGating(t, nil, nil, nil, adjust...)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	statuses.documents = map[string]string{planDoc: "LEGION-208", childDoc: "LEGION-209"}
	statuses.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 9}, childDoc: {State: "none", LatestVersion: 3}}
	statuses.plans = map[string]dispatch.DocumentVersion{}
	return h, facts, statuses
}

func (r *statusRecorder) givePlan(artifactID string, version int, blocks ...dispatch.DocumentBlock) {
	r.plans[planVersion(artifactID, version)] = dispatch.DocumentVersion{ArtifactID: artifactID, IssueKey: r.documents[artifactID], Version: version, Blocks: blocks}
}

func registerPlan(h *harness, grant, issue, artifactID string, version int) *httptest.ResponseRecorder {
	return h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": grant, "issue": issue, "artifactId": artifactID, "version": version,
	}, nil)
}

func assertPlanRefused(t *testing.T, recorder *httptest.ResponseRecorder, reasons ...PlanReason) {
	t.Helper()
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", recorder.Code, recorder.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, recorder, &refusal)
	texts := make([]string, len(reasons))
	for i, reason := range reasons {
		texts[i] = reason.Reason
	}
	want := PlanRefusal{Code: "PLAN_REFUSED", Error: "Legion refused this plan and recorded nothing: " + strings.Join(texts, " "), Reasons: reasons}
	if !reflect.DeepEqual(refusal, want) {
		t.Fatalf("refusal = %+v, want %+v", refusal, want)
	}
}

func givenPlan(issue string, generation uint64, by claim.Token, artifactID string, version int, steps ...plan.Step) intake.PlanGiven {
	return intake.PlanGiven{Issue: issue, Generation: generation, GivenBy: by, Plan: plan.Plan{ArtifactID: artifactID, Version: version,
		Tasks: []plan.Task{{ID: "a", Steps: steps, Text: "Do the change."}}}}
}

var implementerReviewer = []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}

func TestRegisterPlanRefusesToMakeTheTesterAnImplementationRole(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	tester := dispatch.DocumentBlock{ID: "tester", Type: plan.RoleBlockType,
		Attributes: map[string]string{"type": "implementation"}, Text: "Implement the change."}
	w.h.handoffs.givePlan(childDoc, 1, tester, taskBlock("a", "implementer tester"))
	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
	if answer.Code != http.StatusConflict {
		t.Fatalf("the redefined tester's plan returned %d, want 409: %s", answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if refusal.Code != "PLAN_REFUSED" {
		t.Fatalf("the redefined tester's refusal code = %q, want PLAN_REFUSED", refusal.Code)
	}
	if versions, tasks := w.versionsOf(t, 1), w.tasksOf(t, 1); len(versions) != 0 || len(tasks) != 0 {
		t.Fatalf("the refused plan recorded versions %+v and tasks %v", versions, tasks)
	}

	w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", "implementer reviewer"))
	answer = registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
	if answer.Code != http.StatusOK {
		t.Fatalf("the implementer's plan returned %d: %s", answer.Code, answer.Body)
	}
	if versions := w.versionsOf(t, 1); !reflect.DeepEqual(versions, []versionRow{ownersVersion(2, w.root)}) {
		t.Fatalf("recorded plan versions = %+v, want version 2", versions)
	}
	var count int
	var role, typ string
	err := w.h.store.Pool().QueryRow(t.Context(), `select count(*), coalesce(min(role) filter (where position = 1), ''),
		coalesce(min(type) filter (where position = 1), '')
		from plan_steps where issue = 'LEGION-209' and generation = 1 and task = 'a'`).Scan(&count, &role, &typ)
	if err != nil {
		t.Fatalf("read the recorded steps: %v", err)
	}
	if count != 2 || role != "implementer" || typ != "implementation" {
		t.Fatalf("recorded steps: count %d, step 1 role %q, type %q; want two steps, the first the implementer's, of the type implementation", count, role, typ)
	}
}

func TestRegisterPlanTakesAPlanAndRefusesWithReasons(t *testing.T) {
	t.Parallel()
	planVersionsHarness := func(t *testing.T) (*harness, *factRecorder, liveClaim, liveClaim) {
		t.Helper()
		h, facts, statuses := planHarness(t)
		architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
		worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		statuses.givePlan(planDoc, 1, taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer"))
		statuses.givePlan(planDoc, 2, taskBlock("a", "implementer prober reviewer"))
		statuses.givePlan(planDoc, 3, taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer prober reviewer"))
		statuses.givePlan(planDoc, 4, taskBlock("a", "implementer reviewer"))
		statuses.givePlan(planDoc, 5, taskBlock("a", ""))
		statuses.givePlan(planDoc, 6, taskBlock(plan.DefaultTask, ""), taskBlock("a", "implementer reviewer"))
		statuses.givePlan(planDoc, 7, taskBlock("a", "implementer reviewer"), needing(taskBlock("b", "implementer reviewer"), "a"))
		return h, facts, architect, worker
	}

	t.Run("the refused registrations", func(t *testing.T) {
		h, facts, architect, worker := planVersionsHarness(t)
		refused(t, registerPlan(h, worker.grant(t), "LEGION-208", planDoc, 4), http.StatusForbidden, "ARCHITECT_REQUIRED")
		refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 10), http.StatusConflict, "VERSION_NOT_IN_DISPATCH",
			"Dispatch shows "+planDoc+" at version 9, not 10; give register_plan a version that Dispatch has")
		twoSinks := PlanReason{Reason: "the plan has 2 tasks that no task needs (a, b), and this release allows only one such task. This release of Legion does not carry it out yet."}
		twoMerges := PlanReason{Reason: "the plan has 2 tasks that merge (a, b), and this release merges one task of an issue. This release of Legion does not carry it out yet."}
		t.Run("version 1", func(t *testing.T) {
			assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), twoSinks, twoMerges)
		})
		t.Run("version 2", func(t *testing.T) {
			assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 2),
				PlanReason{Task: "a", Reason: "step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."})
		})
		t.Run("version 3", func(t *testing.T) {
			assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 3), twoSinks, twoMerges,
				PlanReason{Task: "b", Reason: "step 2 of task b names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."})
		})
		t.Run("version 6", func(t *testing.T) {
			assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 6),
				PlanReason{Reason: "the plan has 2 tasks that no task needs (a, default), and this release allows only one such task. This release of Legion does not carry it out yet."},
				PlanReason{Reason: "the plan has 2 tasks that merge (a, default), and this release merges one task of an issue. This release of Legion does not carry it out yet."})
		})
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("refused registrations recorded %#v, want nothing", got)
		}
	})

	t.Run("the taken versions", func(t *testing.T) {
		h, facts, architect, _ := planVersionsHarness(t)
		for range 2 {
			taken := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4)
			if taken.Code != http.StatusOK || strings.TrimSpace(taken.Body.String()) != `{"plan":{"version":4,"added":[],"tasks":[{"id":"a","steps":["implementer","reviewer"],"needs":[]}]}}` {
				t.Fatalf("register version 4 = %d %s, want 200 with its one task and two steps", taken.Code, taken.Body)
			}
		}
		if bare := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 5); bare.Code != http.StatusOK ||
			strings.TrimSpace(bare.Body.String()) != `{"plan":{"version":5,"added":[],"tasks":[{"id":"a","steps":[],"needs":[]}]}}` {
			t.Fatalf("register version 5 = %d %s, want 200 with task a naming no step", bare.Code, bare.Body)
		}
		const several = `{"plan":{"version":7,"added":[],"tasks":[{"id":"a","steps":["implementer","reviewer"],"needs":[]},` +
			`{"id":"b","steps":["implementer","reviewer"],"needs":["a"]}]}}`
		if taken := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 7); taken.Code != http.StatusOK || strings.TrimSpace(taken.Body.String()) != several {
			t.Fatalf("register version 7 = %d %s, want 200 with %s: b needs a, and b alone is a task that no task needs", taken.Code, taken.Body, several)
		}
		want := []intake.Fact{
			givenPlan("LEGION-208", 1, architect.token, planDoc, 4, implementerReviewer...),
			givenPlan("LEGION-208", 1, architect.token, planDoc, 4, implementerReviewer...),
			givenPlan("LEGION-208", 1, architect.token, planDoc, 5),
		}
		got := facts.recorded()
		if len(got) != len(want)+1 || !reflect.DeepEqual(got[:len(want)], want) {
			t.Fatalf("facts = %#v, want %#v and then version 7's: one for each registration, version 4's second among them", got, want)
		}
		if seven, ok := got[len(want)].(intake.PlanGiven); !ok || seven.Plan.Version != 7 || len(seven.Plan.Tasks) != 2 ||
			seven.Plan.Tasks[1].ID != "b" || !slices.Equal(seven.Plan.Tasks[1].Needs, []string{"a"}) {
			t.Fatalf("the fact of version 7 = %#v, want its tasks a and b, b needing a", got[len(want)])
		}
		assertProcessedEvent(t, h, "plan:LEGION-208:1:"+planDoc+":4")
	})
}

func roleBlock(name string, typ plan.Type) dispatch.DocumentBlock {
	return dispatch.DocumentBlock{ID: name, Type: plan.RoleBlockType, Attributes: map[string]string{"type": string(typ)}, Text: "# " + name}
}

func TestRegisterPlanJudgesAgainstTheServersDeployment(t *testing.T) {
	t.Parallel()
	readsBeforeTheImplementer := PlanReason{Task: "a", Reason: "step 1 of task a names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of the issue's plan that reports pass or fail needs none. This release of Legion does not carry it out yet."}
	checkerUndefined := PlanReason{Task: "a", Reason: "step 2 of task a names the role checker, which neither Legion, the plan nor the repository's .legion/roles defines."}
	legions := plan.Deployment{Roles: plan.BuiltinRoles()}
	for _, tc := range []struct {
		name       string
		deployment plan.Deployment
		steps      string
		roles      []dispatch.DocumentBlock
		refused    []PlanReason
	}{
		{"checker the plan defines", legions, "implementer checker", []dispatch.DocumentBlock{roleBlock("checker", plan.TypeTesting)}, nil},
		{"checker nobody defines", legions, "implementer checker", nil, []PlanReason{checkerUndefined}},
		{"a review before the implementer", legions, "reviewer implementer tester", nil, []PlanReason{readsBeforeTheImplementer}},
		{"checker with no deployment given", plan.Deployment{}, "implementer checker", nil, []PlanReason{checkerUndefined}},
		{"a review before the implementer with no deployment given", plan.Deployment{}, "reviewer implementer tester", nil, []PlanReason{readsBeforeTheImplementer}},
		{"implementer reviewer with no deployment given", plan.Deployment{}, "implementer reviewer", nil, nil},
		{"a coder after the implementer", legions, "implementer coder reviewer", []dispatch.DocumentBlock{roleBlock("coder", plan.TypeImplementation)},
			[]PlanReason{{Task: "a", Reason: "task a names coder at step 2, a step of the type implementation after the step implementer at step 1, and Legion's retro is done by the implementer in this release. This release of Legion does not carry it out yet."}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses := planHarness(t)
			h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
				OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
				Handlers: []intake.Handler{facts}, Dispatch: statuses, Deployment: tc.deployment}).Handler
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			statuses.givePlan(planDoc, 4, append(tc.roles, taskBlock("a", tc.steps))...)

			answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4)

			if tc.refused != nil {
				assertPlanRefused(t, answer, tc.refused...)
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("register %s = %d %s, want 200", tc.steps, answer.Code, answer.Body)
			}
		})
	}
}

var fuzzer = plan.PlanRole{Name: "fuzzer", Type: plan.TypeTesting, Model: "fuzz-model", Prompt: "# Fuzzer\n\nFuzz the parser.\n"}

func TestFilePinnedKeepsOnlyRepositoryRoles(t *testing.T) {
	t.Parallel()
	storedCritic := plan.PlanRole{Name: "critic", Type: plan.TypeTesting, Prompt: "Stored critic"}
	recorded := []plan.PlanRole{storedCritic, fuzzer}
	blocks := []plan.PlanRole{{Name: "critic", Type: plan.TypeTesting, Prompt: "Block critic"}}
	if got, want := filePinned(recorded, blocks), map[string]plan.PlanRole{"fuzzer": fuzzer}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filePinned = %+v, want %+v", got, want)
	}
}

type repositoryRolesRead struct {
	issue string
	names []string
}

type rolesReader = func(ctx context.Context, issue string, names []string) ([]plan.PlanRole, map[string]plan.Refusal, error)

func TestRegisterPlanTakesARoleARepositorysFileDefines(t *testing.T) {
	t.Parallel()
	undefined := PlanReason{Task: "a", Reason: "step 2 of task a names the role fuzzer, which neither Legion, the plan nor the repository's .legion/roles defines."}
	answering := func(roles []plan.PlanRole, refused map[string]plan.Refusal, err error) rolesReader {
		return func(context.Context, string, []string) ([]plan.PlanRole, map[string]plan.Refusal, error) {
			return roles, refused, err
		}
	}
	give := func(t *testing.T, steps string, roles rolesReader, blocks ...dispatch.DocumentBlock) (*httptest.ResponseRecorder, []intake.Fact, []repositoryRolesRead, liveClaim) {
		h, facts, statuses := planHarness(t)
		var reads []repositoryRolesRead
		var read rolesReader
		if roles != nil {
			read = func(ctx context.Context, issue string, names []string) ([]plan.PlanRole, map[string]plan.Refusal, error) {
				reads = append(reads, repositoryRolesRead{issue: issue, names: names})
				return roles(ctx, issue, names)
			}
		}
		listed := plan.Deployment{Roles: plan.BuiltinRoles(), Models: []string{"fuzz-model"}, ModelsShown: []string{"fuzz-model"}}
		h.handler = NewServer("127.0.0.1", 8437, Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
			OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
			Handlers: []intake.Handler{facts}, Dispatch: statuses, Deployment: listed, RepositoryRoles: read}).Handler
		architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
		statuses.givePlan(planDoc, 4, append([]dispatch.DocumentBlock{taskBlock("a", steps)}, blocks...)...)
		answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4)
		return answer, facts.recorded(), reads, architect
	}
	const noRole = ".legion/roles/fuzzer.md of acme/widgets at 7a1c0de5 defines no role: its front matter names no type."

	t.Run("a role the file defines", func(t *testing.T) {
		answer, facts, reads, architect := give(t, "implementer fuzzer", answering([]plan.PlanRole{fuzzer}, nil, nil))
		if answer.Code != http.StatusOK {
			t.Fatalf("register implementer fuzzer = %d %s, want 200", answer.Code, answer.Body)
		}
		want := givenPlan("LEGION-208", 1, architect.token, planDoc, 4, plan.Step{Role: "implementer"}, plan.Step{Role: "fuzzer"})
		want.Plan.Roles = []plan.PlanRole{fuzzer}
		if !reflect.DeepEqual(facts, []intake.Fact{want}) {
			t.Fatalf("facts = %#v, want %#v: the plan with the role the repository's file defines", facts, want)
		}
		if wantReads := []repositoryRolesRead{{issue: "LEGION-208", names: []string{"fuzzer"}}}; !reflect.DeepEqual(reads, wantReads) {
			t.Fatalf("reads of the repository's roles = %+v, want %+v", reads, wantReads)
		}
	})
	t.Run("a role the file defines on a model the deployment does not list", func(t *testing.T) {
		unlisted := fuzzer
		unlisted.Model = "other-model"
		answer, facts, _, _ := give(t, "implementer fuzzer", answering([]plan.PlanRole{unlisted}, nil, nil))
		assertPlanRefused(t, answer, PlanReason{Task: "a", Reason: "step 2 of task a names the role fuzzer, whose model other-model the deployment does not list; it lists fuzz-model."})
		if len(facts) != 0 {
			t.Fatalf("facts = %#v, want none", facts)
		}
	})
	t.Run("a file that defines no role", func(t *testing.T) {
		answer, facts, _, _ := give(t, "implementer fuzzer", answering(nil, map[string]plan.Refusal{"fuzzer": {Reason: noRole}}, nil))
		assertPlanRefused(t, answer, PlanReason{Reason: noRole})
		if len(facts) != 0 {
			t.Fatalf("facts = %#v, want none", facts)
		}
	})
	t.Run("a file that defines no role is answered with the plan's other reasons", func(t *testing.T) {
		prober := plan.PlanRole{Name: "prober", Type: plan.TypeTesting, Model: "other-model", Prompt: "# Prober\n"}
		answer, facts, _, _ := give(t, "implementer fuzzer prober",
			answering([]plan.PlanRole{prober}, map[string]plan.Refusal{"fuzzer": {Reason: noRole}}, nil))
		assertPlanRefused(t, answer,
			PlanReason{Task: "a", Reason: "step 3 of task a names the role prober, whose model other-model the deployment does not list; it lists fuzz-model."},
			PlanReason{Reason: noRole})
		if len(facts) != 0 {
			t.Fatalf("facts = %#v, want none", facts)
		}
	})
	t.Run("a cause of the plan's own is answered before any role file is read", func(t *testing.T) {
		answer, facts, reads, _ := give(t, "tester implementer fuzzer", answering([]plan.PlanRole{fuzzer}, nil, nil))
		assertPlanRefused(t, answer, PlanReason{Task: "a", Reason: "step 1 of task a names tester, and no step before it names the role implementer, " +
			"whose pull request tester reads; a role of the issue's plan that reports pass or fail needs none. This release of Legion does not carry it out yet."})
		if len(facts) != 0 || len(reads) != 0 {
			t.Fatalf("facts = %#v and reads of the repository's roles %+v, want neither", facts, reads)
		}
	})
	t.Run("a step name of a second agent is named, not defined, before any read", func(t *testing.T) {
		answer, facts, reads, _ := give(t, "implementer planner-2", answering(nil, nil, nil))
		assertPlanRefused(t, answer, PlanReason{Reason: "the plan names the role planner-2, the name Legion gives a second or later agent of the role planner, " +
			"so an agent of each role would hold one claim."})
		if len(facts) != 0 || len(reads) != 0 {
			t.Fatalf("facts = %#v and reads of the repository's roles %+v, want neither", facts, reads)
		}
	})
	t.Run("a read that fails", func(t *testing.T) {
		answer, facts, _, _ := give(t, "implementer fuzzer", answering(nil, nil, errors.New("GitHub answered 502")))
		refusedSaying(t, answer, http.StatusBadGateway, "REPOSITORY_READ_FAILED",
			"could not read the role files of LEGION-208's repository (GitHub answered 502); nothing was recorded: retry register_plan")
		if len(facts) != 0 {
			t.Fatalf("facts = %#v, want none", facts)
		}
	})
	critic := roleBlock("critic", plan.TypeTesting)
	critic.Attributes["model"] = "fuzz-model"
	t.Run("a key that names one agent for a role of a block and a role of a file, both on one model", func(t *testing.T) {
		answer, facts, reads, _ := give(t, "implementer fuzzer:k critic:k", answering([]plan.PlanRole{fuzzer}, nil, nil), critic)
		if answer.Code != http.StatusOK || len(facts) != 1 || len(reads) != 1 {
			t.Fatalf("register implementer fuzzer:k critic:k, fuzzer's file and critic's block both on fuzz-model = %d %s, %d facts, reads %+v; want 200, one fact and one read",
				answer.Code, answer.Body, len(facts), reads)
		}
	})
	t.Run("control: the file names no model", func(t *testing.T) {
		unnamed := fuzzer
		unnamed.Model = ""
		answer, facts, _, _ := give(t, "implementer fuzzer:k critic:k", answering([]plan.PlanRole{unnamed}, nil, nil), critic)
		assertPlanRefused(t, answer, PlanReason{Task: "a", Reason: "the key k names one agent for fuzzer at step 2 of task a and critic at step 3 of task a, " +
			"whose roles run on two models (the default model, fuzz-model); one agent runs on one model."})
		if len(facts) != 0 {
			t.Fatalf("facts = %#v, want none", facts)
		}
	})
	t.Run("a file that defines no role on a key is answered by its own reason alone", func(t *testing.T) {
		answer, facts, _, _ := give(t, "implementer fuzzer:k critic:k", answering(nil, map[string]plan.Refusal{"fuzzer": {Reason: noRole}}, nil), critic)
		assertPlanRefused(t, answer, PlanReason{Reason: noRole})
		if len(facts) != 0 {
			t.Fatalf("facts = %#v, want none", facts)
		}
	})
	t.Run("a key's conflict between two roles of blocks is answered before any read", func(t *testing.T) {
		linter := roleBlock("linter", plan.TypeTesting)
		answer, facts, reads, _ := give(t, "implementer critic:k linter:k fuzzer:k", answering([]plan.PlanRole{fuzzer}, nil, nil), critic, linter)
		assertPlanRefused(t, answer, PlanReason{Task: "a", Reason: "the key k names one agent for critic at step 2 of task a and linter at step 3 of task a, " +
			"whose roles run on two models (fuzz-model, the default model); one agent runs on one model."})
		if len(facts) != 0 || len(reads) != 0 {
			t.Fatalf("facts = %#v and reads of the repository's roles %+v, want neither", facts, reads)
		}
	})
	t.Run("control: no file defines fuzzer", func(t *testing.T) {
		answer, facts, reads, _ := give(t, "implementer fuzzer", answering(nil, nil, nil))
		assertPlanRefused(t, answer, undefined)
		if len(facts) != 0 || len(reads) != 1 {
			t.Fatalf("facts = %#v and %d reads of the repository's roles, want no fact and one read", facts, len(reads))
		}
	})
	t.Run("control: no reader of the repository's roles", func(t *testing.T) {
		answer, facts, _, _ := give(t, "implementer fuzzer", nil)
		assertPlanRefused(t, answer, undefined)
		if len(facts) != 0 {
			t.Fatalf("facts = %#v, want none", facts)
		}
	})
}

type planReadFailing struct {
	record.Store
	facts         *factRecorder
	before, after bool
	seen          int
}

func (p *planReadFailing) Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*record.StoredPlan, error) {
	recorded := len(p.facts.recorded())
	afterFact := recorded > p.seen
	p.seen = recorded
	if afterFact && p.after || !afterFact && p.before {
		return nil, errors.New("the read of the plan failed")
	}
	return p.Store.Plan(ctx, tx, issue, generation)
}

func planReadFailingServer(h *harness, facts *factRecorder, statuses *statusRecorder, records record.Store) http.Handler {
	return NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{facts}, Dispatch: statuses,
	}).Handler
}

func TestARegistrationWhoseReadOfThePlanInForceFailsRecordsNothing(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	records := &planReadFailing{Store: record.NewStore(), facts: facts, before: true}
	h.handler = planReadFailingServer(h, facts, statuses, records)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.givePlan(planDoc, 4, taskBlock("a", "implementer reviewer"))
	const unread = "Legion could not read the plan in force of LEGION-208, which a later version is compared with; nothing was recorded. Give register_plan the same version again"

	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4), http.StatusInternalServerError, "RECORD_UNAVAILABLE", unread)
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts after the registration whose read of the plan in force failed = %#v, want none", got)
	}
	records.before = false
	if again := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4); again.Code != http.StatusOK {
		t.Fatalf("the retry once the read works = %d %s, want 200", again.Code, again.Body)
	}
	if got, want := facts.recorded(), []intake.Fact{givenPlan("LEGION-208", 1, architect.token, planDoc, 4, implementerReviewer...)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("facts after the retry = %#v, want %#v", got, want)
	}
}

func TestARegistrationWhoseReadOfTheRecordFailsIsAnsweredRecordUnavailable(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	records := &planReadFailing{Store: record.NewStore(), facts: facts, after: true}
	h.handler = planReadFailingServer(h, facts, statuses, records)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.givePlan(planDoc, 4, taskBlock("a", "implementer reviewer"))
	const unread = "Legion took version 4 of the plan, but could not read what it added and where its tasks stand; give register_plan the same version again to read them"
	given := []intake.Fact{givenPlan("LEGION-208", 1, architect.token, planDoc, 4, implementerReviewer...)}

	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4), http.StatusInternalServerError, "RECORD_UNAVAILABLE", unread)
	if got := facts.recorded(); !reflect.DeepEqual(got, given) {
		t.Fatalf("facts after the first registration = %#v, want %#v: the version is taken though its answer could not be read", got, given)
	}
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4), http.StatusInternalServerError, "RECORD_UNAVAILABLE", unread)
	records.after = false
	const taken = `{"plan":{"version":4,"added":[],"tasks":[{"id":"a","steps":["implementer","reviewer"],"needs":[]}]}}`
	if again := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4); again.Code != http.StatusOK || strings.TrimSpace(again.Body.String()) != taken {
		t.Fatalf("the retry once the read works = %d %s, want 200 with its one task", again.Code, again.Body)
	}
	if got, want := facts.recorded(), slices.Repeat(given, 3); !reflect.DeepEqual(got, want) {
		t.Fatalf("facts = %#v, want %#v: one for each registration of the one version", got, want)
	}
}

func TestRegisterPlanWritesEveryTasksStepsAsAList(t *testing.T) {
	t.Parallel()
	answer := PlanRegisterResponse{Plan: registeredPlan(plan.Plan{ArtifactID: planDoc, Version: 7,
		Tasks: []plan.Task{{ID: "a"}, {ID: "b", Steps: []plan.Step{{Role: "implementer"}}}}}, nil, nil)}
	for _, tc := range []struct {
		contract int
		want     string
	}{
		{OwnerPlanContract, `{"plan":{"version":7,"tasks":[{"id":"a","steps":[]},{"id":"b","steps":["implementer"]}]}}`},
		{entryNumber(severalTasksContract), `{"plan":{"version":7,"added":[],"tasks":[{"id":"a","steps":[],"needs":[]},{"id":"b","steps":["implementer"],"needs":[]}]}}`},
	} {
		shaped, _ := shapeAnswer(AnswerPlanRegister, answer, tc.contract, tc.contract)
		encoded, err := json.Marshal(shaped)
		if err != nil {
			t.Fatalf("marshal the answer: %v", err)
		}
		if string(encoded) != tc.want {
			t.Errorf("register_plan answers contract %d %s, want %s: every task carries `steps`, and from the several-tasks entry `needs` and the plan `added`, each a list and never null",
				tc.contract, encoded, tc.want)
		}
	}
}

func TestRegisterPlanNamesTheActEachRunningTaskStandsAt(t *testing.T) {
	t.Parallel()
	running := []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, Role: claim.RoleReviewer}}
	answer := PlanRegisterResponse{Plan: registeredPlan(plan.Plan{ArtifactID: planDoc, Version: 3, Tasks: []plan.Task{
		{ID: "a", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}}, {ID: "b"}}}, running, nil)}
	shaped, _ := shapeAnswer(AnswerPlanRegister, answer, entryNumber(runningStepContract), entryNumber(runningStepContract))
	encoded, err := json.Marshal(shaped)
	if err != nil {
		t.Fatalf("marshal the answer: %v", err)
	}
	const want = `{"plan":{"version":3,"tasks":[{"id":"a","steps":["implementer","reviewer"],"running":[` +
		`{"kind":"step","place":2,"role":"reviewer"}]},{"id":"b","steps":[]}]}}`
	if string(encoded) != want {
		t.Errorf("register_plan answers %s,\nwant %s: the act task a stands at, and no `running` on task b", encoded, want)
	}
}

func servedVersion(t *testing.T, name string, status int, artifactID string) (dispatch.DocumentVersion, error) {
	t.Helper()
	body := dispatchtest.VersionBlocksFixture(t, name)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/artifacts/" + artifactID + "/versions/1":
			w.WriteHeader(status)
			_, _ = w.Write(body)
		case "/api/v1/artifacts/" + artifactID:
			_, _ = w.Write([]byte(`{"id":"` + artifactID + `","issue_key":"ACME-1","slug":"plan-md"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	return dispatch.New(server.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", nil)).PlanDocument(t.Context(), artifactID, 1)
}

func TestRegisterPlanAnswersADocumentItCannotRead(t *testing.T) {
	t.Parallel()
	var logs testlog.Buffer
	h, facts, statuses := planHarness(t, func(opts *Options) {
		opts.Log = slog.New(slog.NewJSONHandler(&logs, redact.HandlerOptions(nil)))
	})
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.givePlan(planDoc, 1, taskBlock("a", "Implementer!"))
	statuses.givePlan(planDoc, 2, dispatch.DocumentBlock{ID: "note", Type: "callout", Attributes: map[string]string{}, Text: "No task here."})

	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1),
		PlanReason{Reason: `task a: the step "Implementer!" is neither a role nor a role:key, where each matches [a-z][a-z0-9-]*.`})
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 2),
		PlanReason{Reason: "the plan has no task block, so it gives Legion no work."})
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", childDoc, 1), http.StatusNotFound, "ARTIFACT_NOT_ON_ISSUE",
		childDoc+" is not a document of LEGION-208")
	statuses.planErr = dispatch.ErrNoBlocks
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), http.StatusBadGateway, "PLAN_UNREADABLE",
		"Dispatch gave version 1 of "+planDoc+" without its blocks, so Legion cannot read a plan from it: that Dispatch predates the plan's blocks. "+
			"Nothing was recorded; give the plan again once Dispatch is upgraded")
	const privateCode = "SYNTHETIC_TEST_CREDENTIAL_UPSTREAM_CODE"
	const privateBody = "SYNTHETIC-TEST-CREDENTIAL-UPSTREAM-BODY"
	assertReadFailure := func(causes ...string) {
		t.Helper()
		before := logs.Len()
		refusal := refused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), http.StatusBadGateway, "DISPATCH_FAILED")
		for _, part := range append([]string{planDoc + " at version 1", "retry", "register_plan"}, causes...) {
			if !strings.Contains(refusal, part) {
				t.Errorf("the refusal %q does not name %q", refusal, part)
			}
		}
		logged := logs.String()[before:]
		if got := strings.Count(logged, `"level":"WARN"`); got != 1 {
			t.Errorf("the failed read wrote %d warnings, want one", got)
		}
		for _, part := range append([]string{`"artifact":"` + planDoc + `"`, `"version":1`}, causes...) {
			if !strings.Contains(logged, part) {
				t.Errorf("the log %q does not name %q", logged, part)
			}
		}
		for _, private := range []string{"fixture-password", privateCode, privateBody} {
			if strings.Contains(refusal, private) || strings.Contains(logged, private) {
				t.Error("the Dispatch read failure exposed a synthetic credential")
			}
		}
	}
	statuses.planErr = &dispatch.TransientError{Err: syscall.ECONNRESET}
	assertReadFailure("connection reset")
	statuses.planErr = fmt.Errorf("GET https://fixture-user:fixture-password@example.test/version: %w", context.DeadlineExceeded)
	assertReadFailure("context deadline exceeded")
	statuses.planErr = &dispatch.Error{Status: http.StatusServiceUnavailable, Code: privateCode, Message: privateBody}
	assertReadFailure("503")
	if _, statuses.planErr = servedVersion(t, "older-build-newer-content.json", http.StatusConflict, planDoc); statuses.planErr == nil {
		t.Fatal("the real client read the older build's refusal as a version")
	}
	assertReadFailure("409", "DOC_NEWER_CONTENT")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("unreadable documents recorded %#v, want nothing", got)
	}
	statuses.planErr = nil
	statuses.givePlan(planDoc, 1, taskBlock("a", "implementer reviewer"))
	retried := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1)
	if retried.Code != http.StatusOK {
		t.Fatalf("registration after Dispatch recovered answered %d: %s", retried.Code, retried.Body)
	}
	var answer PlanRegisterResponse
	decodeInto(t, retried, &answer)
	if answer.Plan.Version != 1 || len(answer.Plan.Tasks) != 1 || answer.Plan.Tasks[0].ID != "a" {
		t.Fatalf("registration after Dispatch recovered answered %+v, want version 1 with task a", answer)
	}
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("registration after Dispatch recovered recorded %d facts, want one", len(got))
	}
}

func TestRegisterPlanRefusesAVersionDispatchServesAsAStoredFile(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/artifacts/"+planDoc+"/versions/1" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `attachment; filename="plan-v1.md"; filename*=UTF-8''plan-v1.md`)
		_, _ = w.Write([]byte(`{"markdown":"","number":1,"version":{"number":1},"blocks":[]}`))
	}))
	defer dispatchServer.Close()
	read, err := dispatch.New(dispatchServer.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", dispatchServer.Client().Transport)).PlanDocument(t.Context(), planDoc, 1)
	if !errors.Is(err, dispatch.ErrStoredFile) {
		t.Fatalf("the real client read the stored file as %+v, %v; want dispatch.ErrStoredFile", read, err)
	}
	statuses.planErr = err
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), http.StatusConflict, "PLAN_VERSION_STORED_FILE",
		"Dispatch serves version 1 of "+planDoc+" as a stored file's bytes, not as Markdown, so Legion cannot read a plan from it. "+
			"Nothing was recorded; give register_plan a version of the plan written as Markdown")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the stored file recorded %#v, want nothing", got)
	}
}

func TestRegisterPlanReadsEachParentInTheRegisteredDocument(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	parented := func(block dispatch.DocumentBlock, parent string) dispatch.DocumentBlock {
		block.Attributes["parent"] = parent
		return block
	}
	const spec, artifact = "dispatch://LEGION-208/spec#b-a", "dispatch://LEGION-208/artifact/plan-md#b-a"
	elementWithSteps := func(id string) PlanReason {
		return PlanReason{Task: id, Reason: "task block " + id + " is an element of task a: it stands under a, which names no sub-owner. " +
			"Legion does not carry out an element, so an element names no steps, owner, merges or issue, and " + id + " names steps."}
	}
	twoSinks := PlanReason{Reason: "the plan has 2 tasks that no task needs (a, b), and this release allows only one such task. This release of Legion does not carry it out yet."}
	twoMerges := PlanReason{Reason: "the plan has 2 tasks that merge (a, b), and this release merges one task of an issue. This release of Legion does not carry it out yet."}
	statuses.givePlan(planDoc, 1, taskBlock("a", "implementer reviewer"), parented(taskBlock("e1", ""), spec))
	statuses.givePlan(planDoc, 2, taskBlock("a", "implementer reviewer"), parented(taskBlock("e1", "implementer"), spec))
	statuses.givePlan(planDoc, 3, taskBlock("a", "implementer reviewer"), parented(taskBlock("b", "implementer reviewer"), artifact))
	statuses.givePlan(planDoc, 4, taskBlock("a", "implementer reviewer"), parented(taskBlock("b", "implementer reviewer"), "dispatch://LEGION-208/spec#b-gone"))
	statuses.givePlan(planDoc, 5, taskBlock("a", "implementer reviewer"), parented(taskBlock("b", "implementer reviewer"), spec+" "+spec))
	statuses.givePlan(planDoc, 6, parented(taskBlock("a", "implementer reviewer"), "dispatch://LEGION-208/spec#b-b"), parented(taskBlock("b", "implementer reviewer"), spec))

	if taken := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1); taken.Code != http.StatusOK {
		t.Fatalf("register version 1 = %d %s, want 200: e1 is an element of a, which names nothing only a task carries out", taken.Code, taken.Body)
	}
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 2), elementWithSteps("e1"))
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 3), twoSinks, twoMerges)
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4), twoSinks, twoMerges,
		PlanReason{Task: "b", Reason: "task block b names gone as its parent, which no typed block of version 4 of the plan holds. " +
			"Name a typed block of this version in parent, or leave parent out."})
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 5),
		PlanReason{Reason: `task block b: its parent "` + spec + ` ` + spec + `" is not one dispatch:// reference.`})
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 6),
		PlanReason{Reason: "task blocks a, b stand under each other, so none of them has a place in the plan."})

	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 9, Slug: "plan-md"}
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 3), elementWithSteps("b"))

	got := facts.recorded()
	if len(got) != 1 {
		t.Fatalf("facts = %#v, want the one fact of version 1", got)
	}
	given, ok := got[0].(intake.PlanGiven)
	if want := []plan.Element{{ID: "e1", Of: "a", Under: "a"}}; !ok || len(given.Plan.Tasks) != 1 || given.Plan.Tasks[0].ID != "a" || !reflect.DeepEqual(given.Plan.Elements, want) {
		t.Fatalf("the fact of version 1 = %#v, want the one task a and the element %+v", got[0], want)
	}
}

func TestAVersionWithElementsAnswersItsOneTask(t *testing.T) {
	t.Parallel()
	checkRegisterPlanDispatchReads(t, true)
}

func TestRegisterPlanReadsItsDispatchDocument(t *testing.T) {
	t.Parallel()
	checkRegisterPlanDispatchReads(t, false)
	checkRegisterPlanOwnershipReads(t)
}

func checkRegisterPlanOwnershipReads(t *testing.T) {
	t.Helper()
	const (
		issue        = "LEGION-209"
		issueRead    = "GET /api/v2/issues/LEGION-209?exclude=artifacts"
		approvalRead = "GET /api/v1/artifacts/" + planDoc
		versionRead  = approvalRead + "/versions/1?blocks=true&task-identities=true"
		listRead     = "GET /api/v1/issues?project=LEGION"
		marker       = "SYNTHETIC-TEST-CREDENTIAL-ownership-response"
	)
	const versionBody = `{"number":1,"markdown":":::plan_task{#default}\nShip the parser.\n:::","blocks":[{"id":"default","type":"plan_task","from":0,"to":43}]}`
	for _, row := range []struct {
		name        string
		listStatus  int
		issueInList bool
	}{
		{name: "issue read fails and project list omits the issue", listStatus: http.StatusOK},
		{name: "issue read and project list both fail", listStatus: http.StatusBadGateway},
		{name: "the project listing supplies the issue and the plan registers", listStatus: http.StatusOK, issueInList: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			httpServer := registrationDispatchServer(t, func(w http.ResponseWriter, r *http.Request) {
				request := r.Method + " " + r.URL.RequestURI()
				mu.Lock()
				requests = append(requests, request)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch request {
				case issueRead:
					w.WriteHeader(http.StatusServiceUnavailable)
				case listRead:
					if row.listStatus == http.StatusOK {
						if row.issueInList {
							_, _ = w.Write([]byte(`[{"key":"LEGION-209","parent":"LEGION-208","status":"todo"}]`))
							return
						}
						_, _ = w.Write([]byte(`[{"key":"LEGION-208","status":"in_progress"}]`))
						return
					}
					w.WriteHeader(row.listStatus)
				case approvalRead:
					_, _ = w.Write([]byte(`{"issue_key":"LEGION-209","slug":"plan-md","approval":{"state":"draft","latest_version":1}}`))
					return
				case versionRead:
					_, _ = w.Write([]byte(versionBody))
					return
				default:
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(`{"error":"upstream fixture included a credential ` + marker + `"}`))
			})
			var logged lockedLog
			log := slog.New(slog.NewTextHandler(&logged, nil))
			client := dispatch.New(httpServer.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", httpServer.Client().Transport), dispatch.Logs(log))
			h, facts, _ := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
				opts.Dispatch, opts.Log = client, log
			})
			seedTree(t, h, "LEGION-208")
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			if kept := readIssue(t, h, issue); kept != nil {
				t.Fatalf("the ownership fallback needs an unrecorded issue, found %s", issue)
			}
			answer := registerPlan(h, architect.grant(t), issue, planDoc, 1)

			assertDispatchValueOmitted(t, answer, &logged, marker)
			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			wantRequests := []string{issueRead, listRead}
			if row.issueInList {
				wantRequests = append(wantRequests, approvalRead, versionRead, approvalRead)
			}
			if !slices.Equal(gotRequests, wantRequests) {
				t.Errorf("Dispatch requests = %q, want %q", gotRequests, wantRequests)
			}
			issueCause := regexp.QuoteMeta(issueRead) + `[^0-9]*\b503\b`
			if row.issueInList {
				if answer.Code != http.StatusOK {
					t.Errorf("registration = %d %s, want HTTP 200 after the ownership fallback", answer.Code, answer.Body)
				}
				got := facts.recorded()
				if len(got) != 1 {
					t.Errorf("the registration applied %d facts, want one", len(got))
				} else if fact, ok := got[0].(intake.PlanGiven); !ok || fact.Issue != issue {
					t.Errorf("the registration applied %#v, want a plan for %s", got[0], issue)
				}
				warnings := logged.lines("level=WARN")
				if len(warnings) != 1 || !strings.Contains(warnings[0], "register_plan") || !regexp.MustCompile(issueCause).MatchString(warnings[0]) {
					t.Errorf("warnings = %q, want one with the failed ownership GET and its 503 status", warnings)
				}
				return
			}
			want := []string{`\bregister_plan\b`, issueCause}
			if row.listStatus != http.StatusOK {
				want = append(want, regexp.QuoteMeta(listRead)+`[^0-9]*\b502\b`)
			}
			assertRegistrationReadFailure(t, answer, &logged, want...)
			if got := facts.recorded(); len(got) != 0 {
				t.Errorf("the registration applied %d facts, want none", len(got))
			}
		})
	}
}

func registrationDispatchServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func assertRegistrationReadFailure(t *testing.T, answer *httptest.ResponseRecorder, logged *lockedLog, want ...string) {
	t.Helper()
	refusal := refused(t, answer, http.StatusBadGateway, "DISPATCH_FAILED")
	check := func(surface, text string) {
		t.Helper()
		for _, pattern := range want {
			if !regexp.MustCompile(pattern).MatchString(text) {
				t.Errorf("%s lacks %s: %q", surface, pattern, text)
			}
		}
	}
	check("response", refusal)
	if warnings := logged.lines("level=WARN"); len(warnings) != 1 {
		t.Errorf("Dispatch failure warnings = %d, want one", len(warnings))
	} else {
		check("warning", warnings[0])
	}
}

func assertDispatchValueOmitted(t *testing.T, answer *httptest.ResponseRecorder, logged *lockedLog, marker string) {
	t.Helper()
	if strings.Contains(answer.Body.String(), marker) || strings.Contains(fmt.Sprint(answer.Header()), marker) {
		t.Error("the response exposed the synthetic credential")
	}
	if strings.Contains(logged.String(), marker) {
		t.Error("the log exposed the synthetic credential")
	}
}

func checkRegisterPlanDispatchReads(t *testing.T, successOnly bool) {
	t.Helper()
	const (
		issue         = "ACME-1"
		artifact      = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d02"
		artifactPath  = "/api/v1/artifacts/" + artifact
		versionPath   = artifactPath + "/versions/1"
		versionTarget = versionPath + "?blocks=true&task-identities=true"
		approval      = `{"id":"` + artifact + `","issue_key":"ACME-1","slug":"plan-md","approval":{"state":"none","latest_version":1}}`
		fakeSecret    = "SYNTHETIC-TEST-CREDENTIAL-plan-response"
		requestBudget = 10 * time.Second
	)
	versionBody := dispatchtest.VersionBlocksFixture(t, "plan-with-parent.json")
	for _, tc := range []struct {
		name       string
		failedRead int
		path       string
		status     int
		cause      string
		attachment bool
		truncated  bool
	}{
		{name: "registers a version with elements", failedRead: -1},
		{name: "version read reaches its deadline", failedRead: 1, path: versionPath, cause: `\bdeadline (exceeded|expired)\b`},
		{name: "approval read returns a stored file", failedRead: 0, path: artifactPath, status: http.StatusOK, cause: `(?i)\bstored[ -]file\b`, attachment: true},
		{name: "approval read returns 504 with a truncated body", failedRead: 0, path: artifactPath, status: http.StatusGatewayTimeout, cause: `\b504\b`, truncated: true},
		{name: "version read returns 503", failedRead: 1, path: versionPath, status: http.StatusServiceUnavailable, cause: `\b503\b`},
		{name: "artifact metadata read returns 500", failedRead: 2, path: artifactPath, status: http.StatusInternalServerError, cause: `\b500\b`},
	} {
		if (tc.failedRead < 0) != successOnly {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			wantRequests := []string{"GET " + artifactPath, "GET " + versionTarget, "GET " + artifactPath}
			if tc.failedRead >= 0 {
				wantRequests = wantRequests[:tc.failedRead+1]
			}
			deadline := tc.failedRead >= 0 && tc.status == 0
			start := time.Now()
			requestClock := clocktest.New(start)
			canceled := make(chan error, 1)
			wait := testwait.Context(t)
			var mu sync.Mutex
			var requests []string
			dispatchServer := registrationDispatchServer(t, func(w http.ResponseWriter, r *http.Request) {
				target := r.URL.Path
				if query := r.URL.Query().Encode(); query != "" {
					target += "?" + query
				}
				request := r.Method + " " + target
				mu.Lock()
				index := len(requests)
				requests = append(requests, request)
				mu.Unlock()
				if index >= len(wantRequests) || request != wantRequests[index] {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case index == tc.failedRead && deadline:
					if armed := requestClock.Armed(); len(armed) != 1 || !armed[0].Equal(start.Add(requestBudget)) {
						t.Errorf("Dispatch version request armed %v, want a single deadline ten seconds after %s", armed, start)
						canceled <- nil
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					requestClock.Advance(requestBudget)
					select {
					case <-r.Context().Done():
					case <-wait.Done():
					}
					canceled <- r.Context().Err()
				case index == tc.failedRead:
					body := `{"error":"backend authentication failed with token ` + fakeSecret + `"}`
					if tc.attachment {
						w.Header().Set("Content-Disposition", `attachment; filename="synthetic-fixture.md"`)
						body = approval
					}
					if tc.truncated {
						w.Header().Set("Content-Length", fmt.Sprint(len(body)))
						body = strings.TrimSuffix(body, `"}`)
					}
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(body))
				case target == versionTarget:
					_, _ = w.Write(versionBody)
				default:
					_, _ = w.Write([]byte(approval))
				}
			})
			var logged lockedLog
			logger := slog.New(slog.NewTextHandler(&logged, nil))
			client := dispatch.New(dispatchServer.URL, DaemonAPIVersion(),
				dispatch.BearerTransport("dispatch-test-token", dispatchServer.Client().Transport), dispatch.Logs(logger),
				dispatch.WithRequestClock(func(method, path string) clock.Clock {
					if deadline && method == http.MethodGet && strings.HasPrefix(path, versionPath+"?") {
						return requestClock
					}
					return nil
				}))
			h, _, facts := newWorkflowHarnessWith(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()}, func(opts *Options) {
				opts.Dispatch = client
				opts.Log = logger
			})
			seedIssueAt(t, h, issue, phase.Admitted)
			architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
			answer := registerPlan(h, architect.grant(t), issue, artifact, 1)

			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			if !slices.Equal(gotRequests, wantRequests) {
				t.Fatalf("Dispatch requests = %q, want %q", gotRequests, wantRequests)
			}
			if deadline {
				if err := testwait.Receive(t, "the Dispatch version request to disconnect", canceled); !errors.Is(err, context.Canceled) {
					t.Errorf("the Dispatch stub observed %v, want the version request canceled", err)
				}
			}
			var storedArtifact string
			var storedVersion int
			readErr := h.store.Pool().QueryRow(t.Context(), `select artifact_id, version from issue_plans
				where issue = $1 and generation = 1`, issue).Scan(&storedArtifact, &storedVersion)
			if tc.failedRead < 0 {
				assertRegistrationWithElements(t, answer, facts)
				if readErr != nil || storedArtifact != artifact || storedVersion != 1 {
					t.Errorf("stored plan = %q version %d, error %v, want %q version 1", storedArtifact, storedVersion, readErr, artifact)
				}
				return
			}

			assertDispatchValueOmitted(t, answer, &logged, fakeSecret)
			message := refused(t, answer, http.StatusBadGateway, "DISPATCH_FAILED")
			path := `(^|[[:space:]"'=])` + regexp.QuoteMeta(tc.path) + `([?[:space:]"',:]|$)`
			type diagnosticFact struct{ name, pattern string }
			diagnostic := []diagnosticFact{
				{"artifact", regexp.QuoteMeta(artifact)},
				{"version 1", `\b(version["=: ]+|versions/)1\b`},
				{"HTTP method", `\bGET\b`},
				{"Dispatch request path", path},
				{"upstream cause", tc.cause},
			}
			if tc.path == versionPath {
				diagnostic = append(diagnostic,
					diagnosticFact{"block query", `[?&]blocks=true\b`},
					diagnosticFact{"task identity query", `[?&]task-identities=true\b`})
			}
			if deadline {
				diagnostic = append(diagnostic, diagnosticFact{"ten-second request budget", `\b10[[:space:]]*s(ec(ond)?s?)?\b`})
			}
			if tc.truncated {
				diagnostic = append(diagnostic,
					diagnosticFact{"incomplete response body", `(?i)\b(EOF|truncat\w*|incomplete|closed\b.+\b(response|body))\b`})
			}
			assertDiagnostic := func(surface, text string) {
				t.Helper()
				for _, fact := range diagnostic {
					if !regexp.MustCompile(fact.pattern).MatchString(text) {
						t.Errorf("%s omits %s (%s): %q", surface, fact.name, fact.pattern, text)
					}
				}
			}
			assertDiagnostic("response", message)
			if lines := logged.lines("level=WARN"); len(lines) != 1 {
				t.Errorf("got %d Dispatch failure warnings for %s, want one", len(lines), artifact)
			} else {
				assertDiagnostic("log record", lines[0])
			}
			if !errors.Is(readErr, pgx.ErrNoRows) {
				t.Errorf("a failed Dispatch read left %q version %d, database read error %v, want no plan", storedArtifact, storedVersion, readErr)
			}
		})
	}
}

func assertRegistrationWithElements(t *testing.T, answer *httptest.ResponseRecorder, facts *factRecorder) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("register version 1 = %d %s, want 200", answer.Code, answer.Body)
	}
	body := answer.Body.String()
	var registered PlanRegisterResponse
	decodeInto(t, answer, &registered)
	added, needs := []string{"default"}, []string{}
	if want := (RegisteredPlan{
		Version: 1,
		Added:   &added,
		Tasks:   []RegisteredTask{{ID: "default", Steps: []string{}, Needs: &needs}},
	}); !reflect.DeepEqual(registered.Plan, want) {
		t.Errorf("registered plan = %s, want version 1 adding one task default with no steps or needs", body)
	}
	got := facts.recorded()
	if len(got) != 1 {
		t.Fatalf("facts = %#v, want the one fact of version 1", got)
	}
	given, ok := got[0].(intake.PlanGiven)
	want := []plan.Element{{ID: "t1", Of: "default", Under: "default"}, {ID: "t2", Of: "default", Under: "default"}, {ID: "t3", Of: "default", Under: "default"}}
	if !ok || len(given.Plan.Tasks) != 1 || given.Plan.Tasks[0].ID != "default" || given.Plan.Tasks[0].Text != "Ship the parser." || !reflect.DeepEqual(given.Plan.Elements, want) {
		t.Errorf("the fact of version 1 = %#v, want the one task default, its own text alone, and the elements %+v", got[0], want)
	}
}

func needing(block dispatch.DocumentBlock, needs string) dispatch.DocumentBlock {
	block.Attributes["needs"] = needs
	return block
}

func TestRegisterPlanReadsEachNeedAsTheTaskItNames(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 2, Slug: "plan-md"}
	statuses.givePlan(planDoc, 1, taskBlock("a", "implementer reviewer"),
		needing(taskBlock("b", "implementer reviewer"), "dispatch://LEGION-208/artifact/plan-md#b-a"))
	statuses.givePlan(planDoc, 2, taskBlock("a", "implementer reviewer"), needing(taskBlock("b", "implementer reviewer"), "x"))

	const answered = `{"plan":{"version":1,"added":[],"tasks":[{"id":"a","steps":["implementer","reviewer"],"needs":[]},` +
		`{"id":"b","steps":["implementer","reviewer"],"needs":["a"]}]}}`
	if taken := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1); taken.Code != http.StatusOK || strings.TrimSpace(taken.Body.String()) != answered {
		t.Fatalf("register version 1 = %d %s, want 200 with %s: b needs a, and b alone ends the plan", taken.Code, taken.Body, answered)
	}
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 2),
		PlanReason{Reason: "the plan has 2 tasks that no task needs (a, b), and this release allows only one such task. This release of Legion does not carry it out yet."},
		PlanReason{Reason: "the plan has 2 tasks that merge (a, b), and this release merges one task of an issue. This release of Legion does not carry it out yet."},
		PlanReason{Task: "b", Reason: "task b needs x, which names no task of this plan."})
	got := facts.recorded()
	if len(got) != 1 {
		t.Fatalf("facts = %#v, want the one fact of version 1", got)
	}
	given, ok := got[0].(intake.PlanGiven)
	if !ok || len(given.Plan.Tasks) != 2 || !slices.Equal(given.Plan.Tasks[1].Needs, []string{"a"}) {
		t.Fatalf("the fact of version 1 = %#v, want b needing [a], the id of the task its reference names", got[0])
	}
}

func childRef(id string) string { return "dispatch://LEGION-209/artifact/plan-md#b-" + id }

func (w planWorld) givesWithSlug() {
	w.h.handoffs.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 3, Slug: "plan-md"}
}

func TestARegisteredPlanStoresItsNeedsAsTaskIds(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	const steps = "implementer reviewer"
	w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", steps), taskBlock("b", steps), needing(taskBlock("c", steps), childRef("b")),
		needing(taskBlock("d", steps), childRef("a")+" "+childRef("c")), needing(taskBlock("e", steps), childRef("d")))

	taken := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
	task := func(id, needs string) string {
		return `{"id":"` + id + `","steps":["implementer","reviewer"],"needs":[` + needs + `]}`
	}
	want := `{"plan":{"version":1,"added":["a","b","c","d","e"],"tasks":[` + strings.Join([]string{task("a", ""), task("b", ""), task("c", `"b"`),
		task("d", `"a","c"`), task("e", `"d"`)}, ",") + `]}}`
	if taken.Code != http.StatusOK || strings.TrimSpace(taken.Body.String()) != want {
		t.Fatalf("register the plan of tasks a to e = %d %s, want 200 with %s", taken.Code, taken.Body, want)
	}
	var needs []string
	if err := w.h.store.Pool().QueryRow(context.Background(), `select needs from plan_tasks where issue = 'LEGION-209' and generation = 1 and task = 'd'`).Scan(&needs); err != nil {
		t.Fatalf("read the needs of task d: %v", err)
	}
	if !slices.Equal(needs, []string{"a", "c"}) {
		t.Fatalf("plan_tasks.needs of d = %q, want {a,c}: each need stored as the id of the task it names", needs)
	}
}

func TestRegisterPlanTakesADependentReviewerWithNoImplementer(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	upstream := taskBlock("a", "implementer reviewer")
	w.h.handoffs.givePlan(childDoc, 1, upstream)
	if got := w.registeredAdded(t, w.root, 1); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("first version added %v, want just a", got)
	}
	review := needing(taskBlock("b", "reviewer"), childRef("a"))
	sink := needing(taskBlock("c", "implementer reviewer"), childRef("b"))
	w.h.handoffs.givePlan(childDoc, 2, upstream, review, sink)
	if got := w.registeredAdded(t, w.root, 2); !slices.Equal(got, []string{"b", "c"}) {
		t.Errorf("a non-merging task can register with one reviewer and no implementer, added %v, want b and c", got)
	}
}

// Plans registered today, not carried through an upgrade. Selection takes each, and the steps
// Legion stores are the ones the plan declares, so Legion adds no implementer of its own
// (INFRA-3570 R12, R13). Both cases read registration alone and neither reads who prepares, so
// neither can tell a first-to-launch rule from the rule Legion has; record's
// TestPreparationGoesToTheAgentThatProducedOrJoinedTheWork is the test that can, and daemon's
// TestACustomCheckWithoutAnImplementerReadsTheInputWithoutCreatingItsBranch shows the check-only
// consumer of one input creating neither branch nor pull request.
func TestRegisterPlanTakesANewPlanWhoseTaskHasNoImplementer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, steps, needs string
		added, stored      []string
	}{
		{name: "its merging task joins two inputs", steps: "tester auditor", needs: childRef("a") + " " + childRef("c"),
			added: []string{"a", "c", "b"}, stored: []string{"1 tester", "2 auditor"}},
		{name: "its task reads one input and merges nothing", steps: "auditor", needs: childRef("a"),
			added: []string{"a", "c", "b"}, stored: []string{"1 auditor"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			a := taskBlock("a", "implementer reviewer")
			c := taskBlock("c", "implementer reviewer")
			if tc.needs == childRef("a") {
				c = needing(taskBlock("c", "implementer reviewer"), childRef("b"))
			}
			w.h.handoffs.givePlan(childDoc, 1, roleBlock("auditor", plan.TypeReview), a, c, needing(taskBlock("b", tc.steps), tc.needs))
			if got := w.registeredAdded(t, w.root, 1); !slices.Equal(got, tc.added) {
				t.Fatalf("the first version of a plan whose task b has no implementer added %v, want %v", got, tc.added)
			}
			var steps string
			if err := w.h.store.Pool().QueryRow(t.Context(), `select string_agg(position || ' ' || role, ', ' order by position)
				from plan_steps where issue = 'LEGION-209' and generation = 1 and task = 'b'`).Scan(&steps); err != nil {
				t.Fatalf("read the stored steps of b: %v", err)
			}
			if want := strings.Join(tc.stored, ", "); steps != want {
				t.Fatalf("the stored steps of b are %q, want %q: Legion adds no step of its own", steps, want)
			}
		})
	}
}

// R14: "Independent evidence holds merge, not plan selection." Each of these three joins gives
// every check to the agent its first step makes, which is the agent that prepares the branch.
// Selection takes all three with the steps their plan authored, and nothing is added.
//
// This test says nothing about whether those checks release the merge, and no test of this file
// does. For all three, record's ReviewPreparesForLaterReview is false, so the preparer's own pass
// is recorded and counts: in "reviewer:prep" there is no later step at all, and in the other two
// the later step is not an attesting review. Under R24 the question is authorship of the
// implementation being attested, not who prepared the branch, which record's
// TestAJoinersPassCountsForWorkItDidNotAuthor reads on these same three shapes.
func TestRegisterPlanTakesAJoinWhosePreparerIsItsOnlyChecker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ steps, stored string }{
		{steps: "reviewer:prep", stored: "1 reviewer"},
		{steps: "reviewer:prep tester:prep", stored: "1 reviewer, 2 tester"},
		{steps: "tester:prep", stored: "1 tester"},
	} {
		t.Run(tc.steps, func(t *testing.T) {
			t.Parallel()
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			a, c := taskBlock("a", "implementer reviewer"), taskBlock("c", "implementer reviewer")
			needs := childRef("a") + " " + childRef("c")
			w.h.handoffs.givePlan(childDoc, 1, a, c, needing(taskBlock("b", tc.steps), needs))
			if got := w.registeredAdded(t, w.root, 1); !slices.Equal(got, []string{"a", "c", "b"}) {
				t.Fatalf("the plan added %v, want a, c and b in the order it declares them: selection refuses none of them", got)
			}
			var steps string
			if err := w.h.store.Pool().QueryRow(t.Context(), `select string_agg(position || ' ' || role, ', ' order by position)
				from plan_steps where issue = 'LEGION-209' and generation = 1 and task = 'b'`).Scan(&steps); err != nil {
				t.Fatalf("read the stored steps of b: %v", err)
			}
			if steps != tc.stored {
				t.Fatalf("the stored steps of b are %q, want %q: the steps the plan authored, unchanged", steps, tc.stored)
			}
		})
	}
}

func (w planWorld) registeredAdded(t *testing.T, giver liveClaim, version int) []string {
	t.Helper()
	taken := registerPlan(w.h, giver.grant(t), "LEGION-209", childDoc, version)
	var answer struct {
		Plan struct {
			Version int       `json:"version"`
			Added   *[]string `json:"added"`
		} `json:"plan"`
	}
	if taken.Code != http.StatusOK || json.Unmarshal(taken.Body.Bytes(), &answer) != nil || answer.Plan.Version != version {
		t.Fatalf("register version %d of LEGION-209 = %d %s, want 200 with that version", version, taken.Code, taken.Body)
	}
	if answer.Plan.Added == nil {
		t.Fatalf("register version %d of LEGION-209 answers %s, want it to name `added`, a list and never null", version, taken.Body)
	}
	return *answer.Plan.Added
}

func TestRegisterPlanNamesTheTasksItsVersionAdds(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	const steps = "implementer reviewer"
	w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", steps), needing(taskBlock("b", steps), childRef("a")))
	w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", steps), needing(taskBlock("b", steps), childRef("a")), needing(taskBlock("c", steps), childRef("b")))
	w.h.handoffs.givePlan(childDoc, 3, taskBlock("a", steps), needing(taskBlock("b", "implementer tester"), childRef("a")), needing(taskBlock("c", steps), childRef("b")))

	for _, tc := range []struct {
		version int
		want    []string
		why     string
	}{
		{1, []string{"a", "b"}, "the generation's first version adds every task"},
		{1, []string{"a", "b"}, "the version in force given again is answered what it first added"},
		{2, []string{"c"}, "version 2 adds c and keeps a and b as they were"},
		{3, []string{}, "version 3 changes the steps of b and adds no task"},
	} {
		if got := w.registeredAdded(t, w.root, tc.version); !slices.Equal(got, tc.want) {
			t.Errorf("register version %d answers added %q, want %q: %s", tc.version, got, tc.want, tc.why)
		}
	}
	for _, version := range []int{2, 1} {
		refusal := intake.PlanVersionOld("LEGION-209", 3, version)
		refusedSaying(t, registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, version), refusal.Status, refusal.Code, refusal.Message)
	}
	if got := w.registeredAdded(t, w.root, 3); !slices.Equal(got, []string{}) {
		t.Errorf("register version 3 given again answers added %q, want []: the version in force keeps its first answer", got)
	}
}

func TestRegisterPlanCanAddAndRetextAnImplementerWithoutAReader(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	a := taskBlock("a", "implementer reviewer")
	x := needing(taskBlock("x", "implementer"), childRef("a"))
	w.h.handoffs.givePlan(childDoc, 1, a)
	w.h.handoffs.givePlan(childDoc, 2, a, x)
	x.Text = "Do the follow-up change."
	w.h.handoffs.givePlan(childDoc, 3, a, x)

	for _, tc := range []struct {
		version int
		added   []string
	}{
		{1, []string{"a"}},
		{2, []string{"x"}},
		{3, nil},
	} {
		if got := w.registeredAdded(t, w.root, tc.version); !slices.Equal(got, tc.added) {
			t.Errorf("version %d added %q, want %q", tc.version, got, tc.added)
		}
	}
}
func TestRegisterPlanRefusesACycleOfNeedsNamingIt(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 1, Slug: "plan-md"}
	statuses.givePlan(planDoc, 1, needing(taskBlock("a", "implementer reviewer"), "dispatch://LEGION-208/artifact/plan-md#b-b"),
		needing(taskBlock("b", "implementer reviewer"), "dispatch://LEGION-208/artifact/plan-md#b-a"))

	answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1)
	if answer.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	cycle := PlanReason{Task: "a", Reason: "task a needs itself: a needs b, b needs a."}
	if refusal.Code != "PLAN_REFUSED" || !slices.Contains(refusal.Reasons, cycle) || !strings.Contains(refusal.Error, cycle.Reason) {
		t.Fatalf("refusal = %+v, want PLAN_REFUSED holding the reason %+v", refusal, cycle)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("a refused registration recorded %#v, want nothing", got)
	}
}

func TestRegisterPlanAnswersAPlanOfManyCausesWithinABound(t *testing.T) {
	t.Parallel()
	const perKind = (plan.MostReasons + 1) * 2 * 200
	const longReason = 300 + plan.MostReasons*(2*steprecord.TaskIDMax+len(" needs , "))
	const perLongKind = (plan.MostReasons + 1) * (2*longReason + steprecord.TaskIDMax + 50)
	const mib = 1 << 20
	digits := func(i int, alphabet string, n int) string {
		word := make([]byte, n)
		for at := n - 1; at >= 0; at-- {
			word[at] = alphabet[i%len(alphabet)]
			i /= len(alphabet)
		}
		return string(word)
	}
	words := make([]string, 64*64*64)
	for i := range words {
		words[i] = digits(i, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-_", 3)
	}
	const letters, rest = "abcdefghijklmnopqrstuvwxyz", "abcdefghijklmnopqrstuvwxyz0123456789-"
	roles := []string{"implementer"}
	for i := range (mib - len("implementer ")) / len("abcd ") {
		roles = append(roles, string(letters[i/(37*37*37)])+digits(i, rest, 3))
	}
	steps := mib / len("acceptance:k ")
	keyed := strings.TrimSuffix(strings.Repeat("acceptance:k ", steps), " ")
	const ringSize = 40_000
	ring := make([]dispatch.DocumentBlock, ringSize)
	free := make([]dispatch.DocumentBlock, ringSize)
	for i := range ring {
		ring[i] = needing(taskBlock(fmt.Sprintf("t%05d", i), "implementer reviewer"), fmt.Sprintf("t%05d", (i+1)%ringSize))
		free[i] = taskBlock(fmt.Sprintf("t%05d", i), "implementer reviewer")
	}
	longID := strings.Repeat("a", 900<<10)
	longNeed := strings.Repeat("x", mib)
	for _, tc := range []struct {
		name   string
		blocks []dispatch.DocumentBlock
		bound  int
		counts []int
		cut    string
	}{
		{"262,144 needs words that name no task", []dispatch.DocumentBlock{needing(taskBlock("a", "implementer reviewer"), strings.Join(words, " "))},
			perKind, []int{len(words) - plan.MostReasons}, ""},
		{"209,712 roles nobody defines", []dispatch.DocumentBlock{taskBlock("a", strings.Join(roles, " "))},
			perKind, []int{len(roles) - 1 - plan.MostReasons}, ""},
		{"80,659 steps acceptance:k", []dispatch.DocumentBlock{taskBlock("a", keyed)},
			4 * perKind, []int{steps - plan.MostReasons}, ""},
		{"a ring of 40,000 tasks", ring, perLongKind, nil, ""},
		{"40,000 tasks that no task needs", free, 2 * perLongKind, []int{ringSize - plan.MostReasons}, ""},
		{"a task whose id is 900 KB", []dispatch.DocumentBlock{taskBlock(longID, "tester:k tester:k")},
			perLongKind, nil, fmt.Sprintf("… (cut from %d bytes)", len(longID))},
		{"a task whose one need is a word of 1 MiB", []dispatch.DocumentBlock{needing(taskBlock("a", "implementer reviewer"), longNeed)},
			perLongKind, nil, fmt.Sprintf("… (cut from %d bytes)", len(longNeed))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses := planHarness(t)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			statuses.givePlan(planDoc, 1, tc.blocks...)

			answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1)
			size := answer.Body.Len()
			t.Logf("%s: answered %d in %d bytes, the bound %d", tc.name, answer.Code, size, tc.bound)
			if answer.Code != http.StatusConflict || size > tc.bound {
				t.Fatalf("%s is answered %d in %d bytes, want 409 in at most %d", tc.name, answer.Code, size, tc.bound)
			}
			var refusal PlanRefusal
			decodeInto(t, answer, &refusal)
			if refusal.Code != "PLAN_REFUSED" {
				t.Fatalf("refusal code %s, want PLAN_REFUSED", refusal.Code)
			}
			if !strings.Contains(refusal.Error, tc.cut) {
				t.Errorf("the sentence holds no mark %q of a value quoted in part: %.3000s", tc.cut, refusal.Error)
			}
			for _, left := range tc.counts {
				count := fmt.Sprintf(" %d ", left)
				if !strings.Contains(refusal.Error, count) || !slices.ContainsFunc(refusal.Reasons, func(reason PlanReason) bool {
					return reason.Task == "" && strings.Contains(reason.Reason, count)
				}) {
					t.Errorf("no reason of the whole plan counts %d more, in `reasons` and in the sentence: %.3000s", left, refusal.Error)
				}
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("a refused registration recorded %#v, want nothing", got)
			}
		})
	}
}

var (
	plantedUser = strings.Repeat("planted-reader-", 20)
	plantedURL  = "https://" + plantedUser + "@h.example/" + strings.Repeat("p", 200)
	redactedURL = redact.URLCredentials(plantedURL)
)

func credentialIn(text string) string {
	for at := 0; at+6 <= len(plantedUser); at++ {
		if part := plantedUser[at : at+6]; strings.Contains(text, part) {
			return part
		}
	}
	return ""
}

func TestRegisterPlanQuotesNoByteOfAURLsCredential(t *testing.T) {
	t.Parallel()
	cut := func(word string) string {
		return fmt.Sprintf("%s… (cut from %d bytes)", word[:plan.MostQuotedBytes], len(word))
	}
	quote := cut(redactedURL)
	roleBlock := dispatch.DocumentBlock{ID: plantedURL, Type: plan.RoleBlockType, Attributes: map[string]string{}}
	for _, tc := range []struct {
		name   string
		blocks []dispatch.DocumentBlock
		task   string
		quote  string
	}{
		{"a need", []dispatch.DocumentBlock{needing(taskBlock("a", "implementer reviewer"), plantedURL)}, "a", quote},
		{"a step whose role is the URL", []dispatch.DocumentBlock{taskBlock("a", plantedURL)}, "", quote},
		{"a step whose key is the URL", []dispatch.DocumentBlock{taskBlock("a", "implementer reviewer:"+plantedURL)}, "", cut("reviewer:" + redactedURL)},
		{"a task block's id", []dispatch.DocumentBlock{taskBlock(plantedURL, "implementer reviewer")}, "", quote},
		{"a role block's id", []dispatch.DocumentBlock{roleBlock, taskBlock("a", "implementer reviewer")}, "", quote},
		{"one id on two blocks", []dispatch.DocumentBlock{roleBlock, taskBlock(plantedURL, "implementer reviewer")}, "", quote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses := planHarness(t)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			statuses.givePlan(planDoc, 1, tc.blocks...)

			answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1)
			if answer.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body %.2000s", answer.Code, answer.Body)
			}
			var refusal PlanRefusal
			decodeInto(t, answer, &refusal)
			if refusal.Code != "PLAN_REFUSED" || !strings.Contains(refusal.Error, tc.quote) || !slices.ContainsFunc(refusal.Reasons, func(reason PlanReason) bool {
				return reason.Task == tc.task && strings.Contains(reason.Reason, tc.quote)
			}) {
				t.Fatalf("refusal %.3000v, want PLAN_REFUSED quoting %.300q in its sentence and in a reason of task %q", refusal, tc.quote, tc.task)
			}
			if part := credentialIn(refusal.Error); part != "" {
				t.Errorf("`error` %.2000q holds %q of the URL's credential", refusal.Error, part)
			}
			for _, reason := range refusal.Reasons {
				if part := credentialIn(reason.Reason); part != "" {
					t.Errorf("the reason %.2000q holds %q of the URL's credential", reason.Reason, part)
				}
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("a refused registration recorded %#v, want nothing", got)
			}
		})
	}
}

func TestRegisterPlanAnswersTheWorkflowsRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal *intake.Refusal
	}{
		{"a version that changes the running task beyond its text", intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("a")})},
		{"a version at or below the one in force", intake.PlanVersionOld("LEGION-208", 4, 4)},
		{"a version of another document", intake.PlanDocumentChanged("LEGION-208", childDoc)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, statuses := planHarness(t)
			facts.refusal = tc.refusal
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			statuses.givePlan(planDoc, 4, taskBlock("a", "implementer reviewer"))
			recorder := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4)
			if tc.refusal.Reasons != nil {
				assertPlanRefused(t, recorder, PlanReason{Task: "a", Reason: "task a is running, so a later version can change only its text."})
				return
			}
			refusedSaying(t, recorder, tc.refusal.Status, tc.refusal.Code, tc.refusal.Message)
		})
	}
}

func TestAPlanGivenBeforeTheWorkStartsIsTheFirstStep(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	seedIssueAt(t, h, "LEGION-500", phase.Admitted)
	root, otherRoot := "LEGION-208", "LEGION-299"
	statuses.issues = map[string]dispatch.Issue{
		"LEGION-208": {Key: "LEGION-208", Status: "todo", LastSeq: 7},
		"LEGION-209": {Key: "LEGION-209", Status: "backlog", Parent: &root},
		"LEGION-211": {Key: "LEGION-211", Status: "in_progress", Parent: &root},
		"LEGION-299": {Key: "LEGION-299", Status: "todo"},
		"LEGION-300": {Key: "LEGION-300", Status: "backlog", Parent: &otherRoot},
	}
	statuses.givePlan(planDoc, 4, taskBlock("a", "implementer reviewer"))
	statuses.givePlan(childDoc, 1, taskBlock("a", "implementer reviewer"))

	if recorder := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4); recorder.Code != http.StatusOK {
		t.Fatalf("register the root's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if recorder := registerPlan(h, architect.grant(t), "LEGION-209", childDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("register the unreleased child's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-300", childDoc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE",
		"LEGION-300 is outside the architect tree LEGION-208")
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-404", childDoc, 1), http.StatusNotFound, "ISSUE_NOT_FOUND",
		"LEGION-404 is not a Dispatch issue")
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-211", childDoc, 1), http.StatusConflict, "ISSUE_ALREADY_RELEASED",
		"LEGION-211 is in_progress in Dispatch and the daemon holds no record of it; register_plan takes a plan for an issue the daemon has not recorded only while it is triage, backlog, icebox or todo")
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-500", childDoc, 1), http.StatusForbidden, "ISSUE_OUTSIDE_TREE",
		"issue is outside the architect tree")

	want := []intake.Fact{
		givenPlan("LEGION-208", 1, architect.token, planDoc, 4, implementerReviewer...),
		givenPlan("LEGION-209", 0, architect.token, childDoc, 1, implementerReviewer...),
	}
	if got := facts.recorded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("facts = %#v, want %#v: the root's at its run, the child's at generation 0", got, want)
	}
}

func TestAPlanOfAnEarlierOwnerIsNotTaken(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	earlier := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	root := "LEGION-208"
	statuses.issues = map[string]dispatch.Issue{
		"LEGION-208": {Key: "LEGION-208", Status: "todo", LastSeq: 7},
		"LEGION-209": {Key: "LEGION-209", Status: "backlog", Parent: &root},
	}
	for version := 1; version <= 3; version++ {
		statuses.givePlan(childDoc, version, taskBlock("a", "implementer reviewer"))
	}
	if recorder := registerPlan(h, earlier.grant(t), "LEGION-209", childDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("the first owner's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}

	seedIssueAt(t, h, "LEGION-209", phase.Admitted)
	owner := newLiveClaim(t, h, "LEGION-209", claim.RoleArchitect)
	if recorder := registerPlan(h, owner.grant(t), "LEGION-209", childDoc, 2); recorder.Code != http.StatusOK {
		t.Fatalf("the new owner's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if recorder := registerPlan(h, earlier.grant(t), "LEGION-209", childDoc, 3); recorder.Code != http.StatusOK {
		t.Fatalf("the first owner's give after the issue left its tree = %d %s, want it handed to the workflow", recorder.Code, recorder.Body)
	}

	adopting := givenPlan("LEGION-209", 0, earlier.token, childDoc, 3, implementerReviewer...)
	adopting.Adopting = "LEGION-208"
	want := []intake.Fact{
		givenPlan("LEGION-209", 0, earlier.token, childDoc, 1, implementerReviewer...),
		givenPlan("LEGION-209", 1, owner.token, childDoc, 2, implementerReviewer...),
		adopting,
	}
	if got := facts.recorded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("facts = %#v, want %#v: each plan naming the owner that gave it", got, want)
	}
}

func seedMember(t *testing.T, h *harness, key, tree string) {
	t.Helper()
	parent := tree
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree, Project: testProject, Title: key,
			Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
		})

	}); err != nil {
		t.Fatalf("seed %s in the tree %s: %v", key, tree, err)
	}
}

func TestAnArchitectWhoseIssueLeftTheTreeOwnsNoIssueOfIt(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	seedMember(t, h, "LEGION-209", "LEGION-208")
	seedMember(t, h, "LEGION-211", "LEGION-208")
	sub := newLiveClaimIn(t, h, "LEGION-208", "LEGION-211", claim.RoleArchitect)
	root := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	for version := 1; version <= 3; version++ {
		statuses.givePlan(childDoc, version, taskBlock("a", "implementer reviewer"))
	}
	if recorder := registerPlan(h, sub.grant(t), "LEGION-209", childDoc, 1); recorder.Code != http.StatusOK {
		t.Fatalf("the sub-architect's plan while its issue stands in the tree = %d %s, want 200", recorder.Code, recorder.Body)
	}

	seedIssueAt(t, h, "LEGION-211", phase.Admitted)
	refusedSaying(t, registerPlan(h, sub.grant(t), "LEGION-209", childDoc, 2), http.StatusForbidden, "ISSUE_OUTSIDE_TREE",
		"issue is outside the architect tree")
	refusedSaying(t, stopTask(h, sub.grant(t), "LEGION-209", "a"), http.StatusForbidden, "ISSUE_OUTSIDE_TREE",
		"issue is outside the architect tree")
	if recorder := registerPlan(h, root.grant(t), "LEGION-209", childDoc, 3); recorder.Code != http.StatusOK {
		t.Fatalf("the root's architect's plan = %d %s, want 200", recorder.Code, recorder.Body)
	}

	want := []intake.Fact{
		givenPlan("LEGION-209", 1, sub.token, childDoc, 1, implementerReviewer...),
		givenPlan("LEGION-209", 1, root.token, childDoc, 3, implementerReviewer...),
	}
	if got := facts.recorded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("facts = %#v, want %#v: the sub-architect's plan while it owned the issue, then the root's, and no fact of the refused calls", got, want)
	}
}

func stopTask(h *harness, grant, issue, task string) *httptest.ResponseRecorder {
	return h.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{"grantId": grant, "issue": issue, "task": task}, nil)
}

func TestStopTaskRecordsTheOwnersStop(t *testing.T) {
	t.Parallel()
	h, facts, _ := planHarness(t)
	seedIssueAt(t, h, "LEGION-500", phase.Implementing)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	refused(t, stopTask(h, worker.grant(t), "LEGION-208", "a"), http.StatusForbidden, "ARCHITECT_REQUIRED")
	refusedSaying(t, stopTask(h, architect.grant(t), "LEGION-208", " "), http.StatusBadRequest, "MISSING_FIELD", "task is required")
	refusedSaying(t, stopTask(h, architect.grant(t), "LEGION-404", "a"), http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
	refusedSaying(t, stopTask(h, architect.grant(t), "LEGION-500", "a"), http.StatusForbidden, "ISSUE_OUTSIDE_TREE", "issue is outside the architect tree")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("refused stops recorded %#v, want nothing", got)
	}
	for range 2 {
		if stopped := stopTask(h, architect.grant(t), "LEGION-208", "a"); stopped.Code != http.StatusOK || strings.TrimSpace(stopped.Body.String()) != `{}` {
			t.Fatalf("stop task a = %d %s, want 200 {}", stopped.Code, stopped.Body)
		}
	}
	stop := intake.TaskStopped{Issue: "LEGION-208", Task: "a", By: architect.token, Generation: 1}
	if got, want := facts.recorded(), []intake.Fact{stop, stop}; !reflect.DeepEqual(got, want) {
		t.Fatalf("facts = %#v, want %#v: each stop its own fact", got, want)
	}

	for _, refusal := range []*intake.Refusal{intake.TaskNotFound("LEGION-208", "b", []string{"a"}), intake.FinishedTask("LEGION-208", "a", record.TaskDone, intake.StopOfTask)} {
		facts.refusal = refusal
		refusedSaying(t, stopTask(h, architect.grant(t), "LEGION-208", "a"), refusal.Status, refusal.Code, refusal.Message)
	}
}

func ownerKeyedSteps(role string, typ plan.Type) string {
	if typ == plan.TypeImplementation {
		return role + ":owner reviewer"
	}
	attester := "tester"
	if role == attester {
		attester = "reviewer"
	}
	return "implementer " + role + ":owner " + attester
}

func TestEachPlanThisReleaseDoesNotCarryOutYetIsRefused(t *testing.T) {
	t.Parallel()
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	type family struct{ name, steps string }
	roles := plan.BuiltinRoles()
	names := make([]string, 0, len(roles))
	for name := range roles {
		names = append(names, name)
	}
	slices.Sort(names)
	var families []family
	for _, name := range names {
		if name != "acceptance" {
			families = append(families, family{name: "the key owner on " + name, steps: ownerKeyedSteps(name, roles[name].Type)})
		}
	}
	families = append(families,
		family{name: "acceptance with no key", steps: "implementer reviewer acceptance"},
		family{name: "acceptance with another key", steps: "implementer reviewer acceptance:x"},
		family{name: "no step implementer", steps: "tester"},
		family{name: "a review step before any implementer", steps: "reviewer implementer tester"},
		family{name: "an acceptance with no step before it", steps: "acceptance"},
	)
	for i, family := range families {
		statuses.givePlan(planDoc, i+1, taskBlock("a", family.steps))
	}
	for i, family := range families {
		answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, i+1)
		if answer.Code != http.StatusConflict {
			t.Errorf("register %s (%s) = %d %s, want 409", family.name, family.steps, answer.Code, answer.Body)
			continue
		}
		var refusal PlanRefusal
		decodeInto(t, answer, &refusal)
		if !slices.ContainsFunc(refusal.Reasons, func(reason PlanReason) bool {
			return strings.Contains(reason.Reason, "does not carry it out yet")
		}) {
			t.Errorf("register %s (%s) is refused with %+v, want a reason that this release does not carry it out yet", family.name, family.steps, refusal)
		}
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("refused registrations recorded %#v, want nothing", got)
	}
}

func TestRegisterPlanRefusesAJoinUntilJoinsAreEnabled(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the staged registration proof")
	}
	for _, joined := range []string{"tester+reviewer", "reviewer+tester"} {
		t.Run(joined, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", "implementer "+joined+" acceptance:owner"))
			answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
			if answer.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body %s", answer.Code, answer.Body)
			}
			var refusal PlanRefusal
			decodeInto(t, answer, &refusal)
			want := PlanReason{Task: "a", Reason: "task a runs the steps " + joined + " together, at steps 2 to 3. This release of Legion does not carry it out yet."}
			if refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 ||
				refusal.Reasons[0].Task != want.Task || refusal.Reasons[0].Reason != want.Reason {
				t.Fatalf("joined plan refusal = %+v, want PLAN_REFUSED with the one reason %+v, naming the task and the join", refusal, want)
			}
			if versions, tasks := w.versionsOf(t, 1), w.tasksOf(t, 1); len(versions) != 0 || len(tasks) != 0 {
				t.Fatalf("refused joined plan persisted versions %+v and tasks %v, want neither", versions, tasks)
			}

			serial := "implementer " + strings.ReplaceAll(joined, "+", " ") + " acceptance:owner"
			w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", serial))
			answer = registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
			if answer.Code != http.StatusOK {
				t.Fatalf("otherwise identical serial plan = %d %s, want 200", answer.Code, answer.Body)
			}
			wantVersions := []versionRow{ownersVersion(2, w.root)}
			if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, wantVersions) {
				t.Fatalf("accepted serial plan versions = %+v, want %+v persisted", got, wantVersions)
			}
			if got := w.tasksOf(t, 1); !slices.Equal(got, []string{"a"}) {
				t.Fatalf("accepted serial plan tasks = %v, want task a persisted", got)
			}
		})
	}
}

func TestRegisterPlanWithholdsTokenShapedConfiguredModels(t *testing.T) {
	t.Parallel()
	pasted := "ghp" + "_" + "Qm4Vt8Lz2Wc6Rk0Jh5Nx3Bd7Gp9Fs1Yu2Ae4Ti"
	deployment := (config.Config{Models: []string{"m-one", pasted, "provider/gpt-4o"}}).Deployment()
	deployment.Roles = nil
	h, facts, statuses := planHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{facts}, Dispatch: statuses,
		Deployment: deployment,
	}).Handler
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	role := dispatch.DocumentBlock{ID: "prober", Type: plan.RoleBlockType,
		Attributes: map[string]string{"type": "testing", "model": "m-missing"}, Text: "Probe the change."}
	statuses.givePlan(planDoc, 4, role, taskBlock("a", "implementer prober"))
	answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4)
	body := answer.Body.String()
	assertPlanRefused(t, answer, PlanReason{Task: "a", Reason: "step 2 of task a names the role prober, whose model m-missing the deployment does not list; it lists m-one, models entry 2, provider/gpt-4o."})
	for i := 0; i+8 <= len(pasted); i++ {
		if strings.Contains(body, pasted[i:i+8]) {
			t.Fatalf("the refusal printed part of a fake token-shaped configured model: %s", answer.Body)
		}
	}
	if len(facts.recorded()) != 0 {
		t.Fatal("the refused plan recorded a fact")
	}
	role.Attributes["model"] = pasted
	statuses.givePlan(planDoc, 5, role, taskBlock("a", "implementer prober"))
	if accepted := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 5); accepted.Code != http.StatusOK {
		t.Fatalf("the raw configured model lost membership: %d %s", accepted.Code, accepted.Body)
	}
}

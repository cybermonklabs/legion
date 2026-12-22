package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Only work that a valid start does not keep warrants a notice about unkept commits.
// A failed read is distinct from a missing ref and from a completed comparison.
func TestRegisterPlanTellsTheArchitectAboutUnkeptCommitsOfAReaddedTask(t *testing.T) {
	t.Parallel()
	const branch = "legion/LEGION-209.a"
	base, extra, integrate := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, tc := range []struct {
		name        string
		tip         string
		status      int
		failCompare bool
		unkept      bool
		mergedBase  string
		nextHead    string
	}{
		{name: "already kept", tip: base},
		{name: "no earlier ref", status: http.StatusNotFound},
		{name: "out of band commit", tip: extra, unkept: true},
		{name: "earlier pull request squash-merged into main", tip: extra, mergedBase: "main"},
		{name: "earlier pull request merged into another base", tip: extra, mergedBase: "release", unkept: true},
		{name: "recorded next-change merge holds the tip", tip: extra, nextHead: integrate},
		{name: "GitHub is unavailable", status: http.StatusServiceUnavailable},
		{name: "GitHub cannot compare a read head", tip: extra, failCompare: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newPlanWorld(t, true)
			h := w.h
			w.givesWithSlug()
			h.handoffs.givePlan(childDoc, 2, taskBlock("b", "implementer reviewer"))
			if tc.nextHead != "" {
				if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					return record.NewStore().PutNextChangeStart(ctx, tx, "LEGION-209", record.Merge{Number: 42, Base: "main", Head: tc.nextHead})
				}); err != nil {
					t.Fatal(err)
				}
			}
			var headReads atomic.Int32
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/git/ref/heads/"+branch):
					headReads.Add(1)
					if tc.status != 0 {
						http.Error(w, http.StatusText(tc.status), tc.status)
					} else {
						_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/%s","object":{"sha":%q}}`, branch, tc.tip)
					}
				case strings.HasSuffix(r.URL.Path, "/git/ref/heads/main"):
					_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, base)
				case strings.HasSuffix(r.URL.Path, "/compare/"+base+"..."+extra):
					if tc.failCompare {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					_, _ = fmt.Fprintf(w, `{"status":"ahead","ahead_by":1,"total_commits":1,"commits":[{"sha":%q,"parents":[{"sha":%q}]}]}`, extra, base)
				case strings.HasSuffix(r.URL.Path, "/compare/"+extra+"..."+base):
					_, _ = fmt.Fprint(w, `{"status":"diverged"}`)
				case strings.HasSuffix(r.URL.Path, "/compare/"+extra+"..."+integrate) && tc.nextHead == integrate:
					_, _ = fmt.Fprint(w, `{"status":"ahead"}`)
				case strings.HasSuffix(r.URL.Path, "/pulls"):
					if tc.mergedBase == "" {
						_, _ = fmt.Fprint(w, `[]`)
					} else {
						_, _ = fmt.Fprintf(w, `[{"number":7,"state":"closed","merged":true,"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}}}]`, branch, tc.tip, tc.mergedBase)
					}
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
				Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
				Handlers: []intake.Handler{w.engine}, Dispatch: h.handoffs, Tokens: handoffTokens{}, GitHubAPI: github,
			}).Handler
			for _, version := range []int{1, 2} {
				w.registeredAdded(t, w.root, version)
			}
			answer := registerPlan(h, w.root.grant(t), "LEGION-209", childDoc, 3)
			if reads := headReads.Load(); reads != 1 {
				t.Errorf("GitHub reads of %s = %d, want exactly one", branch, reads)
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("register = %d %s, want 200", answer.Code, answer.Body)
			}
			var taken PlanRegisterResponse
			decodeInto(t, answer, &taken)
			if taken.Plan.Version != 3 || len(taken.Plan.Tasks) != 1 || taken.Plan.Tasks[0].ID != "a" {
				t.Fatalf("register answered %+v, want version 3 with task a", taken.Plan)
			}
			var wantUnverified []string
			if tc.status == http.StatusServiceUnavailable || tc.failCompare {
				wantUnverified = []string{branch}
			}
			if got := taken.Plan.Tasks[0].UnverifiedRefs; !slices.Equal(got, wantUnverified) {
				t.Errorf("task a's unverified refs = %v, want %v", got, wantUnverified)
			}
			wantHead := tc.tip
			if len(wantUnverified) != 0 {
				wantHead = ""
			}
			var checked, provedStart string
			err := h.store.Pool().QueryRow(t.Context(), `select readded_refs->($1::text)->>'head', readded_refs->($1::text)->>'start'
				from plan_tasks where issue = 'LEGION-209' and generation = 1 and task = 'a'`, branch).Scan(&checked, &provedStart)
			if err != nil || checked != wantHead {
				t.Fatalf("accepted task kept head %q (%v), want %q", checked, err, wantHead)
			}
			if tc.unkept && provedStart != "" {
				t.Errorf("registration recorded %q as a safe start despite the unkept commits", provedStart)
			}
			if replay := registerPlan(h, w.root.grant(t), "LEGION-209", childDoc, 3); replay.Code != http.StatusOK {
				t.Fatalf("replay registration = %d %s, want 200", replay.Code, replay.Body)
			}
			rows, err := h.store.Pool().Query(t.Context(), `select payload from outbox
				where issue = 'LEGION-209' and kind = 'notice' and payload->>'kind' = $1`, record.TaskRefKeptNotice)
			if err != nil {
				t.Fatal(err)
			}
			notices, err := pgx.CollectRows(rows, pgx.RowTo[record.Notice])
			if err != nil {
				t.Fatal(err)
			}
			if !tc.unkept {
				if len(notices) != 0 {
					t.Errorf("notices = %+v, want none without a verified comparison showing unkept commits", notices)
				}
				return
			}
			if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
				t.Fatalf("notices = %+v, want one for the architect", notices)
			}
			reason := notices[0].Reason
			if strings.Count(reason, extra) < 2 || !strings.Contains(reason, branch) ||
				!strings.Contains(reason, "task a") || !strings.Contains(reason, "refs/tags/legion-cancelled/<work-id>/<head>") ||
				!strings.Contains(reason, "transfer") {
				t.Errorf("notice = %q, want the task, ref, head, unkept commit and both remedies", reason)
			}
		})
	}
}

// planDoc is the plan document of the tree root LEGION-208 these tests give Legion, and childDoc
// the plan document of LEGION-209, a child of that tree.
const (
	planDoc  = "6a1f0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80"
	childDoc = "7b2e1d4f-3c8e-4f6b-8d92-4e5f6a7b8c91"
)

// taskBlock is one `plan_task` block of a plan document as Dispatch gives it, naming steps when
// steps is not empty.
func taskBlock(id, steps string) dispatch.DocumentBlock {
	attributes := map[string]string{}
	if steps != "" {
		attributes["steps"] = steps
	}
	return dispatch.DocumentBlock{ID: id, Type: plan.TaskBlockType, Attributes: attributes, Text: "Do the change."}
}

// planHarness is the architect harness with the tree root LEGION-208 recorded at admitted in its
// first run, before its gate opens: the window in which its owner gives the plan. Dispatch shows
// planDoc at version 9 and childDoc at version 3, and holds no version of either until a case
// gives one (givePlan).
func planHarness(t *testing.T) (*harness, *factRecorder, *statusRecorder) {
	t.Helper()
	h, facts, statuses := newArchitectHarness(t, nil, nil)
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	statuses.documents = map[string]string{planDoc: "LEGION-208", childDoc: "LEGION-209"}
	statuses.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 9}, childDoc: {State: "none", LatestVersion: 3}}
	statuses.plans = map[string]dispatch.DocumentVersion{}
	return h, facts, statuses
}

// givePlan makes version of the document artifactID hold blocks, on the issue the fake files the
// document under.
func (r *statusRecorder) givePlan(artifactID string, version int, blocks ...dispatch.DocumentBlock) {
	r.plans[planVersion(artifactID, version)] = dispatch.DocumentVersion{ArtifactID: artifactID, IssueKey: r.documents[artifactID], Version: version, Blocks: blocks}
}

func registerPlan(h *harness, grant, issue, artifactID string, version int) *httptest.ResponseRecorder {
	return h.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": grant, "issue": issue, "artifactId": artifactID, "version": version,
	}, nil)
}

// assertPlanRefused holds the answer to a 409 PLAN_REFUSED with exactly reasons, in their order,
// and the sentence that holds every one of them.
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

// givenPlan is the fact a plan of one task a with steps records.
func givenPlan(issue string, generation uint64, by claim.Token, artifactID string, version int, steps ...plan.Step) intake.PlanGiven {
	return intake.PlanGiven{Issue: issue, Generation: generation, GivenBy: by, Plan: plan.Plan{ArtifactID: artifactID, Version: version,
		Tasks: []plan.Task{{ID: "a", Steps: steps, Text: "Do the change."}}}}
}

var implementerReviewer = []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}

func TestRegisterPlanRefusesToMakeTheTesterAnImplementationRole(t *testing.T) {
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

// register_plan takes a plan from the architect of the issue's tree alone, at a version Dispatch
// has, and answers each cause of a plan this release does not carry out with its own reason
// (plan.Supported) and a role nobody defines with plan.Validate's: both checks run, so a plan
// with a cause of each kind is answered both, and none of them records anything. A plan of
// several tasks is taken however many of them no task needs and however many merge: two tasks
// that no task needs, a task of the default steps beside a second that neither needs, and two
// tasks where b needs a. A plan both checks take is recorded as the one fact the workflow reads
// (intake.PlanGiven) and answered with its tasks, each with its needs, and the tasks the version
// added as the store recorded them, none here. No id decides whether a registration given again
// is the one taken (intake.ApplyFact applies every PlanGiven), so each registration reaches this
// handler, which stores nothing, under the one id the route names it by, and is answered the same.
//
// The faults it catches are a plan of several tasks, or a task that needs another, refused (its
// control: a Supported that refuses more than one task and every need, under which version 7 is
// refused for its two tasks and for b's need of a, versions 1 and 6 for their two tasks, and
// version 3 gets that reason too), and a plan refused for the count of its tasks that no task
// needs or that merge (its control: Supported with the release before's checks of those counts,
// under which versions 1 and 6 are refused for their two such tasks and their two merges, and
// version 3 gets those reasons too). The refusals and the taken versions run as two subtests, each
// on a harness of its own, so under either control each reaches its own assertion: version 3's
// refusal holds reasons it should not, and a version of two tasks is not taken.
func TestRegisterPlanTakesAPlanAndRefusesWithReasons(t *testing.T) {
	// planVersionsHarness is a plan harness whose Dispatch holds every version of planDoc these
	// cases give.
	planVersionsHarness := func(t *testing.T) (*harness, *factRecorder, liveClaim, liveClaim) {
		t.Helper()
		h, facts, statuses := planHarness(t)
		architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
		worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
		statuses.givePlan(planDoc, 1, taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer"))
		statuses.givePlan(planDoc, 2, taskBlock("a", "implementer prober reviewer"))
		statuses.givePlan(planDoc, 3, taskBlock("a", "implementer reviewer"), taskBlock("b", "reviewer implementer prober"))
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
		t.Run("version 2", func(t *testing.T) {
			assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 2),
				PlanReason{Task: "a", Reason: "step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."})
		})
		t.Run("version 3", func(t *testing.T) {
			assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 3),
				PlanReason{Task: "b", Reason: "step 1 of task b names reviewer before step 2 (implementer), its last implementation step; a test or review there must run again at the final head. This release of Legion does not carry it out yet."},
				PlanReason{Task: "b", Reason: "step 3 of task b names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."})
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
		// A task that names no steps runs the project's default steps when its work starts, and the
		// answer says it names none rather than guessing what the project will run then.
		if bare := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 5); bare.Code != http.StatusOK ||
			strings.TrimSpace(bare.Body.String()) != `{"plan":{"version":5,"added":[],"tasks":[{"id":"a","steps":[],"needs":[]}]}}` {
			t.Fatalf("register version 5 = %d %s, want 200 with task a naming no step", bare.Code, bare.Body)
		}
		const several = `{"plan":{"version":7,"added":[],"tasks":[{"id":"a","steps":["implementer","reviewer"],"needs":[]},` +
			`{"id":"b","steps":["implementer","reviewer"],"needs":["a"]}]}}`
		if taken := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 7); taken.Code != http.StatusOK || strings.TrimSpace(taken.Body.String()) != several {
			t.Fatalf("register version 7 = %d %s, want 200 with %s: b needs a", taken.Code, taken.Body, several)
		}
		// Two tasks that no task needs, and a version that keeps the task of the default steps and
		// adds a second that neither needs, are plans of two tasks that each merge by itself, like
		// any other: the route takes both.
		const twoTasks = `{"plan":{"version":1,"added":[],"tasks":[{"id":"a","steps":["implementer","reviewer"],"needs":[]},` +
			`{"id":"b","steps":["implementer","reviewer"],"needs":[]}]}}`
		if taken := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1); taken.Code != http.StatusOK || strings.TrimSpace(taken.Body.String()) != twoTasks {
			t.Fatalf("register version 1 = %d %s, want 200 with %s: a and b each merge by itself", taken.Code, taken.Body, twoTasks)
		}
		const besideDefault = `{"plan":{"version":6,"added":[],"tasks":[{"id":"default","steps":[],"needs":[]},` +
			`{"id":"a","steps":["implementer","reviewer"],"needs":[]}]}}`
		if taken := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 6); taken.Code != http.StatusOK || strings.TrimSpace(taken.Body.String()) != besideDefault {
			t.Fatalf("register version 6 = %d %s, want 200 with %s: default and a each merge by itself", taken.Code, taken.Body, besideDefault)
		}
		want := []intake.Fact{
			givenPlan("LEGION-208", 1, architect.token, planDoc, 4, implementerReviewer...),
			givenPlan("LEGION-208", 1, architect.token, planDoc, 4, implementerReviewer...),
			givenPlan("LEGION-208", 1, architect.token, planDoc, 5),
		}
		got := facts.recorded()
		if len(got) != len(want)+3 || !reflect.DeepEqual(got[:len(want)], want) {
			t.Fatalf("facts = %#v, want %#v and then those of versions 7, 1 and 6: one for each registration, version 4's second among them", got, want)
		}
		if seven, ok := got[len(want)].(intake.PlanGiven); !ok || seven.Plan.Version != 7 || len(seven.Plan.Tasks) != 2 ||
			seven.Plan.Tasks[1].ID != "b" || !slices.Equal(seven.Plan.Tasks[1].Needs, []string{"a"}) {
			t.Fatalf("the fact of version 7 = %#v, want its tasks a and b, b needing a", got[len(want)])
		}
		for at, version := range []struct {
			number int
			tasks  [2]string
		}{{1, [2]string{"a", "b"}}, {6, [2]string{plan.DefaultTask, "a"}}} {
			given, ok := got[len(want)+1+at].(intake.PlanGiven)
			if !ok || given.Plan.Version != version.number || len(given.Plan.Tasks) != 2 ||
				given.Plan.Tasks[0].ID != version.tasks[0] || given.Plan.Tasks[1].ID != version.tasks[1] {
				t.Fatalf("the fact of version %d = %#v, want its tasks %s and %s", version.number, got[len(want)+1+at], version.tasks[0], version.tasks[1])
			}
		}
		assertProcessedEvent(t, h, "plan:LEGION-208:1:"+planDoc+":4")
	})
}

// roleBlock is one `plan_role` block of a plan document as Dispatch gives it: the role name of the
// type typ, with a prompt.
func roleBlock(name string, typ plan.Type) dispatch.DocumentBlock {
	return dispatch.DocumentBlock{ID: name, Type: plan.RoleBlockType, Attributes: map[string]string{"type": string(typ)}, Text: "# " + name}
}

// register_plan checks Legion's built-in roles and the roles the plan defines, whether or not
// the server receives a deployment. An early review needs a tester or reviewer at the final head.
// It accepts a plan-defined implementation role after the built-in implementer.
func TestRegisterPlanJudgesAgainstTheServersDeployment(t *testing.T) {
	readsBeforeTheImplementer := PlanReason{Task: "a", Reason: "step 1 of task a names reviewer before step 2 (implementer), its last implementation step; a test or review there must run again at the final head. This release of Legion does not carry it out yet."}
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
		{"a review only before the implementer", legions, "reviewer implementer", nil, []PlanReason{readsBeforeTheImplementer}},
		{"a review before an implementer with a later tester", legions, "reviewer implementer tester", nil, nil},
		{"checker with no deployment given", plan.Deployment{}, "implementer checker", nil, []PlanReason{checkerUndefined}},
		{"a review only before the implementer with no deployment given", plan.Deployment{}, "reviewer implementer", nil, []PlanReason{readsBeforeTheImplementer}},
		{"a review before an implementer with a later tester and no deployment given", plan.Deployment{}, "reviewer implementer tester", nil, nil},
		{"implementer reviewer with no deployment given", plan.Deployment{}, "implementer reviewer", nil, nil},
		{"a coder after the implementer", legions, "implementer coder reviewer", []dispatch.DocumentBlock{roleBlock("coder", plan.TypeImplementation)}, nil},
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

// fuzzer is the role these tests' repository defines in its file .legion/roles/fuzzer.md.
var fuzzer = plan.PlanRole{Name: "fuzzer", Type: plan.TypeTesting, Model: "fuzz-model", Prompt: "# Fuzzer\n\nFuzz the parser.\n"}

func TestFilePinnedKeepsOnlyRepositoryRoles(t *testing.T) {
	storedCritic := plan.PlanRole{Name: "critic", Type: plan.TypeTesting, Prompt: "Stored critic"}
	recorded := []plan.PlanRole{storedCritic, fuzzer}
	blocks := []plan.PlanRole{{Name: "critic", Type: plan.TypeTesting, Prompt: "Block critic"}}
	if got, want := filePinned(recorded, blocks), map[string]plan.PlanRole{"fuzzer": fuzzer}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filePinned = %+v, want %+v", got, want)
	}
}

// repositoryRolesRead is one read register_plan made of the roles an issue's repository defines
// (Options.RepositoryRoles): the issue and the names it asked for.
type repositoryRolesRead struct {
	issue string
	names []string
}

// rolesReader is a reader of the roles an issue's repository defines (Options.RepositoryRoles).
type rolesReader = func(ctx context.Context, issue string, names []string) ([]plan.PlanRole, map[string]plan.Refusal, error)

// register_plan asks the daemon for the roles the issue's repository defines
// (Options.RepositoryRoles) for each name a step of the plan names that neither Legion, the
// deployment nor the plan defines, and adds each role the daemon answers to the plan's roles before
// it judges the plan. `implementer fuzzer` with fuzzer's file answered is taken, and its fact
// records fuzzer, with the file's type, model and prompt, as a role of the plan; the read asked for
// fuzzer alone, never for Legion's implementer. Such a role is judged as a role of the plan is: one
// whose model the deployment does not list is refused. A file the daemon answers as defining no role
// is refused with the daemon's reason alone for its name, together with every other reason of the
// plan in one answer, and a read that fails is answered 502 REPOSITORY_READ_FAILED; neither records
// anything. A plan with a cause of its own is refused before any role file is read, each name to
// read judged as a role whose type and model are unknown: a step name of a second agent is named,
// not defined, and a key that names one agent for a role of a block and a role of a file is judged
// once the file is read: both on fuzz-model is taken, and the file naming no model is refused
// naming the two models.
//
// Control: the same plan with the daemon answering no role, and with no reader at all, is refused
// naming fuzzer and the three places a role comes from: Legion, the plan and the repository's
// .legion/roles.
func TestRegisterPlanTakesARoleARepositorysFileDefines(t *testing.T) {
	undefined := PlanReason{Task: "a", Reason: "step 2 of task a names the role fuzzer, which neither Legion, the plan nor the repository's .legion/roles defines."}
	answering := func(roles []plan.PlanRole, refused map[string]plan.Refusal, err error) rolesReader {
		return func(context.Context, string, []string) ([]plan.PlanRole, map[string]plan.Refusal, error) {
			return roles, refused, err
		}
	}
	// give is the plan of one task a of steps registered at version 4 under the architect of
	// LEGION-208, on a server whose deployment lists fuzz-model and that reads the roles of an
	// issue's repository through roles (nil for no reader); it answers the answer, the facts
	// recorded, each read of the repository's roles and the architect.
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
		answer, facts, reads, _ := give(t, "fuzzer tester implementer", answering([]plan.PlanRole{fuzzer}, nil, nil))
		assertPlanRefused(t, answer, PlanReason{Task: "a", Reason: "step 2 of task a names tester before step 3 (implementer), " +
			"its last implementation step; a test or review there must run again at the final head. This release of Legion does not carry it out yet."})
		if len(facts) != 0 || len(reads) != 0 {
			t.Fatalf("facts = %#v and reads of the repository's roles %+v, want neither", facts, reads)
		}
	})
	t.Run("a role file can supply the later tester", func(t *testing.T) {
		answer, facts, reads, _ := give(t, "tester implementer fuzzer", answering([]plan.PlanRole{fuzzer}, nil, nil))
		if answer.Code != http.StatusOK || len(facts) != 1 || len(reads) != 1 || !slices.Equal(reads[0].names, []string{"fuzzer"}) {
			t.Fatalf("register tester implementer fuzzer = %d %s; facts %v, role-file reads %v; want 200, one fact and one read of fuzzer", answer.Code, answer.Body, facts, reads)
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

// planReadFailing is the record store whose read of an issue's plan fails, as a database that
// refuses the read would: before, while set, each read before a fact (register_plan's read of the
// plan in force, heldAt), and after, while set, each read after one (its read of where the tasks
// stand, runningAt). A read is after a fact where facts, the handler's record, holds a fact more
// than it held at the read before it. Every other read and write is the store's own.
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

// planReadFailingServer is the server of h with records as its record store, its facts recorded
// by facts.
func planReadFailingServer(h *harness, facts *factRecorder, statuses *statusRecorder, records record.Store) http.Handler {
	return NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{facts}, Dispatch: statuses,
	}).Handler
}

// register_plan reads the plan in force before its fact (heldAt), which a later version is compared
// with under the fact lock. When that read fails, the registration is answered 500
// RECORD_UNAVAILABLE and records nothing: no fact reaches the handler. The fault is a registration
// that skips that read and records its fact with no read of the plan in force, which the workflow
// would refuse as one whose plan in force changed, or compare with nothing (its control: heldAt
// answering no read, under which the registration is answered 200 and its fact recorded). The
// control is the same registration once the read works: it is answered 200, with one fact.
func TestARegistrationWhoseReadOfThePlanInForceFailsRecordsNothing(t *testing.T) {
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

// register_plan reads what the version added and where each task of the plan stands once the fact
// is taken (takenAt), on the first registration and on its retry alike: the one path of `added`
// and `running`. When that read fails, the registration is answered 500 RECORD_UNAVAILABLE with
// the version taken, and a retry while the read still fails is answered the same. Each
// registration reaches the handler, which stores
// nothing here, under the one id the route names it by (intake.ApplyFact applies every PlanGiven,
// and the workflow answers a give of the version in force as taken). The fault is a registration
// answered 200 without `running`, which would tell the owner that no step of the plan runs. The
// control is the same registration once the read works again: it is answered 200 with the plan.
func TestARegistrationWhoseReadOfTheRecordFailsIsAnsweredRecordUnavailable(t *testing.T) {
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

// The reader of 219 takes every field of register_plan's answer as optional, since no plugin code
// reads one (legion-api.ts's LEGION_ANSWER_READS: a field that set does not name is optional). So
// the reader takes a task written without `steps`, and the daemon holds what it does not check:
// every task of the answer, as shapeAnswer writes it to a caller at OwnerPlanContract, carries
// `steps` as a list, never null and never absent, a task whose block names none included. From
// the several-tasks entry each task carries `needs` the same way, a task that needs none
// included, and the plan carries `added`, a list for none too; a caller below it is served
// neither. TestRegisterPlanTakesAPlanAndRefusesWithReasons holds the same through the route.
func TestRegisterPlanWritesEveryTasksStepsAsAList(t *testing.T) {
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

// register_plan's answer names the act each running task stands at (the running-step entry), as
// a list of one entry (record.StoredPlan.Running gives one for each running task): step 2 of task
// a, the reviewer. A task that does not run, b, carries no `running` key at all, rather than an
// empty or a null list.
func TestRegisterPlanNamesTheActEachRunningTaskStandsAt(t *testing.T) {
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

// servedVersion is version 1 of the document artifactID as the real client
// (dispatch.HTTPClient.PlanDocument) reads it from a Dispatch that answers with status and the
// fixture name, an answer under packages/contracts/fixtures/dispatch-version-blocks that a real
// Dispatch served for ACME-1's plan.md: the version, or that Dispatch's refusal of it.
func servedVersion(t *testing.T, name string, status int, artifactID string) (dispatch.DocumentVersion, error) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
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

// What register_plan answers for a document it cannot read a plan from, each before anything is
// recorded: Dispatch's version without blocks, a document of another issue, a failed read, an
// older build's refusal of a version that holds `parent` (409 DOC_NEWER_CONTENT, read by the real
// client from the body that build served), a block outside the plan's grammar and a document with
// no task block. The refusal is a failed read the owner retries, never a refusal of the plan. Its
// control is a planAt that reads a 409 as a version with no blocks: the answer is then 409
// PLAN_REFUSED, the plan refused for having no task.
func TestRegisterPlanAnswersADocumentItCannotRead(t *testing.T) {
	h, facts, statuses := planHarness(t)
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
	statuses.planErr = errors.New("connection reset")
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), http.StatusBadGateway, "DISPATCH_FAILED",
		"Dispatch read of "+planDoc+" at version 1 failed; retry register_plan")
	if _, statuses.planErr = servedVersion(t, "older-build-newer-content.json", http.StatusConflict, planDoc); statuses.planErr == nil {
		t.Fatal("the real client read the older build's refusal as a version")
	}
	refusedSaying(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1), http.StatusBadGateway, "DISPATCH_FAILED",
		"Dispatch read of "+planDoc+" at version 1 failed; retry register_plan")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("unreadable documents recorded %#v, want nothing", got)
	}
}

// A version of plan.md that Dispatch serves as a stored file's bytes, as it serves each version a
// document keeps from the file it was before a Markdown upload made it the plan, is refused 409
// PLAN_VERSION_STORED_FILE, and nothing is recorded. The real client (dispatch.HTTPClient) reads
// the answer, a file saved as JSON that spells a plan with no blocks under Content-Disposition:
// attachment, as dispatch.ErrStoredFile. The refusal names the version and asks for a version
// written as Markdown: a read of the same version again answers the same bytes, so it never asks
// for the same call again. The control is a planAt that answers ErrStoredFile as a failed read:
// the answer is then 502 DISPATCH_FAILED, "retry register_plan".
func TestRegisterPlanRefusesAVersionDispatchServesAsAStoredFile(t *testing.T) {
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

// register_plan reads each task block's `parent` against the document it registers (plan.ParentOf,
// which plan.FromBlocks calls), as a reference to one of its blocks names it (dispatch.DocumentRef):
// `dispatch://<KEY>/spec` for the issue's primary document, and `dispatch://<KEY>/artifact/<slug>`
// for any other. So a `parent` in the registered document's form puts its block under the block it
// names, and the other form names another document, whatever its id, so its block stands under no
// block of the plan and is a task of its own. Validate's refusals of an element and of a `parent`
// that names a block the version does not hold reach the answer among its reasons. A `parent` that
// is not one reference, and task blocks under each other, are a plan Legion cannot read, answered
// with one reason. No refusal records anything. The fault is a route that reads a `parent` against
// no document, or against the wrong one. The control is planAt given the artifact form of the
// primary document: e1 is then a task of its own beside a, so version 2 is taken, and version 3 is
// refused as an element with steps.
func TestRegisterPlanReadsEachParentInTheRegisteredDocument(t *testing.T) {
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
	// The fake gives planDoc no slug, so it is the primary document of LEGION-208.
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
	if taken := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 3); taken.Code != http.StatusOK {
		t.Fatalf("register version 3 = %d %s, want 200: b's parent names another document, so b is a task of its own beside a", taken.Code, taken.Body)
	}
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 4),
		PlanReason{Task: "b", Reason: "task block b names gone as its parent, which no typed block of version 4 of the plan holds. " +
			"Name a typed block of this version in parent, or leave parent out."})
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 5),
		PlanReason{Reason: `task block b: its parent "` + spec + ` ` + spec + `" is not one dispatch:// reference.`})
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 6),
		PlanReason{Reason: "task blocks a, b stand under each other, so none of them has a place in the plan."})

	// The same document, filed under a slug and not as the primary one: the artifact form names it.
	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 9, Slug: "plan-md"}
	assertPlanRefused(t, registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 3), elementWithSteps("b"))

	got := facts.recorded()
	if len(got) != 2 {
		t.Fatalf("facts = %#v, want the facts of versions 1 and 3", got)
	}
	given, ok := got[0].(intake.PlanGiven)
	if want := []plan.Element{{ID: "e1", Of: "a", Under: "a"}}; !ok || len(given.Plan.Tasks) != 1 || given.Plan.Tasks[0].ID != "a" || !reflect.DeepEqual(given.Plan.Elements, want) {
		t.Fatalf("the fact of version 1 = %#v, want the one task a and the element %+v", got[0], want)
	}
	beside, ok := got[1].(intake.PlanGiven)
	if !ok || beside.Plan.Version != 3 || len(beside.Plan.Tasks) != 2 || beside.Plan.Tasks[1].ID != "b" || len(beside.Plan.Elements) != 0 {
		t.Fatalf("the fact of version 3 = %#v, want the tasks a and b and no element", got[1])
	}
}

// A real Dispatch's version of a plan whose t1, t2 and t3 stand under the owner's task default,
// read through the real client (servedVersion), is a plan of one task: register_plan answers 200
// with the task default alone, and records it with the three blocks as its elements. The fault is
// an element read as a task, which Legion would carry out. The control is a FromBlocks with Places
// taken out: the version is then a plan of four tasks, and its answer names t1, t2 and t3 beside
// default.
func TestAVersionWithElementsAnswersItsOneTask(t *testing.T) {
	const acmeDoc = "8c3f2e5a-4d9f-4a7c-9ea3-5f6a7b8c9d02"
	document, err := servedVersion(t, "plan-with-parent.json", http.StatusOK, acmeDoc)
	if err != nil {
		t.Fatalf("read the fixture's version through the client: %v", err)
	}
	h, facts, statuses := planHarness(t)
	seedIssueAt(t, h, "ACME-1", phase.Admitted)
	architect := newLiveClaim(t, h, "ACME-1", claim.RoleArchitect)
	statuses.documents[acmeDoc] = "ACME-1"
	statuses.approvals[acmeDoc] = dispatch.Approval{State: "none", LatestVersion: 1, Slug: "plan-md"}
	statuses.plans[planVersion(acmeDoc, 1)] = document

	taken := registerPlan(h, architect.grant(t), "ACME-1", acmeDoc, 1)
	if want := `{"plan":{"version":1,"added":[],"tasks":[{"id":"default","steps":[],"needs":[]}]}}`; taken.Code != http.StatusOK || strings.TrimSpace(taken.Body.String()) != want {
		t.Fatalf("register version 1 = %d %s, want 200 %s: t1, t2 and t3 are elements of default", taken.Code, taken.Body, want)
	}
	got := facts.recorded()
	if len(got) != 1 {
		t.Fatalf("facts = %#v, want the one fact of version 1", got)
	}
	given, ok := got[0].(intake.PlanGiven)
	want := []plan.Element{{ID: "t1", Of: "default", Under: "default"}, {ID: "t2", Of: "default", Under: "default"}, {ID: "t3", Of: "default", Under: "default"}}
	if !ok || len(given.Plan.Tasks) != 1 || given.Plan.Tasks[0].ID != plan.DefaultTask || given.Plan.Tasks[0].Text != "Ship the parser." || !reflect.DeepEqual(given.Plan.Elements, want) {
		t.Fatalf("the fact of version 1 = %#v, want the one task default, its own text alone, and the elements %+v", got[0], want)
	}
}

// needing is block with `needs` writing the words needs.
func needing(block dispatch.DocumentBlock, needs string) dispatch.DocumentBlock {
	block.Attributes["needs"] = needs
	return block
}

// register_plan reads each need as the task it names (plan.FromBlocks) before either check, so a
// task a reference names is needed and the plan recorded and answered names it by its id: the
// first plan, b needing a by a reference, is taken, b alone ending it, and both its fact and its
// answer say b needs ["a"]. A word that names no task gets the reason no release lifts, and
// records nothing. The fault is a route that checks, and records, the words as the blocks write
// them; the control is a FromBlocks that keeps each word whole, under which the first plan is
// refused, its need of a, written as a reference, naming no task of the plan.
func TestRegisterPlanReadsEachNeedAsTheTaskItNames(t *testing.T) {
	h, facts, statuses := planHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	// The words name plan.md as an artifact of LEGION-208, so the document is filed under that slug:
	// a need is read against the plan's own document (plan.FromBlocks).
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

// childRef is the reference to the block id of childDoc filed under the slug plan-md, as Dispatch
// writes a reference to a block of the child's plan.
func childRef(id string) string { return "dispatch://LEGION-209/artifact/plan-md#b-" + id }

// givesWithSlug files childDoc under the slug plan-md, so a need of its blocks written as a
// reference to one of them (childRef) names a block of the plan's own document.
func (w planWorld) givesWithSlug() {
	w.h.handoffs.approvals[childDoc] = dispatch.Approval{State: "none", LatestVersion: 3, Slug: "plan-md"}
}

// register_plan of the plan of tasks a to e for the child, each need written as Dispatch writes a
// reference to a block (c needs b, d needs a and c, e needs d), is taken by the daemon's own
// workflow: it stores each need as the id of the task it names, so plan_tasks.needs of d reads
// {a,c}, and the answer names each task's needs by id, d's ["a","c"] and [] for a task that needs
// none, and every task as added, since it is the generation's first version. The steps of each
// task name no key.
//
// The fault it catches is a plan recorded with the words of its needs, which no reader of a task
// id reads (its control: plan.FromBlocks without its resolution of needs, under which the words
// name no task id, so the plan is refused for each need, which names no task of it).
func TestARegisteredPlanStoresItsNeedsAsTaskIds(t *testing.T) {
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

// An integration task's steps attest the needed implementing tasks its attests list names; with
// no list, or an empty one, they attest none (R24). A task that implements attests its own work
// and its listed inputs only at or after its last implementation step.
func TestRegisterPlanStoresAndUsesOnlySelectedAttestationTargets(t *testing.T) {
	for _, tc := range []struct {
		name      string
		steps     string
		attribute *string
		targets   [][]string
		explicit  []string
		needs     []string
	}{
		{name: "explicit", attribute: new(childRef("a") + "@v2 a"), targets: [][]string{{"a"}, {"a"}}, explicit: []string{"a"}},
		{name: "absent", targets: [][]string{nil, nil}},
		{name: "empty", attribute: new(""), targets: [][]string{{}, {}}, explicit: []string{}},
		{name: "both, reordered", attribute: new("b a"), targets: [][]string{{"b", "a"}, {"b", "a"}}, explicit: []string{"b", "a"}},
		{name: "implements", steps: "implementer tester", attribute: new("a"), targets: [][]string{nil, {"integration", "a"}}, explicit: []string{"a"}},
		{name: "critic before implementation", steps: "critic implementer tester", attribute: new("a"),
			targets: [][]string{nil, nil, {"integration", "a"}}, explicit: []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			steps := tc.steps
			if steps == "" {
				steps = "tester reviewer"
			}
			integration := needing(taskBlock("integration", steps), childRef("a")+" "+childRef("b"))
			if tc.attribute != nil {
				integration.Attributes["attests"] = *tc.attribute
			}
			blocks := []dispatch.DocumentBlock{taskBlock("a", "implementer reviewer"),
				needing(taskBlock("b", "implementer reviewer"), "c"), taskBlock("c", "implementer reviewer"), integration}
			if steps == "critic implementer tester" {
				blocks = append(blocks, dispatch.DocumentBlock{ID: "critic", Type: plan.RoleBlockType,
					Attributes: map[string]string{"type": "review"}, Text: "Review the proposed work."})
			}
			w.h.handoffs.givePlan(childDoc, 1, blocks...)
			answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
			if answer.Code != http.StatusOK {
				t.Fatalf("register plan = %d: %s", answer.Code, answer.Body)
			}
			var p *record.StoredPlan
			var coreState coreworkflow.State
			err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				const issue = "LEGION-209"
				records := record.NewStore()
				if err := records.MarkRunStarted(ctx, tx, issue, 1, "LEGION-208", time.Now(), true); err != nil {
					return err
				}
				var err error
				p, err = records.Plan(ctx, tx, issue, 1)
				if err != nil {
					return err
				}
				coreState, err = workflowcore.New(records, w.engine).Load(ctx, tx, issue, coreworkflow.Event{}, corerun.Kept[coreworkflow.Effect]{})
				return err
			})
			if err != nil || p == nil {
				t.Fatalf("read registered plan: %v, err %v", p, err)
			}
			if !p.TaskAttestations || !coreState.Attests {
				t.Fatal("the stored run did not enable attestation")
			}
			at := slices.IndexFunc(coreState.Tasks, func(task coreworkflow.Task) bool { return task.ID == "integration" })
			if at < 0 || !reflect.DeepEqual(coreState.Tasks[at].AttestationTargets, tc.explicit) {
				t.Errorf("workflow core did not load %q as explicit targets: %+v", tc.explicit, coreState.Tasks)
			}
			for i, want := range tc.targets {
				if got := p.AttestedInputs("integration", i+1); !slices.Equal(got, want) {
					t.Errorf("step %d attests %q, want %q", i+1, got, want)
				}
			}
			var response PlanRegisterResponse
			decodeInto(t, answer, &response)
			i := slices.IndexFunc(response.Plan.Tasks, func(task RegisteredTask) bool { return task.ID == "integration" })
			wantNeeds := []string{"a", "b"}
			if tc.needs != nil {
				wantNeeds = tc.needs
			}
			var wantTargets *[]string
			if tc.explicit != nil {
				wantTargets = &tc.explicit
			}
			if i < 0 || !reflect.DeepEqual(response.Plan.Tasks[i].Needs, &wantNeeds) || !reflect.DeepEqual(response.Plan.Tasks[i].Attests, wantTargets) {
				t.Errorf("expected integration to need %q and explicitly attest %q, got %+v", wantNeeds, tc.explicit, response)
			}
		})
	}
}

// An attests word that names no task of the plan, names work in another issue, or names a task its
// task does not need, the task itself included, is refused, naming the task and the word or task,
// and nothing is recorded (R14, R24): a dropped entry would take away an attester the architect
// named, unseen, and an attester reads only the work its needs supply.
func TestRegisterPlanRefusesAnAttestsWordThatNamesNoTaskOfThePlan(t *testing.T) {
	for _, tc := range []struct{ name, word, why string }{
		{"missing", "missing", "which names no task of this plan"},
		{"another document", "dispatch://LEGION-209/spec#b-a", "which names no task of this plan"},
		{"another issue", "dispatch://LEGION-300/artifact/plan-md#b-a", "which names another issue"},
		{"not a need", childRef("c"), "task integration attests c, which task integration does not need"},
		{"itself", "integration", "task integration attests integration, which task integration does not need"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			integration := needing(taskBlock("integration", "tester reviewer"), childRef("a")+" "+childRef("b"))
			integration.Attributes["attests"] = tc.word + " a"
			w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer"),
				taskBlock("c", "implementer reviewer"), integration)
			answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
			if answer.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body %s", answer.Code, answer.Body)
			}
			var refusal PlanRefusal
			decodeInto(t, answer, &refusal)
			if refusal.Code != "PLAN_REFUSED" || !slices.ContainsFunc(refusal.Reasons, func(r PlanReason) bool {
				return r.Task == "integration" && strings.HasPrefix(r.Reason, "task integration attests ") && strings.Contains(r.Reason, tc.why)
			}) {
				t.Fatalf("refusal = %+v, want PLAN_REFUSED naming integration's attests word %q, %s", refusal, tc.word, tc.why)
			}
			if stored := w.storedPlanIfAny(t); stored != nil {
				t.Fatalf("a refused registration stored the plan %+v", stored)
			}
		})
	}
}

// Two testers that each need the two merging tasks a and b and attest opposite ones make a cycle
// of waits: each tester waits for the merge of the task the other attests, and each merge waits for
// the other tester's pass. Legion cannot run it, so it is refused, naming the four tasks (R14).
func TestRegisterPlanRefusesTheCycleBetweenTwoExplicitAttesters(t *testing.T) {
	for _, tc := range []struct {
		name       string
		tbAttests  bool
		wantStatus int
	}{
		{"both attesters", true, http.StatusConflict},
		{"one attester removed", false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			a, b := taskBlock("a", "implementer"), taskBlock("b", "implementer")
			a.Attributes["merges"], b.Attributes["merges"] = "true", "true"
			ta, tb := needing(taskBlock("ta", "tester"), "a b"), needing(taskBlock("tb", "tester"), "a b")
			ta.Attributes["attests"] = "a"
			if tc.tbAttests {
				tb.Attributes["attests"] = "b"
			}
			w.h.handoffs.givePlan(childDoc, 1, a, b, ta, tb)
			answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
			if answer.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", answer.Code, tc.wantStatus, answer.Body)
			}
			if tc.wantStatus == http.StatusOK {
				if stored := w.storedPlan(t); stored.Version.Version != 1 || len(stored.Tasks) != 4 {
					t.Fatalf("registered plan = %+v, want version 1 with all four tasks", stored)
				}
				return
			}
			var refusal PlanRefusal
			decodeInto(t, answer, &refusal)
			if refusal.Code != "PLAN_REFUSED" || !slices.ContainsFunc(refusal.Reasons, func(reason PlanReason) bool {
				return reason.Task == "a" && strings.Contains(reason.Reason, "form a cycle") &&
					strings.Contains(reason.Reason, "task a") && strings.Contains(reason.Reason, "task b") &&
					strings.Contains(reason.Reason, "task ta") && strings.Contains(reason.Reason, "task tb")
			}) {
				t.Fatalf("refusal = %+v, want a reason of task a naming the wait cycle of a, b, ta and tb", refusal)
			}
			if stored := w.storedPlanIfAny(t); stored != nil {
				t.Fatalf("a refused registration stored the plan %+v", stored)
			}
		})
	}
}

func TestRegisterPlanRefusesACycleFromRefilledAttests(t *testing.T) {
	input := taskBlock("input", "implementer")
	a := needing(taskBlock("a", "implementer"), "input")
	c := needing(taskBlock("c", "planner"), "a")
	tester := needing(taskBlock("t", "tester"), "a c")
	w, grant := startAttestationPlan(t, input, a, c, tester)
	if _, err := w.h.store.Pool().Exec(t.Context(), `update plan_tasks set attests = array['a'], attests_from_needs = true
		where issue = 'LEGION-209' and generation = 1 and task = 't'`); err != nil {
		t.Fatal(err)
	}
	prior := w.storedPlan(t)
	if row, ok := prior.TaskOf("a"); !ok || row.State != record.TaskWaiting {
		t.Fatalf("a must be waiting so that version 2 can change its merge, got %+v", row)
	}
	if row, ok := prior.TaskOf("t"); !ok || !row.AttestsFromNeeds || !slices.Equal(row.Attests, []string{"a"}) {
		t.Fatalf("expected t to have a backfilled attestation of a, got %+v", row)
	}

	a = needing(taskBlock("a", "implementer"), "input")
	a.Attributes["merges"] = "true"
	w.h.handoffs.givePlan(childDoc, 2, input, a, c, tester)
	assertAttestationWaitCycle(t, registerPlan(w.h, grant, "LEGION-209", childDoc, 2))
	if stored := w.storedPlan(t); stored.Version.Version != 1 {
		t.Fatalf("refused version %d replaced version 1", stored.Version.Version)
	}
}

func TestRegisterPlanTakesACycleBrokenByATakenMerge(t *testing.T) {
	for _, tc := range []struct {
		name   string
		merged bool
	}{
		{"merge taken", true},
		{"merge still pending", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := taskBlock("a", "implementer")
			a.Attributes["merges"] = "true"
			c := needing(taskBlock("c", "planner"), "a")
			w, grant := startAttestationPlan(t, a, c)
			if tc.merged {
				if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					records := record.NewStore()
					if err := records.SetPassedHead(ctx, tx, "LEGION-209", 1, "a", headSHA); err != nil {
						return err
					}
					return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "LEGION-209", 1, "a"),
						record.TaskPlace{Kind: record.PlaceMerge}, record.TaskDone)
				}); err != nil {
					t.Fatalf("record a's taken merge: %v", err)
				}
			}
			prior := w.storedPlan(t)
			input, _ := prior.TaskOf("a")
			if prior.MergedByItself(input) != tc.merged {
				t.Fatalf("a must be merged=%t before version 2, got %+v", tc.merged, input)
			}

			tester := needing(taskBlock("t", "tester"), "a c")
			tester.Attributes["attests"] = "a"
			w.h.handoffs.givePlan(childDoc, 2, a, c, tester)
			answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2)
			if !tc.merged {
				assertAttestationWaitCycle(t, answer)
				return
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 after a's merge; body %s", answer.Code, answer.Body)
			}
			if stored := w.storedPlan(t); stored.Version.Version != 2 {
				t.Fatalf("stored version = %d, want 2", stored.Version.Version)
			}
		})
	}
}

func assertAttestationWaitCycle(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if refusal.Code != "PLAN_REFUSED" || !slices.ContainsFunc(refusal.Reasons, func(reason PlanReason) bool {
		return strings.Contains(reason.Reason, "form a cycle") && strings.Contains(reason.Reason, "task a") &&
			strings.Contains(reason.Reason, "task c") && strings.Contains(reason.Reason, "task t")
	}) {
		t.Fatalf("refusal = %+v, want a wait cycle naming a, c and t", refusal)
	}
}

func TestRegisterPlanIgnoresAnAttestsEntryOfATaskWithNoImplementation(t *testing.T) {
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	a := taskBlock("a", "implementer reviewer")
	b := needing(taskBlock("b", "tester"), "a")
	review := needing(taskBlock("review", "reviewer"), "b")
	review.Attributes["attests"] = "b"
	w.h.handoffs.givePlan(childDoc, 1, a, b, review)
	if answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("register plan = %d: %s", answer.Code, answer.Body)
	}
	w.firstStep(t)
	stored := w.storedPlan(t)
	if !stored.TaskAttestations {
		t.Fatal("the run did not start with task attestations")
	}
	if row, _ := stored.TaskOf("review"); !slices.Equal(row.Attests, []string{"b"}) {
		t.Errorf("review stored attests %q, want [b]", row.Attests)
	}
	if got := stored.AttestedInputs("review", 1); len(got) != 0 {
		t.Errorf("review attests %q, want nothing: b has no implementation step", got)
	}
}

// A task with an attesting step that lists a needed task with no implementation step, and a task
// with no attesting step that lists a needed task, are both taken: neither list names work Legion
// cannot run.
func TestRegisterPlanChecksOnlyTargetsTheTaskWouldAttest(t *testing.T) {
	for _, tc := range []struct{ name, steps, needs string }{
		{"a target with no implementation step", "reviewer", "b through"},
		{"no attesting step", "planner", "b through"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			a := taskBlock("a", "implementer reviewer")
			b := needing(taskBlock("b", "tester"), "a")
			through := needing(taskBlock("through", "planner"), "b")
			last := needing(taskBlock("last", tc.steps), tc.needs)
			last.Attributes["attests"] = "b"
			w.h.handoffs.givePlan(childDoc, 1, a, b, through, last)
			if answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
				t.Fatalf("register plan = %d: %s", answer.Code, answer.Body)
			}
		})
	}
}

func TestRegisterPlanTakesAVersionThatLeavesAnAttestedTaskNoImplementation(t *testing.T) {
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	work := taskBlock("work", "implementer reviewer")
	input := needing(taskBlock("input", "implementer reviewer"), "work")
	review := needing(taskBlock("review", "tester"), "input")
	review.Attributes["attests"] = "input"
	w.h.handoffs.givePlan(childDoc, 1, work, input, review)
	grant := w.root.grant(t)
	if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("register first plan = %d: %s", answer.Code, answer.Body)
	}
	w.firstStep(t)
	if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(ctx, tx, "LEGION-209", 1)
		if err != nil {
			return err
		}
		for _, state := range []struct {
			id       string
			position int
			state    record.TaskState
		}{{"work", 2, record.TaskDone}, {"input", 2, record.TaskPassed}, {"review", 1, record.TaskRunning}} {
			task, _ := stored.TaskOf(state.id)
			if err := records.MoveTask(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: state.position}, state.state); err != nil {
				return err
			}
		}
		task, _ := stored.TaskOf("input")
		return records.StopTask(ctx, tx, task.ID, "Change task input.")
	}); err != nil {
		t.Fatalf("move the plan to the stopped input and running attester: %v", err)
	}
	input.Attributes["steps"] = "planner"
	w.h.handoffs.givePlan(childDoc, 2, work, input, review)
	if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2); answer.Code != http.StatusOK {
		t.Fatalf("register version 2 = %d: %s", answer.Code, answer.Body)
	}
	if got := w.storedPlan(t).AttestedInputs("review", 1); len(got) != 0 {
		t.Errorf("review attests %q, want nothing: input has no implementation step", got)
	}
}

func TestRegisterPlanStoresAttestsWithoutChangingItsStartedRunMode(t *testing.T) {
	for _, mode := range []string{"legacy", "legacy without a run row", "current"} {
		t.Run(mode, func(t *testing.T) {
			legacy := mode != "current"
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			a, b := taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer")
			precheck := needing(taskBlock("precheck", "reviewer"), "a b")
			integration := needing(taskBlock("integration", "tester"), "a b precheck")
			w.h.handoffs.givePlan(childDoc, 1, a, b, precheck, integration)
			grant := w.root.grant(t)
			if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
				t.Fatalf("register first plan = %d: %s", answer.Code, answer.Body)
			}
			if legacy {
				if _, err := w.h.store.Pool().Exec(t.Context(), "alter table run_retros alter column task_attestations set default false"); err != nil {
					t.Fatal(err)
				}
			}
			w.firstStep(t)
			if mode == "legacy without a run row" {
				result, err := w.h.store.Pool().Exec(t.Context(), "delete from run_retros where issue = 'LEGION-209' and generation = 1")
				if err != nil || result.RowsAffected() != 1 {
					t.Fatalf("remove only the fixture's run row: %v, %v", result, err)
				}
			}
			read := func() *record.StoredPlan {
				t.Helper()
				var stored *record.StoredPlan
				if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					var err error
					stored, err = record.NewStore().Plan(ctx, tx, "LEGION-209", 1)
					return err
				}); err != nil || stored == nil {
					t.Fatalf("read plan after the run started: %v", err)
				}
				return stored
			}
			before := read()
			target, _ := before.TaskOf("a")
			attester, _ := before.TaskOf("integration")
			if before.TaskAttestations == legacy || target.State != record.TaskRunning || attester.State != record.TaskWaiting {
				t.Fatalf("wrong run for the control: mode=%t, a=%s, integration=%s", before.TaskAttestations, target.State, attester.State)
			}
			precheck.Attributes["attests"] = "b"
			integration.Attributes["attests"] = "a"
			w.h.handoffs.givePlan(childDoc, 2, a, b, precheck, integration)
			answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2)
			if answer.Code != http.StatusOK {
				t.Fatalf("register later plan = %d: %s", answer.Code, answer.Body)
			}
			after := read()
			if after.TaskAttestations != before.TaskAttestations {
				t.Fatal("giving a plan version changed the run's attestation mode")
			}
			for _, tc := range []struct{ task, target string }{{"precheck", "b"}, {"integration", "a"}} {
				row, ok := after.TaskOf(tc.task)
				want := []string{tc.target}
				if !ok || !slices.Equal(row.Attests, want) {
					t.Errorf("later plan's %s stored %q, want %q", tc.task, row.Attests, want)
				}
				if legacy {
					want = nil
				}
				if got := after.AttestedInputs(tc.task, 1); !slices.Equal(got, want) {
					t.Errorf("later plan's %s attests %q, want %q", tc.task, got, want)
				}
			}
			var told []string
			for _, reason := range w.notTaken(t) {
				if strings.Contains(reason, "names attests") {
					told = append(told, reason)
				}
			}
			switch {
			case legacy && (len(told) != 1 || !strings.Contains(told[0], "precheck, integration") || !strings.Contains(told[0], "without task attestations")):
				t.Errorf("the architect was told %q, want one notice naming precheck and integration in a run without task attestations", told)
			case !legacy && len(told) != 0:
				t.Errorf("the architect was told %q, want nothing in a run with task attestations", told)
			}
			if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2); answer.Code != http.StatusOK {
				t.Fatalf("register version 2 again = %d: %s", answer.Code, answer.Body)
			}
			if got := w.notTaken(t); legacy && len(got) != len(told) {
				t.Errorf("giving the version in force again told the architect again: %q", got)
			}
			if !legacy {
				// Start the precheck at its attesting step with b selected, then register a new list
				// without interrupting the current attempt.
				row, ok := after.TaskOf("precheck")
				if !ok {
					t.Fatal("version 2 has no precheck")
				}
				place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
				if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					return record.NewStore().MoveTask(ctx, tx, row.ID, place, record.TaskRunning)
				}); err != nil {
					t.Fatal(err)
				}
				nextPrecheck := needing(taskBlock("precheck", "reviewer"), "a b")
				nextPrecheck.Attributes["attests"] = "a"
				w.h.handoffs.givePlan(childDoc, 3, a, b, nextPrecheck, integration)
				if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 3); answer.Code != http.StatusOK {
					t.Fatalf("register version 3 = %d, want 200: %s", answer.Code, answer.Body)
				}
				current := read()
				row, ok = current.TaskOf("precheck")
				if !ok || !current.TaskAttestations || current.Version.Version != 3 ||
					row.State != record.TaskRunning || row.Place != place || !slices.Equal(row.Attests, []string{"a"}) {
					t.Fatalf("want version 3 to keep precheck running at step 1 and select a, got version %d, mode %t, precheck %+v",
						current.Version.Version, current.TaskAttestations, row)
				}
				if got := current.AttestedInputs("precheck", 1); !slices.Equal(got, []string{"b"}) {
					t.Errorf("precheck's current attempt attests %q, want [b]", got)
				}
			}
		})
	}
}

// storedPlan is the plan of LEGION-209 at generation 1 as the store holds it.
func (w planWorld) storedPlan(t *testing.T) *record.StoredPlan {
	t.Helper()
	stored := w.storedPlanIfAny(t)
	if stored == nil {
		t.Fatal("the store holds no plan of LEGION-209")
	}
	return stored
}

// storedPlanIfAny is the plan of LEGION-209 at generation 1 as the store holds it, nil for none.
func (w planWorld) storedPlanIfAny(t *testing.T) *record.StoredPlan {
	t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = record.NewStore().Plan(ctx, tx, "LEGION-209", 1)
		return err
	}); err != nil {
		t.Fatalf("read the plan of LEGION-209: %v", err)
	}
	return stored
}

// registeredAdded is the `added` of register_plan's answer to giver's give of version of childDoc
// for the child: the test fails unless the answer is 200 naming that version and a list.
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

// register_plan's answer names each task its version adds over the version in force, in the plan's
// order (`plan.added`), as the daemon's own workflow recorded it on the version when it took it
// (record.PlanVersion.Added): every task of the generation's first version, the one task a later
// version adds and no task beside it, and none, an empty list and never null, for a version that
// changes a task's steps and adds no task. The version in force, given again, is answered with
// what it first added, read back from the store (record.Store.PlanAdded) though the workflow
// writes nothing of a give of it. A version below it is refused, even when the store still holds
// that version.
//
// The fault it catches is an answer that names every task of the version given, as the given
// document would (its control: workflow's addedTasks taking every task of the version as added,
// under which version 2 answers a, b and c).
func TestRegisterPlanNamesTheTasksItsVersionAdds(t *testing.T) {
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

// A plan whose tasks need each other in a cycle is refused, and among its reasons is the cycle's,
// which names the chain. The fault is a cycle taken, whose tasks would wait for each other for
// ever; the control is Validate without its check of cycles, under which the plan is taken.
func TestRegisterPlanRefusesACycleOfNeedsNamingIt(t *testing.T) {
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

// A refused plan's answer stays within a byte bound, whatever the plan holds. Repeated causes are
// limited per kind by plan.MostReasons, with the remaining total in both `error` and `reasons`.
// A task id longer than steprecord.TaskIDMax is refused; quoted values are cut to
// plan.MostQuotedBytes and marked. Named cycle links are limited to plan.MostReasons. Every row
// checks HTTP 409 PLAN_REFUSED, bounded bytes and no recorded fact.
// Rows with repeated causes also check their overflow totals in both answer fields, and rows
// with long quoted values check their truncation marks. The aggregate number of reasons is not
// part of this bound: independent validation rules can change which causes a plan meets.
//
// Three rows put 1 MiB of words in one plan_task attribute: 262,144 needs words that name no task,
// 209,712 roles nobody defines, and 80,659 steps acceptance:k whose key acceptance does not take.
// Three more exercise cycle chains and quotes: a ring of 40,000 tasks, a task whose id is 900 KB,
// and a task whose one need is a word of 1 MiB. The faults are an answer with a reason for every
// cause, or one quoting values or a cycle's chain whole. The controls remove the per-kind reason
// limit, or the cuts in quoted and chainOf: the corresponding rows must then fail their byte
// bounds. The same 40,000 tasks needing none meet no cause, so Legion takes them as one plan (its
// control: Supported with the release before's checks of the count of tasks that no task needs
// and of tasks that merge, under which that plan is refused).
func TestRegisterPlanAnswersAPlanOfManyCausesWithinABound(t *testing.T) {
	// perKind is plan.MostReasons reasons of one kind and its count, each written twice (in
	// `error` and in `reasons`) at under 200 bytes with its JSON.
	const perKind = (plan.MostReasons + 1) * 2 * 200
	// longReason is the longest reason: its sentence, under 300 bytes, and a list of
	// plan.MostReasons pairs of task ids, `<id> needs <id>, ` (a cycle's chain), which is longer
	// than a word cut to plan.MostQuotedBytes with its mark. perLongKind is plan.MostReasons such
	// reasons and a count, each written twice with its task id and its JSON.
	const longReason = 300 + plan.MostReasons*(2*steprecord.TaskIDMax+len(" needs , "))
	const perLongKind = (plan.MostReasons + 1) * (2*longReason + steprecord.TaskIDMax + 50)
	const mib = 1 << 20
	// digits is i written in n digits of the base len(alphabet), the first digit the largest.
	digits := func(i int, alphabet string, n int) string {
		word := make([]byte, n)
		for at := n - 1; at >= 0; at-- {
			word[at] = alphabet[i%len(alphabet)]
			i /= len(alphabet)
		}
		return string(word)
	}
	// Each three-character word over 64 characters, each a need that names no task.
	words := make([]string, 64*64*64)
	for i := range words {
		words[i] = digits(i, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-_", 3)
	}
	// The implementer, then roles of four characters, a letter and three of [a-z0-9-], each once.
	const letters, rest = "abcdefghijklmnopqrstuvwxyz", "abcdefghijklmnopqrstuvwxyz0123456789-"
	roles := []string{"implementer"}
	for i := range (mib - len("implementer ")) / len("abcd ") {
		roles = append(roles, string(letters[i/(37*37*37)])+digits(i, rest, 3))
	}
	// A step of another role may name any key, and acceptance takes the key owner alone, so each
	// step acceptance:k is refused for its key.
	steps := mib / len("acceptance:k ")
	keyed := strings.TrimSuffix(strings.Repeat("acceptance:k ", steps), " ")
	// The ring: t00000 to t39999, each needing the next and the last the first; and the same 40,000
	// tasks needing none.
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
		cut    string // the mark of a value quoted in part, which the sentence holds
	}{
		{"262,144 needs words that name no task", []dispatch.DocumentBlock{needing(taskBlock("a", "implementer reviewer"), strings.Join(words, " "))},
			perKind, []int{len(words) - plan.MostReasons}, ""},
		{"209,712 roles nobody defines", []dispatch.DocumentBlock{taskBlock("a", strings.Join(roles, " "))},
			perKind, []int{len(roles) - 1 - plan.MostReasons}, ""},
		// Repeated invalid acceptance keys exercise the per-kind limit within this byte budget.
		{"80,659 steps acceptance:k", []dispatch.DocumentBlock{taskBlock("a", keyed)},
			4 * perKind, []int{steps - plan.MostReasons}, ""},
		// The cycle's chain is bounded.
		{"a ring of 40,000 tasks", ring, perLongKind, nil, ""},
		// A long id must be quoted in part, even beside steps that would name it in their reasons.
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
	t.Run("40,000 tasks that no task needs", func(t *testing.T) {
		h, facts, statuses := planHarness(t)
		architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
		statuses.givePlan(planDoc, 1, free...)
		if answer := registerPlan(h, architect.grant(t), "LEGION-208", planDoc, 1); answer.Code != http.StatusOK {
			t.Fatalf("40,000 tasks that no task needs are answered %d %.3000s, want 200", answer.Code, answer.Body)
		}
		if got := facts.recorded(); len(got) != 1 {
			t.Fatalf("the taken registration recorded %d facts, want 1", len(got))
		}
	})
}

// plantedUser is the user name a planted URL carries as its userinfo, 300 bytes, written as the
// redact package's tests write theirs: a user name with no password, which a secret scanner takes
// for no credential, and which redact.URLCredentials removes as it removes a password or a token.
// plantedURL carries it, and redactedURL is what the URL rule (redact.URLCredentials) leaves of
// plantedURL, read from the rule and never written out here, so that a rule that removes the
// userinfo and one that writes a mark in place of the whole authority both leave the test true;
// it is still past plan.MostQuotedBytes, so a reason quotes it cut.
var (
	plantedUser = strings.Repeat("planted-reader-", 20)
	plantedURL  = "https://" + plantedUser + "@h.example/" + strings.Repeat("p", 200)
	redactedURL = redact.URLCredentials(plantedURL)
)

// credentialIn is the first run of six bytes of plantedUser that text holds, and "" where it holds
// none.
func credentialIn(text string) string {
	for at := 0; at+6 <= len(plantedUser); at++ {
		if part := plantedUser[at : at+6]; strings.Contains(text, part) {
			return part
		}
	}
	return ""
}

// register_plan's answer to a plan whose words carry a URL with a credential holds no byte of the
// credential, in its `error` and in each of its `reasons`, however long the word: the plan
// package reads each word it quotes whole through the URL rule before it cuts it, so the route's
// own redaction of `error` has nothing left to find, and `reasons`, which the route writes as they
// came, holds what the rule left. A need, a step whose role is the URL, a step whose key is the
// URL, a task block's id, a role block's id and one id on two blocks each carry plantedURL. Each
// answer quotes redactedURL cut and marked, in a reason of the task named and in the sentence, and
// holds no run of six bytes of plantedUser. The fault is a cut made before the rule, which ends
// inside the userinfo, before its "@", so the route's redaction of `error` finds no userinfo and
// `reasons` are never redacted; the control is the plan package's quoted cutting first, under
// which each answer keeps 120 bytes of plantedUser in both.
func TestRegisterPlanQuotesNoByteOfAURLsCredential(t *testing.T) {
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

// The rules of a later version are the workflow's, which answers each refusal of them as
// a committed refusal of the fact: the route writes it as it came, a refused plan with its
// reasons beside the code.
func TestRegisterPlanAnswersTheWorkflowsRefusals(t *testing.T) {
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

// An owner gives the plan before the work starts: a root after its own start and before
// its gate opens, and a child before release_children records it, which the daemon has no record
// of yet. The route takes a plan for such a child when Dispatch's parent chain reaches the
// architect's tree and the child has not entered the workflow, and records it at generation 0;
// it answers an issue whose chain does not reach the tree, a key Dispatch does not have, one in
// the workflow already, and a recorded issue of another tree, as release_children answers them.
//
// This is the route's half: what the engine does with the fact — the
// root's gate opens and its first step is implementing, the released child's first phase is
// implementing, and the same child released with no plan given starts planning — is the engine's
// half, which reads these facts by these names (intake.PlanGiven).
func TestAPlanGivenBeforeTheWorkStartsIsTheFirstStep(t *testing.T) {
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

// A plan names the owner that gave it: the architect of tree LEGION-208 gives a plan for
// LEGION-209 before releasing it, and the fact names that architect. Once LEGION-209 is admitted
// again as a root of its own, the plan is its new architect's to give: that architect's plan is
// recorded at the issue's run, naming it. Dispatch still puts LEGION-209 under LEGION-208, so the
// first architect's next give reaches the workflow at generation 0, naming LEGION-208 as the tree
// whose release would have to take the issue (intake.PlanGiven.Adopting). The workflow refuses it
// for a root handed over as a root of its own (workflow's releasedToFirstStep, AdoptionRefusal),
// which TestAPlanGivenBeforeAParkedTreesMembersReleaseIsTheOneItsFirstStepRuns holds on the engine.
//
// This is the route's half: that the first step of the re-admitted root
// takes no plan of an earlier owner — the default steps or its own owner's plan, the log line and
// the `plan-not-taken` notice — is the engine's half, which reads GivenBy.
func TestAPlanOfAnEarlierOwnerIsNotTaken(t *testing.T) {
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

// seedMember records key in tree at admitted in its first run, a child of the tree's root.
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

// Who owns a recorded issue is one rule, record.ArchitectOfTree: an architect of the issue's tree
// now, the root's or a sub-architect's, the rule the workflow holds the giver of a stored plan to
// at the issue's first step. A sub-architect, the architect of LEGION-211, gives a plan for
// LEGION-209 while LEGION-211 stands in the tree LEGION-208. Once LEGION-211 stands in a tree of
// its own it is no architect of that tree, whatever tree its claim was registered in:
// register_plan and stop_task both refuse it, and the root's architect is still taken.
func TestAnArchitectWhoseIssueLeftTheTreeOwnsNoIssueOfIt(t *testing.T) {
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

// stop_task is the owner's stop of one task of a recorded issue: the architect of the
// issue's tree asks for it, and the route records the one fact the workflow stops the task by
// (intake.TaskStopped), each request its own, so a task stopped, started again by a later version
// and stopped once more is stopped twice. Whether the plan holds the task and whether it is done
// is the workflow's to answer, in the words the route writes as they came.
func TestStopTaskRecordsTheOwnersStop(t *testing.T) {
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
	// The fact carries the generation the route read, which the workflow judges again.
	stop := intake.TaskStopped{Issue: "LEGION-208", Task: "a", By: architect.token, Generation: 1}
	if got, want := facts.recorded(), []intake.Fact{stop, stop}; !reflect.DeepEqual(got, want) {
		t.Fatalf("facts = %#v, want %#v: each stop its own fact", got, want)
	}

	for _, refusal := range []*intake.Refusal{intake.TaskNotFound("LEGION-208", "b", []string{"a"}), intake.FinishedTask("LEGION-208", "a", record.TaskDone, intake.StopOfTask)} {
		facts.refusal = refusal
		refusedSaying(t, stopTask(h, architect.grant(t), "LEGION-208", "a"), refusal.Status, refusal.Code, refusal.Message)
	}
}

// ownerKeyedSteps is a plan's steps that name role with the key owner, which this release does
// not carry out for any role but acceptance: implementer role:owner and a step after it that
// attests the implementer's work (the tester, or the reviewer where role is the tester), since a
// step of the key owner attests nothing, or role:owner reviewer for an implementation role, so the
// key is the plan's cause.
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

// Each plan this release does not carry out yet is refused through register_plan with 409
// PLAN_REFUSED, each reason saying it does not carry it out yet, and no fact is recorded: one plan
// for each family the release refuses (plan.Supported), (a) a key owner on a role but acceptance,
// one row for each role plan.BuiltinRoles lists but acceptance, built from the roles themselves so
// that a new role gets its row (ownerKeyedSteps), (b1) acceptance with no key, (b2) acceptance with
// another key, (c) no step implementer, (d) a review step before any implementer and (f) an
// acceptance with no step before it. Its family (a) rows are built from Legion's own roles
// (plan.BuiltinRoles), so none names a role a plan defines.
// A plan's role block is taken (plan.Supported refuses none), and the key owner on a step of a role
// the plan defines is refused by the same cause as on one of Legion's (plan.stepReasons).
//
// The control: the causes of these families deleted from plan.stepReasons, on a scratch copy, make
// each registration taken.
func TestEachPlanThisReleaseDoesNotCarryOutYetIsRefused(t *testing.T) {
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

// A refusal prints configured model entries to an API caller. A token-shaped configured value
// is named by its entry number, never echoed; the same raw value remains valid model membership.
// The deployment gives no roles, so the server defaults them to Legion's own, and that default
// must keep the deployment's models and their shown list.
func TestRegisterPlanWithholdsTokenShapedConfiguredModels(t *testing.T) {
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

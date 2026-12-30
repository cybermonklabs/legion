package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type dependencyPlanIssue struct {
	taskWorkflowRig
	plan string
}

func newDependencyPlanIssue(t *testing.T, tour *routeTour, tasks ...string) dependencyPlanIssue {
	t.Helper()
	project := tour.project(t)
	var spec strings.Builder
	spec.WriteString("## Prose\n\nThis passage is not a task.\n\n")
	var planTasks []map[string]any
	for _, task := range tasks {
		spec.WriteString(":::plan_task{#" + task + "}\nCarry out " + task + ".\n:::\n\n")
		planTasks = append(planTasks, graphTask(task))
	}
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": project, "title": "Dependency plan", "spec": spec.String(),
	}, "alice")
	issue := decodeBody[tourIssue](t, wantStatus(t, "create issue with task blocks", created, http.StatusCreated))
	awaitSettled(t, tour.database, issue.Document)
	rig := dependencyPlanIssue{taskWorkflowRig{tour, issue, outageByItsDaemon(t, tour, project, nil).As}, uuid.NewString()}
	wantStatus(t, "select independent tasks", tour.serve(rig.selection(t, rig.plan, 1, planTasks...)), http.StatusOK)
	return rig
}

func graphTask(id string, needs ...string) map[string]any {
	return map[string]any{"id": id, "role": "implementer", "needs": needs, "merges": false}
}

func (rig dependencyPlanIssue) selection(t *testing.T, id string, generation int, tasks ...map[string]any) *http.Request {
	return rig.versionSelection(t, id, generation, 1, tasks...)
}

func (rig dependencyPlanIssue) versionSelection(t *testing.T, id string, generation, version int, tasks ...map[string]any) *http.Request {
	t.Helper()
	return rig.requestFor(t, http.MethodPut, "/plans/"+id, rig.daemon, map[string]any{
		"source": "owner", "artifact_id": rig.issue.Document, "version": version, "generation": generation, "tasks": tasks,
	})
}

func (rig dependencyPlanIssue) need(task string) string {
	return "dispatch://" + rig.issue.Key + "/spec#b-" + task
}

func (rig dependencyPlanIssue) assertSelected(t *testing.T, want string) {
	t.Helper()
	plan, err := workflowstore.NewestPlan(t.Context(), rig.database.Pool, rig.issue.Key)
	if err != nil || plan == nil || plan.ID != want {
		t.Fatalf("selected plan for %s = %+v, %v, want %s", rig.issue.Key, plan, err, want)
	}
}

func (rig dependencyPlanIssue) assertSelectedVersion(t *testing.T, want int) {
	t.Helper()
	plan, err := workflowstore.NewestPlan(t.Context(), rig.database.Pool, rig.issue.Key)
	if err != nil || plan == nil || plan.ID != rig.plan || plan.Document == nil || plan.Document.Version != want {
		t.Fatalf("selected plan for %s = %+v, %v, want %s version %d", rig.issue.Key, plan, err, rig.plan, want)
	}
}

func queueDependencyWrites(t *testing.T, tour *routeTour, first, second *http.Request) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	ctx := t.Context()
	barrier, err := tour.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback(ctx)
	if err := lockDeploymentIssueDependencies(ctx, barrier); err != nil {
		t.Fatal(err)
	}
	queue := func(request *http.Request) <-chan *httptest.ResponseRecorder {
		t.Helper()
		handler, pid := oneConnectionHandler(t, tour.served.deps)
		results := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			results <- response
		}()
		if early, answered := storetest.WaitForQueuedBehind(t, barrier, pid, results); answered {
			t.Fatalf("backend %d answered %d before waiting on the dependency lock: %s", pid, early.Code, early.Body.String())
		}
		return results
	}
	firstResult, secondResult := queue(first), queue(second)
	if err := barrier.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return <-firstResult, <-secondResult
}

func assertPlanDependencyRefusal(t *testing.T, response *httptest.ResponseRecorder, named string) {
	t.Helper()
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), named) {
		t.Fatalf("wanted plan refusal naming %q, got %d %s", named, response.Code, response.Body.String())
	}
}

//nolint:paralleltest // Each phase installs a process-wide document writer schema.
func TestDirectPlanSelectionFollowsTheQualifiedNeedWriterSchema(t *testing.T) {
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	producer := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work")
	candidate := uuid.NewString()
	task := graphTask("work", producer.need("work"))
	withWriter := func(t *testing.T, version int) {
		t.Helper()
		restore, err := pmdoc.UseManifestForTest(manifestAsOf(t, version))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(restore)
	}

	t.Run("staged need at version 25", func(t *testing.T) {
		withWriter(t, 25)
		got := tour.serve(consumer.selection(t, candidate, 2, task))
		assertPlanDependencyRefusal(t, got, "cannot introduce needs into other issues")
		consumer.assertSelected(t, consumer.plan)
	})
	t.Run("enabled need at version 26", func(t *testing.T) {
		withWriter(t, 26)
		wantStatus(t, "select the same qualified need", tour.serve(consumer.selection(t, candidate, 2, task)), http.StatusOK)
		consumer.assertSelected(t, candidate)
	})
	t.Run("retained need at version 25", func(t *testing.T) {
		withWriter(t, 25)
		consumer.plan = candidate
		editToVersion(t, tour.handler, consumer.issue.Document, 2, map[string]any{
			"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
		})
		wantStatus(t, "select a later version retaining the same need",
			tour.serve(consumer.versionSelection(t, candidate, 2, 2, task)), http.StatusOK)
		consumer.assertSelectedVersion(t, 2)
	})
}

func useQualifiedPlanWriter(t *testing.T) {
	t.Helper()
	t.Cleanup(pmdoc.CreateStagedForTest())
}

func TestPlanDependencyConcurrentSelections(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	a := newDependencyPlanIssue(t, tour, "work")
	b := newDependencyPlanIssue(t, tour, "work", "independent")
	for _, rig := range []dependencyPlanIssue{a, b} {
		editToVersion(t, tour.handler, rig.issue.Document, 2, map[string]any{
			"op": "replace", "find": "Carry out work.", "with": "Carry out the revised work.",
		})
	}
	first, second := queueDependencyWrites(t, tour,
		a.versionSelection(t, a.plan, 1, 2, graphTask("work", b.need("work"))),
		b.versionSelection(t, b.plan, 1, 2, graphTask("work", a.need("work")), graphTask("independent")),
	)
	wantStatus(t, "first selection reaches the other issue's original task", first, http.StatusOK)
	assertPlanDependencyRefusal(t, second, "cycle")
	a.assertSelectedVersion(t, 2)
	b.assertSelectedVersion(t, 1)
	independent := b.versionSelection(t, b.plan, 1, 2, graphTask("work"), graphTask("independent", a.need("work")))
	wantStatus(t, "the reverse issue direction uses independent tasks", tour.serve(independent), http.StatusOK)
	b.assertSelectedVersion(t, 2)
}

func TestPlanDependencyConcurrentBlockedBy(t *testing.T) {
	useQualifiedPlanWriter(t)
	for _, planFirst := range []bool{true, false} {
		name := "blocker first"
		if planFirst {
			name = "plan first"
		}
		t.Run(name, func(t *testing.T) {
			tour := newRouteTour(t)
			activateQualifiedNeedFixture(t, tour.database)
			a := newDependencyPlanIssue(t, tour, "work")
			b := newDependencyPlanIssue(t, tour, "work")
			planID := uuid.NewString()
			selection := a.selection(t, planID, 2, graphTask("work", "dispatch://"+b.issue.Key))
			patch := b.requestFor(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{"blocked_by": []string{a.issue.Key}})
			if planFirst {
				first, second := queueDependencyWrites(t, tour, selection, patch)
				wantStatus(t, "first plan waits for the whole issue", first, http.StatusOK)
				if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "ISSUE_CYCLE") {
					t.Fatalf("blocked_by must refuse cycle: %d %s", second.Code, second.Body.String())
				}
				a.assertSelected(t, planID)
			} else {
				first, second := queueDependencyWrites(t, tour, patch, selection)
				wantStatus(t, "first blocker write commits", first, http.StatusOK)
				assertPlanDependencyRefusal(t, second, "cycle")
				a.assertSelected(t, a.plan)
			}
			var linked bool
			if err := tour.database.Pool.QueryRow(t.Context(), `
				select exists (select from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = $2)
			`, b.issue.Key, a.issue.Key).Scan(&linked); err != nil || linked == planFirst {
				t.Fatalf("committed blocker edge=%t, want %t, err=%v", linked, !planFirst, err)
			}
		})
	}
}

func TestPlanDependencyRefusesUnavailableTaskEndpoints(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	consumer := newDependencyPlanIssue(t, tour, "work")
	target := newDependencyPlanIssue(t, tour, "work")
	blocks := decodeBody[[]model.ArtifactBlock](t, wantStatus(t, "read the ordinary prose in the plan document",
		dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/artifacts/"+target.issue.Document+"/blocks", nil, "alice"), http.StatusOK))
	var prose string
	for _, block := range blocks {
		if block.Type == "heading" {
			prose = target.need(block.ID)
			break
		}
	}
	if prose == "" {
		t.Fatal("the selected plan's document has no prose endpoint")
	}
	for _, ref := range []string{target.need("missing"), prose} {
		t.Run(ref, func(t *testing.T) {
			assertPlanDependencyRefusal(t, tour.serve(consumer.selection(t, uuid.NewString(), 2, graphTask("work", ref))), ref)
			consumer.assertSelected(t, consumer.plan)
		})
	}
	tx, err := tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	actor := model.Actor{Kind: "user", ID: "alice"}
	project := legionProjectOf(target.issue.Key)
	if _, _, err := access.SetOwner(t.Context(), tx, tour.served.deps.Events, project, "alice", actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(t.Context(), tx, tour.served.deps.Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	ref := target.need("work")
	assertPlanDependencyRefusal(t, tour.serve(consumer.selection(t, uuid.NewString(), 2, graphTask("work", ref))), ref)
	consumer.assertSelected(t, consumer.plan)
}

func TestPlanDependencyTargetRemovalAndRegistration(t *testing.T) {
	useQualifiedPlanWriter(t)
	for _, removalFirst := range []bool{true, false} {
		name := "register first"
		if removalFirst {
			name = "remove first"
		}
		t.Run(name, func(t *testing.T) {
			tour := newRouteTour(t)
			activateQualifiedNeedFixture(t, tour.database)
			producer := newDependencyPlanIssue(t, tour, "target", "independent")
			consumer := newDependencyPlanIssue(t, tour, "wait")
			secondConsumer := newDependencyPlanIssue(t, tour, "wait")
			if !removalFirst {
				wantStatus(t, "register another waiting architect", tour.serve(secondConsumer.selection(t, uuid.NewString(), 2,
					graphTask("wait", producer.need("target")))), http.StatusOK)
			}
			removeID, waitID := uuid.NewString(), uuid.NewString()
			remove := producer.selection(t, removeID, 2, graphTask("independent"))
			register := consumer.selection(t, waitID, 2, graphTask("wait", producer.need("target")))
			if removalFirst {
				first, second := queueDependencyWrites(t, tour, remove, register)
				wantStatus(t, "remove before registration", first, http.StatusOK)
				assertPlanDependencyRefusal(t, second, producer.need("target"))
				consumer.assertSelected(t, consumer.plan)
			} else {
				first, second := queueDependencyWrites(t, tour, register, remove)
				wantStatus(t, "bind a waiting edge before removal", first, http.StatusOK)
				wantStatus(t, "remove a target with committed dependents", second, http.StatusOK)
				consumer.assertSelected(t, waitID)
				for _, waiting := range []dependencyPlanIssue{consumer, secondConsumer} {
					current := readDependencyWorkflow(t, waiting.taskWorkflowRig)
					slots := current.Tasks
					if len(slots) != 1 || slots[0].ID != "wait" || slots[0].Ready {
						t.Fatalf("the removed target must leave the current slot waiting: %+v", slots)
					}
					var notices int
					if err := tour.database.Pool.QueryRow(t.Context(), `
						select count(*) from events e join delivery_intents d on d.event_id = e.id
						where e.issue_key = $1 and e.type = 'comment.created' and d.target = $2
						  and e.payload->>'body' like '%' || $3 || '%'
					`, waiting.issue.Key, "role:"+legionRoleTokenOf(waiting.issue.Key, "architect"), producer.need("target")).Scan(&notices); err != nil {
						t.Fatal(err)
					}
					if notices != 1 {
						t.Fatalf("%s architect received %d durable removal notices, want 1", waiting.issue.Key, notices)
					}
				}
			}
			producer.assertSelected(t, removeID)
		})
	}
}

func TestPlanDependencyRemovalKeepsPrivateArchitectOutOfPublicNotice(t *testing.T) {
	useQualifiedPlanWriter(t)
	for _, test := range []struct {
		name              string
		privateDependency bool
		privateWaiter     bool
	}{
		{name: "public dependency"},
		{name: "inaccessible dependency", privateDependency: true},
		{name: "inaccessible waiting issue", privateWaiter: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const architect = "session-removal-current-architect"
			const publicComment = "This edit leaves a public record."
			listener := newRoleRouteListener(t)
			broker := ciphertokentest.NewStubBroker(t)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.server.URL, relay: true, testHooks: true, admins: []string{"alice"},
				brokerTokens: stubBrokerTokens(t, broker), privacyStores: privacyTestStores(),
			})
			tour := &routeTour{handler: handler, database: database, served: served, brokerTokens: broker}
			activateQualifiedNeedFixture(t, database)
			producer := newDependencyPlanIssue(t, tour, "target", "remaining")
			waiter := newDependencyPlanIssue(t, tour, "one", "two")
			taker, team := activeTaskTeam(t, tour)
			privateProject := legionProjectOf(taker.issue.Key)
			makeDependencyNoticeProjectPrivate(t, tour, privateProject)

			ref := producer.need("target")
			waitPlan := uuid.NewString()
			wantStatus(t, "select two waits for the same original task", tour.serve(waiter.selection(t, waitPlan, 2,
				graphTask("one", ref), graphTask("two", ref))), http.StatusOK)
			setDefaultRepository(t, handler, legionProjectOf(waiter.issue.Key), "acme/source")
			setIssueStatus(t, handler, waiter.issue.Key, "backlog")
			before := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the public waiting issue’s plan task",
				waiter.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
			if before.PlanCustody == nil || !before.PlanCustody.Ready {
				t.Fatalf("missing open plan custody on the waiting issue: %+v", before.PlanCustody)
			}
			grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the public waiting issue’s plan from the private project",
				waiter.call(t, http.MethodPost, "/tasks/@plan/take", taker.daemon, outsideTaskTakeBody(taker.issue.Key,
					team, before.PlanCustody.ReadinessRevision, "acme/source", "planner")), http.StatusOK))
			if grant.Attempt == "" || grant.TeamRun != team {
				t.Fatalf("the mounted take did not grant custody to the private team: %+v", grant)
			}
			wantStatus(t, "record the taking team’s replacement architect", taker.call(t, http.MethodPut,
				"/role-holder-session-set", taker.daemon,
				map[string]any{"holders": []map[string]string{{"role": "architect", "session": architect}}}), http.StatusOK)
			role := legionRoleTokenOf(taker.issue.Key, "architect")
			listener.claim(role, architect, true)
			current := taker.worker(t, architect)
			if test.privateDependency {
				makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(producer.issue.Key))
				wantStatus(t, "the taking architect cannot read the private dependency",
					producer.call(t, http.MethodGet, "", current, nil), http.StatusNotFound)
			}
			if test.privateWaiter {
				makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(waiter.issue.Key))
				wantStatus(t, "the taking architect cannot read the now-private waiting issue",
					waiter.call(t, http.MethodGet, "", current, nil), http.StatusNotFound)
			}
			wantStatus(t, "a public reader cannot open the private team issue",
				taker.call(t, http.MethodGet, "", tourPerson("bob"), nil), http.StatusNotFound)
			path := "/api/v1/issues/" + waiter.issue.Key + "/comments"
			if !test.privateWaiter {
				wantStatus(t, "post a known public comment", dispatchRequest(t, handler, http.MethodPost, path,
					map[string]string{"body": publicComment}, "alice"), http.StatusCreated)
			}

			removeID := uuid.NewString()
			for range 2 {
				wantStatus(t, "remove the original dependency and repeat the selection", tour.serve(
					producer.selection(t, removeID, 2, graphTask("remaining"))), http.StatusOK)
			}
			waiter.assertSelected(t, waitPlan)
			var waiting int
			for _, slot := range readDependencyWorkflow(t, waiter.taskWorkflowRig).Tasks {
				if slot.ID == "one" || slot.ID == "two" {
					waiting++
					if slot.Ready || slot.Cancelled {
						t.Errorf("the original dependent no longer waits: %+v", slot)
					}
				}
			}
			if waiting != 2 {
				t.Errorf("found %d original waiting slots, want two", waiting)
			}
			if !test.privateWaiter {
				public := wantStatus(t, "read the public comments as a nonmember", dispatchRequest(t, handler,
					http.MethodGet, path, nil, "bob"), http.StatusOK)
				if !strings.Contains(public.Body.String(), publicComment) {
					t.Fatal("the public comment reader did not return the known visible comment")
				}
				activity := wantStatus(t, "read the public issue's activity as a nonmember", waiter.call(t, http.MethodGet,
					"/events", tourPerson("bob"), nil), http.StatusOK)
				for _, response := range []*httptest.ResponseRecorder{public, activity} {
					body := strings.ToLower(response.Body.String())
					if strings.Contains(body, strings.ToLower(taker.issue.Key)) || strings.Contains(body, strings.ToLower(role)) {
						t.Errorf("public waiting issue disclosed the private taking architect %s", role)
					}
				}
			}

			private := decodeBody[page[model.Comment]](t, wantStatus(t, "read the taking team's issue as its proven architect",
				taker.call(t, http.MethodGet, "/comments", current, nil), http.StatusOK))
			notices := slices.DeleteFunc(private.Items, func(comment model.Comment) bool {
				return comment.Author.ID != "task-dependencies"
			})
			if len(notices) != 1 {
				t.Fatalf("the private team has %d removal notices for the repeated dependency, want one", len(notices))
			}
			notice := notices[0]
			if strings.Contains(notice.Body, waiter.issue.Key) == test.privateWaiter {
				t.Errorf("the notice should name the waiting issue only when visible to the taking project: %s", notice.Body)
			}
			if test.privateDependency {
				if strings.Contains(notice.Body, producer.issue.Key) || strings.Contains(notice.Body, ref) {
					t.Errorf("the private team’s notice disclosed its inaccessible dependency: %s", notice.Body)
				}
			} else if !strings.Contains(notice.Body, ref) {
				t.Errorf("the private team’s notice did not identify its accessible dependency: %s", notice.Body)
			}
			if attempts := settledCommentDeliveries(t, database, notice.ID); len(attempts) != 1 ||
				attempts[0].Target != "role:"+role || attempts[0].State != "sent" ||
				attempts[0].SessionID == nil || *attempts[0].SessionID != architect {
				t.Fatalf("delivery settled as %+v, want one notice sent to %s", attempts, architect)
			}
		})
	}
}

func TestPlanDependencyRemovalUsesThePublicWaitersVisibility(t *testing.T) {
	useQualifiedPlanWriter(t)
	for _, example := range []struct {
		name           string
		makePrivate    bool
		producerStatus int
	}{
		{name: "producer becomes private", makePrivate: true, producerStatus: http.StatusNotFound},
		{name: "producer stays public", producerStatus: http.StatusOK},
	} {
		t.Run(example.name, func(t *testing.T) {
			tour := newRouteTour(t)
			activateQualifiedNeedFixture(t, tour.database)
			producer := newDependencyPlanIssue(t, tour, "target", "remaining")
			waiter := newDependencyPlanIssue(t, tour, "one", "two")
			ref := producer.need("target")
			waitPlan := uuid.NewString()
			wantStatus(t, "select two waits while the producer is public", tour.serve(waiter.selection(t, waitPlan, 2,
				graphTask("one", ref), graphTask("two", ref))), http.StatusOK)
			reader := tourPerson("bob")
			wantStatus(t, "verify the producer is initially visible to the reader",
				producer.call(t, http.MethodGet, "", reader, nil), http.StatusOK)
			if example.makePrivate {
				makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(producer.issue.Key))
			}
			wantStatus(t, "check whether the reader can still open the producer",
				producer.call(t, http.MethodGet, "", reader, nil), example.producerStatus)

			before := readDependencyWorkflow(t, waiter.taskWorkflowRig)
			if before.PlanCustody != nil && before.PlanCustody.Attempt != "" {
				t.Fatalf("the public waiter already has plan custody: %+v", before.PlanCustody)
			}
			removeID := uuid.NewString()
			for range 2 {
				wantStatus(t, "remove the dependency and replay the selection",
					tour.serve(producer.selection(t, removeID, 2, graphTask("remaining"))), http.StatusOK)
			}
			waiter.assertSelected(t, waitPlan)
			comments := decodeBody[page[model.Comment]](t, wantStatus(t, "read the waiting issue as the public reader",
				waiter.call(t, http.MethodGet, "/comments", reader, nil), http.StatusOK))
			notices := slices.DeleteFunc(comments.Items, func(comment model.Comment) bool {
				return comment.Author.ID != "task-dependencies"
			})
			if len(notices) != 1 {
				t.Fatalf("got %d removal notices for the same dependency after replay, want one", len(notices))
			}
			notice := notices[0]
			if role := "role:" + legionRoleTokenOf(waiter.issue.Key, "architect"); len(notice.Mentions) != 1 || notice.Mentions[0].Target != role {
				t.Fatalf("got mentions %+v, want the waiting issue's own architect %s", notice.Mentions, role)
			}
			if example.makePrivate {
				if strings.Contains(strings.ToLower(notice.Body), strings.ToLower(producer.issue.Key)) {
					t.Errorf("public removal notice disclosed the now-private producer %s", producer.issue.Key)
				}
			} else if !strings.Contains(notice.Body, ref) {
				t.Errorf("public removal notice omitted the still-public dependency %s: %s", ref, notice.Body)
			}
		})
	}
}

func TestPlanEventKeepsMemberOrderOfVisibleNeeds(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	visible := newDependencyPlanIssue(t, tour, "shared")
	private := newDependencyPlanIssue(t, tour, "secret")
	waiter := newDependencyPlanIssue(t, tour, "mixed", "untouched")
	plan := uuid.NewString()
	before := eventHead(t, tour.database)
	wantStatus(t, "record the plan with both dependencies public", tour.serve(waiter.selection(t, plan, 2,
		graphTask("mixed", private.need("secret"), visible.need("shared")),
		graphTask("untouched", visible.need("shared")))), http.StatusOK)
	makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(private.issue.Key))
	reader := tourPerson("bob")
	wantStatus(t, "the public reader can still read the visible dependency", visible.call(t, http.MethodGet, "", reader, nil), http.StatusOK)
	wantStatus(t, "the public reader cannot read the private dependency", private.call(t, http.MethodGet, "", reader, nil), http.StatusNotFound)

	var stored json.RawMessage
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select need from events
		cross join lateral jsonb_array_elements(payload->'tasks'->0->'qualified_needs') as needs(need)
		where type = 'plan.recorded' and payload->>'id' = $1 and need->>'issue' = $2`, plan, visible.issue.Key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	ordered, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(ordered), `{"issue":`) {
		t.Fatalf("control: the stored need must name its issue first: %s", ordered)
	}
	path := "/api/v2/events?after=" + strconv.FormatInt(before, 10)
	body := awaitHorizonRead(t, tour.database, path, func() string {
		response := dispatchRequest(t, tour.handler, http.MethodGet, path, nil, "bob")
		return wantStatus(t, path, response, http.StatusOK).Body.String()
	}, func(body string) bool { return strings.Contains(body, plan) }, func(body string) string { return body })
	if strings.Contains(body, private.issue.Key) {
		t.Fatalf("the public event disclosed its private dependency: %s", body)
	}
	if member := `"qualified_needs":[` + string(ordered) + `]`; strings.Count(body, member) != 2 {
		t.Fatalf("the mixed and untouched tasks must both retain the stored need %s: %s", member, body)
	}
}

func TestAPlanWriteTellsAWaitingIssueItsWriterCannotSee(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	for _, step := range []struct {
		name   string
		hidden bool
	}{{"waiting issue the daemon sees", false}, {"waiting issue hidden from the daemon", true}} {
		t.Run(step.name, func(t *testing.T) {
			blocker := newDependencyPlanIssue(t, tour, "first", "second")
			waiting := tour.issue(t)
			seedExec(t, tour.database, "let the issue wait",
				`insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiting.Key, blocker.issue.Key)
			sees := http.StatusOK
			if step.hidden {
				makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(waiting.Key))
				sees = http.StatusNotFound
			}
			wantStatus(t, "read the waiting issue as the writer of the plan",
				taskWorkflowRig{tour, waiting, blocker.daemon}.call(t, http.MethodGet, "", blocker.daemon, nil), sees)
			before := lastEventID(t, tour.database)
			answer := wantStatus(t, "drop a task from the plan",
				tour.serve(blocker.selection(t, uuid.NewString(), 2, graphTask("second"))), http.StatusOK)
			if told := countRows(t, tour.database, `select count(*) from events where id > $1 and issue_key = $2 and type = $3`,
				before, waiting.Key, model.IssueEligibilityChangedEventType); told != 1 {
				t.Errorf("the plan write told %s %d times, want once", waiting.Key, told)
			}
			if step.hidden && strings.Contains(answer.Body.String(), waiting.Key) {
				t.Errorf("the plan write names the hidden %s: %s", waiting.Key, answer.Body)
			}
		})
	}
}

func makeDependencyNoticeProjectPrivate(t *testing.T, tour *routeTour, project string) {
	t.Helper()
	ctx := t.Context()
	tx, err := tour.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	actor := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, tour.served.deps.Events, project, actor.ID, actor); err != nil {
		t.Fatal(err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, tour.served.deps.Events, project, model.ProjectPrivate, actor); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPlanDependencyCyclesWithParentWrites(t *testing.T) {
	useQualifiedPlanWriter(t)
	for _, planFirst := range []bool{true, false} {
		name := "parent first"
		if planFirst {
			name = "plan first"
		}
		t.Run(name, func(t *testing.T) {
			tour := newRouteTour(t)
			activateQualifiedNeedFixture(t, tour.database)
			parent := newDependencyPlanIssue(t, tour, "work")
			child := newDependencyPlanIssue(t, tour, "work")
			attach := child.requestFor(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{"parent": parent.issue.Key})
			waitID := uuid.NewString()
			wait := child.selection(t, waitID, 2, graphTask("work", "dispatch://"+parent.issue.Key))
			if planFirst {
				first, second := queueDependencyWrites(t, tour, wait, attach)
				wantStatus(t, "unrelated issue can wait for the parent", first, http.StatusOK)
				wantStatus(t, "attaching the waiting child would block verified close", second, http.StatusConflict)
				if !strings.Contains(second.Body.String(), "ISSUE_CYCLE") {
					t.Fatalf("parent write refused for the wrong reason: %s", second.Body.String())
				}
				child.assertSelected(t, waitID)
			} else {
				first, second := queueDependencyWrites(t, tour, attach, wait)
				wantStatus(t, "attach the existing child", first, http.StatusOK)
				assertPlanDependencyRefusal(t, second, "cycle")
				child.assertSelected(t, child.plan)
			}
			var actualParent *string
			if err := tour.database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`,
				child.issue.Key).Scan(&actualParent); err != nil {
				t.Fatal(err)
			}
			if planFirst && actualParent != nil || !planFirst && (actualParent == nil || *actualParent != parent.issue.Key) {
				t.Fatalf("committed parent=%v for the plan-first order %t", actualParent, planFirst)
			}
		})
	}
}

func TestPlanDependencyMergeChangesWholeIssueMilestone(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	producer := newDependencyPlanIssue(t, tour, "first", "second")
	consumer := newDependencyPlanIssue(t, tour, "work")
	producerPlan, consumerPlan := uuid.NewString(), uuid.NewString()
	first := graphTask("first")
	first["merges"] = true
	wantStatus(t, "one separately merging task", tour.serve(producer.selection(t, producerPlan, 2, first,
		graphTask("second", consumer.need("work")))), http.StatusOK)
	wantStatus(t, "independent merge releases a whole-issue wait", tour.serve(consumer.selection(t, consumerPlan, 2,
		graphTask("work", "dispatch://"+producer.issue.Key))), http.StatusOK)
	second := graphTask("second", consumer.need("work"))
	second["merges"] = true
	assertPlanDependencyRefusal(t, tour.serve(producer.selection(t, uuid.NewString(), 3, first, second)), "cycle")
	producer.assertSelected(t, producerPlan)
}

func setIssueBlockers(t *testing.T, tour *routeTour, issue string, blockers ...string) {
	t.Helper()
	wantStatus(t, "set the blockers of "+issue, dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"blocked_by": append([]string{}, blockers...)}, "alice"), http.StatusOK)
}

//nolint:paralleltest // it installs a process-wide document writer schema.
func TestAPlanCycleThroughAHiddenIssueIsRefused(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	for _, version := range []string{"v1", "v2"} {
		for _, step := range []struct {
			name string
			sees int
		}{{"the writer sees every issue", http.StatusOK}, {"an issue is hidden from the writer", http.StatusNotFound}} {
			t.Run(version+"/"+step.name, func(t *testing.T) {
				waiter := newDependencyPlanIssue(t, tour, "work")
				needed, between := tour.issue(t).Key, tour.issue(t).Key
				setIssueBlockers(t, tour, between, waiter.issue.Key)
				setIssueBlockers(t, tour, needed, between)
				if step.sees == http.StatusNotFound {
					makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(between))
				}
				wantStatus(t, "read the issue between them as the writer of the plan",
					taskWorkflowRig{tour, tourIssue{Key: between}, waiter.daemon}.call(t, http.MethodGet, "", waiter.daemon, nil), step.sees)
				candidate := uuid.NewString()
				write := func() *httptest.ResponseRecorder {
					t.Helper()
					route := apiRoute{routeRow: routeRow{Method: http.MethodPut,
						Pattern: "/api/" + version + "/issues/" + waiter.issue.Key + "/plans/" + candidate}}
					return tour.serve(tour.request(t, route, tourRequest{As: waiter.daemon, Body: map[string]any{
						"source": "owner", "artifact_id": waiter.issue.Document, "version": 1, "generation": 2,
						"tasks": []map[string]any{graphTask("work", "dispatch://"+needed)},
					}}, ""))
				}
				refused := write()
				assertPlanDependencyRefusal(t, refused, "would create a dependency cycle")
				if strings.Contains(refused.Body.String(), between) {
					t.Errorf("the refusal names %s, which the plan does not name: %s", between, refused.Body)
				}
				waiter.assertSelected(t, waiter.plan)
				setIssueBlockers(t, tour, between)
				wantStatus(t, "select the same plan after the cycle is gone", write(), http.StatusOK)
				waiter.assertSelected(t, candidate)
			})
		}
	}
}

//nolint:paralleltest // it installs a process-wide document writer schema.
func TestAPlanCycleRefusalHidesANeedItsWriterCannotSee(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	producer := newDependencyPlanIssue(t, tour, "first", "second")
	consumer := newDependencyPlanIssue(t, tour, "work")
	held := uuid.NewString()
	first, second := graphTask("first"), graphTask("second", consumer.need("work"))
	first["merges"] = true
	wantStatus(t, "select a plan that needs the consumer", tour.serve(producer.selection(t, held, 2, first, second)), http.StatusOK)
	wantStatus(t, "select a consumer of the producer's delivery", tour.serve(consumer.selection(t, uuid.NewString(), 2,
		graphTask("work", "dispatch://"+producer.issue.Key))), http.StatusOK)
	second["merges"] = true
	write := func() *httptest.ResponseRecorder {
		t.Helper()
		return tour.serve(producer.selection(t, uuid.NewString(), 3, first, second))
	}
	assertPlanDependencyRefusal(t, write(), consumer.need("work"))
	makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(consumer.issue.Key))
	wantStatus(t, "read the consumer as the writer of the plan",
		consumer.call(t, http.MethodGet, "", producer.daemon, nil), http.StatusNotFound)
	refused := write()
	assertPlanDependencyRefusal(t, refused, "would create a dependency cycle")
	if strings.Contains(refused.Body.String(), consumer.issue.Key) {
		t.Errorf("the refusal names %s, which the writer of the plan cannot see: %s", consumer.issue.Key, refused.Body)
	}
	producer.assertSelected(t, held)
}

func TestQualifiedTaskDependencyUsesOriginalAttempt(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	producer := newDependencyPlanIssue(t, tour, "work")
	consumer := newDependencyPlanIssue(t, tour, "work", "independent")
	task := graphTask("work")
	task["repository"] = "example/producer"
	wantStatus(t, "select the producer's repository", tour.serve(producer.selection(t, uuid.NewString(), 2, task)), http.StatusOK)
	wantStatus(t, "select the qualified waiter", tour.serve(consumer.selection(t, uuid.NewString(), 2,
		graphTask("work", producer.need("work")), graphTask("independent"))), http.StatusOK)
	source := selectedDependencyTaskPath(t, producer, "work")
	waiter := selectedDependencyTaskPath(t, consumer, "work")
	other := selectedDependencyTaskPath(t, consumer, "independent")
	team := uuid.NewString()
	take := func(rig dependencyPlanIssue, taskID, pathKey string) *http.Request {
		body := takeTaskBody(team, uuid.NewString(), rig.revision(t, taskID))
		for _, slot := range readDependencyWorkflow(t, rig.taskWorkflowRig).Tasks {
			if slot.ID == taskID && !slot.Cancelled && len(slot.DependencyInputs) != 0 {
				body["dependency_inputs"] = slot.DependencyInputs
			}
		}
		return rig.requestFor(t, http.MethodPost, "/tasks/"+pathKey+"/take", rig.daemon, body)
	}
	staleRevision := consumer.revision(t, "work")
	wantStatus(t, "the waiter has no current input result", tour.serve(take(consumer, "work", waiter)), http.StatusConflict)
	wantStatus(t, "independent work can take a grant", tour.serve(take(consumer, "independent", other)), http.StatusOK)
	prerequisite := decodeBody[taskTakeResult](t, wantStatus(t, "take original work", tour.serve(take(producer, "work", source)), http.StatusOK))
	worker := producer.worker(t, "session-qualified-source")
	binding := producer.confirm(t, prerequisite.Attempt, team, worker)
	wantStatus(t, "report the original result", producer.submit(t, prerequisite.Attempt, binding, worker,
		report.Facts{Summary: "Finished", Commit: taskWorkflowHead, Body: "{}"}), http.StatusOK)
	barrier, err := tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback(t.Context())
	if err := lockDeploymentIssueDependencies(t.Context(), barrier); err != nil {
		t.Fatal(err)
	}
	withoutDependencyLock := func(request *http.Request) *httptest.ResponseRecorder {
		t.Helper()
		handler, pid := oneConnectionHandler(t, tour.served.deps)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		answer, ended := storetest.WaitForQueuedBehind(t, barrier, pid, answered)
		if !ended {
			t.Fatalf("%s %s waited on the deployment's dependency lock", request.Method, request.URL)
		}
		return answer
	}
	stale := consumer.requestFor(t, http.MethodPost, "/tasks/"+waiter+"/take", consumer.daemon,
		takeTaskBody(team, uuid.NewString(), staleRevision))
	wantStatus(t, "refuse a take from before the foreign result arrived", withoutDependencyLock(stale), http.StatusConflict)
	dependent := decodeBody[taskTakeResult](t, wantStatus(t, "take the waiter using the original result",
		withoutDependencyLock(take(consumer, "work", waiter)), http.StatusOK))
	consumerWorker := consumer.worker(t, "session-qualified-consumer")
	launch := consumer.requestFor(t, http.MethodPut, "/runs/"+dependent.Attempt+"/launches/1", consumer.daemon, map[string]any{
		"team_run": team, "session": consumerWorker.Token, "binding_id": uuid.NewString(),
		"readiness_revision": consumer.launchRevision(t, dependent.Attempt),
	})
	wantStatus(t, "confirm the waiter using the same original result", withoutDependencyLock(launch), http.StatusOK)
	var original []struct {
		Issue      string `json:"issue"`
		Attempt    string `json:"attempt"`
		Repository string `json:"repository"`
		Revision   string `json:"revision"`
	}
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select task->'dependency_inputs' from workflow_task_attempts where issue_key = $1 and id = $2::uuid
	`, consumer.issue.Key, dependent.Attempt).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if len(original) != 1 || original[0].Issue != producer.issue.Key || original[0].Attempt != prerequisite.Attempt ||
		original[0].Repository != "example/producer" || original[0].Revision != taskWorkflowHead {
		t.Fatalf("saved dependency inputs = %+v, want %s/%s at example/producer %s", original, producer.issue.Key, prerequisite.Attempt, taskWorkflowHead)
	}
}

func readDependencyWorkflow(t *testing.T, rig taskWorkflowRig) issueWorkflowSnapshot {
	t.Helper()
	return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read current task dependency evidence",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
}

func TestDelegatedPlanTaskUsesExistingChild(t *testing.T) {
	tour := newRouteTour(t)
	child := newDependencyPlanIssue(t, tour, "work")
	parent := tour.issue(t)
	doc := createIssueDocument(t, tour.handler, parent.Key, "plan.md", ":::plan_task{#delegate issue=\"dispatch://"+child.issue.Key+
		"\"}\nDelegate to the existing child.\n:::\n\n:::plan_task{#work}\nIndependent work.\n:::\n\n"+
		":::plan_task{#wait}\nNeeds the child result.\n:::\n")
	rig := dependencyPlanIssue{taskWorkflowRig{tour, tourIssue{Key: parent.Key, Document: doc.ID},
		outageByItsDaemon(t, tour, legionProjectOf(parent.Key), nil).As}, uuid.NewString()}
	delegate := graphTask("delegate")
	delegate["child_issue"] = child.issue.Key
	tasks := []map[string]any{delegate, graphTask("work"), graphTask("wait", "delegate")}
	assertPlanDependencyRefusal(t, tour.serve(rig.selection(t, rig.plan, 1, tasks...)), child.issue.Key)
	wantStatus(t, "attach the existing child with its original issue key",
		child.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]string{"parent": parent.Key}), http.StatusOK)
	mismatch := graphTask("delegate")
	mismatch["child_issue"] = parent.Key
	assertPlanDependencyRefusal(t, tour.serve(rig.selection(t, rig.plan, 1, mismatch, tasks[1], tasks[2])), "child_issue")
	wantStatus(t, "select the documented child binding", tour.serve(rig.selection(t, rig.plan, 1, tasks...)), http.StatusOK)
	current := readDependencyWorkflow(t, rig.taskWorkflowRig)
	if len(current.Plan.Tasks) != 3 || current.Plan.Tasks[0].ID != "delegate" || current.Plan.Tasks[0].ChildIssue != child.issue.Key {
		t.Fatalf("selected plan does not show the original child: %+v", current.Plan)
	}
	ready := make(map[string]bool)
	for _, slot := range current.Tasks {
		ready[slot.ID] = slot.Ready
	}
	if len(ready) != 3 || ready["delegate"] || ready["wait"] || !ready["work"] {
		t.Fatalf("readiness with the original child open = %v; want only independent work ready", ready)
	}
}

func TestPlanDependencyRequiresCurrentVerifiedClose(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	child := newDependencyPlanIssue(t, tour, "work")
	blocked := newDependencyPlanIssue(t, tour, "work")
	parentIssue := tour.issue(t)
	parent := taskWorkflowRig{tour, parentIssue, outageByItsDaemon(t, tour, legionProjectOf(parentIssue.Key), nil).As}
	wantStatus(t, "attach the existing child", child.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	wantStatus(t, "save an actual issue-level blocker", blocked.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]any{"blocked_by": []string{child.issue.Key}}), http.StatusOK)
	delegate := graphTask("delegate")
	delegate["child_issue"] = child.issue.Key
	parent.setPlan(t, delegate, graphTask("wait", "delegate"), graphTask("independent"))
	check := func(ready bool) string {
		t.Helper()
		var evidence string
		for _, test := range []struct {
			rig  taskWorkflowRig
			task string
		}{{parent, "wait"}, {blocked.taskWorkflowRig, "work"}} {
			current := readDependencyWorkflow(t, test.rig)
			var found bool
			for _, slot := range current.Tasks {
				if slot.ID != test.task {
					continue
				}
				found = true
				if !ready {
					if slot.Ready || len(slot.DependencyInputs) != 0 {
						t.Fatalf("%s/%s started to rely on an unverified close: %+v", test.rig.issue.Key, test.task, slot)
					}
				} else if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != child.issue.Key ||
					slot.DependencyInputs[0].Evidence == "" {
					t.Fatalf("%s/%s = %+v, want evidence of its original verified close on %s", test.rig.issue.Key, test.task, slot, child.issue.Key)
				} else if evidence != "" && evidence != slot.DependencyInputs[0].Evidence {
					t.Fatalf("the two waiters read different close evidence: %s and %s", evidence, slot.DependencyInputs[0].Evidence)
				} else {
					evidence = slot.DependencyInputs[0].Evidence
				}
			}
			if !found {
				t.Fatalf("task %s absent from %s", test.task, test.rig.issue.Key)
			}
		}
		return evidence
	}
	check(false)
	wantStatus(t, "close administratively", child.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"status": "done"}), http.StatusOK)
	check(false)
	t.Log("The reader control supplies close dispositions on Dispatch's recorded close event.")
	mark := func(disposition string, requestID *string) {
		t.Helper()
		_, err := tour.database.Pool.Exec(t.Context(), `
			update events set payload = payload || jsonb_build_object(
				'close', jsonb_build_object('disposition', $2::text, 'request_id', $3::text, 'actor', actor))
			where id = (
				select id from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1
			)`, child.issue.Key, disposition, requestID)
		if err != nil {
			t.Fatal(err)
		}
	}
	mark("ordinary", nil)
	check(false)
	mark("verified", nil)
	check(false)
	mark("verified", new(uuid.NewString()))
	old := check(true)
	replay := func(evidence string) {
		t.Helper()
		ctx := t.Context()
		var payload json.RawMessage
		if err := tour.database.Pool.QueryRow(ctx, `select payload from events where id = $1::text::bigint`,
			evidence).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		tx, err := tour.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tour.served.deps.Events.Append(ctx, tx, issueOwner(child.issue.Key).event(
			"issue.closed", model.Actor{Kind: "system", ID: "verified-close"}, payload)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	replay(old)
	if got := check(true); got != old {
		t.Fatalf("a matching replay changed the close evidence from %s to %s", old, got)
	}
	wantStatus(t, "reopen the original child", child.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"status": "todo"}), http.StatusOK)
	check(false)
	wantStatus(t, "close the original child again", child.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"status": "done"}), http.StatusOK)
	replay(old)
	check(false)
	wantStatus(t, "reopen after the ordinary close", child.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"status": "todo"}), http.StatusOK)
	wantStatus(t, "close the original child a third time", child.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"status": "done"}), http.StatusOK)
	mark("verified", new(uuid.NewString()))
	current := check(true)
	replay(old)
	if got := check(true); got != current || got == old {
		t.Fatalf("an old replay changed the current close evidence %s to %s", current, got)
	}
}

// protectedMergeWaiters is a producer issue whose selected plan has two tasks, first and second,
// that each merge separately into protectedDeliveryRepo, whose default branch the merge window
// read as main, and two waiters on the producer's whole delivery: whole holds the producer in
// blocked_by and is queued for Legion admission, and the one task of qualified needs
// dispatch://<producer>. The cutover from the done-only blocker rule is on from the start, so
// whole's admission is judged by the planned-merge rule (store.IssueBlockerDeliveryJoin) at every
// read, and each hold can fail for the evidence it names. newMergeWaiters with no branch builds the
// same issues before any read has recorded the default branch of protectedDeliveryRepo.
type protectedMergeWaiters struct {
	tour      *routeTour
	producer  dependencyPlanIssue
	whole     dependencyPlanIssue
	qualified dependencyPlanIssue
	team      string
	worker    tourCaller
}

func newProtectedMergeWaiters(t *testing.T, tour *routeTour) protectedMergeWaiters {
	t.Helper()
	return newMergeWaiters(t, tour, "main")
}

// newMergeWaiters builds protectedMergeWaiters whose merge window read windowBranch as the
// default branch of protectedDeliveryRepo. With windowBranch empty, neither the merge window nor a
// default-branch read holds a row for the repository.
func newMergeWaiters(t *testing.T, tour *routeTour, windowBranch string) protectedMergeWaiters {
	t.Helper()
	useQualifiedPlanWriter(t)
	activateQualifiedNeedFixture(t, tour.database)
	enablePlannedBlockerDelivery(t, tour.database)
	w := protectedMergeWaiters{tour: tour, team: uuid.NewString()}
	w.producer = newDependencyPlanIssue(t, tour, "first", "second")
	w.whole = newDependencyPlanIssue(t, tour, "work")
	w.qualified = newDependencyPlanIssue(t, tour, "work")
	w.producer.serveTaskPullIdentity(protectedDeliveryRepo, 70)
	w.producer.serveTaskPullIdentity(protectedDeliveryRepo, 71)
	setDefaultRepository(t, tour.handler, legionProjectOf(w.producer.issue.Key), protectedDeliveryRepo)
	if windowBranch != "" {
		if _, err := tour.database.Pool.Exec(t.Context(), `
			insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, $2, $3, '{}', now())`, protectedDeliveryRepo, windowBranch, strings.Repeat("b", 40)); err != nil {
			t.Fatal(err)
		}
	}
	first, second := graphTask("first"), graphTask("second")
	first["merges"], second["merges"] = true, true
	wantStatus(t, "select two separately merging tasks", tour.serve(w.producer.selection(t, uuid.NewString(), 2, first, second)), http.StatusOK)
	wantStatus(t, "hold the other issue on whole delivery", w.whole.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string][]string{"blocked_by": {w.producer.issue.Key}}), http.StatusOK)
	wantStatus(t, "queue the whole-issue waiter for Legion admission", w.whole.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]any{"status": "todo", "labels": []string{"legion"}}), http.StatusOK)
	wantStatus(t, "hold a task on the original issue's whole delivery", tour.serve(w.qualified.selection(t, uuid.NewString(), 2,
		graphTask("work", "dispatch://"+w.producer.issue.Key))), http.StatusOK)
	w.worker = w.producer.worker(t, "session-qualified-merges")
	return w
}

// report opens the producer's pull request number at head against main, and task reports it as
// its result, which binds the pull request to the task's slot.
func (w protectedMergeWaiters) report(t *testing.T, task string, number int, head string) {
	t.Helper()
	w.record(t, number, head, "main", "")
	key := selectedDependencyTaskPath(t, w.producer, task)
	attempt := decodeBody[taskTakeResult](t, wantStatus(t, "take "+task, w.producer.call(t, http.MethodPost,
		"/tasks/"+key+"/take", w.producer.daemon, takeTaskBody(w.team, uuid.NewString(), w.producer.revision(t, task))), http.StatusOK))
	binding := w.producer.confirm(t, attempt.Attempt, w.team, w.worker)
	wantStatus(t, "report exact pull request for "+task, w.producer.submit(t, attempt.Attempt, binding, w.worker,
		report.Facts{Summary: "Finished the source task", Commit: head, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: protectedDeliveryRepo, Number: number}}), http.StatusOK)
}

// record stores the producer's attributed pull request number at head, merged into base at merge
// unless merge is empty, and appends no event: a merge it stores has no Dispatch outcome until
// finalize records one.
func (w protectedMergeWaiters) record(t *testing.T, number int, head, base, merge string) {
	t.Helper()
	w.writeHead(t, false, true, number, head, base, merge)
}

// land stores the producer's pull request number at head, merged into base at merge, through the
// head write delivery runs with Dispatch's events broker. That write appends the
// pull_request.finalized outcome Dispatch owes the merge, protected exactly when base is the
// default branch, and withholds it while attributed is false.
func (w protectedMergeWaiters) land(t *testing.T, number int, head, base, merge string, attributed bool) {
	t.Helper()
	w.writeHead(t, true, attributed, number, head, base, merge)
}

func (w protectedMergeWaiters) writeHead(t *testing.T, judged, attributed bool, number int, head, base, merge string) {
	t.Helper()
	now := time.Now().UTC()
	issue := w.producer.issue.Key
	pull := delivery.PullRequestHead{
		Repo: protectedDeliveryRepo, Number: number, HeadSHA: head, HeadRef: "legion/work", BaseRef: base,
		State: "open", IssueKey: &issue, AttributionComplete: attributed, AttributionSource: "title",
		VerifiedHeadRepository: protectedDeliveryRepo,
		EventAt:                &now, CheckedAt: &now,
	}
	if merge != "" {
		pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &now
	}
	broker := w.tour.served.deps.Events
	if !judged {
		broker = nil
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), w.tour.database.Pool, broker, withTestPullIDs(pull)); err != nil {
		t.Fatal(err)
	}
}

// finalize appends, on issue, the pull_request.finalized outcome Dispatch records for a merged
// head, and answers the event's id.
func (w protectedMergeWaiters) finalize(t *testing.T, issue string, number int, head, base, merge string, protected bool) string {
	t.Helper()
	tx, err := w.tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := w.tour.served.deps.Events.Append(t.Context(), tx, issueOwner(issue).event(
		"pull_request.finalized", model.Actor{Kind: "system", ID: "fixture-delivery"}, map[string]any{
			"repository": protectedDeliveryRepo, "number": number, "head": head, "base": base,
			"merge": merge, "state": "merged", "protected": protected,
		}))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(event.ID, 10)
}

// outcome answers the newest pull_request.finalized outcome Dispatch recorded on the producer for
// its pull request number: the event's id, empty when there is none, and whether it judged the
// merge protected.
func (w protectedMergeWaiters) outcome(t *testing.T, number int) (id string, protected bool) {
	t.Helper()
	if err := w.tour.database.Pool.QueryRow(t.Context(), `
		select coalesce((array_agg(id::text order by seq desc))[1], ''),
		       coalesce((array_agg((payload->>'protected')::boolean order by seq desc))[1], false)
		from events
		where issue_key = $1 and type = 'pull_request.finalized'
		  and payload @> jsonb_build_object('number', $2::int)`, w.producer.issue.Key, number).Scan(&id, &protected); err != nil {
		t.Fatal(err)
	}
	return id, protected
}

func (w protectedMergeWaiters) requireOutcome(t *testing.T, number int, protected bool) string {
	t.Helper()
	id, judged := w.outcome(t, number)
	if id == "" || judged != protected {
		t.Fatalf("the outcome of %s#%d is event %q protected=%t, want an event protected=%t",
			protectedDeliveryRepo, number, id, judged, protected)
	}
	return id
}

// rankRevision reads the delivery-rank revision of whole's project. A wake of the rank's inputs
// (delivery_rank_queue_inputs, migration 20261227025657) on the producer advances it at commit.
func (w protectedMergeWaiters) rankRevision(t *testing.T) int64 {
	t.Helper()
	var revision int64
	if err := w.tour.database.Pool.QueryRow(t.Context(), `select `+
		store.ProjectRankRevisionOf("(select project_key from issues where key = $1)"), w.whole.issue.Key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

// eligibilityNotices counts the eligibility notices Dispatch recorded for whole after event id
// after.
func (w protectedMergeWaiters) eligibilityNotices(t *testing.T, after int64) int {
	t.Helper()
	var count int
	if err := w.tour.database.Pool.QueryRow(t.Context(), `
		select count(*) from events where issue_key = $1 and type = $2 and id > $3`,
		w.whole.issue.Key, model.IssueEligibilityChangedEventType, after).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// check reads the one waiting task of rig, work. It is ready exactly when revisions are given,
// and its dependency evidence is then the producer's protected merges at those revisions, in plan
// order. For whole, Legion admission agrees: eligible with no blocker, or ineligible with the
// producer among its blockers.
func (w protectedMergeWaiters) check(t *testing.T, rig dependencyPlanIssue, revisions ...string) {
	t.Helper()
	current := readDependencyWorkflow(t, rig.taskWorkflowRig)
	if len(current.Tasks) != 1 || current.Tasks[0].ID != "work" {
		t.Fatalf("the intended waiting slot was absent from %s: %+v", rig.issue.Key, current.Tasks)
	}
	if rig.issue.Key == w.whole.issue.Key {
		ready := len(revisions) != 0
		if current.Admission.Eligible != ready {
			t.Fatalf("%s admission = %+v after source revisions %v, want eligible=%t", rig.issue.Key, current.Admission, revisions, ready)
		}
		if !ready && !slices.Contains(current.Admission.BlockedBy, w.producer.issue.Key) || ready && len(current.Admission.BlockedBy) != 0 {
			t.Fatalf("%s admission blockers = %v after source revisions %v", rig.issue.Key, current.Admission.BlockedBy, revisions)
		}
	}
	slot := current.Tasks[0]
	if slot.Ready != (len(revisions) != 0) || len(slot.DependencyInputs) != len(revisions) {
		t.Fatalf("%s readiness/evidence = %+v, want revisions %v", rig.issue.Key, slot, revisions)
	}
	for i, revision := range revisions {
		proof := slot.DependencyInputs[i]
		if proof.Issue != w.producer.issue.Key || proof.Repository != protectedDeliveryRepo || proof.Revision != revision {
			t.Fatalf("%s protected evidence %d = %+v, want %s %s %s", rig.issue.Key, i, proof, w.producer.issue.Key, protectedDeliveryRepo, revision)
		}
	}
}

// requireWaiting checks that neither waiter can start.
func (w protectedMergeWaiters) requireWaiting(t *testing.T) {
	t.Helper()
	w.check(t, w.whole)
	w.check(t, w.qualified)
}

// requireReleased checks that both waiters can start on the producer's protected merges at
// revisions, the merge at each place proved by the outcome event at the same place of outcomes,
// while the producer is still open.
func (w protectedMergeWaiters) requireReleased(t *testing.T, revisions, outcomes []string) {
	t.Helper()
	if len(outcomes) != len(revisions) {
		t.Fatalf("%d outcomes for %d revisions", len(outcomes), len(revisions))
	}
	for _, waiter := range []dependencyPlanIssue{w.whole, w.qualified} {
		w.check(t, waiter, revisions...)
		inputs := readDependencyWorkflow(t, waiter.taskWorkflowRig).Tasks[0].DependencyInputs
		for i, outcome := range outcomes {
			if inputs[i].Evidence != outcome {
				t.Fatalf("%s used evidence %+v, want the finalization events %v", waiter.issue.Key, inputs, outcomes)
			}
		}
	}
	if current := readDependencyWorkflow(t, w.producer.taskWorkflowRig); !current.Open {
		t.Fatal("the producer was closed before the whole-issue blocker released")
	}
}

// R40: the whole-issue waiters start only once Dispatch has recorded a protected outcome for both
// planned merges, and then at once, with the producer open. The first task merges before the
// second opens its pull request, so a rule that ends the wait at the first merge while no other
// pull request is open (the blocker rule of INFRA-6366) starts them early and fails here. Between
// the two outcomes, each of these holds both waiters: a merge that has no outcome yet, an
// unprotected merge into an intermediate base by a pull request bound to no task, and a protected
// outcome recorded on another issue. The sibling needs only the first task, so the first merge
// starts it.
func TestPlanDependencyWaitsForEachProtectedMerge(t *testing.T) {
	tour := newRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	producer, whole := w.producer, w.whole
	sibling := newDependencyPlanIssue(t, tour, "work")
	wantStatus(t, "select the sibling's named prerequisite", tour.serve(sibling.selection(t, uuid.NewString(), 2,
		graphTask("work", producer.need("first")))), http.StatusOK)
	secondHead := strings.Repeat("d", 40)
	firstMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("e", 40)
	w.report(t, "first", 70, taskWorkflowHead)
	w.check(t, sibling)
	w.requireWaiting(t)
	w.record(t, 70, taskWorkflowHead, "main", firstMerge)
	w.check(t, sibling, firstMerge)
	w.requireWaiting(t)
	firstEvidence := w.finalize(t, producer.issue.Key, 70, taskWorkflowHead, "main", firstMerge, true)
	w.requireWaiting(t)
	w.report(t, "second", 71, secondHead)
	w.check(t, sibling, firstMerge)
	w.requireWaiting(t)
	intermediate := strings.Repeat("f", 40)
	w.record(t, 72, secondHead, "intermediate", intermediate)
	w.finalize(t, producer.issue.Key, 72, secondHead, "intermediate", intermediate, false)
	w.requireWaiting(t)
	w.record(t, 71, secondHead, "main", secondMerge)
	w.check(t, sibling, firstMerge)
	w.requireWaiting(t)
	w.finalize(t, sibling.issue.Key, 71, secondHead, "main", secondMerge, true)
	w.requireWaiting(t)
	secondEvidence := w.finalize(t, producer.issue.Key, 71, secondHead, "main", secondMerge, true)
	w.requireReleased(t, []string{firstMerge, secondMerge}, []string{firstEvidence, secondEvidence})
	seedExec(t, tour.database, "restore the done-only blocker rule of before the cutover", `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select false $$`)
	requireListedEligibility(t, tour.handler, "before cutover, delivery without done holds admission", whole.issue.Key, false, []string{producer.issue.Key})
	enablePlannedBlockerDelivery(t, tour.database)
	w.requireReleased(t, []string{firstMerge, secondMerge}, []string{firstEvidence, secondEvidence})
}

func TestPlanDependencyUsesTheContainingIssuesProtectedFinalization(t *testing.T) {
	tour := newRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	named := newDependencyPlanIssue(t, tour, "work")
	wantStatus(t, "select the named prerequisite", tour.serve(named.selection(t, uuid.NewString(), 2,
		graphTask("work", w.producer.need("first")))), http.StatusOK)
	containing := tour.issue(t).Key
	firstHead, secondHead := deliveryHeadSHA(70), deliveryHeadSHA(71)
	joinedHead, joinedMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 40)
	writeContaining := func(merge string, recordEvent bool) {
		t.Helper()
		at := time.Now().UTC()
		pull := delivery.PullRequestHead{
			Repo: protectedDeliveryRepo, Number: 72, HeadSHA: joinedHead, HeadRef: "legion/containing",
			BaseRef: "main", State: "open", IssueKey: &containing, AttributionComplete: true, AttributionSource: "title",
			VerifiedHeadRepository: protectedDeliveryRepo, EventAt: &at, CheckedAt: &at,
		}
		if merge != "" {
			pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
		}
		broker := tour.served.deps.Events
		if !recordEvent {
			broker = nil
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), tour.database.Pool, broker, withTestPullIDs(pull)); err != nil {
			t.Fatal(err)
		}
	}
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	secondEvidence := w.requireOutcome(t, 71, true)
	writeContaining("", false)
	w.land(t, 70, firstHead, "main", joinedHead, true)
	w.requireOutcome(t, 70, false)
	w.requireWaiting(t)

	writeContaining(joinedMerge, false)
	w.finalize(t, w.producer.issue.Key, 72, joinedHead, "main", joinedMerge, true)
	w.requireWaiting(t)
	w.check(t, named)

	beforeFinalization, rank := lastEventID(t, tour.database), w.rankRevision(t)
	writeContaining(joinedMerge, true)
	w.check(t, w.qualified, joinedMerge, secondMerge)
	var containingEvidence string
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select id::text from events where issue_key = $1 and type = 'pull_request.finalized'
		  and payload @> jsonb_build_object('number', 72, 'merge', $2::text, 'protected', true)`,
		containing, joinedMerge).Scan(&containingEvidence); err != nil {
		t.Fatal(err)
	}
	w.check(t, named, joinedMerge)
	if input := readDependencyWorkflow(t, named.taskWorkflowRig).Tasks[0].DependencyInputs[0]; input.Evidence != containingEvidence {
		t.Fatalf("the named task used finalization %s, want the containing event %s", input.Evidence, containingEvidence)
	}
	inputs := readDependencyWorkflow(t, w.qualified.taskWorkflowRig).Tasks[0].DependencyInputs
	if inputs[0].Evidence != containingEvidence || inputs[1].Evidence != secondEvidence {
		t.Fatalf("release inputs = %+v, want containing outcome %s and exact second outcome %s", inputs, containingEvidence, secondEvidence)
	}
	t.Run("whole issue admission", func(t *testing.T) {
		w.requireReleased(t, []string{joinedMerge, secondMerge}, []string{containingEvidence, secondEvidence})
		if got := w.rankRevision(t); got <= rank {
			t.Errorf("the terminal finalization left %s's rank revision at %d, want above %d", w.whole.issue.Key, got, rank)
		}
		if got := w.eligibilityNotices(t, beforeFinalization); got != 1 {
			t.Errorf("the terminal finalization posted %d eligibility notices on %s, want one", got, w.whole.issue.Key)
		}
	})
	t.Run("containing issue visibility", func(t *testing.T) {
		reader := tourPerson("bob")
		readContaining := func(want int) {
			t.Helper()
			wantStatus(t, "read the containing issue", dispatchRequest(t, tour.handler, http.MethodGet,
				"/api/v2/issues/"+containing, nil, "bob"), want)
		}
		readWorkflow := func(caller tourCaller) issueWorkflowSnapshot {
			t.Helper()
			snapshot := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the public waiter as a limited reader",
				w.qualified.call(t, http.MethodGet, "/workflow", caller, nil), http.StatusOK))
			if len(snapshot.Tasks) != 1 || snapshot.Tasks[0].ID != "work" {
				t.Fatalf("the public workflow omitted its waiting task: %+v", snapshot.Tasks)
			}
			return snapshot
		}
		hasEvidence := func(inputs []workflowstore.TaskDependencyResult) bool {
			return slices.ContainsFunc(inputs, func(input workflowstore.TaskDependencyResult) bool {
				return input.Evidence == containingEvidence
			})
		}
		readContaining(http.StatusOK)
		if !hasEvidence(readWorkflow(reader).Tasks[0].DependencyInputs) {
			t.Fatal("the public containing event was absent before the privacy change")
		}
		task := selectedDependencyTaskPath(t, w.qualified, "work")
		slot := readWorkflow(w.qualified.daemon).Tasks[0]
		missingInputs := takeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
		wantStatus(t, "the ready task still binds both finalization results", w.qualified.call(t, http.MethodPost,
			"/tasks/"+task+"/take", w.qualified.daemon, missingInputs), http.StatusConflict)
		take := takeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
		take["dependency_inputs"] = slot.DependencyInputs
		grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the waiting task while the containing issue is public",
			w.qualified.call(t, http.MethodPost, "/tasks/"+task+"/take", w.qualified.daemon, take), http.StatusOK))
		storedInputs := func(snapshot issueWorkflowSnapshot) []workflowstore.TaskDependencyResult {
			t.Helper()
			attempt := taskAttemptIn(t, *snapshot.TaskWorkflow, grant.Attempt)
			return attempt.Definition.DependencyInputs
		}
		if !hasEvidence(storedInputs(readWorkflow(reader))) {
			t.Fatal("the stored attempt did not identify the containing event before the privacy change")
		}
		makeDependencyNoticeProjectPrivate(t, tour, legionProjectOf(containing))
		readContaining(http.StatusNotFound)
		wantStatus(t, "the producer remains readable", w.producer.call(t, http.MethodGet, "", reader, nil), http.StatusOK)
		limited := readWorkflow(reader)
		if hasEvidence(limited.Tasks[0].DependencyInputs) {
			t.Errorf("the public slot disclosed protected finalization event %s on an unreadable issue", containingEvidence)
		}
		if hasEvidence(storedInputs(limited)) {
			t.Errorf("the public attempt disclosed protected finalization event %s on an unreadable issue", containingEvidence)
		}
		if !hasEvidence(storedInputs(readWorkflow(tourPerson("alice")))) {
			t.Fatal("the containing project's owner lost the retained delivery evidence")
		}
	})
}

// R40 and R51: a merge whose attribution is pending is no delivery. The second planned merge lands
// on main while its attribution is pending, so Dispatch records no outcome for it and both waiters
// hold. The head write that completes the attribution records the protected outcome, and both
// waiters can start at once, with the producer open.
func TestPlanDependencyPendingAttributionHoldsTheWholeWait(t *testing.T) {
	w := newProtectedMergeWaiters(t, newRouteTour(t))
	firstHead, secondHead := deliveryHeadSHA(70), deliveryHeadSHA(71)
	firstMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("e", 40)
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	w.land(t, 70, firstHead, "main", firstMerge, true)
	first := w.requireOutcome(t, 70, true)
	w.requireWaiting(t)
	w.land(t, 71, secondHead, "main", secondMerge, false)
	if id, _ := w.outcome(t, 71); id != "" {
		t.Fatalf("event %s is an outcome of %s#71 while its attribution is pending", id, protectedDeliveryRepo)
	}
	w.requireWaiting(t)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	second := w.requireOutcome(t, 71, true)
	w.requireReleased(t, []string{firstMerge, secondMerge}, []string{first, second})
}

// R40 and R51: an intermediate merge is no delivery. The second task's own pull request, bound to
// its slot by its report, is retargeted to an intermediate branch and merges there. Dispatch
// records that merge unprotected, and both waiters hold beside the first task's protected merge.
func TestPlanDependencyIntermediateOnlyMergeHoldsTheWholeWait(t *testing.T) {
	w := newProtectedMergeWaiters(t, newRouteTour(t))
	firstHead, secondHead := deliveryHeadSHA(70), deliveryHeadSHA(71)
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	w.land(t, 70, firstHead, "main", strings.Repeat("c", 40), true)
	w.requireOutcome(t, 70, true)
	w.land(t, 71, secondHead, "intermediate", strings.Repeat("e", 40), true)
	w.requireOutcome(t, 71, false)
	w.requireWaiting(t)
}

// R40: the order the planned merges land in does not matter. The second one lands first and both
// waiters hold. The first one then starts them, and their evidence still follows the plan's order,
// each merge proved by its own outcome.
func TestPlanDependencyReleasesWhenTheMergesLandInTheOtherOrder(t *testing.T) {
	w := newProtectedMergeWaiters(t, newRouteTour(t))
	firstHead, secondHead := deliveryHeadSHA(70), deliveryHeadSHA(71)
	firstMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("e", 40)
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	second := w.requireOutcome(t, 71, true)
	w.requireWaiting(t)
	w.land(t, 70, firstHead, "main", firstMerge, true)
	first := w.requireOutcome(t, 70, true)
	w.requireReleased(t, []string{firstMerge, secondMerge}, []string{first, second})
}

// R40: the newest outcome Dispatch recorded for a merge decides it. Both planned merges land on main
// through the head write, each protected outcome sends whole an eligibility notice, and both
// waiters start. A newer outcome then judges the second merge unprotected at the same head: both
// waiters hold again, though the older protected outcome stands, and the delivery rank of whole's
// project is woken. A still newer protected outcome starts them, and it is the evidence of that
// merge, also after a replay of the same outcome. The scheduler change records at most one outcome
// per merge, so this test appends the newer outcomes as the event rows the correction writer of
// #13831 appends (delivery's finalizedCorrections); the combined proof drives that writer
// (TestPlanDependencyADefaultBranchCorrectionTakesTheDeliveryBack).
func TestPlanDependencyANewerUnprotectedOutcomeTakesTheDeliveryBack(t *testing.T) {
	tour := newRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	firstHead, secondHead := deliveryHeadSHA(70), deliveryHeadSHA(71)
	firstMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("e", 40)
	revisions := []string{firstMerge, secondMerge}
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	before := eventHead(t, tour.database)
	w.land(t, 70, firstHead, "main", firstMerge, true)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	if got := w.eligibilityNotices(t, before); got != 2 {
		t.Fatalf("%s has %d eligibility notices after two protected outcomes, want 2", w.whole.issue.Key, got)
	}
	first, second := w.requireOutcome(t, 70, true), w.requireOutcome(t, 71, true)
	w.requireReleased(t, revisions, []string{first, second})
	rank := w.rankRevision(t)
	w.finalize(t, w.producer.issue.Key, 71, secondHead, "main", secondMerge, false)
	if got := w.rankRevision(t); got <= rank {
		t.Fatalf("the delivery rank revision of %s's project is %d after the unprotected outcome, want above %d",
			w.whole.issue.Key, got, rank)
	}
	w.requireOutcome(t, 71, false)
	w.requireWaiting(t)
	restored := w.finalize(t, w.producer.issue.Key, 71, secondHead, "main", secondMerge, true)
	w.requireReleased(t, revisions, []string{first, restored})
	w.finalize(t, w.producer.issue.Key, 71, secondHead, "main", secondMerge, true)
	w.requireReleased(t, revisions, []string{first, restored})
}

// R40: a merge into a base Dispatch cannot judge is no delivery. No read has recorded the default
// branch of protectedDeliveryRepo, so the head write judges both planned merges on main
// unprotected, sends whole no eligibility notice for them, and both waiters hold. The combined
// proof then reads the default branch and starts them
// (TestPlanDependencyStartsWhenTheDefaultBranchIsFirstRead).
func TestPlanDependencyHoldsWhileTheDefaultBranchIsUnknown(t *testing.T) {
	tour := newRouteTour(t)
	w := newMergeWaiters(t, tour, "")
	firstHead, secondHead := deliveryHeadSHA(70), deliveryHeadSHA(71)
	w.report(t, "first", 70, firstHead)
	w.report(t, "second", 71, secondHead)
	seedExec(t, tour.database, "remove the default branch learned during project setup", `
		delete from repository_default_branches where repo = $1`, protectedDeliveryRepo)
	before := eventHead(t, tour.database)
	w.land(t, 70, firstHead, "main", strings.Repeat("c", 40), true)
	w.land(t, 71, secondHead, "main", strings.Repeat("e", 40), true)
	w.requireOutcome(t, 70, false)
	w.requireOutcome(t, 71, false)
	if got := w.eligibilityNotices(t, before); got != 0 {
		t.Fatalf("%s has %d eligibility notices after two first unprotected outcomes, want none", w.whole.issue.Key, got)
	}
	w.requireWaiting(t)
}

// R40: a planned merge whose task passes with no commit and names no pull request merges nothing.
// Task readiness takes that pass as the task's delivery (workflowstore's issueDelivery), so
// qualified's task can start on the other planned merge alone. Whole-issue admission keeps the
// planned merge owed (store.IssueBlockerDeliveryJoin) until the producer's verified close, so
// whole stays held with the producer among its blockers. The first task is a writer that merges:
// a task that produces work must report a commit. A writer has no handoff phase
// (report.HandoffPhase), so its report carries no handoff body.
func TestPlanDependencyAMergingPassWithNoCommitReleasesReadinessAndHoldsAdmission(t *testing.T) {
	tour := newRouteTour(t)
	w := newProtectedMergeWaiters(t, tour)
	writer, second := graphTask("first"), graphTask("second")
	writer["role"], writer["merges"], second["merges"] = "writer", true, true
	wantStatus(t, "select a merging writer before the second merge", tour.serve(w.producer.selection(t, uuid.NewString(), 3, writer, second)),
		http.StatusOK)
	key := selectedDependencyTaskPath(t, w.producer, "first")
	attempt := decodeBody[taskTakeResult](t, wantStatus(t, "take the writer", w.producer.call(t, http.MethodPost,
		"/tasks/"+key+"/take", w.producer.daemon, takeTaskBody(w.team, uuid.NewString(), w.producer.revision(t, "first"))), http.StatusOK))
	binding := w.producer.confirm(t, attempt.Attempt, w.team, w.worker)
	wantStatus(t, "report the writer's pass with no commit", w.producer.submit(t, attempt.Attempt, binding, w.worker,
		report.Facts{Summary: "Wrote the notes"}), http.StatusOK)
	secondHead, secondMerge := deliveryHeadSHA(71), strings.Repeat("e", 40)
	w.report(t, "second", 71, secondHead)
	w.land(t, 71, secondHead, "main", secondMerge, true)
	evidence := w.requireOutcome(t, 71, true)
	w.check(t, w.qualified, secondMerge)
	if inputs := readDependencyWorkflow(t, w.qualified.taskWorkflowRig).Tasks[0].DependencyInputs; inputs[0].Evidence != evidence {
		t.Fatalf("%s used evidence %+v, want the finalization event %s", w.qualified.issue.Key, inputs, evidence)
	}
	held := readDependencyWorkflow(t, w.whole.taskWorkflowRig).Admission
	if held.Eligible || !slices.Contains(held.BlockedBy, w.producer.issue.Key) {
		t.Fatalf("%s admission = %+v with the writer's planned merge merging nothing, want held by %s",
			w.whole.issue.Key, held, w.producer.issue.Key)
	}
}

func TestDependentTaskPlansFollowSelectionAndDelegation(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	source := newDependencyPlanIssue(t, tour, "work")
	kept := newDependencyPlanIssue(t, tour, "wait")
	old := newDependencyPlanIssue(t, tour, "wait")
	for _, rig := range []dependencyPlanIssue{kept, old} {
		wantStatus(t, "register the qualified prerequisite", tour.serve(rig.selection(t, uuid.NewString(), 2,
			graphTask("wait", source.need("work")))), http.StatusOK)
	}
	wantStatus(t, "select a plan without the earlier prerequisite", tour.serve(old.selection(t, uuid.NewString(), 3,
		graphTask("wait"))), http.StatusOK)
	parentIssue := tour.issue(t)
	parent := taskWorkflowRig{tour, parentIssue, outageByItsDaemon(t, tour, legionProjectOf(parentIssue.Key), nil).As}
	wantStatus(t, "attach the existing child", source.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	delegate := graphTask("delegate")
	delegate["child_issue"] = source.issue.Key
	parent.setPlan(t, delegate)
	plans, err := workflowstore.DependentTaskPlans(t.Context(), tour.database.Pool, source.issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	issues := make(map[string]bool)
	for _, plan := range plans {
		issues[plan.Issue] = true
	}
	if len(plans) != 2 || !issues[kept.issue.Key] || !issues[parentIssue.Key] {
		t.Fatalf("dependent selected plans of %s = %v, want %s and %s, without retired %s",
			source.issue.Key, issues, kept.issue.Key, parentIssue.Key, old.issue.Key)
	}
}

func TestPlanDependencyRefusesMergeThatItsAttesterWaitsOn(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	producer := newDependencyPlanIssue(t, tour, "work", "check")
	consumer := newDependencyPlanIssue(t, tour, "work")
	work := graphTask("work")
	work["merges"] = true
	check := map[string]any{"id": "check", "role": "reviewer", "attests": []string{"work"}}
	prior := uuid.NewString()
	wantStatus(t, "select a separately merging task and its attester", tour.serve(producer.selection(t, prior, 2,
		work, check)), http.StatusOK)
	wantStatus(t, "select a consumer of that task's delivery", tour.serve(consumer.selection(t, uuid.NewString(), 2,
		graphTask("work", producer.need("work")))), http.StatusOK)
	check["needs"] = []string{consumer.need("work")}
	assertPlanDependencyRefusal(t, tour.serve(producer.selection(t, uuid.NewString(), 3, work, check)), "cycle")
	producer.assertSelected(t, prior)
}

func selectedDependencyTaskPath(t *testing.T, rig dependencyPlanIssue, taskID string) string {
	t.Helper()
	for _, task := range rig.snapshot(t).Plan.Tasks {
		if task.ID == taskID && task.BlockID != "" {
			return url.PathEscape(task.BlockID)
		}
	}
	t.Fatalf("selected plan of %s has no block identity for %s", rig.issue.Key, taskID)
	return ""
}

func TestSameBlockPlanSelectionsKeepOriginalChildExecution(t *testing.T) {
	tour := newRouteTour(t)
	child := newDependencyPlanIssue(t, tour, "work")
	parent := tour.issue(t)
	doc := createIssueDocument(t, tour.handler, parent.Key, "plan.md", ":::plan_task{#delegate issue=\"dispatch://"+child.issue.Key+
		"\"}\nDelegate to the existing child.\n:::\n\n:::plan_task{#left}\nLeft work.\n:::\n\n:::plan_task{#right}\nRight work.\n:::\n")
	rig := dependencyPlanIssue{taskWorkflowRig{tour, tourIssue{Key: parent.Key, Document: doc.ID},
		outageByItsDaemon(t, tour, legionProjectOf(parent.Key), nil).As}, uuid.NewString()}
	wantStatus(t, "attach the child before selecting the original plan", child.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parent.Key}), http.StatusOK)
	delegate := graphTask("delegate")
	delegate["child_issue"] = child.issue.Key
	wantStatus(t, "select the original child binding", tour.serve(rig.selection(t, rig.plan, 1,
		delegate, graphTask("left", "delegate"), graphTask("right", "delegate"))), http.StatusOK)
	originalBlock := selectedDependencyTaskPath(t, rig, "delegate")
	childTask := selectedDependencyTaskPath(t, child, "work")
	team := uuid.NewString()
	attempt := decodeBody[taskTakeResult](t, wantStatus(t, "take the original child work",
		child.call(t, http.MethodPost, "/tasks/"+childTask+"/take", child.daemon, takeTaskBody(team, uuid.NewString(), child.revision(t, "work"))), http.StatusOK)).Attempt
	if attempt == "" {
		t.Fatal("the original child take did not return an attempt")
	}
	child.confirm(t, attempt, team, child.worker(t, "session-original-child"))

	editToVersion(t, tour.handler, doc.ID, 2, map[string]any{"op": "replace", "find": "Left work.", "with": "Revised left work."})
	older, winner := uuid.NewString(), uuid.NewString()
	first, second := queueDependencyWrites(t, tour,
		rig.versionSelection(t, older, 2, 2, delegate, graphTask("left", "delegate"), graphTask("right")),
		rig.versionSelection(t, winner, 2, 2, delegate, graphTask("left"), graphTask("right", "delegate")),
	)
	wantStatus(t, "first selection of the observed version", first, http.StatusOK)
	wantStatus(t, "second selection of the observed version", second, http.StatusOK)
	rig.assertSelected(t, winner)
	picked := readDependencyWorkflow(t, rig.taskWorkflowRig)
	if picked.Plan == nil || picked.Plan.ID != winner || len(picked.Plan.Tasks) != 3 ||
		picked.Plan.Tasks[0].ID != "delegate" || picked.Plan.Tasks[0].ChildIssue != child.issue.Key ||
		selectedDependencyTaskPath(t, rig, "delegate") != originalBlock {
		t.Fatalf("winning plan did not retain child %s at %s: %+v", child.issue.Key, originalBlock, picked.Plan)
	}
	ready := make(map[string]bool)
	for _, slot := range picked.Tasks {
		ready[slot.ID] = slot.Ready
		if slot.ID == "delegate" && (slot.Child == nil || slot.Child.Issue != child.issue.Key) {
			t.Fatalf("the graph does not retain child %s: %+v", child.issue.Key, slot.Child)
		}
	}
	if len(ready) != 3 || ready["delegate"] || !ready["left"] || ready["right"] {
		t.Fatalf("winning graph readiness = %v, want only left ready while the original child is open", ready)
	}
	wantStatus(t, "the delegated block cannot grant another execution", rig.call(t, http.MethodPost,
		"/tasks/"+originalBlock+"/take", rig.daemon, takeTaskBody(uuid.NewString(), uuid.NewString(), rig.revision(t, "delegate"))), http.StatusConflict)
	wantStatus(t, "the original child cannot grant another execution", child.call(t, http.MethodPost,
		"/tasks/"+childTask+"/take", child.daemon, takeTaskBody(uuid.NewString(), uuid.NewString(), child.revision(t, "work"))), http.StatusConflict)
	var originalAttempt string
	var attempts, launches int
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select coalesce(min(id::text), ''), count(*), (select count(*) from workflow_run_launches where issue_key in ($1, $2))
		from workflow_task_attempts where issue_key in ($1, $2)
	`, parent.Key, child.issue.Key).Scan(&originalAttempt, &attempts, &launches); err != nil {
		t.Fatal(err)
	}
	if originalAttempt != attempt || attempts != 1 || launches != 1 {
		t.Fatalf("attempt %s, %d attempts and %d launches, want original child attempt %s and one launch", originalAttempt, attempts, launches, attempt)
	}
}

func TestChildRunWithoutMergeReleasesParentOnVerifiedClose(t *testing.T) {
	closed := newCloseRig(t, "VNMERGE")
	tour := closed.routeTour
	child := taskWorkflowRig{tour, tourIssue{Key: closed.issue}, closed.daemon}
	parentIssue := tour.issue(t)
	parent := taskWorkflowRig{tour, parentIssue, outageByItsDaemon(t, tour, legionProjectOf(parentIssue.Key), nil).As}
	wantStatus(t, "attach the child", child.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]string{"parent": parentIssue.Key}), http.StatusOK)
	delegate := graphTask("delegate")
	delegate["child_issue"] = child.issue.Key
	parent.setPlan(t, delegate, graphTask("wait", "delegate"))
	child.setPlan(t, graphTask("work"))
	publishGatedSteps(t, tour.handler, closed.project, []string{})
	closed.verification(t, closeDocumentCheck)

	waiter := func() workflowstore.TaskSlot {
		t.Helper()
		for _, slot := range readDependencyWorkflow(t, parent).Tasks {
			if slot.ID == "wait" {
				return slot
			}
		}
		t.Fatal("the waiting parent task is absent")
		return workflowstore.TaskSlot{}
	}
	assertWaiting := func() {
		t.Helper()
		if slot := waiter(); slot.Ready || len(slot.DependencyInputs) != 0 {
			t.Fatalf("parent released before verified close: %+v", slot)
		}
	}
	assertWaiting()

	team := uuid.NewString()
	attempt := child.take(t, "work", team)
	worker := child.worker(t, "session-child-without-merge")
	binding := child.confirm(t, attempt, team, worker)
	wantStatus(t, "accept the child's report with no parts or pull request", child.submit(t, attempt, binding, worker,
		report.Facts{Summary: "Finished document work", Commit: mergeCommit, Body: "{}"}), http.StatusOK)
	if pulls := readDependencyWorkflow(t, child).PullRequests; len(pulls) != 0 {
		t.Fatalf("the document-only child has pull requests: %+v", pulls)
	}
	wantCloseRefused(t, closed.close(t, closed.daemon, uuid.NewString(), closed.revision(t)), apicode.CloseCheckPending, "d1")
	assertWaiting()
	closed.record(t, "d1", "pass", mergeCommit)
	closed.passStands(t, "d1", model.PassStandsYes)
	assertWaiting()

	request := uuid.NewString()
	wantClosed(t, closed.close(t, closed.daemon, request, closed.revision(t)), closeOutcomeClosed)
	mark := closed.closedMark(t)
	if mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
		t.Fatalf("child close mark = %+v, want verified close for request %s", mark, request)
	}
	slot := waiter()
	if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != child.issue.Key || slot.DependencyInputs[0].Evidence == "" {
		t.Fatalf("after the verified close the parent did not receive its child's evidence: %+v", slot)
	}
	body := takeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
	body["dependency_inputs"] = slot.DependencyInputs
	wantStatus(t, "the verified close lets the parent take the waiting task",
		parent.call(t, http.MethodPost, "/tasks/wait/take", parent.daemon, body), http.StatusOK)
}

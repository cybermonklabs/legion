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

func TestQualifiedTaskDependencyUsesOriginalAttempt(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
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

func TestPlanDependencyWaitsForEachProtectedMerge(t *testing.T) {
	useQualifiedPlanWriter(t)
	const repository = "acme/widgets"
	tour := newRouteTour(t)
	producer := newDependencyPlanIssue(t, tour, "first", "second")
	sibling := newDependencyPlanIssue(t, tour, "work")
	whole := newDependencyPlanIssue(t, tour, "work")
	qualified := newDependencyPlanIssue(t, tour, "work")
	setDefaultRepository(t, tour.handler, legionProjectOf(producer.issue.Key), repository)
	if _, err := tour.database.Pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, repository, strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	first, second := graphTask("first"), graphTask("second")
	first["merges"], second["merges"] = true, true
	wantStatus(t, "select two separately merging tasks", tour.serve(producer.selection(t, uuid.NewString(), 2, first, second)), http.StatusOK)
	wantStatus(t, "select the sibling's named prerequisite", tour.serve(sibling.selection(t, uuid.NewString(), 2,
		graphTask("work", producer.need("first")))), http.StatusOK)
	wantStatus(t, "hold the other issue on whole delivery", whole.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string][]string{"blocked_by": {producer.issue.Key}}), http.StatusOK)
	wantStatus(t, "queue the whole-issue waiter for Legion admission", whole.call(t, http.MethodPatch, "", tourPerson("alice"),
		map[string]any{"status": "todo", "labels": []string{"legion"}}), http.StatusOK)
	wantStatus(t, "hold a task on the original issue's whole delivery", tour.serve(qualified.selection(t, uuid.NewString(), 2,
		graphTask("work", "dispatch://"+producer.issue.Key))), http.StatusOK)
	record := func(number int, head, base, merge string) {
		t.Helper()
		now := time.Now().UTC()
		pull := delivery.PullRequestHead{
			Repo: repository, Number: number, HeadSHA: head, HeadRef: "legion/work", BaseRef: base,
			State: "open", IssueKey: &producer.issue.Key, AttributionComplete: true, AttributionSource: "title",
			VerifiedHeadRepository: repository,
			EventAt:                &now, CheckedAt: &now,
		}
		if merge != "" {
			pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &now
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), tour.database.Pool, nil, pull); err != nil {
			t.Fatal(err)
		}
	}
	finalize := func(issue string, number int, head, base, merge string, protected bool) string {
		t.Helper()
		tx, err := tour.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		event, err := tour.served.deps.Events.Append(t.Context(), tx, issueOwner(issue).event(
			"pull_request.finalized", model.Actor{Kind: "system", ID: "fixture-delivery"}, map[string]any{
				"repository": repository, "number": number, "head": head, "base": base,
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
	team := uuid.NewString()
	worker := producer.worker(t, "session-qualified-merges")
	secondHead := strings.Repeat("d", 40)
	for _, source := range []struct {
		task   string
		number int
		head   string
	}{{"first", 70, taskWorkflowHead}, {"second", 71, secondHead}} {
		record(source.number, source.head, "main", "")
		key := selectedDependencyTaskPath(t, producer, source.task)
		attempt := decodeBody[taskTakeResult](t, wantStatus(t, "take "+source.task, producer.call(t, http.MethodPost,
			"/tasks/"+key+"/take", producer.daemon, takeTaskBody(team, uuid.NewString(), producer.revision(t, source.task))), http.StatusOK))
		binding := producer.confirm(t, attempt.Attempt, team, worker)
		wantStatus(t, "report exact pull request for "+source.task, producer.submit(t, attempt.Attempt, binding, worker,
			report.Facts{Summary: "Finished the source task", Commit: source.head, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repository, Number: source.number}}), http.StatusOK)
	}
	check := func(rig dependencyPlanIssue, revisions ...string) {
		t.Helper()
		current := readDependencyWorkflow(t, rig.taskWorkflowRig)
		if len(current.Tasks) != 1 || current.Tasks[0].ID != "work" {
			t.Fatalf("the intended waiting slot was absent from %s: %+v", rig.issue.Key, current.Tasks)
		}
		if rig.issue.Key == whole.issue.Key {
			ready := len(revisions) != 0
			if current.Admission.Eligible != ready {
				t.Fatalf("%s admission = %+v after source revisions %v, want eligible=%t", rig.issue.Key, current.Admission, revisions, ready)
			}
			if !ready && !slices.Contains(current.Admission.BlockedBy, producer.issue.Key) || ready && len(current.Admission.BlockedBy) != 0 {
				t.Fatalf("%s admission blockers = %v after source revisions %v", rig.issue.Key, current.Admission.BlockedBy, revisions)
			}
		}
		slot := current.Tasks[0]
		if slot.Ready != (len(revisions) != 0) || len(slot.DependencyInputs) != len(revisions) {
			t.Fatalf("%s readiness/evidence = %+v, want revisions %v", rig.issue.Key, slot, revisions)
		}
		for i, revision := range revisions {
			proof := slot.DependencyInputs[i]
			if proof.Issue != producer.issue.Key || proof.Repository != repository || proof.Revision != revision {
				t.Fatalf("%s protected evidence %d = %+v, want %s %s %s", rig.issue.Key, i, proof, producer.issue.Key, repository, revision)
			}
		}
	}
	check(sibling)
	check(whole)
	check(qualified)
	firstMerge, secondMerge := strings.Repeat("c", 40), strings.Repeat("e", 40)
	record(70, taskWorkflowHead, "main", firstMerge)
	check(sibling, firstMerge)
	check(whole)
	check(qualified)
	firstEvidence := finalize(producer.issue.Key, 70, taskWorkflowHead, "main", firstMerge, true)
	check(whole)
	check(qualified)
	intermediate := strings.Repeat("f", 40)
	record(72, secondHead, "intermediate", intermediate)
	finalize(producer.issue.Key, 72, secondHead, "intermediate", intermediate, false)
	check(whole)
	check(qualified)
	record(71, secondHead, "main", secondMerge)
	check(sibling, firstMerge)
	check(whole)
	check(qualified)
	finalize(sibling.issue.Key, 71, secondHead, "main", secondMerge, true)
	check(whole)
	check(qualified)
	secondEvidence := finalize(producer.issue.Key, 71, secondHead, "main", secondMerge, true)
	for _, waiter := range []dependencyPlanIssue{whole, qualified} {
		check(waiter, firstMerge, secondMerge)
		inputs := readDependencyWorkflow(t, waiter.taskWorkflowRig).Tasks[0].DependencyInputs
		if inputs[0].Evidence != firstEvidence || inputs[1].Evidence != secondEvidence {
			t.Fatalf("%s used evidence %+v, want the two original finalization events", waiter.issue.Key, inputs)
		}
	}
	if current := readDependencyWorkflow(t, producer.taskWorkflowRig); !current.Open {
		t.Fatal("the producer was closed before the whole-issue blocker released")
	}
}

func TestDependentTaskPlansFollowSelectionAndDelegation(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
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

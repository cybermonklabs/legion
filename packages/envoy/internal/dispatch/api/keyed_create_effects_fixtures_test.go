//go:build testhooks

package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func effectCreateProofFixtures() []createProofFixture {
	return slices.Concat(planEffectCreateProofFixtures(), reportEffectCreateProofFixtures(), importEffectCreateProofFixtures(),
		goingSourceCreateProofFixtures(), rewriteQuestionCreateProofFixtures())
}

func createProofNotice(created []createProofRow, owner, session, delivery string, fields map[string]any) []createProofExpectedEvent {
	id, target := createProofCreatedID(created, "messages"), "session:"+session
	message := map[string]any{"id": id, "target": target}
	maps.Copy(message, fields)
	return []createProofExpectedEvent{
		createProofEventFields("message.created", owner, message),
		createProofEventFields("message.delivery", owner, map[string]any{
			"message_id": id, "target": target, "attempt": 1, "delivery": delivery, "session_id": session, "state": model.DeliveryStateSent,
		}),
	}
}

func createProofGeneratedSlots(generation int) func(*testing.T, *routeTour, tourRequest) map[string]string {
	return func(*testing.T, *routeTour, tourRequest) map[string]string {
		return map[string]string{
			"repaired": "default/join", "merger": fmt.Sprintf("generated/merger/%d/default/join", generation), "retro": fmt.Sprintf("generated/retro/%d/default/join", generation),
		}
	}
}

func planEffectCreateProofFixtures() []createProofFixture {
	const route = "PUT /api/v2/issues/{key}/plans/{id}"
	const reason = "The remaining review is enough."
	cancelled := func(task string, tasks ...map[string]any) map[string]any {
		return map[string]any{"source": "default", "generation": 2, "tasks": tasks, "cancellations": []map[string]string{{"task": task, "reason": reason}}}
	}
	plan := func(f taskWorkflowRig, body map[string]any) (*routeTour, tourRequest) {
		return f.routeTour, tourRequest{Path: map[string]string{"key": f.issue.Key, "id": uuid.NewString()}, Body: body, As: f.daemon}
	}
	expect := func(notices func(created []createProofRow) []createProofExpectedEvent) func(*testing.T, *routeTour, tourRequest) createProofEventBuilder {
		return func(t *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
			body := createProofObject(t, request.Body)
			first := createProofObject(t, body["tasks"].([]any)[0])
			recorded := createProofEventFields(model.PlanRecordedEventType, "record:"+request.Path["key"], map[string]any{
				"id": request.Path["id"], "source": body["source"], "generation": body["generation"], "tasks.0.id": first["id"],
			})
			return func(_ *testing.T, _ *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
				return append([]createProofExpectedEvent{recorded}, notices(created)...)
			}
		}
	}
	stopped := func(task string) func([]createProofRow) []createProofExpectedEvent {
		return func(created []createProofRow) []createProofExpectedEvent {
			return createProofNotice(created, "agent:"+tourRecipient, tourRecipient, "aside", map[string]any{
				"issue_key": nil, "author.kind": "system", "author.id": "dispatch-task-workflow", "body": "Task `" + task + "` was cancelled. Reason: " + reason,
			})
		}
	}
	var waiting struct{ issue, role, need, selected string }
	return []createProofFixture{
		{
			Route: route, Variant: "takes-out-a-running-task", Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1, "workflow_plan_cancellation_answers": 1, "workflow_task_slots": 2, "messages": 1, "message_deliveries": 1, "delivery_intents": 1},
			Names:  createProofGeneratedSlots(2), ExpectEvents: expect(stopped("review")),
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
				f.reportJoin(t, f.take(t, "join", f.team), taskWorkflowHead, taskWorkflowHead)
				f.confirmAt(t, f.take(t, "review", f.team), f.worker(t, tourRecipient), taskWorkflowHead)
				return plan(f.taskWorkflowRig, cancelled("review", joinedTask()))
			},
		},
		{
			Route: route, Variant: "ends-a-failure-round", Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1, "workflow_plan_cancellation_answers": 1, "workflow_task_attempts": 1,
				"workflow_task_slots": 2, "messages": 1, "message_deliveries": 1, "delivery_intents": 1},
			Names: createProofGeneratedSlots(2), ExpectEvents: expect(stopped("owed")),
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("failed"), reviewOfJoin("owed"))
				f.reportJoin(t, f.take(t, "join", f.team), taskWorkflowHead, taskWorkflowHead)
				failed, owed := f.take(t, "failed", f.team), f.take(t, "owed", f.team)
				reviewer := f.worker(t, "session-keyed-reviewer")
				binding := f.confirmAt(t, failed, reviewer, taskWorkflowHead)
				f.confirmAt(t, owed, f.worker(t, tourRecipient), taskWorkflowHead)
				f.reportReview(t, failed, binding, reviewer, "fail")
				return plan(f.taskWorkflowRig, cancelled("owed", joinedTask(), reviewOfJoin("failed")))
			},
		},
		{
			Route: route, Variant: "names-a-pull-request", Status: http.StatusOK,
			Stores:       map[string]int{"workflow_nodes": 1, "workflow_task_slots": 1, "workflow_task_pull_requests": 1},
			ExpectEvents: expect(func([]createProofRow) []createProofExpectedEvent { return nil }),
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				const repo, number = "acme/widgets", 73
				rig := newTaskWorkflowRig(t)
				rig.serveRepositoryRead(repo)
				setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
				writeHead(t, rig.database, repo, number, taskWorkflowHead, "open", rig.issue.Key)
				seedExec(t, rig.database, "read the repository of the branch", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
					select repo, number, head_sha, event_at, $3, true from pull_request_heads where repo = $1 and number = $2`, repo, number, rig.issue.Key)
				return plan(rig, map[string]any{"source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": number}}})
			},
		},
		{
			Route: route, Variant: "takes-out-a-task-that-another-waits-for", Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1, "workflow_task_slots": 1, "comments": 1, "comment_mentions": 1, "comment_deliveries": 1, "delivery_intents": 1},
			Names: func(*testing.T, *routeTour, tourRequest) map[string]string {
				return map[string]string{"selected": waiting.selected}
			},
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				listener, broker := newRoleRouteListener(t), ciphertokentest.NewStubBroker(t)
				handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
					envoyURL: listener.server.URL, relay: true, testHooks: true, admins: []string{"alice"}, brokerTokens: stubBrokerTokens(t, broker),
				})
				tour := &routeTour{handler: handler, database: database, served: served, brokerTokens: broker}
				activateQualifiedNeedFixture(t, database)
				producer, waiter := newDependencyPlanIssue(t, tour, "work"), newDependencyPlanIssue(t, tour, "work")
				seedHeldQualifiedNeed(t, database, waiter, producer)
				editToVersion(t, handler, producer.issue.Document, 2, map[string]any{"op": "insert", "after": "end", "markdown": ":::plan_task{#remaining}\nCarry out the rest.\n:::\n"})
				awaitSettled(t, database, producer.issue.Document)
				waiting.issue, waiting.role, waiting.need = waiter.issue.Key, legionRoleTokenOf(waiter.issue.Key, "architect"), producer.need("work")
				waiting.selected = producer.issue.Key + "/spec#remaining@2"
				listener.claim(waiting.role, tourRecipient, true)
				return plan(producer.taskWorkflowRig, map[string]any{"source": "owner", "artifact_id": producer.issue.Document, "version": 2, "generation": 2,
					"tasks": []map[string]any{graphTask("remaining")}})
			},
			ExpectEvents: expect(func(created []createProofRow) []createProofExpectedEvent {
				id, owner := createProofText(createProofCreatedID(created, "comments")), "issue:"+waiting.issue
				return []createProofExpectedEvent{
					createProofEventFields("comment.created", owner, map[string]any{
						"id": id, "author.kind": "system", "author.id": "task-dependencies",
						"body": "dispatch://role/" + waiting.role + " The selected plan removed " + waiting.need + ". This issue still waits for that task's result.",
					}),
					createProofReceipt("comment.delivery", owner, id, "role:"+waiting.role, "steer", tourRecipient, 1),
				}
			}),
		},
	}
}

func reportEffectCreateProofFixtures() []createProofFixture {
	const route = "PUT /api/v2/issues/{key}/runs/{run}/reports"
	rejection := report.Facts{Summary: "The review found a defect", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}", FailedTasks: []string{"join"}}
	stores := func(more map[string]int) map[string]int {
		more["workflow_run_reports"], more["workflow_run_report_acceptances"], more["handoffs"] = 1, 1, 1
		return more
	}
	change := func(_ *testing.T, request tourRequest) tourRequest {
		submission := request.Body.(report.Submission)
		submission.Summary = "Another account of the same review"
		request.Body = submission
		return request
	}
	expect := func(phase string, version int, delivery string) func(*testing.T, *routeTour, tourRequest) createProofEventBuilder {
		return func(_ *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
			return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
				receipt, owner := decodeBody[report.Receipt](t, first), "issue:"+request.Path["key"]
				expected := []createProofExpectedEvent{
					createProofEventFields("handoff.recorded", owner, map[string]any{"handoff_id": receipt.HandoffID, "phase": phase, "version": version}),
					createProofEventFields(report.Event, owner, map[string]any{"run": request.Path["run"], "receipt": receipt.ID}),
				}
				if createProofCreatedID(created, "messages") == nil {
					return expected
				}
				return append(expected, createProofNotice(created, owner, tourRecipient, delivery, map[string]any{
					"issue_key": request.Path["key"], "author.kind": "system", "author.id": "dispatch-task-workflow",
				})...)
			}
		}
	}
	names := func(t *testing.T, tour *routeTour, request tourRequest) map[string]string {
		t.Helper()
		held, err := workflowstore.NewestPlan(t.Context(), tour.database.Pool, request.Path["key"])
		if err != nil || held == nil {
			t.Fatalf("read the plan of %s: %+v, %v", request.Path["key"], held, err)
		}
		return map[string]string{"plan": held.ID, "repaired": "default/join"}
	}
	return []createProofFixture{
		{
			Route: route, Variant: "fails-a-delivered-input", Status: http.StatusOK, Change: change, ExpectEvents: expect("review", 1, ""),
			Stores: stores(map[string]int{"workflow_task_defects": 1}),
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
				f.reportJoin(t, f.take(t, "join", f.team), taskWorkflowHead, taskWorkflowHead)
				review, reviewer := f.take(t, "review", f.team), f.worker(t, "session-keyed-reviewer")
				binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
				recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
				return f.routeTour, tourRequest{Path: map[string]string{"key": f.issue.Key, "run": review}, As: reviewer,
					Body: report.Submission{Launch: 1, BindingID: binding, Facts: rejection}}
			},
		},
		{
			Route: route, Variant: "fails-an-open-input", Status: http.StatusOK, Change: change, ExpectEvents: expect("review", 1, "aside"), Names: names,
			Stores: stores(map[string]int{"workflow_task_attempts": 1, "workflow_task_failure_rounds": 1, "messages": 1, "message_deliveries": 1, "delivery_intents": 1}),
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"),
					map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"join"}})
				f.reportJoin(t, f.take(t, "join", f.team), taskWorkflowHead, taskWorkflowHead)
				review, reviewer := f.take(t, "review", f.team), f.worker(t, "session-keyed-reviewer")
				binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
				f.confirmAt(t, f.take(t, "dependent", f.team), f.worker(t, tourRecipient), taskWorkflowHead)
				return f.routeTour, tourRequest{Path: map[string]string{"key": f.issue.Key, "run": review}, As: reviewer,
					Body: report.Submission{Launch: 1, BindingID: binding, Facts: rejection}}
			},
		},
		{
			Route: route, Variant: "a-finding-for-a-running-fix", Status: http.StatusOK, Change: change, ExpectEvents: expect("test", 1, "btw"), Names: names,
			Stores: stores(map[string]int{"messages": 1, "message_deliveries": 1, "delivery_intents": 1}),
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"}, map[string]any{"id": "test", "role": "tester", "attests": []string{"work"}})
				work, implementer := f.take(t, "work", f.team), f.worker(t, "session-keyed-implementer")
				f.reportFor(t, work, f.confirmAt(t, work, implementer, taskWorkflowHead), implementer, report.Facts{Summary: "Implemented work", Commit: taskWorkflowHead, Body: "{}"})
				test, tester := f.take(t, "test", f.team), f.worker(t, "session-keyed-tester")
				binding := f.confirmAt(t, test, tester, taskWorkflowHead)
				f.publishAt(t, taskWorkflowHead, nil, failedBuild())
				failures := f.workflow(t).CIFailures
				if len(failures) != 1 || failures[0].Source != work {
					t.Fatalf("the failed build started the fixes %+v, want one of %s", failures, work)
				}
				f.confirmAt(t, failures[0].Fix, f.worker(t, tourRecipient), taskWorkflowHead)
				return f.routeTour, tourRequest{Path: map[string]string{"key": f.issue.Key, "run": test}, As: tester, Body: report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
					Summary: "A case still fails", Verdict: "fail", FailedTasks: []string{"work"}, Commit: taskWorkflowHead, Body: "{}",
				}}}
			},
		},
		{
			// The base task's report stored version 1 of the issue's implement handoff.
			Route: route, Variant: "work-whose-build-had-failed-before", Status: http.StatusOK, Change: change, ExpectEvents: expect("implement", 2, ""),
			Names: func(t *testing.T, tour *routeTour, request tourRequest) map[string]string {
				named := names(t, tour, request)
				named["repaired"] = "default/work"
				var input string
				if err := tour.database.Pool.QueryRow(t.Context(), `select input_attempt::text from workflow_task_attempt_inputs where attempt = $1::uuid`, request.Path["run"]).Scan(&input); err != nil {
					t.Fatal(err)
				}
				named["input"] = input
				return named
			},
			Stores: stores(map[string]int{"workflow_task_attempts": 1, "workflow_task_attempt_inputs": 1, "workflow_task_failure_rounds": 1, "workflow_task_ci_failures": 1}),
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t, map[string]any{"id": "base", "role": "implementer"}, map[string]any{"id": "work", "role": "implementer", "needs": []string{"base"}})
				base, first := f.take(t, "base", f.team), f.worker(t, "session-keyed-base")
				f.reportFor(t, base, f.confirmAt(t, base, first, lifecycleNextHead), first, report.Facts{Summary: "Implemented the base", Commit: lifecycleNextHead, Body: "{}"})
				work, implementer := f.take(t, "work", f.team), f.worker(t, "session-keyed-implementer")
				binding := f.confirmAt(t, work, implementer, taskWorkflowHead)
				f.publishAt(t, taskWorkflowHead, nil, failedBuild())
				return f.routeTour, tourRequest{Path: map[string]string{"key": f.issue.Key, "run": work}, As: implementer, Body: report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
					Summary: "Implemented work", Commit: taskWorkflowHead, Body: "{}",
				}}}
			},
		},
		{
			Route: route, Variant: "report-of-a-retired-launch", Status: http.StatusOK, Change: change,
			Stores: map[string]int{"workflow_run_reports": 1, "workflow_run_report_acceptances": 1},
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t, joinedTask())
				join, joiner := f.take(t, "join", f.team), f.worker(t, "session-keyed-joiner")
				binding := f.confirmAt(t, join, joiner, taskWorkflowHead)
				wantStatus(t, "retire the launch before its report", f.call(t, http.MethodDelete, "/runs/"+join+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
				return f.routeTour, tourRequest{Path: map[string]string{"key": f.issue.Key, "run": join}, As: joiner, Body: report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
					Summary: "Failed on the earlier checkout", Verdict: "fail", Commit: taskWorkflowHead,
				}}}
			},
			ExpectEvents: func(_ *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
				return createProofEventList(createProofEventFields(report.TaskChangedEvent, "issue:"+request.Path["key"], map[string]any{"task": "join"}))
			},
		},
	}
}

func createProofImportedAttempt(issue, id, task, team, session string, facts map[string]any) map[string]any {
	receipt := withFields(map[string]any{"id": uuid.NewString(), "issue": issue, "run": id, "launch": 1,
		"summary": "Worked before the import", "session": session, "status": "applied"}, facts)
	placement := map[string]any{"workspace": "issue", "place_key": "default/" + task, "revision": taskWorkflowHead}
	if facts["pull_request"] != nil {
		placement["repository"], placement["pull_request"] = settlementRepo, settlementPull
		placement["repository_id"], placement["pull_id"] = testPullIDs(settlementRepo, settlementPull)
	}
	attempt := map[string]any{"id": id, "task": task, "team_run": team, "current": true, "report": receipt,
		"launches": []map[string]any{{"number": 1, "session": session, "binding_id": uuid.NewString(), "placement": placement}}}
	if facts["verdict"] == "pass" {
		attempt["decision"] = "pass"
	}
	return attempt
}

func importEffectCreateProofFixtures() []createProofFixture {
	const route = "PUT /api/v2/issues/{key}/workflow/import"
	fixtures := []createProofFixture{
		{
			Route: route, Variant: "launch-with-its-report", Status: http.StatusOK,
			Stores: map[string]int{"workflow_task_imports": 1, "workflow_nodes": 1, "workflow_task_slots": 1, "workflow_task_attempts": 1,
				"workflow_run_launches": 1, "workflow_run_reports": 1},
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				rig := newTaskWorkflowRig(t)
				worker := rig.worker(t, "session-0123456789abcdef")
				return rig.routeTour, tourRequest{Path: map[string]string{"key": rig.issue.Key}, As: rig.daemon, Body: map[string]any{
					"import_id": uuid.NewString(),
					"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1,
						"tasks": []map[string]any{{"id": "published-check", "role": "tester", "merges": false}}},
					"attempts": []map[string]any{createProofImportedAttempt(rig.issue.Key, uuid.NewString(), "published-check", uuid.NewString(), worker.Token, nil)},
				}}
			},
		},
		{
			Route: route, Variant: "wait-on-a-person", Status: http.StatusOK,
			Stores: map[string]int{"workflow_task_imports": 1, "workflow_people_waits": 1},
			Before: func(*testing.T, *routeTour, tourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
				return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow, committed []createProofEvent) {
					var stored []int64
					for _, event := range committed {
						stored = append(stored, event.ID)
					}
					if named := createProofAcknowledgement(t, first).EventIDs; !slices.Equal(named, stored) {
						t.Errorf("the answer names the events %v, want the stored %v", named, stored)
					}
				}
			},
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newPeopleReviewFixture(t)
				ask := f.open(t)
				return f.tour, tourRequest{Path: map[string]string{"key": f.issue.Key}, As: f.daemon, Body: map[string]any{
					"import_id": uuid.NewString(), "attempts": []any{},
					"person_wait": map[string]any{"id": uuid.NewString(), "ask_id": ask.ID, "ask_revision": peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.opened").Seq},
				}}
			},
		},
	}
	for _, input := range []struct {
		variant          string
		delivered        bool
		attempts         int
		defects, reopens int
	}{
		{variant: "report-fails-a-delivered-input", delivered: true, attempts: 2, defects: 1},
		{variant: "report-fails-an-open-input", attempts: 3, reopens: 1},
	} {
		fixtures = append(fixtures, createProofFixture{
			Route: route, Variant: input.variant, Status: http.StatusOK, Names: createProofGeneratedSlots(1),
			Stores: map[string]int{"workflow_task_imports": 1, "workflow_nodes": 1, "workflow_task_slots": 4, "workflow_task_attempts": input.attempts,
				"workflow_task_attempt_inputs": 1, "workflow_run_launches": 2, "workflow_run_reports": 2, "workflow_task_defects": input.defects, "workflow_task_failure_rounds": input.reopens},
			Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
				f := newTaskSettlementFixture(t)
				if input.delivered {
					recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)
				}
				join, review, team := uuid.NewString(), uuid.NewString(), uuid.NewString()
				joined := createProofImportedAttempt(f.issue.Key, join, "join", team, f.worker(t, "session-keyed-joiner").Token,
					map[string]any{"verdict": "pass", "commit": taskWorkflowHead, "pull_request": map[string]any{"repository": settlementRepo, "number": settlementPull}})
				failed := createProofImportedAttempt(f.issue.Key, review, "review", team, f.worker(t, "session-keyed-reviewer").Token,
					map[string]any{"verdict": "fail", "commit": taskWorkflowHead, "failed_tasks": []string{"join"}})
				failed["inputs"] = []map[string]any{{"attempt": join, "attests": true}}
				return f.routeTour, tourRequest{Path: map[string]string{"key": f.issue.Key}, As: f.daemon, Body: map[string]any{
					"import_id": uuid.NewString(),
					"plan":      map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1, "tasks": []map[string]any{joinedTask(), reviewOfJoin("review")}},
					"attempts":  []map[string]any{joined, failed},
				}}
			},
		})
	}
	for index := range fixtures {
		waits := fixtures[index].Stores["workflow_people_waits"] > 0
		fixtures[index].ExpectEvents = func(t *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
			changed := createProofEventFields(report.TaskChangedEvent, "issue:"+request.Path["key"], map[string]any{"task": ""})
			if !waits {
				return createProofEventList(changed)
			}
			wait := createProofObject(t, createProofObject(t, request.Body)["person_wait"])
			return createProofEventList(createProofEventFields("workflow.wait.declared", "issue:"+request.Path["key"], map[string]any{
				"wait_id": wait["id"], "ask_id": wait["ask_id"], "ask_revision": wait["ask_revision"],
			}), changed)
		}
	}
	return fixtures
}

type createProofAnswerer struct{ hits []going.Hit }

func (answerer createProofAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	if _, err := request.Bodies(ctx, answerer.hits); err != nil {
		return err
	}
	return emit(going.End(0, 0))
}

func goingSourceCreateProofFixtures() []createProofFixture {
	return []createProofFixture{{
		Route: "POST /api/v2/going-requests", Variant: "answer-reads-a-comment-and-a-message", Status: http.StatusCreated,
		Stores:       map[string]int{"going_requests": 1, "going_request_sources": 2, "going_request_posts": 2},
		EventAbsence: "going_routes.go: a command-bar request and its answer write going rows and frames, not Dispatch events",
		Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
			answerer := &createProofAnswerer{}
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: answerer})
			issue := createInteractionIssue(t, handler, "KEYBAR", "An issue that the command bar reads", "A spec.\n")
			comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The rollout starts on Monday."}, "alice")
			message := decodeBody[model.Message](t, outsidePerson("alice").must(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
				map[string]any{"body": "The rollout needs a second look."}, http.StatusCreated))
			answerer.hits = []going.Hit{{Kind: "comment", ID: comment.ID, Snippet: comment.Body}, {Kind: "message", ID: message.ID, Snippet: message.Body}}
			return &routeTour{handler: handler, database: database, served: served}, tourRequest{Body: map[string]any{"words": "When does the rollout start?"}, As: tourPerson("alice")}
		},
		Settle: func(t *testing.T, tour *routeTour, _ tourRequest, first *httptest.ResponseRecorder) {
			t.Helper()
			id := createProofAnswerID(t, createProofAnswer(t, first), "id")
			testwait.Until(t, "the answer of command-bar request "+id+" to end", func() (int, bool) {
				frames, _, err := tour.served.readGoingStream(t.Context(), id, 0)
				if err != nil {
					t.Fatal(err)
				}
				return len(frames), len(frames) > 0 && frames[len(frames)-1].Event.Terminal()
			})
		},
	}}
}

func rewriteQuestionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for route, body := range map[string]map[string]any{
		"POST /api/v1/asks/{id}/rewrites": nil, "POST /api/v2/asks/{id}/rewrites": nil,
		"POST /api/v1/asks/{id}/instructed-rewrites": {"instructions": "Make it shorter."}, "POST /api/v2/asks/{id}/instructed-rewrites": {"instructions": "Make it shorter."},
	} {
		fixtures = append(fixtures, rewriteQuestionCreateProofFixture(route, body, false), rewriteQuestionCreateProofFixture(route, body, true))
	}
	return fixtures
}

// A question that stands in a document is rewritten there; here the rewrite writes the approved words back.
func rewriteQuestionCreateProofFixture(route string, body map[string]any, inDocument bool) createProofFixture {
	clock, held := clocktest.New(time.Now()), &createProofDocument{}
	variant, question := "asks-the-writers-session", rewriteBody
	stores := map[string]int{"ask_rewrites": 1, "messages": 1, "message_deliveries": 1, "delivery_intents": 1}
	if inDocument {
		variant, question = "restores-the-approved-question-block", strings.ReplaceAll(rewriteBody, "\n", " ")
		stores["doc_updates"], stores["artifact_versions"], stores["artifact_reviews"] = 1, 1, 1
	}
	return createProofFixture{
		Route: route, Variant: variant, Status: http.StatusAccepted, Stores: stores,
		Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
			var database *store.Store
			// The model answers once the question has reached the writer, so the events come in one order.
			rewritten := keptRewrite(t)
			if body != nil {
				rewritten = strings.TrimSuffix(rewritten, "}") + `,"kept":[]}`
			}
			answers := modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: rewritten}, Match: func(modeltest.Request) bool {
				return testwait.Holds(testwait.Bounded(t, time.Minute, testwait.Margin()), testwait.Poll, func() bool {
					var sent bool
					err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from ask_rewrites r
							join message_deliveries d on d.message_id = r.question_message where d.state = 'sent')`).Scan(&sent)
					return err == nil && sent
				})
			}}
			rig := newRewriteRigWith(t, []string{"btw", "steer"}, rewriteRigOptions{clock: clock, rules: []modeltest.Rule{answers}})
			database = rig.database
			tour, request := &routeTour{handler: rig.handler, database: rig.database, served: rig.served}, tourRequest{As: tourPerson("alice")}
			if body != nil {
				request.Body = body
			}
			if !inDocument {
				request.Path = map[string]string{"id": rig.ask(rewriteQuestion)}
				return tour, request
			}
			id := rig.uploadBlock("# Rollout\n\n:::ask{urgency=\"med\"}\n" + rewriteBody +
				"\n\n- Ship it: Release it today, with the failing test.\n- Do not file: Wait until the test passes.\n:::\n")
			ask, owner, _ := createProofAskState(t, tour, id)
			held.id, held.key, held.owner = *ask.BlockArtifactID, rig.issue, owner
			held.approve(t, tour)
			outsidePerson("alice").must(t, tour.handler, http.MethodPatch, "/api/v2/asks/"+id, map[string]any{"question": "Ship it?"}, http.StatusOK)
			awaitSettled(t, tour.database, held.id)
			request.Path = map[string]string{"id": id}
			return tour, request
		},
		ExpectEvents: func(t *testing.T, tour *routeTour, request tourRequest) createProofEventBuilder {
			_, owner, scope := createProofAskState(t, tour, request.Path["id"])
			var version int
			if inDocument {
				version = tour.latestVersion(t, held.id) + 1
			}
			return func(_ *testing.T, _ *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
				rewriting := map[string]any{"id": request.Path["id"], "scope_artifact_id": scope, "rewrite.state": model.RewriteRewriting, "rewrite.by": model.RewriteByPerson}
				edited := map[string]any{"id": request.Path["id"], "scope_artifact_id": scope, "quiet": true, "question": question, "rewrite.by": model.RewriteByPerson, "rewrite.asked_by.id": "alice"}
				if body != nil {
					rewriting["rewrite.instructions"], edited["rewrite.reason"] = body["instructions"], body["instructions"]
				}
				expected := []createProofExpectedEvent{createProofEventFields("ask.rewriting", owner, rewriting)}
				expected = append(expected, createProofNotice(created, "agent:"+askWriter, askWriter, "btw", map[string]any{"issue_key": nil})...)
				expected = append(expected, createProofEventFields("ask.edited", owner, edited))
				if inDocument {
					expected = append(expected, createProofCarriedEvent(held, version, createProofTextRestored), createProofEventFields("artifact.version", owner, map[string]any{
						"artifact_id": held.id, "name": "rollout.md", "version.number": version, "version.named": false,
					}))
				}
				return expected
			}
		},
		Settle: func(t *testing.T, tour *routeTour, request tourRequest, _ *httptest.ResponseRecorder) {
			t.Helper()
			testwait.Until(t, "the rewrite of ask "+request.Path["id"]+" to end its first pass and send its question", func() (string, bool) {
				var state, delivery string
				if err := tour.database.Pool.QueryRow(t.Context(), `
						select r.state, coalesce(d.state, '') from ask_rewrites r left join message_deliveries d on d.message_id = r.question_message
						where r.ask_id = $1::uuid`, request.Path["id"]).Scan(&state, &delivery); err != nil {
					t.Fatal(err)
				}
				return state + "/" + delivery, state != model.RewriteRewriting && delivery == model.DeliveryStateSent
			})
			ended := make(chan struct{})
			go func() { tour.served.detached.Wait(); close(ended) }()
			testwait.Until(t, "the rewrite to stop waiting for the writer's answer", func() (time.Time, bool) {
				select {
				case <-ended:
					return clock.Now(), true
				default:
					clock.Advance(sideQuestionWait)
					return clock.Now(), false
				}
			})
		},
	}
}

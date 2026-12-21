package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

type goalTestAnswer struct {
	Goal *struct {
		ID        string      `json:"goal_id"`
		Issue     string      `json:"issue"`
		StartedBy model.Actor `json:"started_by"`
		EndedAt   *time.Time  `json:"ended_at"`
		EndReason string      `json:"end_reason"`
		Holder    struct {
			Kind    string `json:"kind"`
			Session string `json:"session_id"`
		} `json:"holder"`
		Objective struct {
			Title string `json:"title"`
			Spec  struct {
				Link string `json:"link"`
			} `json:"spec"`
			Plan string `json:"plan_link"`
		} `json:"objective"`
	} `json:"goal"`
}

func checkGoalResponse(t *testing.T, got *httptest.ResponseRecorder, want int) goalTestAnswer {
	t.Helper()
	if got.Code != want {
		t.Fatalf("goal response: got %d %s, want %d", got.Code, got.Body, want)
	}
	if want == http.StatusOK {
		return decodeBody[goalTestAnswer](t, got)
	}
	return goalTestAnswer{}
}

func TestGoalMovesAndOnlyEndsAfterTheLastOwnerItem(t *testing.T) {
	t.Parallel()
	trace := &roundTrips{}
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true, tracer: trace})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	otherAnswer := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": brokerTestProject, "title": "Another goal"})
	if otherAnswer.Code != http.StatusCreated {
		t.Fatalf("create another issue: %d %s", otherAnswer.Code, otherAnswer.Body)
	}
	other := decodeBody[model.Issue](t, otherAnswer).Key
	base := "/api/v2/issues/" + issue
	goalURL := base + "/goal"
	caller := newBrokerCaller(t)
	alice := liveNamedToken(caller.jkt)
	alice.Session = "goal-first-holder"
	rig.broker.Says("first", alice)
	bob := alice
	bob.Session = "goal-next-holder"
	rig.broker.Says("next", bob)
	delegate := personScopedTokenAnswer(caller.jkt)
	delegate.Session = "goal-person-agent"
	rig.broker.Says("person-agent", delegate)

	if got := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, goalURL, nil), http.StatusOK); got.Goal != nil {
		t.Fatalf("an issue without a goal returned %+v", got.Goal)
	}
	checkGoalResponse(t, rig.serve(caller.presenting(t, http.MethodPut, goalURL, "first", map[string]string{"session_id": alice.Session})), http.StatusForbidden)
	opened := checkGoalResponse(t, rig.asPerson(t, http.MethodPut, goalURL, map[string]string{"session_id": alice.Session}), http.StatusOK)
	if opened.Goal == nil || opened.Goal.ID == "" || opened.Goal.Issue != issue || opened.Goal.Holder.Session != alice.Session || opened.Goal.StartedBy.Kind != "user" || opened.Goal.Objective.Title == "" || opened.Goal.Objective.Spec.Link == "" || opened.Goal.Objective.Plan == "" {
		t.Fatalf("opened goal: %+v", opened.Goal)
	}
	checkGoalResponse(t, rig.serve(caller.presenting(t, http.MethodDelete, goalURL+"?goal_id="+opened.Goal.ID, "first", nil)), http.StatusForbidden)
	checkGoalResponse(t, rig.asPerson(t, http.MethodPut, "/api/v2/issues/"+other+"/goal", map[string]string{"session_id": alice.Session}), http.StatusConflict)
	if got := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, goalURL, nil), http.StatusOK); got.Goal == nil || got.Goal.EndedAt != nil {
		t.Fatalf("empty plan ended goal: %+v", got.Goal)
	}
	proxied := checkGoalResponse(t, rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/issues/"+other+"/goal", "person-agent", map[string]string{"session_id": "goal-third-holder"})), http.StatusOK)
	if proxied.Goal == nil || proxied.Goal.StartedBy.Kind != "user" || proxied.Goal.StartedBy.Act == nil || proxied.Goal.StartedBy.Act.Session != delegate.Session {
		t.Fatalf("person's acting session was lost: %+v", proxied.Goal)
	}

	createIssueDocument(t, rig.handler, issue, "plan.md", ":::plan_task{#a}\nFirst item.\n:::\n\n:::plan_task{#b}\nSecond item.\n:::\n")
	check := func(token, key string, change map[string]any, want int) {
		t.Helper()
		req := caller.presenting(t, http.MethodPost, base+"/plan-updates", token, map[string]any{"note": "Check the owner's work", "changes": []map[string]any{change}})
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
		checkGoalResponse(t, rig.serve(req.WithContext(context.WithValue(req.Context(), countedRead{}, true))), want)
		reads := 0
		for _, statement := range trace.take() {
			if strings.Contains(statement, "from plan_owner_items where issue_key") {
				reads++
			}
		}
		if want == http.StatusOK && reads != 1 {
			t.Errorf("check-in %s read the issue's owner items %d times, want one read", key, reads)
		}
	}
	check("first", "give-a", map[string]any{"block_id": "a", "revision": 1, "holder_session": "another-item-holder"}, http.StatusOK)
	moved := checkGoalResponse(t, rig.asPerson(t, http.MethodPut, goalURL, map[string]string{"session_id": bob.Session}), http.StatusOK)
	if moved.Goal == nil || moved.Goal.ID != opened.Goal.ID || moved.Goal.Holder.Session != bob.Session {
		t.Fatalf("moving changed goal identity or kept old holder: %+v", moved.Goal)
	}
	items := decodeBody[struct {
		Goal *struct {
			ID string `json:"goal_id"`
		} `json:"goal"`
	}](t, rig.asPerson(t, http.MethodGet, base+"/items", nil))
	if items.Goal == nil || items.Goal.ID != opened.Goal.ID {
		t.Fatalf("C4 read did not include active goal: %+v", items)
	}
	localURL := "/api/v2/goals/" + opened.Goal.ID + "/local-ends"
	localEnd := map[string]string{"session_id": bob.Session, "kind": "drop", "host_goal_id": "host-test-42"}
	checkGoalResponse(t, rig.serve(caller.presenting(t, http.MethodPost, localURL, "first", localEnd)), http.StatusForbidden)
	firstLocal := rig.serve(caller.presenting(t, http.MethodPost, localURL, "next", localEnd))
	replayLocal := rig.serve(caller.presenting(t, http.MethodPost, localURL, "next", localEnd))
	if firstLocal.Code != http.StatusOK || replayLocal.Code != http.StatusOK || firstLocal.Body.String() != replayLocal.Body.String() {
		t.Fatalf("local-end replay %d %s then %d %s", firstLocal.Code, firstLocal.Body, replayLocal.Code, replayLocal.Body)
	}
	doneA := map[string]any{"block_id": "a", "revision": 2, "state": "done", "evidence_url": "https://example.com/a"}
	check("first", "former-writer", doneA, http.StatusForbidden)
	requireTaken(t, "remove the second plan task", issueDocumentUpload(t, rig.handler, issue, "plan.md",
		":::plan_task{#a}\nFirst item.\n:::\n"), http.StatusCreated)
	listed := rig.asPerson(t, http.MethodGet, base+"/items", nil)
	requireTaken(t, "read the removed item", listed, http.StatusOK)
	afterRemoval := decodeBody[issueItems](t, listed).Items
	removed := slices.IndexFunc(afterRemoval, func(item planItem) bool { return item.BlockID == "b" })
	if removed < 0 || afterRemoval[removed].RemovedAt == nil || afterRemoval[removed].State != "open" {
		t.Fatalf("removed B must remain open: %+v", afterRemoval)
	}
	check("next", "finish-a", doneA, http.StatusOK)
	if got := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, goalURL, nil), http.StatusOK); got.Goal == nil || got.Goal.EndedAt != nil {
		t.Fatalf("finishing A ended the goal while removed B was still open: %+v", got.Goal)
	}
	check("next", "finish-b", map[string]any{"block_id": "b", "revision": afterRemoval[removed].Revision, "state": "done", "evidence_url": "https://example.com/b"}, http.StatusOK)
	var events []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select array_agg(type order by seq) from events
		where issue_key = $1 and type in ('plan.updated', 'goal.ended')
	`, issue).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if want := []string{"plan.updated", "plan.updated", "plan.updated", "goal.ended"}; !slices.Equal(events, want) {
		t.Fatalf("check-in and goal-end events = %v, want %v", events, want)
	}
}

func TestGoalReadsNewestApprovalRatherThanLiveSpec(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createInteractionIssue(t, rig.handler, brokerTestProject, "Approve the objective", "First draft.")
	path := "/api/v2/issues/" + issue.Key + "/goal"
	started := rig.asPerson(t, http.MethodPut, path, map[string]string{"session_id": "goal-objective-holder"})
	if started.Code != http.StatusOK {
		t.Fatalf("start goal: %d %s", started.Code, started.Body)
	}
	read := func(version *int, specLink string) {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("read goal: %d %s", response.Code, response.Body)
		}
		got := decodeBody[goalAnswer](t, response).Goal
		if got == nil || got.Objective.Spec.Link != specLink ||
			(version == nil) != (got.Objective.Spec.Version == nil) ||
			(version != nil && *got.Objective.Spec.Version != *version) {
			t.Fatalf("goal objective: %+v, want spec link %q and version %v", got, specLink, version)
		}
	}
	specLink := "dispatch://" + issue.Key + "/spec"
	read(nil, specLink)
	approveVersion(t, rig.handler, issue.PrimaryArtifactID, "alice", 1)
	reviseDocument(t, rig.handler, issue.PrimaryArtifactID, "First draft.", "Second draft.", 2)
	approveVersion(t, rig.handler, issue.PrimaryArtifactID, "alice", 2)
	reviseDocument(t, rig.handler, issue.PrimaryArtifactID, "Second draft.", "Unapproved third draft.", 3)
	read(new(2), specLink+"@v2")
}

func TestGoalStartedAfterTheLastItemClosesEndsImmediately(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	createIssueDocument(t, rig.handler, issue, "plan.md", ":::plan_task{#check}\nCheck the draft.\n:::\n")
	base := "/api/v2/issues/" + issue
	req := withPerson(brokerRequest(t, http.MethodPost, base+"/plan-updates", map[string]any{
		"note": "The draft passed review.",
		"changes": []map[string]any{{
			"block_id": "check", "revision": 1, "state": "done", "evidence_url": "https://example.com/review",
		}},
	}, "", ""), brokerTestPerson)
	req.Header.Set(contracts.IdempotencyKeyHeader, "finish-before-start")
	checkIn := rig.serve(req)
	if checkIn.Code != http.StatusOK {
		t.Fatalf("close the only item: %d %s", checkIn.Code, checkIn.Body)
	}
	start := rig.asPerson(t, http.MethodPut, base+"/goal", map[string]string{"session_id": "already-done-holder"})
	if start.Code != http.StatusOK {
		t.Fatalf("start the goal: %d %s", start.Code, start.Body)
	}
	record := decodeBody[goalAnswer](t, start).Goal
	if record == nil || record.EndedAt == nil || record.EndReason == nil || *record.EndReason != "items_closed" {
		t.Fatalf("start left a goal open with no work: %+v", record)
	}
	var ends int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'goal.ended'`, issue).Scan(&ends); err != nil || ends != 1 {
		t.Fatalf("start produced %d end events: %v", ends, err)
	}
}

func TestGoalStopRefusesAnOlderGoalID(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	issue := createPlainIssue(t, rig.handler, brokerTestProject)
	path := "/api/v2/issues/" + issue + "/goal"
	start := func() goalTestAnswer {
		t.Helper()
		return checkGoalResponse(t, rig.asPerson(t, http.MethodPut, path, map[string]string{"session_id": "stop-goal-holder"}), http.StatusOK)
	}
	prior := start()
	stop := path + "?goal_id=" + prior.Goal.ID
	ended := checkGoalResponse(t, rig.asPerson(t, http.MethodDelete, stop, nil), http.StatusOK)
	if ended.Goal == nil || ended.Goal.EndedAt == nil {
		t.Fatalf("the stop did not end its goal: %+v", ended)
	}
	current := start()
	if prior.Goal.ID == current.Goal.ID {
		t.Fatal("starting after a stop reused the old goal ID")
	}
	refused := rig.asPerson(t, http.MethodDelete, stop, nil)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "GOAL_CHANGED") {
		t.Fatalf("late stop: %d %s", refused.Code, refused.Body)
	}
	if got := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, path, nil), http.StatusOK); got.Goal == nil || got.Goal.ID != current.Goal.ID || got.Goal.EndedAt != nil {
		t.Fatalf("late stop changed the new goal: %+v", got.Goal)
	}
}

func TestGoalPublicationAndPersonStartWithAFormerDirectGoal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                             string
		publishEarly, withHistory, personStarts, stopped bool
	}{
		{name: "unchanged_publication", publishEarly: true, withHistory: true},
		{name: "person_start", publishEarly: true, personStarts: true},
		{name: "stopped_direct_goal", stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
			issue := createPlainIssue(t, rig.handler, brokerTestProject)
			base := "/api/v2/issues/" + issue
			goalURL := base + "/goal"
			caller := newBrokerCaller(t)
			daemon := liveDaemonToken(caller.jkt)
			rig.broker.Says("daemon", daemon)
			const architect = "goal-architect"
			publish := func() {
				t.Helper()
				req := caller.presenting(t, http.MethodPut, base+"/role-holder-session-set", "daemon", map[string]any{
					"actor": model.Actor{Kind: "session", ID: daemon.Session},
					"holders": []issueRoleHolderSetEntry{{
						Role: "architect", Session: architect, WorksStep: true,
						Claim: legionclaim.RoleToken(strings.ToLower(brokerTestProject), issue, "architect"),
					}},
				})
				requireTaken(t, "publish the architect", rig.serve(req), http.StatusOK)
			}
			if tc.publishEarly {
				publish()
			}
			start := func() string {
				t.Helper()
				started := checkGoalResponse(t, rig.asPerson(t, http.MethodPut, goalURL, map[string]string{"session_id": "former-direct"}), http.StatusOK).Goal
				if started == nil || started.Holder.Kind != "session" || started.Holder.Session != "former-direct" {
					t.Fatalf("start did not assign a direct goal: %+v", started)
				}
				return started.ID
			}
			goalID := start()
			wantEvents := []string{"goal.started"}
			if tc.withHistory || tc.stopped {
				stopped := rig.asPerson(t, http.MethodDelete, goalURL+"?goal_id="+goalID, nil)
				requireTaken(t, "stop the direct goal", stopped, http.StatusOK)
				wantEvents = append(wantEvents, "goal.stopped")
			}
			if tc.withHistory {
				goalID = start()
				wantEvents = append(wantEvents, "goal.started")
			}
			managed := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"labels": []string{"legion"}})
			requireTaken(t, "give the issue to Legion", managed, http.StatusOK)

			if tc.personStarts {
				started := rig.asPerson(t, http.MethodPut, goalURL, nil)
				requireTaken(t, "start the managed goal as a person", started, http.StatusOK)
			} else {
				publish()
			}
			goal := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, goalURL, nil), http.StatusOK).Goal
			if tc.stopped {
				if goal != nil {
					t.Fatalf("publication restarted the stopped goal: %+v", goal)
				}
			} else {
				if goal == nil || goal.ID != goalID || goal.Holder.Kind != "architect_role" || goal.Holder.Session != architect {
					t.Fatalf("want active goal %s held by architect %s; got %+v", goalID, architect, goal)
				}
				wantEvents = append(wantEvents, "goal.moved")
				stopped := checkGoalResponse(t, rig.asPerson(t, http.MethodDelete, goalURL+"?goal_id="+goalID, nil), http.StatusOK).Goal
				if stopped == nil || stopped.ID != goalID || stopped.EndedAt == nil {
					t.Fatalf("stop did not end the promoted goal: %+v", stopped)
				}
				wantEvents = append(wantEvents, "goal.stopped")
			}
			publish()
			if goal := checkGoalResponse(t, rig.asPerson(t, http.MethodGet, goalURL, nil), http.StatusOK).Goal; goal != nil {
				t.Fatalf("repeated publication revived a person's stopped goal: %+v", goal)
			}
			var gotEvents []string
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select array_agg(type order by seq) from events where issue_key = $1 and type like 'goal.%'
			`, issue).Scan(&gotEvents); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(gotEvents, wantEvents) {
				t.Fatalf("goal lifecycle = %v, want %v", gotEvents, wantEvents)
			}
		})
	}
}

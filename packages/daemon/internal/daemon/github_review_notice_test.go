package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAReviewByAnyIdentityReachesTheBranchsRoleHolder(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "ci-app[bot]", "CHANGES_REQUESTED", true, false, false)
}

func TestAReviewOfAStaleHeadIsFlaggedStale(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "ci-app[bot]", "CHANGES_REQUESTED", true, true, false)
}

func TestAReviewWithNoBranchHolderGoesToTheArchitect(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", false, false, false)
}

func TestAPersonsReviewOnATreesPullRequestIsPublishedToTheRole(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, true)
}

func TestAReviewWhoseBranchDisconnectsDuringSendReachesTheArchitect(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "refused")
}

func TestAReviewPinnedBeforeACrashUsesTheArchitectAfterHolderLoss(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "pinned")
}

func TestAReviewWithErasedDirectHistoryRemainsUnresolved(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "unknown-history")
}

func TestAReviewRereadsTheHeadAfterPinningBeforeItsFirstSend(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "head-moved-after-pin")
}

func TestAnAcceptedReviewWithALostAnswerDoesNotReachTheArchitect(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "lost-answer")
}

func TestAnAcceptedArchitectReviewWithALostAnswerDoesNotReachTheReplacement(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", false, false, false, "fallback-lost-answer")
}

func TestAStoredArchitectReviewIsNotSentToTheNextArchitectWhenTheHolderMoves(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", false, false, false, "architect-lost-then-moved")
}

func TestAReviewKeepsItsOriginalKeyWhenTheListenerRollsBack(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "predecessor-listener")
}

func TestAReviewWhoseBranchHolderMovedIsSentOnceMoreToTheHolderNamedNow(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "holder-moved")
}

func TestAReviewWhoseBranchHolderMovedTwiceReachesTheArchitect(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "holder-moved-twice")
}

func TestAReviewWhoseArchitectMovedReachesOnlyTheArchitectNamedNow(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", false, false, false, "architect-moved")
}

func TestAReviewOfAStoppedProducerReachesTheArchitectAndLeavesTheProducerStopped(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, false, "stopped-producer")
}

func TestAReviewOfAFinishedTreeDoesNotReviveItsStoppedArchitect(t *testing.T) {
	t.Parallel()
	testGitHubReviewNotice(t, "octocat", "COMMENTED", false, false, false, "finished-tree")
}

// TestAnOutsideReviewReachesTheTreeOfItsCurrentAssignment sends the review of an outside task that no
// branch holder can take. The notice reaches the architect of the tree that the task's team issue is
// in now: where the team issue is the tree's root, and where it is a managed child whose own local
// architect runs in the daemon and holds its role in Envoy. A send to that local architect fails.
func TestAnOutsideReviewReachesTheTreeOfItsCurrentAssignment(t *testing.T) {
	t.Parallel()
	for _, schedule := range []string{"prepared", "session-missing", "retired", "ended", "scope-ended", "legacy-branch"} {
		t.Run(schedule, func(t *testing.T) {
			t.Parallel()
			testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, true, schedule)
		})
	}
	for _, schedule := range []string{"prepared", "session-missing", "retired", "ended", "scope-ended"} {
		t.Run(managedChildSchedule+"/"+schedule, func(t *testing.T) {
			t.Parallel()
			testGitHubReviewNotice(t, "octocat", "COMMENTED", true, false, true, schedule, managedChildSchedule)
		})
	}
}

const (
	managedChildSchedule = "managed-child"
	managedChildIssue    = "LEGION-210"
)

func testGitHubReviewNotice(t *testing.T, author, state string, held, stale, outside bool, schedules ...string) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	const repo = "acme/widgets"
	const text = "This operation can return an error.\nPlease cover that case."
	const at = "2026-09-03T12:03:00Z"
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const moved = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	source, sourceProject := custodyTestIssue, "LEGION"
	if outside {
		source, sourceProject = "SOURCE-102", "SOURCE"
	}
	schedule := ""
	if len(schedules) != 0 {
		schedule = schedules[0]
	}
	prepared, legacyBranch := schedule == "prepared", schedule == "legacy-branch"
	branch := "review-fixture/producer-chosen-branch"
	placement := &report.Placement{Workspace: "issue", PlaceKey: source, Repository: repo}
	switch {
	case prepared:
		branch = claim.IssueBranch(source) + ".review-fixture"
		placement = &report.Placement{Workspace: "worktree", PlaceKey: branch, Repository: repo}
	case legacyBranch:
		branch = claim.IssueBranch(custodyTestIssue)
	}
	managedChild := slices.Contains(schedules, managedChildSchedule)
	teamIssue := custodyTestIssue
	if managedChild {
		teamIssue = managedChildIssue
		root := custodyTestIssue
		putOutboxIssue(t, st.Pool(), record.NewStore(), record.Issue{Key: teamIssue, Repo: repo, DefaultBranch: "main",
			GitHubRepo: repo, Project: "LEGION", Tree: root, Parent: &root, Title: "Managed child",
			Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	}
	submitted, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	fact := wireevents.GitHubReviewSubmitted{Repo: repo, Number: 7, RepositoryID: 800, PullID: 900, Branch: branch, ReviewID: 701,
		Author: author, State: state, Body: text, ReviewedCommit: head, WebhookHead: head, CurrentHead: head,
		SubmittedAt: submitted, DeliveryID: "review-701"}
	current := head
	if stale {
		current = moved
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: source, Project: sourceProject, Revision: 1, Status: "in_progress", Open: true, Labeled: true,
		Repository: new(repo), PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: 7, RepositoryID: 800,
			PullID: 900, Head: current, State: "open"}}}
	if held && !outside {
		snapshot.PullRequests = nil
	}
	var token claim.Token
	var session string
	var team dispatch.WorkflowSnapshot
	var producer *supervise.Machine
	var producerCalls []string
	if held {
		if _, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatal(err)
		}
		if outside {
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			if managedChild {
				if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 1, now())`, teamIssue); err != nil {
					t.Fatal(err)
				}
			}
		}
		worker, machine, _ := readyExecutionWorkerOn(t, rig, teamIssue, "review-branch-worker")
		token, session, producer = worker, machine.Claim().Session, machine
		take, err := st.ReserveTaskTake(ctx, teamIssue, "build", 1)
		if outside && err == nil {
			take, err = st.ReserveOutsideTaskTake(ctx, teamIssue, take.TeamRun, source, "build", 1,
				`{"team_issue":"`+teamIssue+`","capability":{"repository":"acme/widgets","role":"implementer"}}`)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
			t.Fatal(err)
		}
		definition := dispatch.WorkflowTask{ID: "build", Role: "implementer", Type: "implementation"}
		attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, Task: "build", TaskKey: "build", Current: true,
			TeamProject: "LEGION", TeamIssue: teamIssue, TeamRun: take.TeamRun, Definition: definition}
		if prepared {
			attempt.PreparedPlacement = placement
		} else {
			key := claim.TaskLaunch{Issue: source, Task: "build", Attempt: custodyTestAttempt, Launch: 1}
			launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, token)
			if err != nil {
				t.Fatal(err)
			}
			if !legacyBranch {
				if err := st.RecordTaskLaunchBranch(ctx, launch, branch); err != nil {
					t.Fatal(err)
				}
			}
			if err := st.BindTaskProcess(ctx, launch, machine.Claim().Generation); err != nil {
				t.Fatal(err)
			}
			if schedule != "session-missing" {
				if err := st.RecordTaskSession(ctx, launch, session); err != nil {
					t.Fatal(err)
				}
			}
			bound := dispatch.WorkflowLaunch{Number: 1, Session: session, Placement: placement}
			if outside {
				bound.BindingID = launch.BindingID
			}
			switch schedule {
			case "session-missing":
				bound.Session = ""
			case "retired":
				bound.Retired = true
			case "ended":
				bound.EndedAt = &submitted
			case "scope-ended":
				bound.ScopeEndedAt = &submitted
			}
			attempt.Launches = []dispatch.WorkflowLaunch{bound}
			if schedule == "stopped-producer" {
				if err := machine.Handle(ctx, supervise.RequestStop{Claim: worker, By: supervise.AskedByOperator, Asked: true}); err != nil {
					t.Fatal(err)
				}
				testwait.Returns(t, "the producer's stop to end its decisions", machine.Wait)
				saved, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
				if c := machine.Claim(); err != nil || c.State != supervise.StateQueued || c.Locator != nil ||
					saved.EndedAt != nil || saved.ExecutionEndedAt != nil || saved.ScopeEnd != nil || saved.Session != session {
					t.Fatalf("the stop left the producer %s with locator %v and its launch %+v (%v); want it queued with its launch open", c.State, c.Locator, saved, err)
				}
				producerCalls = rig.rt.Methods()
			}
		}
		snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: "build", Key: "build", Role: "implementer", TeamRun: take.TeamRun, Attempt: custodyTestAttempt}}
		snapshot.Attempts = []dispatch.WorkflowAttempt{attempt}
		team = dispatch.WorkflowSnapshot{Issue: teamIssue, Project: "LEGION", Open: true,
			PlanTask: &dispatch.WorkflowTaskSlot{Key: "@plan", Attempt: "team-plan", TeamRun: take.TeamRun},
			Attempts: []dispatch.WorkflowAttempt{{ID: "team-plan", TaskKey: "@plan", TeamProject: "LEGION", TeamRun: take.TeamRun, Current: true}}}
		if !outside {
			snapshot.PlanTask = team.PlanTask
			snapshot.Attempts = append(snapshot.Attempts, team.Attempts...)
		}
	} else {
		token = mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
	}
	var local claim.Token
	localPath := ""
	if managedChild {
		local = mustClaimToken(t, teamIssue, claim.RoleArchitect)
		localPath = "/v1/roles/" + string(local)
		m, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: local, Project: rig.project,
			Issue: teamIssue, Tree: custodyTestIssue, Role: claim.RoleArchitect, State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		rig.conns.Register(local, fake.NewConn())
		if err := m.Handle(ctx, supervise.RequestSpawn{Claim: local}); err != nil {
			t.Fatal(err)
		}
		generation := m.Claim().Generation
		for _, ev := range []supervise.Event{
			supervise.RequestRegister{Claim: local, Generation: generation, Session: "ses-local-architect",
				SessionFile: "/sessions/ses-local-architect.jsonl", PluginContract: api.DaemonAPIVersion()},
			supervise.RequestReady{Claim: local, Generation: generation, Session: "ses-local-architect"},
		} {
			if err := m.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T for %s: %v", ev, local, err)
			}
		}
		m.Wait()
		if held := m.View(); held.Session != "ses-local-architect" || !holdsRole(held) || record.SessionEnded(held.State, held.Session) {
			t.Fatalf("premise: the managed child's local architect %s is %s on session %q, want it running", local, held.State, held.Session)
		}
	}
	var stoppedArchitect *supervise.Machine
	var architectCalls []string
	var starts int
	if schedule == "finished-tree" {
		if _, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatal(err)
		}
		m, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: token, Project: rig.project,
			Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleArchitect, State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		rig.conns.Register(token, fake.NewConn())
		if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatal(err)
		}
		rig.sayReady(token, m)
		if err := m.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the architect's stop to end its decisions", m.Wait)
		if c := m.Claim(); c.State != supervise.StateQueued || c.Locator != nil {
			t.Fatalf("the stop left the architect %s with locator %v, want it queued with no process", c.State, c.Locator)
		}
		if _, err := st.Pool().Exec(ctx, `update issues set phase = 'done', status = 'done', linger_until = now() + interval '1 hour'
			where key = $1`, custodyTestIssue); err != nil {
			t.Fatal(err)
		}
		stoppedArchitect, architectCalls = m, rig.rt.Methods()
		if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
			custodyTestIssue, record.OutboxKindSupervise).Scan(&starts); err != nil {
			t.Fatal(err)
		}
	}
	headMovesAfterPin := schedule == "head-moved-after-pin"
	predecessorListener := schedule == "predecessor-listener"
	pinnedBeforeSend := schedule == "pinned" || schedule == "unknown-history" || headMovesAfterPin || predecessorListener
	unknownHistory := schedule == "unknown-history"
	architectLostThenMoved := schedule == "architect-lost-then-moved"
	fallbackLostAnswer := schedule == "fallback-lost-answer" || architectLostThenMoved
	holderMovedOnce, holderMovedTwice := schedule == "holder-moved", schedule == "holder-moved-twice"
	architectMoves := schedule == "architect-moved"
	ineligibleHolder := prepared || schedule == "session-missing" || schedule == "retired" || schedule == "ended" || schedule == "scope-ended"
	wantFallback := schedule == "pinned" || schedule == "refused" || fallbackLostAnswer || holderMovedTwice ||
		schedule == "stopped-producer" || ineligibleHolder
	if headMovesAfterPin {
		current = moved
	}
	architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
	var gone, cutBeforeSend atomic.Bool
	var listenerUpgraded atomic.Bool
	var directAttempt, resolutionAttempt, fallbackAttempt atomic.Int32
	var readbacks atomic.Int32
	var directKey atomic.Value
	var architectKey atomic.Value
	var architectMoved atomic.Bool
	var sent, architectTargets []string
	holderMoved := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(listenerwire.EdgeRefusal{Error: "the role's holder changed before the review was stored",
			Reason: listenerwire.ReviewSendHolderMoved})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/issues/" + source + "/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case "/api/v2/issues/" + teamIssue + "/workflow":
			_ = json.NewEncoder(w).Encode(team)
		case "/api/v2/issues/" + source + "/events":
			if r.URL.Query().Get("ids") != "4321" {
				_, _ = io.WriteString(w, `{"items":[]}`)
				return
			}
			readback := fact
			readback.ScopedRead = true
			if readbacks.Add(1) > 1 && (!headMovesAfterPin || cutBeforeSend.Load()) {
				readback.CurrentHead = current
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"id": 4321, "seq": 1, "issue_key": source, "type": wireevents.GitHubReviewSubmittedEvent,
				"actor": map[string]string{"kind": "system", "id": "delivery-github-review"}, "payload": readback}}})
		case localPath:
			_ = json.NewEncoder(w).Encode(map[string]string{"holder": "ses-local-architect", "holder_state": "live"})
		case "/v1/roles/" + string(architect):
			holder := "ses-architect"
			if fallbackLostAnswer && architectKey.Load() != nil || architectMoved.Load() {
				holder = "ses-replacement-architect"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"holder": holder, "holder_state": "live"})
		case "/v1/roles/" + string(token):
			if gone.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":"the role is unclaimed","reason":"unclaimed"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"holder": session, "holder_state": "live"})
		case "/v1/messages/send-review":
			if predecessorListener && !listenerUpgraded.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":"not found"}`)
				return
			}
			fallthrough
		case "/v1/messages/send":
			var got listenerwire.SendRequest
			err := json.NewDecoder(r.Body).Decode(&got)
			if err == nil && got.Payload != nil {
				fallbackAttempt.Add(1)
				if managedChild && got.Role == string(local) {
					t.Errorf("the review fallback went to %s, the managed child's local architect, not to %s, the architect of its tree", local, architect)
				}
				architectSession := "ses-architect"
				if architectMoved.Load() {
					architectSession = "ses-replacement-architect"
				}
				if got.TargetSession != architectSession || got.Role != string(architect) ||
					got.IdempotencyKey == "" || !got.ConnectedOnly || got.Handoff == nil || *got.Handoff {
					t.Error("the review fallback did not use the exact architect's live session")
				}
				if architectMoves && !architectMoved.Load() {
					architectMoved.Store(true)
					holderMoved(w)
					return
				}
				if architectLostThenMoved && architectKey.Load() != nil && got.TargetSession == "ses-architect" {
					holderMoved(w)
					return
				}
				var notice record.Notice
				if err := json.Unmarshal([]byte(*got.Payload), &notice); err != nil {
					t.Error(err)
				}
				sent = append(sent, notice.Reason)
				architectTargets = append(architectTargets, got.TargetSession)
				architectKey.Store(got.IdempotencyKey)
				if fallbackLostAnswer {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"error":"the architect publication answer was lost"}`)
					return
				}
				_ = json.NewEncoder(w).Encode(listenerwire.ReviewSendResponse{Recipient: got.TargetSession, EventID: "evt-architect-review", IdempotencyKey: got.IdempotencyKey})
				return
			}
			if err != nil || got.TargetSession != session || got.Role != string(token) || session == "" ||
				got.IdempotencyKey == "" || !got.ConnectedOnly || got.Handoff == nil || *got.Handoff {
				t.Errorf("direct session delivery = %+v, %v, want %s with a retry key", got, err, session)
			}
			directAttempt.Add(1)
			if old := directKey.Load(); old != nil && got.IdempotencyKey != old {
				t.Errorf("review retried with key %q, want original key %q", got.IdempotencyKey, old)
			}
			directKey.Store(got.IdempotencyKey)
			if holderMovedTwice || holderMovedOnce && directAttempt.Load() == 1 {
				holderMoved(w)
				return
			}
			if schedule == "refused" {
				gone.Store(true)
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":"the session is stopped"}`)
				return
			}
			sent = append(sent, got.Message)
			if schedule == "lost-answer" {
				gone.Store(true)
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"detail":"the publication answer was lost"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(listenerwire.ReviewSendResponse{Recipient: got.TargetSession, EventID: "evt-branch-review", IdempotencyKey: got.IdempotencyKey})
		case "/v1/messages/resolve-review-send":
			resolutionAttempt.Add(1)
			if predecessorListener && !listenerUpgraded.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"error":"not found"}`)
				return
			}
			var got listenerwire.ResolveReviewSendRequest
			err := json.NewDecoder(r.Body).Decode(&got)
			if fallbackLostAnswer && got.TargetSession == "ses-architect" && got.IdempotencyKey == architectKey.Load() && err == nil {
				_ = json.NewEncoder(w).Encode(listenerwire.ResolveReviewSendResponse{Accepted: new(true)})
				return
			}
			if err != nil || got.TargetSession != session || got.IdempotencyKey != directKey.Load() || schedule == "" {
				t.Errorf("resolve direct delivery = %+v, %v, want %s under the original key", got, err, session)
			}
			if schedule == "unknown-history" {
				_, _ = io.WriteString(w, `{"accepted":null,"uncertain":true}`)
				return
			}
			_ = json.NewEncoder(w).Encode(listenerwire.ResolveReviewSendResponse{Accepted: new(schedule == "lost-answer")})
		case "/v1/messages/publish":
			var got listenerwire.PublishRequest
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil ||
				got.Topic != notify.RoleTopicPrefix+string(architect) || got.Payload == nil {
				t.Errorf("ordinary publication = %+v, %v, want architect %s", got, err, architect)
			}
			if got.Payload != nil {
				var notice record.Notice
				if err := json.Unmarshal([]byte(*got.Payload), &notice); err != nil {
					t.Error(err)
				}
				sent = append(sent, notice.Reason)
			}
			_, _ = io.WriteString(w, `{"holder":"ses-architect"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
	publisher := notify.New(server.URL, "")
	runtime := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
		projectID: rig.project, dispatchProject: "LEGION", log: quietLogger()}
	send := publisher.SendReview
	if pinnedBeforeSend {
		send = func(ctx context.Context, message notify.Message) error {
			if cutBeforeSend.CompareAndSwap(false, true) {
				directKey.Store(message.IdempotencyKey)
				gone.Store(!headMovesAfterPin && !predecessorListener)
				return io.ErrUnexpectedEOF
			}
			return publisher.SendReview(ctx, message)
		}
	}
	runtime.outbox = &outbox{pool: st.Pool(), records: runtime.records, dispatch: client, notices: publisher, reviewSender: send,
		resolveReviewSend: publisher.ResolveReviewSend, supervisor: rig.sup, project: rig.project,
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	q, err := newTaskIssueQueue(runtime, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	hint := intake.IssueHint{Issue: source, Revision: 1, Event: 4321, Kind: wireevents.GitHubReviewSubmittedEvent}
	passes := 2
	if predecessorListener {
		passes++
	}
	for pass := range passes {
		if err := q.reconcile(ctx, hint); err != nil {
			t.Fatal(err)
		}
		drained, _ := runtime.outbox.drain(ctx, teamIssue, []record.OutboxKind{record.OutboxKindGitHubReviewNotice})
		if pass == 1 && predecessorListener {
			var key string
			err := st.Pool().QueryRow(ctx, `select first_publish->>'dedupe_key' from outbox where issue=$1 and kind=$2`,
				teamIssue, record.OutboxKindGitHubReviewNotice).Scan(&key)
			if err != nil || key != directKey.Load() || directAttempt.Load() != 0 || fallbackAttempt.Load() != 0 || len(sent) != 0 {
				t.Fatalf("the predecessor did not keep the original review unsent under its pinned key: %v", err)
			}
			listenerUpgraded.Store(true)
		}
		if pass == 0 && (pinnedBeforeSend || fallbackLostAnswer || schedule == "lost-answer" || schedule == "refused" && !drained) ||
			pass == 1 && predecessorListener {
			var pending, pinned int
			if err := st.Pool().QueryRow(ctx, `select count(*), count(first_publish) from outbox where issue=$1 and kind=$2`,
				teamIssue, record.OutboxKindGitHubReviewNotice).Scan(&pending, &pinned); err != nil || pending != 1 || pinned != 1 {
				t.Fatalf("the first run retained %d pending rows and %d first publications: %v", pending, pinned, err)
			}
			if _, err := st.Pool().Exec(ctx, `update outbox set next_at = now() where issue=$1 and kind=$2`, teamIssue, record.OutboxKindGitHubReviewNotice); err != nil {
				t.Fatal(err)
			}
		} else if !drained && !unknownHistory {
			t.Error("the review notice lane did not drain")
		}
	}
	var pending int
	var lastError string
	if err := st.Pool().QueryRow(ctx, `select count(*), coalesce(max(last_error), '') from outbox where issue=$1 and kind=$2`,
		teamIssue, record.OutboxKindGitHubReviewNotice).Scan(&pending, &lastError); err != nil {
		t.Fatal(err)
	}
	if unknownHistory {
		if pending != 1 || lastError != notify.ErrReviewSendUncertain.Error() || directAttempt.Load() != 0 ||
			resolutionAttempt.Load() != 1 || fallbackAttempt.Load() != 0 || len(sent) != 0 {
			t.Fatalf("erased history left %d pending rows (%s), %d direct attempts, %d resolutions and %d architect publications, recipients %v",
				pending, lastError, directAttempt.Load(), resolutionAttempt.Load(), fallbackAttempt.Load(), sent)
		}
		const ordinary = "An ordinary notice queued after the unsettled review."
		enqueueOutbox(t, st.Pool(), runtime.records, mustOutboxRow(t, custodyTestIssue, record.Notice{
			Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: ordinary,
		}, time.Now()))
		_, _ = runtime.outbox.drain(ctx, custodyTestIssue, []record.OutboxKind{record.OutboxKindNotice})
		if len(sent) != 1 || sent[0] != ordinary || directAttempt.Load() != 0 || resolutionAttempt.Load() != 1 {
			t.Fatalf("the later architect notice must publish once while the original direct attempt remains unresolved: sent %v, direct %d, resolved %d",
				sent, directAttempt.Load(), resolutionAttempt.Load())
		}
		if err := st.Pool().QueryRow(ctx, `select count(*), coalesce(max(last_error), '') from outbox where issue=$1 and kind=$2`,
			custodyTestIssue, record.OutboxKindGitHubReviewNotice).Scan(&pending, &lastError); err != nil || pending != 1 || lastError != notify.ErrReviewSendUncertain.Error() {
			t.Fatalf("the original unresolved review must remain pending after the ordinary notice: %d rows, %q, %v", pending, lastError, err)
		}
		return
	}
	if schedule == "finished-tree" {
		var after int
		if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
			custodyTestIssue, record.OutboxKindSupervise).Scan(&after); err != nil {
			t.Fatal(err)
		}
		c := stoppedArchitect.Claim()
		if pending != 0 || directAttempt.Load() != 0 || resolutionAttempt.Load() != 0 || fallbackAttempt.Load() != 0 || len(sent) != 0 {
			t.Errorf("the review of a finished tree whose architect stopped left %d pending rows (%q), %d direct attempts, %d resolutions and %d architect sends, recipients %v; want it delivered to nobody",
				pending, lastError, directAttempt.Load(), resolutionAttempt.Load(), fallbackAttempt.Load(), sent)
		}
		if calls := rig.rt.Methods(); after != starts || !slices.Equal(calls, architectCalls) || c.State != supervise.StateQueued || c.Locator != nil {
			t.Errorf("the review revived the stopped architect: supervise rows %d -> %d, runtime calls %v -> %v, architect %s with locator %v",
				starts, after, architectCalls, calls, c.State, c.Locator)
		}
		return
	}
	if pending != 0 {
		t.Errorf("the reviewed issue retains %d review notices after replay: %q", pending, lastError)
	}
	wantResolutions := int32(1)
	if schedule == "" || headMovesAfterPin || holderMovedOnce || architectMoves || schedule == "stopped-producer" || ineligibleHolder || legacyBranch {
		wantResolutions = 0
	}
	if resolutionAttempt.Load() != wantResolutions {
		t.Errorf("%s resolved the original direct key %d times, want %d", schedule, resolutionAttempt.Load(), wantResolutions)
	}
	if wantFallback {
		wantDirect := int32(1)
		switch {
		case pinnedBeforeSend || fallbackLostAnswer || schedule == "stopped-producer" || ineligibleHolder:
			wantDirect = 0
		case holderMovedTwice:
			wantDirect = 2
		}
		if directAttempt.Load() != wantDirect || fallbackAttempt.Load() != 1 {
			t.Errorf("%s left %d direct HTTP attempts and %d architect publications, want %d and 1",
				schedule, directAttempt.Load(), fallbackAttempt.Load(), wantDirect)
		}
	}
	if holderMovedOnce && (directAttempt.Load() != 2 || fallbackAttempt.Load() != 0) {
		t.Errorf("a branch holder that moved once left %d direct attempts and %d architect sends, want 2 and 0", directAttempt.Load(), fallbackAttempt.Load())
	}
	if architectMoves && (directAttempt.Load() != 0 || fallbackAttempt.Load() != 2 || !slices.Equal(architectTargets, []string{"ses-replacement-architect"})) {
		t.Errorf("an architect that moved once left %d direct attempts and %d architect sends, stored for %v; want 0, 2 and the replacement alone",
			directAttempt.Load(), fallbackAttempt.Load(), architectTargets)
	}
	if architectLostThenMoved && !slices.Equal(architectTargets, []string{"ses-architect"}) {
		t.Errorf("an architect send stored before its answer was lost and its holder moved was stored for %v, want the first architect alone", architectTargets)
	}
	if legacyBranch && (directAttempt.Load() != 1 || fallbackAttempt.Load() != 0) {
		t.Errorf("a launch bound before branches were recorded left %d direct attempts and %d architect sends, want 1 and 0", directAttempt.Load(), fallbackAttempt.Load())
	}
	if schedule == "stopped-producer" {
		if c, calls := producer.Claim(), rig.rt.Methods(); c.State != supervise.StateQueued || c.Locator != nil || !slices.Equal(calls, producerCalls) {
			t.Errorf("the review revived the stopped producer: %s with locator %v, runtime calls %v -> %v", c.State, c.Locator, producerCalls, calls)
		}
	}
	if schedule == "lost-answer" && (directAttempt.Load() != 1 || fallbackAttempt.Load() != 0) {
		t.Errorf("lost direct answer left %d direct attempts and %d architect publications, want 1 and 0", directAttempt.Load(), fallbackAttempt.Load())
	}
	if headMovesAfterPin && (directAttempt.Load() != 1 || fallbackAttempt.Load() != 0) {
		t.Errorf("the first send after a new head made %d direct attempts and %d architect publications, want 1 and 0", directAttempt.Load(), fallbackAttempt.Load())
	}
	if predecessorListener && (directAttempt.Load() != 1 || fallbackAttempt.Load() != 0) {
		t.Errorf("after listener upgrade the pinned review made %d direct attempts and %d architect publications, want 1 and 0", directAttempt.Load(), fallbackAttempt.Load())
	}
	if len(sent) != 1 {
		t.Fatalf("review %s reached %d recipients after two deliveries, want one (%v)", state, len(sent), sent)
	}
	for _, part := range []string{author, state, head, current, at, text, "acme/widgets#7"} {
		if !strings.Contains(sent[0], part) {
			t.Errorf("the notice lacks %q: %s", part, sent[0])
		}
	}
	if wantStale := stale || headMovesAfterPin; strings.Contains(sent[0], "superseded") != wantStale {
		t.Errorf("notice about superseded head = %t, want %t: %s", strings.Contains(sent[0], "superseded"), wantStale, sent[0])
	}
	recipient := "session." + session
	if fallbackAttempt.Load() != 0 {
		recipient = notify.RoleTopicPrefix + string(architect)
	}
	t.Logf("source %s, recipient %s, direct HTTP attempts %d, direct resolutions %d, architect publications %d\n%s",
		source, recipient, directAttempt.Load(), resolutionAttempt.Load(), fallbackAttempt.Load(), sent[0])
}

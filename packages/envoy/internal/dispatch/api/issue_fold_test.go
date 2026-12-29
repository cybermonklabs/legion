package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func newFoldParentAtTesting(t *testing.T, rig *legionStatusRig, session string) string {
	t.Helper()
	parent := rig.issue(t, []string{"legion"}, "", "triage")
	rig.publishRoles(t, parent, architectOf(session))
	architect := rig.provenSession(t, session)
	requireTaken(t, "the parent issue's architect sets Testing", architect.send(t, http.MethodPatch,
		"/api/v1/issues/"+parent, map[string]any{"status": "testing"}), http.StatusOK)
	return parent
}

func TestTheCurrentParentCanCancelAVerifyingChildByFoldingIt(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := childStatusRigOn(t, resultsGitHubOptions(t, map[string]bool{closeRepo: true}, nil, "main", func(base, head string) (int, string) {
				if base == "main" && head == mergeCommit {
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			}))
			setDefaultRepository(t, rig.handler, brokerTestProject, closeRepo)
			const formerArchitect = "ses-former-parent-architect"
			previous := newFoldParentAtTesting(t, rig, formerArchitect)
			parent := newFoldParentAtTesting(t, rig, childStatusArchitect)
			child := rig.issue(t, nil, previous, "testing")
			carrier := rig.issue(t, nil, "", "in_progress")
			const childArchitect = "ses-owns-the-child-not-its-parent"
			path := "/api/" + version + "/issues/" + child
			requireTaken(t, "a person moves the child from its former parent",
				rig.asPerson(t, http.MethodPatch, path, map[string]any{"parent": parent}), http.StatusOK)
			rig.publishRoles(t, child, architectOf(childArchitect))
			proof := closeRig{routeTour: &routeTour{handler: rig.handler, database: rig.database, served: rig.served}, issue: child}
			checks := []string{"remaining-check", "independent-check"}
			proof.approveVerification(t, checkStatesBlock(checks[0], ciCheckOrdinary, "The first command exits successfully.")+
				"\n"+checkStatesBlock(checks[1], ciCheckOrdinary, "The independent command exits successfully."))
			proof.protectedMerge(t, 71)
			for _, check := range checks {
				proof.passStands(t, check, model.PassStandsNo)
			}
			const reason = "The receiving issue now carries the unfinished checks."
			originalSeq := issueLastSeq(t, rig.database, child)
			fold := map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": originalSeq}
			owner := rig.provenSession(t, childStatusArchitect)
			former := rig.provenSession(t, formerArchitect)
			lookalike := rig.bearer("agent-token", map[string]any{"kind": "session", "id": childStatusArchitect})
			keys := []string{previous, parent, child, carrier}
			before := childStatusSnapshotOf(t, rig, keys...)
			requireChildStatusRefusal(t, former.send(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusRefusal(t, rig.provenSession(t, childArchitect).send(t, http.MethodPatch, path, fold),
				"STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusRefusal(t, lookalike(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusRefusal(t, owner.send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
				"STATUS_WRITE_NOT_PERMITTED", "")
			for _, invalid := range []map[string]any{
				{"status": "done", "folded_into": carrier, "fold_reason": "   ", "expected_sequence": originalSeq},
				{"status": "done", "folded_into": child, "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": "BRK-99999", "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "testing", "folded_into": carrier, "fold_reason": reason, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason, "parent": previous, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason, "labels": []string{"legion"}, "expected_sequence": originalSeq},
				{"status": "done", "folded_into": carrier, "fold_reason": reason},
			} {
				response := owner.send(t, http.MethodPatch, path, invalid)
				if response.Code != http.StatusBadRequest {
					t.Errorf("invalid fold %v answered %d %s, want 400", invalid, response.Code, response.Body)
				}
			}
			requireChildStatusUnchanged(t, rig, before, keys...)

			requireTaken(t, "the current parent's proven architect cancels by folding",
				owner.send(t, http.MethodPatch, path, fold), http.StatusOK)
			read := ruleRig{database: rig.database}
			read.requireIssue(t, child, "done", parent)
			read.requireIssue(t, parent, "testing", "")
			read.requireIssue(t, carrier, "in_progress", "")
			closeSeq := issueLastSeq(t, rig.database, child)
			payload := newestEventPayload[map[string]any](t, rig.database, "issue.closed", child)
			mark, ok := payload["close"].(map[string]any)
			if !ok || mark["disposition"] != "cancelled" || mark["folded_into"] != carrier || mark["reason"] != reason {
				t.Fatalf("close event at %d has mark %v, want cancelled into %s with %q", closeSeq, mark, carrier, reason)
			}
			if mark["expected_sequence"] != float64(originalSeq) {
				t.Fatalf("close event stores request sequence %v, want %d", mark["expected_sequence"], originalSeq)
			}
			requestID, present := mark["request_id"]
			actor, ok := mark["actor"].(map[string]any)
			if !present || requestID != nil || !ok || actor["kind"] != "session" || actor["id"] != childStatusArchitect || actor["proven"] != true {
				t.Fatalf("close event at %d has mark %v, want an explicit null request_id and the proven current parent's session", closeSeq, mark)
			}

			requireTaken(t, "a later board move leaves the cancellation record current",
				rig.asPerson(t, http.MethodPatch, path, map[string]any{"rank": map[string]any{"before": previous}}), http.StatusOK)
			if seq := issueLastSeq(t, rig.database, child); seq <= closeSeq {
				t.Fatalf("the later board move did not advance the sequence: %d <= %d", seq, closeSeq)
			}
			rig.publishRoles(t, parent)
			afterMove := childStatusSnapshotOf(t, rig, keys...)
			requireTaken(t, "retry returns the committed fold after the parent architect releases its role",
				owner.send(t, http.MethodPatch, path, fold), http.StatusOK)
			requireChildStatusUnchanged(t, rig, afterMove, keys...)
			changed := owner.send(t, http.MethodPatch, path,
				map[string]any{"status": "done", "folded_into": carrier, "fold_reason": "A different reason.", "expected_sequence": originalSeq})
			if changed.Code != http.StatusConflict {
				t.Errorf("retry with a different reason answered %d %s, want 409", changed.Code, changed.Body)
			}
			requireChildStatusUnchanged(t, rig, afterMove, keys...)
			state := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
			requireTaken(t, "read back the committed disposition", state, http.StatusOK)
			answer := decodeBody[map[string]any](t, state)
			if answer["disposition"] != "cancelled" || answer["folded_into"] != carrier || answer["reason"] != reason || answer["close_sequence"] != float64(closeSeq) {
				t.Fatalf("close read is %+v, want cancellation into %s with reason %q at %d", answer, carrier, reason, closeSeq)
			}
			setChildStatusAsPerson(t, rig, child, "testing")
			reopened := childStatusSnapshotOf(t, rig, keys...)
			retry := owner.send(t, http.MethodPatch, path, fold)
			if refusal := decodeBody[refusalAnswer](t, retry); retry.Code != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" {
				t.Fatalf("the delayed retry after reopening answered %d %s, want 409 ISSUE_CHANGED", retry.Code, retry.Body)
			}
			originalFold := map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": originalSeq}
			fold["expected_sequence"] = issueLastSeq(t, rig.database, child)
			requireChildStatusRefusal(t, owner.send(t, http.MethodPatch, path, fold), "STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusUnchanged(t, rig, reopened, keys...)

			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			holder := rig.provenSession(t, childArchitect)
			claimMethod := http.MethodPost
			if version == "v2" {
				claimMethod = http.MethodPut
			}
			claimed := holder.send(t, claimMethod, path+"/claim", map[string]any{})
			requireTaken(t, "the child has a working session's claim while verifying", claimed, http.StatusOK)
			if issue := decodeBody[model.Issue](t, claimed); issue.Status != "testing" ||
				issue.Claim == nil || issue.Claim.Actor.ID != childArchitect {
				t.Fatalf("before plain done the child is %+v, want testing with the child session's claim", issue)
			}
			fold["expected_sequence"] = issueLastSeq(t, rig.database, child)
			withClaim := childStatusSnapshotOf(t, rig, keys...)
			requireChildStatusRefusal(t, owner.send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
				"STATUS_WRITE_NOT_PERMITTED", "")
			requireChildStatusUnchanged(t, rig, withClaim, keys...)
			folded := owner.send(t, http.MethodPatch, path, fold)
			requireTaken(t, "the same architect folds the reopened child with its new sequence", folded, http.StatusOK)
			if issue := decodeBody[model.Issue](t, folded); issue.Status != "done" || issue.Claim != nil {
				t.Fatalf("after the fold the child is %+v, want done with the claim released", issue)
			}
			claims := claimEvents(t, rig.handler, child)
			if len(claims) != 2 || claims[0].Type != "issue.claimed" || claims[1].Type != "issue.released" ||
				claims[1].Payload["reason"] != "closed" {
				t.Fatalf("fold claim events = %+v, want a claim and exactly one release for the close", claims)
			}
			if got := releasedHolder(t, rig.handler, child); got != childArchitect {
				t.Fatalf("fold released %q, want the child's claim held by %q", got, childArchitect)
			}
			refoldClose := rig.asPerson(t, http.MethodGet, "/api/v2/issues/"+child+"/close", nil)
			requireTaken(t, "read the second committed close", refoldClose, http.StatusOK)
			refold := decodeBody[issueCloseState](t, refoldClose)
			if refold.CloseSequence <= int64(closeSeq) || refold.CloseSequence >= refold.Revision ||
				proof.events(t, "issue.closed") != 2 || proof.closeRecords(t) != 0 {
				t.Fatalf("second fold receipt %+v, want one newer cancellation before the claim release and no verified close request", refold)
			}
			rig.publishRoles(t, parent)
			refolded := childStatusSnapshotOf(t, rig, keys...)
			stale := owner.send(t, http.MethodPatch, path, originalFold)
			if refusal := decodeBody[refusalAnswer](t, stale); stale.Code != http.StatusConflict || refusal.Code != "ISSUE_CHANGED" {
				t.Errorf("the original request after reopening and identical refold returned %d %s, want 409 ISSUE_CHANGED", stale.Code, stale.Body)
			}
			requireTaken(t, "the exact retry of the second fold still reads the committed close after the role ends",
				owner.send(t, http.MethodPatch, path, fold), http.StatusOK)
			requireChildStatusUnchanged(t, rig, refolded, keys...)
			for _, check := range checks {
				proof.passStands(t, check, model.PassStandsNo)
			}
		})
	}
}

func TestAFoldLetsTheDaemonCloseTheVerifyingChildsGrant(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := newFoldParentAtTesting(t, rig, childStatusArchitect)
	child := rig.issue(t, nil, parent, "testing")
	owner := rig.provenSession(t, childStatusArchitect)
	daemon := rig.credential(t, legionDaemonToken)
	path := "/api/v2/issues/" + child
	requireTaken(t, "register a plan for the verifying child",
		daemon.send(t, http.MethodPut, path+"/plans/"+uuid.NewString(),
			map[string]any{"source": "default", "generation": 1, "tasks": []any{closeTask("work", nil)}}), http.StatusOK)

	read := func() (*workflowstore.TaskWorkflow, *workflowstore.TaskSlot) {
		t.Helper()
		workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, child)
		if err != nil {
			t.Fatal(err)
		}
		slot, _ := workflow.MatchTask("work")
		if slot == nil {
			t.Fatal("the child has no selected work slot")
		}
		return workflow, slot
	}
	_, slot := read()
	team := uuid.NewString()
	take := daemon.send(t, http.MethodPost, path+"/tasks/work/take", takeTaskBody(team, uuid.NewString(), slot.ReadinessRevision))
	requireTaken(t, "take a native grant while the child is verifying", take, http.StatusOK)
	grant := decodeBody[workflowstore.TaskGrant](t, take)
	assertGrant := func(open, released bool) {
		t.Helper()
		workflow, slot := read()
		attempt := workflow.Attempt(grant.Attempt)
		if workflow.Open != open || slot.Attempt != grant.Attempt || slot.TeamRun != team ||
			(slot.ClosedAt != nil) != released || attempt == nil || attempt.Report != nil || attempt.PassStands {
			t.Fatalf("open %t, grant %+v, attempt %+v, want open=%t and the same grant with released=%t and no pass",
				workflow.Open, slot, attempt, open, released)
		}
	}
	assertGrant(true, false)
	sequence := issueLastSeq(t, rig.database, child)
	requireChildStatusRefusal(t, owner.send(t, http.MethodPatch, path, map[string]any{"status": "done"}),
		"STATUS_WRITE_NOT_PERMITTED", "")
	assertGrant(true, false)
	if current := issueLastSeq(t, rig.database, child); current != sequence {
		t.Fatalf("the refused plain done advanced the child from %d to %d", sequence, current)
	}

	requireTaken(t, "fold the verifying child with its grant still held", owner.send(t, http.MethodPatch, path, map[string]any{
		"status": "done", "folded_into": parent, "fold_reason": "The parent will finish verification.", "expected_sequence": sequence,
	}), http.StatusOK)
	assertGrant(false, false)
	release := daemon.send(t, http.MethodPost, path+"/tasks/work/release/close", map[string]any{"team_run": team, "attempt": grant.Attempt})
	requireTaken(t, "the daemon closes the folded child's exact grant", release, http.StatusOK)
	receipt := decodeBody[workflowstore.TaskRelease](t, release)
	if receipt.Task != grant.Task || receipt.ClosedAt == nil ||
		receipt.ReleaseID == "" || receipt.Launches == nil || len(receipt.Launches) != 0 {
		t.Fatalf("release = %+v, want a closed grant with no confirmed launches", receipt)
	}
	assertGrant(false, true)

	requireTaken(t, "a person reopens the folded child", rig.asPerson(t, http.MethodPatch, path,
		map[string]any{"status": "testing"}), http.StatusOK)
	requireTaken(t, "open the released task after accounting for its launches", daemon.send(t, http.MethodPost,
		path+"/tasks/work/release/open", map[string]any{"team_run": team, "release_id": receipt.ReleaseID, "ended": []any{}}),
		http.StatusOK)
	_, ready := read()
	retaken := daemon.send(t, http.MethodPost, path+"/tasks/work/take", takeTaskBody(team, uuid.NewString(), ready.ReadinessRevision))
	requireTaken(t, "the same team takes a new attempt", retaken, http.StatusOK)
	replacement := decodeBody[workflowstore.TaskGrant](t, retaken)
	if replacement.Attempt == "" || replacement.Attempt == grant.Attempt || replacement.TeamRun != team {
		t.Fatalf("replacement grant = %+v, want a new attempt on the original team", replacement)
	}
	beforeRelease := childStatusSnapshotOf(t, rig, child)
	stale := daemon.send(t, http.MethodPost, path+"/tasks/work/release/close",
		map[string]any{"team_run": team, "attempt": grant.Attempt})
	if refusal := decodeBody[refusalAnswer](t, stale); stale.Code != http.StatusConflict || refusal.Code != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the old grant's release returned %d %s, want 409 RUN_REPORT_CONFLICT", stale.Code, stale.Body)
	}
	requireChildStatusUnchanged(t, rig, beforeRelease, child)
	workflow, current := read()
	attempt := workflow.Attempt(replacement.Attempt)
	if !workflow.Open || current.Attempt != replacement.Attempt || current.TeamRun != team || current.ClosedAt != nil ||
		attempt == nil || attempt.Report != nil || attempt.PassStands {
		t.Fatalf("stale release left the replacement grant %+v and attempt %+v, want open without a report or pass", current, attempt)
	}
}

func TestAFoldKeepsTheCloseVisibleWhenTheReceivingProjectIsHidden(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := newFoldParentAtTesting(t, rig, childStatusArchitect)
	child := rig.issue(t, nil, parent, "testing")
	owner := rig.provenSession(t, childStatusArchitect)
	const project = "FOLD"
	requireTaken(t, "create a visible receiving project", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": "Receiving work"}), http.StatusCreated)
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Receiving work"})
	requireTaken(t, "create a receiving issue", created, http.StatusCreated)
	carrier := decodeBody[model.Issue](t, created).Key
	if carrier == "" {
		t.Fatal("the receiving issue has no key")
	}
	readPath := "/api/v2/issues/" + child + "/close"
	const reason = "Keep the remaining verification in the receiving project."
	expected := issueLastSeq(t, rig.database, child)
	requireTaken(t, "the parent architect folds into a readable issue in another project",
		owner.send(t, http.MethodPatch, "/api/v2/issues/"+child,
			map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": expected}), http.StatusOK)
	seq := issueLastSeq(t, rig.database, child)
	assertRead := func(body map[string]any, sees bool) {
		t.Helper()
		if body["disposition"] != "cancelled" {
			t.Fatalf("read lost the cancellation: %+v", body)
		}
		if sees {
			if body["folded_into"] != carrier || body["reason"] != reason {
				t.Fatalf("read lost the authorized target or reason: %+v", body)
			}
		} else if _, target := body["folded_into"]; target || body["reason"] != nil {
			t.Fatalf("read disclosed the hidden target or reason: %+v", body)
		}
	}
	visible := owner.send(t, http.MethodGet, readPath, nil)
	requireTaken(t, "the proven architect can read the full receipt before the target is private", visible, http.StatusOK)
	assertRead(decodeBody[map[string]any](t, visible), true)

	seedExec(t, rig.database, "make the receiving project private", `update projects set visibility = 'private' where key = $1`, project)
	if got := owner.send(t, http.MethodGet, "/api/v2/issues/"+carrier, nil); got.Code == http.StatusOK {
		t.Fatalf("the source-project credential can still read the receiving issue: %s", got.Body)
	}
	closeRead := owner.send(t, http.MethodGet, readPath, nil)
	requireTaken(t, "the source-project credential can still read the close", closeRead, http.StatusOK)
	body := decodeBody[map[string]any](t, closeRead)
	assertRead(body, false)
	if body["close_sequence"] != float64(seq) {
		t.Fatalf("read lost the close sequence: %+v", body)
	}
	personRead := rig.asPerson(t, http.MethodGet, readPath, nil)
	requireTaken(t, "the project owner reads the full receipt", personRead, http.StatusOK)
	assertRead(decodeBody[map[string]any](t, personRead), true)

	for _, version := range []string{"v1", "v2"} {
		path := fmt.Sprintf("/api/%s/issues/%s/events?after=%d", version, child, seq-1)
		eventRead := owner.send(t, http.MethodGet, path, nil)
		requireTaken(t, "the source-project credential reads the close event", eventRead, http.StatusOK)
		if !strings.Contains(eventRead.Body.String(), `"cancelled"`) ||
			!strings.Contains(eventRead.Body.String(), fmt.Sprintf(`"expected_sequence":%d`, expected)) ||
			strings.Contains(eventRead.Body.String(), carrier) || strings.Contains(eventRead.Body.String(), reason) {
			t.Fatalf("%s event did not retain public cancellation while hiding the target and reason: %s", version, eventRead.Body)
		}
	}
	otherChild := rig.issue(t, nil, parent, "testing")
	before := childStatusSnapshotOf(t, rig, otherChild)
	denied := owner.send(t, http.MethodPatch, "/api/v2/issues/"+otherChild,
		map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": issueLastSeq(t, rig.database, otherChild)})
	if denied.Code != http.StatusBadRequest {
		t.Fatalf("unreadable fold target answered %d %s, want 400", denied.Code, denied.Body)
	}
	requireChildStatusUnchanged(t, rig, before, otherChild)
}

func TestAFoldAnswersAHiddenTargetLikeAnAbsentOne(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := newFoldParentAtTesting(t, rig, childStatusArchitect)
	child := rig.issue(t, nil, parent, "testing")
	const project = "FOLD"
	requireTaken(t, "create the receiving project", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": "Receiving work"}), http.StatusCreated)
	hidden := rig.issueIn(t, project, "", "")
	descendant := rig.issueIn(t, project, child, "in_progress")
	blocker := rig.issueIn(t, project, "", "in_progress")
	requireTaken(t, "block the child on a receiving issue", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
		map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	absent := nextIssueKey(t, rig.database, project)
	for _, test := range []struct {
		name, target, held string
		appears, admission bool
	}{
		{name: "hidden", target: hidden, held: hidden},
		{name: "hidden until the fold holds its locks", target: hidden, held: hidden, appears: true},
		{name: "absent", target: absent, held: absent},
		{name: "hidden open descendant", target: descendant, held: descendant},
		{name: "hidden blocker of a checked admission", target: blocker, held: blocker, admission: true},
		{name: "absent beside a locked open descendant", target: absent, held: descendant},
		{name: "absent beside a locked blocker of a checked admission", target: absent, held: blocker, admission: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			seedExec(t, rig.database, "make the receiving project private", `update projects set visibility = 'private' where key = $1`, project)
			served, handler, pid := oneConnectionServerOn(t, rig.served.deps, rig.database.Pool.Config())
			if test.appears {
				served.afterIssueLoad = func(context.Context, string) {
					if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = $1`, project); err != nil {
						t.Errorf("make the receiving project public: %v", err)
					}
				}
			}
			caller := newBrokerCaller(t)
			answer := liveNamedToken(caller.jkt)
			answer.Session = childStatusArchitect
			token := "token." + caller.jkt
			rig.broker.Says(token, answer)
			fold := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, token, map[string]any{
				"status": "done", "folded_into": test.target, "fold_reason": "The other issue holds the work.",
				"expected_sequence": issueLastSeq(t, rig.database, child), "check_admission": test.admission,
			})
			hold := holdKeyOwner(t, rig.database, test.held)
			defer hold.Release()
			refused := answeredAtOnce(t, hold, handler, pid, fold, "a fold into "+test.target)
			status, code, want := http.StatusBadRequest, "INVALID_ISSUE", "fold target "+test.target+" not found"
			if test.admission {
				status, code, want = http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", "can check admission for a slot"
			}
			requireRefused(t, refused, status, code)
			if !strings.Contains(refused.Body.String(), want) {
				t.Errorf("the refusal is %s, want %q", refused.Body, want)
			}
		})
	}
}

func TestAFoldRefusesATargetCreatedAfterItsFirstRead(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := newFoldParentAtTesting(t, rig, childStatusArchitect)
	child := rig.issue(t, nil, parent, "testing")
	unborn := nextIssueKey(t, rig.database, brokerTestProject)
	served, handler, _ := oneConnectionServerOn(t, rig.served.deps, rig.database.Pool.Config())
	served.afterIssueLoad = func(context.Context, string) {
		created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": brokerTestProject, "title": "Receiving work", "force": true})
		if key := decodeBody[model.Issue](t, created).Key; key != unborn {
			t.Errorf("the project's next issue is %q (%d %s), want %s", key, created.Code, created.Body, unborn)
		}
	}
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Session = childStatusArchitect
	token := "token." + caller.jkt
	rig.broker.Says(token, answer)
	fold := caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+child, token, map[string]any{
		"status": "done", "folded_into": unborn, "fold_reason": "The other issue holds the work.",
		"expected_sequence": issueLastSeq(t, rig.database, child),
	})
	requireRefused(t, <-startResultRequest(handler, fold), http.StatusBadRequest, "INVALID_ISSUE")
}

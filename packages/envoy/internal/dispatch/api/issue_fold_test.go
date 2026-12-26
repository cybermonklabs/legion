package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
			previous := rig.issue(t, []string{"legion"}, "", "testing")
			parent := rig.issue(t, []string{"legion"}, "", "testing")
			child := rig.issue(t, nil, previous, "testing")
			carrier := rig.issue(t, nil, "", "in_progress")
			const formerArchitect = "ses-former-parent-architect"
			const childArchitect = "ses-owns-the-child-not-its-parent"
			rig.publishRoles(t, previous, architectOf(formerArchitect))
			rig.publishRoles(t, parent, architectOf(childStatusArchitect))
			path := "/api/" + version + "/issues/" + child
			requireTaken(t, "a person moves the child from its former parent",
				rig.asPerson(t, http.MethodPatch, path, map[string]any{"parent": parent}), http.StatusOK)
			rig.publishRoles(t, child, architectOf(childArchitect))
			proof := closeRig{routeTour: &routeTour{handler: rig.handler, database: rig.database}, issue: child}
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
			requireTaken(t, "the same architect folds the reopened child with its new sequence",
				owner.send(t, http.MethodPatch, path, fold), http.StatusOK)
			refoldSeq := issueLastSeq(t, rig.database, child)
			if refoldSeq <= closeSeq {
				t.Fatalf("the second fold did not advance the close sequence: %d <= %d", refoldSeq, closeSeq)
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

func TestAFoldKeepsTheCloseVisibleWhenTheReceivingProjectIsHidden(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := rig.issue(t, []string{"legion"}, "", "testing")
	child := rig.issue(t, nil, parent, "testing")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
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
	requireTaken(t, "the parent architect folds into a readable issue in another project",
		owner.send(t, http.MethodPatch, "/api/v2/issues/"+child,
			map[string]any{"status": "done", "folded_into": carrier, "fold_reason": reason, "expected_sequence": issueLastSeq(t, rig.database, child)}), http.StatusOK)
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

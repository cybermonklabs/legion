package api

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Every response body of the Dispatch HTTP API is a named Go type, so an OpenAPI document can be
// reflected out of the route table (INFRA-1406). Many of those types replaced a map literal, and
// encoding/json marshals a map with its keys sorted and a struct in field declaration order: a
// type whose fields are not in the map keys' sorted order would move bytes on the wire. Each row
// below marshals the named type beside the literal the handler wrote before it was named, and
// the two byte slices must be identical; a later reordering of a field fails the row.
func TestResponseShapes(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	artifact := model.Artifact{ID: "art-1", Project: "TEST", Slug: "spec", Name: "Spec", Kind: "doc"}
	version := model.Version{Number: 7, Named: true, Summary: new("a named version"), CreatedAt: at}
	// The results read's check carries what it compared with, whether a pass of it stands, and
	// on each result where that result's commit stands, whether the check's words moved and the
	// retraction standing against it, so the row below marshals the whole of that surface.
	moved := false
	readResult := displaymodel.CheckResult{
		ID: "res-1", IssueKey: "TEST-1", CheckBlockID: "b-1", Verdict: "pass",
		CommitStands:    &model.ResultCommitStands{Answer: model.CommitAtBasis},
		CheckWordsMoved: &moved,
		Retracted:       &model.CheckResultRetracted{Reason: "The run was wrong.", CreatedAt: at},
	}
	checks := []displaymodel.CheckBlock{{
		BlockID: "b-1", Ref: "check-1", IssueKey: "TEST-1", Text: "go build",
		Results:      []displaymodel.CheckResult{readResult},
		ComparedWith: []model.CheckBasis{{Kind: model.CheckBasisBranch, Branch: "main"}},
		PassStands:   displaymodel.CheckPassStands{Answer: model.PassStandsYes, Roles: []string{"implementer"}},
	}}
	result := displaymodel.CheckResult{ID: "res-1", IssueKey: "TEST-1", CheckBlockID: "b-1", Verdict: "pass"}
	ask := model.Ask{ID: "ask-1", Question: "Approve?"}
	comment := model.Comment{ID: "com-1", Body: "a comment"}
	replies := []model.Comment{{ID: "com-2", Body: "a reply"}}
	followers := []model.AskFollower{{SessionID: "s-1", Since: at}}
	edits := []model.AskEdit{{Previous: model.AskEditPrevious{Question: "Approve it?"}, At: "2026-03-04T05:06:07Z"}}
	answers := []model.AskAnswer{{ID: "ans-1", User: "alice", Selected: []string{"yes"}, At: at}}
	reach := askReach{Claimant: new("alice"), Route: new("implementing")}
	// A read of an ask, a comment or a thread answers the shaped row in front of the stored one,
	// which carries the tree of each of its texts for a caller that sent `Dispatch-Trees: 1`
	// (display_trees.go). Those are the rows the handlers write, so they are the rows these
	// shapes hold: every tree field is omitempty, so a row with no tree in it marshals to the
	// bytes the route wrote before the trees existed.
	shapedAskRow := shapedAsk{Ask: ask}
	shapedReplies := []shapedComment{{Comment: replies[0]}}
	shapedEdits := []askEditRead{{AskEdit: edits[0], Previous: askEditPreviousRead{AskEditPrevious: edits[0].Previous}}}
	shapedAnswers := []displaymodel.AskAnswerWithTree{{AskAnswer: answers[0]}}
	shapedThread := askThread{
		Replies: shapedReplies, Edits: shapedEdits, Answers: shapedAnswers, Followers: followers, askReach: reach,
	}
	approval := model.ArtifactApproval{State: "awaiting", LatestVersion: 7}
	issueState := userIssueState{Pinned: true, LastReadSeq: 11, Dismissed: []string{"d-1"}, Seq: 12}
	agentState := userAgentState{ClearedBefore: new("2026-03-04T05:06:07Z"), ReadThrough: new("2026-03-04T05:06:08Z"), UnreadReplies: 3}
	claim := model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s-1"}, At: at}
	candidates := []model.DuplicateCandidate{{Key: "TEST-2", Title: "A duplicate", Status: "open", SharedTerms: 3}}
	mismatches := []model.EditPreconditionMismatch{{Scope: "block", BlockID: "b-1", Expected: "t-1", Current: new("t-2")}}
	currentBlocks := []model.EditBlockPrecondition{{ID: "b-1", Token: "t-2"}}
	targets := []pmdoc.Candidate{{Range: pmdoc.Range{From: 3, To: 9}, Context: "the quick brown fox"}}
	prefixed := []refs.Candidate{{Kind: "comment", ID: "com-1", Ref: "dispatch://TEST-1/comment/com-1", IssueKey: "TEST-1", FirstLine: "a comment"}}
	participants := []model.Actor{{Kind: "session", ID: "s-2"}}
	lost := []int{1, 4}
	suggestion := "com-3"
	routes := []routeIndexEntry{{Method: "GET", Path: "/api/v1", Auth: "none", Description: "the route index"}}
	users := []dispatchUser{{Login: "alice"}}
	scopes := []string{"person", "approve"}

	// approvalRequestResponseBefore is POST /api/v1/artifacts/{id}/approval-requests's own
	// handler struct, kept here as the field order the named type must marshal in.
	type approvalRequestResponseBefore struct {
		Ask            *shapedAsk                            `json:"ask"`
		ArtifactID     string                                `json:"artifact_id"`
		Version        int                                   `json:"version"`
		Approval       displaymodel.ArtifactApprovalWithTree `json:"approval"`
		Coverage       []string                              `json:"coverage"`
		CoverageUnread bool                                  `json:"coverage_unread,omitempty"`
	}

	for _, shape := range []struct {
		// name is the Go type the row proves, as the failure names it.
		name string
		// named is a value of that type, every field distinctive.
		named any
		// before is the literal the handler wrote before the type was declared.
		before any
	}{
		{
			name:   "routeIndex",
			named:  routeIndex{Docs: routeIndexDocs, Routes: routes},
			before: map[string]any{"routes": routes, "docs": routeIndexDocs},
		},
		{
			name:   "artifactUploadResponse",
			named:  artifactUploadResponse{Artifact: artifact, Version: version},
			before: map[string]any{"artifact": artifact, "version": version},
		},
		{
			name:   "listUsersResponse",
			named:  listUsersResponse{Users: users},
			before: map[string]any{"users": users},
		},
		{
			name:   "issueRefResolved",
			named:  issueRefResolved{Key: "TEST-1"},
			before: map[string]string{"key": "TEST-1"},
		},
		{
			name:  "issueCheckResults",
			named: issueCheckResults{Checks: checks, Issue: "TEST-1", VerificationArtifactID: "art-2"},
			before: map[string]any{
				"issue": "TEST-1", "verification_artifact_id": "art-2", "checks": checks,
			},
		},
		{
			name:   "checkResultRecorded",
			named:  checkResultRecorded{Line: "- Check b-1 (before_merge): pass.", Result: result},
			before: map[string]any{"result": result, "line": "- Check b-1 (before_merge): pass."},
		},
		{
			// unsettled is a member of the text read, false for a text a version holds; delete_count
			// is one too, the document's count of deletes, 0 for one never deleted.
			name:   "artifactText",
			named:  artifactText{Asks: []displaymodel.TextAskWithTrees{}, DeleteCount: new(int64(2)), Markdown: "# Spec", Token: "tok-1", Version: new(7)},
			before: map[string]any{"asks": []model.TextAsk{}, "delete_count": int64(2), "markdown": "# Spec", "version": new(7), "token": "tok-1", "unsettled": false},
		},
		{
			name: "editArtifactResponse",
			named: editArtifactResponse{
				Applied:      2,
				Changed:      true,
				LostOps:      lost,
				Token:        "tok-1",
				UnchangedOps: []int{3},
				Version:      &version,
				Written:      "The paragraph the edit wrote.",
			},
			before: map[string]any{
				"applied":       2,
				"version":       &version,
				"changed":       true,
				"unchanged_ops": []int{3},
				"lost_ops":      lost,
				"token":         "tok-1",
				"written":       "The paragraph the edit wrote.",
			},
		},
		{
			name:   "userState",
			named:  userState{"TEST-1": issueState, "TEST-2": issueState},
			before: map[string]userIssueState{"TEST-1": issueState, "TEST-2": issueState},
		},
		{
			name:   "userAgentStates",
			named:  userAgentStates{"s-1": agentState, "s-2": agentState},
			before: map[string]userAgentState{"s-1": agentState, "s-2": agentState},
		},
		{
			name:  "askRead",
			named: askRead{Ask: shapedAskRow, askThread: shapedThread},
			before: struct {
				Ask shapedAsk `json:"ask"`
				askThread
			}{Ask: shapedAskRow, askThread: shapedThread},
		},
		{
			name:  "askFollowersRead",
			named: askFollowersRead{Followers: followers},
			before: struct {
				Followers []model.AskFollower `json:"followers"`
			}{Followers: followers},
		},
		{
			name:  "commentRead",
			named: commentRead{Comment: shapedComment{Comment: comment}, Replies: shapedReplies},
			before: struct {
				Comment shapedComment   `json:"comment"`
				Replies []shapedComment `json:"replies"`
			}{Comment: shapedComment{Comment: comment}, Replies: shapedReplies},
		},
		{
			name:  "artifactVersionText",
			named: artifactVersionText{Markdown: "# Spec", Version: version},
			before: struct {
				Markdown string `json:"markdown"`
				model.Version
			}{Markdown: "# Spec", Version: version},
		},
		{
			name:  "ApprovalGateLine (primary document alone)",
			named: displaymodel.ApprovalGateLine{ArtifactID: &artifact.ID, Approval: &displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval}},
			before: struct {
				ArtifactID string                 `json:"artifact_id"`
				Approval   model.ArtifactApproval `json:"approval"`
			}{ArtifactID: artifact.ID, Approval: approval},
		},
		{
			name:   "ApprovalGateLine (missing Verification document)",
			named:  displaymodel.ApprovalGateLine{Step: model.GatedStepCriteria},
			before: json.RawMessage(`{"step":"criteria","artifact_id":null,"approval":null}`),
		},
		{
			name: "approvalRequestResponse",
			named: approvalRequestResponse{
				Ask: &shapedAskRow, ArtifactID: "art-1", Version: 7,
				Approval:       displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval},
				Coverage:       []string{"a requirement with no check"},
				CoverageUnread: true,
			},
			before: approvalRequestResponseBefore{
				Ask: &shapedAskRow, ArtifactID: "art-1", Version: 7,
				Approval:       displaymodel.ArtifactApprovalWithTree{ArtifactApproval: approval},
				Coverage:       []string{"a requirement with no check"},
				CoverageUnread: true,
			},
		},
		{
			name: "userStateStaleError",
			named: userStateStaleError{
				Code: "STATE_STALE", Error: "user state was updated by another write", State: issueState,
			},
			before: map[string]any{
				"code":  "STATE_STALE",
				"error": "user state was updated by another write",
				"state": issueState,
			},
		},
		{
			name:  "issueClaimedError (ISSUE_CLAIMED)",
			named: issueClaimedError{Claim: &claim, Code: "ISSUE_CLAIMED", Error: "s-1 claimed this issue"},
			before: map[string]any{
				"error": "s-1 claimed this issue", "code": "ISSUE_CLAIMED", "claim": &claim,
			},
		},
		{
			name:  "issueClaimedError (CLAIM_CONTENDED)",
			named: issueClaimedError{Claim: nil, Code: "CLAIM_CONTENDED", Error: "the claim changed twice"},
			before: map[string]any{
				"error": "the claim changed twice", "code": "CLAIM_CONTENDED", "claim": (*model.IssueClaim)(nil),
			},
		},
		{
			name: "issueDuplicateError",
			named: issueDuplicateError{
				Candidates: candidates, Code: "POSSIBLE_DUPLICATE", Error: "possible duplicate of TEST-2: A duplicate",
			},
			before: map[string]any{
				"error":      "possible duplicate of TEST-2: A duplicate",
				"code":       "POSSIBLE_DUPLICATE",
				"candidates": candidates,
			},
		},
		{
			name:   "editPreconditionCurrent",
			named:  editPreconditionCurrent{Blocks: currentBlocks, Document: "tok-1"},
			before: map[string]any{"document": "tok-1", "blocks": currentBlocks},
		},
		{
			name: "editPreconditionError",
			named: editPreconditionError{
				Code:       "PRECONDITION_FAILED",
				Current:    editPreconditionCurrent{Blocks: currentBlocks, Document: "tok-1"},
				Error:      "the document moved under this write",
				Mismatches: mismatches,
			},
			before: map[string]any{
				"error":      "the document moved under this write",
				"code":       "PRECONDITION_FAILED",
				"current":    map[string]any{"document": "tok-1", "blocks": currentBlocks},
				"mismatches": mismatches,
			},
		},
		{
			name:  "ambiguousTargetError",
			named: ambiguousTargetError{Candidates: targets, Code: "TARGET_AMBIGUOUS", Error: "the quote resolves in 2 places"},
			before: map[string]any{
				"error": "the quote resolves in 2 places", "code": "TARGET_AMBIGUOUS", "candidates": targets,
			},
		},
		{
			name:  "ambiguousIDError",
			named: ambiguousIDError{Candidates: prefixed, Code: "ID_AMBIGUOUS", Error: "the id prefix \"c0ffee00\" names 2 items"},
			before: map[string]any{
				"error": "the id prefix \"c0ffee00\" names 2 items", "code": "ID_AMBIGUOUS", "candidates": prefixed,
			},
		},
		{
			name: "editLostError (lost_ops)",
			named: editLostError{
				Code:         "EDIT_LOST_TO_CONCURRENT_CHANGE",
				Error:        "a concurrent change removed this write's text",
				LostOps:      &lost,
				Participants: participants,
			},
			before: map[string]any{
				"error":        "a concurrent change removed this write's text",
				"code":         "EDIT_LOST_TO_CONCURRENT_CHANGE",
				"participants": participants,
				"lost_ops":     lost,
			},
		},
		{
			name: "editLostError (suggestion)",
			named: editLostError{
				Code:         "EDIT_LOST_TO_CONCURRENT_CHANGE",
				Error:        "a concurrent change removed this write's text",
				Participants: participants,
				Suggestion:   &suggestion,
			},
			before: map[string]any{
				"error":        "a concurrent change removed this write's text",
				"code":         "EDIT_LOST_TO_CONCURRENT_CHANGE",
				"participants": participants,
				"suggestion":   suggestion,
			},
		},
		{
			name:   "errorBody",
			named:  errorBody{Code: "NOT_FOUND", Error: "not found"},
			before: map[string]string{"error": "not found", "code": "NOT_FOUND"},
		},
		{
			name:   "whoamiUser",
			named:  whoamiUser{Kind: "user", Login: "alice", Scopes: scopes},
			before: map[string]any{"kind": "user", "login": "alice", "scopes": scopes},
		},
		{
			name: "whoamiAgent",
			named: whoamiAgent{
				Kind:    "agent",
				Owner:   new("alice"),
				Project: new("TEST"),
				Scopes:  scopes,
				Service: new("legion"),
				Session: new("s-1"),
			},
			before: map[string]any{
				"cut":              nil,
				"kind":             "agent",
				"owner":            new("alice"),
				"service":          new("legion"),
				"session":          new("s-1"),
				"project":          new("TEST"),
				"scopes":           scopes,
				"sign_in_required": false,
			},
		},
		{
			name: "whoamiAgent (cut)",
			named: whoamiAgent{
				Cut:     new("2026-11-18T09:30:00.123456Z"),
				Kind:    "agent",
				Owner:   new("alice"),
				Scopes:  []string{"person", "read"},
				Session: new("s-1"),
			},
			before: map[string]any{
				"cut":              new("2026-11-18T09:30:00.123456Z"),
				"kind":             "agent",
				"owner":            new("alice"),
				"service":          nil,
				"session":          new("s-1"),
				"project":          nil,
				"scopes":           []string{"person", "read"},
				"sign_in_required": false,
			},
		},
		{
			name:   "testHookOK",
			named:  testHookOK{OK: true},
			before: map[string]bool{"ok": true},
		},
		{
			name:   "residentRooms",
			named:  residentRooms{Rooms: []string{"art-1", "art-2"}},
			before: map[string][]string{"rooms": {"art-1", "art-2"}},
		},
		{
			name:   "liveWritePauseState",
			named:  liveWritePauseState{Parked: true},
			before: map[string]bool{"parked": true},
		},
		{
			name: "issueComponentsInput",
			named: issueComponentsInput{
				Mode: new("explicit"), IDs: new([]string{"web", "daemon"}), Reason: new("not architectural"),
			},
			before: struct {
				Mode   *string   `json:"mode"`
				IDs    *[]string `json:"ids"`
				Reason *string   `json:"reason"`
			}{
				Mode: new("explicit"), IDs: new([]string{"web", "daemon"}), Reason: new("not architectural"),
			},
		},
	} {
		t.Run(shape.name, func(t *testing.T) {
			named, err := json.Marshal(shape.named)
			if err != nil {
				t.Fatalf("marshal %s: %v", shape.name, err)
			}
			before, err := json.Marshal(shape.before)
			if err != nil {
				t.Fatalf("marshal the literal behind %s: %v", shape.name, err)
			}
			if !bytes.Equal(named, before) {
				t.Fatalf("%s serialises as\n\t%s\nand the literal it replaced as\n\t%s", shape.name, named, before)
			}
		})
	}
}

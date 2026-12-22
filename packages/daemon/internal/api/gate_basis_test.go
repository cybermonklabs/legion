package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The issues of every basis case (dispatch://INFRA-3320, k2): R is the tree root that registers,
// P its Dispatch parent, G P's parent where a case sets one, and S R's sibling under P.
const (
	basisR = "LEGION-208"
	basisP = "LEGION-150"
	basisG = "LEGION-120"
	basisS = "LEGION-160"

	rSpec         = "a2080000-0000-4000-8000-000000000001"
	rVerification = "a2080000-0000-4000-8000-000000000002"
	rDiagram      = "a2080000-0000-4000-8000-000000000004"
	pSpec         = "b1500000-0000-4000-8000-000000000001"
	pVerification = "b1500000-0000-4000-8000-000000000002"
	gSpec         = "c1200000-0000-4000-8000-000000000001"
	sSpec         = "d1600000-0000-4000-8000-000000000001"
)

var (
	basisApprovedAt = time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	basisAlice      = dispatch.Actor{Kind: "user", ID: "alice"}
	basisBob        = dispatch.Actor{Kind: "user", ID: "bob"}
)

// requirementBlocks is a document version's typed blocks as Dispatch's block read lists them: a
// callout, which is no requirement, and a requirement block of each id.
func requirementBlocks(ids ...string) []dispatch.DocumentBlock {
	blocks := []dispatch.DocumentBlock{{ID: "note", Type: "callout", Attributes: map[string]string{}, Text: "A note that is no requirement."}}
	for _, id := range ids {
		blocks = append(blocks, requirementOf(id))
	}
	return blocks
}

// requirementOf is a requirement block of id.
func requirementOf(id string) dispatch.DocumentBlock {
	return dispatch.DocumentBlock{ID: id, Type: dispatch.RequirementBlockType, Attributes: map[string]string{}, Text: "**" + id + ".** A requirement."}
}

// checkBlockOf is a check of the given id serving each reference, or serving nothing when none is
// given.
func checkBlockOf(id string, serves ...string) dispatch.DocumentBlock {
	attributes := map[string]string{"surface": "api"}
	if len(serves) > 0 {
		attributes["serves"] = strings.Join(serves, " ")
	}
	return dispatch.DocumentBlock{ID: id, Type: record.CheckBlockType, Attributes: attributes, Text: "A check."}
}

// p2 is the reference R's one check serves in the world every case starts from.
const p2 = "dispatch://LEGION-150/spec#b-p2"

// pParagraph is a reference to the paragraph of P's primary document by the id Dispatch's tree
// holds for it: Dispatch mints a UUID for every untyped block, and its version read with blocks
// lists no untyped block, so the version register_gate reads lists no paragraph.
const pParagraph = "dispatch://LEGION-150/spec#b-5d0c2a8e-3f61-4b7a-9e24-7c1d8f0b6a39"

// basisReason is a reason of exactly n characters, each past the first ASCII ones taking two bytes,
// so the bound is read in characters and not in bytes.
func basisReason(n int) string {
	prefix := "R's check serves P2; both fresh reviews passed. "
	return prefix + strings.Repeat("é", n-utf8.RuneCountInString(prefix))
}

// basisWorld is the Dispatch every basis case starts from, the one k2's negative control names: P
// carries legion and is in progress; its primary document marks requirement blocks p1 to p3 and
// p:4, whose id a reference percent-encodes, and a person approved its latest version 3; its
// Verification document holds a person's approval of its latest version 2. R, at version 4 of its
// primary document, holds no review and no typed block there, lists a diagram file beside its
// documents, and its Verification document's one check serves P2. G is above nobody until a case
// makes it P's parent, and S, R's sibling under P, marks requirement block s1. seq is R's event
// sequence, which a case sets apart so that each registration that records is its own fact.
func basisWorld(seq int64) statusRecorder {
	p := basisP
	world := statusRecorder{
		issues: map[string]dispatch.Issue{
			basisR: {Key: basisR, LastSeq: seq, Parent: &p, Status: "in_progress", Labels: []string{"legion"},
				PrimaryArtifactID: rSpec, VerificationArtifactID: rVerification},
			basisP: {Key: basisP, LastSeq: 40, Status: "in_progress", Labels: []string{"Legion"},
				PrimaryArtifactID: pSpec, VerificationArtifactID: pVerification},
			basisG: {Key: basisG, LastSeq: 50, Status: "in_progress", Labels: []string{"legion"}, PrimaryArtifactID: gSpec},
			basisS: {Key: basisS, LastSeq: 60, Parent: &p, Status: "in_progress", Labels: []string{"legion"}, PrimaryArtifactID: sSpec},
		},
		documents: map[string]string{
			rSpec: basisR, rVerification: basisR, rDiagram: basisR,
			pSpec: basisP, pVerification: basisP, gSpec: basisG, sSpec: basisS,
		},
		approvals: map[string]dispatch.Approval{
			rSpec:         {State: "draft", LatestVersion: 4},
			rVerification: {State: "draft", LatestVersion: 2, Role: dispatch.ArtifactRoleVerification},
			pSpec:         {State: "approved", LatestVersion: 3, Version: new(3), By: basisAlice, Seq: 21, At: basisApprovedAt},
			pVerification: {State: "approved", LatestVersion: 2, Version: new(2), By: basisAlice, Seq: 22, At: basisApprovedAt,
				Role: dispatch.ArtifactRoleVerification},
			gSpec: {State: "draft", LatestVersion: 5},
			sSpec: {State: "approved", LatestVersion: 1, Version: new(1), By: basisAlice, Seq: 61, At: basisApprovedAt},
		},
		reviews: map[string][]dispatch.Review{
			pSpec:         {{Version: 3, State: "approved", Actor: basisAlice, At: basisApprovedAt}},
			pVerification: {{Version: 2, State: "approved", Actor: basisAlice, At: basisApprovedAt}},
			sSpec:         {{Version: 1, State: "approved", Actor: basisAlice, At: basisApprovedAt}},
		},
		artifacts: map[string][]dispatch.Artifact{
			basisR: {
				{ID: rSpec, Slug: "spec", Kind: "doc", Primary: true, LatestVersion: 4},
				{ID: rVerification, Slug: dispatch.VerificationSlug, Kind: "doc", Role: dispatch.ArtifactRoleVerification, LatestVersion: 2},
				{ID: rDiagram, Slug: "diagram-png", Kind: "file", LatestVersion: 1},
			},
		},
	}
	world.withVersion(pSpec, 3, requirementBlocks("p1", "p2", "p3", "p:4")...)
	world.withVersion(pVerification, 2, checkBlockOf("pk1", "dispatch://LEGION-150/spec#b-p1"))
	world.withVersion(gSpec, 5, requirementBlocks("g1", "g2")...)
	world.withVersion(sSpec, 1, requirementBlocks("s1")...)
	world.withVersion(rSpec, 4)
	world.withVersion(rVerification, 2, checkBlockOf("k1", p2))
	return world
}

// liveTextPastApproval gives P's primary document live text past version 3, the version the
// person approved: the live text adds requirement p5 and drops p2. Dispatch keeps a document's
// live text ahead of its latest version until that text settles into a version (refs/blocks.go,
// "a document whose live text stays ahead of its latest version"), so its approval read still
// shows version 3 approved at its latest. The fake serves that text as version 4, the version it
// would settle into, so a registration judged at the live text rather than at version 3 would
// read it.
func liveTextPastApproval(world *statusRecorder) {
	world.withVersion(pSpec, 4, requirementBlocks("p1", "p3", "p:4", "p5")...)
}

// withParent sets an issue's Dispatch parent.
func (r *statusRecorder) withParent(key, parent string) {
	issue := r.issues[key]
	issue.Parent = &parent
	r.issues[key] = issue
}

// basisBody is a register_gate call for R's primary document at version 4 on P's primary document
// at version 3, with a reason of exactly 1,000 characters.
func basisBody(grant string) map[string]any {
	return map[string]any{
		"grantId": grant, "issue": basisR, "artifactId": rSpec, "version": 4,
		"basisArtifactId": pSpec, "basisVersion": 3, "reason": basisReason(reasonRunes),
	}
}

// basisHarness is an architect harness gating steps, holding R as a recorded tree root with its
// live architect.
func basisHarness(t *testing.T, steps []record.DesignStep) (*harness, *factRecorder, *statusRecorder, liveClaim) {
	t.Helper()
	h, facts, statuses := newArchitectHarnessGating(t, steps, nil, nil)
	seedTree(t, h, basisR)
	return h, facts, statuses, newLiveClaim(t, h, basisR, claim.RoleArchitect)
}

// gateEventsOf is how many register_gate facts the intake has taken for issue: what a refused
// registration must leave as it found it.
func gateEventsOf(t *testing.T, h *harness, issue string) int {
	t.Helper()
	var count int
	if err := h.store.Pool().QueryRow(context.Background(),
		"select count(*) from processed_events where source = 'api' and event_id like $1", "gate:"+issue+":%").Scan(&count); err != nil {
		t.Fatalf("count the gate facts of %s: %v", issue, err)
	}
	return count
}

// putBasisRecord records P as the daemon would record a tree root in phase at, at treeGeneration
// (recordtest.SeedAt), and deletes, when the test ends, its issue row, its plan versions with their
// tasks and steps (on delete cascade) and its runs (step_starts). A branch name its seed assigned
// (plan_branches) stays.
func putBasisRecord(t *testing.T, h *harness, at phase.Phase) {
	t.Helper()
	recordtest.Seed(t, h.store.Pool(), record.Issue{
		Key: basisP, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: basisP, Project: testProject,
		Title: basisP, Generation: treeGeneration, Status: "in_progress",
	}, at)
	t.Cleanup(func() {
		for _, statement := range []string{
			"delete from issues where key = $1",
			"delete from issue_plans where issue = $1",
			"delete from step_starts where issue = $1",
		} {
			if _, err := h.store.Pool().Exec(context.Background(), statement, basisP); err != nil {
				t.Errorf("take the record of %s away: %v", basisP, err)
			}
		}
	})
}

// Every case R1 names as a refusal is refused with its own code and a message naming what Dispatch
// shows, and records nothing: no fact reaches the intake, R's record and its Dispatch issue are as
// they were before the call, and Dispatch takes no write. That holds the cases only this fake can
// build, a session's approval, Dispatch's own and P's live text past its approved version, to what
// the scratch Dispatch rig holds its own cases to. Each case is the world k2's negative control
// names with that one case put in, so each refusal comes from its case and not from the world;
// TestBasisGateOpenings opens the step on that same world.
//
// An unapproved root whose basis names P's version approved by a session, or by a person's plan
// review (kind plan_review), is refused BASIS_NOT_BY_PERSON, whose message names the kind where the
// kind is the cause, and the daemon logs the one approval it passed over: one
// NotAPersonsApprovalLine naming P's review, as the ancestor's approval read showed it, and not
// R's.
func TestBasisGateRefusals(t *testing.T) {
	h, facts, statuses, architect := basisHarness(t, nil)
	// ancestorsLine is the line that names P's version 3 approved by by, of kind, as the read of
	// the ancestor's approval showed it.
	ancestorsLine := func(by dispatch.Actor, kind string) []map[string]string {
		return []map[string]string{{"issue": basisP, "artifact": pSpec, "version": "3", "actor": by.Name(), "review_kind": kind, "read": "ancestor"}}
	}
	elsewhere := dispatch.Actor{Kind: "session", ID: "ses-elsewhere"}
	for index, tc := range []struct {
		name   string
		change func(world *statusRecorder, body map[string]any)
		// record, when set, is the phase the daemon records P in for the case.
		record phase.Phase
		status int
		code   string
		says   []string
		// lines, where set, is every NotAPersonsApprovalLine the call logs, one for each entry,
		// each holding every field of its entry.
		lines []map[string]string
	}{
		// The call.
		{name: "a basis with no reason", change: func(_ *statusRecorder, body map[string]any) { delete(body, "reason") },
			status: http.StatusBadRequest, code: "BASIS_INCOMPLETE", says: []string{"leaves out reason"}},
		{name: "a reason with no basis", change: func(_ *statusRecorder, body map[string]any) {
			delete(body, "basisArtifactId")
			delete(body, "basisVersion")
		}, status: http.StatusBadRequest, code: "BASIS_INCOMPLETE", says: []string{"leaves out basisArtifactId and basisVersion"}},
		{name: "a basis document that is no UUID", change: func(_ *statusRecorder, body map[string]any) { body["basisArtifactId"] = "dispatch://LEGION-150/spec" },
			status: http.StatusBadRequest, code: "INVALID_ARTIFACT_ID", says: []string{"basisArtifactId"}},
		{name: "a basis version below 1", change: func(_ *statusRecorder, body map[string]any) { body["basisVersion"] = -1 },
			status: http.StatusBadRequest, code: "INVALID_VERSION", says: []string{"basisVersion"}},
		{name: "a reason of 1,001 characters", change: func(_ *statusRecorder, body map[string]any) { body["reason"] = basisReason(reasonRunes + 1) },
			status: http.StatusBadRequest, code: "REASON_INVALID", says: []string{"1001 characters", "1 to 1000"}},
		{name: "a reason holding a decision block", change: func(_ *statusRecorder, body map[string]any) {
			body["reason"] = "R serves P2.\n\n" + theDecisionBlock + "\n"
		}, status: http.StatusBadRequest, code: "REASON_HOLDS_DECISION_BLOCK", says: []string{"holds a decision block", "(ask)"}},

		// R's own document.
		{name: "a version of R's document below its latest", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[rSpec] = dispatch.Approval{State: "draft", LatestVersion: 5}
		}, status: http.StatusConflict, code: "ROOT_VERSION_NOT_LATEST", says: []string{"version 5", "names version 4"}},
		{name: "a person's changes request as R's newest review", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[rSpec] = dispatch.Approval{State: "changes_requested", LatestVersion: 4, Version: new(4), By: basisBob, Reason: new("split it")}
			world.reviews[rSpec] = []dispatch.Review{{Version: 4, State: "changes_requested", Actor: basisBob, Reason: "split it"}}
		}, status: http.StatusConflict, code: "ROOT_CHANGES_REQUESTED", says: []string{"changes request on version 4 by user:bob"}},
		{name: "a changes request on R's v4 followed by v5 with an open approval request", change: func(world *statusRecorder, body map[string]any) {
			world.approvals[rSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 5, Version: new(4), By: basisBob, AskID: "ask-r5", WaitingOn: "human"}
			world.reviews[rSpec] = []dispatch.Review{{Version: 4, State: "changes_requested", Actor: basisBob, Reason: "split it"}}
			body["version"] = 5
		}, status: http.StatusConflict, code: "ROOT_CHANGES_REQUESTED", says: []string{"changes request on version 4 by user:bob", "whatever its approval shows"}},

		// The chain.
		{name: "a sibling's document", change: func(_ *statusRecorder, body map[string]any) {
			body["basisArtifactId"], body["basisVersion"] = sSpec, 1
		}, status: http.StatusConflict, code: "BASIS_NOT_ON_CHAIN", says: []string{sSpec, "on LEGION-160", "LEGION-208 under LEGION-150"}},
		{name: "R's own document", change: func(_ *statusRecorder, body map[string]any) {
			body["basisArtifactId"], body["basisVersion"] = rVerification, 2
		}, status: http.StatusConflict, code: "BASIS_NOT_ON_CHAIN", says: []string{"LEGION-208 itself"}},
		{name: "a document Dispatch does not have", change: func(_ *statusRecorder, body map[string]any) {
			body["basisArtifactId"] = "e0000000-0000-4000-8000-000000000001"
		}, status: http.StatusConflict, code: "BASIS_NOT_ON_CHAIN", says: []string{"Dispatch has no document"}},
		{name: "P's Verification document for the spec step", change: func(_ *statusRecorder, body map[string]any) {
			body["basisArtifactId"], body["basisVersion"] = pVerification, 2
		}, status: http.StatusConflict, code: "GATE_STEP_DOCUMENT_MISMATCH", says: []string{pVerification, "spec step's document of LEGION-150"}},
		{name: "G's approval with a review on P", change: func(world *statusRecorder, body map[string]any) {
			gUnderP(world)
			world.approvals[pSpec] = dispatch.Approval{State: "changes_requested", LatestVersion: 3, Version: new(3), By: basisBob}
			body["basisArtifactId"], body["basisVersion"] = gSpec, 5
		}, status: http.StatusConflict, code: "BASIS_NOT_NEAREST", says: []string{"LEGION-150 stands between LEGION-208 and LEGION-120", "a changes request on version 3 by user:bob"}},
		{name: "G's approval with only an open approval request on P", change: func(world *statusRecorder, body map[string]any) {
			gUnderP(world)
			world.approvals[pSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 3, AskID: "ask-p3", WaitingOn: "human"}
			body["basisArtifactId"], body["basisVersion"] = gSpec, 5
		}, status: http.StatusConflict, code: "BASIS_NOT_NEAREST", says: []string{"LEGION-150 stands between", "open approval request (ask ask-p3)"}},

		// The ancestor.
		{name: "P without the legion label", change: func(world *statusRecorder, _ map[string]any) {
			issue := world.issues[basisP]
			issue.Labels = []string{"infra"}
			world.issues[basisP] = issue
		}, status: http.StatusConflict, code: "BASIS_NOT_IN_LEGION", says: []string{"LEGION-150 carries no \"legion\" label", "infra"}},
		{name: "P done", change: func(world *statusRecorder, _ map[string]any) { setStatus(world, basisP, "done") },
			status: http.StatusConflict, code: "BASIS_ACCEPTED", says: []string{"Dispatch shows LEGION-150 done"}},
		{name: "P in Dispatch status retro", change: func(world *statusRecorder, _ map[string]any) { setStatus(world, basisP, "retro") },
			status: http.StatusConflict, code: "BASIS_ACCEPTED", says: []string{"Dispatch shows LEGION-150 retro"}},
		{name: "P recorded by the daemon in merging", record: phase.Merging,
			status: http.StatusConflict, code: "BASIS_ACCEPTED", says: []string{"the daemon records LEGION-150 in merging, so it has accepted the head the step before LEGION-150's retro passed;"}},
		{name: "P's document with no review", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "draft", LatestVersion: 3}
			world.reviews[pSpec] = nil
		}, status: http.StatusConflict, code: "BASIS_NOT_APPROVED", says: []string{"no review and no open approval request at its latest version 3"}},
		{name: "P's latest review a changes request", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "changes_requested", LatestVersion: 3, Version: new(3), By: basisBob, Seq: 23}
			world.reviews[pSpec] = append([]dispatch.Review{{Version: 3, State: "changes_requested", Actor: basisBob, Reason: "drop p3"}}, world.reviews[pSpec]...)
		}, status: http.StatusConflict, code: "BASIS_NOT_APPROVED", says: []string{"a changes request on version 3 by user:bob"}},
		{name: "the person's approval of a version older than P's latest", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "stale", LatestVersion: 4, Version: new(3), By: basisAlice, Seq: 21}
		}, status: http.StatusConflict, code: "BASIS_NOT_APPROVED", says: []string{"an approval of version 3 by user:alice, older than its latest version 4"}},
		{name: "a session's approval", change: func(world *statusRecorder, _ map[string]any) {
			session := dispatch.Actor{Kind: "session", ID: "ses-outsider"}
			world.approvals[pSpec] = dispatch.Approval{State: "approved", LatestVersion: 3, Version: new(3), By: session, Seq: 21}
			world.reviews[pSpec] = []dispatch.Review{{Version: 3, State: "approved", Actor: session}}
		}, status: http.StatusConflict, code: "BASIS_NOT_BY_PERSON", says: []string{"given by session:ses-outsider, not by a person"}},
		{name: "Dispatch's own approval", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "approved", LatestVersion: 3, Version: new(3), By: dispatch.SettlementActor, Seq: 21}
			world.reviews[pSpec] = []dispatch.Review{{Version: 3, State: "approved", Actor: dispatch.SettlementActor}}
		}, status: http.StatusConflict, code: "BASIS_NOT_BY_PERSON", says: []string{"given by system:document-settlement, not by a person"}},
		{name: "a version other than P's approved one", change: func(_ *statusRecorder, body map[string]any) { body["basisVersion"] = 2 },
			status: http.StatusConflict, code: "BASIS_VERSION_MISMATCH", says: []string{"approved at its latest version 3", "names version 2"}},
		{name: "an older version than the one P's open request asks about", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(3), By: basisAlice, AskID: "ask-p4", WaitingOn: "human"}
		}, status: http.StatusConflict, code: "BASIS_VERSION_MISMATCH", says: []string{"latest version 4 with an open approval request", "names version 3"}},
		{name: "P's open request handed back to its agent", change: func(world *statusRecorder, body map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(3), By: basisAlice, AskID: "ask-p4", WaitingOn: "agent"}
			body["basisVersion"] = 4
		}, status: http.StatusConflict, code: "BASIS_REQUEST_NOT_OPEN", says: []string{"open approval request (ask ask-p4) at its latest version 4, waiting on the agent"}},
		{name: "P's open request on a version that already holds a changes request", change: func(world *statusRecorder, body map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(4), By: basisBob, AskID: "ask-p4", WaitingOn: "human"}
			world.reviews[pSpec] = append([]dispatch.Review{{Version: 4, State: "changes_requested", Actor: basisBob, Reason: "drop p3"}}, world.reviews[pSpec]...)
			body["basisVersion"] = 4
		}, status: http.StatusConflict, code: "BASIS_REQUEST_NOT_OPEN", says: []string{"version 4 of LEGION-150's primary document", "changes_requested by user:bob"}},
		{name: "P's primary document with no requirement block", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(pSpec, 3, requirementBlocks()...)
		}, status: http.StatusConflict, code: "BASIS_NO_REQUIREMENTS", says: []string{"version 3 marks no requirement block"}},

		// The view.
		{name: "R's primary document holding a requirement block", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rSpec, 4, requirementOf("r1"))
		}, status: http.StatusConflict, code: "VIEW_HOLDS_REQUIREMENT", says: []string{"LEGION-208's primary document spec at version 4 holds requirement block r1"}},
		{name: "a requirement block in R's Verification document", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", p2), requirementOf("rv1"))
		}, status: http.StatusConflict, code: "VIEW_HOLDS_REQUIREMENT", says: []string{"Verification document verification-md at version 2 holds requirement block rv1"}},
		{name: "no Verification document on R", change: func(world *statusRecorder, _ map[string]any) {
			world.artifacts[basisR] = slices.DeleteFunc(slices.Clone(world.artifacts[basisR]), func(a dispatch.Artifact) bool { return a.ID == rVerification })
		}, status: http.StatusConflict, code: "VIEW_NO_VERIFICATION", says: []string{"no Verification document of LEGION-208"}},
		{name: "R's Verification document holding no check", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2)
		}, status: http.StatusConflict, code: "VIEW_NO_CHECK", says: []string{"verification-md at version 2 holds no check block"}},
		{name: "a check block in R's primary document that serves P2", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rSpec, 4, checkBlockOf("ks", p2))
		}, status: http.StatusConflict, code: "VIEW_CHECK_OUTSIDE_VERIFICATION", says: []string{"primary document spec at version 4 holds check block ks"}},
		{name: "a check of R that serves nothing", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", p2), checkBlockOf("k2"))
		}, status: http.StatusConflict, code: "VIEW_CHECK_SERVES_NOTHING", says: []string{"check k2 of LEGION-208's Verification document"}},
		{name: "a check of R that serves a requirement block of S", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-160/spec#b-s1"))
		}, status: http.StatusConflict, code: "VIEW_SERVES_OUTSIDE_BASIS", says: []string{"check k1", "serves dispatch://LEGION-160/spec#b-s1", "p1, p2, p3, p:4"}},
		{name: "a check that serves a block of P's primary document that is no requirement", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/spec#b-note"))
		}, status: http.StatusConflict, code: "VIEW_SERVES_OUTSIDE_BASIS", says: []string{"serves dispatch://LEGION-150/spec#b-note"}},
		{name: "a check that serves a paragraph block of P's primary document", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", pParagraph))
		}, status: http.StatusConflict, code: "VIEW_SERVES_OUTSIDE_BASIS", says: []string{"check k1", "serves " + pParagraph, "p1, p2, p3, p:4"}},
		{name: "a check that serves a block id P's document does not hold", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/spec#b-p9"))
		}, status: http.StatusConflict, code: "VIEW_SERVES_OUTSIDE_BASIS", says: []string{"serves dispatch://LEGION-150/spec#b-p9"}},
		{name: "one check serving P2 and another serving only a requirement of S", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", p2), checkBlockOf("k2", "dispatch://LEGION-160/spec#b-s1"))
		}, status: http.StatusConflict, code: "VIEW_SERVES_OUTSIDE_BASIS", says: []string{"check k2", "serves dispatch://LEGION-160/spec#b-s1"}},
		{name: "a check that serves a requirement block of another document of P", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/artifact/notes-md#b-d1"))
		}, status: http.StatusConflict, code: "VIEW_SERVES_OUTSIDE_BASIS", says: []string{"serves dispatch://LEGION-150/artifact/notes-md#b-d1"}},
		{name: "P's live text past its approved version: a check serving P5, which only the live text holds", change: func(world *statusRecorder, _ map[string]any) {
			liveTextPastApproval(world)
			world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/spec#b-p5"))
		}, status: http.StatusConflict, code: "VIEW_SERVES_OUTSIDE_BASIS",
			says: []string{"check k1", "serves dispatch://LEGION-150/spec#b-p5", "LEGION-150's primary document at version 3 (it marks p1, p2, p3, p:4)"}},

		// A read Dispatch fails.
		{name: "a failed read of P's approved version", change: func(world *statusRecorder, _ map[string]any) {
			delete(world.plans, planVersion(pSpec, 3))
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED", says: []string{"version 3 of " + basisP + "'s document " + pSpec, "retry register_gate"}},
		{name: "P's approved version that Dispatch gives without its blocks", change: func(world *statusRecorder, _ map[string]any) {
			world.planErr = dispatch.ErrNoBlocks
		}, status: http.StatusBadGateway, code: "BLOCKS_UNREADABLE", says: []string{"Dispatch gave version 3 of " + basisP + "'s document " + pSpec + " without its blocks", "Nothing was recorded"}},
		{name: "a failed read of R's documents", change: func(world *statusRecorder, _ map[string]any) {
			world.artifactFails = map[string]error{basisR: errors.New("connection reset")}
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED", says: []string{"the documents of LEGION-208"}},

		// Who approved P's version: R holds no review, and the basis names P's latest version 3,
		// which Dispatch shows approved by one that is no person.
		{name: "an unapproved root on P's version approved by a session", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "approved", LatestVersion: 3, Version: new(3), By: elsewhere, Seq: 21, At: basisApprovedAt,
				Kind: new("person"), CarryKnown: true}
			world.reviews[pSpec] = []dispatch.Review{{Version: 3, State: "approved", Actor: elsewhere, At: basisApprovedAt, Kind: new("person"), CarryKnown: true}}
		}, status: http.StatusConflict, code: "BASIS_NOT_BY_PERSON", says: []string{"given by session:ses-elsewhere, not by a person"},
			lines: ancestorsLine(elsewhere, "person")},
		{name: "an unapproved root on P's version approved by a person's plan review", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "approved", LatestVersion: 3, Version: new(3), By: basisAlice, Seq: 21, At: basisApprovedAt,
				Kind: new("plan_review"), CarryKnown: true}
			world.reviews[pSpec] = []dispatch.Review{{Version: 3, State: "approved", Actor: basisAlice, At: basisApprovedAt, Kind: new("plan_review"), CarryKnown: true}}
		}, status: http.StatusConflict, code: "BASIS_NOT_BY_PERSON", says: []string{"plan_review"},
			lines: ancestorsLine(basisAlice, "plan_review")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			*statuses = basisWorld(int64(100 + index))
			body := basisBody(architect.grant(t))
			if tc.change != nil {
				tc.change(statuses, body)
			}
			if tc.record != "" {
				putBasisRecord(t, h, tc.record)
			}
			// R's record and its Dispatch issue as they stand before the call, which a refusal
			// leaves as they were: it writes nothing to either.
			kept, shown := readIssue(t, h, basisR), statuses.issues[basisR]
			if kept == nil {
				t.Fatalf("%s is not recorded, so its record cannot be held to the refusal", basisR)
			}
			logged := h.serverLog.Len()
			refusal := refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", body, nil), tc.status, tc.code)
			if tc.lines != nil {
				assertNotAPersonsLines(t, h.serverLog.String()[logged:], tc.lines)
			}
			for _, want := range tc.says {
				if !strings.Contains(refusal, want) {
					t.Errorf("refusal = %q, want it naming %q", refusal, want)
				}
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the refused registration applied %#v, want nothing recorded", got)
			}
			if events := gateEventsOf(t, h, basisR); events != 0 {
				t.Fatalf("gate facts taken for %s = %d, want none", basisR, events)
			}
			if after := readIssue(t, h, basisR); !reflect.DeepEqual(after, kept) {
				t.Fatalf("the refused registration left the record of %s %+v, want it as it was: %+v", basisR, after, kept)
			}
			if after := statuses.issues[basisR]; !reflect.DeepEqual(after, shown) {
				t.Fatalf("the refused registration left the Dispatch issue %s %+v, want it as it was: %+v", basisR, after, shown)
			}
			if len(statuses.writes) != 0 {
				t.Fatalf("the refused registration wrote %+v to Dispatch, want no write", statuses.writes)
			}
			if len(statuses.taken) != 0 {
				t.Fatalf("the refused registration made the Dispatch writes %q, want no write", statuses.taken)
			}
			t.Logf("refused %s; the record of %s and its Dispatch issue are as they were, and Dispatch took no write", tc.code, basisR)
		})
	}
}

// gUnderP makes G the parent of P, approved by a person at its latest version 5, and R's one check
// a check of G's requirement g1.
func gUnderP(world *statusRecorder) {
	world.withParent(basisP, basisG)
	world.approvals[gSpec] = dispatch.Approval{State: "approved", LatestVersion: 5, Version: new(5), By: basisAlice, Seq: 51, At: basisApprovedAt}
	world.reviews[gSpec] = []dispatch.Review{{Version: 5, State: "approved", Actor: basisAlice, At: basisApprovedAt}}
	world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-120/spec#b-g1"))
}

func setStatus(world *statusRecorder, key, status string) {
	issue := world.issues[key]
	issue.Status = status
	world.issues[key] = issue
}

// The step opens on a basis exactly where R1 says it does: the world k2's negative control names
// opens it, with a reason of exactly 1,000 characters, and so do the cases R1 counts as fine. Each
// records one registration fact naming the basis it rests on, the requirement references R's
// checks serve, the reason and the registering session, and the view fact naming the ancestor.
func TestBasisGateOpenings(t *testing.T) {
	// A deployment that gates no step reads nothing of the root's older reviews (olderReview).
	h, facts, statuses, architect := basisHarness(t, []record.DesignStep{record.DesignStepSpec})
	served := func(refs ...string) []string { return refs }
	for index, tc := range []struct {
		name   string
		change func(world *statusRecorder, body map[string]any)
		// record, when set, is the phase the daemon records P in for the case.
		record phase.Phase
		want   func(seq int64) intake.GateRegistered
		id     string
	}{
		{name: "the world every refusal starts from",
			want: func(seq int64) intake.GateRegistered { return basisFact(seq, architect) },
			id:   ":basis:" + pSpec + ":3:view-of:LEGION-150"},
		{name: "P on the backlog", change: func(world *statusRecorder, _ map[string]any) { setStatus(world, basisP, "backlog") },
			want: func(seq int64) intake.GateRegistered { return basisFact(seq, architect) }},
		{name: "P in icebox", change: func(world *statusRecorder, _ map[string]any) { setStatus(world, basisP, "icebox") },
			want: func(seq int64) intake.GateRegistered { return basisFact(seq, architect) }},
		{name: "P recorded by the daemon at work", record: phase.Implementing,
			want: func(seq int64) intake.GateRegistered { return basisFact(seq, architect) }},
		{name: "a check whose serves names P2 pinned to another version", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", p2+"@v2"))
		}, want: func(seq int64) intake.GateRegistered { return basisFact(seq, architect) }},
		{name: "a check whose serves names a block id that a reference percent-encodes", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/spec#b-p%3A4@v3"))
		}, want: func(seq int64) intake.GateRegistered {
			fact := basisFact(seq, architect)
			fact.Basis.Serves = served("dispatch://LEGION-150/spec#b-p%3A4@v3")
			return fact
		}},
		{name: "a check that serves P1 and P3, and another P3 again", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/spec#b-p1", "dispatch://LEGION-150/spec#b-p3"),
				checkBlockOf("k2", "dispatch://LEGION-150/spec#b-p3@v3"))
		}, want: func(seq int64) intake.GateRegistered {
			fact := basisFact(seq, architect)
			fact.Basis.Serves = served("dispatch://LEGION-150/spec#b-p1@v3", "dispatch://LEGION-150/spec#b-p3@v3")
			return fact
		}},
		{name: "R holding the person's approval of an older version of its own document", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[rSpec] = dispatch.Approval{State: "stale", LatestVersion: 4, Version: new(2), By: basisAlice, Seq: 5, At: basisApprovedAt}
			world.reviews[rSpec] = []dispatch.Review{{Version: 2, State: "approved", Actor: basisAlice}}
		}, want: func(seq int64) intake.GateRegistered {
			fact := basisFact(seq, architect)
			fact.OlderApproval = &record.PersonApproval{Version: 2, Mark: record.EventMark{Seq: 5, At: basisApprovedAt}}
			return fact
		}},
		{name: "a changes request on R's v2 followed by the person's approval of R's v3, with R at v4", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[rSpec] = dispatch.Approval{State: "stale", LatestVersion: 4, Version: new(3), By: basisAlice, Seq: 6, At: basisApprovedAt}
			world.reviews[rSpec] = []dispatch.Review{
				{Version: 3, State: "approved", Actor: basisAlice},
				{Version: 2, State: "changes_requested", Actor: basisAlice, Reason: "name the rollback path"},
			}
		}, want: func(seq int64) intake.GateRegistered {
			fact := basisFact(seq, architect)
			fact.OlderApproval = &record.PersonApproval{Version: 3, Mark: record.EventMark{Seq: 6, At: basisApprovedAt}}
			return fact
		}},
		{name: "the person's approval of R's v3, with R at v4 and its approval request open", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[rSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(3), By: basisAlice, Seq: 6, At: basisApprovedAt,
				AskID: "ask-r4", WaitingOn: "human"}
			world.reviews[rSpec] = []dispatch.Review{{Version: 3, State: "approved", Actor: basisAlice}}
		}, want: func(seq int64) intake.GateRegistered {
			fact := basisFact(seq, architect)
			fact.RequestAsk = "ask-r4"
			fact.OlderApproval = &record.PersonApproval{Version: 3, Mark: record.EventMark{Seq: 6, At: basisApprovedAt}}
			return fact
		}},
		// P's live text past the version the person approved drops p2: the view is judged at the
		// approved version 3, which marks p2, so R's one check of p2 opens the step on it.
		{name: "P's live text past its approved version: a check serving P2, which the live text drops", change: func(world *statusRecorder, _ map[string]any) {
			liveTextPastApproval(world)
		}, want: func(seq int64) intake.GateRegistered { return basisFact(seq, architect) }},
		{name: "G's approval with P neither reviewed nor requested", change: func(world *statusRecorder, body map[string]any) {
			gUnderP(world)
			world.approvals[pSpec] = dispatch.Approval{State: "draft", LatestVersion: 3}
			body["basisArtifactId"], body["basisVersion"] = gSpec, 5
		}, want: func(seq int64) intake.GateRegistered {
			fact := basisFact(seq, architect)
			fact.Basis.Issue, fact.Basis.ArtifactID, fact.Basis.Version = basisG, gSpec, 5
			fact.Basis.Approval = record.EventMark{Seq: 51, At: basisApprovedAt}
			fact.Basis.Serves = served("dispatch://LEGION-120/spec#b-g1@v5")
			fact.ViewOf = basisG
			return fact
		}, id: ":basis:" + gSpec + ":5:view-of:LEGION-120"},
		// A pending basis: P's latest version 4 adds requirement p5, and its approval request waits
		// on the person with no review at that version. The registration names the request, and
		// carries no approval and no approver.
		{name: "P's open request of its latest version, waiting on the person", change: func(world *statusRecorder, body map[string]any) {
			world.approvals[pSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(3), By: basisAlice, Seq: 21, At: basisApprovedAt,
				AskID: "ask-p4", WaitingOn: "human"}
			world.withVersion(pSpec, 4, requirementBlocks("p1", "p2", "p3", "p:4", "p5")...)
			world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/spec#b-p5@v4"))
			body["basisVersion"] = 4
		}, want: func(seq int64) intake.GateRegistered {
			fact := basisFact(seq, architect)
			fact.Basis.Version, fact.Basis.Approval, fact.Basis.Approver = 4, record.EventMark{}, ""
			fact.Basis.Serves = served("dispatch://LEGION-150/spec#b-p5@v4")
			fact.Basis.Pending = &record.PendingBasis{Ask: "ask-p4"}
			return fact
		}, id: ":basis:" + pSpec + ":4:pending:ask-p4:view-of:LEGION-150"},
		// R's latest version holds the person's approval: the step opens on it as today, and the
		// call records no basis, only the view fact every spec registration carries.
		{name: "R's latest version approved by the person, with a basis named as well", change: func(world *statusRecorder, _ map[string]any) {
			world.approvals[rSpec] = dispatch.Approval{State: "approved", LatestVersion: 4, Version: new(4), By: basisAlice, Seq: 7, At: basisApprovedAt}
			world.reviews[rSpec] = []dispatch.Review{{Version: 4, State: "approved", Actor: basisAlice}}
		}, want: func(seq int64) intake.GateRegistered {
			fact := basisFact(seq, architect)
			fact.Basis = nil
			fact.ApprovedVersion, fact.ApprovedMark, fact.ReviewedBy = 4, record.EventMark{Seq: 7, At: basisApprovedAt}, basisAlice
			return fact
		}, id: ":view-of:LEGION-150"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seq := int64(200 + index)
			*statuses = basisWorld(seq)
			body := basisBody(architect.grant(t))
			if tc.change != nil {
				tc.change(statuses, body)
			}
			if tc.record != "" {
				putBasisRecord(t, h, tc.record)
			}
			before := len(facts.recorded())
			if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", body, nil); recorder.Code != http.StatusOK {
				t.Fatalf("register on the basis = %d: %s", recorder.Code, recorder.Body)
			}
			got := facts.recorded()[before:]
			if want := tc.want(seq); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
				t.Fatalf("registration facts = %#v, want %#v", got, want)
			}
			if tc.id != "" {
				assertProcessedEvent(t, h, fmt.Sprintf("gate:%s:%d:spec:%s:4:%d%s", basisR, treeGeneration, rSpec, seq, tc.id))
			}
		})
	}
}

// basisFact is the registration the world every basis case starts from records, read at R's event
// sequence seq by `by`, the architect's live claim, of R at treeGeneration: R's document at version
// 4 on P's approved version 3, whose approval Dispatch recorded at sequence 21 of P's log, given by
// alice; R's one check serves P2; the view fact names P; and the fact carries the claim that made
// the call (api's gateRegister).
func basisFact(seq int64, by liveClaim) intake.GateRegistered {
	return intake.GateRegistered{Issue: basisR, Step: record.DesignStepSpec, ArtifactID: rSpec, Version: 4, DispatchVersion: 4,
		Since: record.EventMark{Seq: seq}, By: by.token, Generation: treeGeneration,
		Basis: &record.GateBasis{Issue: basisP, ArtifactID: pSpec, Version: 3, Approval: record.EventMark{Seq: 21, At: basisApprovedAt},
			Approver: "user:alice", Serves: []string{"dispatch://LEGION-150/spec#b-p2@v3"}, Reason: basisReason(reasonRunes), Session: by.session},
		ViewOf: basisP}
}

// A deployment that gates the criteria step takes, as its basis, P's Verification document a
// person approved: the step's document of the ancestor, as stepDocument binds one. R's checks are
// held to the requirement blocks of P's primary document at its latest version, which a basis of
// another document never names. A registration of the criteria step reads no view fact.
func TestTheCriteriaStepsBasisGateIsTheAncestorsVerificationDocument(t *testing.T) {
	h, facts, statuses, architect := basisHarness(t, []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec})
	*statuses = basisWorld(300)
	body := basisBody(architect.grant(t))
	body["step"], body["artifactId"], body["version"], body["basisArtifactId"], body["basisVersion"] = "criteria", rVerification, 2, pVerification, 2
	if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", body, nil); recorder.Code != http.StatusOK {
		t.Fatalf("register the criteria step on P's Verification document = %d: %s", recorder.Code, recorder.Body)
	}
	want := intake.GateRegistered{Issue: basisR, Step: record.DesignStepCriteria, ArtifactID: rVerification, Version: 2, DispatchVersion: 2,
		Since: record.EventMark{Seq: 300}, By: architect.token, Generation: treeGeneration,
		Basis: &record.GateBasis{Issue: basisP, ArtifactID: pVerification, Version: 2, Approval: record.EventMark{Seq: 22, At: basisApprovedAt},
			Approver: "user:alice", Serves: []string{"dispatch://LEGION-150/spec#b-p2@v3"}, Reason: basisReason(reasonRunes), Session: architect.session}}
	if got := facts.recorded(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("criteria registration facts = %#v, want %#v", got, want)
	}

	// P's primary document is the basis of the spec step alone: named for the criteria step it is
	// another step's document, and refused as one.
	body = basisBody(architect.grant(t))
	body["step"], body["artifactId"], body["version"] = "criteria", rVerification, 2
	refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", body, nil), http.StatusConflict, "GATE_STEP_DOCUMENT_MISMATCH")
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("the refused criteria registration applied %#v, want nothing more recorded", got[1:])
	}
}

// Every registration of the spec step records the view fact (R4), with a basis or without: the
// nearest reviewed ancestor on the root's chain, where it marks requirement blocks at its latest
// version and the root's documents read as a view on them, and "" otherwise. A read of those
// documents Dispatch fails refuses the registration with DISPATCH_FAILED, and a version Dispatch
// gives without its blocks with BLOCKS_UNREADABLE; each records nothing, so no registration
// records a view fact it could not read.
func TestEveryGateRegistrationOfTheSpecStepRecordsItsViewFact(t *testing.T) {
	h, facts, statuses, architect := basisHarness(t, nil)
	noBasis := func() map[string]any {
		return map[string]any{"grantId": architect.grant(t), "issue": basisR, "artifactId": rSpec, "version": 4}
	}
	for index, tc := range []struct {
		name   string
		change func(world *statusRecorder)
		viewOf string
	}{
		{name: "a view on P, whose latest version a person approved", viewOf: basisP},
		{name: "a view on P, whose latest review is a changes request", change: func(world *statusRecorder) {
			world.approvals[pSpec] = dispatch.Approval{State: "changes_requested", LatestVersion: 3, Version: new(3), By: basisBob}
		}, viewOf: basisP},
		{name: "a view on G above an unreviewed P", change: func(world *statusRecorder) {
			gUnderP(world)
			world.approvals[pSpec] = dispatch.Approval{State: "draft", LatestVersion: 3}
		}, viewOf: basisG},
		{name: "R holding a requirement of its own", change: func(world *statusRecorder) {
			world.withVersion(rSpec, 4, requirementOf("r1"))
		}},
		{name: "R's check serving a requirement P's nearer review does not mark", change: func(world *statusRecorder) {
			gUnderP(world)
		}},
		{name: "P marking no requirement block", change: func(world *statusRecorder) {
			world.withVersion(pSpec, 3, requirementBlocks()...)
		}},
		{name: "no ancestor reviewed", change: func(world *statusRecorder) {
			world.approvals[pSpec] = dispatch.Approval{State: "draft", LatestVersion: 3}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seq := int64(400 + index)
			*statuses = basisWorld(seq)
			if tc.change != nil {
				tc.change(statuses)
			}
			before := len(facts.recorded())
			if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", noBasis(), nil); recorder.Code != http.StatusOK {
				t.Fatalf("register with no basis = %d: %s", recorder.Code, recorder.Body)
			}
			got := facts.recorded()[before:]
			want := intake.GateRegistered{Issue: basisR, Step: record.DesignStepSpec, ArtifactID: rSpec, Version: 4, DispatchVersion: 4,
				Since: record.EventMark{Seq: seq}, ViewOf: tc.viewOf, By: architect.token, Generation: treeGeneration}
			if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
				t.Fatalf("registration facts = %#v, want %#v", got, want)
			}
			id := fmt.Sprintf("gate:%s:%d:spec:%s:4:%d", basisR, treeGeneration, rSpec, seq)
			if tc.viewOf != "" {
				id += ":view-of:" + tc.viewOf
			}
			assertProcessedEvent(t, h, id)
		})
	}

	t.Run("a failed read of R's documents", func(t *testing.T) {
		*statuses = basisWorld(450)
		statuses.artifactFails = map[string]error{basisR: errors.New("connection reset")}
		before := len(facts.recorded())
		refusal := refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", noBasis(), nil), http.StatusBadGateway, "DISPATCH_FAILED")
		if !strings.Contains(refusal, "the documents of LEGION-208") {
			t.Fatalf("refusal = %q, want it naming the read that failed", refusal)
		}
		if got := facts.recorded(); len(got) != before {
			t.Fatalf("the refused registration applied %#v, want nothing recorded", got[before:])
		}
	})
	t.Run("a failed read of an ancestor", func(t *testing.T) {
		*statuses = basisWorld(451)
		statuses.readFails = map[string]error{basisP: errors.New("connection reset")}
		before := len(facts.recorded())
		refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", noBasis(), nil), http.StatusBadGateway, "DISPATCH_FAILED")
		if got := facts.recorded(); len(got) != before {
			t.Fatalf("the refused registration applied %#v, want nothing recorded", got[before:])
		}
	})
	t.Run("a version Dispatch gives without its blocks", func(t *testing.T) {
		*statuses = basisWorld(452)
		statuses.planErr = dispatch.ErrNoBlocks
		before := len(facts.recorded())
		refusal := refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", noBasis(), nil), http.StatusBadGateway, "BLOCKS_UNREADABLE")
		if !strings.Contains(refusal, "version 3 of "+basisP+"'s document "+pSpec) {
			t.Fatalf("refusal = %q, want it naming the version Dispatch gave without its blocks", refusal)
		}
		if got := facts.recorded(); len(got) != before {
			t.Fatalf("the refused registration applied %#v, want nothing recorded", got[before:])
		}
	})
}

// listRequirement is a requirement of P's primary document whose body is a list alone, and
// listCheck a check of R's Verification document, serving it, whose claim is a paragraph then a
// list, each as Dispatch's block read answers it: its id, type and attributes, and its body's
// Markdown as the text.
var (
	listRequirement = dispatch.DocumentBlock{ID: "r-list-only", Type: dispatch.RequirementBlockType, Attributes: map[string]string{}, Text: "- The first item opens the body, with no paragraph before it, and names what the requirement asks for.\n" +
		"- The second item says that a reader draws this body as a list and puts no empty paragraph ahead of it.\n" +
		"- The third item says that the renderer writes the list back as it read it, item for item and word for word.\n" +
		"- The fourth item says that a bounded reader cuts the body where its rule cuts it and nowhere earlier.\n" +
		"- The fifth item says that a full-text reader keeps every word that follows, in order, to the last item.\n" +
		"- The last item holds the word that only a reader of the whole list finds: late-requirement-2."}
	listCheck = dispatch.DocumentBlock{ID: "c-paragraph-then-list", Type: record.CheckBlockType,
		Attributes: map[string]string{"serves": "dispatch://LEGION-150/spec#b-r-list-only", "surface": "api"},
		Text: "A reader of this check keeps every word of the claim's list below its opening paragraph, in the order the writer gave them.\n\n" +
			"- The first item names the route that answers the check's results and says that it reads the whole claim.\n" +
			"- The second item names the search that finds a word of any item and says that it names the block it found.\n" +
			"- The third item names the excerpt that a mention shows and says that it keeps its bound of runes.\n" +
			"- The fourth item names the result that a run records and says that it reads each item in order.\n" +
			"- The last item holds the word that only a reader of the whole list finds: late-check-1."}
)

// A requirement and a check whose bodies hold a list are typed blocks to the gate as any other
// typed block is: where P's approved version 3 marks a requirement that is a list alone, and R's
// one check, a paragraph then a list, serves it, a registration of the spec step on P's version
// records that requirement's reference in its basis, and one with no basis records the view fact
// naming P. The gate reads the blocks Dispatch's block read lists, whatever a block's body holds,
// so a list in either body changes nothing it reads.
func TestTheGateBasisKeepsAListBearingRequirementAndCheck(t *testing.T) {
	h, facts, statuses, architect := basisHarness(t, nil)
	listWorld := func(seq int64) {
		*statuses = basisWorld(seq)
		statuses.withVersion(pSpec, 3, append(requirementBlocks("p1"), listRequirement)...)
		statuses.withVersion(rVerification, 2, listCheck)
	}

	listWorld(700)
	before := len(facts.recorded())
	if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", basisBody(architect.grant(t)), nil); recorder.Code != http.StatusOK {
		t.Fatalf("register on P's version holding the list-bearing requirement = %d: %s", recorder.Code, recorder.Body)
	}
	onBasis := basisFact(700, architect)
	onBasis.Basis.Serves = []string{"dispatch://LEGION-150/spec#b-r-list-only@v3"}
	if got := facts.recorded()[before:]; len(got) != 1 || !reflect.DeepEqual(got[0], onBasis) {
		t.Fatalf("registration facts on the basis = %#v, want %#v", got, onBasis)
	}

	listWorld(701)
	before = len(facts.recorded())
	noBasis := map[string]any{"grantId": architect.grant(t), "issue": basisR, "artifactId": rSpec, "version": 4}
	if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", noBasis, nil); recorder.Code != http.StatusOK {
		t.Fatalf("register with no basis = %d: %s", recorder.Code, recorder.Body)
	}
	view := intake.GateRegistered{Issue: basisR, Step: record.DesignStepSpec, ArtifactID: rSpec, Version: 4, DispatchVersion: 4,
		Since: record.EventMark{Seq: 701}, ViewOf: basisP, By: architect.token, Generation: treeGeneration}
	if got := facts.recorded()[before:]; len(got) != 1 || !reflect.DeepEqual(got[0], view) {
		t.Fatalf("registration facts with no basis = %#v, want %#v", got, view)
	}
}

// A registration on a basis and one with none, of one version at one sequence, are two facts: the
// fact's id names the basis document, its version and whether it is pending, so the second is not
// taken as a duplicate that answers 200 and changes nothing. A retry of the same basis stays one.
func TestARegistrationWithNoBasisAfterOneOnABasisIsItsOwnFact(t *testing.T) {
	h, facts, statuses, architect := basisHarness(t, nil)
	*statuses = basisWorld(500)
	for range 2 {
		if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", basisBody(architect.grant(t)), nil); recorder.Code != http.StatusOK {
			t.Fatalf("register on the basis = %d: %s", recorder.Code, recorder.Body)
		}
	}
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("facts after a retry on one basis = %#v, want one", got)
	}
	if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
		"grantId": architect.grant(t), "issue": basisR, "artifactId": rSpec, "version": 4,
	}, nil); recorder.Code != http.StatusOK {
		t.Fatalf("register with no basis = %d: %s", recorder.Code, recorder.Body)
	}
	got := facts.recorded()
	if len(got) != 2 {
		t.Fatalf("facts after a registration with no basis = %#v, want two", got)
	}
	if second, ok := got[1].(intake.GateRegistered); !ok || second.Basis != nil || second.ViewOf != basisP {
		t.Fatalf("the second registration = %#v, want no basis and the view fact naming %s", got[1], basisP)
	}
}

// pendingP gives P's primary document a latest version 4, which adds requirement p5, with its
// approval request ask-p4 waiting on the person and no review at that version, and R's one check a
// check of P5: a registration naming that version rests on a pending basis.
func pendingP(world *statusRecorder) {
	world.approvals[pSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(3), By: basisAlice, Seq: 21, At: basisApprovedAt,
		AskID: "ask-p4", WaitingOn: "human"}
	world.withVersion(pSpec, 4, requirementBlocks("p1", "p2", "p3", "p:4", "p5")...)
	world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/spec#b-p5@v4"))
}

// basisEngineHarness serves the routes over world with the daemon's workflow deciding each fact
// they apply, beside the recorder of every fact, and holds R as a recorded tree root of generation
// 1 (seedTree, at treeGeneration), the run a pending basis's seed names, with its live architect.
// seam, nil for none, is the route's GateRegistrationRead. The server logs to the harness's
// serverLog, which a test reads.
func basisEngineHarness(t *testing.T, world *statusRecorder, seam func(context.Context, string)) (*harness, *factRecorder, liveClaim) {
	t.Helper()
	h := newHarness(t)
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Steps: steps, Repositories: testRepositories},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	facts := &factRecorder{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Steps: steps, Grants: credential.New(nil), Pool: h.store.Pool(), Record: record.NewStore(),
		Handlers: []intake.Handler{engine, facts}, Dispatch: world, GateRegistrationRead: seam, Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}).Handler
	seedTree(t, h, basisR)
	return h, facts, newLiveClaim(t, h, basisR, claim.RoleArchitect)
}

// specGateOf is R's spec step as the record holds it, nil for none.
func specGateOf(t *testing.T, h *harness) *record.DesignGate {
	t.Helper()
	var gate *record.DesignGate
	if err := store.Transact(context.Background(), h.store.Pool(), func(_ context.Context, tx pgx.Tx) error {
		gates, err := record.NewStore().GatesOf(context.Background(), tx, basisR)
		gate = record.SpecGate(gates)
		return err
	}); err != nil {
		t.Fatalf("read the gates of %s: %v", basisR, err)
	}
	return gate
}

// Calls at one sequence of the root that move the step's basis back and forth are each a fact the
// workflow applies, never a duplicate of an earlier call of the same body that answers 200 and
// changes nothing: the fact's id names how many times the step's basis has moved
// (record.DesignGate.BasisMoves). A registration with no basis over a step that a pending basis
// left waiting ends that wait, and a registration on the pending basis again after that puts the
// step back on it. A call made again over a step whose basis its first attempt left as it was
// stays one fact.
func TestARegistrationOverAStepWhoseBasisMovedIsItsOwnFact(t *testing.T) {
	noBasis := func(architect liveClaim) map[string]any {
		return map[string]any{"grantId": architect.grant(t), "issue": basisR, "artifactId": rSpec, "version": 4}
	}
	pending := func(architect liveClaim) map[string]any {
		body := basisBody(architect.grant(t))
		body["basisVersion"] = 4
		return body
	}
	for index, tc := range []struct {
		name  string
		calls []func(liveClaim) map[string]any
		// facts is how many facts the intake holds after each call.
		facts []int
		// waits says whether the step waits on the pending basis after the last call.
		waits bool
	}{
		{"no basis, a pending basis, no basis", []func(liveClaim) map[string]any{noBasis, pending, noBasis}, []int{1, 2, 3}, false},
		{"a pending basis, no basis, the pending basis again", []func(liveClaim) map[string]any{pending, noBasis, pending}, []int{1, 2, 3}, true},
		// The second call of each pair is the first made again: a registration with no basis over a
		// step with none, and the pending basis again over the step it already left pending on it.
		{"each call made again where its first attempt changed no basis", []func(liveClaim) map[string]any{noBasis, noBasis, pending, pending, pending},
			[]int{1, 1, 2, 3, 3}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			world := basisWorld(int64(540 + index))
			pendingP(&world)
			h, facts, architect := basisEngineHarness(t, &world, nil)
			for call, body := range tc.calls {
				if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", body(architect), nil); recorder.Code != http.StatusOK {
					t.Fatalf("call %d = %d: %s", call+1, recorder.Code, recorder.Body)
				}
				if got := len(facts.recorded()); got != tc.facts[call] {
					t.Fatalf("facts after call %d = %d, want %d", call+1, got, tc.facts[call])
				}
			}
			gate := specGateOf(t, h)
			if waits := gate != nil && gate.PendingOnBasis() && gate.Basis.Pending.Ask == "ask-p4"; waits != tc.waits {
				t.Fatalf("R's spec step = %#v, want it waiting on ask-p4 %t", gate, tc.waits)
			}
		})
	}
}

// register_gate reads the ancestor not accepted, and the ancestor's sign-off commits before the
// registration's fact does: at the seam between the route's reads and its fact, the daemon records
// P in retro, as the sign-off leaves it. The workflow reads P again in the fact's own transaction
// and refuses the registration as the route refuses an accepted ancestor, with 409 BASIS_ACCEPTED,
// and nothing is recorded: no gate row for R, and no register_gate fact marked as applied.
func TestARegistrationOnAnAncestorAcceptedAfterItsReadIsRefused(t *testing.T) {
	world := basisWorld(530)
	var h *harness
	h, _, architect := basisEngineHarness(t, &world, func(context.Context, string) { putBasisRecord(t, h, phase.Retro) })
	putBasisRecord(t, h, phase.Accepting)

	refusal := refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", basisBody(architect.grant(t)), nil), http.StatusConflict, "BASIS_ACCEPTED")
	if !strings.Contains(refusal, basisP) || !strings.Contains(refusal, "retro") {
		t.Fatalf("refusal = %q, want it naming %s in retro", refusal, basisP)
	}
	if got := gateEventsOf(t, h, basisR); got != 0 {
		t.Fatalf("register_gate facts of %s marked applied = %d, want none", basisR, got)
	}
	if gate := specGateOf(t, h); gate != nil {
		t.Fatalf("R's spec step = %#v, want none", gate)
	}
}

// versionAnswer is Dispatch's answer to the read of one version of a document: its status and body,
// and attachment where Dispatch serves the version as a stored file's bytes (Content-Disposition:
// attachment).
type versionAnswer struct {
	status     int
	body       []byte
	attachment bool
}

// servedBlocks is the blocks of version of the document artifactID as the daemon's own Dispatch
// client reads them (dispatch.HTTPClient.VersionBlocks) from answer, in one request. The stand-in
// answers the version's path whatever its query, as Dispatch serves the same Markdown with and
// without ?blocks=true, and fails the test on any other path.
func servedBlocks(t *testing.T, answer versionAnswer, artifactID string, version int) ([]dispatch.DocumentBlock, error) {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/versions/" + strconv.Itoa(version)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != path {
			t.Errorf("request = %s %s, want the one read GET %s", r.Method, r.URL.RequestURI(), path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if answer.attachment {
			w.Header().Set("Content-Disposition", `attachment; filename="spec-v`+strconv.Itoa(version)+`.json"`)
		}
		w.WriteHeader(answer.status)
		_, _ = w.Write(answer.body)
	}))
	defer server.Close()
	return dispatch.New(server.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", nil)).VersionBlocks(t.Context(), artifactID, version)
}

// The gate basis is read from Dispatch's block read of each version (dispatch.Client.VersionBlocks),
// never from the version's Markdown. Each version is Dispatch's own answer of a build whose
// requirements and checks hold any block (TestAVersionReadListsRequirementsAndChecksThatHoldAList in
// packages/envoy/internal/dispatch/api), read through the daemon's own client: P is ACME-1, whose
// primary document marks, at version 2, p2 and p:4, each holding a bullet list, and R's
// Verification document holds, at version 1, k1 serving p2 and k2 serving p:4, each holding a list.
//
//   - A registration on P's approved version 2 opens with the basis serving p2 and p:4, pinned to
//     that version, and one with no basis records the view fact on P.
//   - R's primary document at the version that marks p2 and p:4: 409 VIEW_HOLDS_REQUIREMENT.
//   - P's version answered with its markdown holding p2 and its blocks leaving it out: the daemon
//     counts no p2, so k1 serves no requirement of P, 409 VIEW_SERVES_OUTSIDE_BASIS.
//   - P's version given without its blocks, with no blocks key or as a build's 409 DOC_SCHEMA or
//     409 DOC_NEWER_CONTENT: 502 BLOCKS_UNREADABLE naming the version and Dispatch's answer, and
//     saying that a retry can pass once a roll of Dispatch ends and that otherwise Dispatch needs an
//     upgrade or the version a fix. P's version served as a stored file's bytes: 409
//     VERSION_STORED_FILE naming the version and P, and saying that no retry passes and that the
//     document needs a version written as Markdown. A failed request, a 503, is 502
//     DISPATCH_FAILED. Each refusal names P's document by its issue. None records anything.
//
// The fault is a reader of the version's Markdown with a block reader older than the Dispatch that
// wrote it: it drops p2, p:4, k1 and k2, so the first registration is refused
// BASIS_NO_REQUIREMENTS and R's own requirements read as none; and a reader of the Markdown counts
// the p2 the blocks leave out.
func TestTheGateBasisIsReadFromDispatchsBlocks(t *testing.T) {
	h, facts, statuses, architect := basisHarness(t, nil)
	const acme = "ACME-1"
	requirements := dispatchtest.VersionBlocksFixture(t, "requirements-holding-lists.json")
	checks := dispatchtest.VersionBlocksFixture(t, "checks-holding-lists.json")
	listed := versionAnswer{status: http.StatusOK, body: requirements}
	// served gives the world document's version the blocks the daemon's client reads from answer,
	// and the client's failed read as the fake's answer to every version read.
	served := func(document string, version int, answer versionAnswer) {
		t.Helper()
		blocks, err := servedBlocks(t, answer, document, version)
		if err != nil {
			statuses.planErr = err
		}
		statuses.withVersion(document, version, blocks...)
	}
	// listWorld is basisWorld with P as ACME-1, approved by the person at its latest version 2,
	// answered as p, and R's Verification document at version 1, holding the checks Dispatch served.
	listWorld := func(seq int64, p versionAnswer) {
		t.Helper()
		*statuses = basisWorld(seq)
		issue := statuses.issues[basisP]
		delete(statuses.issues, basisP)
		issue.Key = acme
		statuses.issues[acme] = issue
		statuses.withParent(basisR, acme)
		statuses.documents[pSpec], statuses.documents[pVerification] = acme, acme
		statuses.approvals[pSpec] = dispatch.Approval{State: "approved", LatestVersion: 2, Version: new(2), By: basisAlice, Seq: 21, At: basisApprovedAt}
		statuses.reviews[pSpec] = []dispatch.Review{{Version: 2, State: "approved", Actor: basisAlice, At: basisApprovedAt}}
		for i, artifact := range statuses.artifacts[basisR] {
			if artifact.ID == rVerification {
				statuses.artifacts[basisR][i].LatestVersion = 1
			}
		}
		served(rVerification, 1, versionAnswer{status: http.StatusOK, body: checks})
		served(pSpec, 2, p)
	}
	onP := func() map[string]any {
		body := basisBody(architect.grant(t))
		body["basisVersion"] = 2
		return body
	}

	t.Run("requirements and checks that hold a list", func(t *testing.T) {
		listWorld(600, listed)
		before := len(facts.recorded())
		if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", onP(), nil); recorder.Code != http.StatusOK {
			t.Fatalf("register on P's version 2 = %d: %s", recorder.Code, recorder.Body)
		}
		want := basisFact(600, architect)
		want.Basis.Issue, want.Basis.Version = acme, 2
		want.Basis.Serves = []string{"dispatch://ACME-1/spec#b-p2@v2", "dispatch://ACME-1/spec#b-p%3A4@v2"}
		want.ViewOf = acme
		if got := facts.recorded()[before:]; len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Fatalf("registration facts = %#v, want %#v", got, want)
		}

		listWorld(601, listed)
		before = len(facts.recorded())
		if recorder := h.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
			"grantId": architect.grant(t), "issue": basisR, "artifactId": rSpec, "version": 4,
		}, nil); recorder.Code != http.StatusOK {
			t.Fatalf("register with no basis = %d: %s", recorder.Code, recorder.Body)
		}
		if got := facts.recorded()[before:]; len(got) != 1 || got[0].(intake.GateRegistered).ViewOf != acme {
			t.Fatalf("registration facts = %#v, want one whose view fact names %s", got, acme)
		}
	})
	t.Run("R's own requirements that hold a list", func(t *testing.T) {
		listWorld(602, listed)
		statuses.approvals[rSpec] = dispatch.Approval{State: "draft", LatestVersion: 2}
		for i, artifact := range statuses.artifacts[basisR] {
			if artifact.ID == rSpec {
				statuses.artifacts[basisR][i].LatestVersion = 2
			}
		}
		served(rSpec, 2, listed)
		body := onP()
		body["version"] = 2
		refusal := refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", body, nil), http.StatusConflict, "VIEW_HOLDS_REQUIREMENT")
		if !strings.Contains(refusal, "spec at version 2 holds requirement block p2") {
			t.Fatalf("refusal = %q, want R's primary document named holding p2", refusal)
		}
	})
	t.Run("a requirement the markdown holds and the blocks leave out", func(t *testing.T) {
		listWorld(603, versionAnswer{status: http.StatusOK, body: dispatchtest.LeavingOut(t, requirements, "p2")})
		refusal := refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", onP(), nil), http.StatusConflict, "VIEW_SERVES_OUTSIDE_BASIS")
		if !strings.Contains(refusal, "check k1") || !strings.Contains(refusal, "(it marks p:4)") {
			t.Fatalf("refusal = %q, want k1's p2 named outside P's version 2, which marks p:4 alone", refusal)
		}
	})
	// passes is what BLOCKS_UNREADABLE tells the architect: a retry can pass once a roll of Dispatch
	// ends, and otherwise Dispatch needs an upgrade or the version a fix.
	passes := func(says ...string) []string {
		return append(says, "can pass once a roll of Dispatch ends", "Dispatch needs an upgrade", "the version needs a fix")
	}
	for index, tc := range []struct {
		name   string
		answer versionAnswer
		status int
		code   string
		says   []string
	}{
		{name: "a version Dispatch gives with no blocks key", answer: versionAnswer{status: http.StatusOK, body: dispatchtest.WithoutBlocks(t, requirements)},
			status: http.StatusBadGateway, code: "BLOCKS_UNREADABLE", says: passes("Dispatch gave version 2 of " + acme + "'s document " + pSpec + " without its blocks (Dispatch answered the document version without its blocks")},
		{name: "a version Dispatch serves as a stored file's bytes", answer: versionAnswer{status: http.StatusOK, body: requirements, attachment: true},
			status: http.StatusConflict, code: "VERSION_STORED_FILE", says: []string{"Dispatch serves version 2 of " + acme + "'s document " + pSpec + " as a stored file's bytes",
				"No retry passes: that document needs a version written as Markdown, and the gate can be registered once it has one"}},
		{name: "a version a build that reads no list in a requirement refuses", answer: versionAnswer{status: http.StatusConflict,
			body: dispatchtest.VersionBlocksFixture(t, "older-build-list-refusal.json")}, status: http.StatusBadGateway, code: "BLOCKS_UNREADABLE",
			says: passes("(409 DOC_SCHEMA: document is outside the Proof schema: ")},
		{name: "a version holding an element a build does not declare", answer: versionAnswer{status: http.StatusConflict,
			body: dispatchtest.VersionBlocksFixture(t, "older-build-newer-content.json")}, status: http.StatusBadGateway, code: "BLOCKS_UNREADABLE",
			says: passes("(409 DOC_NEWER_CONTENT: ")},
		{name: "a failed request", answer: versionAnswer{status: http.StatusServiceUnavailable,
			body: []byte(`{"code":"FILE_STORE_UNAVAILABLE","error":"the file store did not answer"}`)}, status: http.StatusBadGateway, code: "DISPATCH_FAILED", says: []string{"Dispatch read of version 2 of " + acme + "'s document " + pSpec + " failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listWorld(int64(604+index), tc.answer)
			before := len(facts.recorded())
			refusal := refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", onP(), nil), tc.status, tc.code)
			for _, words := range tc.says {
				if !strings.Contains(refusal, words) {
					t.Fatalf("refusal = %q, want it naming %q", refusal, words)
				}
			}
			if got := facts.recorded(); len(got) != before {
				t.Fatalf("the refused registration applied %#v, want nothing recorded", got[before:])
			}
		})
	}
}

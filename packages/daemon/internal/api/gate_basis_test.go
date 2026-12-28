package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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

func requirementBlocks(ids ...string) []dispatch.DocumentBlock {
	blocks := []dispatch.DocumentBlock{{ID: "note", Type: "callout", Attributes: map[string]string{}, Text: "A note that is no requirement."}}
	for _, id := range ids {
		blocks = append(blocks, requirementOf(id))
	}
	return blocks
}

func requirementOf(id string) dispatch.DocumentBlock {
	return dispatch.DocumentBlock{ID: id, Type: dispatch.RequirementBlockType, Attributes: map[string]string{}, Text: "**" + id + ".** A requirement."}
}

func checkBlockOf(id string, serves ...string) dispatch.DocumentBlock {
	attributes := map[string]string{"surface": "api"}
	if len(serves) > 0 {
		attributes["serves"] = strings.Join(serves, " ")
	}
	return dispatch.DocumentBlock{ID: id, Type: record.CheckBlockType, Attributes: attributes, Text: "A check."}
}

const p2 = "dispatch://LEGION-150/spec#b-p2"

const pParagraph = "dispatch://LEGION-150/spec#b-5d0c2a8e-3f61-4b7a-9e24-7c1d8f0b6a39"

func basisReason(n int) string {
	prefix := "R's check serves P2; both fresh reviews passed. "
	return prefix + strings.Repeat("é", n-utf8.RuneCountInString(prefix))
}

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

func liveTextPastApproval(world *statusRecorder) {
	world.withVersion(pSpec, 4, requirementBlocks("p1", "p3", "p:4", "p5")...)
}

func (r *statusRecorder) withParent(key, parent string) {
	issue := r.issues[key]
	issue.Parent = &parent
	r.issues[key] = issue
}

func basisBody(grant string) map[string]any {
	return map[string]any{
		"grantId": grant, "issue": basisR, "artifactId": rSpec, "version": 4,
		"basisArtifactId": pSpec, "basisVersion": 3, "reason": basisReason(reasonRunes),
	}
}

func basisHarness(t *testing.T, steps []record.DesignStep) (*harness, *factRecorder, *statusRecorder, liveClaim) {
	t.Helper()
	h, facts, statuses := newArchitectHarnessGating(t, steps, nil, nil)
	seedTree(t, h, basisR)
	return h, facts, statuses, newLiveClaim(t, h, basisR, claim.RoleArchitect)
}

func gateEventsOf(t *testing.T, h *harness, issue string) int {
	t.Helper()
	var count int
	if err := h.store.Pool().QueryRow(context.Background(),
		"select count(*) from processed_events where source = 'api' and event_id like $1", "gate:"+issue+":%").Scan(&count); err != nil {
		t.Fatalf("count the gate facts of %s: %v", issue, err)
	}
	return count
}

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

func TestBasisGateRefusals(t *testing.T) {
	t.Parallel()
	h, facts, statuses, architect := basisHarness(t, nil)
	ancestorsLine := func(by dispatch.Actor, kind string) []map[string]string {
		return []map[string]string{{"issue": basisP, "artifact": pSpec, "version": "3", "actor": by.Name(), "review_kind": kind, "read": "ancestor"}}
	}
	elsewhere := dispatch.Actor{Kind: "session", ID: "ses-elsewhere"}
	for index, tc := range []struct {
		name   string
		change func(world *statusRecorder, body map[string]any)
		record phase.Phase
		status int
		code   string
		says   []string
		lines  []map[string]string
	}{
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
		{name: "P's open request on a version approved by its parent", change: func(world *statusRecorder, body map[string]any) {
			gUnderP(world)
			parent := dispatch.Actor{Kind: "session", ID: "ses-parent"}
			world.approvals[pSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(4), By: parent, Kind: new("parent_owner"), AskID: "ask-parent-v4", WaitingOn: "human"}
			world.reviews[pSpec] = []dispatch.Review{{Version: 4, State: "approved", Actor: parent, Kind: new("parent_owner")}}
			body["basisVersion"] = 4
		}, status: http.StatusConflict, code: "BASIS_REQUEST_NOT_OPEN", says: []string{"open approval request ask-parent-v4 still waits on a person", "version 4 of LEGION-150's primary document", "approved by session:ses-parent"}},
		{name: "P's primary document with no requirement block", change: func(world *statusRecorder, _ map[string]any) {
			world.withVersion(pSpec, 3, requirementBlocks()...)
		}, status: http.StatusConflict, code: "BASIS_NO_REQUIREMENTS", says: []string{"version 3 marks no requirement block"}},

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

		{name: "a failed read of P's approved version", change: func(world *statusRecorder, _ map[string]any) {
			delete(world.plans, planVersion(pSpec, 3))
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED", says: []string{"version 3 of " + basisP + "'s document " + pSpec, "retry register_gate"}},
		{name: "P's approved version that Dispatch gives without its blocks", change: func(world *statusRecorder, _ map[string]any) {
			world.planErr = dispatch.ErrNoBlocks
		}, status: http.StatusBadGateway, code: "BLOCKS_UNREADABLE", says: []string{"Dispatch gave version 3 of " + basisP + "'s document " + pSpec + " without its blocks", "Nothing was recorded"}},
		{name: "a failed read of R's documents", change: func(world *statusRecorder, _ map[string]any) {
			world.artifactFails = map[string]error{basisR: errors.New("connection reset")}
		}, status: http.StatusBadGateway, code: "DISPATCH_FAILED", says: []string{"the documents of LEGION-208"}},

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

func TestBasisGateOpenings(t *testing.T) {
	t.Parallel()
	h, facts, statuses, architect := basisHarness(t, []record.DesignStep{record.DesignStepSpec})
	served := func(refs ...string) []string { return refs }
	for index, tc := range []struct {
		name   string
		change func(world *statusRecorder, body map[string]any)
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

func basisFact(seq int64, by liveClaim) intake.GateRegistered {
	return intake.GateRegistered{Issue: basisR, Step: record.DesignStepSpec, ArtifactID: rSpec, Version: 4, DispatchVersion: 4,
		Since: record.EventMark{Seq: seq}, By: by.token, Generation: treeGeneration,
		Basis: &record.GateBasis{Issue: basisP, ArtifactID: pSpec, Version: 3, Approval: record.EventMark{Seq: 21, At: basisApprovedAt},
			Approver: "user:alice", Serves: []string{"dispatch://LEGION-150/spec#b-p2@v3"}, Reason: basisReason(reasonRunes), Session: by.session},
		ViewOf: basisP}
}

func TestTheCriteriaStepsBasisGateIsTheAncestorsVerificationDocument(t *testing.T) {
	t.Parallel()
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

	body = basisBody(architect.grant(t))
	body["step"], body["artifactId"], body["version"] = "criteria", rVerification, 2
	refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", body, nil), http.StatusConflict, "GATE_STEP_DOCUMENT_MISMATCH")
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("the refused criteria registration applied %#v, want nothing more recorded", got[1:])
	}
}

func TestEveryGateRegistrationOfTheSpecStepRecordsItsViewFact(t *testing.T) {
	t.Parallel()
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
	checkGateRegistrationDispatchReads(t)
}

func checkGateRegistrationDispatchReads(t *testing.T) {
	t.Helper()
	const (
		ancestor       = "ACME-1"
		rootIssue      = "GET /api/v2/issues/LEGION-208?exclude=artifacts&include=requirements_as_nodes"
		unscopedRoot   = "GET /api/v2/issues/LEGION-208"
		ancestorIssue  = "GET /api/v2/issues/ACME-1?exclude=artifacts&include=requirements_as_nodes"
		rootApproval   = "GET /api/v1/artifacts/" + rSpec
		basisApproval  = "GET /api/v1/artifacts/" + pSpec
		rootReviews    = rootApproval + "/reviews"
		basisReviews   = basisApproval + "/reviews"
		basisBlocks    = basisApproval + "/versions/2?blocks=true"
		rootBlocks     = rootApproval + "/versions/4?blocks=true"
		criteriaBlocks = "GET /api/v1/artifacts/" + rVerification + "/versions/1?blocks=true"
		artifactList   = "GET /api/v1/issues/LEGION-208/artifacts"
		bodyMarker     = "SYNTHETIC-TEST-CREDENTIAL-review-body"
		codeMarker     = "SYNTHETIC_TEST_CREDENTIAL_FALLBACK_CODE"
		invalidID      = "SYNTHETIC-TEST-CREDENTIAL-document-id"
		invalidParent  = "SYNTHETIC-TEST-CREDENTIAL-parent-key"
	)
	requirements := dispatchtest.VersionBlocksFixture(t, "requirements-holding-lists.json")
	checks := dispatchtest.VersionBlocksFixture(t, "checks-holding-lists.json")
	const documents = `[{"id":"` + rSpec + `","kind":"doc","primary":true,"slug":"spec","versions":[{"number":4}]},` +
		`{"id":"` + rVerification + `","kind":"doc","role":"verification","slug":"verification-md","versions":[{"number":1}]}]`
	for _, row := range []struct {
		name         string
		onBasis      bool
		failGET      string
		rootFallback bool
		artifact     string
		version      int
		override     map[string]string
		requests     []string
		diagnosis    []string
	}{
		{
			name:     "valid parent and document IDs record the view",
			requests: []string{rootIssue, rootApproval, ancestorIssue, basisApproval, basisBlocks, artifactList, rootBlocks, criteriaBlocks},
		},
		{
			name:         "issue fallback keeps the upstream refusal code out of the log",
			rootFallback: true,
			failGET:      rootApproval,
			requests:     []string{rootIssue, unscopedRoot, rootApproval},
			diagnosis:    []string{regexp.QuoteMeta(rootApproval), `\bversion 4\b`, `\b503\b`},
			artifact:     rSpec,
			version:      4,
		},
		{
			name:      "basis approval fails for the requested basis version",
			onBasis:   true,
			failGET:   basisApproval,
			requests:  []string{rootIssue, rootApproval, rootReviews, basisApproval},
			diagnosis: []string{regexp.QuoteMeta(basisApproval), `\bversion 2\b`, `\b503\b`},
			artifact:  pSpec,
			version:   2,
		},
		{
			name:    "root review list fails for the requested version",
			failGET: rootReviews,
			override: map[string]string{rootApproval: `{"issue_key":"LEGION-208","primary":true,"slug":"spec",` +
				`"approval":{"state":"awaiting","latest_version":5,"version":3,"by":{"kind":"user","id":"alice"},"ask_id":"ask-r5","waiting_on":"human"}}`},
			requests:  []string{rootIssue, rootApproval, rootReviews},
			diagnosis: []string{regexp.QuoteMeta(rootReviews), `(?i)\bversion["=: ]+4\b`, `\b503\b`},
			artifact:  rSpec,
			version:   4,
		},
		{
			name:    "basis review list fails for the requested basis version",
			onBasis: true,
			failGET: basisReviews,
			override: map[string]string{basisApproval: `{"issue_key":"ACME-1","primary":true,"slug":"spec",` +
				`"approval":{"state":"awaiting","latest_version":2,"ask_id":"ask-p2","waiting_on":"human"}}`},
			requests:  []string{rootIssue, rootApproval, rootReviews, basisApproval, ancestorIssue, basisReviews},
			diagnosis: []string{regexp.QuoteMeta(basisReviews), `(?i)\b(basis_?)?version["=: ]+2\b`, `\b503\b`},
			artifact:  pSpec,
			version:   2,
		},
		{
			name:      "requirements read fails for the ancestor document version",
			failGET:   basisBlocks,
			requests:  []string{rootIssue, rootApproval, ancestorIssue, basisApproval, basisBlocks},
			diagnosis: []string{regexp.QuoteMeta(basisBlocks), `\bversion 2\b`, `\b503\b`},
			artifact:  pSpec,
			version:   2,
		},
		{
			name:      "view document read fails for its own version",
			failGET:   criteriaBlocks,
			requests:  []string{rootIssue, rootApproval, ancestorIssue, basisApproval, basisBlocks, artifactList, rootBlocks, criteriaBlocks},
			diagnosis: []string{regexp.QuoteMeta(criteriaBlocks), `\bversion 1\b`, `\b503\b`},
			artifact:  rVerification,
			version:   1,
		},
		{
			name:      "the artifact list supplies an invalid document ID",
			override:  map[string]string{artifactList: strings.Replace(documents, rSpec, invalidID, 1)},
			requests:  []string{rootIssue, rootApproval, ancestorIssue, basisApproval, basisBlocks, artifactList},
			diagnosis: []string{regexp.QuoteMeta(artifactList), `(?i)\b((artifact|document)[ _-]+(id|identifier)|UUID)\b`, `(?i)\b(invalid|malformed|not)\b`},
		},
		{
			name:      "an ancestor row supplies an invalid parent key",
			override:  map[string]string{ancestorIssue: `{"key":"ACME-1","status":"in_progress","labels":["legion"],"parent":"` + invalidParent + `"}`},
			requests:  []string{rootIssue, rootApproval, ancestorIssue},
			diagnosis: []string{regexp.QuoteMeta(ancestorIssue), `(?i)\bparent\b`, `(?i)\b(invalid|malformed|not)\b`},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			bodies := map[string]string{
				rootIssue:     `{"key":"LEGION-208","status":"in_progress","last_seq":453,"parent":"ACME-1","primary_artifact_id":"` + rSpec + `"}`,
				ancestorIssue: `{"key":"ACME-1","status":"in_progress","labels":["legion"],"primary_artifact_id":"` + pSpec + `"}`,
				rootApproval:  `{"issue_key":"LEGION-208","primary":true,"slug":"spec","approval":{"state":"draft","latest_version":4}}`,
				basisApproval: `{"issue_key":"ACME-1","primary":true,"slug":"spec",` +
					`"approval":{"state":"approved","latest_version":2,"version":2,"by":{"kind":"user","id":"alice"}}}`,
				rootReviews:    `[]`,
				basisBlocks:    string(requirements),
				rootBlocks:     `{"number":4,"markdown":"","blocks":[]}`,
				criteriaBlocks: string(checks),
				artifactList:   documents,
			}
			for route, body := range row.override {
				bodies[route] = body
			}
			if row.rootFallback {
				bodies[unscopedRoot] = bodies[rootIssue]
			}
			var mu sync.Mutex
			var requests []string
			httpServer := registrationDispatchServer(t, func(w http.ResponseWriter, r *http.Request) {
				request := r.Method + " " + r.URL.RequestURI()
				mu.Lock()
				if strings.Contains(request, invalidID) || strings.Contains(request, invalidParent) {
					requests = append(requests, "request followed the invalid identifier")
				} else {
					requests = append(requests, request)
				}
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case request == rootIssue && row.rootFallback:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"code":"` + codeMarker + `","error":"the scoped issue read is not served"}`))
					return
				case request == row.failGET:
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"upstream fixture included a credential ` + bodyMarker + `"}`))
					return
				}
				if body, ok := bodies[request]; ok {
					_, _ = w.Write([]byte(body))
				} else {
					w.WriteHeader(http.StatusBadGateway)
				}
			})
			var logged lockedLog
			log := slog.New(slog.NewTextHandler(&logged, nil))
			client := dispatch.New(httpServer.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-test-token", httpServer.Client().Transport), dispatch.Logs(log))
			h, facts, _ := newArchitectHarnessGating(t, []record.DesignStep{record.DesignStepSpec}, nil, nil, func(opts *Options) {
				opts.Dispatch, opts.Log = client, log
			})
			seedTree(t, h, basisR)
			architect := newLiveClaim(t, h, basisR, claim.RoleArchitect)
			body := map[string]any{"grantId": architect.grant(t), "issue": basisR, "artifactId": rSpec, "version": 4}
			if row.onBasis {
				body["basisArtifactId"], body["basisVersion"], body["reason"] = pSpec, 2, "The verification checks the ancestor's requirements."
			}
			answer := h.request(http.MethodPost, "/legion/v1/gates/register", body, nil)
			for _, marker := range []string{bodyMarker, codeMarker, invalidID, invalidParent} {
				assertDispatchValueOmitted(t, answer, &logged, marker)
			}
			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			if !slices.Equal(gotRequests, row.requests) {
				t.Errorf("Dispatch requests = %q, want %q", gotRequests, row.requests)
			}
			got := facts.recorded()
			if row.diagnosis != nil {
				refusal := refused(t, answer, http.StatusBadGateway, "DISPATCH_FAILED")
				warnings := logged.lines("level=WARN")
				wantWarnings := 1
				if row.rootFallback {
					wantWarnings++
					if len(warnings) > 0 && (!strings.Contains(warnings[0], rootIssue+": HTTP 404") ||
						!strings.Contains(warnings[0], `next_read="`+unscopedRoot+`"`)) {
						t.Errorf("fallback warning = %q, want the failed GET and status and the next GET", warnings[0])
					}
				}
				if len(warnings) != wantWarnings {
					t.Errorf("Dispatch warnings = %d, want %d", len(warnings), wantWarnings)
				}
				for _, pattern := range append([]string{`\bregister_gate\b`}, row.diagnosis...) {
					diagnostic := regexp.MustCompile(pattern)
					if !diagnostic.MatchString(refusal) {
						t.Errorf("refusal omits %s: %q", pattern, refusal)
					}
					if len(warnings) > 0 && !diagnostic.MatchString(warnings[len(warnings)-1]) {
						t.Errorf("diagnostic warning omits %s: %q", pattern, warnings[len(warnings)-1])
					}
				}
				if row.artifact != "" && len(warnings) > 0 {
					diagnosis := warnings[len(warnings)-1]
					if !strings.Contains(diagnosis, "artifact="+row.artifact) || !strings.Contains(diagnosis, fmt.Sprintf("version=%d", row.version)) {
						t.Errorf("diagnostic warning = %q, want structured artifact %s and version %d", diagnosis, row.artifact, row.version)
					}
				}
				if len(got) != 0 {
					t.Errorf("the registration applied %d facts, want none", len(got))
				}
				return
			}
			if answer.Code != http.StatusOK || len(got) != 1 {
				t.Fatalf("gate registration = %d %s with %d facts, want 200 and one fact", answer.Code, answer.Body, len(got))
			}
			if fact, ok := got[0].(intake.GateRegistered); !ok || fact.ViewOf != ancestor {
				t.Errorf("registration fact = %#v, want a view on %s", got[0], ancestor)
			}
		})
	}
}

func TestARegistrationWithNoBasisAfterOneOnABasisIsItsOwnFact(t *testing.T) {
	t.Parallel()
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

func pendingP(world *statusRecorder) {
	world.approvals[pSpec] = dispatch.Approval{State: "awaiting", LatestVersion: 4, Version: new(3), By: basisAlice, Seq: 21, At: basisApprovedAt,
		AskID: "ask-p4", WaitingOn: "human"}
	world.withVersion(pSpec, 4, requirementBlocks("p1", "p2", "p3", "p:4", "p5")...)
	world.withVersion(rVerification, 2, checkBlockOf("k1", "dispatch://LEGION-150/spec#b-p5@v4"))
}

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

func TestARegistrationOverAStepWhoseBasisMovedIsItsOwnFact(t *testing.T) {
	t.Parallel()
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
		facts []int
		waits bool
	}{
		{"no basis, a pending basis, no basis", []func(liveClaim) map[string]any{noBasis, pending, noBasis}, []int{1, 2, 3}, false},
		{"a pending basis, no basis, the pending basis again", []func(liveClaim) map[string]any{pending, noBasis, pending}, []int{1, 2, 3}, true},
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

func TestARegistrationOnAnAncestorAcceptedAfterItsReadIsRefused(t *testing.T) {
	t.Parallel()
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

type versionAnswer struct {
	status     int
	body       []byte
	attachment bool
}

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

func TestTheGateBasisIsReadFromDispatchsBlocks(t *testing.T) {
	t.Parallel()
	h, facts, statuses, architect := basisHarness(t, nil)
	const acme = "ACME-1"
	requirements := dispatchtest.VersionBlocksFixture(t, "requirements-holding-lists.json")
	checks := dispatchtest.VersionBlocksFixture(t, "checks-holding-lists.json")
	listed := versionAnswer{status: http.StatusOK, body: requirements}
	served := func(document string, version int, answer versionAnswer) {
		t.Helper()
		blocks, err := servedBlocks(t, answer, document, version)
		if err != nil {
			statuses.planErr = err
		}
		statuses.withVersion(document, version, blocks...)
	}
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

const (
	markedBasisDigest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	markedBasisNode   = "e1000000-0000-4000-8000-000000000001"
	markedMiddleNode  = "e1000000-0000-4000-8000-000000000002"
	markedChildNode   = "e1000000-0000-4000-8000-000000000003"
	markedCheckNode   = "e1000000-0000-4000-8000-000000000004"
	markedOutsideNode = "e1000000-0000-4000-8000-000000000005"
)

func markedSource(kind, id, ref string) map[string]any {
	return map[string]any{"kind": kind, "id": id, "ref": ref, "project": "LEGION"}
}

func markedNode(kind, id, state string, parent map[string]any) map[string]any {
	return map[string]any{"kind": kind, "id": id, "ref": "dispatch://" + kind + "/" + id, "state": state,
		"parent_kind": parent["kind"], "parent_id": parent["id"], "parent": parent,
		"text": "A specification node.", "rank": "U", "fields": map[string]string{}}
}

func markedAnswer(revision int, requirements, checks []map[string]any) map[string]any {
	if requirements == nil {
		requirements = []map[string]any{}
	}
	if checks == nil {
		checks = []map[string]any{}
	}
	return map[string]any{"revision": revision, "digest": markedBasisDigest, "requirements": requirements, "checks": checks}
}

func markedBasisResponses(ancestor, basisDoc string, middle bool, parent, target map[string]any) map[string]any {
	issue := func(key, doc, above string) map[string]any {
		return map[string]any{"key": key, "status": "in_progress", "parent": above, "labels": []string{"legion"},
			"primary_artifact_id": doc, "requirements_as_nodes": true, "last_seq": 600}
	}
	artifact := func(key, doc string, approval map[string]any) map[string]any {
		return map[string]any{"id": doc, "issue_key": key, "primary": true, "approval": approval}
	}
	const optedIn = "?exclude=artifacts&include=requirements_as_nodes"
	issuePath := func(key string) string { return "/api/v2/issues/" + key }
	artifactPath := dispatch.ArtifactPath
	approved := map[string]any{"state": "approved", "latest_version": 7, "version": 3, "query_revision": 42,
		"digest_owed": false, "content_sha256": markedBasisDigest, "current_sha256": markedBasisDigest,
		"by": map[string]string{"kind": "user", "id": "alice"}, "seq": 21, "at": basisApprovedAt.Format(time.RFC3339Nano)}
	comment := markedSource("comment", markedOutsideNode, "dispatch://"+ancestor+"/comment/"+markedOutsideNode)
	approvedNode := markedNode("requirement", markedBasisNode, "settled", comment)
	childNode := markedNode("requirement", markedChildNode, "proposed", parent)
	child := markedSource("requirement", markedChildNode, "dispatch://requirement/"+markedChildNode)
	check := markedNode("check", markedCheckNode, "settled", child)
	check["targets"], check["serves"] = []map[string]any{target}, []any{target["ref"]}
	draft := map[string]any{"state": "draft", "latest_version": 4}
	responses := map[string]any{
		issuePath(ancestor) + optedIn:                             issue(ancestor, basisDoc, ""),
		artifactPath(basisDoc):                                    artifact(ancestor, basisDoc, approved),
		issuePath(ancestor) + "/requirements?revision=42":         markedAnswer(42, []map[string]any{approvedNode}, nil),
		artifactPath(rSpec):                                       artifact(basisR, rSpec, draft),
		artifactPath(rSpec) + "/reviews":                          []any{},
		issuePath(basisR) + "/requirements?complete_targets=true": markedAnswer(50, []map[string]any{childNode}, []map[string]any{check}),
	}
	above := ancestor
	if middle {
		above = basisP
		responses[issuePath(basisP)+optedIn] = issue(basisP, pSpec, ancestor)
		responses[artifactPath(pSpec)] = artifact(basisP, pSpec, draft)
		middleNode := markedNode("requirement", markedMiddleNode, "settled",
			markedSource("requirement", markedBasisNode, "dispatch://requirement/"+markedBasisNode))
		responses[issuePath(basisP)+"/requirements"] = markedAnswer(48, []map[string]any{middleNode}, nil)
	}
	responses[issuePath(basisR)+optedIn] = issue(basisR, rSpec, above)
	return responses
}

func markedBasisHarness(t *testing.T, root string, responses map[string]any) (*harness, *factRecorder, liveClaim) {
	t.Helper()
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response, ok := responses[r.URL.RequestURI()]
		if r.Method != http.MethodGet || !ok {
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.RequestURI())
			http.Error(w, "unexpected request", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if answer, ok := response.(versionAnswer); ok {
			w.WriteHeader(answer.status)
			if _, err := w.Write(answer.body); err != nil {
				t.Errorf("write Dispatch response: %v", err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode Dispatch response: %v", err)
		}
	}))
	t.Cleanup(board.Close)
	h, facts, _ := newArchitectHarnessGating(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil, nil, func(opts *Options) {
		opts.Dispatch = dispatch.New(board.URL, DaemonAPIVersion(), dispatch.BearerTransport("dispatch-token", nil))
	})
	seedTree(t, h, root)
	return h, facts, newLiveClaim(t, h, root, claim.RoleArchitect)
}

func TestAMarkedParentAndChildRegisterWithNoVerificationDocument(t *testing.T) {
	t.Parallel()
	req := markedSource("requirement", markedBasisNode, "dispatch://requirement/"+markedBasisNode)
	t.Run("parent registers both steps on its primary approval", func(t *testing.T) {
		h, facts, architect := markedBasisHarness(t, basisP, markedBasisResponses(basisP, pSpec, false, req, req))
		for _, step := range []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria} {
			body := map[string]any{"grantId": architect.grant(t), "issue": basisP, "artifactId": pSpec, "version": 7, "step": step}
			if answer := h.request(http.MethodPost, "/legion/v1/gates/register", body, nil); answer.Code != http.StatusOK {
				t.Fatalf("register parent %s = %d: %s", step, answer.Code, answer.Body)
			}
		}
		got := facts.recorded()
		if len(got) != 2 {
			t.Fatalf("parent registration facts = %#v, want two", got)
		}
		for i, step := range []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria} {
			fact := got[i].(intake.GateRegistered)
			if fact.Step != step || fact.ArtifactID != pSpec || fact.Verdict == nil || !*fact.Verdict || fact.Basis != nil {
				t.Fatalf("parent %s registration = %+v, want its own standing primary approval", step, fact)
			}
		}
	})
	t.Run("child registers both steps on the parent's primary approval", func(t *testing.T) {
		responses := markedBasisResponses(basisP, pSpec, false, req, req)
		assertMarkedView(t, responses, basisP, pSpec, record.DesignStepSpec, record.DesignStepCriteria)
	})
}

func TestAChildRequirementUnderAnApprovedRequirementAndItsCheckOpenTheView(t *testing.T) {
	t.Parallel()
	parent := markedSource("requirement", markedBasisNode, "dispatch://requirement/"+markedBasisNode)
	child := markedSource("requirement", markedChildNode, "dispatch://requirement/"+markedChildNode)
	assertMarkedView(t, markedBasisResponses(basisP, pSpec, false, parent, child), basisP, pSpec, record.DesignStepSpec)
}

func TestAGrandchildRequirementReachesTheBasisThroughItsParentsRequirement(t *testing.T) {
	t.Parallel()
	parent := markedSource("requirement", markedMiddleNode, "dispatch://requirement/"+markedMiddleNode)
	child := markedSource("requirement", markedChildNode, "dispatch://requirement/"+markedChildNode)
	assertMarkedView(t, markedBasisResponses(basisG, gSpec, true, parent, child), basisG, gSpec, record.DesignStepSpec)
}

func assertMarkedView(t *testing.T, responses map[string]any, ancestor, basisDoc string, steps ...record.DesignStep) {
	t.Helper()
	h, facts, architect := markedBasisHarness(t, basisR, responses)
	for _, step := range steps {
		body := basisBody(architect.grant(t))
		body["basisArtifactId"], body["basisVersion"], body["step"] = basisDoc, 7, step
		if answer := h.request(http.MethodPost, "/legion/v1/gates/register", body, nil); answer.Code != http.StatusOK {
			t.Fatalf("register child %s = %d: %s", step, answer.Code, answer.Body)
		}
	}
	got := facts.recorded()
	if len(got) != len(steps) {
		t.Fatalf("child registration facts = %#v, want %d", got, len(steps))
	}
	for i, step := range steps {
		fact := got[i].(intake.GateRegistered)
		wantViewOf := ""
		if step == record.DesignStepSpec {
			wantViewOf = ancestor
		}
		if fact.Step != step || fact.ViewOf != wantViewOf || fact.Basis == nil || fact.Basis.Issue != ancestor ||
			fact.Basis.ArtifactID != basisDoc || fact.Basis.Version != 7 ||
			fact.Basis.Approval.Seq != 21 || !slices.Equal(fact.Basis.Serves, []string{"dispatch://requirement/" + markedBasisNode}) {
			t.Fatalf("child %s registration = %+v, basis %+v, want the ancestor's approved requirement", step, fact, fact.Basis)
		}
	}
}

func TestAMarkedChildsCheckServingAnotherIssueIsRefused(t *testing.T) {
	t.Parallel()
	parent := markedSource("requirement", markedBasisNode, "dispatch://requirement/"+markedBasisNode)
	unrelated := markedSource("requirement", markedOutsideNode, "dispatch://requirement/"+markedOutsideNode)
	responses := markedBasisResponses(basisP, pSpec, false, parent, parent)
	answer := responses["/api/v2/issues/"+basisR+"/requirements?complete_targets=true"].(map[string]any)
	check := answer["checks"].([]map[string]any)[0]
	check["targets"] = []map[string]any{parent, unrelated}
	check["serves"] = []any{parent["ref"], unrelated["ref"]}
	assertMarkedViewRefused(t, responses, "VIEW_SERVES_OUTSIDE_BASIS", http.StatusConflict)
}

func TestAChildRequirementUnderItsOwnCommentHasNoBasis(t *testing.T) {
	t.Parallel()
	parent := markedSource("comment", markedOutsideNode, "dispatch://"+basisR+"/comment/"+markedOutsideNode)
	child := markedSource("requirement", markedChildNode, "dispatch://requirement/"+markedChildNode)
	assertMarkedViewRefused(t, markedBasisResponses(basisP, pSpec, false, parent, child), "VIEW_SERVES_OUTSIDE_BASIS", http.StatusConflict)
}

func TestAMarkedBasisRefusesAMismatchedDigest(t *testing.T) {
	t.Parallel()
	req := markedSource("requirement", markedBasisNode, "dispatch://requirement/"+markedBasisNode)
	responses := markedBasisResponses(basisP, pSpec, false, req, req)
	responses["/api/v2/issues/"+basisP+"/requirements?revision=42"].(map[string]any)["digest"] = "a different digest"
	assertMarkedViewRefused(t, responses, "DISPATCH_FAILED", http.StatusBadGateway)
}

func assertMarkedViewRefused(t *testing.T, responses map[string]any, code string, status int) {
	t.Helper()
	h, facts, architect := markedBasisHarness(t, basisR, responses)
	body := basisBody(architect.grant(t))
	body["basisVersion"], body["step"] = 7, record.DesignStepSpec
	refused(t, h.request(http.MethodPost, "/legion/v1/gates/register", body, nil), status, code)
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("refused marked registration applied %#v", got)
	}
}

func TestAMarkedChildRegistersItsOwnDocumentAsAViewOfTheApprovedRevision(t *testing.T) {
	t.Parallel()
	parent := markedSource("requirement", markedBasisNode, "dispatch://requirement/"+markedBasisNode)
	child := markedSource("requirement", markedChildNode, "dispatch://requirement/"+markedChildNode)
	h, facts, architect := markedBasisHarness(t, basisR, markedBasisResponses(basisP, pSpec, false, parent, child))
	body := map[string]any{"grantId": architect.grant(t), "issue": basisR, "artifactId": rSpec, "version": 4, "step": "spec"}
	if answer := h.request(http.MethodPost, "/legion/v1/gates/register", body, nil); answer.Code != http.StatusOK {
		t.Fatalf("register with no named basis = %d: %s", answer.Code, answer.Body)
	}
	if got := facts.recorded(); len(got) != 1 || got[0].(intake.GateRegistered).ViewOf != basisP {
		t.Fatalf("registration facts = %#v, want an inferred view of %s", got, basisP)
	}
}

func TestAMarkedChildsViewRequiresASettledCheck(t *testing.T) {
	t.Parallel()
	req := markedSource("requirement", markedBasisNode, "dispatch://requirement/"+markedBasisNode)
	responses := markedBasisResponses(basisP, pSpec, false, req, req)
	answer := responses["/api/v2/issues/"+basisR+"/requirements?complete_targets=true"].(map[string]any)
	answer["checks"].([]map[string]any)[0]["state"] = "proposed"
	assertMarkedViewRefused(t, responses, "VIEW_NO_CHECK", http.StatusConflict)
}

func TestAMarkedChildsViewUsesTheBasisPlanTasksServesRelation(t *testing.T) {
	t.Parallel()
	const planDoc = "b1500000-0000-4000-8000-000000000003"
	const taskID = basisP + "/plan-md#work"
	parent := markedSource("block", taskID, "dispatch://"+basisP+"/artifact/plan-md#b-work")
	child := markedSource("requirement", markedChildNode, "dispatch://requirement/"+markedChildNode)
	for _, tc := range []struct {
		name, serves string
		allowed      bool
	}{
		{"serves the approved requirement", markedBasisNode, true},
		{"serves an unrelated requirement", markedOutsideNode, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			responses := markedBasisResponses(basisP, pSpec, false, parent, child)
			responses[dispatch.IssueArtifactsPath(basisP)] = []any{
				map[string]any{"id": planDoc, "slug": "plan-md", "kind": "doc", "versions": []map[string]int{{"number": 9}}},
			}
			servedRef := "dispatch://requirement/" + tc.serves
			markdown := ":::plan_task{#work serves=\"" + servedRef + "\"}\nDo the work.\n:::"
			responses[dispatch.ArtifactPath(planDoc)+"/versions/9?blocks=true"] = map[string]any{
				"number": 9, "markdown": markdown,
				"blocks": []any{map[string]any{"id": "work", "type": "plan_task", "from": 0, "to": len(markdown),
					"attributes": []map[string]string{{"name": "serves", "value": servedRef}}}},
			}
			if tc.allowed {
				assertMarkedView(t, responses, basisP, pSpec, record.DesignStepSpec)
			} else {
				assertMarkedViewRefused(t, responses, "VIEW_SERVES_OUTSIDE_BASIS", http.StatusConflict)
			}
		})
	}
}

func TestAMarkedChildsViewRefusesUnavailableCheckTargets(t *testing.T) {
	t.Parallel()
	req := markedSource("requirement", markedBasisNode, "dispatch://requirement/"+markedBasisNode)
	responses := markedBasisResponses(basisP, pSpec, false, req, req)
	responses["/api/v2/issues/"+basisR+"/requirements?complete_targets=true"] = versionAnswer{
		status: http.StatusNotFound, body: []byte(`{"code":"ISSUE_NOT_FOUND","error":"no issue"}`),
	}
	assertMarkedViewRefused(t, responses, "DISPATCH_FAILED", http.StatusBadGateway)
}

func TestAnUnmarkedIssueKeepsTheDocumentPath(t *testing.T) {
	t.Parallel()
	const ancestor = "ACME-1"
	const v2Root = "/api/v2/issues/" + basisR + "?exclude=artifacts"
	const v2Parent = "/api/v2/issues/" + ancestor + "?exclude=artifacts"
	const marker = "&include=requirements_as_nodes"
	refusal := versionAnswer{status: http.StatusBadRequest,
		body: []byte(`{"code":"INVALID_QUERY","error":"include takes children; \"requirements_as_nodes\" is none of them"}`)}
	responses := map[string]any{
		v2Root + marker:   refusal,
		v2Parent + marker: refusal,
		v2Root: map[string]any{"key": basisR, "status": "in_progress", "last_seq": 700, "parent": ancestor,
			"primary_artifact_id": rSpec, "verification_artifact_id": rVerification},
		v2Parent: map[string]any{"key": ancestor, "status": "in_progress", "labels": []string{"legion"},
			"primary_artifact_id": pSpec},
		dispatch.ArtifactPath(rSpec): map[string]any{"issue_key": basisR, "primary": true,
			"approval": map[string]any{"state": "draft", "latest_version": 4}},
		dispatch.ArtifactPath(rSpec) + "/reviews": []any{},
		dispatch.ArtifactPath(pSpec): map[string]any{"issue_key": ancestor, "primary": true,
			"approval": map[string]any{"state": "approved", "latest_version": 2, "version": 2,
				"by": map[string]string{"kind": "user", "id": "alice"}}},
		dispatch.ArtifactPath(pSpec) + "/versions/2?blocks=true": versionAnswer{status: http.StatusOK,
			body: dispatchtest.VersionBlocksFixture(t, "requirements-holding-lists.json")},
		dispatch.IssueArtifactsPath(basisR): []any{
			map[string]any{"id": rVerification, "kind": "doc", "role": "verification", "slug": "verification-md", "versions": []map[string]int{{"number": 1}}},
		},
		dispatch.ArtifactPath(rVerification) + "/versions/1?blocks=true": versionAnswer{status: http.StatusOK,
			body: dispatchtest.VersionBlocksFixture(t, "checks-holding-lists.json")},
	}
	h, facts, architect := markedBasisHarness(t, basisR, responses)
	body := basisBody(architect.grant(t))
	body["basisVersion"], body["step"] = 2, record.DesignStepSpec
	if answer := h.request(http.MethodPost, "/legion/v1/gates/register", body, nil); answer.Code != http.StatusOK {
		t.Fatalf("register with legacy Dispatch = %d: %s", answer.Code, answer.Body)
	}
	got := facts.recorded()
	if len(got) != 1 {
		t.Fatalf("legacy registration facts = %#v, want one gate registration", got)
	}
	fact := got[0].(intake.GateRegistered)
	want := []string{"dispatch://ACME-1/spec#b-p2@v2", "dispatch://ACME-1/spec#b-p%3A4@v2"}
	if fact.ViewOf != ancestor || fact.Basis == nil || !slices.Equal(fact.Basis.Serves, want) {
		t.Fatalf("legacy registration = %+v, basis %+v, want %s serving %q", fact, fact.Basis, ancestor, want)
	}
}

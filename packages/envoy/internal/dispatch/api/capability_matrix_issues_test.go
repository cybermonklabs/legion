package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	matrixIssues        = "MXISS"
	matrixIssuesPrivate = "MXISSP"
	matrixIssuesUnruled = "MXISSU"
	matrixIssuesProven  = "MXISSPR"
)

const (
	matrixRenamed = iota + 1
	matrixOwnP0
	matrixPriorityTwo
	matrixDoneParent
	matrixMovedUnderDone
	matrixPrivateChildParent
	matrixAssigned
	matrixLabelCap
	matrixOpenParent
	matrixFreeClaim
	matrixPersonClaim
	matrixSessionClaim
	matrixClosed
	matrixPersonRelease
	matrixSessionRelease
	matrixNearCopied
	matrixLinkedIssue
	matrixLinkedPull
	matrixLinkedElsewhere
	matrixActorClaim
	matrixActorRelease
	matrixMoved
	matrixLegionRoot
	matrixLegionChild
	matrixLegionLabelled
	matrixClosedChild
	matrixMovedClose
	matrixValidMoveClose
	matrixLabelCapMoved
	matrixLegionMovedClose
	matrixArchitectChild
	matrixDeepRoot
)

const matrixDeepBottom = matrixDeepRoot + parentDepthCap

const (
	matrixCascadeParent = matrixDeepBottom + 1 + iota
	matrixCascadeChild
	matrixUnlinkParent
	matrixUnlinkChild
)

const (
	matrixUnprovenArchitectRoot = iota + 1
	matrixUnprovenArchitectChild
	matrixProvenArchitectRoot
	matrixProvenArchitectChild
)

func matrixProvenIssue(number int) string {
	return matrixIssuesProven + "-" + strconv.Itoa(number)
}

const (
	matrixUnruledParent = iota + 1
	matrixUnruledParentChild
	matrixUnruledClosed
	matrixUnruledClosedChild
	matrixUnruledDone
	matrixUnruledMoved
	matrixUnruledChecksParent
	matrixUnruledChecksStatusChange
	matrixUnruledUnmergedStatusChange
	matrixUnruledChecksClose
	matrixUnruledUnverifiedClose
	matrixUnruledBasisMoves
	matrixUnruledPassingStatusChange
	matrixUnruledPassingClose
	matrixUnruledUnreadStatusChange
	matrixUnruledUnreadClose
)

func matrixUnruledIssue(number int) string {
	return matrixIssuesUnruled + "-" + strconv.Itoa(number)
}

const (
	matrixCloseChecksRepo = "acme/matrix-close-checks"
	matrixElsewhereRepo   = "acme/matrix-elsewhere"
)

var (
	matrixCloseCheck       = ciCheckBlock("k1", `when="before_merge" `+ciCheckOrdinary)
	matrixUnreadCloseCheck = ciCheckBlock("k1", `when="after_merge" `+ciCheckOrdinary)
)

const (
	matrixTwiceLinkedRepo, matrixTwiceLinkedNumber = "acme/matrix", "7"
	matrixLinkedRef                                = "acme/matrix#9"
)

func matrixIssue(number int) string {
	return matrixIssues + "-" + strconv.Itoa(number)
}

var (
	matrixClaimPerson  = model.Actor{Kind: "user", ID: "matrix-claim-holder"}
	matrixClaimSession = model.Actor{Kind: "session", ID: "ses_matrix_claim_holder"}
)

const matrixNearCopiedTitle = "Rotate the signing keys of the matrix deployment every week"

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "issues",
	private: matrixIssuesPrivate,
	public:  matrixIssues,
	options: func(*testing.T) testServerOptions {
		return testServerOptions{parentStatusRuleProjects: []string{matrixIssues, matrixIssuesProven}, issueCreateScope: true}
	},
	fill:  fillCapabilityMatrixIssues,
	cases: capabilityMatrixIssuesCases,
	apart: []string{"dispatch_issue_update", "dispatch_claim"},
})

func TestCapabilityMatrixIssues(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "issues")
}

func TestCapabilityMatrixIssueUpdates(t *testing.T) {
	t.Parallel()
	runCapabilityMatrixApart(t, "issues", "dispatch_issue_update")
}

func TestCapabilityMatrixIssueClaims(t *testing.T) {
	t.Parallel()
	runCapabilityMatrixApart(t, "issues", "dispatch_claim")
}

func TestACloseWhoseCheckCannotBeReadIsAnsweredUnreadableByItsCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), capabilityMatrixFamilies["issues"], "browser")
	closes := 0
	for _, each := range capabilityMatrixIssuesCases {
		if matrixWantOf(each, rig.class).status != http.StatusServiceUnavailable {
			continue
		}
		closes++
		call := rig.makeCall(t, rig.class, each.tool, callArguments(each.targets, each.policy), nil)
		if call.status != http.StatusServiceUnavailable || call.code != closeCheckUnreadable {
			t.Errorf("%s on %s: the call answered %d %s, want 503 %s", each.tool, each.state, call.status, call.body, closeCheckUnreadable)
		}
	}
	if closes != 2 {
		t.Errorf("%d cases of the issues family close an issue whose check cannot be read, want 2: a status change and an update", closes)
	}
}

type capabilityCloseLiveDocument struct {
	docs.API
	artifact string
	reads    atomic.Int64
}

func (d *capabilityCloseLiveDocument) Text(ctx context.Context, artifact string) (string, error) {
	if artifact == d.artifact {
		d.reads.Add(1)
		return "", docs.ErrServiceUnavailable
	}
	return d.API.Text(ctx, artifact)
}

func TestCapabilityCloseChecksReadStoredPlanRefusalsBeforeOutsideState(t *testing.T) {
	t.Parallel()
	fixture := capabilityMatrixFixture(t)
	issue := matrixUnruledIssue(matrixUnruledChecksStatusChange)
	for _, row := range []struct {
		name              string
		approved          bool
		emptyVerification bool
		malformedPlan     bool
		newerVerification bool
		want              matrixWant
		status            int
		code              string
		cases             []capabilityMatrixCase
	}{
		{name: "missing-selected-version", approved: true, want: wantDenied("NOT_FOUND"), status: http.StatusNotFound, code: "NOT_FOUND",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-a-missing-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-a-missing-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
		{name: "empty-approved-verification-still-loads-results", approved: true, emptyVerification: true,
			want: wantDenied("NOT_FOUND"), status: http.StatusNotFound, code: "NOT_FOUND",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-empty-approved-checks-and-a-missing-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-empty-approved-checks-and-a-missing-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
		{name: "malformed-selected-version", approved: true, malformedPlan: true,
			want: wantDenied("INVALID_MARKDOWN"), status: http.StatusBadRequest, code: "INVALID_MARKDOWN",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-a-malformed-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-a-malformed-selected-plan-version",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
		{name: "approved-verification-before-selected-plan", approved: true, newerVerification: true,
			want: wantDenied("DOC_NEWER_CONTENT"), status: http.StatusConflict, code: "DOC_NEWER_CONTENT",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-an-unreadable-approved-verification-before-its-selected-plan",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-an-unreadable-approved-verification-before-its-selected-plan",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
		{name: "live-verification-before-selected-plan", want: wantCloseChecksAtCall(http.StatusServiceUnavailable),
			status: http.StatusServiceUnavailable, code: "DOC_SERVICE_UNAVAILABLE",
			cases: []capabilityMatrixCase{
				{tool: "dispatch_issue_update", state: "close-with-a-live-verification-before-its-selected-plan",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done"}},
				{tool: "dispatch_issue_update", state: "status-change-with-a-live-verification-before-its-selected-plan",
					targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true}},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, fixture, capabilityMatrixFamilies["issues"], "browser")
			var documents []*capabilityCloseLiveDocument
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				var verification, planArtifact string
				var planVersion int
				if err := twin.database.Pool.QueryRow(t.Context(), `
					select id::text from artifacts where issue_key = $1 and slug = 'verification-md'`, issue).Scan(&verification); err != nil {
					t.Fatalf("read the close's Verification: %v", err)
				}
				if row.approved {
					requireTaken(t, "approve the close's Verification", twin.serve(rig.class.request(t, http.MethodPost,
						"/api/v1/artifacts/"+verification+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
				}
				publishRoleHolders(t, twin.handler, issue, []issueRoleHolder{{Role: "reviewer", Session: brokerTestSession}})
				result := recordResultAsSession(t, twin.handler, issue, brokerTestSession,
					resultBody("k1", "pass", fmt.Sprintf("%040d", matrixUnruledChecksStatusChange), map[string]any{"role": "reviewer"}))
				if result.Role != "reviewer" || result.CheckArtifactID != verification {
					t.Fatalf("the reviewer fixture recorded %+v, want the reviewer's result on Verification %s", result, verification)
				}
				seedExec(t, twin.database, "the reviewer's persisted absent-job result", `
					update check_results set ci_absent = true, commit_repo = $2 where id = $1::uuid`, result.ID, matrixCloseChecksRepo)
				if absent := countRows(t, twin.database, `select count(*) from check_results
					where id = $1::uuid and role = 'reviewer' and ci_absent and commit_repo = $2`,
					result.ID, matrixCloseChecksRepo); absent != 1 {
					t.Fatalf("the fixture holds %d absent-job reviewer results, want one", absent)
				}
				if err := twin.database.Pool.QueryRow(t.Context(), `
					select a.id::text, v.number from artifacts a join artifact_versions v on v.artifact_id = a.id
					where a.issue_key = $1 and a.is_primary order by v.number desc limit 1`, issue).Scan(&planArtifact, &planVersion); err != nil {
					t.Fatalf("read a stored document for the selected plan: %v", err)
				}
				if !row.malformedPlan {
					planVersion++
				}
				putPlanRecordOK(t, twin.handler, issue, capabilityMissingID, map[string]any{
					"actor": daemonSessionOf(matrixIssuesUnruled), "generation": 1, "source": "owner",
					"artifact_id": planArtifact, "version": planVersion,
					"tasks": []map[string]any{{"id": "default", "steps": []string{"checker", "reviewer"}}},
				})
				if row.malformedPlan {
					seedExec(t, twin.database, "the selected plan's malformed stored block pointer", `
						update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2`,
						planArtifact, planVersion, ":::plan_task{#default needs=\"not-a-block-reference\"}\nVerify the change.\n:::\n")
				}
				if row.emptyVerification {
					seedExec(t, twin.database, "the approved prose-only Verification retaining a historical result", `
						update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 1`,
						verification, "# Verification\n\nNo checks remain applicable.\n")
				}
				if row.newerVerification {
					seedExec(t, twin.database, "the approved Verification's unreadable schema", `
						insert into artifact_version_forms (version_id, schema_version)
						select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 1
						on conflict (version_id) do update set schema_version = excluded.schema_version`, verification, pmdoc.SchemaVersion()+1)
				}
				document := &capabilityCloseLiveDocument{API: twin.served.deps.Docs, artifact: verification}
				twin.served.deps.Docs = document
				documents = append(documents, document)
			}
			for _, each := range row.cases {
				t.Run(each.state, func(t *testing.T) {
					answer := rig.tracedAsk(t, rig.class, each.tool, each.targets, each.policy)
					step := oneStep(t, each.state, answer)
					if answer.Command != "dispatch_issue_update" || answer.Decision != row.want.verdict || len(answer.Gaps) != 0 ||
						step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+issue ||
						step.Verdict != row.want.verdict || step.Reason != row.want.reason || step.Code != row.want.code || step.Input != "" ||
						step.Message == "" || row.want.reason == "RULE_AT_CALL" &&
						!strings.HasPrefix(step.Message, "the close reads its live Verification document through the documents service before stored results; ") {
						t.Errorf("the close capability answered %+v, want %s at PATCH /api/v2/issues/%s with the live-document boundary for an unapproved Verification", answer, row.want, issue)
					}
					if reads := documents[0].reads.Load(); reads != 0 {
						t.Fatalf("the capability read live Verification %d times, want none", reads)
					}
					call := rig.makeCall(t, rig.class, each.tool, callArguments(each.targets, each.policy), nil)
					if call.status != row.status || call.code != row.code {
						t.Fatalf("the paired close answered %d %s, want %d %s", call.status, call.body, row.status, row.code)
					}
					requireStepAsCall(t, each.state, step, call, row.want)
					if reads := documents[1].reads.Load(); row.approved && reads != 0 || !row.approved && reads == 0 {
						t.Errorf("the paired close read live Verification %d times with approval=%t", reads, row.approved)
					}
				})
			}
		})
	}
}

func TestCapabilityClosePreflightRedactsUnreadableDerivedChildren(t *testing.T) {
	t.Parallel()
	fixture := capabilityMatrixFixture(t)
	parent, child := matrixIssue(matrixPrivateChildParent), matrixIssuesPrivate+"-1"
	for _, row := range []struct {
		name          string
		document      bool
		approved      bool
		newer         bool
		managed       bool
		staleSequence bool
		status        int
		code          string
	}{
		{name: "no-verification", status: http.StatusOK},
		{name: "live-verification", document: true, status: http.StatusConflict, code: "ISSUE_CHECKS_NOT_PASSING"},
		{name: "approved-verification", document: true, approved: true, status: http.StatusConflict, code: "ISSUE_CHECKS_NOT_PASSING"},
		{name: "unreadable-approved-verification", document: true, approved: true, newer: true, status: http.StatusConflict, code: "DOC_NEWER_CONTENT"},
		{name: "legion-managed-child-before-verification", managed: true, status: http.StatusForbidden, code: "STATUS_WRITE_NOT_PERMITTED"},
		{name: "named-stale-sequence-before-hidden-child", managed: true, staleSequence: true, status: http.StatusConflict, code: "ISSUE_CHANGED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			family := capabilityMatrixFamilies["issues"]
			if row.managed {
				options := family.options
				family.options = func(t *testing.T) testServerOptions {
					serving := options(t)
					serving.parentStatusRuleProjects = append(serving.parentStatusRuleProjects, matrixIssuesPrivate)
					return serving
				}
			}
			rig := newCapabilityMatrixRig(t, fixture, family, "project-scoped-unseen")
			browser := rig.capabilityRig.class(t, "browser")
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				if row.managed {
					seedExec(t, twin.database, "the private child's own Legion label", `
						update issues set labels = array_append(labels, $2) where key = $1`, child, legion.Label)
				}
				seedExec(t, twin.database, "the private child's Verification gate", `
					update projects set gated_steps = $2 where key = $1`, matrixIssuesPrivate, []string{model.GatedStepCriteria})
				writePullRequestHeads(t, twin.database, pullRequestHead{
					repo: matrixCloseChecksRepo, number: 901, state: "merged", issue: child, mergedAt: &mergedHeadsAt,
				})
				if row.document {
					uploaded := twin.serve(browser.request(t, http.MethodPost, "/api/v1/issues/"+child+"/artifacts",
						map[string]any{"name": "verification.md", "content": matrixCloseCheck}))
					requireTaken(t, "upload the private child's Verification", uploaded, http.StatusCreated)
					document := decodeBody[uploadedArtifact](t, uploaded)
					if row.approved {
						requireTaken(t, "approve the private child's Verification", twin.serve(browser.request(t, http.MethodPost,
							"/api/v1/artifacts/"+document.Artifact.ID+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
					}
					awaitSettled(t, twin.database, document.Artifact.ID)
					if row.newer {
						seedExec(t, twin.database, "the private child's unreadable approved schema", `
							insert into artifact_version_forms (version_id, schema_version)
							select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 1
							on conflict (version_id) do update set schema_version = excluded.schema_version`,
							document.Artifact.ID, pmdoc.SchemaVersion()+1)
					}
				}
				requireTaken(t, "read the public named parent", twin.serve(rig.class.request(t, http.MethodGet,
					"/api/v2/issues/"+parent, nil)), http.StatusOK)
				requireTaken(t, "withhold the private derived child", twin.serve(rig.class.request(t, http.MethodGet,
					"/api/v2/issues/"+child, nil)), http.StatusNotFound)
			}
			targets := map[string]string{"issue": parent}
			policy := map[string]any{"status": "done", "include_children": true}
			if row.staleSequence {
				policy["expected_sequence"] = 0
			}
			answer := rig.tracedAsk(t, rig.class, "dispatch_issue_update", targets, policy)
			if answer.Command != "dispatch_issue_update" {
				t.Errorf("the derived close names command %q, want dispatch_issue_update", answer.Command)
			}
			step := oneStep(t, row.name, answer)
			want := wantTargetWritable()
			if row.staleSequence {
				want = wantDenied("ISSUE_CHANGED")
				if answer.Decision != "denied" || len(answer.Gaps) != 0 || step.Verdict != "denied" ||
					step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+parent ||
					step.Code != "ISSUE_CHANGED" || step.Reason != "" || step.Input != "" {
					t.Errorf("the named stale-sequence capability answered %+v, want denied ISSUE_CHANGED before derived-child visibility", answer)
				}
			} else {
				requireUnreadableStep(t, "the private child's close preflight", answer, http.MethodPatch, "/api/v2/issues/{key}")
			}
			call := rig.makeCall(t, rig.class, "dispatch_issue_update", callArguments(targets, policy), nil)
			if call.method != http.MethodPatch || call.path != "/api/v2/issues/"+parent || call.status != row.status || call.code != row.code {
				t.Fatalf("the paired derived close took %s %s and answered %d %s, want PATCH /api/v2/issues/%s answering %d %s",
					call.method, call.path, call.status, call.body, parent, row.status, row.code)
			}
			if row.managed && !row.staleSequence && !strings.Contains(call.body, child+" stays ") {
				t.Errorf("the paired write did not retain its derived-child authorization refusal: %s", call.body)
			}
			requireStepAsCall(t, row.name, step, call, want)
		})
	}
}

func TestCapabilityApprovedEmptyChecksContinueToLaterRules(t *testing.T) {
	t.Parallel()
	fixture := capabilityMatrixFixture(t)
	for _, row := range []struct {
		name, issue string
		children    bool
		want        matrixWant
		status      int
		code        string
	}{
		{name: "later-parent-status-conflict", issue: matrixIssue(matrixDeepRoot + 1),
			want: wantDenied("PARENT_STATUS_CONFLICT"), status: http.StatusConflict, code: "PARENT_STATUS_CONFLICT"},
		{name: "close-with-no-later-refusal", issue: matrixIssue(matrixDeepBottom), want: wantAllowed(), status: http.StatusOK},
		{name: "status-change-with-no-later-refusal", issue: matrixIssue(matrixDeepBottom), children: true, want: wantAllowed(), status: http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, fixture, capabilityMatrixFamilies["issues"], "browser")
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				uploaded := twin.serve(rig.class.request(t, http.MethodPost, "/api/v1/issues/"+row.issue+"/artifacts",
					map[string]any{"name": "verification.md", "content": "# Verification\n\nNo automated checks apply.\n"}))
				requireTaken(t, "upload prose-only Verification", uploaded, http.StatusCreated)
				document := decodeBody[uploadedArtifact](t, uploaded)
				requireTaken(t, "approve prose-only Verification", twin.serve(rig.class.request(t, http.MethodPost,
					"/api/v1/artifacts/"+document.Artifact.ID+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
				awaitSettled(t, twin.database, document.Artifact.ID)
				writePullRequestHeads(t, twin.database, pullRequestHead{
					repo: matrixCloseChecksRepo, number: 902, state: "merged", issue: row.issue, mergedAt: &mergedHeadsAt,
				})
			}
			targets := map[string]string{"issue": row.issue}
			policy := map[string]any{"status": "done"}
			if row.children {
				policy["include_children"] = true
			}
			answer := rig.tracedAsk(t, rig.class, "dispatch_issue_update", targets, policy)
			step := oneStep(t, row.name, answer)
			if answer.Command != "dispatch_issue_update" || answer.Decision != row.want.verdict || len(answer.Gaps) != 0 ||
				step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+row.issue ||
				step.Verdict != row.want.verdict || step.Reason != "" || step.Code != row.want.code || step.Input != "" ||
				row.want.verdict == "allowed" && step.Message != "" {
				t.Errorf("the approved empty close capability answered %+v, want %s at PATCH /api/v2/issues/%s", answer, row.want, row.issue)
			}
			call := rig.makeCall(t, rig.class, "dispatch_issue_update", callArguments(targets, policy), nil)
			if call.method != http.MethodPatch || call.path != "/api/v2/issues/"+row.issue || call.status != row.status || call.code != row.code {
				t.Fatalf("the paired empty close took %s %s and answered %d %s, want PATCH /api/v2/issues/%s answering %d %s",
					call.method, call.path, call.status, call.body, row.issue, row.status, row.code)
			}
			requireStepAsCall(t, row.name, step, call, row.want)
		})
	}
}

const matrixOutsideAssignee = "matrix-outside-assignee@example.com"

var matrixRestrictedAssignee = capabilityMatrixCase{tool: "dispatch_issue_update", state: "assignee-outside-a-restricted-members-project",
	targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"assignee": matrixOutsideAssignee},
	want: matrixIssuesWant(wantAllowed(), nil), restricted: new(wantDenied("ASSIGNEE_NOT_ALLOWED"))}

func TestCapabilityRestrictedMemberAssignsOnlyThePeopleOfItsProject(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"project-scoped", "project-scoped-restricted"} {
		t.Run(class, func(t *testing.T) {
			t.Parallel()
			rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), capabilityMatrixFamilies["issues"], class)
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				seedMember(t, twin.database, twin.deps, matrixRestrictedPerson, string(model.MemberRestricted), matrixIssues)
				seedMember(t, twin.database, twin.deps, matrixOutsideAssignee, "full", "")
			}
			rig.run(t, matrixRestrictedAssignee)
		})
	}
}

func fillCapabilityMatrixIssues(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixIssues, matrixIssuesPrivate, matrixIssuesUnruled, matrixIssuesProven} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	labels := make([]string, contracts.MaxIssueLabels)
	for index := range labels {
		labels[index] = fmt.Sprintf("matrix-label-%02d", index)
	}
	for number, issue := range []map[string]any{
		matrixRenamed:            {"title": "The issue the matrix renames"},
		matrixOwnP0:              {"title": "An issue whose own priority is 0", "priority": 0},
		matrixPriorityTwo:        {"title": "An issue whose own priority is 2", "priority": 2},
		matrixDoneParent:         {"title": "A parent the matrix closes"},
		matrixMovedUnderDone:     {"title": "An issue the matrix moves under a done parent"},
		matrixPrivateChildParent: {"title": "A parent of an open child of a private project"},
		matrixAssigned:           {"title": "An issue the matrix assigns"},
		matrixLabelCap:           {"title": "An issue that holds the label cap", "labels": labels},
		matrixOpenParent:         {"title": "An open parent the matrix files under"},
		matrixFreeClaim:          {"title": "An issue nobody claims"},
		matrixPersonClaim:        {"title": "An issue a person claimed"},
		matrixSessionClaim:       {"title": "An issue a session claimed"},
		matrixClosed:             {"title": "An issue the matrix closes"},
		matrixPersonRelease:      {"title": "A person's claim the matrix releases"},
		matrixSessionRelease:     {"title": "A session's claim the matrix releases"},
		matrixNearCopied:         {"title": matrixNearCopiedTitle},
		matrixLinkedIssue:        {"title": "An issue that links a GitHub issue"},
		matrixLinkedPull:         {"title": "An issue that links the pull request of the same number"},
		matrixLinkedElsewhere:    {"title": "An issue that links the GitHub issue another project imports"},
		matrixActorClaim:         {"title": "An issue a claim naming another session asks about"},
		matrixActorRelease:       {"title": "An issue a release naming another session asks about"},
		matrixMoved:              {"title": "An issue the matrix moves on the board"},
		matrixLegionRoot:         {"title": "The root of a tree Legion runs", "labels": []string{legion.Label}},
		matrixLegionChild:        {"title": "A child Legion runs", "parent": matrixIssue(matrixLegionRoot)},
		matrixLegionLabelled:     {"title": "An issue that carries the legion label", "labels": []string{legion.Label}},
		matrixClosedChild:        {"title": "A closed child the matrix reopens", "parent": matrixIssue(matrixOpenParent)},
		matrixMovedClose:         {"title": "An issue the matrix closes at priority 0 with a move next to itself"},
		matrixValidMoveClose:     {"title": "An issue the matrix closes with a move to a valid place"},
		matrixLabelCapMoved:      {"title": "An issue that holds the label cap, moved under a done parent", "labels": labels},
		matrixLegionMovedClose:   {"title": "An issue that carries the legion label, closed with a move and its labels replaced", "labels": []string{legion.Label}},
		matrixArchitectChild:     {"title": "An unstarted child whose architect was published without daemon proof", "parent": matrixIssue(matrixLegionRoot)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssues, true
		if created := createdIssue(t, "file "+matrixIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixIssue(number))
		}
	}
	for number := matrixDeepRoot; number <= matrixDeepBottom; number++ {
		issue := map[string]any{"project": matrixIssues, "title": fmt.Sprintf("Level %d of a deep chain", number-matrixDeepRoot), "force": true}
		if number > matrixDeepRoot {
			issue["parent"] = matrixIssue(number - 1)
		}
		if created := createdIssue(t, "file "+matrixIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixIssue(number))
		}
	}
	for _, each := range []struct {
		number int
		issue  map[string]any
	}{
		{matrixCascadeParent, map[string]any{"title": "A parent the matrix closes with its open child"}},
		{matrixCascadeChild, map[string]any{"title": "An open child its parent's close closes", "parent": matrixIssue(matrixCascadeParent)}},
		{matrixUnlinkParent, map[string]any{"title": "A parent the matrix closes after it unlinks its open child"}},
		{matrixUnlinkChild, map[string]any{"title": "An open child its parent's close unlinks", "parent": matrixIssue(matrixUnlinkParent)}},
	} {
		each.issue["project"], each.issue["force"] = matrixIssues, true
		if created := createdIssue(t, "file "+matrixIssue(each.number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", each.issue)); created.Key != matrixIssue(each.number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixIssue(each.number))
		}
	}
	uploadDocument(t, fill.handler, "/api/v1/issues/"+matrixIssue(matrixAssigned), "verification.md", matrixCloseCheck)
	createdIssue(t, "file the private child", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixIssuesPrivate, "title": "An open child of a private project", "parent": matrixIssue(matrixPrivateChildParent), "force": true,
	}))
	for number, issue := range []map[string]any{
		matrixUnruledParent:       {"title": "A parent the matrix closes with its child where the rule does not hold"},
		matrixUnruledParentChild:  {"title": "An open child closed with its parent", "parent": matrixUnruledIssue(matrixUnruledParent)},
		matrixUnruledClosed:       {"title": "A parent the matrix closes over its open child"},
		matrixUnruledClosedChild:  {"title": "An open child its parent's close leaves open", "parent": matrixUnruledIssue(matrixUnruledClosed)},
		matrixUnruledDone:         {"title": "A done parent where the rule does not hold"},
		matrixUnruledMoved:        {"title": "An issue the matrix moves under a done parent where the rule does not hold"},
		matrixUnruledChecksParent: {"title": "A parent whose merged child's Verification check has no result"},
		matrixUnruledChecksStatusChange: {"title": "A merged issue whose Verification check has no result, which a status change closes",
			"parent": matrixUnruledIssue(matrixUnruledChecksParent)},
		matrixUnruledUnmergedStatusChange: {"title": "An issue with a Verification check and no merged pull request, which a status change closes"},
		matrixUnruledChecksClose:          {"title": "A merged issue whose Verification check has no result, which an update closes"},
		matrixUnruledUnverifiedClose:      {"title": "A merged issue with no Verification document, which an update closes"},
		matrixUnruledBasisMoves: {"title": "An issue that links a merged pull request of its own repository and holds a Verification check",
			"repo": matrixCloseChecksRepo},
		matrixUnruledPassingStatusChange: {"title": "A merged issue whose Verification check passes, which a status change closes"},
		matrixUnruledPassingClose:        {"title": "A merged issue whose Verification check passes, which an update closes"},
		matrixUnruledUnreadStatusChange: {"title": "A merged issue whose Verification check Dispatch cannot read, which a status change closes",
			"repo": matrixCloseChecksRepo},
		matrixUnruledUnreadClose: {"title": "A merged issue whose Verification check Dispatch cannot read, which an update closes",
			"repo": matrixCloseChecksRepo},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssuesUnruled, true
		if created := createdIssue(t, "file "+matrixUnruledIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixUnruledIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixUnruledIssue(number))
		}
	}
	for number, check := range map[int]string{
		matrixUnruledChecksStatusChange: matrixCloseCheck, matrixUnruledUnmergedStatusChange: matrixCloseCheck, matrixUnruledChecksClose: matrixCloseCheck,
		matrixUnruledPassingStatusChange: matrixCloseCheck, matrixUnruledPassingClose: matrixCloseCheck,
		matrixUnruledUnreadStatusChange: matrixUnreadCloseCheck, matrixUnruledUnreadClose: matrixUnreadCloseCheck,
	} {
		uploadDocument(t, fill.handler, "/api/v1/issues/"+matrixUnruledIssue(number), "verification.md", check)
	}
	for _, number := range []int{matrixUnruledChecksStatusChange, matrixUnruledChecksClose, matrixUnruledUnverifiedClose, matrixUnruledPassingStatusChange,
		matrixUnruledPassingClose, matrixUnruledUnreadStatusChange, matrixUnruledUnreadClose} {
		writePullRequestHeads(t, fill.database, pullRequestHead{
			repo: matrixCloseChecksRepo, number: number, state: "merged", issue: matrixUnruledIssue(number), mergedAt: &mergedHeadsAt,
		})
	}
	for _, number := range []int{matrixUnruledPassingStatusChange, matrixUnruledPassingClose} {
		recordResultAsSession(t, fill.handler, matrixUnruledIssue(number), brokerTestSession, resultBody("k1", "pass", fmt.Sprintf("%040d", number), nil))
	}
	basisMoves := matrixUnruledIssue(matrixUnruledBasisMoves)
	linkPullRequests(t, fill.handler, basisMoves, "https://github.com/"+matrixCloseChecksRepo+"/pull/"+strconv.Itoa(matrixUnruledBasisMoves))
	uploadDocument(t, fill.handler, "/api/v1/issues/"+basisMoves, "verification.md", matrixCloseCheck)
	writePullRequestHeads(t, fill.database, pullRequestHead{repo: matrixCloseChecksRepo, number: matrixUnruledBasisMoves, state: "merged", mergedAt: &mergedHeadsAt})
	for number, issue := range []map[string]any{
		matrixUnprovenArchitectRoot:  {"title": "A Legion root whose architect has no daemon publication proof", "labels": []string{legion.Label}},
		matrixUnprovenArchitectChild: {"title": "An unstarted child whose architect needs daemon republication", "parent": matrixProvenIssue(matrixUnprovenArchitectRoot)},
		matrixProvenArchitectRoot:    {"title": "A Legion root whose architect has daemon publication proof", "labels": []string{legion.Label}},
		matrixProvenArchitectChild:   {"title": "An unstarted child whose architect the daemon proved", "parent": matrixProvenIssue(matrixProvenArchitectRoot)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssuesProven, true
		if created := createdIssue(t, "file "+matrixProvenIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixProvenIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixProvenIssue(number))
		}
	}
	requireTaken(t, "require proven sessions in "+matrixIssuesProven, fill.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+matrixIssuesProven+"/proven-sessions", map[string]any{}), http.StatusOK)
	for _, key := range []string{matrixIssue(matrixDoneParent), matrixIssue(matrixClosed), matrixIssue(matrixClosedChild), matrixUnruledIssue(matrixUnruledDone)} {
		requireTaken(t, "close "+key, fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
	}
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	for number, holder := range map[int]model.Actor{
		matrixPersonClaim: matrixClaimPerson, matrixPersonRelease: matrixClaimPerson,
		matrixSessionClaim: matrixClaimSession, matrixSessionRelease: matrixClaimSession,
	} {
		if err := writeIssueClaim(fill.ctx, tx, matrixIssue(number), &holder); err != nil {
			return fmt.Errorf("claim %s: %w", matrixIssue(number), err)
		}
	}
	if _, err := tx.Exec(fill.ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
		return err
	}
	for _, holder := range []struct {
		key    string
		proven bool
	}{
		{matrixIssue(matrixLegionRoot), false},
		{matrixProvenIssue(matrixUnprovenArchitectRoot), false},
		{matrixProvenIssue(matrixProvenArchitectRoot), true},
	} {
		if _, err := tx.Exec(fill.ctx, `with published as (
			insert into issue_role_session_holders (issue_key, role, session, daemon_proven)
			values ($1, 'architect', $2, $3)
		)
		insert into issue_role_holders (issue_key, role, session) values ($1, 'architect', $2)`,
			holder.key, brokerTestSession, holder.proven); err != nil {
			return fmt.Errorf("publish the architect of %s: %w", holder.key, err)
		}
	}
	for number, url := range map[int]string{
		matrixLinkedIssue:     externalURL(matrixTwiceLinkedRepo, matrixTwiceLinkedNumber),
		matrixLinkedPull:      "https://github.com/" + matrixTwiceLinkedRepo + "/pull/" + matrixTwiceLinkedNumber,
		matrixLinkedElsewhere: "https://github.com/Acme/Matrix/pull/9",
	} {
		if _, err := tx.Exec(fill.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, matrixIssue(number), url); err != nil {
			return fmt.Errorf("link %s: %w", matrixIssue(number), err)
		}
	}
	if err := listOnWritingPersonalToken(fill.ctx, tx, matrixIssuesPrivate); err != nil {
		return err
	}
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixIssuesPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixIssuesPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	return tx.Commit(fill.ctx)
}

func listOnWritingPersonalToken(ctx context.Context, tx pgx.Tx, project string) error {
	hash := sha256.Sum256([]byte(writingPersonalToken))
	listed, err := tx.Exec(ctx, `update agent_tokens set projects = array_append(projects, $1) where token_hash = $2`, project, hash[:])
	if err != nil {
		return fmt.Errorf("list %s on the writing personal token: %w", project, err)
	}
	if listed.RowsAffected() != 1 {
		return fmt.Errorf("list %s on the writing personal token: %d tokens listed it, want 1", project, listed.RowsAffected())
	}
	return nil
}

func matrixPrivateReaders(want matrixWant) map[string]matrixWant {
	return map[string]matrixWant{"browser": want, "writing-personal": want}
}

var matrixBlockersPastTheCap = slices.Repeat([]any{matrixIssue(matrixRenamed)}, contracts.MaxIssueBlockers+1)

var matrixRestrictedCreate = new(wantDenied("RESTRICTED_MEMBER"))

var matrixIssuesGate = map[string]matrixWant{
	"read-only-broker":   wantDenied("READ_ONLY_TOKEN"),
	"cut":                wantDenied("READ_ONLY_TOKEN"),
	"read-only-personal": wantDenied("READ_ONLY_TOKEN"),
	"results-only":       wantDenied("RESULTS_ONLY_TOKEN"),
	"approve-only":       wantDenied("APPROVE_ONLY_TOKEN"),
	"service-broker":     wantDenied("SIGN_IN_REQUIRED"),
}

var matrixPersonScoped = map[string]matrixWant{
	"browser": wantAllowed(), "person-broker": wantAllowed(), "box-sign-in": wantAllowed(), "writing-personal": wantAllowed(),
}

func matrixIssuesWant(writer matrixWant, byClass map[string]matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if gate, gated := matrixIssuesGate[class.name]; gated {
			return gate
		}
		if want, named := byClass[class.name]; named {
			return want
		}
		return writer
	}
}

func wantCloseMoveAtCall(status int) matrixWant {
	want := wantRuleAtCall("RANK_INPUT")
	want.status, want.message = status, "a close plans its move on the board only after statements the check cannot read, "+
		"so only the call decides whether the plan refuses the move"
	return want
}

func wantCloseChecksAtCall(status int) matrixWant {
	want := wantRuleAtCallAnswering("ISSUE_CHECKS_NOT_PASSING", status)
	want.message = "the close's check results read GitHub-derived state (deploys, default branches, commit attribution and CI discovery) " +
		"on the call's own pool, which only the call reads"
	return want
}

var matrixCreateGate = map[string]matrixWant{
	"project-scoped": wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
	"shared-agent":   wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
	"service-token":  wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
}

func matrixCreateWant(writer matrixWant, byClass map[string]matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if gate, gated := matrixIssuesGate[class.name]; gated {
			return gate
		}
		if want, named := byClass[class.name]; named {
			return want
		}
		if gate, gated := matrixCreateGate[class.name]; gated {
			return gate
		}
		return writer
	}
}

var capabilityMatrixIssuesCases = []capabilityMatrixCase{
	{tool: "dispatch_issue_update", state: "renamed",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"title": "Renamed by the matrix"},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "own-priority-0",
		targets: map[string]string{"issue": matrixIssue(matrixOwnP0)}, policy: map[string]any{"priority": 0},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "priority-2-to-0",
		targets: map[string]string{"issue": matrixIssue(matrixPriorityTwo)}, policy: map[string]any{"priority": 0},
		want:       matrixIssuesWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()}),
		restricted: new(wantTargetWritable())},
	{tool: "dispatch_issue_update", state: "under-a-done-parent",
		targets: map[string]string{"issue": matrixIssue(matrixMovedUnderDone)}, policy: map[string]any{"parent": matrixIssue(matrixDoneParent)},
		want: matrixIssuesWant(wantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "close-with-a-private-open-child",
		targets: map[string]string{"issue": matrixIssue(matrixPrivateChildParent)}, policy: map[string]any{"status": "done"},
		want: matrixIssuesWant(wantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "assignee-not-allowed",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"assignee": "matrix-nobody-allowed"},
		want: matrixIssuesWant(wantDenied("ASSIGNEE_NOT_ALLOWED"), nil)},
	{tool: "dispatch_issue_update", state: "labels-past-the-cap",
		targets: map[string]string{"issue": matrixIssue(matrixLabelCap)}, policy: map[string]any{"labels_add": []any{"matrix-label-past-the-cap"}},
		want: matrixIssuesWant(wantDenied("LABELS_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "blank-label",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"labels": []any{" "}},
		want:       matrixIssuesWant(wantDenied("LABELS_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("LABELS_INPUT")},
	{tool: "dispatch_issue_update", state: "blank-title",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"title": "   "},
		want:       matrixIssuesWant(wantDenied("INVALID_ISSUE"), nil),
		restricted: matrixBodyBeforeTheTarget("INVALID_ISSUE")},
	{tool: "dispatch_issue_update", state: "stale-sequence",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"title": "Renamed past a stale read", "expected_sequence": 0},
		want: matrixIssuesWant(wantDenied("ISSUE_CHANGED"), nil)},
	{tool: "dispatch_issue_update", state: "status-change-on-a-stale-sequence",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"status": "done", "include_children": true, "expected_sequence": 0},
		want: matrixIssuesWant(wantDenied("ISSUE_CHANGED"), nil)},
	{tool: "dispatch_issue_update", state: "unknown-component",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"components": map[string]any{"mode": "explicit", "ids": []any{"matrix-no-such-component"}}},
		want: matrixIssuesWant(wantDenied("COMPONENTS_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "under-a-missing-parent",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"parent": matrixIssue(999)},
		want: matrixIssuesWant(wantDenied("PARENT_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "past-the-depth-cap",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"parent": matrixIssue(matrixDeepBottom)},
		want: matrixIssuesWant(wantDenied("PARENT_TOO_DEEP"), nil)},
	{tool: "dispatch_issue_update", state: "close-past-the-depth-cap-of-an-issue-with-a-check",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"status": "done", "parent": matrixIssue(matrixDeepBottom)},
		want: matrixIssuesWant(wantDenied("PARENT_TOO_DEEP"), nil)},
	{tool: "dispatch_issue_update", state: "external-links-as-strings",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"external_links": []any{"https://github.com/acme/matrix/issues/9"}},
		want: matrixIssuesWant(matrixWant{verdict: "at-call", reason: "INPUT_REFUSED", code: "INVALID_JSON", input: "external_links",
			status: http.StatusBadRequest, callCode: "INVALID_JSON"}, nil)},
	{tool: "dispatch_issue_update", state: "advances-two-without-a-revision",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"advances": []any{capabilityMissingID, capabilityPrivateComment}},
		want: matrixIssuesWant(wantRuleAtCall("ADVANCES_REVISION"), nil)},
	{tool: "dispatch_issue_update", state: "advances-a-missing-priority",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"advances": []any{capabilityMissingID}},
		want: matrixIssuesWant(wantDenied("ADVANCES_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "closed-issue-renamed",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)}, policy: map[string]any{"title": "Renamed while closed"},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_issue_update", state: "parent-in-a-private-project",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"parent": matrixIssuesPrivate + "-1"},
		want:   matrixIssuesWant(wantDenied("PARENT_INPUT"), matrixPrivateReaders(wantRuleAtCall("ISSUE_CYCLE"))),
		unseen: new(matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE", status: http.StatusOK})},
	{tool: "dispatch_issue_update", state: "under-a-readable-parent",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"parent": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(wantRuleAtCallAnswering("ISSUE_CYCLE", http.StatusOK), nil)},
	{tool: "dispatch_issue_update", state: "under-itself",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"parent": matrixIssue(matrixRenamed)},
		want: matrixIssuesWant(wantDenied("PARENT_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "blank-title-under-a-private-parent",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"title": "   ", "parent": matrixIssuesPrivate + "-1"},
		want:       matrixIssuesWant(wantDenied("INVALID_ISSUE"), nil),
		restricted: matrixBodyBeforeTheTarget("INVALID_ISSUE")},
	{tool: "dispatch_issue_update", state: "close-with-its-private-child",
		targets: map[string]string{"issue": matrixIssue(matrixPrivateChildParent)}, policy: map[string]any{"status": "done", "include_children": true},
		want:   matrixIssuesWant(wantDenied("PARENT_STATUS_CONFLICT"), matrixPrivateReaders(wantRuleAtCall("PARENT_STATUS_CONFLICT"))),
		unseen: new(wantTargetWritable())},
	{tool: "dispatch_issue_update", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"title": "Renamed naming another session", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_issue_update", state: "moved-between-two-issues",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "moved-next-to-itself",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"before": matrixIssue(matrixMoved)},
		want: matrixIssuesWant(wantDenied("RANK_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "moved-between-unordered-neighbours",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssue(matrixPriorityTwo), "before": matrixIssue(matrixOwnP0)},
		want: matrixIssuesWant(wantDenied("RANK_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "moved-after-a-private-issue",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssuesPrivate + "-1", "before": matrixIssue(matrixOwnP0)},
		want: matrixIssuesWant(wantDenied("RANK_INPUT"), matrixPrivateReaders(wantAllowed()))},
	{tool: "dispatch_issue_update", state: "closed-issue-moved",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)}, policy: map[string]any{"after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "close-at-priority-0-moved-next-to-itself",
		targets:    map[string]string{"issue": matrixIssue(matrixMovedClose)},
		policy:     map[string]any{"status": "done", "priority": 0, "before": matrixIssue(matrixMovedClose)},
		want:       matrixIssuesWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantCloseMoveAtCall(http.StatusBadRequest)}),
		restricted: new(wantTargetWritable())},
	{tool: "dispatch_issue_update", state: "close-moved-to-a-valid-place",
		targets:    map[string]string{"issue": matrixIssue(matrixValidMoveClose)},
		policy:     map[string]any{"status": "done", "after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want:       matrixIssuesWant(wantCloseMoveAtCall(0), nil),
		restricted: new(wantTargetWritable())},
	{tool: "dispatch_issue_update", state: "close-moved-replacing-the-legion-label",
		targets: map[string]string{"issue": matrixIssue(matrixLegionMovedClose)},
		policy: map[string]any{"status": "done", "labels": []any{"matrix-unlabelled"}, "after": matrixIssue(matrixOwnP0),
			"before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(wantDenied("LEGION_LABEL_NOT_PERMITTED"), map[string]matrixWant{"browser": wantCloseMoveAtCall(0),
			"person-broker": wantCloseMoveAtCall(0), "box-sign-in": wantCloseMoveAtCall(0), "writing-personal": wantCloseMoveAtCall(0)}),
		pod: new(wantDenied("LEGION_LABEL_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "labels-past-the-cap-under-a-done-parent",
		targets: map[string]string{"issue": matrixIssue(matrixLabelCapMoved)},
		policy:  map[string]any{"labels_add": []any{"matrix-label-past-the-cap"}, "parent": matrixIssue(matrixDoneParent)},
		want:    matrixIssuesWant(wantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "status-change-with-a-move",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"status": "done", "include_children": true, "before": matrixIssue(matrixOwnP0)},
		want:       matrixIssuesWant(wantDenied("STATUS_CHANGE_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("STATUS_CHANGE_INPUT")},
	{tool: "dispatch_issue_update", state: "missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)}, policy: map[string]any{"title": "Renamed where no issue stands"},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_issue_update", state: "legion-child-started",
		targets: map[string]string{"issue": matrixIssue(matrixLegionChild)}, policy: map[string]any{"status": "in_progress"},
		want: matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(wantDenied("STATUS_WRITE_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-legacy-architect",
		targets: map[string]string{"issue": matrixIssue(matrixArchitectChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(wantAllowed())},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-unproven-architect",
		targets: map[string]string{"issue": matrixProvenIssue(matrixUnprovenArchitectChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod: new(matrixWant{verdict: "denied", code: "STATUS_WRITE_NOT_PERMITTED",
			message: "The daemon must republish MXISSPR-1's role holders with its own credential."}),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-daemon-proven-architect",
		targets: map[string]string{"issue": matrixProvenIssue(matrixProvenArchitectChild)}, policy: map[string]any{"status": "todo"},
		want:       matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:        new(wantAllowed()),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "legion-label-removed",
		targets: map[string]string{"issue": matrixIssue(matrixLegionLabelled)}, policy: map[string]any{"labels": []any{"matrix-unlabelled"}},
		want: matrixIssuesWant(wantDenied("LEGION_LABEL_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(wantDenied("LEGION_LABEL_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "closed-child-reopened",
		targets: map[string]string{"issue": matrixIssue(matrixClosedChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(wantDenied("STATUS_WRITE_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "children-closed-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledParent)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantAllowed(), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-with-an-open-child-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledClosed)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantAllowed(), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "under-a-done-parent-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledMoved)}, policy: map[string]any{"parent": matrixUnruledIssue(matrixUnruledDone)},
		want:       matrixIssuesWant(wantRuleAtCall("ISSUE_CYCLE"), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "status-change-closing-a-merged-issue-whose-check-has-no-result",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksStatusChange)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusConflict), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "status-change-closing-an-issue-with-a-check-and-no-merged-pull-request",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledUnmergedStatusChange)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantAllowed(), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-of-a-merged-issue-whose-check-has-no-result",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledChecksClose)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusConflict), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-of-a-merged-issue-with-no-verification-document",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledUnverifiedClose)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantAllowed(), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-whose-repository-moves-the-basis-of-its-checks",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledBasisMoves)}, policy: map[string]any{"status": "done", "repo": matrixElsewhereRepo},
		want:       matrixIssuesWant(wantDenied("ISSUE_CLOSE_BASIS_CHANGED"), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "status-change-closing-a-merged-issue-whose-check-passes",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledPassingStatusChange)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusOK), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-of-a-merged-issue-whose-check-passes",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledPassingClose)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusOK), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "status-change-closing-a-merged-issue-whose-check-cannot-be-read",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledUnreadStatusChange)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusServiceUnavailable), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-of-a-merged-issue-whose-check-cannot-be-read",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledUnreadClose)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantCloseChecksAtCall(http.StatusServiceUnavailable), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "closed-with-its-open-child",
		targets: map[string]string{"issue": matrixIssue(matrixCascadeParent)}, policy: map[string]any{"status": "done", "include_children": true},
		want: matrixIssuesWant(wantRuleAtCallAnswering("PARENT_STATUS_CONFLICT", http.StatusOK), nil)},
	{tool: "dispatch_issue_update", state: "closed-unlinking-its-open-child",
		targets: map[string]string{"issue": matrixIssue(matrixUnlinkParent)}, policy: map[string]any{"status": "done", "unlink_children": true},
		want: matrixIssuesWant(wantRuleAtCallAnswering("PARENT_STATUS_CONFLICT", http.StatusOK), nil)},

	{tool: "dispatch_issue", state: "near-copy",
		policy:     map[string]any{"project": matrixIssues, "title": "Rotate the signing keys of the matrix deployment each week"},
		want:       matrixCreateWant(wantRuleAtCall("POSSIBLE_DUPLICATE"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "forced",
		policy:     map[string]any{"project": matrixIssues, "title": "A forced create of the matrix", "force": true},
		want:       matrixCreateWant(wantAllowed(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-an-open-parent", traced: true,
		policy:     map[string]any{"project": matrixIssues, "title": "A child the matrix files", "parent": matrixIssue(matrixOpenParent), "force": true},
		want:       matrixCreateWant(wantAllowed(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-done-parent",
		policy:     map[string]any{"project": matrixIssues, "title": "A child of a done parent", "parent": matrixIssue(matrixDoneParent), "force": true},
		want:       matrixCreateWant(wantDenied("PARENT_STATUS_CONFLICT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-done-parent-where-the-rule-does-not-hold",
		policy:     map[string]any{"project": matrixIssuesUnruled, "title": "A child of a done parent where the rule does not hold", "parent": matrixUnruledIssue(matrixUnruledDone), "force": true},
		want:       matrixCreateWant(wantAllowed(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "missing-project",
		policy:     map[string]any{"project": "MXNONE", "title": "A create in a project no row holds", "force": true},
		want:       matrixCreateWant(wantTargetNotReadable(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "private-project",
		policy:     map[string]any{"project": matrixIssuesPrivate, "title": "A create in a private project", "force": true},
		want:       matrixCreateWant(wantTargetNotReadable(), matrixPrivateReaders(wantAllowed())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "assignee-not-allowed",
		policy:     map[string]any{"project": matrixIssues, "title": "A create for a login nobody allowed", "assignee": "matrix-nobody-allowed", "force": true},
		want:       matrixCreateWant(wantDenied("ASSIGNEE_NOT_ALLOWED"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "priority-0",
		policy:     map[string]any{"project": matrixIssues, "title": "A create at priority 0", "priority": 0, "force": true},
		want:       matrixCreateWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()}),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-p0-parent",
		policy:     map[string]any{"project": matrixIssues, "title": "A child of a P0 parent", "parent": matrixIssue(matrixOwnP0), "force": true},
		want:       matrixCreateWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()}),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-private-parent",
		policy:     map[string]any{"project": matrixIssues, "title": "A child of a private project's issue", "parent": matrixIssuesPrivate + "-1", "force": true},
		want:       matrixCreateWant(wantDenied("PARENT_INPUT"), matrixPrivateReaders(wantAllowed())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-missing-parent",
		policy:     map[string]any{"project": matrixIssues, "title": "A child of an issue nobody filed", "parent": matrixIssue(999), "force": true},
		want:       matrixCreateWant(wantDenied("PARENT_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "past-the-depth-cap",
		policy:     map[string]any{"project": matrixIssues, "title": "A child past the depth cap", "parent": matrixIssue(matrixDeepBottom), "force": true},
		want:       matrixCreateWant(wantDenied("PARENT_TOO_DEEP"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "blocked-by-a-missing-issue",
		policy:     map[string]any{"project": matrixIssues, "title": "A create that waits on an issue nobody filed", "blocked_by": []any{matrixIssue(999)}, "force": true},
		want:       matrixCreateWant(wantDenied("BLOCKED_BY_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "blocked-by-more-issues-than-the-cap",
		policy:     map[string]any{"project": matrixIssues, "title": "A create that waits on more issues than one may", "blocked_by": matrixBlockersPastTheCap, "force": true},
		want:       matrixCreateWant(wantDenied("BLOCKED_BY_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "advances-a-missing-priority",
		policy:     map[string]any{"project": matrixIssues, "title": "A create that advances a priority nobody made", "advances": []any{capabilityMissingID}, "force": true},
		want:       matrixCreateWant(wantDenied("ADVANCES_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "unknown-component",
		policy:     map[string]any{"project": matrixIssues, "title": "A create on a component nobody imported", "components": map[string]any{"mode": "explicit", "ids": []any{"matrix-no-such-component"}}, "force": true},
		want:       matrixCreateWant(wantDenied("COMPONENTS_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "external-linked-twice",
		policy:     map[string]any{"project": matrixIssues, "title": "An import of a GitHub issue two issues link", "external": matrixTwiceLinkedRepo + "#" + matrixTwiceLinkedNumber, "force": true},
		want:       matrixCreateWant(wantDenied("AMBIGUOUS_ISSUE_REF"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "external-of-another-project",
		policy:     map[string]any{"project": brokerTestProject, "title": "An import of a GitHub issue another project holds", "external": matrixLinkedRef, "force": true},
		want:       matrixCreateWant(wantDenied("EXTERNAL_PROJECT_MISMATCH"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "external-with-no-title",
		policy:     map[string]any{"project": matrixIssues, "external": "acme/matrix#11", "force": true},
		withheld:   map[string]any{"title": "An import of a GitHub issue no issue links"},
		want:       matrixCreateWant(wantAllowed(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "blank-title",
		policy:     map[string]any{"project": matrixIssues, "title": "   ", "force": true},
		want:       matrixCreateWant(wantDenied("INVALID_ISSUE"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "actor-of-another-session",
		policy:     map[string]any{"project": matrixIssues, "title": "A create naming another session", "force": true, "actor": matrixOtherSession},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixCreateWant(wantAllowed(), matrixProvingSession),
		restricted: matrixRestrictedCreate},

	{tool: "dispatch_claim", state: "free",
		targets: map[string]string{"issue": matrixIssue(matrixFreeClaim)},
		want:    matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_claim", state: "person-held",
		targets: map[string]string{"issue": matrixIssue(matrixPersonClaim)},
		want:    matrixIssuesWant(wantDenied("ISSUE_CLAIMED"), nil)},
	{tool: "dispatch_claim", state: "session-held",
		targets: map[string]string{"issue": matrixIssue(matrixSessionClaim)},
		want:    matrixIssuesWant(wantRuleAtCall("ISSUE_CLAIMED"), nil)},
	{tool: "dispatch_claim", state: "closed",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)},
		want:    matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_claim", state: "release-person-held",
		targets: map[string]string{"issue": matrixIssue(matrixPersonRelease)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(wantDenied("ISSUE_CLAIMED"), matrixPersonScoped)},
	{tool: "dispatch_claim", state: "release-session-held",
		targets: map[string]string{"issue": matrixIssue(matrixSessionRelease)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(wantRuleAtCall("ISSUE_CLAIMED"), matrixPersonScoped)},
	{tool: "dispatch_claim", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixActorClaim)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_claim", state: "release-actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixActorRelease)}, policy: map[string]any{"release": true, "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_claim", state: "missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)},
		want:    matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_claim", state: "release-missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
}

var matrixOtherSession = map[string]any{"kind": "session", "id": "ses_matrix_other"}

var matrixProvingSession = map[string]matrixWant{
	"person-broker": wantDenied("ACTOR_SESSION_MISMATCH"), "project-scoped": wantDenied("ACTOR_SESSION_MISMATCH"),
	"box-sign-in": wantDenied("ACTOR_SESSION_MISMATCH"),
}

var _ = capabilityMatrixStates{
	"api.sessionActorOf": {cases: []string{"dispatch_issue/actor-of-another-session", "dispatch_issue_update/actor-of-another-session",
		"dispatch_claim/actor-of-another-session", "dispatch_claim/release-actor-of-another-session"}},
	"api.allowedLogin": {cases: []string{"dispatch_issue/assignee-not-allowed", "dispatch_issue_update/assignee-not-allowed"}},
	"POST /api/v2/issues api.allowedProjectLogin": {noFixture: "POST /api/v2/issues is sightOpenOnly, so the sight gate refuses " +
		"a restricted member 403 RESTRICTED_MEMBER before the handler (sightClassRefusal), and allowedProjectLogin holds only a " +
		"restricted member to the people of a project"},
	"api.allowedProjectLogin": {cases: []string{"dispatch_issue_update/assignee-outside-a-restricted-members-project"}},
	"api.parseIssueAssignee": {noInput: "dispatch_issue and dispatch_issue_update declare assignee a string (checkGoingArguments), " +
		"so no planned step sends the assignee of another JSON kind parseIssueAssignee refuses 400 INVALID_ISSUE"},
	"api.boundedIssueKeys": {cases: []string{"dispatch_issue/blocked-by-more-issues-than-the-cap"}},
	"PATCH /api/v2/issues/{key} api.boundedIssueKeys": {noInput: "dispatch_issue_update declares no blocked_by, needs, " +
		"needs_add or needs_remove, so its binding of PATCH /api/v2/issues/{key} never sends the keys boundedIssueKeys counts"},
	"api.componentsInputRefusal":   {cases: []string{"dispatch_issue/unknown-component", "dispatch_issue_update/unknown-component"}},
	"api.createParentConflict":     {cases: []string{"dispatch_issue/under-a-done-parent"}},
	"api.foreignDependencyTargets": {cases: []string{"dispatch_issue_update/parent-in-a-private-project"}},
	"api.readCreateParent":         {cases: []string{"dispatch_issue/under-a-missing-parent"}},
	"api.refuseBlockedByTargets":   {cases: []string{"dispatch_issue/blocked-by-a-missing-issue"}},
	"PATCH /api/v2/issues/{key} api.refuseBlockedByTargets": {noInput: "dispatch_issue_update declares no blocked_by, needs, " +
		"needs_add or needs_remove, so its binding of PATCH /api/v2/issues/{key} never names a target"},
	"the function literal #1 in api.foreignDependencyTargets": {cases: []string{"dispatch_issue_update/parent-in-a-private-project",
		"dispatch_issue/under-a-private-parent"}},
	"api.refuseIssueCreateWithoutScope": {cases: []string{"dispatch_issue/forced"}},
	"api.refuseNewChildP0WithoutScope":  {cases: []string{"dispatch_issue/under-a-p0-parent"}},
	"api.refuseP0WithoutScope":          {cases: []string{"dispatch_issue/priority-0"}},
	"api.refuseParentTooDeep":           {cases: []string{"dispatch_issue/past-the-depth-cap", "dispatch_issue_update/past-the-depth-cap"}},
	"api.requireLivePriority":           {cases: []string{"dispatch_issue/advances-a-missing-priority", "dispatch_issue_update/advances-a-missing-priority"}},
	"api.oneIssueRefKey":                {cases: []string{"dispatch_issue/external-linked-twice"}},
	"api.externalIssueForImport":        {cases: []string{"dispatch_issue/external-of-another-project"}},
	"api.server.readIssueCreate":        {cases: []string{"dispatch_issue/blank-title"}},
	"api.claimTakeRefusal":              {cases: []string{"dispatch_claim/closed"}},
	"api.fieldScopeRefusal": {noInput: "dispatch_claim declares no force, so its binding of PUT /api/v2/issues/{key}/claim " +
		"never sends the force fieldScopeRefusal holds to the person scope"},
	"api.labelsMergeRefusal": {cases: []string{"dispatch_issue_update/labels-past-the-cap"}},
	"api.decidePatchP0":      {cases: []string{"dispatch_issue_update/priority-2-to-0"}},
	"api.refuseOpenForeignChildren": {noInput: "dispatch_issue_update declares no refuse_open_foreign_children, so its binding of " +
		"PATCH /api/v2/issues/{key} never sends the member that runs the rule"},
	"api.parentStatusConflictOf": {cases: []string{"dispatch_issue_update/under-a-done-parent",
		"dispatch_issue_update/close-with-a-private-open-child"}},
	"api.closedIssueWriteRefusal": {cases: []string{"dispatch_issue_update/closed-issue-renamed"}},
	"api.issueSequenceRefusal":    {cases: []string{"dispatch_issue_update/stale-sequence"}},
	"api.normalizeLabels":         {cases: []string{"dispatch_issue_update/blank-label"}},
	"api.readIssueWrite":          {cases: []string{"dispatch_issue_update/blank-title"}},
	"api.refuseAdvancesRevision":  {cases: []string{"dispatch_issue_update/advances-two-without-a-revision"}},
	"api.refuseTakenExternalLinks": {noInput: "dispatch_issue_update's external_links reach PATCH /api/v2/issues/{key} as strings, which its " +
		"decoder refuses (it takes link objects), so no planned step carries the links refuseTakenExternalLinks reads " +
		"(dispatch_issue_update/external-links-as-strings)"},
	"api.validateIssueParent":       {cases: []string{"dispatch_issue_update/under-a-missing-parent"}},
	"api.server.planStatusChangeOn": {cases: []string{"dispatch_issue_update/status-change-on-a-stale-sequence"}},
	"the function literal #2 in api.server.planStatusChangeOn": {
		cases: []string{"dispatch_issue_update/close-with-its-private-child"}},
	"api.mergeNeeds": {noInput: "dispatch_issue_update declares no needs_add or needs_remove, so its binding of " +
		"PATCH /api/v2/issues/{key} never sends the change mergeNeeds refuses"},
	"api.refuseBoardRank": {cases: []string{"dispatch_issue_update/moved-next-to-itself", "dispatch_issue_update/moved-between-unordered-neighbours",
		"dispatch_issue_update/moved-after-a-private-issue"}},
	"api.issueWriteFence.refuseForeignEvents": {noFixture: "on one snapshot planStatusChangeOn has refused an expected_sequence that " +
		"is not the issue's last event before the fence reads, so the fence finds no event after it: only another writer's event " +
		"between the call's steps makes it refuse, or a pending document edit that a change to done saves before its first step, " +
		"which the judge answers at call (statusChangeSettlesAtCall)"},
	"api.recheckPatchP0": {noFixture: "it repeats decidePatchP0's controller read under the write's lock, so on one snapshot it " +
		"holds whatever decidePatchP0 decided: only a binding another writer changed between the two reads makes it refuse"},
	"api.recheckStatusController": {noFixture: "it repeats the status controller read of decidePatchReopen, authorizeChildStatus and " +
		"checkLegionLabelRemoval under the write's lock, so on one snapshot it holds whatever they decided: only a binding another writer " +
		"changed between the two reads makes it refuse"},
	"api.server.authorizeChildStatus": {cases: []string{"dispatch_issue_update/legion-child-started",
		"dispatch_issue_update/legion-child-todo-with-legacy-architect",
		"dispatch_issue_update/legion-child-todo-with-unproven-architect",
		"dispatch_issue_update/legion-child-todo-with-daemon-proven-architect"}},
	"api.checkLegionLabelRemoval":      {cases: []string{"dispatch_issue_update/legion-label-removed"}},
	"api.requireChildReopenController": {cases: []string{"dispatch_issue_update/closed-child-reopened"}},
	"api.issueWriteCall.canUndoAcceptanceClose": {noFixture: "its statement selects two values with no from, so it answers one row " +
		"whatever the issue"},
	"api.server.unauthorizedCloseRefusal": {noFixture: "it reads the path's issue, which the handler reads first (requireIssueV2, " +
		"readStepTargets), and answers a missing one with no refusal of its own; no statement of this server deletes an issue"},
	"PATCH /api/v2/issues/{key} api.requireIssueForAdvances": {noFixture: "the path's issue is read before the handler runs it " +
		"(requireIssueV2, readStepTargets), so the issue it reads always exists"},
	"api.scanIssueRow": {noFixture: "the issues it reads are the path's, which the handler reads first, on the pool before any " +
		"transaction opens (requireIssueV2), answering 404 ISSUE_NOT_FOUND where no row holds it, and those a status change found " +
		"under it, and no statement of this server deletes an issue, so each one it reads exists"},
	"api.server.startCloseCheckRead": {cases: []string{"dispatch_issue_update/close-whose-repository-moves-the-basis-of-its-checks"}},
	"PATCH /api/v2/issues/{key} versions.Text": {cases: []string{
		"dispatch_issue_update/close-with-a-missing-selected-plan-version",
		"dispatch_issue_update/status-change-with-a-missing-selected-plan-version"}},
	"PATCH /api/v2/issues/{key} versions.Stored.Tree": {cases: []string{
		"dispatch_issue_update/close-with-a-malformed-selected-plan-version",
		"dispatch_issue_update/status-change-with-a-malformed-selected-plan-version"}},
	"api.readStatusChange": {noFixture: "it reads the path's issue, which the handler reads first, on the pool before it " +
		"(requireIssueV2), answering 404 ISSUE_NOT_FOUND where no row holds it, and no statement of this server deletes an issue, " +
		"so the issue it reads exists"},
	"PATCH /api/v2/issues/{key} api.server.readCloseCheckInputs": {noFixture: "its statement aggregates the check results of the issue's " +
		"Verification document with no group by, so it answers one row whatever the issue"},
	"PATCH /api/v2/issues/{key} the function literal #1 in api.pooledOwnerRead": {noFixture: "on this route it reads the status of an issue " +
		"a close names: the path's issue, which the handler reads first, on the pool before any transaction opens (requireIssueV2), answering " +
		"404 ISSUE_NOT_FOUND where no row holds it, or a child the status change's plan read (planStatusChangeOn), and no statement of this " +
		"server deletes an issue, so the issue it reads exists"},
	"PATCH /api/v2/issues/{key} refs.IssueRepositoryAfter": {noFixture: "it reads the path's issue, the one a close's proposed basis " +
		"edits, which the handler reads first, on the pool before any transaction opens (requireIssueV2), answering 404 ISSUE_NOT_FOUND " +
		"where no row holds it, and no statement of this server deletes an issue, so the issue it reads exists"},
}

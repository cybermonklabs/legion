package dispatch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type documentedCall struct {
	send        func(context.Context, *dispatch.HTTPClient, *apiDocument) error
	answer      map[string]any
	headers     map[string]string
	answerOf    string
	fullPage    bool
	dropsAnswer bool
	refusals    []string
	routes      []string
}

const (
	callIssue   = "ACME-1"
	callProject = "ACME"
	callUUID    = "11111111-1111-4111-8111-111111111111"
)

const approvalNoticeKey = "design-news:" + callUUID + ":spec@2"
const approvalNoticeText = "The approved design changed."

var (
	callLaunch           = claim.TaskLaunch{Issue: callIssue, Task: "build", Attempt: callUUID, Launch: 1}
	callProof            = claim.TaskLaunchProof{TeamRun: callUUID, BindingID: callUUID}
	approvalNoticeAnswer = map[string]any{
		"message_id": callUUID, "issue": callIssue, "run": callUUID, "launch": 1, "task": "build", "session": "session",
		"team_run": callUUID, "binding_id": callUUID, "notice_key": approvalNoticeKey, "delivery_state": "pending",
	}
)

func errorOf[T any](_ T, err error) error { return err }

func sampled[T any](d *apiDocument, schema string) T {
	sample, _ := d.sample(&apiSchema{Ref: "#/components/schemas/" + schema})
	raw, err := json.Marshal(sample)
	if err != nil {
		panic(err)
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		panic(fmt.Sprintf("the Go type %T does not take a sample of %s: %v", value, schema, err))
	}
	return value
}

var keyedRefusals = []string{
	dispatch.IdempotencyKeyReused, dispatch.IdempotencyKeyInFlight, dispatch.IdempotencyKeyCommitted, dispatch.StaleEpochCode,
}

var eventRefusals = []string{dispatch.PositionInvalid}

const patchedIssue = "IssuePatchAnswerWithWriteAdvice"

var documentedCalls = map[string]documentedCall{
	"IssueRow": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.IssueRow(ctx, callIssue))
		},
		refusals: []string{dispatch.IssueNotFound},
		routes:   []string{"GET /api/v2/issues/{key}"},
	},
	"ArtifactChanges": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ArtifactChanges(ctx, callUUID, 1, 2))
		},
		refusals: []string{dispatch.ArtifactNotFound},
		routes:   []string{"GET /api/v2/artifacts/{id}/changes"},
	},
	"CheckIssueAdmission": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.CheckIssueAdmission(ctx, callIssue, 1, callUUID, true))
		},
		answerOf: patchedIssue,
		answer: map[string]any{"key": callIssue, "status": "in_progress", "last_seq": 2, "admission_checked": true,
			"labels": []any{dispatch.LegionLabel}},
		refusals: append([]string{"ISSUE_CHANGED"}, keyedRefusals...),
		routes:   []string{"PATCH /api/v2/issues/{key}"},
	},
	"DeliveryRank": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.DeliveryRank(ctx, callProject, []string{callIssue}, []string{"ACME-2"}, []string{"ACME-3"}, []string{callIssue}))
		},
		routes: []string{"POST /api/v2/projects/{key}/delivery-rank"},
	},
	"HandOver": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.HandOver(ctx, dispatch.Issue{Key: callIssue, LastSeq: 1}, "todo")
		},
		dropsAnswer: true,
		refusals:    []string{"ISSUE_CHANGED"},
		routes:      []string{"PATCH /api/v2/issues/{key}"},
	},
	"IssueStepEnds": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.IssueStepEnds(ctx, callIssue))
		},
		answer: map[string]any{"issue": callIssue},
		routes: []string{"GET /api/v2/issues/{key}/runs"},
	},
	"PutDesignGates": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.PutDesignGates(ctx, callIssue, []dispatch.DesignGateDocument{{Step: "spec", ArtifactID: callUUID, Holds: new(true)}}, new(true))
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueNotFound},
		routes:      []string{"PATCH /api/v2/issues/{key}"},
	},
	"PutGatedSteps": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.PutGatedSteps(ctx, callProject, []string{"criteria", "spec"})
		},
		dropsAnswer: true,
		routes:      []string{"PATCH /api/v2/projects/{key}"},
	},
	"PutProjectController": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.PutProjectController(ctx, callProject, dispatch.ProjectControllerPublication{Session: new("ses-1"), StatusSession: new("ses-1"), Revision: 1}))
		},
		routes: []string{"PUT /api/internal/projects/{key}/controller"},
	},
	"ReleaseClaim": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ReleaseClaim(ctx, callIssue)
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueClaimed, dispatch.ClaimContended},
		routes:      []string{"DELETE /api/v2/issues/{key}/claim"},
	},
	"SetStatusAt": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.SetStatusAt(ctx, dispatch.Issue{Key: callIssue, LastSeq: 1}, "in_progress"))
		},
		answerOf: patchedIssue,
		answer:   map[string]any{"status": "in_progress"},
		refusals: []string{"ISSUE_CHANGED", dispatch.ParentContended},
		routes:   []string{"PATCH /api/v2/issues/{key}"},
	},
	"SetStatusAtKeyed": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.SetStatusAtKeyed(ctx, dispatch.Issue{Key: callIssue, LastSeq: 1}, "in_progress", "status:1"))
		},
		answerOf: patchedIssue,
		answer:   map[string]any{"status": "in_progress"},
		refusals: append([]string{"ISSUE_CHANGED"}, keyedRefusals...),
		routes:   []string{"PATCH /api/v2/issues/{key}"},
	},
	"UploadArtifact": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.UploadArtifact(ctx, callIssue, "notes.md", "# Notes", "key"))
		},
		refusals: keyedRefusals,
		routes:   []string{"POST /api/v2/issues/{key}/artifacts"},
	},
	"Approval": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.Approval(ctx, callUUID))
		},
		answer: map[string]any{"approval.at": "2026-12-31T00:00:00Z"},
		routes: []string{"GET /api/v2/artifacts/{id}"},
	},
	"ApprovedVersionBefore": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			_, _, err := c.ApprovedVersionBefore(ctx, callUUID, 2)
			return err
		},
		refusals: []string{dispatch.ArtifactNotFound},
		routes:   []string{"GET /api/v2/artifacts/{id}/reviews"},
	},
	"Artifacts": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.Artifacts(ctx, callIssue))
		},
		routes: []string{"GET /api/v2/issues/{key}/artifacts"},
	},
	"IssuePullRequests": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.IssuePullRequests(ctx, callIssue))
		},
		refusals: []string{dispatch.IssueNotFound},
		routes:   []string{"GET /api/v2/issues/{key}/pull-requests"},
	},
	"Ask": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.Ask(ctx, callUUID))
		},
		routes: []string{"GET /api/v2/asks/{id}"},
	},
	"AskThread": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.AskThread(ctx, callUUID))
		},
		routes: []string{"GET /api/v2/asks/{id}"},
	},
	"CheckProjectRead": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.CheckProjectRead(ctx, callProject)
		},
		answer:   map[string]any{"project": callProject},
		refusals: []string{dispatch.ProjectNotFound},
		routes:   []string{"GET /api/v2/projects/{key}/legion/daemon"},
	},
	"DocumentVersion": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.DocumentVersion(ctx, callUUID, 1))
		},
		routes: []string{"GET /api/v2/artifacts/{id}/versions/{number}"},
	},
	"EachEventBetween": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.EachEventBetween(ctx, callIssue, 0, 0, func(int64, json.RawMessage) (bool, error) { return true, nil })
		},
		refusals: eventRefusals,
		routes:   []string{"GET /api/v2/issues/{key}/events"},
	},
	"EachEventBetween up to a sequence": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.EachEventBetween(ctx, callIssue, 0, 1<<30, func(int64, json.RawMessage) (bool, error) { return true, nil })
		},
		refusals: eventRefusals,
		routes:   []string{"GET /api/v2/issues/{key}/events"},
	},
	"EventsAfter": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.EventsAfter(ctx, callIssue, 0))
		},
		refusals: eventRefusals,
		routes:   []string{"GET /api/v2/issues/{key}/events"},
	},
	"EventsPage": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.EventsPage(ctx, callIssue, 0))
		},
		refusals: eventRefusals,
		routes:   []string{"GET /api/v2/issues/{key}/events"},
	},
	"IssueEvent": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			_, _, err := c.IssueEvent(ctx, callIssue, 1)
			return err
		},
		answer:   map[string]any{"items.issue_key": callIssue},
		refusals: eventRefusals,
		routes:   []string{"GET /api/v2/issues/{key}/events"},
	},
	"ListChildren": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ListChildren(ctx, callIssue))
		},
		refusals: []string{"PAGE_TOKEN_EXPIRED"},
		routes:   []string{"GET /api/v2/issues"},
	},
	"ListIssues": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ListIssues(ctx, callProject, []string{"todo"}))
		},
		refusals: []string{"PAGE_TOKEN_EXPIRED"},
		routes:   []string{"GET /api/v2/issues"},
	},
	"NoticeBodiesSince": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.NoticeBodiesSince(ctx, callIssue, time.Time{}))
		},
		answer:   map[string]any{"items.type": "comment.created", "items.payload": map[string]any{"id": "sample", "body": "s", "body_truncated": true}},
		refusals: eventRefusals,
		routes:   []string{"GET /api/v2/comments/{id}", "GET /api/v2/issues/{key}/events"},
	},
	"NoticeBodiesSince of a message": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.NoticeBodiesSince(ctx, callIssue, time.Time{}))
		},
		answer:   map[string]any{"items.type": "message.created", "items.payload": map[string]any{"id": "sample", "body": "s", "body_truncated": true}},
		refusals: eventRefusals,
		routes:   []string{"GET /api/v2/issues/{key}/events", "GET /api/v2/messages/{id}"},
	},
	"NoticeBodiesSince of a full page": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.NoticeBodiesSince(ctx, callIssue, time.Time{}))
		},
		fullPage: true,
		refusals: eventRefusals,
		routes:   []string{"GET /api/v2/issues/{key}/events"},
	},
	"ParkedLabelled": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ParkedLabelled(ctx, callProject))
		},
		refusals: []string{"PAGE_TOKEN_EXPIRED"},
		routes:   []string{"GET /api/v2/issues"},
	},
	"PlanDocument": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.PlanDocument(ctx, callUUID, 1))
		},
		answer:   map[string]any{"markdown": "x\nx\nx", "blocks.from": 0, "blocks.to": 5},
		refusals: []string{"DOC_SCHEMA", "DOC_NEWER_CONTENT"},
		routes:   []string{"GET /api/v2/artifacts/{id}", "GET /api/v2/artifacts/{id}/versions/{number}"},
	},
	"ProjectDefaultRepo": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ProjectDefaultRepo(ctx, callProject))
		},
		answer: map[string]any{"items.key": callProject},
		routes: []string{"GET /api/v2/projects"},
	},
	"ProjectEvent": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			_, _, err := c.ProjectEvent(ctx, callProject, 1)
			return err
		},
		answer:   map[string]any{"items.project": callProject},
		refusals: []string{dispatch.PositionInvalid},
		routes:   []string{"GET /api/v2/events"},
	},
	"Reviews": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.Reviews(ctx, callUUID))
		},
		refusals: []string{dispatch.ArtifactNotFound},
		routes:   []string{"GET /api/v2/artifacts/{id}/reviews"},
	},
	"Thread": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.Thread(ctx, callUUID))
		},
		routes: []string{"GET /api/v2/comments/{id}"},
	},
	"VersionBlocks": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.VersionBlocks(ctx, callUUID, 1))
		},
		answer:   map[string]any{"markdown": "x\nx\nx", "blocks.from": 0, "blocks.to": 5},
		refusals: []string{"DOC_SCHEMA", "DOC_NEWER_CONTENT"},
		routes:   []string{"GET /api/v2/artifacts/{id}/versions/{number}"},
	},
	"WebhookAppInstalled": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.WebhookAppInstalled(ctx, "acme/app"))
		},
		routes: []string{"GET /api/internal/repositories/{owner}/{repo}"},
	},
	"RankOrder": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.RankOrder(ctx, callProject))
		},
		answer: map[string]any{"project": callProject},
		routes: []string{"GET /api/v2/projects/{key}/rank-order"},
	},
	"RequestClose": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.RequestClose(ctx, callIssue, sampled[dispatch.CloseRequest](d, "IssueCloseInput")))
		},
		refusals: []string{dispatch.CloseRevisionStale, "CLOSE_CHILD_OPEN", "CLOSE_PULL_REQUEST_OPEN", "CLOSE_DELIVERY_MISSING",
			"CLOSE_CHECK_FAILED", "CLOSE_CHECK_PENDING", "CLOSE_DEFECT_OPEN", "CLOSE_ASK_OPEN"},
		routes: []string{"POST /api/v2/issues/{key}/close"},
	},
	"ReadCloseState": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ReadCloseState(ctx, callIssue))
		},
		routes: []string{"GET /api/v2/issues/{key}/close"},
	},
	"ReadVerificationCloseState": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			state, err := c.ReadVerificationCloseState(ctx, callIssue, callUUID)
			if err != nil {
				return err
			}
			if state.Verification == nil || len(state.Verification.Deliveries) != 1 {
				return fmt.Errorf("expected one verification delivery, got %+v", state.Verification)
			}
			coverage := state.Verification.Deliveries[0].HasResult
			if coverage == nil || *coverage {
				return fmt.Errorf("expected explicit false result coverage, got %+v", state.Verification.Deliveries[0])
			}
			return nil
		},
		answer: map[string]any{"verification.deliveries.has_result": false},
		routes: []string{"GET /api/v2/issues/{key}/close"},
	},
	"FoldCloseSequence": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			_, _, err := c.FoldCloseSequence(ctx, callIssue)
			return err
		},
		routes: []string{"GET /api/v2/issues/{key}/close"},
	},
	"PostNoticeComment": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.PostNoticeComment(ctx, callIssue, "body", "key", nil)
		},
		dropsAnswer: true,
		refusals:    slices.Concat(keyedRefusals, []string{"NOTICE_ARTIFACT_REFUSAL_INVALID"}),
		routes:      []string{"POST /api/v2/issues/{key}/notice-comments"},
	},
	"ReplyToDirectPost": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ReplyToDirectPost(ctx, callUUID, "session:planner", 1, "planner", "body")
		},
		dropsAnswer: true,
		routes:      []string{"POST /api/v2/comments/{id}/direct-replies"},
	},
	"OutageJoin": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.OutageJoin(ctx, dispatch.OutageJoin{Project: callProject, Item: 1, Effect: 1, Kind: "launch", Subject: "s", Episode: 1, LastError: "e"}))
		},
		refusals: slices.Concat(keyedRefusals, []string{dispatch.ParentContended}),
		routes:   []string{"POST /api/internal/projects/{key}/outages"},
	},
	"OutageEnd": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.OutageEnd(ctx, callProject, 1, 1)
		},
		dropsAnswer: true,
		refusals:    slices.Concat(keyedRefusals, []string{dispatch.ParentContended}),
		routes:      []string{"POST /api/internal/projects/{key}/outages"},
	},
	"PostRoleFailure": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.PostRoleFailure(ctx, callIssue, dispatch.RoleFailure{Kind: "start_failed", Role: "implementer", Session: "ses-1",
				Cause: "launch_refused", Detail: "the launch was refused", Launch: 1, At: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)})
		},
		dropsAnswer: true,
		routes:      []string{"POST /api/v2/issues/{key}/role-failures"},
	},
	"PutRoleHolders": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutRoleHolders(ctx, callIssue, []dispatch.RoleHolder{sampled[dispatch.RoleHolder](d, "IssueRoleHolderSetEntry")})
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueNotFound},
		routes:      []string{"PUT /api/v2/issues/{key}/role-holder-session-set"},
	},
	"PutStep": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutStep(ctx, callIssue, callUUID, sampled[report.StepWrite](d, "StepWriteInput"))
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueNotFound, dispatch.StepNotFound, steprecord.CodeWriter, steprecord.CodeOtherIssue},
		routes:      []string{"PUT /api/v2/issues/{key}/steps/{id}"},
	},
	"PutStepRating": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutStepRating(ctx, callIssue, callUUID, sampled[report.StepRatingWrite](d, "StepRatingInput"))
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueNotFound, dispatch.StepNotFound, steprecord.CodeWriter, steprecord.CodeOtherIssue},
		routes:      []string{"PUT /api/v2/issues/{key}/steps/{id}/rating"},
	},
	"PutStepExperiment": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutStepExperiment(ctx, callIssue, callUUID, sampled[report.StepExperimentWrite](d, "StepExperimentInput"))
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueNotFound, dispatch.StepNotFound, steprecord.CodeWriter, steprecord.CodeOtherIssue},
		routes:      []string{"PUT /api/v2/issues/{key}/steps/{id}/experiment"},
	},
	"PutStepCommits": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutStepCommits(ctx, callIssue, callUUID, sampled[report.StepCommitsWrite](d, "StepCommitsInput"))
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueNotFound, dispatch.StepNotFound, steprecord.CodeWriter, steprecord.CodeOtherIssue},
		routes:      []string{"PUT /api/v2/issues/{key}/steps/{id}/commit-set"},
	},
	"PutPlan": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutPlan(ctx, callIssue, callUUID, sampled[report.PlanWrite](d, "PlanRecordInput"))
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueNotFound, steprecord.CodeWriter, steprecord.CodePlanOtherIssue},
		routes:      []string{"PUT /api/v2/issues/{key}/plans/{id}"},
	},
	"PutAttestation": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutAttestation(ctx, callIssue, dispatch.AttestationKey{Generation: 1, Task: "build", Attester: "check", Place: 1},
				sampled[report.AttestationWrite](d, "AttestationInput"))
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IssueNotFound, steprecord.CodeWriter},
		routes:      []string{"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"},
	},
	"BindReportLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.BindReportLaunch(ctx, callIssue, callUUID, 1, sampled[report.Binding](d, "Binding"))
		},
		dropsAnswer: true,
		routes:      []string{"GET /api/v2/openapi", "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}"},
	},
	"RetireReportLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.RetireReportLaunch(ctx, callIssue, callUUID, 1))
		},
		refusals: []string{"RUN_REPORT_NOT_FOUND"},
		routes:   []string{"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}"},
	},
	"SealReportLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.SealReportLaunch(ctx, callIssue, callUUID, 1))
		},
		routes: []string{"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}"},
	},
	"CancelReportLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.CancelReportLaunch(ctx, callIssue, callUUID, 1)
		},
		dropsAnswer: true,
		routes:      []string{"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}"},
	},
	"RunReport": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.RunReport(ctx, callIssue, callUUID))
		},
		routes: []string{"GET /api/v2/issues/{key}/runs/{run}/report"},
	},
	"RunReportReceipt": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.RunReportReceipt(ctx, callIssue, callUUID, callUUID))
		},
		routes: []string{"GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}"},
	},
	"SubmitRunReport": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.SubmitRunReport(ctx, callIssue, callUUID, sampled[report.Submission](d, "Submission")))
		},
		refusals: keyedRefusals,
		routes:   []string{"PUT /api/v2/issues/{key}/runs/{run}/reports"},
	},
	"SubmitRunReportBody": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			body, err := json.Marshal(sampled[report.Submission](d, "Submission"))
			if err != nil {
				return err
			}
			return errorOf(c.SubmitRunReportBody(ctx, callIssue, callUUID, "key", body))
		},
		dropsAnswer: true,
		refusals:    slices.Concat(keyedRefusals, []string{dispatch.IssueNotFound, dispatch.IdempotencyAnswerNotKept}),
		routes:      []string{"PUT /api/v2/issues/{key}/runs/{run}/reports"},
	},
	"ApplyRunReport": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ApplyRunReport(ctx, callIssue, callUUID, callUUID)
		},
		dropsAnswer: true,
		routes:      []string{"PUT /api/v2/issues/{key}/runs/{run}/report-applications/{receipt}"},
	},
	"ReturnRunReport": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ReturnRunReport(ctx, callIssue, callUUID, callUUID, "reason")
		},
		dropsAnswer: true,
		routes:      []string{"PUT /api/v2/issues/{key}/runs/{run}/report-returns/{receipt}"},
	},
	"EndTaskCheckoutMismatch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.EndTaskCheckoutMismatch(ctx, callLaunch, callProof))
		},
		answer:   map[string]any{"result": "checkout_mismatch"},
		refusals: []string{"RUN_REPORT_NOT_FOUND", "RUN_REPORT_CONFLICT"},
		routes:   []string{"DELETE /api/v2/issues/{key}/runs/{run}/launches/{number}"},
	},
	"DeclareTaskWait": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.DeclareTaskWait(ctx, callIssue, "wait", sampled[report.TaskWaitDeclaration](d, "TaskWaitDeclaration")))
		},
		answer: map[string]any{"task_wait.id": "wait"},
		routes: []string{"PUT /api/v2/issues/{key}/workflow/waits/{id}"},
	},
	"DeclareTaskWaitBody": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			body, err := json.Marshal(map[string]any{"task_wait": sampled[report.TaskWaitDeclaration](d, "TaskWaitDeclaration")})
			if err != nil {
				return err
			}
			return errorOf(c.DeclareTaskWaitBody(ctx, callIssue, "wait", body))
		},
		dropsAnswer: true,
		routes:      []string{"PUT /api/v2/issues/{key}/workflow/waits/{id}"},
	},
	"EndTaskWait": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.EndTaskWait(ctx, callIssue, "wait", sampled[report.TaskWaitEnd](d, "TaskWaitEnd")))
		},
		answer: map[string]any{"task_wait.id": "wait"},
		routes: []string{"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement"},
	},
	"PutTaskPlan": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.PutTaskPlan(ctx, callIssue, "plan", sampled[dispatch.TaskPlanWrite](d, "PlanRecordInput")))
		},
		answer: map[string]any{"id": "plan"},
		routes: []string{"PUT /api/v2/issues/{key}/plans/{id}"},
	},
	"CheckPreparedPull": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.CheckPreparedPull(ctx, callIssue, sampled[dispatch.PreparedPullCheck](d, "PreparedPullCheckInput")))
		},
		routes: []string{"POST /api/v2/issues/{key}/workflow/prepared-pull-check"},
	},
	"OutsideTaskGrants": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.OutsideTaskGrants(ctx, callProject))
		},
		answer: map[string]any{"grants.issue": "OTHER-1", "grants.team_issue": callIssue},
		routes: []string{"GET /api/v2/projects/{key}/outside-task-grants"},
	},
	"Whoami": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.Whoami(ctx))
		},
		routes: []string{"GET /api/v2/me"},
	},
	"WorkflowSnapshot": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.WorkflowSnapshot(ctx, callIssue))
		},
		answer: map[string]any{"issue": callIssue, "attempts.round_state.failed": []string{"build"},
			"ci_failures.current.cursor": 7, "failure_rounds.superseded": false},
		routes:  []string{"GET /api/v2/issues/{key}/workflow"},
		headers: map[string]string{"Legion-Task-Return": "grouped"},
	},
	"TakeTask": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			take := sampled[dispatch.TaskTake](d, "TaskTake")
			take.TeamRun, take.HeldAttempt = callUUID, ""
			take.Retry = nil
			return errorOf(c.TakeTask(ctx, callIssue, "build", take))
		},
		answer:  map[string]any{"task": "build", "team_run": callUUID},
		routes:  []string{"POST /api/v2/issues/{key}/tasks/{task}/take"},
		headers: map[string]string{"Legion-Task-Return": "grouped"},
	},
	"TakeTask returning held work": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			take := sampled[dispatch.TaskTake](d, "TaskTake")
			take.TeamRun, take.RequestID, take.HeldAttempt = callUUID, callUUID, ""
			take.Capability = nil
			take.Retry = &report.TaskRetry{Attempt: callUUID, Receipt: callUUID, Inputs: []report.AttemptInput{}, Findings: []string{}}
			return errorOf(c.TakeTask(ctx, callIssue, "build", take))
		},
		answer:   map[string]any{"task": "build", "team_run": callUUID},
		refusals: []string{"QUERY_KEY_UNKNOWN"},
		routes:   []string{"POST /api/v2/issues/{key}/tasks/{task}/take"},
		headers:  map[string]string{"Legion-Task-Return": "grouped"},
	},
	"PutTaskLaunchExecution": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			running := sampled[report.LaunchExecution](d, "LaunchExecution")
			ended := running
			running.ScopeEnd = nil
			return errors.Join(c.PutTaskLaunchExecution(ctx, callIssue, callUUID, 1, running), c.PutTaskLaunchExecution(ctx, callIssue, callUUID, 1, ended))
		},
		dropsAnswer: true,
		routes:      []string{"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution"},
	},
	"ConfirmTaskLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.ConfirmTaskLaunch(ctx, callIssue, callUUID, 1, sampled[report.Binding](d, "Binding")))
		},
		answer:   map[string]any{"report_write_route": report.DurableWriteRoute},
		refusals: []string{"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"},
		routes:   []string{"GET /api/v2/openapi", "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}"},
	},
	"TaskLaunchEligible": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.TaskLaunchEligible(ctx, callLaunch, "session", callProof))
		},
		routes: []string{"GET /api/v2/issues/{key}/runs/{run}/launches/{number}"},
	},
	"TaskLaunchText": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.TaskLaunchText(ctx, callLaunch, "session", callProof))
		},
		answer:   map[string]any{"task_text.text": "Build the change."},
		routes:   []string{"GET /api/v2/issues/{key}/runs/{run}/launches/{number}"},
		refusals: []string{"RUN_REPORT_CONFLICT", "RUN_REPORT_FORBIDDEN", "RUN_REPORT_NOT_FOUND"},
	},
	"PostTaskLaunchNotice": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.PostTaskLaunchNotice(ctx, callLaunch, "session", callProof, approvalNoticeKey, approvalNoticeText))
		},
		answer:   approvalNoticeAnswer,
		routes:   []string{"POST /api/v2/issues/{key}/runs/{run}/launches/{number}/notices"},
		refusals: []string{dispatch.IssueNotFound, "RUN_REPORT_CONFLICT", "RUN_REPORT_NOT_FOUND", "TASK_LAUNCH_NOTICE_KEY_CONFLICT"},
	},
	"ReplayTaskLaunchNotice": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ReplayTaskLaunchNotice(ctx, callLaunch, "session", callProof, approvalNoticeKey, approvalNoticeText))
		},
		answer:   approvalNoticeAnswer,
		routes:   []string{"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/notices"},
		refusals: []string{dispatch.IssueNotFound, "RUN_REPORT_CONFLICT", "RUN_REPORT_NOT_FOUND", "TASK_LAUNCH_NOTICE_KEY_CONFLICT"},
	},
	"CloseTaskRelease": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.CloseTaskRelease(ctx, callIssue, "build", sampled[dispatch.TaskReleaseClose](d, "TaskCloseInput")))
		},
		answer: map[string]any{"task": "build"},
		routes: []string{"POST /api/v2/issues/{key}/tasks/{task}/release/close"},
	},
	"OpenTaskRelease": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.OpenTaskRelease(ctx, callIssue, "build", sampled[dispatch.TaskReleaseOpen](d, "TaskOpenInput")))
		},
		answer:   map[string]any{"task": "build"},
		routes:   []string{"POST /api/v2/issues/{key}/tasks/{task}/release/open"},
		refusals: []string{dispatch.IssueClosedCode},
	},
	"HandBackTaskRelease": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			open, act := sampled[dispatch.TaskReleaseOpen](d, "TaskOpenInput"), sampled[report.TaskHandback](d, "TaskHandback")
			return errorOf(c.HandBackTaskRelease(ctx, callIssue, "build", dispatch.TaskReleaseHandback{
				TeamRun: callUUID, Attempt: act.Attempt, Launch: uint64(act.Launch), BindingID: act.BindingID, ReleaseID: open.ReleaseID,
			}))
		},
		answer:   map[string]any{"task": "build"},
		routes:   []string{"POST /api/v2/issues/{key}/tasks/{task}/release/open"},
		refusals: []string{"TASK_HANDBACK_MISMATCH", "RUN_REPORT_CONFLICT"},
	},
	"ImportTaskWorkflow": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			body, err := json.Marshal(sampled[dispatch.TaskWorkflowImport](d, "TaskWorkflowImport"))
			if err != nil {
				return err
			}
			return errorOf(c.ImportTaskWorkflow(ctx, callIssue, body))
		},
		routes: []string{"PUT /api/v2/issues/{key}/workflow/import"},
	},
	"ReadTaskImportSteps": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ReadTaskImportSteps(ctx, callIssue))
		},
		refusals: []string{dispatch.IssueNotFound},
		routes:   []string{"GET /api/v2/issues/{key}/steps"},
	},
	"ContinueTaskWorkflow": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			body, err := json.Marshal(sampled[dispatch.TaskImportContinuation](d, "TaskImportContinuation"))
			if err != nil {
				return err
			}
			return errorOf(c.ContinueTaskWorkflow(ctx, callIssue, body))
		},
		routes: []string{"PUT /api/v2/issues/{key}/workflow/import/continuation"},
	},
	"PostComment": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.PostComment(ctx, callIssue, "body", "key")
		},
		dropsAnswer: true,
		refusals:    []string{dispatch.IdempotencyKeyReused, dispatch.IdempotencyKeyInFlight, dispatch.IdempotencyKeyCommitted},
		routes:      []string{"POST /api/v2/issues/{key}/comments"},
	},
	"ReplyInThread": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ReplyInThread(ctx, callIssue, callUUID, "ses_tester", "body")
		},
		dropsAnswer: true,
		routes:      []string{"POST /api/v2/issues/{key}/comments"},
	},
	"ReplyOnAsk": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ReplyOnAsk(ctx, callIssue, callUUID, "ses_tester", "body")
		},
		dropsAnswer: true,
		routes:      []string{"POST /api/v2/issues/{key}/comments"},
	},
	"ReplyToComment": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ReplyToComment(ctx, callUUID, "role:tester", 1, "ses_tester", "body")
		},
		dropsAnswer: true,
		routes:      []string{"POST /api/v2/comments/{id}/replies"},
	},
	"ReplyToMessage": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ReplyToMessage(ctx, callUUID, "role:tester", 1, "ses_tester", "body")
		},
		dropsAnswer: true,
		routes:      []string{"POST /api/v2/messages/{id}/replies"},
	},
}

var rawValues = map[string]reflect.Type{
	"ArtifactApprovalWithTrees.carries_version": reflect.TypeFor[*int](),
	"ArtifactApprovalWithTrees.kind":            reflect.TypeFor[string](),
	"ArtifactReviewRead.carries_version":        reflect.TypeFor[*int](),
	"ArtifactReviewRead.kind":                   reflect.TypeFor[string](),
	"CommentReadV2.deleted_at":                  reflect.TypeFor[*time.Time](),
	"LogPageOfEvent.items[]":                    reflect.TypeFor[dispatch.Event](),
	"PageOfScopedEvent.items[]":                 reflect.TypeFor[dispatch.Event](),
	"IssueCloseState.close_request_id":          reflect.TypeFor[*string](),
	"IssueListItemV2.created_at":                timeType,
	"IssueListItemV2.resolved_priority":         reflect.TypeFor[*int](),
	"IssueReadV2.created_at":                    timeType,
	"IssueReadV2.parent":                        reflect.TypeFor[*string](),
	"IssueReadV2.resolved_priority":             reflect.TypeFor[*int](),
	"TaskImportContinuation":                    reflect.TypeFor[dispatch.TaskImportContinuation](),
	"TaskWorkflowImport":                        reflect.TypeFor[dispatch.TaskWorkflowImport](),
	patchedIssue + ".created_at":                timeType,
	patchedIssue + ".resolved_priority":         reflect.TypeFor[*int](),
	"ProjectControllerInput.revision":           reflect.TypeFor[int64](),
	"ProjectControllerInput.session":            reflect.TypeFor[*string](),
}

var rawKinds = map[string][]string{
	"BlockAttributeValue.value": {"string", "integer"},
}

type exception string

const (
	undeclared      exception = "a field of a Go type that the document does not have"
	brought         exception = "a field that only the include of this name brings"
	leftOut         exception = "a field that the document does not require"
	nullReadsAsZero exception = "a field that can be null and that Go reads as a zero value"
	neverNil        exception = "a member that Go would send as null and that is never nil"
	notSent         exception = "a member that the document requires and that the daemon leaves out"
)

var fieldExceptions = map[exception]map[string][]string{
	undeclared: {
		"INFRA-1253 reads it, and no Dispatch answers it yet": {"ArtifactApprovalWithTrees current_sha256 digest_owed"},
		"the Go type also reads the answer that has it, and the daemon sends none": {
			"PlanTaskInput dependency_inputs guidance qualified_needs role_prompt text",
			"TaskImportLaunch ended_at report_write_route role_type scope_ended_at worker_key_bound",
		},
		"one Go type reads the asks and waits of an issue and those of its people": {
			"WorkflowAskRead wait",
			"WorkflowIssueWaitRead acknowledged ask_id current disposition link resolution task_wait",
		},
	},
	brought: {
		"blocks": {"ArtifactVersionText blocks"},
		"thread": {"AskV2 thread"},
	},
	leftOut: {
		"Dispatch leaves out an empty value": {
			"Actor owner proven",
			"ArtifactApprovalWithTrees ask_id at by kind reason seq version waiting_on",
			"ArtifactBlock attributes block_id",
			"ArtifactReadV2 approval role",
			"ArtifactV2 role",
			"AskV2 resolution",
			"AskAnswerWithTrees id",
			"AttemptLaunch agent_key binding_id placement report_write_route result role_type scope_ended_at session worker_key_bound",
			"AttemptPlanTaskWithTrees agent attests block_id child_issue dependency_inputs fixes_defect merges model needs pull_request qualified_needs repository role text type workspace",
			"ExternalLink kind",
			"IssueCloseState close_sequence",
			"IssueListItemV2 cancelled_close_seq rank_revision",
			patchedIssue + " admission_checked cancelled_close_seq rank_revision",
			"IssueReadV2 cancelled_close_seq rank_revision",
			"IssueWorkflowSnapshot checks ci_failures defects failure_rounds issue lifecycle open opening_github_reference plan_task project pull_requests repository revision tasks",
			"LaunchEnd binding_id",
			"OpeningGitHubReference kind",
			"PlanRecord attempts plan_group text_edit_base_version",
			"PlanRecordWithTrees attempts plan_group text_edit_base_version",
			"PlanTask agent attests block_id child_issue dependency_inputs fixes_defect merges model pull_request qualified_needs repository role text type workspace",
			"PlanTaskWithTrees agent attests block_id child_issue dependency_inputs fixes_defect merges model pull_request qualified_needs repository role text type workspace",
			"PreparedPullCheckResult prepared_placement_supported pull",
			"ProjectV2 default_repository",
			"TaskCheck ci_case",
			"TaskDependencyResult attempt evidence repository revision task_key",
			"TaskNeed task_key",
			"TaskPull base_commit github_readiness merge pull_id repository_id",
			"TaskRelease closed_at retired_without_end scope_end_census",
			"TaskSlot attempt authored cancellation child_closed_seq closed_at completed_without_commit delivery_ready dependency_inputs last_moved_at release_id release_required state take_repository team_run",
			"WorkflowAskRead waiting_on",
			"WorkflowAttemptRead bound_pull check_serial checks_not_passed custody_previous decision failure_round fix_check held_work legacy_review_id plan_id plan_version prepared_placement previous_attempt report role_type round_state started_at team_issue team_project team_run tested_commit",
			"WorkflowIssueAskRead waiting_on",
			"WorkflowIssueWaitRead deadline",
			"WorkflowNotice attempt original_session sequence session source_event_id thread_version",
			"WorkflowStatus write_id writer_role",
			"WorkflowWait task_wait",
			"WorkflowWaitRead acknowledged_event_id attempt deadline disposition task_key task_wait",
		},
		"only an answer at a past time leaves it out, and the daemon asks for none": {"ArtifactBlock id"},
		"only a close read that asks for verification returns the projection":       {"IssueCloseState verification"},
		"only delivery-specific blockers name checks":                               {"IssueCloseBlocker checks"},
		"Dispatch may know the merge without its pull request": {
			"IssueCloseCheckDelivery pull_request", "IssueCloseVerificationDelivery pull_request",
		},
		"an outstanding check may have no result for the delivery": {
			"IssueCloseCheckDelivery result_id", "IssueOutstandingCheck result_id",
		},
		"one of the two answers of the route has it": {
			"DeliveryRankDecision|DeliveryRankUnread bands first hidden_inputs holders rank_order rank_revisions read_set unread",
			"ProjectRankOrderAnswer|ProjectRankOrderUnread keys unread",
		},
	},
	nullReadsAsZero: {
		"no close is refused with an empty code":                             {"IssueCloseRecord code"},
		"no disposition is empty":                                            {"IssueCloseState disposition"},
		"no issue has an empty key":                                          {"Event issue_key", "ScopedEvent issue_key"},
		"no version has the number 0":                                        {"ArtifactV2 latest_version"},
		"the total is null only for a read with changed_after":               {"IssueListPageV2 total"},
		"legion tree-waits refuses a comment of no issue as another issue's": {"CommentReadV2 issue_key"},
		"no pull request is of the empty repository":                         {"IssueReadV2 resolved_repo"},
	},
	neverNil: {
		"the daemon makes the list before it fills it":              {"DeliveryRankRequest returned starting", "TaskOpenInput ended"},
		"a retained task without inputs is refused beforehand":      {"PreparedPullCheckInput inputs"},
		"the return uses a failure round read from Dispatch":        {"TaskFailureRound failed inputs members released reports"},
		"the daemon initializes both lists before sending a return": {"TaskRetry findings inputs"},
	},
	notSent: {
		"Dispatch reads a task of an imported plan without it": {"PlanTask attesters guidance role_prompt"},
	},
}

const (
	holdsActor     = "it holds an actor of Dispatch's model"
	besideActor    = "it holds no actor, and each answer or body that holds it holds one"
	exportedUnused = "Dispatch exports its type, and the daemon does not use it yet"
	untilExported  = "Dispatch does not export its type yet"
	joinsAnswers   = "the route answers one of several types, and it reads them all"
)

var ownReasons = []string{besideActor, joinsAnswers, untilExported, exportedUnused, holdsActor}

var documentedCommandReads = map[string]documentedCall{
	"tree-waits issue": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(dispatch.ReadPath[dispatch.TreeIssue](ctx, c, dispatch.TreeIssuePath(callIssue)))
		},
		routes: []string{"GET /api/v2/issues/{key}"},
	},
	"tree-waits comment": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(dispatch.ReadPath[dispatch.TreeNote](ctx, c, dispatch.TreeNotePath(callUUID)))
		},
		routes: []string{"GET /api/v2/comments/{id}"},
	},
}

var ownStructs = map[string][]string{
	holdsActor: {
		"dispatch.Actor",
		"dispatch.Artifact",
		"dispatch.Comment",
		"dispatch.Event",
		"dispatch.EventActor",
		"dispatch.TreeIssue",
		"dispatch.TreeNote",
		"dispatch.WorkflowAsk",
		"dispatch.WorkflowAskResolution",
		"dispatch.WorkflowPeople",
		"dispatch.WorkflowPeopleSource",
		"dispatch.WorkflowSnapshot",
		"dispatch.WorkflowStatus",
		"dispatch.WorkflowWait",
		"dispatch.actor",
		"dispatch.approvalResponse",
		"dispatch.artifactResponse",
		"dispatch.askReadResponse",
		"dispatch.claimResponse",
		"dispatch.designGatesWrite",
		"dispatch.issueResponse",
		"dispatch.issueSummaryResponse",
		"dispatch.noticePost",
		"dispatch.reviewResponse",
		"dispatch.roleFailureWrite",
		"dispatch.roleHoldersWrite",
		"dispatch.versionBlocksResponse",
		"unnamed ActorInput",
		"unnamed ArtifactUploadV2WithWriteAdviceOrDocumentWriteAdvice",
		"unnamed ArtifactReadV2",
		"unnamed ArtifactV2",
		"unnamed ArtifactVersionText",
		"unnamed AskResolutionWithTrees",
		"unnamed AskThread",
		"unnamed AskV2",
		"unnamed AttestationInput",
		"unnamed CommentReadV2",
		"unnamed CommentReplyInput",
		"unnamed CreateCommentInput",
		"unnamed DirectReplyInput",
		"unnamed IssuePatchAnswerWithWriteAdvice",
		"unnamed IssueRuns",
		"unnamed JsonArtifactUpload",
		"unnamed LegionSetting",
		"unnamed LogPageOfEvent",
		"unnamed MessageReadV2",
		"unnamed MessageReplyInput",
		"unnamed NoticeCommentInput",
		"unnamed PageOfScopedEvent",
		"unnamed PatchIssueV2Input",
		"unnamed PatchProjectV2Input",
		"unnamed PlanRecordInput",
		"unnamed ProjectControllerInput",
		"unnamed StepCommitsInput",
		"unnamed StepExperimentInput",
		"unnamed StepRatingInput",
		"unnamed StepWriteInput",
		"unnamed WorkflowWait",
	},
	besideActor: {
		"dispatch.DesignGateDocument",
		"dispatch.IssueLink",
		"dispatch.PlanDocument",
		"dispatch.RoleFailure",
		"dispatch.RoleHolder",
		"dispatch.TaskPlanWrite",
		"dispatch.WorkflowApprovalBasis",
		"dispatch.WorkflowApprovalInput",
		"dispatch.WorkflowAskAnswer",
		"dispatch.WorkflowAttempt",
		"dispatch.versionBlockAnswer",
		"unnamed AskAnswerWithTrees",
		"unnamed BlockAttributeValue",
	},
	exportedUnused: {
		"dispatch.PlanAttemptSummary",
		"dispatch.TaskCapability",
		"dispatch.TaskGrant",
		"dispatch.TaskImportPlanTask",
		"dispatch.TaskLaunchEnd",
		"dispatch.TaskRelease",
		"dispatch.TaskReleaseClose",
		"dispatch.TaskReleaseOpen",
		"dispatch.TaskTake",
		"dispatch.WorkflowAdmission",
		"dispatch.WorkflowCheck",
		"dispatch.WorkflowCheckSet",
		"dispatch.WorkflowChild",
		"dispatch.WorkflowDefect",
		"dispatch.WorkflowDependencyInput",
		"dispatch.WorkflowIssueState",
		"dispatch.WorkflowLaunch",
		"dispatch.WorkflowOpeningGitHubReference",
		"dispatch.WorkflowPlan",
		"dispatch.WorkflowPull",
		"dispatch.WorkflowQualifiedNeed",
		"dispatch.WorkflowTask",
		"dispatch.WorkflowTaskCancellation",
		"dispatch.WorkflowTaskGuidance",
		"dispatch.WorkflowTaskReference",
		"dispatch.WorkflowTaskSlot",
	},
	untilExported: {
		"dispatch.Caller",
		"dispatch.CloseBlocker",
		"dispatch.CloseCheck",
		"dispatch.CloseOutstandingCheck",
		"dispatch.CloseRecord",
		"dispatch.CloseRequest",
		"dispatch.CloseState",
		"dispatch.CloseVerification",
		"dispatch.CloseVerificationDelivery",
		"dispatch.IssuePullRequest",
		"dispatch.OutsideTaskGrant",
		"dispatch.PreparedPull",
		"dispatch.PreparedPullAnswer",
		"dispatch.PreparedPullCheck",
		"dispatch.TaskContinuationReceipt",
		"dispatch.TaskImportAttempt",
		"dispatch.TaskImportContinuation",
		"dispatch.TaskImportLaunch",
		"dispatch.TaskImportPersonWait",
		"dispatch.TaskImportPlan",
		"dispatch.TaskImportWait",
		"dispatch.TaskWorkflowImport",
		"dispatch.TaskWorkflowImportReceipt",
		"dispatch.WorkflowNotice",
		"dispatch.issuePullRequestPage",
		"dispatch.outageAnswer",
		"dispatch.outageBody",
		"dispatch.projectResponse",
		"unnamed IssueCloseState",
		"unnamed OutsideTaskGrants",
		"unnamed ProjectRankOrderAnswer|ProjectRankOrderUnread",
		"unnamed RunReportReturnInput",
		"unnamed WorkflowWaitAcknowledgement",
		"unnamed WorkflowWaitRequest",
	},
	joinsAnswers: {
		"unnamed DeliveryRankDecision|DeliveryRankUnread",
	},
}

type namedExceptions struct {
	fields   map[exception]map[string]bool
	raw      map[string]bool
	owned    map[string]string
	exported map[string]bool
}

func nameExceptions(t *testing.T) *namedExceptions {
	t.Helper()
	named := &namedExceptions{fields: map[exception]map[string]bool{}, raw: map[string]bool{}, owned: map[string]string{}, exported: exportedTypes(t)}
	for kind, reasons := range fieldExceptions {
		named.fields[kind] = map[string]bool{}
		for _, line := range slices.Concat(slices.Collect(maps.Values(reasons))...) {
			schema, fields, _ := strings.Cut(line, " ")
			for field := range strings.FieldsSeq(fields) {
				named.fields[kind][schema+"."+field] = false
			}
		}
	}
	return named
}

func (n *namedExceptions) has(kind exception, at string) bool {
	_, ok := n.fields[kind][at]
	if ok {
		n.fields[kind][at] = true
	}
	return ok
}

func (n *namedExceptions) include(at string) string {
	for include, lines := range fieldExceptions[brought] {
		for _, line := range lines {
			if schema, field, _ := strings.Cut(line, " "); schema+"."+field == at && n.has(brought, at) {
				return include
			}
		}
	}
	return ""
}

func (n *namedExceptions) rawValue(at string) (reflect.Type, bool) {
	value, ok := rawValues[at]
	if ok {
		n.raw[at] = true
	}
	return value, ok
}

func (n *namedExceptions) rawKind(at string) ([]string, bool) {
	kinds, ok := rawKinds[at]
	if ok {
		n.raw[at] = true
	}
	return kinds, ok
}

func (n *namedExceptions) own(t reflect.Type, schema, reason string) {
	name := t.String()
	if t.Name() == "" {
		name = "unnamed " + schema
	}
	if slices.Index(ownReasons, reason) > slices.Index(ownReasons, n.owned[name]) {
		n.owned[name] = reason
	}
}

func (n *namedExceptions) joinsExported(schemas string) bool {
	return strings.Contains(schemas, "|") && !slices.ContainsFunc(strings.Split(schemas, "|"), func(schema string) bool { return !n.exported[schema] })
}

func (n *namedExceptions) check(t *testing.T) {
	t.Helper()
	for kind, fields := range n.fields {
		for _, at := range slices.Sorted(maps.Keys(fields)) {
			if !fields[at] {
				t.Errorf("fieldExceptions names %s as %s, and no call meets it: delete it", at, kind)
			}
		}
	}
	for _, at := range slices.Sorted(maps.Keys(rawKinds)) {
		if !n.raw[at] {
			t.Errorf("rawKinds names %s, which no call meets: delete it", at)
		}
	}
	for _, at := range slices.Sorted(maps.Keys(rawValues)) {
		if !n.raw[at] {
			t.Errorf("rawValues names %s, which no call decodes raw: delete it", at)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(n.owned)) {
		if reason := n.owned[name]; !slices.Contains(ownStructs[reason], name) {
			t.Errorf("ownStructs does not list %q under %q", name, reason)
		}
	}
	for reason, names := range ownStructs {
		for _, name := range names {
			if n.owned[name] != reason {
				t.Errorf("ownStructs lists %q under %q, which is not so: delete it there", name, reason)
			}
		}
	}
}

func TestEachCallMatchesDispatchsDocument(t *testing.T) {
	document, named := readAPIDocument(t), nameExceptions(t)
	document.named = named
	for _, calls := range []map[string]documentedCall{documentedCalls, documentedCommandReads} {
		for _, name := range slices.Sorted(maps.Keys(calls)) {
			t.Run(name, func(t *testing.T) { checkCall(t, document, named, calls[name]) })
		}
	}
	named.check(t)
}

type documentedServer struct {
	t        *testing.T
	document *apiDocument
	named    *namedExceptions
	call     documentedCall
	routes   http.Handler
	faults   map[string]bool
	placed   map[string]bool
	declared map[string]bool
	sent     map[string]bool
	dropped  bool
	filled   bool
	where    string
	query    url.Values
	body     reflect.Type
	answered *apiSchema
	whole    []byte
	read     bool
}

func (s *documentedServer) settle() {
	if s.answered != nil && !s.read {
		s.dropped = true
		if !s.call.dropsAnswer {
			s.fault("the call does not read the answer through the client's decode")
		}
	}
	s.answered, s.read = nil, false
}

func (s *documentedServer) send(served, refused int) (requests int, err error) {
	s.filled = false
	client := dispatch.New("http://dispatch", 1, roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		requests++
		s.settle()
		w := httptest.NewRecorder()
		if requests <= served || requests > served+refused {
			s.routes.ServeHTTP(w, r)
		} else {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.WriteString(`{"code": "NO_ROUTE", "error": "no route for ` + r.Method + " " + r.URL.Path + `"}`)
		}
		return w.Result(), nil
	}))
	dispatch.ObserveWire(client, func(sent any) ([]byte, error) {
		s.body = reflect.TypeOf(sent)
		return json.Marshal(sent)
	}, func(raw []byte, into any) error {
		switch t := reflect.TypeOf(into).Elem(); {
		case s.answered == nil:
		case bytes.Equal(raw, s.whole):
			s.read = true
			s.compareType("decodes", t, s.answered)
		case !slices.Contains(slices.Collect(maps.Values(rawValues)), t):
			s.fault("the daemon decodes a part of the answer as %s: name the part and the type in rawValues", t)
		}
		return json.Unmarshal(raw, into)
	})
	err = s.call.send(s.t.Context(), client, s.document)
	s.settle()
	return requests, err
}

func (s *documentedServer) sendRefused(requests int) {
	for served := range requests {
		for refused := 1; ; refused++ {
			if sent, _ := s.send(served, refused); sent <= served+refused {
				break
			}
			if refused == 5 {
				s.t.Fatalf("the call sends request after request while each is refused")
			}
		}
	}
}

func (s *documentedServer) fault(format string, args ...any) {
	s.faults[s.where+": "+fmt.Sprintf(format, args...)] = true
}

func (s *documentedServer) compareType(verb string, t reflect.Type, schema *apiSchema) {
	name := s.document.resolve(schema, "").name
	s.t.Logf("%s: the daemon %s %s as %s", s.where, verb, name, t)
	types := goTypes{
		document: s.document, named: s.named, query: s.query, write: verb == "sends", actor: s.document.holdsActor(schema, map[string]bool{}),
		fault: s.fault, seen: map[string]bool{},
	}
	types.compare(t, schema, name, true)
}

func (s *documentedServer) takeBody(operation *apiOperation, r *http.Request) {
	var raw []byte
	if r.Body != nil {
		var err error
		if raw, err = io.ReadAll(r.Body); err != nil {
			s.t.Fatal(err)
		}
	}
	switch {
	case operation.RequestBody == nil && len(raw) > 0:
		s.fault("the call sends a body, and the document has none")
	case operation.RequestBody == nil:
	case len(raw) == 0:
		s.fault("the call sends no body, and the document has one")
	default:
		schema := operation.RequestBody.json()
		s.document.checkValue(decodeNumbers(s.t, raw), schema, "the body", s.fault)
		if s.body != nil {
			s.compareType("sends", s.body, schema)
		}
	}
	s.body = nil
}

func (s *documentedServer) serve(path string, operation *apiOperation) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.where, s.answered = r.Method+" "+path, nil
		s.sent[s.where] = true
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			s.fault("the query %q cannot be read: %v", r.URL.RawQuery, err)
		}
		s.query = query
		s.document.checkQuery(operation, query, s.fault)
		for _, parameter := range operation.Parameters {
			if parameter.In == "header" && parameter.Required && r.Header.Get(parameter.Name) == "" {
				s.fault("the request lacks the header %s", parameter.Name)
			}
		}
		for name, want := range s.call.headers {
			if got := r.Header.Get(name); got != want {
				s.fault("the request header %s is %q, want %q", name, got, want)
			}
		}
		for _, code := range s.call.refusals {
			if operation.refuses(code) {
				s.declared[code] = true
			}
		}
		s.takeBody(operation, r)
		status, schema := operation.success()
		if s.call.answerOf != "" {
			schema = &apiSchema{Ref: "#/components/schemas/" + s.call.answerOf}
			if _, answers := operation.success(); !slices.ContainsFunc(answers.OneOf, func(of *apiSchema) bool { return of.Ref == schema.Ref }) {
				s.fault("%s is no answer of the route", s.call.answerOf)
			}
		}
		w.Header().Set(dispatch.IdempotencyKeyHeader, r.Header.Get(dispatch.IdempotencyKeyHeader))
		continued := query.Get("continuation") == "true"
		if continued {
			next := r.URL.Query()
			next.Del("continuation")
			next.Set("page_token", "sample")
			w.Header().Add("Link", "<"+r.URL.Path+"?"+next.Encode()+`>; rel="next"`)
		}
		w.WriteHeader(status)
		if path == "/api/v2/openapi" {
			_, _ = io.WriteString(w, `{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`)
		}
		if schema == nil {
			return
		}
		value, _ := s.document.sample(schema)
		for at, member := range s.call.answer {
			s.placed[at] = put(value, at, member) || s.placed[at]
		}
		if continued || query.Has("page_token") {
			put(value, "total", 2)
		}
		if s.call.fullPage && !s.filled {
			s.filled = true
			fill(s.t, value, query.Get("limit"))
		}
		raw, err := json.Marshal(value)
		if err != nil {
			s.t.Fatal(err)
		}
		s.document.checkValue(decodeNumbers(s.t, raw), schema, "the test's own answer", s.fault)
		s.answered, s.whole = schema, raw
		_, _ = w.Write(raw)
	}
}

func fill(t *testing.T, answer any, limit string) {
	t.Helper()
	count, err := strconv.Atoi(limit)
	page, _ := answer.(map[string]any)
	items, _ := page["items"].([]any)
	if err != nil || len(items) != 1 {
		t.Fatalf("the answer %v has no one item to repeat to the limit %q: %v", answer, limit, err)
	}
	page["items"] = slices.Repeat(items, count)
}

func checkCall(t *testing.T, document *apiDocument, named *namedExceptions, call documentedCall) {
	mux := http.NewServeMux()
	server := &documentedServer{
		t: t, document: document, named: named, call: call, routes: mux,
		faults: map[string]bool{}, placed: map[string]bool{}, declared: map[string]bool{}, sent: map[string]bool{},
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		server.where = r.Method + " " + r.URL.Path
		server.sent[server.where] = true
		if !strings.HasPrefix(r.URL.Path, "/api/v1/") {
			server.fault("the document has no such route")
		}
		http.NotFound(w, r)
	})
	for path, methods := range document.paths {
		for method, operation := range methods {
			mux.HandleFunc(strings.ToUpper(method)+" "+path, server.serve(path, operation))
		}
	}
	requests, err := server.send(0, 0)
	if err != nil {
		t.Errorf("the call failed: %v", err)
	}
	if requests == 0 {
		t.Error("the call sent no request")
	}
	if call.fullPage && requests < 2 {
		t.Error("the call does not go on after a full page")
	}
	server.sendRefused(requests)
	for at := range call.answer {
		if !server.placed[at] {
			t.Errorf("no answer has the member %s to set", at)
		}
	}
	for _, code := range call.refusals {
		if !server.declared[code] {
			t.Errorf("no route of this call refuses with %s", code)
		}
	}
	if sent := slices.Sorted(maps.Keys(server.sent)); !slices.Equal(sent, slices.Sorted(slices.Values(call.routes))) {
		t.Errorf("the call sends its requests to %q, and its routes are %q", sent, call.routes)
	}
	if call.dropsAnswer && !server.dropped {
		t.Error("the call reads each answer: delete its dropsAnswer")
	}
	for _, message := range slices.Sorted(maps.Keys(server.faults)) {
		t.Error(message)
	}
}

// The per-type data the OpenAPI emitter reads: the schema names that differ from their Go type's,
// what each json.RawMessage field's bytes carry, the schema fragments written out where no Go
// type names them, and the multipart body the upload routes take. They stand apart from
// openapi.go so that file is the reflection and the operation building alone, and so a reader
// looking for "what does this field hold" finds the tables without reading the walk.
package api

import (
	"reflect"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/lists"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

var schemaNames = map[reflect.Type]string{
	reflect.TypeOf(issues.RankBand{}):    "BandEntries",
	reflect.TypeOf(issues.RankHolder{}):  "Holder",
	reflect.TypeOf(issues.RankReadSet{}): "ReadSet",
	reflect.TypeOf(issues.RankUnread{}):  "Unread",

	reflect.TypeOf(apiissues.IssueSummary{}):                 "IssueReferenceSummary",
	reflect.TypeOf(askroutes.OpenAskOwner{}):                 "OpenAskItemOwner",
	reflect.TypeOf(askroutes.MyAnswerItemV2{}):               "MyAnswerRow",
	reflect.TypeOf(core.Page[askroutes.MyAnswerItemV2]{}):    "PageOfMyAnswerRow",
	reflect.TypeOf(askroutes.MyAnswerV2{}):                   "MyAnswerRowAnswer",
	reflect.TypeOf(askroutes.MyReplyV2{}):                    "MyAnswerRowReply",
	reflect.TypeOf(askroutes.MyAgreementV2{}):                "MyAnswerAgreement",
	reflect.TypeOf(issues.Actor{}):                           "IssueStateActor",
	reflect.TypeOf(issues.ActorAct{}):                        "IssueStateActorAct",
	reflect.TypeOf(issues.ActorOrigin{}):                     "IssueStateActorOrigin",
	reflect.TypeOf(issues.StateInput{}):                      "IssueStateInput",
	reflect.TypeOf(invocations.Response{}):                   "InvocationRead",
	reflect.TypeOf(invocations.Step{}):                       "InvocationStep",
	reflect.TypeOf(apilegion.IssueWorkflowRead{}):            "IssueWorkflowSnapshot",
	reflect.TypeOf(apilegion.ProjectPlansRead{}):             "ProjectPlans",
	reflect.TypeOf(apilegion.FinishedIssueRead{}):            "FinishedIssue",
	reflect.TypeOf(core.Page[apilegion.FinishedIssueRead]{}): "PageOfFinishedIssue",
	reflect.TypeOf(legionkit.PlanFactsRead{}):                "PlanFacts",

	reflect.TypeOf(conversations.AcceptedComment{}):      "AcceptSuggestionResponse",
	reflect.TypeOf(core.AcceptedDelivery{}):              "AcceptedMessageDelivery",
	reflect.TypeOf(core.AgentResponse{}):                 "Agent",
	reflect.TypeOf(core.ClaimAnswer{}):                   "ClaimedIssue",
	reflect.TypeOf(core.CommentInput{}):                  "CreateCommentInput",
	reflect.TypeOf(apiaccess.CreateAgentTokenResponse{}): "CreatedAgentToken",
	reflect.TypeOf(documents.DocumentSummary{}):          "DocumentReferenceSummary",
	reflect.TypeOf(apiinbox.InboxAsk{}):                  "InboxRow",
	reflect.TypeOf(apiissues.IssueDetail{}):              "IssueDetails",
	reflect.TypeOf(core.RankInput{}):                     "IssueRankInput",
	reflect.TypeOf(apiissues.IssueSummaryDocument{}):     "IssueReferenceSummaryDocument",
	reflect.TypeOf(core.ReplyRead{}):                     "MessageReplyResult",
	reflect.TypeOf(checkkit.CheckResultInput{}):          "RecordCheckResultInput",
	reflect.TypeOf(checkkit.CarryCheckResultInput{}):     "CarryCheckResultInput",
	reflect.TypeOf(search.RelatedRequest{}):              "RelatedCheckInput",
	reflect.TypeOf(graphkit.DefinitionRead{}):            "Definition",
	reflect.TypeOf(reviewer.Definition{}):                "DefinitionMeaning",

	reflect.TypeOf(displaymodel.ShapedAsk{}):                "AskWithTrees",
	reflect.TypeOf(displaymodel.AskOptionRead{}):            "AskOptionWithTrees",
	reflect.TypeOf(displaymodel.AskAnswerWithTree{}):        "AskAnswerWithTrees",
	reflect.TypeOf(displaymodel.AskResolutionWithTree{}):    "AskResolutionWithTrees",
	reflect.TypeOf(displaymodel.AskEditRead{}):              "AskEditWithTrees",
	reflect.TypeOf(displaymodel.AskEditPreviousRead{}):      "AskEditPreviousWithTrees",
	reflect.TypeOf(displaymodel.ShapedComment{}):            "CommentWithTrees",
	reflect.TypeOf(displaymodel.MentionRead{}):              "CommentMentionRead",
	reflect.TypeOf(displaymodel.SuggestionRead{}):           "SuggestionWithTrees",
	reflect.TypeOf(core.ShapedMessage{}):                    "MessageWithTrees",
	reflect.TypeOf(displaymodel.ReplyBlockRead{}):           "ReplyBlockWithTrees",
	reflect.TypeOf(documentkit.ArtifactRead{}):              "ArtifactWithTrees",
	reflect.TypeOf(displaymodel.ArtifactApprovalWithTree{}): "ArtifactApprovalWithTrees",
	reflect.TypeOf(graphkit.GraphExcerptRead{}):             "GraphExcerptWithTrees",
	reflect.TypeOf(graph.GraphEdgeRead{}):                   "GraphEdgeWithTrees",
	reflect.TypeOf(displaymodel.GraphNodeWithTree{}):        "GraphNodeWithTrees",
	reflect.TypeOf(core.RunReportRead{}):                    "ReceiptWithTrees",
	reflect.TypeOf(legionkit.PlanRecordRead{}):              "PlanRecordWithTrees",
	reflect.TypeOf(legionkit.PlanTaskRead{}):                "PlanTaskWithTrees",
	reflect.TypeOf(legionkit.AttemptPlanTaskRead{}):         "AttemptPlanTaskWithTrees",
	reflect.TypeOf(displaymodel.AskRewriteRead{}):           "TextRewriteWithTrees",
	reflect.TypeOf(displaymodel.RewriteWordingRead{}):       "TextWordingWithTrees",
	reflect.TypeOf(checks.ArchitectureTreeRead{}):           "ArchitectureTree",
	reflect.TypeOf(graph.GraphReferencesRead{}):             "GraphReferences",
	reflect.TypeOf(documentkit.HandoffRead{}):               "Handoff",
	reflect.TypeOf(nodes.IssueReferencesRead{}):             "IssueReferences",
	reflect.TypeOf(nodes.ReferenceLinkRead{}):               "ReferenceLink",
	reflect.TypeOf(apiissues.ProposedExcerptRead{}):         "GraphExcerpt",

	reflect.TypeOf(documents.ArtifactReferencesRead{}):  "ArtifactReferences",
	reflect.TypeOf(documents.MyReviewRead{}):            "MyReviewRow",
	reflect.TypeOf(documents.MyReviewsRead{}):           "MyReviewsResponse",
	reflect.TypeOf(core.Page[documents.MyReviewRead]{}): "PageOfMyReviewRow",

	reflect.TypeOf(displaymodel.ReferencedByWithTree{}):     "ReferencedBy",
	reflect.TypeOf(displaymodel.SessionAnswerWithTrees{}):   "SessionAnswer",
	reflect.TypeOf(displaymodel.SessionAnswerAskWithTree{}): "SessionAnswerAsk",
	reflect.TypeOf(displaymodel.TextAskWithTrees{}):         "TextAsk",

	reflect.TypeOf(nodes.CollaboratorPerson{}): "IssueCollaboratorPerson",
	reflect.TypeOf(nodes.CollaboratorAgent{}):  "IssueCollaboratorAgent",
	reflect.TypeOf(nodes.CollaboratorLegion{}): "IssueCollaboratorLegion",

	reflect.TypeOf(model.Mention{}):        "CommentMention",
	reflect.TypeOf(model.NodeParent{}):     "GraphNodeParent",
	reflect.TypeOf(model.SearchArtifact{}): "SearchArtifactRef",
	reflect.TypeOf(docs.RebuildReport{}):   "ArtifactRebuildReport",
	reflect.TypeOf(pmdoc.Candidate{}):      "TargetCandidate",

	reflect.TypeOf(cipherwire.PendingResponse{}):   "CredentialPendingResponse",
	reflect.TypeOf(cipherwire.PendingEntry{}):      "CredentialPendingRow",
	reflect.TypeOf(cipherwire.RecordSessionResp{}): "CredentialSession",

	reflect.TypeOf(goingplan.Plan{}):   "GoingPlan",
	reflect.TypeOf(goingplan.Row{}):    "GoingPlanRow",
	reflect.TypeOf(goingplan.Holder{}): "GoingPlanHolder",

	reflect.TypeOf(itemblocks.Carried{}): "CarriedBlock",

	reflect.TypeOf(legion.Settings{}):  "LegionSetting",
	reflect.TypeOf(legion.RoleClaim{}): "LegionRoleClaim",

	reflect.TypeOf(telemetry.IssueSegment{}): "IssueSegmentFigure",
	reflect.TypeOf(telemetry.IssueStage{}):   "IssueStageFigure",
	reflect.TypeOf(telemetry.StageStat{}):    "StageStat",
	reflect.TypeOf(telemetry.TypeSummary{}):  "IssueTypeSummary",

	reflect.TypeOf(hostedci.Answer{}):        "HostedCICensusAnswer",
	reflect.TypeOf(hostedci.CensusRequest{}): "HostedCICensusRequest",
	reflect.TypeOf(hostedci.Coverage{}):      "HostedCICoverage",
	reflect.TypeOf(hostedci.Facts{}):         "HostedCIFacts",
	reflect.TypeOf(hostedci.FactsRequest{}):  "HostedCIFactsRequest",
	reflect.TypeOf(hostedci.JobFact{}):       "HostedCIJobFact",
	reflect.TypeOf(hostedci.RunFact{}):       "HostedCIRunFact",
	reflect.TypeOf(hostedci.Scope{}):         "HostedCIScope",
}

type rawFieldKeyOf struct {
	Owner reflect.Type
	Field string
}

type rawField struct {
	GoType    any
	Fragment  map[string]any
	Nullable  bool
	MapValues bool
}

var openAPIPluginReceiptToAccept = map[string]any{
	"type": "number", "minimum": 0, "maximum": conversations.MaxPluginReceiptToAcceptMS,
	"description": "Elapsed milliseconds on the plugin's monotonic clock, from relay receipt to accept",
}

var rawFieldSchemas = map[rawFieldKeyOf]rawField{
	{reflect.TypeOf(conversations.AcceptDeliveryInput{}), "envoy_stored_at"}:                  rawField{Fragment: openAPITimestamp},
	{reflect.TypeOf(conversations.AcceptDeliveryInput{}), "plugin_receipt_to_accept_ms"}:      rawField{Fragment: openAPIPluginReceiptToAccept},
	{reflect.TypeOf(conversations.AcceptDeliveryStateInput{}), "envoy_stored_at"}:             rawField{Fragment: openAPITimestamp},
	{reflect.TypeOf(conversations.AcceptDeliveryStateInput{}), "plugin_receipt_to_accept_ms"}: rawField{Fragment: openAPIPluginReceiptToAccept},

	{reflect.TypeOf(askroutes.AnswerAskInput{}), "expected_answer_at"}:       rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(askroutes.AnswerAskInput{}), "expected_edited_at"}:       rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(askroutes.DeclineAskStateInput{}), "expected_edited_at"}: rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(apiinbox.AskMarkV2Input{}), "snoozed_until"}:             rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(issuekit.CreateIssueInput{}), "assignee"}:                rawField{Fragment: openAPIPersonEmail, Nullable: true},
	{reflect.TypeOf(apiissues.IssueDesignGatesInput{}), "open"}:              rawField{Fragment: map[string]any{"type": []any{"null", "boolean"}}},
	{reflect.TypeOf(apiissues.PatchIssueV2Input{}), "design_gates_open"}:     rawField{Fragment: map[string]any{"type": "boolean"}, Nullable: true},
	{reflect.TypeOf(apiissues.PatchIssueV2Input{}), "check_in"}:              rawField{GoType: apiissues.CheckInInput{}, Nullable: true},
	{reflect.TypeOf(apiissues.PatchIssueV2Input{}), "milestones"}:            rawField{GoType: apiissues.MilestoneInput{}, Nullable: true, MapValues: true},
	{reflect.TypeOf(apiissues.MilestoneInput{}), "due_date"}:                 rawField{Fragment: openAPIDay, Nullable: true},
	{reflect.TypeOf(apiissues.MilestoneInput{}), "expected_at"}:              rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(apiissues.IssueReadV2{}), "check_in"}:                    rawField{GoType: apiissues.CheckInView{}, Nullable: true},
	{reflect.TypeOf(apiissues.IssueCheckInAnswer{}), "check_in"}:             rawField{GoType: apiissues.CheckInView{}, Nullable: true},
	{reflect.TypeOf(lists.IssueListPageV2{}.Items).Elem(), "check_in"}:       rawField{GoType: apiissues.CheckInView{}, Nullable: true},
	{reflect.TypeOf(core.UpdateIssueInput{}), "assignee"}:                    rawField{Fragment: openAPIPersonEmail, Nullable: true},
	{reflect.TypeOf(issuekit.CreateIssueInput{}), "components"}:              rawField{GoType: issuekit.IssueComponentsInput{}, Nullable: true},
	{reflect.TypeOf(core.UpdateIssueInput{}), "components"}:                  rawField{GoType: issuekit.IssueComponentsInput{}, Nullable: true},
	{reflect.TypeOf(core.UpdateIssueInput{}), "parent"}:                      rawField{Fragment: openAPIIssueKey, Nullable: true},
	{reflect.TypeOf(issuekit.CreateIssueInput{}), "priority"}:                rawField{Fragment: openAPIIssuePriority, Nullable: true},
	{reflect.TypeOf(core.UpdateIssueInput{}), "priority"}:                    rawField{Fragment: openAPIIssuePriority, Nullable: true},
	{reflect.TypeOf(issuekit.CreateIssueInput{}), "repo"}:                    rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(core.UpdateIssueInput{}), "repo"}:                        rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(apiaccess.ProjectDefaultRepositoryInput{}), "repo"}:      rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(apiaccess.PatchProjectV2Input{}), "default_repository"}:  rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(issuekit.CreateIssueInput{}), "due_date"}:                rawField{Fragment: openAPIDay, Nullable: true},
	{reflect.TypeOf(core.UpdateIssueInput{}), "due_date"}:                    rawField{Fragment: openAPIDay, Nullable: true},
	{reflect.TypeOf(issuekit.CreateIssueInput{}), "blocked_by"}:              rawField{Fragment: openAPICreateIssueDependencies},
	{reflect.TypeOf(core.UpdateIssueInput{}), "blocked_by"}:                  rawField{Fragment: openAPIUpdateIssueDependencies},
	{reflect.TypeOf(issuekit.CreateIssueInput{}), "needs"}:                   rawField{Fragment: openAPICreateIssueDependencies},
	{reflect.TypeOf(core.UpdateIssueInput{}), "needs"}:                       rawField{Fragment: openAPIUpdateIssueDependencies},
	{reflect.TypeOf(legionwire.ProjectControllerWrite{}), "session"}:         rawField{Fragment: map[string]any{"type": "string", "minLength": 1}, Nullable: true},
	{reflect.TypeOf(legionwire.ProjectControllerWrite{}), "revision"}:        rawField{Fragment: map[string]any{"type": "integer", "minimum": 0}},
	{reflect.TypeOf(documentkit.JsonArtifactUpload{}), "primary"}:            uploadPrimaryField,
	{reflect.TypeOf(documents.JsonAgentArtifactUpload{}), "primary"}:         uploadPrimaryField,
	{reflect.TypeOf(documents.PremortemConvertInput{}), "prevented_by"}:      rawField{GoType: []documents.PremortemEntry{}},
	{reflect.TypeOf(apiissues.PatchPriorityExpected{}), "title"}:             rawField{Fragment: openAPIExpectedValues, Nullable: true},
	{reflect.TypeOf(apiissues.PatchPriorityExpected{}), "description"}:       rawField{Fragment: openAPIExpectedValues, Nullable: true},
	{reflect.TypeOf(hostedci.CensusRequest{}), "receipt"}: rawField{Nullable: true, Fragment: map[string]any{
		"type":                 "object",
		"additionalProperties": map[string]any{},
		"description": "the complete census receipt of the census contract, version 1, which the census's producer " +
			"publishes to close it; absent or null to open the request or to read its state",
	}},
	{reflect.TypeOf(hostedci.Answer{}), "receipt"}: rawField{Fragment: map[string]any{
		"type":                 "object",
		"additionalProperties": map[string]any{},
		"description": "the census receipt of the census contract, version 1, as its producer " +
			"published it; present where state is complete",
	}},
	{reflect.TypeOf(graph.ReferenceRead{}), "body"}: rawField{Fragment: map[string]any{
		"type":                 "object",
		"additionalProperties": map[string]any{},
		"description": "the JSON body the single read named by read answers, as its own route " +
			"answers it: that route's success body, or its refusal at status",
	}},
}

type itemUnion struct {
	Key  string
	Arms map[string]reflect.Type
}

var itemUnions = map[reflect.Type]itemUnion{
	reflect.TypeOf(apiinbox.MarkItemV2{}):      {Key: "kind", Arms: apiinbox.MarkArms},
	reflect.TypeOf(askroutes.MyAnswerItemV2{}): {Key: "kind", Arms: askroutes.MyAnswerArms()},
}

var (
	openAPITimestamp = map[string]any{
		"type": "string", "format": "date-time",
		"description": "an RFC3339 timestamp",
	}
	openAPIPersonEmail = map[string]any{
		"type": "string", "format": "email",
		"description": "the lowercase email of a person who has signed in to Dispatch",
	}
	openAPIIssueKey = map[string]any{
		"type":        "string",
		"description": "an issue key, such as CORE-123",
	}
	openAPICreateIssueDependencies = map[string]any{
		"type": []any{"array", "null"}, "items": map[string]any{"type": "string"},
	}
	openAPIUpdateIssueDependencies = map[string]any{
		"type": []any{"null", "array"}, "items": map[string]any{"type": "string"},
	}
	openAPIIssuePriority = map[string]any{
		"type": "integer", "minimum": 0, "maximum": 3,
		"description": "an issue priority, P0 to P3. " +
			"Board rank orders admission, the merge window and the next issue. Numeric priority does not. " +
			"These P0 effects remain until a later change retires them: P0 starts bypass ordinary start limits, subject to a separate P0 cap, " +
			"and P0 work uses the high model-gateway class. " +
			"A holder's resolved priority decides which cap counts it and which gateway class it gets.",
	}
	openAPIRepository = map[string]any{
		"type":        "string",
		"description": `a GitHub repository as "owner/name"`,
	}
	openAPIDay = map[string]any{
		"type":        "string",
		"format":      "date",
		"pattern":     "^[0-9]{4}-[0-9]{2}-[0-9]{2}$",
		"description": `a calendar day as "YYYY-MM-DD" (0001-01-01 to 9999-12-31)`,
	}
	openAPIExpectedValues = map[string]any{
		"anyOf": []any{
			map[string]any{"type": "string"},
			map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1},
		},
		"description": "the value the edit began from, or a list of the values the write may go over",
	}

	uploadPrimaryField = rawField{Fragment: map[string]any{
		"type": "boolean",
		"description": "refused whenever present, JSON or multipart (400 ARTIFACT_INPUT): " +
			"an artifact is made the issue's spec at issue creation and never by an upload",
	}}
)

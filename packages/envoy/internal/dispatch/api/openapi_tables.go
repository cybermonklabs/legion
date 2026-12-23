// The per-type data the OpenAPI emitter reads: the schema names that differ from their Go type's,
// what each json.RawMessage field's bytes carry, the schema fragments written out where no Go
// type names them, and the multipart body the upload routes take. They stand apart from
// openapi.go so that file is the reflection and the operation building alone, and so a reader
// looking for "what does this field hold" finds the tables without reading the walk.
package api

import (
	"maps"
	"reflect"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

var schemaNames = map[reflect.Type]string{
	reflect.TypeOf(issueSummary{}):                    "IssueReferenceSummary",
	reflect.TypeOf(openAskOwner{}):                    "OpenAskItemOwner",
	reflect.TypeOf(displaymodel.MyAnswerItem{}):       "MyAnswerRow",
	reflect.TypeOf(page[displaymodel.MyAnswerItem]{}): "PageOfMyAnswerRow",

	reflect.TypeOf(acceptedComment{}):          "AcceptSuggestionResponse",
	reflect.TypeOf(acceptedDelivery{}):         "AcceptedMessageDelivery",
	reflect.TypeOf(agentResponse{}):            "Agent",
	reflect.TypeOf(userAskSnooze{}):            "AskSnooze",
	reflect.TypeOf(claimAnswer{}):              "ClaimedIssue",
	reflect.TypeOf(commentInput{}):             "CreateCommentInput",
	reflect.TypeOf(createAgentTokenResponse{}): "CreatedAgentToken",
	reflect.TypeOf(documentSummary{}):          "DocumentReferenceSummary",
	reflect.TypeOf(inboxAsk{}):                 "InboxRow",
	reflect.TypeOf(issueDetail{}):              "IssueDetails",
	reflect.TypeOf(rankInput{}):                "IssueRankInput",
	reflect.TypeOf(issueSummaryDocument{}):     "IssueReferenceSummaryDocument",
	reflect.TypeOf(replyRead{}):                "MessageReplyResult",
	reflect.TypeOf(checkResultInput{}):         "RecordCheckResultInput",
	reflect.TypeOf(relatedRequest{}):           "RelatedCheckInput",
	reflect.TypeOf(definitionRead{}):           "Definition",
	reflect.TypeOf(reviewer.Definition{}):      "DefinitionMeaning",

	reflect.TypeOf(shapedAsk{}):                             "AskWithTrees",
	reflect.TypeOf(askOptionRead{}):                         "AskOptionWithTrees",
	reflect.TypeOf(displaymodel.AskAnswerWithTree{}):        "AskAnswerWithTrees",
	reflect.TypeOf(displaymodel.AskResolutionWithTree{}):    "AskResolutionWithTrees",
	reflect.TypeOf(askEditRead{}):                           "AskEditWithTrees",
	reflect.TypeOf(askEditPreviousRead{}):                   "AskEditPreviousWithTrees",
	reflect.TypeOf(shapedComment{}):                         "CommentWithTrees",
	reflect.TypeOf(shapedMessage{}):                         "MessageWithTrees",
	reflect.TypeOf(replyBlockRead{}):                        "ReplyBlockWithTrees",
	reflect.TypeOf(artifactRead{}):                          "ArtifactWithTrees",
	reflect.TypeOf(displaymodel.ArtifactApprovalWithTree{}): "ArtifactApprovalWithTrees",
	reflect.TypeOf(graphExcerptRead{}):                      "GraphExcerptWithTrees",
	reflect.TypeOf(graphEdgeRead{}):                         "GraphEdgeWithTrees",
	reflect.TypeOf(askRewriteRead{}):                        "TextRewriteWithTrees",
	reflect.TypeOf(rewriteWordingRead{}):                    "TextWordingWithTrees",
	reflect.TypeOf(architectureTreeRead{}):                  "ArchitectureTree",
	reflect.TypeOf(graphReferencesRead{}):                   "GraphReferences",
	reflect.TypeOf(handoffRead{}):                           "Handoff",
	reflect.TypeOf(issueReferencesRead{}):                   "IssueReferences",
	reflect.TypeOf(referenceLinkRead{}):                     "ReferenceLink",
	reflect.TypeOf(proposedExcerptRead{}):                   "GraphExcerpt",

	reflect.TypeOf(artifactReferencesRead{}): "ArtifactReferences",
	reflect.TypeOf(myReviewRead{}):           "MyReviewRow",
	reflect.TypeOf(myReviewsRead{}):          "MyReviewsResponse",

	reflect.TypeOf(displaymodel.ReferencedByWithTree{}):     "ReferencedBy",
	reflect.TypeOf(displaymodel.SessionAnswerWithTrees{}):   "SessionAnswer",
	reflect.TypeOf(displaymodel.SessionAnswerAskWithTree{}): "SessionAnswerAsk",
	reflect.TypeOf(displaymodel.TextAskWithTrees{}):         "TextAsk",

	reflect.TypeOf(collaboratorPerson{}): "IssueCollaboratorPerson",
	reflect.TypeOf(collaboratorAgent{}):  "IssueCollaboratorAgent",
	reflect.TypeOf(collaboratorLegion{}): "IssueCollaboratorLegion",

	reflect.TypeOf(model.Mention{}):        "CommentMention",
	reflect.TypeOf(model.NodeParent{}):     "GraphNodeParent",
	reflect.TypeOf(model.SearchArtifact{}): "SearchArtifactRef",
	reflect.TypeOf(docs.RebuildReport{}):   "ArtifactRebuildReport",
	reflect.TypeOf(pmdoc.Candidate{}):      "TargetCandidate",

	reflect.TypeOf(wire.PendingResponse{}):   "CredentialPendingResponse",
	reflect.TypeOf(wire.PendingEntry{}):      "CredentialPendingRow",
	reflect.TypeOf(wire.RecordSessionResp{}): "CredentialSession",

	reflect.TypeOf(goingplan.Plan{}):   "GoingPlan",
	reflect.TypeOf(goingplan.Row{}):    "GoingPlanRow",
	reflect.TypeOf(goingplan.Holder{}): "GoingPlanHolder",

	reflect.TypeOf(delivery.DeliveryComponentView{}):     "DeliveryComponent",
	reflect.TypeOf(measures.DailyPoint{}):                "DeliveryDailyPoint",
	reflect.TypeOf(measures.DeployFlagCounts{}):          "DeliveryDeployFlagCounts",
	reflect.TypeOf(measures.DeployJobTiming{}):           "DeliveryDeployJobTiming",
	reflect.TypeOf(measures.FailingJob{}):                "DeliveryFailingJob",
	reflect.TypeOf(measures.FlagCounts{}):                "DeliveryFlagCounts",
	reflect.TypeOf(measures.JobTiming{}):                 "DeliveryJobTiming",
	reflect.TypeOf(measures.Status{}):                    "DeliveryKpiStatus",
	reflect.TypeOf(measures.LeadTimeCell{}):              "DeliveryLeadTimeCell",
	reflect.TypeOf(measures.LeadTimeDay{}):               "DeliveryLeadTimeDay",
	reflect.TypeOf(measures.LeadTimeTiming{}):            "DeliveryLeadTimeTiming",
	reflect.TypeOf(delivery.DeliveryPRView{}):            "DeliveryPR",
	reflect.TypeOf(delivery.DeliveryRunView{}):           "DeliveryRun",
	reflect.TypeOf(delivery.DeliveryRunDetailView{}):     "DeliveryRunDetail",
	reflect.TypeOf(delivery.DeliveryRunJobView{}):        "DeliveryRunJob",
	reflect.TypeOf(delivery.DeliveryRunJobDetailView{}):  "DeliveryRunJobDetail",
	reflect.TypeOf(delivery.DeliveryRunProductionView{}): "DeliveryRunProduction",
	reflect.TypeOf(measures.Result{}):                    "DeliveryMeasures",
	reflect.TypeOf(delivery.SessionGroup{}):              "DeliverySessionGroup",
	reflect.TypeOf(measures.Spread{}):                    "DeliverySpread",
	reflect.TypeOf(measures.Targets{}):                   "DeliveryTargets",
	reflect.TypeOf(measures.Timing{}):                    "DeliveryTiming",
	reflect.TypeOf(measures.Cell{}):                      "DeliveryTimingCell",
	reflect.TypeOf(measures.Day{}):                       "DeliveryTimingDay",
	reflect.TypeOf(delivery.UnownedIssue{}):              "DeliveryUnownedIssue",
	reflect.TypeOf(delivery.DeliveryWaitingPRView{}):     "DeliveryWaitingPR",
	reflect.TypeOf(itemblocks.Carried{}):                 "CarriedBlock",

	reflect.TypeOf(legion.Settings{}):  "LegionSetting",
	reflect.TypeOf(legion.RoleClaim{}): "LegionRoleClaim",

	reflect.TypeOf(telemetry.CIJob{}):    "ProjectCIJob",
	reflect.TypeOf(telemetry.CIRun{}):    "ProjectCIRun",
	reflect.TypeOf(telemetry.LeadTime{}): "ProjectLeadTime",

	reflect.TypeOf(telemetry.IssueSegment{}): "IssueSegmentFigure",
	reflect.TypeOf(telemetry.IssueStage{}):   "IssueStageFigure",
	reflect.TypeOf(telemetry.StageStat{}):    "StageStat",
	reflect.TypeOf(telemetry.TypeSummary{}):  "IssueTypeSummary",
}

type rawFieldKeyOf struct {
	Owner reflect.Type
	Field string
}

type rawField struct {
	GoType   any
	Fragment map[string]any
	Nullable bool
}

var rawFieldSchemas = map[rawFieldKeyOf]rawField{
	{reflect.TypeOf(acceptDeliveryInput{}), "envoy_stored_at"}: rawField{Fragment: openAPITimestamp},
	{reflect.TypeOf(acceptDeliveryInput{}), "plugin_receipt_to_accept_ms"}: rawField{Fragment: map[string]any{
		"type": "number", "minimum": 0, "maximum": maxPluginReceiptToAcceptMS,
		"description": "Elapsed milliseconds on the plugin's monotonic clock, from relay receipt to accept",
	}},
	{reflect.TypeOf(answerAskInput{}), "expected_answer_at"}:      rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(answerAskInput{}), "expected_edited_at"}:      rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(askMarkV2Input{}), "snoozed_until"}:           rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(createIssueInput{}), "assignee"}:              rawField{Fragment: openAPIPersonEmail, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "assignee"}:              rawField{Fragment: openAPIPersonEmail, Nullable: true},
	{reflect.TypeOf(createIssueInput{}), "components"}:            rawField{GoType: issueComponentsInput{}, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "components"}:            rawField{GoType: issueComponentsInput{}, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "parent"}:                rawField{Fragment: openAPIIssueKey, Nullable: true},
	{reflect.TypeOf(createIssueInput{}), "priority"}:              rawField{Fragment: openAPIIssuePriority, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "priority"}:              rawField{Fragment: openAPIIssuePriority, Nullable: true},
	{reflect.TypeOf(createIssueInput{}), "repo"}:                  rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "repo"}:                  rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(projectDefaultRepositoryInput{}), "repo"}:     rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(patchProjectV2Input{}), "default_repository"}: rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(createIssueInput{}), "due_date"}:              rawField{Fragment: openAPIDay, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "due_date"}:              rawField{Fragment: openAPIDay, Nullable: true},
	{reflect.TypeOf(createIssueInput{}), "blocked_by"}:            rawField{Fragment: openAPICreateIssueDependencies},
	{reflect.TypeOf(updateIssueInput{}), "blocked_by"}:            rawField{Fragment: openAPIUpdateIssueDependencies},
	{reflect.TypeOf(createIssueInput{}), "needs"}:                 rawField{Fragment: openAPICreateIssueDependencies},
	{reflect.TypeOf(updateIssueInput{}), "needs"}:                 rawField{Fragment: openAPIUpdateIssueDependencies},
	{reflect.TypeOf(projectControllerInput{}), "session"}:         rawField{Fragment: map[string]any{"type": "string", "minLength": 1}, Nullable: true},
	{reflect.TypeOf(projectControllerInput{}), "revision"}:        rawField{Fragment: map[string]any{"type": "integer", "minimum": 0}},
	{reflect.TypeOf(jsonArtifactUpload{}), "primary"}:             uploadPrimaryField,
	{reflect.TypeOf(jsonAgentArtifactUpload{}), "primary"}:        uploadPrimaryField,
	{reflect.TypeOf(createBroadcastInput{}), "idempotency_key"}: rawField{Fragment: map[string]any{
		"type": "string",
		"description": "refused whenever present (400 INVALID_JSON): a broadcast's idempotency " +
			"key is the Idempotency-Key header and never a body member",
	}},
	{reflect.TypeOf(premortemConvertInput{}), "prevented_by"}: rawField{GoType: []PremortemEntry{}},
	{reflect.TypeOf(patchPriorityExpected{}), "title"}:        rawField{Fragment: openAPIExpectedValues, Nullable: true},
	{reflect.TypeOf(patchPriorityExpected{}), "description"}:  rawField{Fragment: openAPIExpectedValues, Nullable: true},
	{reflect.TypeOf(referenceRead{}), "body"}: rawField{Fragment: map[string]any{
		"type":                 "object",
		"additionalProperties": map[string]any{},
		"description": "the JSON body the single read named by read answers, as its own route " +
			"answers it: that route's success body, or its refusal at status",
	}},
}

type itemUnion struct {
	Key  string
	Arms map[string]any
}

var itemUnions = map[reflect.Type]itemUnion{
	reflect.TypeOf(markItemV2{}): {Key: "kind", Arms: markArms},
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
			"Numeric levels do not order delivery rank. " +
			"The admission line, the merge window and the next issue follow board rank. " +
			"The following P0 effects remain until a later change retires them: " +
			"starts bypass the ordinary admission cap and measured-signal limits subject to a separate P0 bound, " +
			"and a holder's resolved level determines which cap counts it.",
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

	// uploadPrimaryField is the `primary` member of an upload's JSON body (rawFieldSchemas).
	uploadPrimaryField = rawField{Fragment: map[string]any{
		"type": "boolean",
		"description": "refused whenever present, JSON or multipart (400 ARTIFACT_INPUT): " +
			"an artifact is made the issue's spec at issue creation and never by an upload",
	}}
)

// openAPIMultipartSchema is the form of the v1 and v2 upload routes. The file is the only
// required part. Multipart uploads refuse primary and content, so neither is here, and only a
// route declared WritesContent takes delete_count (openAPIMultipartSchemaFor): an agent's
// conversation holds no document a count could judge.
var openAPIMultipartSchema = map[string]any{
	"type":       "object",
	"properties": openAPIMultipartProperties,
	"required":   []any{"file"},
}

// openAPIMultipartProperties is openAPIMultipartSchema's parts, held in a variable of its own so
// openAPIMultipartSchemaFor clones them as the map they are, with no type assertion.
var openAPIMultipartProperties = map[string]any{
	"file": map[string]any{
		"type": "string", "format": "binary",
		"description": "the uploaded bytes; its kind is read from them, whatever the part declares",
	},
	"name": map[string]any{
		"type":        "string",
		"description": "the artifact's name, trimmed",
	},
	"summary": map[string]any{
		"type":        "string",
		"description": "what this version changed, trimmed",
	},
	"actor": map[string]any{
		"type":        "string",
		"description": "the acting session as one JSON object, as the JSON body's `actor` field",
	},
	"precondition": map[string]any{
		"type": "string",
		"description": "the base this upload replaces as one JSON object, as the JSON body's " +
			"`precondition` field",
	},
	contracts.DispatchUploadSourceField: map[string]any{
		"type": "string",
		"description": "Only POST /api/v1/agents/{session_id}/artifacts uses this field for access log attribution. " +
			"Send exactly one value equal to `" + contracts.DispatchFilePickerUploadSource + "` to mark a file picker upload.",
	},
}

// openAPIMultipartSchemaFor is the upload form of a route: openAPIMultipartSchema, with
// delete_count where the route stores the file's content into a document (WritesContent).
func openAPIMultipartSchemaFor(writesContent bool) map[string]any {
	if !writesContent {
		return openAPIMultipartSchema
	}
	properties := maps.Clone(openAPIMultipartProperties)
	properties["delete_count"] = map[string]any{
		"type": "integer", "minimum": 0,
		"description": "the document's count of deletes the file was made at, as the JSON body's " +
			"`delete_count` field",
	}
	schema := maps.Clone(openAPIMultipartSchema)
	schema["properties"] = properties
	return schema
}

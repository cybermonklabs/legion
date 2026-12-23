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

// schemaNames overrides the schema name a Go type is declared under. It exists so a Go type whose
// name differs from the name its TypeScript consumers import can keep that name: the default is
// the Go type's own name with its first letter upper-cased, and a schema's name is the name
// openapi-typescript renders it as, which is the name every TypeScript consumer imports it by.
// A schema named anything else would rename an export for no reason.
//
// The contracts package generates its TypeScript types from the OpenAPI schemas
// (packages/contracts/scripts/gen-api.ts). The emitter fails if no schema uses a listed Go type.
var schemaNames = map[reflect.Type]string{
	// GET /api/v1/issues/{key}/summary's answer, against displaymodel.IssueSummary, the row GET
	// /api/v1/issues and GET /api/v2/issues list. The list row holds the name, since the dashboard
	// reads its issues through it. The contracts package generates IssueReferenceSummary
	// from issueSummary (packages/contracts/scripts/gen-api.ts).
	reflect.TypeOf(issueSummary{}): "IssueReferenceSummary",
	// The owner of a GET /api/v1/asks/open row, against model.OpenAskOwner, which three /api/v1
	// routes answer (GET /api/v1/me/answers, /me/replies and /agents/{session_id}/answers), as
	// GET /api/v2/me/answers and GET /api/v2/agents/{session_id}/answers do, and whose shape is
	// what the TypeScript OpenAskOwner says. This one carries the issue's assignee besides, so the
	// two are not one schema.
	reflect.TypeOf(openAskOwner{}): "OpenAskItemOwner",
	// Both documents keep the published names. The v1 row adds optional history context and
	// answer marks; the closed v2 item and page reflect only the frozen shared fields.
	reflect.TypeOf(displaymodel.MyAnswerItem{}):       "MyAnswerRow",
	reflect.TypeOf(page[displaymodel.MyAnswerItem]{}): "PageOfMyAnswerRow",

	// This package's own shapes, whose Go names say what the handler called them and whose
	// TypeScript names say what a client reads.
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
	// A person's definition is the route's whole answer, so it takes the plain name; the meaning of
	// each selection the component answers is a part of it, named apart from it.
	reflect.TypeOf(definitionRead{}):      "Definition",
	reflect.TypeOf(reviewer.Definition{}): "DefinitionMeaning",

	// The shaped reads: the body a route answers a caller who sent `Dispatch-Trees: 1`, which
	// is the stored row with the display tree of every text it shows beside that text. Their Go
	// names say that this package shaped them; the names here are the TypeScript names a client
	// imports. Declared under their Go names, every one of these shapes would reach a client under
	// two exported names at once.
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
	// The ones whose published name is the model's own rather than a `WithTrees` of it: the
	// shaping is the whole body each route answers, so a client that reads an architecture tree,
	// a node's references, an issue's references or a handoff with its body reads one of these
	// and never the model behind it. An architecture tree's components and Not architectural rows
	// are published under their Go names (ArchitectureComponentRead, ArchitectureTreeNoneRead)
	// beside the model's own, which the tree still embeds (architectureTreeRead). An issue's
	// references row is published as the model's ReferenceLink, which no other shape names.
	reflect.TypeOf(architectureTreeRead{}): "ArchitectureTree",
	reflect.TypeOf(graphReferencesRead{}):  "GraphReferences",
	reflect.TypeOf(handoffRead{}):          "Handoff",
	reflect.TypeOf(issueReferencesRead{}):  "IssueReferences",
	reflect.TypeOf(referenceLinkRead{}):    "ReferenceLink",
	// The proposed node's excerpt keeps the plain name rather than the edge's
	// GraphExcerptWithTrees: GraphExcerpt is the schema ProposedNode.excerpt was published under
	// before it carried a tree, so a client of the older document still finds that schema with
	// every field it read, and the tree is one added optional field. The name is free because
	// model.GraphExcerpt is reached as no schema of its own: each shape of the route table that
	// carries it embeds it, which flattens it (graphExcerptRead).
	reflect.TypeOf(proposedExcerptRead{}): "GraphExcerpt",

	// The reads whose shape replaced the model's own in every route that answers it, which take
	// that model's published name: each of these is the body or the row a read answers, with the
	// display tree of each text its nodes show, and no route answers the model behind it any
	// more. Declared under their Go names they would delete the names main publishes, which the
	// contracts package holds to (packages/contracts/src/export-surface.test.ts) and which
	// packages/envoy-client and the dashboard import.
	reflect.TypeOf(artifactReferencesRead{}): "ArtifactReferences",
	reflect.TypeOf(myReviewRead{}):           "MyReviewRow",
	reflect.TypeOf(myReviewsRead{}):          "MyReviewsResponse",

	// The rows of a package other than this one whose texts a read gives trees: the row stays the
	// package's own, which the read embeds or copies with the trees beside its texts, and the
	// shape takes the row's published name, since no route answers the row alone.
	reflect.TypeOf(displaymodel.ReferencedByWithTree{}):     "ReferencedBy",
	reflect.TypeOf(displaymodel.SessionAnswerWithTrees{}):   "SessionAnswer",
	reflect.TypeOf(displaymodel.SessionAnswerAskWithTree{}): "SessionAnswerAsk",
	reflect.TypeOf(displaymodel.TextAskWithTrees{}):         "TextAsk",

	// The members of the collaborators answer, whose Go names say which handler built them and
	// whose names here are the ones main's TypeScript exported and a consumer imports
	// (packages/contracts/.changes/unreleased/pr2234-added-1.yaml announces them).
	// Declared under their Go names they would delete three exports main publishes.
	reflect.TypeOf(collaboratorPerson{}): "IssueCollaboratorPerson",
	reflect.TypeOf(collaboratorAgent{}):  "IssueCollaboratorAgent",
	reflect.TypeOf(collaboratorLegion{}): "IssueCollaboratorLegion",

	// The model and document packages, whose one-word names would take a word of the API's own.
	reflect.TypeOf(model.Mention{}):        "CommentMention",
	reflect.TypeOf(model.NodeParent{}):     "GraphNodeParent",
	reflect.TypeOf(model.SearchArtifact{}): "SearchArtifactRef",
	reflect.TypeOf(docs.RebuildReport{}):   "ArtifactRebuildReport",
	reflect.TypeOf(pmdoc.Candidate{}):      "TargetCandidate",

	// The broker's wire shapes, which the relay rows answer; each is one of Dispatch's
	// credential pages rather than a shape of the broker's own naming.
	reflect.TypeOf(wire.PendingResponse{}):   "CredentialPendingResponse",
	reflect.TypeOf(wire.PendingEntry{}):      "CredentialPendingRow",
	reflect.TypeOf(wire.RecordSessionResp{}): "CredentialSession",

	reflect.TypeOf(goingplan.Plan{}):   "GoingPlan",
	reflect.TypeOf(goingplan.Row{}):    "GoingPlanRow",
	reflect.TypeOf(goingplan.Holder{}): "GoingPlanHolder",

	// The delivery package's views, whose `View` suffix is a Go naming of the read and no part
	// of what a client imports, and the measures its pages carry, whose one-word names
	// (Status, Timing, Cell, Day) belong to delivery alone.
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

	// The Legion package's shapes an answer carries, whose Go package carries the word `Legion` in
	// its import path and not in their type names: `Settings` and `RoleClaim` are what legion calls
	// them, and `LegionSetting` and `LegionRoleClaim` are what a client imports. The board's own
	// types (legionBoardResponse and its members) and one issue's (legionIssueResponse and its
	// members) already carry the word and take their Go names.
	reflect.TypeOf(legion.Settings{}):  "LegionSetting",
	reflect.TypeOf(legion.RoleClaim{}): "LegionRoleClaim",

	// The telemetry store's rows a project's Delivery and Pipeline reads serve, whose one-word
	// names belong to the telemetry package: LeadTime is the old delivery measures' already.
	reflect.TypeOf(telemetry.CIJob{}):    "ProjectCIJob",
	reflect.TypeOf(telemetry.CIRun{}):    "ProjectCIRun",
	reflect.TypeOf(telemetry.LeadTime{}): "ProjectLeadTime",

	// The telemetry store's rows the Legion board serves, named for the views they are rows of
	// (events.issue_segment_figures, events.issue_stage_figures, events.stage_stats,
	// events.issue_type_summaries).
	reflect.TypeOf(telemetry.IssueSegment{}): "IssueSegmentFigure",
	reflect.TypeOf(telemetry.IssueStage{}):   "IssueStageFigure",
	reflect.TypeOf(telemetry.StageStat{}):    "StageStat",
	reflect.TypeOf(telemetry.TypeSummary{}):  "IssueTypeSummary",
}

// rawFieldKeyOf names one field of one Go type: the struct that declares the field, by its
// reflect.Type rather than by an unqualified name, so two packages cannot collide and a renamed
// type fails to compile here rather than at the emit. schemaNames in this file is keyed the same
// way.
type rawFieldKeyOf struct {
	Owner reflect.Type
	Field string
}

// rawField is what one json.RawMessage field's bytes carry, for rawFieldSchemas. GoType names the
// Go type the bytes hold, which is reflected like any other, so a rename fails to compile rather
// than leaving a reference to a schema nothing declares; Fragment writes the schema out where no
// Go type names it (a login, a timestamp, a bounded integer).
type rawField struct {
	// GoType is a zero value of the Go type the bytes hold; nil where Fragment describes them.
	GoType any
	// Fragment is the schema the bytes hold, where no Go type names it; nil where GoType does.
	Fragment map[string]any
	// Nullable is a field whose bytes may be the JSON literal null as well as a value.
	Nullable bool
}

// rawFieldSchemas describes fields that hold raw JSON so a handler can distinguish
// absence, null, and a value, or decide whether to parse the field: the pre-mortem conversion's
// prevented_by is read entry by entry.
//
// A field that always refuses absence, such as answerAskInput's expected_edited_at and
// premortemConvertInput's prevented_by, uses `required:"true"`, the tag jsonschema-go reads.
// An entry whose key names no field that a struct of any emitted object declares fails the emit.
//
// A row is keyed by the struct that declares the field, and serves every object that embeds that
// struct (openAPIObjectFields): patchIssueV2Input reads updateIssueInput's rows, and
// answerAskStateInput reads answerAskInput's.
var rawFieldSchemas = map[rawFieldKeyOf]rawField{
	// acceptDeliveryInput reads the pair for the request log only. An invalid pair is ignored.
	{reflect.TypeOf(acceptDeliveryInput{}), "envoy_stored_at"}: rawField{Fragment: openAPITimestamp},
	{reflect.TypeOf(acceptDeliveryInput{}), "plugin_receipt_to_accept_ms"}: rawField{Fragment: map[string]any{
		"type": "number", "minimum": 0, "maximum": maxPluginReceiptToAcceptMS,
		"description": "Elapsed milliseconds on the plugin's monotonic clock, from relay receipt to accept",
	}},
	// parseAnswerPrecondition (ask_transitions.go): absent is no precondition, null the
	// precondition that the value is unset, a string the value it must hold.
	{reflect.TypeOf(answerAskInput{}), "expected_answer_at"}: rawField{Fragment: openAPITimestamp, Nullable: true},
	{reflect.TypeOf(answerAskInput{}), "expected_edited_at"}: rawField{Fragment: openAPITimestamp, Nullable: true},
	// planAskMark (v2_me.go): null un-snoozes the ask, a string is the time it is snoozed until.
	{reflect.TypeOf(askMarkV2Input{}), "snoozed_until"}: rawField{Fragment: openAPITimestamp, Nullable: true},
	// parseIssueAssignee (issue_assignee.go) reads create and update alike: a string names a
	// person who has signed in (400 ASSIGNEE_NOT_ALLOWED otherwise); null clears the assignee on
	// an update, and on a create names nobody, so the create's chain fills it in (defaultAssignee).
	{reflect.TypeOf(createIssueInput{}), "assignee"}: rawField{Fragment: openAPIPersonEmail, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "assignee"}: rawField{Fragment: openAPIPersonEmail, Nullable: true},
	// parseIssueComponents (issue_components.go) reads create and update alike: null is back to
	// inheriting, an object the mode and what it needs.
	{reflect.TypeOf(createIssueInput{}), "components"}: rawField{GoType: issueComponentsInput{}, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "components"}: rawField{GoType: issueComponentsInput{}, Nullable: true},
	// parseIssueParent (issue_parent.go): null is no parent, a string the parent's issue key.
	{reflect.TypeOf(updateIssueInput{}), "parent"}: rawField{Fragment: openAPIIssueKey, Nullable: true},
	// parseIssuePriority (issue_create.go), read by create and update alike.
	{reflect.TypeOf(createIssueInput{}), "priority"}: rawField{Fragment: openAPIIssuePriority, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "priority"}: rawField{Fragment: openAPIIssuePriority, Nullable: true},
	// parseIssueRepo (issue_repo.go): null clears the repository, a string is "owner/name". The
	// project's default repository is read by the same rule; its PUT refuses a body without the
	// field, which the field's own `required:"true"` says, and PATCH /api/v2/projects/{key} reads
	// absent as leaving it.
	{reflect.TypeOf(createIssueInput{}), "repo"}:                  rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "repo"}:                  rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(projectDefaultRepositoryInput{}), "repo"}:     rawField{Fragment: openAPIRepository, Nullable: true},
	{reflect.TypeOf(patchProjectV2Input{}), "default_repository"}: rawField{Fragment: openAPIRepository, Nullable: true},
	// parseIssueDueDate (issue_due_date.go): null clears the due date, a string is a calendar day
	// "YYYY-MM-DD" from 0001-01-01 to 9999-12-31.
	{reflect.TypeOf(createIssueInput{}), "due_date"}: rawField{Fragment: openAPIDay, Nullable: true},
	{reflect.TypeOf(updateIssueInput{}), "due_date"}: rawField{Fragment: openAPIDay, Nullable: true},
	// Null is accepted under either dependency name. The array/null order on create and the
	// null/array order on update are part of their schemas; the write enforces the cap.
	{reflect.TypeOf(createIssueInput{}), "blocked_by"}: rawField{Fragment: openAPICreateIssueDependencies},
	{reflect.TypeOf(updateIssueInput{}), "blocked_by"}: rawField{Fragment: openAPIUpdateIssueDependencies},
	{reflect.TypeOf(createIssueInput{}), "needs"}:      rawField{Fragment: openAPICreateIssueDependencies},
	{reflect.TypeOf(updateIssueInput{}), "needs"}:      rawField{Fragment: openAPIUpdateIssueDependencies},
	// putProjectController (project_controller.go): a null session clears the binding.
	// A valid session string from the project's proven daemon publishes it.
	// The handler parses revision only for that daemon. An authorized manual clear by
	// another caller ignores even a malformed revision. The schema leaves revision
	// optional because only the daemon must supply it.
	{reflect.TypeOf(projectControllerInput{}), "session"}:  rawField{Fragment: map[string]any{"type": "string", "minLength": 1}, Nullable: true},
	{reflect.TypeOf(projectControllerInput{}), "revision"}: rawField{Fragment: map[string]any{"type": "integer", "minimum": 0}},
	// An upload refuses `primary` whenever it carries one, JSON or multipart (artifacts.go):
	// primary is fixed at issue creation. The field is described so a client reading the document
	// knows what the bytes would have to be, never because one may send them.
	{reflect.TypeOf(jsonArtifactUpload{}), "primary"}:      uploadPrimaryField,
	{reflect.TypeOf(jsonAgentArtifactUpload{}), "primary"}: uploadPrimaryField,
	// createBroadcast refuses `idempotency_key` whenever the body carries one (broadcasts.go):
	// the key is the Idempotency-Key header. The field is described so a client reading the
	// document knows what the bytes would have to be, never because one may send them.
	{reflect.TypeOf(createBroadcastInput{}), "idempotency_key"}: rawField{Fragment: map[string]any{
		"type": "string",
		"description": "refused whenever present (400 INVALID_JSON): a broadcast's idempotency " +
			"key is the Idempotency-Key header and never a body member",
	}},
	// decodePremortemEntries (premortem_convert.go) reads prevented_by entry by entry, so an entry
	// of the wrong shape or type is refused naming its position rather than failing the whole body
	// as INVALID_JSON; the bytes are the list of entries, and an absent list is refused.
	{reflect.TypeOf(premortemConvertInput{}), "prevented_by"}: rawField{GoType: []PremortemEntry{}},
	// expectedValues (priorities.go): absent or null is no precondition on the attribute, a string
	// the value the edit began from, and a list the values the write may go over.
	{reflect.TypeOf(patchPriorityExpected{}), "title"}:       rawField{Fragment: openAPIExpectedValues, Nullable: true},
	{reflect.TypeOf(patchPriorityExpected{}), "description"}: rawField{Fragment: openAPIExpectedValues, Nullable: true},
	// listReferenceReads (reference_reads.go) answers each member's body as the bytes its single
	// read's own route wrote: that route's 200 body, or its refusal's, whose schema is that route's.
	// It is always written, so referenceRead tags it `required:"true"`. `{"type": "object"}` alone
	// renders as Record<string, never>, which refuses every body there is; additionalProperties
	// says what is meant, a JSON object of any shape, as an OpaqueRequest's schema does.
	{reflect.TypeOf(referenceRead{}), "body"}: rawField{Fragment: map[string]any{
		"type":                 "object",
		"additionalProperties": map[string]any{},
		"description": "the JSON body the single read named by read answers, as its own route " +
			"answers it: that route's success body, or its refusal at status",
	}},
}

// itemUnion is a request type whose JSON is a union of arms its Go type cannot state
// (itemUnions): Key is the member whose value picks the arm, and Arms the arm types by the values
// that pick them.
type itemUnion struct {
	Key  string
	Arms map[string]any
}

// itemUnions names the request types whose JSON carries, beside the type's own members, the
// members of the arm its key picks, which the handler reads out of the bytes rather than through
// a field: an item of PATCH /api/v2/me/marks is {kind, id, ...fields}, its fields its kind's mark
// write (markArms), read by markItemWrite as PATCH /api/v2/me/marks/{kind}/{id} reads its body by
// the path's kind. The document declares such a type as that union (writeItemUnions). An entry
// naming a type neither document declares fails the emit.
var itemUnions = map[reflect.Type]itemUnion{
	reflect.TypeOf(markItemV2{}): {Key: "kind", Arms: markArms},
}

// The schemas rawFieldSchemas writes out, where no Go type names what a field's bytes hold.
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

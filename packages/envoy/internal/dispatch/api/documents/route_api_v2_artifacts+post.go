package documents

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

type createArtifactV2Query struct {
	Issue       string `query:"issue"`
	Project     string `query:"project"`
	Agent       string `query:"agent"`
	DryRun      bool   `query:"dry_run"`
	NewDocument bool   `query:"new_document"`
	FreeName    bool   `query:"free_name"`
}

type ownerlessDryRunQuery struct {
	NewDocument bool `query:"new_document"`
}

const (
	noOwner          = "none"
	freeNameQueryKey = "free_name"
)

func uploadsBy() core.CaseChoice {
	by := core.CaseBySentOr(noOwner, "issue", "project", "agent")
	by.Fields = append(slices.Clone(by.Fields), freeNameQueryKey)
	return by
}

func ofAnOwner(entry core.RouteRow, wildcard, field string) core.Case {
	return core.Case{Entry: entry, Path: map[string]string{wildcard: field}, Takes: []string{freeNameQueryKey}}
}

func freeNameAsked(r *http.Request) (bool, error) {
	asked, present, valid := apiform.QueryBool(core.TakenParameters(r), freeNameQueryKey, false, false)
	if present && !valid {
		return false, core.InputErrorf(freeNameQueryKey, apicode.InvalidQuery, "free_name must be true or false")
	}
	return asked, nil
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	documents := &Server{Server: s}
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts", Versions: core.OnlyV2ForAPI,
		Description: "Upload a document, a file or an image to exactly one owner, which the query names, so that an upload the caller may not make is refused " +
			"before its body is read: issue=<key>, project=<key> for what no issue holds, or agent=<session id> for a conversation, which holds files and images only and " +
			"which a session's own credential reaches as its own alone. " + ArtifactUploadText + " " + replacementTokenText + " " + freeNameText + " " + artifactUploadRoleText + " " +
			ArtifactUploadAnswerText + " " + ArtifactUploadRefusals("") + " " + DocumentLiveRefusalText +
			" 409 ISSUE_CLOSED for a closed issue, 404 ISSUE_NOT_FOUND for an issue and 404 PROJECT_NOT_FOUND for a project that does not exist or that the caller may not see. " +
			fmt.Sprintf("dry_run=true writes nothing and answers 200 with what the same upload would store: kind, with the markdown of a document (doc), or the mime type of a file or an image, and with free_name=true the name that the upload would take. "+
				"It needs no owner, and then no name, and a credential that may only compute may ask it. Without an owner, new_document=true judges the text as that of a new document, and otherwise "+
				"as the most permissive replacement, one over a document that already holds what the text holds. With an owner, the name decides that, and the dry run is refused as the upload is for a "+
				"closed issue, for the name, for precondition and delete_count, and for a caller who may not write the issue's plan; new_document is refused there. Each refusal of a document's text carries the response header %s, valued %s, and no other refusal does.", contracts.TextRefusalHeader, documentkit.TextRefusalMark),
		Resource: "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query: createArtifactV2Query{},
		Body:  core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ArtifactUploadV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{DocumentWriteAdvice{}},
			Refusals:    append(documentkit.UploadPreconditionRefusalAnswers(), core.RouteAnswer{Status: http.StatusGone, Body: core.ArtifactDeletedBody{}}),
			Also:        []core.RouteAnswer{{Status: http.StatusOK, Body: ArtifactDryRunV2{}}},
		},
		Refusals: []apicode.Refusal{
			{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired},
			{Condition: apicode.FreeNameRefused, Code: apicode.InvalidQuery},
		},
		RefusalForm: core.RefusalProblem,
		By:          uploadsBy(),
		Cases: core.Cases{
			"issue":   ofAnOwner(overTheTokenRead(issueUploadRow(s)), "key", "issue"),
			"project": ofAnOwner(overTheTokenRead(projectUploadRow(s)), "key", "project"),
			"agent":   ofAnOwner(overTheTokenRead(conversationUploadRow(s)), "session_id", "agent"),
		},
		DryRun: core.Cases{
			"issue":   ofAnOwner(documents.issueDryRunRow(), "key", "issue"),
			"project": ofAnOwner(documents.projectDryRunRow(), "key", "project"),
			"agent":   ofAnOwner(documents.agentDryRunRow(), "session_id", "agent"),
			noOwner:   {Entry: documents.ownerlessDryRunRow()},
		},
	}
})

type overItsToken struct{}

func overTheTokenRead(row core.RouteRow) core.RouteRow {
	upload := row.Handler
	row.Handler = func(w http.ResponseWriter, r *http.Request) {
		upload(w, r.WithContext(context.WithValue(r.Context(), overItsToken{}, true)))
	}
	return row
}

func conversationUploadRow(s *core.Server) core.RouteRow {
	row := agentUploadRow(s)
	row.Pattern, row.Body.Type = "/agents/{session_id}/uploaded-artifacts", documentkit.JsonArtifactUpload{}
	return row
}

func artifactDryRunRow(pattern, of string, refusals ...apicode.Refusal) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: pattern, Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Description: "What an upload to " + of + " would store.",
		Resource:    "artifacts", Kind: core.KindComputationForAPI, DelegationRead: true,
		Body:  core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: documentkit.JsonArtifactUpload{}, TextChecked: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: ArtifactDryRunV2{}},
		Scope: core.ScopeNoWriteForAPI,
		Refusals: core.MarkdownWriteRefusals(append(refusals,
			core.UndeclaredKeyRefusal,
			apicode.Refusal{Condition: apicode.UploadInvalid, Code: apicode.InvalidArtifact},
			apicode.Refusal{Condition: apicode.UploadInputRefused, Code: apicode.ArtifactInput},
			apicode.Refusal{Condition: apicode.UploadTextHoldsNUL, Code: apicode.NULCharacter},
			apicode.Refusal{Condition: apicode.UploadTextNotUTF8, Code: apicode.InvalidUTF8})...),
		RefusalForm: core.RefusalProblem,
	}
}

var uploadNameRefusals = []apicode.Refusal{
	{Condition: apicode.UploadKindMismatch, Code: apicode.ArtifactKindMismatch},
	{Condition: apicode.PreconditionMalformed, Code: apicode.InvalidPrecondition}, documentkit.DocumentPreconditionRefusal,
	core.DocumentDeletedRefusal, core.RetiredDocumentWrittenRefusal,
	core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal,
}

func (s *Server) issueDryRunRow() core.RouteRow {
	row := artifactDryRunRow("/issues/{key}/artifact-dry-runs", "an issue", core.PlanDocumentWriteRefusals(append(core.DocumentRefusals(uploadNameRefusals...), documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
		roleDocumentNameRefusal, apicode.Refusal{Condition: apicode.IssueDocumentNamedDecisions, Code: apicode.DecisionsAreNodes})...)...)
	row.Handler, row.Sight, row.RefusesClosedOwner = s.dryRunIssueUpload, core.SightPathForAPI, true
	return row
}

func (s *Server) projectDryRunRow() core.RouteRow {
	row := artifactDryRunRow("/projects/{key}/artifact-dry-runs", "a project", append(core.DocumentRefusals(uploadNameRefusals...), core.ProjectMissingRefusal)...)
	row.Handler, row.Sight = s.dryRunProjectUpload, core.SightPathForAPI
	return row
}

func (s *Server) agentDryRunRow() core.RouteRow {
	row := artifactDryRunRow("/agents/{session_id}/artifact-dry-runs", "an agent's conversation", append(uploadNameRefusals, core.SessionIDMalformedRefusal)...)
	row.Handler, row.Sight, row.ProjectOf = s.dryRunAgentUpload, core.SightPathForAPI, core.ProjectPathSessionForAPI
	return row
}

func (s *Server) ownerlessDryRunRow() core.RouteRow {
	row := artifactDryRunRow("/artifact-dry-runs", "no owner")
	row.Handler, row.Query, row.Sight, row.ProjectOf = s.dryRunOwnerlessUpload, ownerlessDryRunQuery{}, core.SightDeploymentForAPI, core.ProjectPathNoneForAPI
	return row
}

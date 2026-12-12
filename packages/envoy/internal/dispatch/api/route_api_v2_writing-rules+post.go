package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/writing-rules", Auth: authAny,
		AuthBeforeDecode: true,
		Description:      "The written rules for the proposed write {route, body}: reader is the person the target route's Writing.Reader selects, and text is the frozen plain-words skill and its references, followed by configured extra rules. Applies the target write's access checks before returning its reader or rules. reader is empty, and text holds no reader's words, where the caller may not read the record that names the reader. Writes no text, record or event and calls no model. Authentication precedes body decoding.",
		Handler:          s.postWritingRules,
		Resource:         "writing-rules", Kind: kindComputation,
		// The computation has no addressed owner of its own. It authorizes the target before reading its rules.
		Scope:     scopeNoWrite,
		Body:      requestBody{Kind: bodyJSON, Type: writingRulesInput{}},
		BodyLimit: routeBodyLimit{writingRulesLimit, errWritingRulesTooLarge},
		Shape: routeShape{
			Status: http.StatusOK, Response: writingRulesResponse{},
			// A proposed v2 status-change refusal keeps the target's changed/issue members,
			// even when the computation itself is called through v1.
			Refusals: []routeAnswer{
				{Status: http.StatusBadRequest, Body: statusChangeRefusal{}},
				{Status: http.StatusUnauthorized, Body: statusChangeRefusal{}},
				{Status: http.StatusForbidden, Body: statusChangeRefusal{}},
				{Status: http.StatusNotFound, Body: statusChangeRefusal{}},
				{Status: http.StatusConflict, Body: statusChangeRefusal{}},
				{Status: http.StatusConflict, Body: statusChangeConflict{}},
				{Status: http.StatusConflict, Body: parentStatusConflictBody{}},
				{Status: http.StatusUnprocessableEntity, Body: statusChangeRefusal{}},
				{Status: http.StatusInternalServerError, Body: statusChangeRefusal{}},
				{Status: http.StatusServiceUnavailable, Body: statusChangeRefusal{}},
			},
		},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.WritingRulesInputInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.WritingRulesTargetProjectScope, Code: apicode.ProjectScope},
			{Condition: apicode.WritingRulesTargetAuthority, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.WritingRulesTargetDeploymentScope, Code: apicode.ProjectScopeDeployment},
			{Condition: apicode.WritingRulesTargetSessionScope, Code: apicode.SessionScope},
			{Condition: apicode.WritingRulesTargetActor, Code: apicode.ActorKind},
			{Condition: apicode.WritingRulesTargetState, Code: apicode.StateInvalid},
			// The live routes declare these same access and row-state refusals.
			issueMissingRefusal, projectMissingRefusal, documentMissingRefusal,
			askMissingRefusal, commentMissingRefusal, messageMissingRefusal, resultMissingRefusal,
			actingSessionMismatchRefusal, refPrefixAmbiguousRefusal, notAuthorRefusal,
			specWriterNotArchitectRefusal, postDeletedRefusal, replyNotRecipientRefusal,
			mentionInvalidRefusal, messageInputRefusal, commentInvalidRefusal, correctionOfDirectRefusal,
			envoyUnreachableRefusal, documentOfIssueRefusal, documentOfConversationRefusal,
			priorityInvalidRefusal, labelsInvalidRefusal, parentStatusConflictRefusal,
			issueStatusInvalidRefusal, valuePastBoundRefusal,
			{Condition: apicode.ParentInvalid, Code: apicode.ParentInput},
			{Condition: apicode.ParentChainTooDeep, Code: apicode.ParentTooDeep},
			{Condition: apicode.BlockedByInvalid, Code: apicode.BlockedByInput},
			{Condition: apicode.IssueCreateWithoutScope, Code: apicode.IssueCreateScopeRequired},
			{Condition: apicode.IssueProjectOutOfReach, Code: apicode.NotFound},
			{Condition: apicode.LegionStatusWriteWithoutScope, Code: apicode.LegionStatusScopeRequired},
			{Condition: apicode.StatusChangeOptionsInvalid, Code: apicode.StatusChangeInput},
			{Condition: apicode.StatusCascadeNeedsBrowser, Code: apicode.BrowserSignInRequired},
			{Condition: apicode.AskNotOpenToEdit, Code: apicode.AskNotOpen},
			{Condition: apicode.AskKindChange, Code: apicode.AskKindFixed},
			{Condition: apicode.NotTheAnswerer, Code: apicode.NotAnswerer},
			{Condition: apicode.RetractionByOther, Code: apicode.RetractionForbidden},
			{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
			{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
		},
	}
})

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/writing-rules", Auth: authAny,
		AuthBeforeDecode: true,
		Description:      "The written rules for the proposed write {route, body}: reader is the person the target route's Writing.Reader selects, and text is the frozen plain-words skill and its references, followed by configured extra rules. Runs the target route's gates, its decoder and its hidden-document rule, finds the target's writer as the target does, and reads a document the target's path names as the target reads it, so a document of a project the caller does not read answers as one that does not exist; it makes none of the target write's own checks, and a write its target refuses is still refused by that write. reader is empty, and text holds no reader's words, where the caller may not read the record that names the reader. Writes no text, record or event and calls no model. Authentication precedes body decoding.",
		Handler:          s.postWritingRules,
		Resource:         "writing-rules", Kind: kindComputation,
		// The computation has no addressed owner of its own. It runs the target's gates before reading its rules.
		Scope:     scopeNoWrite,
		Body:      requestBody{Kind: bodyJSON, Type: writingRulesInput{}},
		BodyLimit: routeBodyLimit{writingRulesLimit, errWritingRulesTooLarge},
		Shape:     routeShape{Status: http.StatusOK, Response: writingRulesResponse{}},
		// Every refusal the computation can answer, and no other: it makes none of the target
		// write's own checks, so each of these comes from its own input, from a gate of the target
		// the computation runs (routeGates), from the writer it finds as the target finds it
		// (writingRulesActor), or from a row it reads as the target reads it.
		Refusals: []apicode.Refusal{
			// Its own request: a query key it declares none of, and an envelope that names no
			// proposed write. Every refusal a v1 target's body would get is read as this one too,
			// since the computation decodes that body itself.
			undeclaredKeyRefusal,
			{Condition: apicode.WritingRulesInputInvalid, Code: apicode.InvalidBody},
			// The target's shared gates: its project, session and deployment scopes, its own
			// scopes, an id prefix that names more than one row, a closed issue's upload, and,
			// for a v2 target, the decoder's reading of the body that write would send.
			{Condition: apicode.WritingRulesTargetProjectScope, Code: apicode.ProjectScope},
			{Condition: apicode.WritingRulesTargetAuthority, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.WritingRulesTargetDeploymentScope, Code: apicode.ProjectScopeDeployment},
			{Condition: apicode.WritingRulesTargetSessionScope, Code: apicode.SessionScope},
			{Condition: apicode.WritingRulesTargetState, Code: apicode.StateInvalid},
			{Condition: apicode.BlockedByInvalid, Code: apicode.BlockedByInput},
			{Condition: apicode.NeedsInvalid, Code: apicode.NeedsInput},
			refPrefixAmbiguousRefusal, issueClosedRefusal,
			// The writer it finds as the target finds it: a body that names no session writer, a
			// body or a session parameter naming a session the credential did not prove, and a
			// delivery reply, which an agent's bearer token alone may send.
			{Condition: apicode.WritingRulesTargetActor, Code: apicode.ActorKind},
			{Condition: apicode.WritingRulesTargetBearer, Code: apicode.ReplyForbidden},
			actingSessionMismatchRefusal,
			// The rows it reads as the target reads them: the record the path names, and the
			// document it names, which answers as a missing one where the caller does not read
			// its project (withinSeenDocument), and as an ambiguous one where it names a filename
			// two documents of its owner hold (resolveDocumentReference).
			issueMissingRefusal, projectMissingRefusal, documentMissingRefusal, documentDeletedRefusal,
			{Condition: apicode.DocumentRefAmbiguous, Code: apicode.ArtifactReferenceAmbiguous},
			askMissingRefusal, commentMissingRefusal, messageMissingRefusal, resultMissingRefusal,
		},
	}
})

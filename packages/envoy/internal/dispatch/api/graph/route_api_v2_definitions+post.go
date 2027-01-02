package graph

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/definitions", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Define words a person selected {ask_id?, document?, version?, words}: the words are in " +
			"the ask ask_id names, a decision block's included, or in the document document names, of an issue or a project, " +
			"read at version, else at its latest version; name one of the two (400 DEFINITION_INPUT for neither, both, a file " +
			"or an image or an agent conversation's upload, words that name no words, a version outside 1 to 2147483647, or " +
			"a version with an ask that is no decision block's; at most 20 selections of 500 characters each). version is the " +
			"version of the document the page draws, a whole number from 1 to 2147483647 (the largest version number the store " +
			"holds), set where it draws a past one; with a decision block's ask_id, the block's question and options are read " +
			"at that version of its document. An ask_id no ask has is 404 NOT_FOUND, a document no document is 404 " +
			"ARTIFACT_NOT_FOUND, and a version the document does not have is 404 VERSION_NOT_FOUND. A deleted document, the " +
			"one document names or the one the ask is held in, anchored to or owned by, is 410 ARTIFACT_DELETED, naming who " +
			"deleted it and when, before any model call, and no definition is stored. The model reads the documents beside an " +
			"ask as they stand now, with typing that no version holds yet; where this server cannot load one now, the answer " +
			"is 503 DOC_SERVICE_UNAVAILABLE and no definition is stored. Answers 201 once the definition " +
			"and its use are stored, without waiting for the model. The initial read has state defining; GET " +
			"/definitions/{id} streams its draft and reads its final result (defined or failed). " +
			"The selections the ask's own text holds also send the session that asked it one " +
			"side question, what it means by those words, when Envoy reads that session live and its host advertises btw. " +
			"That text is the ask's question and options, and a rewrite's original question and options, each as stored and " +
			"as shown, a dispatch:// reference also as the card draws it (an issue's as its key), each run of " +
			"white space read as one space; a decision block's is the block's own question and options, never the rest of " +
			"its document. A selection that text does not hold gets the record's definition alone, and a Define none of whose " +
			"selections it holds sends no side question. The side question is a frame from Dispatch whose message id is " +
			"the definition's id, with no message row and no event; its answer comes within 60 s to POST " +
			"/api/v2/messages/{id}/replies and GET /definitions/{id} reads it in agent {state: none, waiting, answered or " +
			"unanswered, session?, question?, answer?, answered_at?, until?}. The definition's transaction records " +
			"the side question as owed in question_owed (migration 20261208152428_definition_question_owed). " +
			"If a process stops before sending, the delivery sweep sends the owed question once under the " +
			"definition's key, while the answer's wait lasts and once the question is older than the listener call's " +
			fmt.Sprintf("%d-second window. ", core.WholeDurationUnits(dispatchenvoy.CallWindow, time.Second)) +
			"A successful send's settlement, by Define or the sweep, clears the owed mark and keeps the writer " +
			"and question. A sent question reads unanswered once that wait has passed with no answer. The first delivery " +
			"sweep pass after the wait clears a side question still owed with no answer, so the definition " +
			"then reads agent.state none. The definition changes nothing in the record, " +
			"appends no event, is kept for the caller alone, and is recorded as the caller's question about those words (GET " +
			"/words). It needs the person scope; with no model group for Rewrite and Define (DISPATCH_REWRITE_DEFINE_MODEL_*) " +
			"it is 503 DEFINE_NO_MODEL. A Dispatch-Test-Model header is 400 TEST_MODEL_REFUSED: a deployment serves no " +
			"test model.",
		Recovery:    core.RecoverableWrite[core.DefinitionRecovery]{Write: (&Server{Server: s}).createDefinition, Replay: (&Server{Server: s}).replayDefinition}.On(s),
		GoingExempt: core.GoingWriteNoToolYet,
		Resource:    "definitions", Kind: routing.KindCollection, Key: "{id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: graphkit.DefineInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: graphkit.DefinitionRead{}},
		Scope: routing.ScopeSession,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.ActingSessionMismatchRefusal, graphkit.TestModelRefusal, defineModelRefusal,
			definitionInputRefusal, definedAskRefusal, core.DocumentMissingRefusal, documentkit.VersionMissingRefusal, core.DocumentDeletedRefusal,
			core.DocumentServiceDownRefusal, definitionMissingRefusal,
		},
	}
})

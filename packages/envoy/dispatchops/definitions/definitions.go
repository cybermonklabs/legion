// Package definitions declares Dispatch's definitions: what words that a person selected mean where they
// stand. A definition is kept for the person who asked for it, and no other person reads it.
package definitions

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/definitions"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("definitions", routing.Policy{Versions: routing.OnlyV2})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method:      http.MethodGet,
		Path:        "/definitions",
		Description: "The caller's own definitions, the newest first. limit=0 answers the total alone. It needs the person scope.",
	},
	Policy: routing.Policy{
		Caller:   routing.Caller{Kind: routing.CallerPerson},
		Resource: "definitions",
		Kind:     routing.KindCollection,
		Sight:    routing.SightOwn,
		Read:     noHistory,
		List:     routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Refusals: []apicode.Refusal{{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}, otherSession},
	},
})

var Create = routing.Declare(Operations, routing.Operation[CreateInput, CreateAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPost,
		Path:          "/definitions",
		DefaultStatus: http.StatusCreated,
		Description: "Define words that a person selected in a question or in a document. It answers 201 once the definition " +
			"and its use are stored, and does not wait for the model: the answer has state defining, and GET /definitions/{id} " +
			"streams the draft and reads the result.\n\n" +
			"Where the question's own text holds a selection, the session that asked it also gets one side question, what it " +
			"means by those words, if Envoy reads that session live and its host advertises btw. That text is the question and " +
			"its options, those of a rewrite's original too, each as stored and as shown, with each run of white space read as " +
			"one space. A dispatch:// reference counts as the card draws it too, an issue's as its key. A decision block's text " +
			"is the block's own question and options, and never the rest of its document. A selection that the text does not " +
			"hold is defined from the record alone. The side question is a frame from Dispatch whose message id is the " +
			"definition's id, with no message row and no event. Its answer comes within 60 s to POST /messages/{id}/replies. A " +
			"side question that a stopped server left unsent is sent once by another, after the 5 s that one call to Envoy can " +
			"take and while the wait for its answer lasts.\n\n" +
			"A definition changes nothing in the record and appends no event. It is the caller's question about those words in " +
			"GET /words. It needs the person scope, and a deployment with a model for Rewrite and Define. A deployment serves no " +
			"test model, so the header Dispatch-Test-Model is refused.",
	},
	Policy: routing.Policy{
		Caller:     routing.Caller{Kind: routing.CallerPerson},
		Resource:   "definitions",
		Kind:       routing.KindCollection,
		Key:        "{id}",
		Sight:      routing.SightOpenOnly,
		Scope:      routing.ScopeSession,
		KeptAnswer: routing.KeptNoProject,
		Refusals: []apicode.Refusal{
			otherSession,
			{Condition: apicode.TestModelUnserved, Code: apicode.TestModelRefused},
			{Condition: apicode.DefineModelUnconfigured, Code: apicode.DefineNoModel},
			{Condition: apicode.DefinitionInvalid, Code: apicode.DefinitionInput},
			{Condition: apicode.AskMissing, Code: apicode.NotFound},
			{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
			{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound},
			{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
			missing,
		},
	},
})

var Get = routing.Declare(Operations, routing.Operation[GetInput, GetAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/definitions/{id}",
		Description: "One of the caller's own definitions. It is defining until the model finishes, then defined or failed. It " +
			"needs the person scope.\n\n" +
			"A request whose Accept names text/event-stream gets the draft in its place, as server-sent events. A draft frame " +
			"carries the meanings so far as {\"definitions\":[{\"words\",\"meaning\"}]}, or null when a new attempt starts. The " +
			"end frame carries {}: read the JSON for the result. The stream ends with no end frame once the credential that " +
			"opened it no longer resolves, or its reader loses the project.",
	},
	Policy: routing.Policy{
		Caller:   routing.Caller{Kind: routing.CallerPerson},
		Resource: "definitions",
		Kind:     routing.KindItem,
		Key:      "{id}",
		Sight:    routing.SightOwn,
		Read:     noHistory,
		IDs:      wholeID,
		Refusals: []apicode.Refusal{otherSession, missing},
	},
	Answers: routing.AnswerForm{
		Opaque:             "a request accepting text/event-stream gets the draft, as event:/data: frames and not one JSON body",
		OpaqueContentTypes: []string{routing.EventStreamType},
	},
})

var Stream = routing.Declare(Operations, routing.Operation[GetInput, routing.Stream]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/definitions/{id}/stream",
		Description: "The draft of one of the caller's own definitions, as server-sent events. GET /definitions/{id} accepting " +
			"text/event-stream takes the place of this route, and says what its frames carry.",
	},
	Policy: routing.Policy{
		Caller:   routing.Caller{Kind: routing.CallerPerson},
		Resource: "stream",
		Kind:     routing.KindStream,
		Sight:    routing.SightOwn,
		Read:     noHistory,
		IDs:      wholeID,
		Refusals: []apicode.Refusal{otherSession, missing},
	},
	Answers: routing.AnswerForm{
		Opaque:             "the draft is a text/event-stream of event:/data: frames, not one JSON body",
		OpaqueContentTypes: []string{routing.EventStreamType},
	},
})

var (
	noHistory    = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}
	wholeID      = &routing.IDRoute{Reason: "a definition's id: a uuid of one person's definition, of no kind a prefix resolves"}
	otherSession = apicode.Refusal{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch}
	missing      = apicode.Refusal{Condition: apicode.DefinitionMissing, Code: apicode.DefinitionNotFound}
)

type ListInput struct {
	routing.Chain
	Limit int `query:"limit" minimum:"0" maximum:"200" default:"50" doc:"The most definitions that the list holds."`
}

type CreateInput struct {
	routing.Chain
	Body wire.DefineInput
}

type GetInput struct {
	routing.Chain
	ID string `path:"id"`
}

type ListAnswer struct{ Body wire.DefinitionList }

type CreateAnswer struct{ Body wire.Definition }

type GetAnswer = routing.JSONOrEvents[wire.Definition]

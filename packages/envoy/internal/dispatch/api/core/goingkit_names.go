package core

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These names go when their last user names them in core/goingkit.
type (
	Answerer            = goingkit.Answerer
	ChangeWriter        = goingkit.ChangeWriter
	Decider             = goingkit.Decider
	DirectoryPerson     = goingkit.DirectoryPerson
	GoingAction         = goingkit.GoingAction
	GoingActionV2       = goingkit.GoingActionV2
	GoingAnswerTree     = goingkit.GoingAnswerTree
	GoingCatalogue      = goingkit.GoingCatalogue
	GoingDeps           = goingkit.GoingDeps
	GoingDocumentBase   = goingkit.GoingDocumentBase
	GoingEvent          = goingkit.GoingEvent
	GoingGrant          = goingkit.GoingGrant
	GoingKept           = goingkit.GoingKept
	GoingMutationKey    = goingkit.GoingMutationKey
	GoingRoute          = goingkit.GoingRoute
	GoingRouteMutation  = goingkit.GoingRouteMutation
	GoingRouteV2        = goingkit.GoingRouteV2
	GoingRunEventSignal = goingkit.GoingRunEventSignal
	GoingRunWaiters     = goingkit.GoingRunWaiters
	RunGrantKey         = goingkit.RunGrantKey
	ServerGoingState    = goingkit.ServerGoingState
)

const (
	GoingGrantHeader          = goingkit.GoingGrantHeader
	GoingGrantIAP             = goingkit.GoingGrantIAP
	GoingGrantSignIn          = goingkit.GoingGrantSignIn
	GoingGrantToken           = goingkit.GoingGrantToken
	GoingWriteLeftOutToolCall = goingkit.GoingWriteLeftOutToolCall
	GoingWriteNoToolYet       = goingkit.GoingWriteNoToolYet
	HeldByAnotherWords        = goingkit.HeldByAnotherWords
)

var (
	ErrGoingMutation = goingkit.ErrGoingMutation
)

func ArtifactIssueKey(artifact model.Artifact) string {
	return goingkit.ArtifactIssueKey(artifact)
}

func GoingClaimValue(issue model.Issue) json.RawMessage {
	return goingkit.GoingClaimValue(issue)
}

func GoingIssueValues(issue model.Issue, fields []string) map[string]json.RawMessage {
	return goingkit.GoingIssueValues(issue, fields)
}

func GoingMutation(ctx context.Context) *goingkit.GoingRouteMutation {
	return goingkit.GoingMutation(ctx)
}

func GoingPages[T any](query url.Values, key func(T) string, read func(url.Values) (agentwire.CallAnswer, error)) ([]T, agentwire.CallAnswer, error) {
	return goingkit.GoingPages[T](query, key, read)
}

func GoingPeople(read func(url.Values) (agentwire.CallAnswer, error)) ([]goingkit.DirectoryPerson, agentwire.CallAnswer, error) {
	return goingkit.GoingPeople(read)
}

func GoingValue(value any) json.RawMessage {
	return goingkit.GoingValue(value)
}

func widerThanParentWords(err error) (string, bool) {
	return goingkit.WiderThanParentWords(err)
}

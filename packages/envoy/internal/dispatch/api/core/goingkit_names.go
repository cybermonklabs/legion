package core

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These names go when their last user names them in core/goingkit.
type (
	Answerer            = goingkit.Answerer
	Decider             = goingkit.Decider
	DirectoryPerson     = goingkit.DirectoryPerson
	GoingAction         = goingkit.GoingAction
	GoingAnswerTree     = goingkit.GoingAnswerTree
	GoingCatalogue      = goingkit.GoingCatalogue
	GoingDeps           = goingkit.GoingDeps
	GoingEvent          = goingkit.GoingEvent
	GoingGrant          = goingkit.GoingGrant
	GoingKept           = goingkit.GoingKept
	GoingMutationKey    = goingkit.GoingMutationKey
	GoingRoute          = goingkit.GoingRoute
	GoingRouteMutation  = goingkit.GoingRouteMutation
	GoingRunEventSignal = goingkit.GoingRunEventSignal
	GoingRunWaiters     = goingkit.GoingRunWaiters
	RunGrantKey         = goingkit.RunGrantKey
	ServerGoingState    = goingkit.ServerGoingState
)

const (
	GoingGrantHeader   = goingkit.GoingGrantHeader
	GoingGrantIAP      = goingkit.GoingGrantIAP
	GoingGrantSignIn   = goingkit.GoingGrantSignIn
	GoingGrantToken    = goingkit.GoingGrantToken
	HeldByAnotherWords = goingkit.HeldByAnotherWords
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

func GoingValue(value any) json.RawMessage {
	return goingkit.GoingValue(value)
}

func widerThanParentWords(err error) (string, bool) {
	return goingkit.WiderThanParentWords(err)
}

//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// These names go when their last user names them in core/goingkit.
type (
	DeciderFieldsForTest            = goingkit.DeciderFieldsForTest
	GoingActionV2ForTest            = goingkit.GoingActionV2ForTest
	GoingDocumentBaseForTest        = goingkit.GoingDocumentBaseForTest
	GoingDoer                       = goingkit.GoingDoer
	GoingEventForTest               = goingkit.GoingEventForTest
	GoingFrozenKey                  = goingkit.GoingFrozenKey
	GoingFrozenQuestion             = goingkit.GoingFrozenQuestion
	GoingFrozenSearch               = goingkit.GoingFrozenSearch
	GoingGrantFieldsForTest         = goingkit.GoingGrantFieldsForTest
	GoingMutationKeyForTest         = goingkit.GoingMutationKeyForTest
	GoingRouteMutationFieldsForTest = goingkit.GoingRouteMutationFieldsForTest
	GoingRouteMutationForTest       = goingkit.GoingRouteMutationForTest
)

const (
	GoingGrantSignInForTest = goingkit.GoingGrantSignInForTest
)

var (
	CheckGoingArgumentsForTest  = goingkit.CheckGoingArgumentsForTest
	ErrDecisionModelUnreachable = goingkit.ErrDecisionModelUnreachable
	GoingMutationForTest        = goingkit.GoingMutationForTest
)

func CheckGoingArguments(fields []toolspec.ToolField, arguments goingtools.Arguments) string {
	return goingkit.CheckGoingArguments(fields, arguments)
}

func GoingRoutePathForTest(v *goingkit.GoingRoute) map[string]string {
	return goingkit.GoingRoutePathForTest(v)
}

func NewDeciderForTest(f goingkit.DeciderFieldsForTest) *goingkit.Decider {
	return goingkit.NewDeciderForTest(f)
}

func NewGoingGrantForTest(f goingkit.GoingGrantFieldsForTest) *goingkit.GoingGrant {
	return goingkit.NewGoingGrantForTest(f)
}

func NewGoingRouteMutationForTest(f goingkit.GoingRouteMutationFieldsForTest) *goingkit.GoingRouteMutation {
	return goingkit.NewGoingRouteMutationForTest(f)
}

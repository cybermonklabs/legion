//go:build testhooks

package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AgentListenerSForTest(v *core.AgentListener) *server {
	return func(state *core.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.S)
}

type CreateGoingRequestInputForTest = createGoingRequestInput

var EdgeFamiliesForTest = edgeFamilies

var ErrGoingRunGoneForTest = errGoingRunGone

var GoingAgentReadRouteForTest = goingAgentReadRoute

type GoingCancellationForTest = goingCancellation

type GoingCatalogueBodyForTest = goingCatalogueBody

type GoingContextInputForTest = goingContextInput

const GoingEventsAfterForTest = goingEventsAfter

var GoingHitOfForTest = goingHitOf

func GoingIssueSourceForTest(key string, holderUnnamed bool) goingSource {
	return goingSource{kind: "issue", id: key, holderUnnamed: holderUnnamed}
}

var GoingItemTextProtectedForTest = goingItemTextProtected

var GoingRowlessRunsForTest = goingRowlessRuns

var GoingRunIsTheCallersForTest = goingRunIsTheCallers

type GoingRunRefusedFieldsForTest struct {
	Key   string
	Login string
}

type GoingRunRefusedKeyForTest = goingRunRefusedKey

var GoingRunStateOfForTest = goingRunStateOf

type GoingSourceForTest = goingSource

type GoingRunWithPlanForTest = goingRunWithPlan

var GoingRunsPastTheHourForTest = goingRunsPastTheHour

const GoingStreamPollForTest = goingStreamPoll

type GoingToolRouteForTest = goingToolRoute

var GoingToolRoutesForTest = goingToolRoutes

var GoingToolsLeftOutForTest = goingToolsLeftOut

func NewGoingRunRefusedForTest(f GoingRunRefusedFieldsForTest) *goingRunRefused {
	return &goingRunRefused{key: f.Key, login: f.Login}
}

func PlannedStepBodyOfForTest(v plannedStep) []byte { return v.body }

var ReadGoingTerminalEventForTest = readGoingTerminalEvent

func ServerAgentReadsForTest(v *server) *http.Handler { return &v.AgentReads }

var ServerConfirmGoingSignInOnForTest = (*server).ConfirmGoingSignInOn

var ServerCreateGoingRequestV2ForTest = (*server).createGoingRequestV2

var ServerGoingCandidateReadForTest = (*server).goingCandidateRead

func ServerGoingForTest(v *server) core.GoingCatalogue { return v.Going }

var ServerGoingGrantCallerForTest = (*server).GoingGrantCaller

var ServerGoingGrantCallerOnForTest = (*server).GoingGrantCallerOn

var ServerGoingNamedForTest = (*server).goingNamed

var ServerGoingPeopleCandidatesForTest = (*server).goingPeopleCandidates

var ServerGoingPlanReaderForTest = (*server).GoingPlanReader

var ServerGoingReadCandidatesForTest = (*server).goingReadCandidates

var ServerGoingSearchForRequestForTest = (*server).goingSearchForRequest

func ServerGoingV2ForTest(v *server) core.GoingCatalogue { return v.GoingV2 }

func ServerGoingWritesForTest(v *server) **http.ServeMux { return &v.GoingWrites }

var ServerReadAdmittedShortCardStreamForTest = (*server).readAdmittedShortCardStream

var ServerReadGoingRequestForTest = (*server).readGoingRequest

var ServerRecordGoingSourcesForTest = (*server).recordGoingSources

var V2DecoderArmOfForTest = (*v2Decoder).armOf

func ServerReadGoingStreamAtForTest(s *server, ctx context.Context, requestID string, after int, cut *time.Time) ([]core.GoingEvent, goingRunState, error) {
	return readGoingStreamIn(ctx, s.Deps.Store.Pool, requestID, after, cut)
}

func GoingNamedIssuesForTest(ctx context.Context, pool *store.Pool, keys []string, project string, viewer model.Viewer) ([]going.Hit, error) {
	hits, _, err := goingNamedProtected(ctx, pool, keys, project, viewer)
	return hits, err
}

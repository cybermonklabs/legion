//go:build testhooks

package core

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ArtifactVersionsStatementForTest = artifactVersionsStatement

var CardWaitingForTest = cardWaiting

// CloseReadOfDeploysForTest is a passing close check read that holds samples by repository, where a
// sample that is not implicit names the program of each of its deploys.
func CloseReadOfDeploysForTest(samples map[string]CloseDeploySampleForTest) *CloseCheckRead {
	deploys := make(CloseDeployReads, len(samples))
	for repo, sample := range samples {
		read := closeDeployRead{Implicit: sample.Implicit, Before: sample.Deploys}
		if !sample.Implicit {
			for _, deploy := range sample.Deploys {
				read.Programs = append(read.Programs, deploy.Program)
			}
		}
		deploys[repo] = read
	}
	return &CloseCheckRead{Comparisons: CloseCheckComparisons{Deploys: deploys}}
}

var EventPayloadJSONForTest = eventPayloadJSON

type HolderLivenessFieldsForTest struct {
	Fetched bool
	Holder  *envoy.Session
}

type IssueWriteCallFieldsForTest struct {
	AdviceRoute string
	Comment     *IssueComment
	Fields      UpdateIssueInput
	Key         string
	Outliving   context.Context
	Writer      IssueWriter
}

func KeyedRouteReplayForTest(v *KeyedRoute) KeyedReplay { return v.Replay }

type LegionBoardIssueFieldsForTest struct {
	Key   string
	State legion.IssueState
}

var LegionBoardPopulationCardForTest = (*legionBoardPopulation).card

type LegionBoardPopulationForTest = legionBoardPopulation

var LegionIssueStateOfForTest = legionIssueStateOf

func NewIssueWriteCallForTest(f IssueWriteCallFieldsForTest) *IssueWriteCall {
	return &IssueWriteCall{AdviceRoute: f.AdviceRoute, Comment: f.Comment, Fields: f.Fields, Key: f.Key, Outliving: f.Outliving, Writer: f.Writer}
}

func NewLegionBoardIssueForTest(f LegionBoardIssueFieldsForTest) *legionBoardIssue {
	return &legionBoardIssue{key: f.Key, state: f.State}
}

func NewRecoverableWriteForTest(f RecoverableWriteFieldsForTest) *RecoverableWrite[StatusChangeRecovery] {
	return &RecoverableWrite[StatusChangeRecovery]{Replay: f.Replay}
}

func NewStreamOriginsForTest(viewer model.Viewer, seen map[string]bool) *StreamOrigins {
	return &StreamOrigins{viewer: viewer, seen: seen}
}

type PersonRuleFieldsForTest struct {
	Forcible bool
	Override bool
}

var QueuedRouteRosterFinishForTest = (*QueuedRouteRoster).Finish

type QueuedRouteRosterForTest = QueuedRouteRoster

func QueuedRouteRosterNowForTest(v *QueuedRouteRoster) time.Time { return v.now }

func QueuedRouteRosterSentForTest(v *QueuedRouteRoster) time.Time { return v.sent }

func QueuedRouteRosterSetNowForTest(v *QueuedRouteRoster, now time.Time) { v.now = now }

func RecoveryRouteKeyedForTest(v *RecoveryRoute) *KeyedRoute { return &v.Keyed }

func RosterCacheBuiltSentForTest(v *RosterCache) *time.Time { return &v.Built.Sent }

func RosterCacheForgetForTest(v *RosterCache) {
	v.Mu.Lock()
	defer v.Mu.Unlock()
	v.Fetched, v.Built.Sent = RouteRoster{}, time.Time{}
}

func RosterCacheWaitingForTest(v *RosterCache) *atomic.Int32 { return &v.Hooks.Waiting }

var ServerSendRouteRosterForTest = (*Server).sendRouteRoster

var ServerStoreRouteRosterForTest = (*Server).storeRouteRoster

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

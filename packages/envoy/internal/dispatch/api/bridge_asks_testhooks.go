//go:build testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CheckStateAtCiJobNameForTest(v *checkStateAt) *string { return &v.ciJobName }

func CheckStateAtCiLogURLForTest(v *checkStateAt) *string { return &v.ciLogURL }

func CheckStateAtCiResultForTest(v *checkStateAt) *string { return &v.ciResult }

type DecisionDeciderForTest = decisionDecider

type DecisionEntryNodeForTest = decisionEntryNode

var MyRepliesPageArgsForTest = myRepliesPageArgs

const ProjectPlansLimitMaxForTest = projectPlansLimitMax

var QueueMyReplyPageDetailsForTest = queueMyReplyPageDetails

var ServerAskFollowerActorForTest = (*server).AskFollowerActor

var ServerAskV2RowsForTest = (*server).AskV2Rows

var ServerProjectEventRelationshipsForTest = (*server).ProjectEventRelationships

var ServerScanMyAgentRowsForTest = (*server).scanMyAgentRows

var ServerScanMyReplyRowsForTest = (*server).scanMyReplyRows

var ShapedAsksForTest = shapedAsks

const SourceQuestionsCacheControlForTest = sourceQuestionsCacheControl

func TaskGateResultSnapshotForTest(v *taskGateResult) *workflowstore.TaskWorkflow { return v.snapshot }

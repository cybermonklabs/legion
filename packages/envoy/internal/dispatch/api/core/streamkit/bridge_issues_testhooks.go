//go:build testhooks

package streamkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CardWaitingForTest = cardWaiting

var EventPayloadJSONForTest = eventPayloadJSON

type LegionBoardIssueFieldsForTest struct {
	Key   string
	State legion.IssueState
}

var LegionBoardPopulationCardForTest = (*LegionBoardPopulation).card

type LegionBoardPopulationForTest = LegionBoardPopulation

var LegionIssueStateOfForTest = LegionIssueStateOf

func NewLegionBoardIssueForTest(f LegionBoardIssueFieldsForTest) *LegionBoardIssue {
	return &LegionBoardIssue{key: f.Key, state: f.State}
}

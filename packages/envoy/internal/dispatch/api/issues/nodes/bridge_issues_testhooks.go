//go:build testhooks

package nodes

import "github.com/sjawhar/envoy/dispatchops/issuemap"

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DecisionReadingForTest = decisionReading

type IssueCollaboratorsForTest = issueCollaborators

type IssueMapArrowForTest = issuemap.IssueMapArrow

type IssueMapCardFieldsForTest struct {
	IssueMapHead issuemap.IssueMapHead
}

type IssueMapCardForTest = issuemap.IssueMapCard

type IssueMapHeadForTest = issuemap.IssueMapHead

type IssueMapLaneForTest = issuemap.IssueMapLane

type IssueMapLinkForTest = issueMapLink

type IssueMapNodeForTest = issueMapNode

type IssueMapOutsideForTest = issuemap.IssueMapOutside

type IssueMapOutsideIssueForTest = issueMapOutsideIssue

var IssueMapPrioritiesStatementForTest = issueMapPrioritiesStatement

type IssueMapResponseForTest = issuemap.IssueMapResponse

type IssueMapTooLargeForTest = issuemap.IssueMapTooLarge

var IssueMapWalkStatementForTest = issueMapWalkStatement

var LayoutIssueMapForTest = layoutIssueMap

func NewIssueMapCardForTest(f IssueMapCardFieldsForTest) *issuemap.IssueMapCard {
	return &issuemap.IssueMapCard{IssueMapHead: f.IssueMapHead}
}

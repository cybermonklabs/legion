//go:build testhooks

package nodes

// What the tests of issues alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type DecisionReadingForTest = decisionReading

type IssueCollaboratorsForTest = issueCollaborators

type IssueMapArrowForTest = issueMapArrow

type IssueMapCardFieldsForTest struct {
	IssueMapHead issueMapHead
}

type IssueMapCardForTest = issueMapCard

type IssueMapHeadForTest = issueMapHead

type IssueMapLaneForTest = issueMapLane

type IssueMapLinkForTest = issueMapLink

type IssueMapNodeForTest = issueMapNode

type IssueMapOutsideForTest = issueMapOutside

type IssueMapOutsideIssueForTest = issueMapOutsideIssue

var IssueMapPrioritiesStatementForTest = issueMapPrioritiesStatement

type IssueMapResponseForTest = issueMapResponse

type IssueMapTooLargeForTest = issueMapTooLarge

var IssueMapWalkStatementForTest = issueMapWalkStatement

var IssueMapWalkStatementLimitedForTest = issueMapWalkStatementLimited

var LayoutIssueMapForTest = layoutIssueMap

func NewIssueMapCardForTest(f IssueMapCardFieldsForTest) *issueMapCard {
	return &issueMapCard{issueMapHead: f.IssueMapHead}
}

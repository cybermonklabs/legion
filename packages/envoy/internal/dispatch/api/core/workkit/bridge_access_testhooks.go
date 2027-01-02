//go:build testhooks

package workkit

// What the tests of access alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const BlockedByMemberForTest = BlockedByMember

type ForeignChildOpenErrorForTest = ForeignChildOpenError

type ForeignChildOpenForTest = ForeignChildOpen

type IssueWaitsInputFieldsForTest struct {
	Field    string
	Provided bool
	Targets  []string
}

func NewIssueWaitsInputForTest(f IssueWaitsInputFieldsForTest) *IssueWaitsInput {
	return &IssueWaitsInput{Field: f.Field, Provided: f.Provided, Targets: f.Targets}
}

func NewParentStatusConflictForTest(f ParentStatusConflictFieldsForTest) *ParentStatusConflict {
	return &ParentStatusConflict{Issues: f.Issues}
}

func NewParentStatusConflictIssueForTest(f ParentStatusConflictIssueFieldsForTest) *ParentStatusConflictIssue {
	return &ParentStatusConflictIssue{Key: f.Key, Relation: f.Relation, Status: f.Status, Title: f.Title, Of: f.Of, Reason: f.Reason}
}

type ParentStatusConflictBodyForTest = ParentStatusConflictBody

var ParentStatusConflictBodyForTest2 = (*ParentStatusConflict).Body

type ParentStatusConflictFieldsForTest struct {
	Issues []ParentStatusConflictIssue
}

type ParentStatusConflictIssueFieldsForTest struct {
	Key      string
	Relation string
	Status   string
	Title    string
	Of       string
	Reason   string
}

type ParentStatusConflictIssueForTest = ParentStatusConflictIssue

const RelationParentForTest = RelationParent

func RuleCallerSessionForTest(v *RuleCaller) string { return v.Session }

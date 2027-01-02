package apicode

var (
	IssueMissingRefusal       = Refusal{Condition: IssueMissing, Code: IssueNotFound}
	IssueClosedRefusal        = Refusal{Condition: OwnerIssueClosed, Code: IssueClosed}
	IssueStatusInvalidRefusal = Refusal{Condition: IssueStatusInvalid, Code: InvalidStatus}
)

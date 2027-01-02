package apicode

// AssigneeNotSignedInRefusal refuses an assignee who has not signed in, and UndeclaredKeyRefusal a query key that the
// address does not declare.
var (
	AssigneeNotSignedInRefusal = Refusal{Condition: AssigneeNotSignedIn, Code: AssigneeNotAllowed}
	UndeclaredKeyRefusal       = Refusal{Condition: QueryKeyUndeclared, Code: QueryKeyUnknown}
)

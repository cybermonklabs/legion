package apicode

// MyThreadsPositionOutsideDismissed is a read of the caller's threads that gives after or before
// with a state other than dismissed (GET /api/v2/me/threads), answered INVALID_QUERY.
var MyThreadsPositionOutsideDismissed = Condition{"my threads position outside dismissed"}

package apicode

import "net/http"

// InvalidInput is one code for every member, since the error names the member: a code for each would
// make a caller learn a name for what it can read there.
var InvalidInput = v2Only("INVALID_INPUT", http.StatusBadRequest, "A value in the query, the body or a header is not one its member takes, a member the route needs is missing, or the body holds a member the route does not declare; the error names the member. Nothing is written.")

// ValueInvalid is a value, in a request's query, its body or a header of the route, that its member
// does not take, a member the route needs that is missing, or a member the route does not declare. One
// longer, or holding more items, than its bound is ValuePastBound.
var ValueInvalid = shared("value invalid", InvalidInput)

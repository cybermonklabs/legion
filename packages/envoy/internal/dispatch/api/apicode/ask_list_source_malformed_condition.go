package apicode

// AskListSourceMalformed is an ask list's source that is no <kind>:<id>, its kind one of artifact,
// ask, comment and message and its id a whole uuid or a prefix the parser accepts (GET
// /api/v2/asks), answered INVALID_QUERY.
var AskListSourceMalformed = Condition{"ask list source malformed"}

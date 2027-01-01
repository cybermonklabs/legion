package apicode

// AgreementsAsksInvalid is a list of agreements whose ask names more asks than a page can hold, or
// a value that is no ask id (GET /api/v2/me/agreements), answered INVALID_QUERY.
var AgreementsAsksInvalid = Condition{"agreements asks invalid"}

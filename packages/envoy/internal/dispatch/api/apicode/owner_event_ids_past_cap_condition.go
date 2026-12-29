package apicode

// OwnerEventIDsPastCap is a read of an issue's or a document's events whose ids names more than 50
// events (GET /api/v2/issues/{key}/events and GET /api/v2/artifacts/{id}/events), answered
// INVALID_QUERY.
var OwnerEventIDsPastCap = Condition{"owner event ids past 50"}

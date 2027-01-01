package apicode

// OwnerEventTypesInvalid is a read of an issue's or a document's events whose exclude_types names
// more than 50 types, a type that Dispatch does not write or an empty item
// (GET /api/v2/issues/{key}/events and GET /api/v2/artifacts/{id}/events), answered INVALID_QUERY.
var OwnerEventTypesInvalid = Condition{"owner event types invalid"}

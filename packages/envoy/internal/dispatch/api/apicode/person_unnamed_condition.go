package apicode

// PersonUnnamed is a read of a person's nodes that names no person (GET /api/v2/nodes with no
// person), answered INVALID_QUERY.
var PersonUnnamed = Condition{"person unnamed"}

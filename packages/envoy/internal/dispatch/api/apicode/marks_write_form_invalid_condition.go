package apicode

// MarksWriteFormInvalid is a write of several marks that names both items and a filter, neither
// items nor a set, or one mark twice among its items, or whose filter names a kind, a priority or
// an urgency it does not take, both an issue and an artifact, or an artifact that is no document id,
// or whose type stands beside items or the filter's kind (PATCH /api/v2/me/marks), answered
// INVALID_QUERY.
var MarksWriteFormInvalid = Condition{"marks write form invalid"}

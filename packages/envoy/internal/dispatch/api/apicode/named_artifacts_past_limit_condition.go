package apicode

// NamedArtifactsPastLimit is a list of artifacts whose ids holds an empty id, or names more artifacts
// than its limit holds (GET /api/v2/artifacts), answered INVALID_QUERY.
var NamedArtifactsPastLimit = Condition{"named artifacts empty or past the limit"}

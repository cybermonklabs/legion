package apicode

// IssueDocumentNamedDecisions is an upload or a rename that would name a document of an issue a
// decisions document, which a decision block of the issue's spec replaces (POST
// /api/v2/issues/{key}/artifacts and PATCH /api/v2/artifacts/{id}), answered DECISIONS_ARE_NODES.
var IssueDocumentNamedDecisions = Condition{"issue document named decisions"}

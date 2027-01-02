package apicode

// DefinitionAnsweredLate is an answer or an error report to a definition's side question
// (POST /api/v2/messages/{id}/replies) that comes after the question's wait ended with no answer
// kept, answered DEFINITION_ANSWER_LATE.
var DefinitionAnsweredLate = Condition{"definition answered late"}

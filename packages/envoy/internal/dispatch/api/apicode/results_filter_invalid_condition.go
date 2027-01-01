package apicode

// ResultsFilterInvalid is a list of results whose check is empty, or whose commit is no commit id
// (GET /api/v2/results), answered INVALID_QUERY before the results are read.
var ResultsFilterInvalid = Condition{"results filter invalid"}

package apicode

// SearchResultsQueryInvalid is a search whose q is under 2 characters and no issue number, or holds
// more operators before one word than Postgres's query parser can hold, or whose from is not before
// its to (GET /api/v2/search-results), answered INVALID_QUERY.
var SearchResultsQueryInvalid = Condition{"search results query invalid"}

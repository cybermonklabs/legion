package streams

// CensusWithDeclared runs Census with the given active rows, so a real-server test can exercise
// retention after a later build removes a row without changing any concurrent census's set.
var CensusWithDeclared = census

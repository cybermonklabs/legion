package apicode

// ThingMissing is a thing a request names by no kind, or by a kind with no code of its own, that
// nothing holds or that the caller may not see: a requirement or a check of an issue, a repository
// outside this process's merge window. An address under which a kind with a code of its own can
// stand, such as the node of a reference, has a condition of its own.
var ThingMissing = shared("thing missing", NotFound)

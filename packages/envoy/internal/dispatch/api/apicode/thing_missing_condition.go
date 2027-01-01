package apicode

// ThingMissing is a thing a request names by no kind, or by a kind with no code of its own, that
// nothing holds or that the caller may not see: the node of a reference, a branch of an issue's tree,
// a repository outside this process's merge window.
var ThingMissing = shared("thing missing", NotFound)

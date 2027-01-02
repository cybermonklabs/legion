package apicode

// ThingMissing is a thing a request names by no kind, that nothing holds or that the caller may not
// see. A request that names the kind, in its path, its query or its body, is answered with the code of
// that kind, and a new kind declares one.
var ThingMissing = shared("thing missing", NotFound)

package apicode

// BodyTooLarge is a request's body past the bound of its route, or one that would leave a document,
// its margin or the marks on its text larger than the server stores. One member past its own bound is
// ValuePastBound.
var BodyTooLarge = shared("body too large", RequestTooLarge)

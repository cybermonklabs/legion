package apicode

// BearerNamesNoSession is a write from a bearer credential that proves no session, on a route whose
// request may leave it out, which names none.
var BearerNamesNoSession = Condition{"bearer naming no session"}

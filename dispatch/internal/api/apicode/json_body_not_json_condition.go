package apicode

// JSONBodyNotJSON is a body sent under a Content-Type that is not JSON, to a route whose
// handler reads its own JSON body.
var JSONBodyNotJSON = Condition{"json body under another content type"}

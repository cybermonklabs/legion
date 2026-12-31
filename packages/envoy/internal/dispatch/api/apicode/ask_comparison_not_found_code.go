package apicode

import "net/http"

// AskComparisonNotFound means that the session started no comparison of a question with the id, or that
// the caller no longer sees the issue or the document of that question. The comparison of another
// session answers the same, so an id tells nobody whose it is.
var AskComparisonNotFound = v2Only("ASK_COMPARISON_NOT_FOUND", http.StatusNotFound, "The session started no comparison of a question with that id, or the caller no longer sees the issue or the document of that question. Another session's comparison answers the same, so an id tells nobody whose it is.")

// AskComparisonMissing is the id of a comparison that does not exist, that another session started or
// whose question has its place on an issue or a document that the caller no longer sees.
var AskComparisonMissing = Condition{"ask comparison missing, another session's, or of an issue or document the caller no longer sees"}

// AskComparisonWithoutSession is a comparison that is started or read by a caller who is no session
// and names none.
var AskComparisonWithoutSession = Condition{"ask comparison with no session named"}

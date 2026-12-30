package apicode

import "net/http"

// AskComparisonNotFound means that the session started no comparison of a question with the id. The
// comparison of another session answers the same, so an id tells nobody whose it is.
var AskComparisonNotFound = v2Only("ASK_COMPARISON_NOT_FOUND", http.StatusNotFound, "The session started no comparison of a question with that id. Another session's comparison answers the same, so an id tells nobody whose it is.")

// AskComparisonMissing is the id of a comparison that does not exist or that another session started.
var AskComparisonMissing = Condition{"ask comparison missing, or another session's"}

// AskComparisonWithoutSession is a comparison that is started or read by a caller who is no session
// and names none.
var AskComparisonWithoutSession = Condition{"ask comparison with no session named"}

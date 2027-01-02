package apicode

import "net/http"

// WriteReceiptUnaccepted refuses a write receipt for an attempt that no session took: no session has the post to report saved or not.
var WriteReceiptUnaccepted = v2Only("WRITE_RECEIPT_UNACCEPTED", http.StatusConflict, "No session took the attempt, so none has the post to report saved or not.")

// WriteReceiptOfUnacceptedAttempt is a write receipt for an attempt that no session took.
var WriteReceiptOfUnacceptedAttempt = Condition{"receipt for an attempt no session took"}

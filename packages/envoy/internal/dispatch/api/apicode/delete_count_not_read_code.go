package apicode

import "net/http"

// DeleteCountNotRead refuses a write of a document's content whose delete_count is above the
// document's own count of deletes (DeleteCountAboveDocument). A document's count only grows, and
// a restore keeps it, so no read of the document printed that count: the caller most often sent
// how many deletes its own change makes. That count says nothing of when the caller read the
// document, so the answer is not DocumentDeletedSinceRead, which stays the answer for a count
// below the document's.
var DeleteCountNotRead = both("DELETE_COUNT_NOT_READ", http.StatusBadRequest, "The write names a delete_count above the document's own count of deletes, which no read of the document printed, so nothing was written. delete_count is the count a read of the document prints as `Delete count:`, not the number of deletes in the change. Read the document again, make the change on that read, and send the count it prints.")

// DeleteCountAboveDocument is a write of a document's content, from a caller that is no earlier
// page, that names a count of deletes above the document's: no read of the document printed it.
var DeleteCountAboveDocument = Condition{"delete count above the document's"}

package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const writeReceiptRequired = "required"

// writeReceiptPromise reads a take's write_receipt: true for required, which promises the
// session's write receipt, and false for a member left out or null, which promises none. Any other
// value is refused 400 WRITE_RECEIPT_INPUT, and ok is false.
func writeReceiptPromise(w http.ResponseWriter, r *http.Request, member *string) (promise, ok bool) {
	switch {
	case member == nil:
		return false, true
	case *member == writeReceiptRequired:
		return true, true
	}
	writeError(w, r, apicode.WriteReceiptInput,
		fmt.Sprintf("write_receipt is %q, and a take promises a receipt with %s or leaves the member out", *member, writeReceiptRequired))
	return false, false
}

// missingCommentAttempt answers an attempt the post in the path does not have: 404
// COMMENT_NOT_FOUND at /api/v1 and 404 DELIVERY_NOT_FOUND at /api/v2.
func missingCommentAttempt(w http.ResponseWriter, r *http.Request) func() {
	return func() {
		message := fmt.Sprintf("comment %s has no delivery attempt %s", r.PathValue("id"), r.PathValue("attempt"))
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			writeError(w, r, apicode.CommentNotFound, message)
			return
		}
		writeError(w, r, apicode.DeliveryNotFound, message)
	}
}

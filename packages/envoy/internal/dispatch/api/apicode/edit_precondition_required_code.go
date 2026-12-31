package apicode

import "net/http"

// EditPreconditionRequired refuses an edit that carries no token and removes text that it does not
// quote, since its caller may not have read that text.
var EditPreconditionRequired = v2Only("EDIT_PRECONDITION_REQUIRED", http.StatusPreconditionRequired,
	"The edit carries no token, and an operation of it removes text that it does not quote: a delete that names a block or picks a list item by its marker, a delete_row, a delete_column, a retype of a typed block, or a replace that rewrites the typed block around its quote. Nothing was written. Read the document, and send a token of that read in precondition.")

// UnquotedRemovalWithoutToken is an edit without a token that removes text it does not quote.
var UnquotedRemovalWithoutToken = Condition{"unquoted removal without a token"}

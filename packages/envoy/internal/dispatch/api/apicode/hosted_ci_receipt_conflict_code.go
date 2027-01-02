package apicode

import "net/http"

// HostedCIReceiptConflict is a census receipt that differs from the one the census already
// published.
var HostedCIReceiptConflict = internalOnly("HOSTED_CI_RECEIPT_CONFLICT", http.StatusConflict, "The census already published another receipt. A census takes one receipt; the same receipt sent again is answered 200.")

// HostedCIReceiptDiffers is a census receipt that differs from the one the census already
// published.
var HostedCIReceiptDiffers = Condition{"hosted ci receipt differs from the published one"}

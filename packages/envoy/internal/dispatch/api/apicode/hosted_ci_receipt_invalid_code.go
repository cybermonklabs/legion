package apicode

import "net/http"

// HostedCIReceiptInvalid is a census receipt that breaks the census contract.
var HostedCIReceiptInvalid = v2Only("HOSTED_CI_RECEIPT_INVALID", http.StatusBadRequest, "The census receipt breaks the census contract: for example it is not version 1, names another census, scope or set of requests, or lacks a listing. The message names the first rule it breaks.")

// HostedCIReceiptBroken is a census receipt that breaks the census contract.
var HostedCIReceiptBroken = Condition{"hosted ci receipt breaks the census contract"}

// HostedCIReceiptUnreadable is a census receipt whose body could not be read to its end.
var HostedCIReceiptUnreadable = Condition{"hosted ci receipt could not be read to its end"}

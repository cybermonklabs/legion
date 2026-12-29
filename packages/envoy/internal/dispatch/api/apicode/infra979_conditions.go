package apicode

var (
	// DeliverySettingsInvalid is delivery settings with a blank workflow path, no population
	// author, or no production job name, a blank one or one named twice.
	DeliverySettingsInvalid = Condition{"delivery settings input invalid"}
	// DeliveryRepositoryUnreadable is a deploy repository the GitHub App cannot read: no App key,
	// no installation, or no contents read.
	DeliveryRepositoryUnreadable = Condition{"delivery deploy repository unreadable"}
	// JSONBodyNotJSON is a body sent under a Content-Type that is not JSON, to a route whose
	// handler reads its own JSON body.
	JSONBodyNotJSON = Condition{"json body under another content type"}
	// JSONBodyInvalid is a body that is no single JSON value, or whose members do not decode.
	JSONBodyInvalid = Condition{"json body invalid"}
	// JSONBodyTooLarge is a JSON body past the bound its handler reads.
	JSONBodyTooLarge = Condition{"json body too large"}
	// JSONBodyHoldsNUL is a JSON body with a string that holds U+0000, which Dispatch cannot store.
	JSONBodyHoldsNUL = Condition{"json body holds a nul character"}
)

package documents

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteUploadDocumentError,
		(*Server).WriteUploadNoTokenError,
	)
}

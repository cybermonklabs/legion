package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteUploadDocumentError,
		(*Server).WriteUploadNoTokenError,
	)
}

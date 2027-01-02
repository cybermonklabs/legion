package documents

import (
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteUploadDocumentError,
		(*Server).WriteUploadNoTokenError,
	)
}

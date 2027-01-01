package requestkit

import (
	"encoding/json"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TakeStoredWriteRecipients(headers http.Header) *model.WriteRecipients {
	values := headers[core.StoredWriteRecipients]
	delete(headers, core.StoredWriteRecipients)
	var recipients *model.WriteRecipients
	if len(values) == 1 {
		_ = json.Unmarshal([]byte(values[0]), &recipients)
	}
	return recipients
}

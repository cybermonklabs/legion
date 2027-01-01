package documents

import (
	"fmt"

	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func v2Upload(r *http.Request) *routing.UploadFile {
	decoded, ok := core.DecodedV2(r)
	if !ok || !decoded.BodyRead {
		panic(fmt.Sprintf("v2Upload: the decoder read no upload of %s %s", r.Method, r.Pattern))
	}
	return decoded.File
}

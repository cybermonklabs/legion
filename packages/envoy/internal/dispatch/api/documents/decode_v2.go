package documents

import (
	"fmt"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type QueryFilter[T any] = routing.QueryFilter[T]

func v2Upload(r *http.Request) *core.UploadFile {
	decoded, ok := core.DecodedV2(r)
	if !ok || !decoded.BodyRead {
		panic(fmt.Sprintf("v2Upload: the decoder read no upload of %s %s", r.Method, r.Pattern))
	}
	return decoded.File
}

package api

import (
	"reflect"
	"runtime"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func init() {
	for _, writer := range []any{
		(*core.Server).WriteHandlerError,
		(*core.Server).WriteAuthenticationError,
		(*core.Server).WriteEnvoyError,
		(*core.Server).WriteUploadDocumentError,
		(*core.Server).WriteTextRefusal,
		(*apiaccess.Server).WriteBrokerLookupError,
		(*server).writeV2DecodeError,
		(*core.Server).WriteUploadNoTokenError,
		(*issues.Server).WriteStatusChangeRefusal,
		(*core.Server).WriteRoundTrip,
		(*issues.Server).RefuseStatusChangeKey,
		(*core.Server).RefuseKeyed,
		(*apiaccess.Server).RefusePriorityWrite,
	} {
		core.HandlerErrorWriters[runtime.FuncForPC(reflect.ValueOf(writer).Pointer()).Name()] = true
	}
}

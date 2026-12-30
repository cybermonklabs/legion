package api

import (
	"reflect"
	"runtime"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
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
		(*apiissues.Server).WriteStatusChangeRefusal,
		(*core.Server).WriteRoundTrip,
		(*apiissues.Server).RefuseStatusChangeKey,
		(*core.Server).RefuseKeyed,
		(*apiissues.Server).RefusePriorityWrite,
		core.AskKit.Refuse,
	} {
		core.HandlerErrorWriters[runtime.FuncForPC(reflect.ValueOf(writer).Pointer()).Name()] = true
	}
}

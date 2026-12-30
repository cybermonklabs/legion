package api

import (
	"reflect"
	"runtime"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func init() {
	for _, writer := range []any{
		(*core.Server).WriteHandlerError,
		(*core.Server).WriteAuthenticationError,
		(*server).writeClaimError,
		(*core.Server).WriteEnvoyError,
		(*core.Server).WriteIDPrefixError,
		(*core.Server).WriteUploadDocumentError,
		(*core.Server).WriteTextRefusal,
		(*server).writeBrokerLookupError,
		(*server).writeV2DecodeError,
		(*core.Server).WriteUploadNoTokenError,
		(*server).writeStatusChangeRefusal,
		(*core.Server).WriteRoundTrip,
		(*server).refuseStatusChangeKey,
		(*core.Server).RefuseKeyed,
		(*server).refusePriorityWrite,
		core.AskKit.Refuse,
	} {
		core.HandlerErrorWriters[runtime.FuncForPC(reflect.ValueOf(writer).Pointer()).Name()] = true
	}
}

package api

import (
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*apiaccess.Server).WriteBrokerLookupError,
		(*server).writeV2DecodeError,
		(*apiissues.Server).WriteStatusChangeRefusal,
		(*apiissues.Server).RefuseStatusChangeKey,
		apiissues.RefuseStatusChangeKeyOf,
		(*apiissues.Server).RefusePriorityWrite,
	)
}

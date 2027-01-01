package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteStatusChangeRefusal,
		(*Server).RefuseStatusChangeKey,
		RefuseStatusChangeKeyOf,
		(*Server).RefusePriorityWrite,
	)
}

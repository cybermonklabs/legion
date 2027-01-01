package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteStatusChangeRefusal,
		(*Server).RefuseStatusChangeKey,
		RefuseStatusChangeKeyOf,
		(*Server).RefusePriorityWrite,
	)
}

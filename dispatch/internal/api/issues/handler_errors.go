package issues

import (
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).WriteStatusChangeRefusal,
		(*Server).RefuseStatusChangeKey,
		(*Server).RefusePriorityWrite,
	)
}

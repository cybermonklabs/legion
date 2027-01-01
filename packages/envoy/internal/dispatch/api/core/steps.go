package core

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func IssueDaemonText(record, key string) string {
	return fmt.Sprintf(
		"a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
		record, key, LegionDaemonSessionOf(key), model.ScopeLegionStatus, model.ScopeLegionStatus)
}

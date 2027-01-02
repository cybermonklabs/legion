package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func provesIssueDaemon(credential *model.Credential, key string) bool {
	return credential != nil && credential.Holds(model.ScopeLegionStatus) && credential.Session == core.LegionDaemonSessionOf(key)
}

//go:build testhooks

package callerfixture

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

var _ = apitest.AppendRows(&CallerDaemonMounts, "callerDaemonMounts", apitest.Itself, []string{
	"POST /api/v2/issues/{key}/role-failures",
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-set",
})

var _ = callerWriteRows.Add("callerWriteRows",
	callerPlainHook("POST /api/v1/settings/new-issue/_test", map[string]any{"label": "", "session": ""}),
)

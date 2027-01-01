//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func V2TextNames() map[string]string {
	names := map[string]string{}
	for name, text := range apitest.BuiltV2IssueListTexts(&api.ServerForTest{Server: &core.Server{}}) {
		names[text] = name
	}
	return names
}

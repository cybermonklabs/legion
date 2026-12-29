//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func V2TextNames() map[string]string {
	names := map[string]string{}
	for name, text := range apitest.BuiltV2IssueListTexts(&api.ServerForTest{}) {
		names[text] = name
	}
	return names
}

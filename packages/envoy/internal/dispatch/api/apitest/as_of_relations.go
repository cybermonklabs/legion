//go:build testhooks

package apitest

import (
	"regexp"
)

var SettingSelect = regexp.MustCompile(`(?is)^(?:\s|--[^\n]*|/\*.*?\*/)*select\s+(?:pg_catalog\.)?set_config\s*\(`)

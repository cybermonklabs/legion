package codegraphbases

import (
	"fmt"
	"slices"
	"strings"
)

// The CodeGraph CLI reads these environment variables, and each one changes its engine identity.
const (
	AmbiguousNameCeilingSetting = "CODEGRAPH_AMBIGUOUS_NAME_CEILING"
	ParseTimeoutSetting         = "CODEGRAPH_PARSE_TIMEOUT_MS"
	ValueReferencesSetting      = "CODEGRAPH_VALUE_REFS"
)

// EngineSettings names the settings an engine row may hold.
// Dispatch's admin path and API and the builder accept these names and no other, through CheckEngineSetting.
func EngineSettings() []string {
	return []string{AmbiguousNameCeilingSetting, ParseTimeoutSetting, ValueReferencesSetting}
}

// CheckEngineSetting refuses a name that EngineSettings does not hold.
func CheckEngineSetting(name string) error {
	if slices.Contains(EngineSettings(), name) {
		return nil
	}
	return fmt.Errorf("unsupported engine setting %q: use %s", name, strings.Join(EngineSettings(), ", "))
}

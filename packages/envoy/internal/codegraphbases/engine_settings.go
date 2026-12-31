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
// The builder's PrepareEngine refuses an engine with any other setting, through CheckEngineSetting.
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

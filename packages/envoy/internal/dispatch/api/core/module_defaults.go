package core

import "github.com/sjawhar/envoy/internal/dispatch/platform/routing"

var (
	apiModuleDefaults      = routing.Policy{RefusalForm: routing.RefusalPlain}
	v1LegacyModuleDefaults = routing.Policy{RefusalForm: routing.RefusalPlain}
)

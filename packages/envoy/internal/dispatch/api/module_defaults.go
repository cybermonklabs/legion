package api

// The default policies of the modules package api declares, which fill each field a declaration of
// that module leaves at its zero value (Policy.WithDefaults). Both are the zero Policy: every
// route of these modules states its policy whole.
var (
	apiModuleDefaults      = Policy{}
	v1LegacyModuleDefaults = Policy{}
)

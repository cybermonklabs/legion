package main

// documentsBootConfig holds the documents module's part of bootConfig.
type documentsBootConfig struct {
	// SpecRoots is DISPATCH_SPEC_ROOTS: the issue keys of the roots of The Spec, separated by
	// commas (specRootsSetting), which main builds the form of The Spec from (api.NewSpecForm).
	// Empty names no root.
	SpecRoots string
	// CreateStaged makes this process create each element its manifest stages for the next
	// version (pmdoc.CreateStagedForTest); only DISPATCH_TEST_CREATE_STAGED=1, under the test
	// hooks, sets it.
	CreateStaged bool
	// TextTreeFillOff is DISPATCH_TEXT_TREE_FILL=off: this process does not start the display tree
	// fill (texttreefill.Run), so it takes no lease of the fill's, stores no tree of the fill's,
	// drops no version and moves no cursor. Unset or on, it starts the fill.
	TextTreeFillOff bool
}

func resolveBootDocumentsCore(env settingValues, boot bootConfig) (bootConfig, error) {
	boot.SpecRoots = specRootsSetting(env)
	var err error
	if boot.TextTreeFillOff, err = fillOff(env, "DISPATCH_TEXT_TREE_FILL"); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

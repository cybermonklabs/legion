package main

type documentsBootConfig struct {
	SpecRoots       string
	CreateStaged    bool
	TextTreeFillOff bool
}

func collectBootDocumentsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.SpecRoots = specRootsSetting(env)
	var err error
	boot.TextTreeFillOff, err = fillOff(env, "DISPATCH_TEXT_TREE_FILL")
	problems.invalid("DISPATCH_TEXT_TREE_FILL", err)
	return boot
}

package main

type architectureBootConfig struct {
	ArchitectureImportAtStart bool
}

func collectBootArchitectureImportAtStart(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", testHookBool(env, "DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START", boot.TestHooksEnabled, &boot.ArchitectureImportAtStart))
	return boot
}

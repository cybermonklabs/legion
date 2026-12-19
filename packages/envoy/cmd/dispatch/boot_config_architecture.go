package main

// architectureBootConfig holds the architecture module's part of bootConfig.
type architectureBootConfig struct {
	// ArchitectureImportAtStart makes the architecture import run one pass as it starts rather than
	// only after its jittered first tick; only DISPATCH_TEST_ARCHITECTURE_IMPORT_AT_START=1, under
	// the test hooks, sets it.
	ArchitectureImportAtStart bool
}

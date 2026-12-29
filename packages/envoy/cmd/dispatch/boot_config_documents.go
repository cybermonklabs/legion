package main

import (
	"strings"
)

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

func collectBootDocumentsCreateStaged(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	problems.invalid("DISPATCH_TEST_CREATE_STAGED", testHookBool(env, "DISPATCH_TEST_CREATE_STAGED", boot.TestHooksEnabled, &boot.CreateStaged))
	return boot
}

// specRootsSetting is DISPATCH_SPEC_ROOTS as the server and the backfill commands read it: the
// issue keys of the roots of The Spec, trimmed, which api.NewSpecForm parses.
func specRootsSetting(env settingValues) string {
	return strings.TrimSpace(env.get("DISPATCH_SPEC_ROOTS"))
}

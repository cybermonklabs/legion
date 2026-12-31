package main

import "strings"

type documentsBootConfig struct {
	SpecRoots       string
	TextTreeFillOff bool
	VersionPassOff  bool
	// CreateHeldPlanFields is DISPATCH_CREATE_HELD_PLAN_FIELDS (pmdoc.CreateHeldPlanFields).
	CreateHeldPlanFields bool
}

func collectBootDocumentsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.SpecRoots = specRootsSetting(env)
	var err error
	boot.TextTreeFillOff, err = fillOff(env, "DISPATCH_TEXT_TREE_FILL")
	problems.invalid("DISPATCH_TEXT_TREE_FILL", err)
	boot.VersionPassOff, err = fillOff(env, "DISPATCH_VERSION_PASS")
	problems.invalid("DISPATCH_VERSION_PASS", err)
	boot.CreateHeldPlanFields, err = strictOnOffSetting(env, "DISPATCH_CREATE_HELD_PLAN_FIELDS")
	problems.invalid("DISPATCH_CREATE_HELD_PLAN_FIELDS", err)
	return boot
}

// specRootsSetting is DISPATCH_SPEC_ROOTS as the server and the backfill commands read it: the
// issue keys of the roots of The Spec, trimmed, which api.NewSpecForm parses.
func specRootsSetting(env settingValues) string {
	return strings.TrimSpace(env.get("DISPATCH_SPEC_ROOTS"))
}

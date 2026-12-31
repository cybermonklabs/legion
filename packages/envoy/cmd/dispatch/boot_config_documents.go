package main

import "strings"

type documentsBootConfig struct {
	SpecRoots            string
	DocumentDeleteFile   string
	TextTreeFillOff      bool
	VersionPassOff       bool
	CreateHeldPlanFields bool
}

func collectBootDocumentsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.SpecRoots = specRootsSetting(env)
	boot.DocumentDeleteFile = strings.TrimSpace(env.get(documentDeleteFileSetting))
	var err error
	boot.TextTreeFillOff, err = fillOff(env, "DISPATCH_TEXT_TREE_FILL")
	problems.invalid("DISPATCH_TEXT_TREE_FILL", err)
	boot.VersionPassOff, err = fillOff(env, "DISPATCH_VERSION_PASS")
	problems.invalid("DISPATCH_VERSION_PASS", err)
	boot.CreateHeldPlanFields, err = strictOnOffSetting(env, "DISPATCH_CREATE_HELD_PLAN_FIELDS")
	problems.invalid("DISPATCH_CREATE_HELD_PLAN_FIELDS", err)
	return boot
}

func specRootsSetting(env settingValues) string {
	return strings.TrimSpace(env.get("DISPATCH_SPEC_ROOTS"))
}

package main

import "strings"

type documentsBootConfig struct {
	SpecRoots            string
	TextTreeFillOff      bool
	CreateHeldPlanFields bool
	EditorCode           bool
}

func collectBootDocumentsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.SpecRoots = specRootsSetting(env)
	var err error
	boot.TextTreeFillOff, err = fillOff(env, "DISPATCH_TEXT_TREE_FILL")
	problems.invalid("DISPATCH_TEXT_TREE_FILL", err)
	boot.CreateHeldPlanFields, err = settingOn(env, "DISPATCH_CREATE_HELD_PLAN_FIELDS")
	problems.invalid("DISPATCH_CREATE_HELD_PLAN_FIELDS", err)
	if boot.EditorCode, err = settingOn(env, "DISPATCH_EDITOR_CODE"); err == nil {
		err = editorCodeRefusal(boot.EditorCode)
	}
	problems.invalid("DISPATCH_EDITOR_CODE", err)
	return boot
}

// specRootsSetting is DISPATCH_SPEC_ROOTS as the server reads it: the issue keys of
// the roots of The Spec, trimmed, which documents.NewSpecForm parses.
func specRootsSetting(env settingValues) string {
	return strings.TrimSpace(env.get("DISPATCH_SPEC_ROOTS"))
}

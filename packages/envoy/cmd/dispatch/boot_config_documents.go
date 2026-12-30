package main

import (
	"cmp"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

type documentsBootConfig struct {
	SpecRoots       string
	TextTreeFillOff bool
	VersionPassOff  bool
}

func collectBootDocumentsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.SpecRoots = specRootsSetting(env)
	var err error
	boot.TextTreeFillOff, err = fillOff(env, "DISPATCH_TEXT_TREE_FILL")
	problems.invalid("DISPATCH_TEXT_TREE_FILL", err)
	boot.VersionPassOff, err = fillOff(env, "DISPATCH_VERSION_PASS")
	problems.invalid("DISPATCH_VERSION_PASS", err)
	pauseBackends, _, err := integerSetting(env, "DISPATCH_TEXT_FILL_PAUSE_BACKENDS")
	problems.invalid("DISPATCH_TEXT_FILL_PAUSE_BACKENDS", err)
	boot.TextFillPauseBackends = cmp.Or(int(pauseBackends), textversions.DefaultPauseBackends)
	return boot
}

// specRootsSetting is DISPATCH_SPEC_ROOTS as the server and the backfill commands read it: the
// issue keys of the roots of The Spec, trimmed, which api.NewSpecForm parses.
func specRootsSetting(env settingValues) string {
	return strings.TrimSpace(env.get("DISPATCH_SPEC_ROOTS"))
}

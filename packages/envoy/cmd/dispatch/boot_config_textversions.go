package main

import (
	"cmp"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions"
)

var defaultTextFillEndsPacing = duty.FillPacing{Duty: 0.5, WALBytesPerSecond: 2 << 20}

type textversionsBootConfig struct {
	SearchFillOff         bool
	TextFillPauseBackends int
	TextFillEndsPacing    duty.FillPacing
}

func collectBootTextversionsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.SearchFillOff, err = fillOff(env, "DISPATCH_SEARCH_FILL")
	problems.invalid("DISPATCH_SEARCH_FILL", err)
	return boot
}

func collectBootTextversionsPause(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	pauseBackends, _, err := integerSetting(env, "DISPATCH_TEXT_FILL_PAUSE_BACKENDS")
	problems.invalid("DISPATCH_TEXT_FILL_PAUSE_BACKENDS", err)
	boot.TextFillPauseBackends = cmp.Or(int(pauseBackends), textversions.DefaultPauseBackends)
	boot.TextFillEndsPacing = defaultTextFillEndsPacing
	rate, set, err := integerSetting(env, "DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND")
	problems.invalid("DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND", err)
	if set {
		boot.TextFillEndsPacing.WALBytesPerSecond = rate
	}
	return boot
}

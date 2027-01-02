package main

import (
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/legion"
	"github.com/cybermonklabs/legion/dispatch/internal/legion/statetoken"
)

type legionBootConfig struct {
	LegionStateTokenDir  string
	LegionStateTokenURLs map[string]string
}

func collectBootLegionCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	boot.LegionStateTokenDir = strings.TrimSpace(env.get(legion.StateTokenDirVariable))
	var err error
	if boot.LegionStateTokenURLs, err = statetoken.Parse(env.get(statetoken.URLsVariable)); err != nil {
		problems.invalid(statetoken.URLsVariable, err)
	}
	return boot
}

package main

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
)

// legionBootConfig holds the legion module's part of bootConfig.
type legionBootConfig struct {
	// LegionStateTokenDir is DISPATCH_LEGION_STATE_TOKEN_DIR, trimmed: the directory of the
	// read-only bearers the Legion state intake's whole reads present, a file per project key
	// (legion.StartIntake, daemon API contract entry 20261130025255). It is read at each whole
	// read, never here; "" for none, and the reads then present no credential.
	LegionStateTokenDir string
	// LegionStateTokenURLs is DISPATCH_LEGION_STATE_TOKEN_URLS read (statetoken.Parse): the
	// daemon URL each project's read-only bearer is bound to, the only URL a whole read presents it
	// to (legion.StateReaders). Nil for none: a read that finds a bearer then presents it nowhere.
	LegionStateTokenURLs map[string]string
}

func resolveBootLegionCore(env settingValues, boot bootConfig) (bootConfig, error) {
	boot.LegionStateTokenDir = strings.TrimSpace(env.get(legion.StateTokenDirVariable))
	var err error
	if boot.LegionStateTokenURLs, err = statetoken.Parse(env.get(statetoken.URLsVariable)); err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}

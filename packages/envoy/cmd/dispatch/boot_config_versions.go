package main

import "time"

type versionsBootConfig struct {
	VersionPassOff      bool
	VersionFold         bool
	VersionPassInterval time.Duration
}

func collectBootVersionsCore(env settingValues, boot bootConfig, problems *settingProblems) bootConfig {
	var err error
	boot.VersionPassOff, err = fillOff(env, "DISPATCH_VERSION_PASS")
	problems.invalid("DISPATCH_VERSION_PASS", err)
	boot.VersionFold, err = settingOn(env, "DISPATCH_VERSION_FOLD")
	problems.invalid("DISPATCH_VERSION_FOLD", err)
	return boot
}

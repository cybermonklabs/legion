//go:build !testhooks

package main

// testSettingsTaken is false in the production build: refuseTestSettings refuses each setting
// testSettingNames lists, which only dispatchd-test, the build with -tags testhooks, takes.
const testSettingsTaken = false

// resolveTestSettings reads nothing: the production build has no test setting to read, and
// refuseTestSettings has refused each of dispatchd-test's by then.
func resolveTestSettings(settingValues, *bootConfig) error { return nil }

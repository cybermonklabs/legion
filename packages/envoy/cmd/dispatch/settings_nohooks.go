//go:build !testhooks

package main

import "net/url"

// testSettingsTaken is false in the production build: refuseTestSettings refuses each setting
// testSettingNames lists, which only dispatchd-test, the build with -tags testhooks, takes.
const testSettingsTaken = false

// resolveTestSettings reads nothing: the production build has no test setting to read, and
// refuseTestSettings has refused each of dispatchd-test's by then.
func resolveTestSettings(settingValues, *bootConfig) error { return nil }

// rumIntakeOverride reads nothing: DISPATCH_TEST_RUM_INTAKE_ORIGIN is dispatchd-test's, and
// refuseTestSettings has refused it by then, so the intake stays the site's own.
func rumIntakeOverride(settingValues, bool) (url.URL, error) { return url.URL{}, nil }

// brokerIAMURL reads nothing: DISPATCH_TEST_BROKER_IAM_URL is dispatchd-test's, and
// refuseTestSettings has refused it by then, so the broker's identity token is minted at Google's
// IAM Credentials.
func brokerIAMURL(settingValues, bool) (string, error) { return "", nil }

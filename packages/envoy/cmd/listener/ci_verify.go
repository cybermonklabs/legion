package main

import "fmt"

const ciVerifyEnv = "ENVOY_CI_VERIFY"

func ciVerifySetting(value string) (bool, error) { return onOffSetting(ciVerifyEnv, value) }

func onOffSetting(name, value string) (bool, error) {
	switch value {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	}
	return false, fmt.Errorf("%s=%q: the setting is on or off", name, value)
}

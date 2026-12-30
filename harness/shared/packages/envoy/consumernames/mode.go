package consumernames

import (
	"fmt"
	"os"
)

const ModeEnvVar = "ENVOY_CONSUMER_NAMES"

type Mode string

const (
	ModeFixed Mode = "fixed"
	ModeFresh Mode = "fresh"
)

func ParseMode(value string) (Mode, error) {
	switch Mode(value) {
	case "", ModeFixed:
		return ModeFixed, nil
	case ModeFresh:
		return ModeFresh, nil
	}
	return "", fmt.Errorf("%s=%q is not a consumer naming mode: set %q or %q (unset means %q)", ModeEnvVar, value, ModeFixed, ModeFresh, ModeFixed)
}

func ModeFromEnv() (Mode, error) {
	return ParseMode(os.Getenv(ModeEnvVar))
}

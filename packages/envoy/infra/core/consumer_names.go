package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const EnvConsumerNames = consumernames.ModeEnvVar

func CheckConsumerNames(input, value string) error {
	if bus.HoldsSeed(value) {
		return InputErrorf(input, "%w", SeedRefusal(input))
	}
	if _, err := consumernames.ParseMode(value); err == nil {
		return nil
	}
	return InputErrorf(input, "%s %q must be %q or %q (%s); leave it unset for %s",
		input, value, consumernames.ModeFixed, consumernames.ModeFresh, EnvConsumerNames, consumernames.ModeFixed)
}

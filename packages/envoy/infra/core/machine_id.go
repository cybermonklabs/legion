package core

import (
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const machineIDCarryRefusal = ", which a hub's grant entries or the watchdog's files cannot carry"

func CheckMachineID(input, id string) error {
	return CheckMachineIDInMode(input, id, "")
}

func CheckMachineIDInMode(input, id, consumerNames string) error {
	if id == "" {
		return InputErrorf(input, "%s is empty", input)
	}
	if strings.TrimSpace(id) != id {
		return InputErrorf(input, "%s has leading or trailing whitespace", input)
	}
	for _, r := range id {
		if unicode.IsControl(r) {
			return InputErrorf(input, "%s contains a control character%s", input, machineIDCarryRefusal)
		}
		if r != ' ' && unicode.IsSpace(r) {
			return InputErrorf(input, "%s contains whitespace other than a space%s", input, machineIDCarryRefusal)
		}
	}
	if err := bus.CheckListenerMachineIDInMode(id, consumernames.Mode(consumerNames)); err != nil {
		return InputErrorf(input, "%s %w", input, err)
	}
	return nil
}

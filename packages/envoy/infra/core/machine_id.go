package core

import (
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
)

const machineIDCarryRefusal = ", which a hub's grant entries or the watchdog's files cannot carry"

// CheckMachineID refuses a machine id that cannot safely name a listener's NATS identities or
// ride in a hub grant entry or the watchdog's files. bus.ListenerDurable and bus.ListenerQueue
// produce listener-<id> and envoy-listener-<id>: each ordinary space is a hyphen, and each other
// character NATS refuses in a consumer name (a dot, '*', '>', '/', '\', a tab, a line break, a form
// feed) is '%' and two hex digits, so an id with a dot, such as a fully qualified host name, is
// accepted, and the grant names the durable and the queue group the listener creates. The listener
// refuses at start what bus.CheckListenerMachineID refuses, and so does this rule: an id holding
// '%', which could give the names of another id, and an id whose durable is over NATS's 255-byte
// limit for a consumer name. The rule is stricter than the listener where a hub grant entry
// (core/nats_auth.go) or the watchdog's heredoc and environment file could not carry the
// character: a control character or whitespace other than an ordinary space. The listener's own
// names carry each such character: they escape a tab, a line break and a form feed, and NATS takes
// the others in a consumer name. The listener trims ENVOY_MACHINE_ID while loading it, so leading
// or trailing whitespace is refused rather than allowed to change either generated name. Each
// refusal is an InputError naming input. Only a printable delimiter is quoted; control and
// whitespace characters are described without being echoed.
//
// That durable is listener-<id>, the fixed consumer-name mode's, so a plain id fits up to 246
// bytes. CheckMachineIDInMode holds a listener's id to the durable of its own mode, the fresh
// mode's among them, and CheckMachineID is it with the mode unset. The machine ids of a hub's
// users input (gcp's NatsHub and ClusteredNatsHub, gcp/natshub.go's authorization) carry no mode,
// so they are held to this limit.
func CheckMachineID(input, id string) error {
	return CheckMachineIDInMode(input, id, "")
}

// CheckMachineIDInMode is CheckMachineID for the machine id of a listener whose consumer-name
// setting is consumerNames, the value CheckConsumerNames takes: it holds the id to the durable the
// listener names in that mode, as the listener's start does (internal/config's Load). Unset or
// fixed, that is listener-<id>, bus.CheckListenerMachineID's limit, and every refusal is
// CheckMachineID's. Fresh, it is a fresh name, listener-<id>~ and 22 characters
// (consumernames.FreshName), bus.CheckFreshListenerMachineID's limit: an id whose fresh durable is
// over NATS's 255 bytes, a plain id over 223 bytes, is refused naming the mode. Any other value is
// CheckConsumerNames's to refuse, and is held to the fixed limit here.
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
	checkListener := bus.CheckListenerMachineID
	if consumerNames == consumerNamesFresh {
		checkListener = bus.CheckFreshListenerMachineID
	}
	if err := checkListener(id); err != nil {
		return InputErrorf(input, "%s %w", input, err)
	}
	return nil
}

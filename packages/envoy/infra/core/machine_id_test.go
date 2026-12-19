package core_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// CheckMachineID refuses the ids a hub grant entry or the watchdog's files cannot carry, the ids
// listenerwire.CheckListenerMachineID refuses (one holding '%', which starts the escape of every
// character NATS refuses in a durable name, so its names could be another id's, and one whose
// durable is over NATS's 255-byte limit), and accepts the rest: an interior ordinary space, because
// both generated names replace it with a hyphen, and a dot, a wildcard or a path separator, which
// both names escape. A refused character is never echoed unless it is a printable delimiter.
//
// CheckMachineIDInMode holds a listener's id to the durable of its consumer-name mode: unset, as
// CheckMachineID holds a hub's user, which carries no mode, and fixed, listener-<id>; fresh,
// listener-<id>~ and a 22-character suffix (consumernames.FreshName), which must fit the same 255
// bytes, and whose refusal names the mode.
func TestCheckMachineID(t *testing.T) {
	t.Parallel()
	const carry = ", which a hub's grant entries or the watchdog's files cannot carry"
	const escape = " holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names"
	for _, row := range []struct {
		name, mode, id, want string
	}{
		{name: "letters, digits, hyphens and underscores", id: "example-host_1"},
		{name: "an interior ordinary space", id: "example host 1"},
		{name: "a fully qualified host name", id: "host.example.internal"},
		{name: "a star, a full wildcard, a slash and a backslash", id: `example*host>a/b\c`},
		{name: "empty", want: "users[0].machineId is empty"},
		{name: "only ordinary spaces", id: "   ", want: "users[0].machineId has leading or trailing whitespace"},
		{name: "leading ordinary space", id: " example-host", want: "users[0].machineId has leading or trailing whitespace"},
		{name: "trailing ordinary space", id: "example-host ", want: "users[0].machineId has leading or trailing whitespace"},
		{name: "leading non-breaking space", id: "\u00a0example-host", want: "users[0].machineId has leading or trailing whitespace"},
		{name: "the escape character", id: "host%2Eexample%2Einternal", want: "users[0].machineId" + escape},
		{name: "an interior tab", id: "example\thost", want: "users[0].machineId contains a control character" + carry},
		{name: "an interior newline", id: "example\nhost", want: "users[0].machineId contains a control character" + carry},
		{name: "an interior non-breaking space", id: "example\u00a0host", want: "users[0].machineId contains whitespace other than a space" + carry},
		{name: "the longest id the durable name allows", id: strings.Repeat("a", 246)},
		{name: "an id one byte too long", id: strings.Repeat("a", 247), want: "users[0].machineId makes the durable name listener-<id> 256 bytes long, over NATS's 255-byte limit for a consumer name"},
		// Each dot is three bytes of the durable, %2E, so these ids of 164 and 165 bytes are at the limit and one byte over it.
		{name: "the longest dotted id the durable name allows", id: strings.Repeat("a.", 41) + strings.Repeat("a", 82)},
		{name: "a dotted id whose escapes make the durable too long", id: strings.Repeat("a.", 41) + strings.Repeat("a", 83), want: "users[0].machineId makes the durable name listener-<id> 256 bytes long, over NATS's 255-byte limit for a consumer name"},
		{name: "the longest id the durable name allows in the fixed mode", mode: "fixed", id: strings.Repeat("a", 246)},
		{name: "an id one byte too long in the fixed mode", mode: "fixed", id: strings.Repeat("a", 247), want: "users[0].machineId makes the durable name listener-<id> 256 bytes long, over NATS's 255-byte limit for a consumer name"},
		// The fresh durable is listener-<id>~ and 22 characters, 23 bytes longer, so a plain id fits up to 223 bytes.
		{name: "the longest id the fresh durable name allows", mode: "fresh", id: strings.Repeat("a", 223)},
		{name: "an id one byte too long for the fresh durable name", mode: "fresh", id: strings.Repeat("a", 224), want: "users[0].machineId makes the fresh durable name listener-<id>~<22 characters> 256 bytes long in the fresh naming mode (ENVOY_CONSUMER_NAMES=fresh), over NATS's 255-byte limit for a consumer name"},
		{name: "an id too long for both durable names in the fresh mode", mode: "fresh", id: strings.Repeat("a", 247), want: "users[0].machineId makes the fresh durable name listener-<id>~<22 characters> 279 bytes long in the fresh naming mode (ENVOY_CONSUMER_NAMES=fresh), over NATS's 255-byte limit for a consumer name"},
		// Each dot is three bytes of the durable, %2E, so these ids of 141 and 142 bytes are at the fresh limit and one byte over it.
		{name: "the longest dotted id the fresh durable name allows", mode: "fresh", id: strings.Repeat("a.", 41) + strings.Repeat("a", 59)},
		{name: "a dotted id whose escapes make the fresh durable too long", mode: "fresh", id: strings.Repeat("a.", 41) + strings.Repeat("a", 60), want: "users[0].machineId makes the fresh durable name listener-<id>~<22 characters> 256 bytes long in the fresh naming mode (ENVOY_CONSUMER_NAMES=fresh), over NATS's 255-byte limit for a consumer name"},
		{name: "the escape character in the fresh mode", mode: "fresh", id: "host%2Eexample%2Einternal", want: "users[0].machineId" + escape},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			checks := []func() error{func() error { return core.CheckMachineIDInMode("users[0].machineId", row.id, row.mode) }}
			if row.mode == "" {
				checks = append(checks, func() error { return core.CheckMachineID("users[0].machineId", row.id) })
			}
			for _, check := range checks {
				err := check()
				if row.want == "" {
					require.NoError(t, err)
					continue
				}
				require.EqualError(t, err, row.want)
				var refused *core.InputError
				require.ErrorAs(t, err, &refused)
				require.Equal(t, "users[0].machineId", refused.Input)
			}
		})
	}
}

// Check holds machineId to the durable of the config's own consumer-name mode: a plain id of 246
// bytes fits listener-<id>, with consumerNames unset or fixed as always, and in the fresh mode one
// of 223 bytes fits listener-<id>~<22 characters> and one of 224 does not. Env, which runs Check,
// renders nothing for a config Check refuses.
func TestListenerConfigCheckHoldsTheMachineIDToItsModesDurable(t *testing.T) {
	t.Parallel()
	const fixedTooLong = "machineId makes the durable name listener-<id> 256 bytes long, over NATS's 255-byte limit for a consumer name"
	for _, row := range []struct {
		mode  string
		bytes int
		want  string
	}{
		{mode: "", bytes: 246},
		{mode: "fixed", bytes: 246},
		{mode: "", bytes: 247, want: fixedTooLong},
		{mode: "fixed", bytes: 247, want: fixedTooLong},
		{mode: "fresh", bytes: 223},
		{mode: "fresh", bytes: 224, want: "machineId makes the fresh durable name listener-<id>~<22 characters> 256 bytes long in the fresh naming mode (ENVOY_CONSUMER_NAMES=fresh), over NATS's 255-byte limit for a consumer name"},
	} {
		t.Run(fmt.Sprintf("consumerNames %q with an id of %d bytes", row.mode, row.bytes), func(t *testing.T) {
			t.Parallel()
			config := core.ListenerConfig{MachineID: strings.Repeat("a", row.bytes), Port: core.DefaultListenerPort, ConsumerNames: row.mode}
			env, err := config.Env([]string{"nats://127.0.0.1:4222"})
			if row.want == "" {
				require.NoError(t, config.Check())
				require.NoError(t, err)
				return
			}
			require.EqualError(t, config.Check(), row.want)
			require.EqualError(t, err, row.want)
			require.Nil(t, env)
			requireInputError(t, err, "machineId", row.want)
		})
	}
}

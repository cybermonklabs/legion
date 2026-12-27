package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDispatchInboxPrefixMatchesTheMachineIdentity(t *testing.T) {
	t.Parallel()
	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	for _, row := range []struct {
		name, machine, prefix string
		valid                 bool
	}{
		{name: "unset", valid: true},
		{name: "configured", machine: "host.example", prefix: prefix, valid: true},
		{name: "identity without prefix", machine: "host.example", valid: true},
		{name: "missing identity", prefix: prefix},
		{name: "other identity", machine: "other.example", prefix: prefix},
		{name: "unescaped dot", machine: "host.example", prefix: "_INBOX_envoy.dispatch.host.example"},
		{name: "trailing dot", machine: "host.example", prefix: prefix + "."},
		{name: "wildcard", machine: "host.example", prefix: "_INBOX_envoy.dispatch.*"},
	} {
		t.Run(row.name, func(t *testing.T) {
			values := map[string]string{}
			if row.machine != "" {
				values["ENVOY_MACHINE_ID"] = row.machine
			}
			if row.prefix != "" {
				values["DISPATCH_INBOX_PREFIX"] = row.prefix
			}
			env := bootEnvironment(values)
			_, err := resolveBootConfig(env)
			if row.valid {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "DISPATCH_INBOX_PREFIX")
				require.ErrorContains(t, err, "ENVOY_MACHINE_ID")
			}
			_, _, problems := collectConfig(env, []string{"ENVOY_MACHINE_ID", "DISPATCH_INBOX_PREFIX"})
			var out, diagnostics bytes.Buffer
			ok := printConfigCheck(problems, &out, &diagnostics)
			if row.valid {
				require.True(t, ok, diagnostics.String())
			} else {
				require.False(t, ok)
				require.Contains(t, diagnostics.String(), "DISPATCH_INBOX_PREFIX:")
				require.Contains(t, diagnostics.String(), "ENVOY_MACHINE_ID:")
			}
		})
	}
	for _, command := range [][]string{{"ci-lane", "suspend", "--generation", "1", "--id", "prefix-check"}, {"ci-backfill", "--steady-hour", "example=1"}, {"redeliver-webhooks", "--since", "1h", "--dry-run"}, {"transfers-sighting-record"}} {
		t.Run(strings.Join(command, " "), func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			code := runSubcommand(context.Background(), command, bootEnvironment(map[string]string{"ENVOY_MACHINE_ID": "host.example", "DISPATCH_INBOX_PREFIX": "_INBOX_envoy.dispatch.other"}), &out, &diagnostics)
			require.NotZero(t, code)
			require.Contains(t, out.String()+diagnostics.String(), "DISPATCH_INBOX_PREFIX")
			require.Contains(t, out.String()+diagnostics.String(), "ENVOY_MACHINE_ID")
		})
	}
}

var _ = declareSettingReaderCases(map[string]func(*testing.T){
	"DISPATCH_INBOX_PREFIX": TestDispatchInboxPrefixMatchesTheMachineIdentity,
	"ENVOY_MACHINE_ID": func(t *testing.T) {
		_, err := resolveBootConfig(bootEnvironment(map[string]string{"ENVOY_MACHINE_ID": "host.example", "DISPATCH_INBOX_PREFIX": "_INBOX_envoy.dispatch.host%2Eexample"}))
		require.NoError(t, err)
	},
})

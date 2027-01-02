package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addConfigView(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "view", Short: "Show the selected Envoy settings and credential kinds.", RunE: runConfigView}
	clikit.AddOutputFlags(cmd)
	configFlag(cmd)
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Composite, Source: "local", Right: clikit.NoRight,
		Description:  "Read settings and report their source and meaning. This does not reveal a bearer or seed value, trade a credential, or contact the listener. Use config check to validate one file.",
		Input:        "None. The command does not read stdin.",
		Output:       "Selected path, listener settings, credential kinds and session detection. Use --fields path, bearer or seed for one value: bearer prints bearer or none, and reason.bearer names the bearer's source and kind.",
		Fields:       []string{"path", "enabled", "url", "bearer", "seed", "session", "reason", "/session/agent", "/session/owner_session", "/session/reply_address", "/session/socket", "/session/go_harness", "/session/harness", "/session/harness_pid", "/session/trade_name", "/session/reason", "/reason/path", "/reason/file_exists", "/reason/enabled_by", "/reason/off", "/reason/url", "/reason/bearer", "/reason/bearer/source", "/reason/bearer/kind"},
		OutputSchema: outputSchema("config-view"),
		Errors:       "The selected settings could not be read or interpreted. When --fields selects only bearer, seed or both, the command looks up each selected credential and fails with BEARER_UNUSABLE or SEED_UNUSABLE if one cannot be used; the error names the field, never the value. Any other selection looks up nothing.",
		Authority:    "Reads local settings available to the caller.",
		Examples:     []clikit.Example{{Command: "envoy config view --fields path", Class: "fake"}},
	})
}

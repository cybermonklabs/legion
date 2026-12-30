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
		Kind: clikit.Composite, Source: "local",
		Description: "Read settings and report their source and meaning. This does not reveal a bearer or seed value, trade a credential, or contact the listener. Use config check to validate one file.",
		Input:       "None. The command does not read stdin.",
		Output:      "Selected path, listener settings, credential kinds and session detection. Use --fields path, bearer or seed for one value.",
		Fields:      []string{"path", "enabled", "url", "bearer", "seed", "session", "reason"},
		Errors:      "The selected settings could not be read or interpreted.",
		Authority:   "Reads local settings available to the caller.",
		Examples:    []clikit.Example{{Command: "envoy config view --fields path", Class: "fake"}},
	})
}

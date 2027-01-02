package main

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func addConfigCheck(program *clikit.Program, parent *cobra.Command) {
	cmd := &cobra.Command{Use: "check", Short: "Check the selected Envoy settings file.", RunE: runConfigCheck}
	clikit.AddOutputFlags(cmd)
	configFlag(cmd)
	parent.AddCommand(cmd)
	program.Declare(cmd, clikit.Declaration{
		Kind: clikit.Check, Source: "local", Right: clikit.NoRight,
		Description: "Validate the selected file without making a listener request or trading a credential. Use config view to inspect the effective settings.",
		Input:       "None. The command does not read stdin.",
		Output:      "An object with passed and reasons on success. A failed check returns a problem on stderr.",
		Fields:      []string{"passed", "reasons", "/reasons/-"},
		Errors:      "The selected file could not be read or did not pass validation.",
		Authority:   "Reads local settings available to the caller.",
		Examples:    []clikit.Example{{Command: "envoy config check --config ./envoy.json", Class: "fake"}},
	})
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
)

func newConfigReferenceCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "reference --json",
		Short: "print legion.yaml's key table as JSON: every top-level key with its default, whether it is required and what it does, and the described nested keys under it",
		Args:  clicmd.NoArguments,
	}
	asJSON := cmd.Flags().Bool("json", false, "print the key table as JSON, the one shape this command prints")
	cmd.RunE = clicmd.Runs(func(context.Context, []string) int {
		if !*asJSON {
			return clicmd.Refuse(cmd, "--json is required: JSON is the one shape this command prints")
		}
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(config.ConfigReference()); err != nil {
			fmt.Fprintf(stderr, "legion config reference: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

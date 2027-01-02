//go:build testhooks

package main

import (
	"os"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

var plantedRead string

func init() {
	if len(os.Args) > 1 {
		if value, ok := strings.CutPrefix(os.Args[1], "--test-read="); ok {
			plantedRead = value
			os.Args = append(os.Args[:1], os.Args[2:]...)
		}
	}
	clikit.PlantRead = plantRead
	plantRead("init")
}

func plantRead(phase string) {
	if plantedRead == phase {
		settings.Lookup("ENVOY_URL")
	}
	if path, ok := strings.CutPrefix(plantedRead, phase+":file:"); ok {
		_, _ = os.ReadFile(path)
	}
}

func plantParseRead(root *cobra.Command) {
	if plantedRead == "" {
		return
	}
	help := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		plantRead("help")
		help(cmd, args)
	})
	flagError := root.FlagErrorFunc()
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		plantRead("flag-error")
		return flagError(cmd, err)
	})
	var wrap func(*cobra.Command)
	wrap = func(cmd *cobra.Command) {
		if args := cmd.Args; args != nil {
			cmd.Args = func(cmd *cobra.Command, words []string) error {
				plantRead("args")
				return args(cmd, words)
			}
		}
		if run := cmd.RunE; run != nil && !cmd.HasSubCommands() && cmd != root {
			cmd.RunE = func(cmd *cobra.Command, words []string) error {
				err := run(cmd, words)
				plantRead("run")
				return err
			}
		}
		for _, child := range cmd.Commands() {
			wrap(child)
		}
	}
	wrap(root)
	root.PersistentFlags().Var(parseProbe{}, "read-probe", "Exercise Flag.Value.Set")
}

type parseProbe struct{}

func (parseProbe) String() string { return "" }
func (parseProbe) Type() string   { return "string" }
func (parseProbe) Set(string) error {
	plantRead("flag-set")
	return nil
}

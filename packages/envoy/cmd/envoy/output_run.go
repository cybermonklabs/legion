package main

import (
	"path/filepath"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

func leafOutput(cmd *cobra.Command) clikit.Output {
	asJSON, _ := cmd.Flags().GetBool("json")
	fields, _ := cmd.Flags().GetString("fields")
	noColor, _ := settings.Lookup("NO_COLOR")
	return clikit.Output{
		JSON:   asJSON,
		Fields: fields,
		Cut:    &clikit.TextCut{Limit: clikit.HostTextLimit, Dir: cutDir(), Capped: cappedHost},
		Color:  clikit.Color(cmd.OutOrStdout(), noColor),
	}
}

func cutDir() string {
	if cache, _ := settings.Lookup("XDG_CACHE_HOME"); filepath.IsAbs(cache) {
		return filepath.Join(cache, "legion", "envoy", "output")
	}
	if home, _ := settings.Lookup("HOME"); filepath.IsAbs(home) {
		return filepath.Join(home, ".cache", "legion", "envoy", "output")
	}
	return ""
}

func cappedHost() bool {
	withoutSocket := func(name string) (string, bool) {
		if name == agentsession.SocketVar || name == agentsession.SocketKindVar {
			return "", false
		}
		return settings.Lookup(name)
	}
	harness := agentsession.Detect(withoutSocket, processAncestry()).Harness
	return harness == agentsession.ClaudeCode || harness == agentsession.Codex
}

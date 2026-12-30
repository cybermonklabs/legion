// Package clikit adds command declarations, help, catalogues, output and errors to Cobra.
// A program registers its commands on a fresh tree and calls Program.Run once.
// Pass Settings.Lookup to code that needs the environment. A testhooks build rejects
// a lookup before validation ends and traces one stat of /dev/null/clikit-parsed.
// Problems use the type URI prefix urn:legion:cli:problem: followed by the escaped code.
// UserAgent returns product/version (command path), omitting the program from the path.
package clikit

import (
	"strings"
	"sync/atomic"
	"syscall"

	"github.com/spf13/cobra"
)

// Settings controls when a command can read environment settings. Its zero value uses the process environment.
type Settings struct {
	lookup func(string) (string, bool)
	parsed atomic.Bool
}

// NewSettings supplies a lookup for a caller that holds its own environment.
func NewSettings(lookup func(string) (string, bool)) *Settings { return &Settings{lookup: lookup} }

// Lookup reads a setting after the command has finished parsing.
func (s *Settings) Lookup(name string) (string, bool) {
	checkParsing(s.parsed.Load(), name)
	if s.lookup != nil {
		return s.lookup(name)
	}
	return syscall.Getenv(name)
}

func (s *Settings) endParsing() {
	if s != nil && s.parsed.CompareAndSwap(false, true) {
		markParsing()
	}
}

// UserAgent identifies a program version and the Cobra command that makes a request.
func UserAgent(cmd *cobra.Command, version string) string {
	name := cmd.Root().Name()
	version = strings.Fields(version)[0]
	agent := name + "/" + version
	if cmd.HasParent() {
		agent += " (" + strings.TrimPrefix(cmd.CommandPath(), name+" ") + ")"
	}
	return agent
}

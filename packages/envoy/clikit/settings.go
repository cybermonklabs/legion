// Package clikit gives a Cobra program the command contract that Legion's Go commands share.
//
// A program builds a fresh Cobra tree, calls Program.Declare for each leaf with a Declaration
// (kind, help sections, output fields, exit codes, examples and marks), and calls Program.Run
// once. Run adds the help command (help, help PATH..., help environment|output|exit-codes, and
// help --json for the legion-cli-catalogue/v1 catalogue), completion for bash, zsh, fish and
// powershell, --version printing "<program> <version>", group commands that print help with no
// word and refuse any other word, and the usage refusal "<program> <path> was not called: N
// problems" on stderr. Program.Check, run by each program's tests, refuses a leaf that lacks a
// section its kind needs or whose path is not [namespace] entity verb with a verb from the list.
//
// Exit codes are Done (0), Failed (1) and BadUsage (2); a leaf declares its own in
// Declaration.ExitCodes. A command returns a Usage, Failure or UnknownOutcome error, and Run
// writes it as one problem on stderr and nothing on stdout: text, or with --json one RFC 9457
// object whose type is urn:legion:cli:problem: followed by the escaped code.
//
// AddOutputFlags adds --json and --fields. A field outside the declared schema is a usage error
// before the command runs. Output.Write passes JSON bytes through unchanged or projects the
// selected fields of an object or of each item of a list. CompleteRead bounds a completer to one
// GET with limit=20 and a 2 s deadline, and a failure gives no candidates.
//
// Code reads its environment only through Settings.Lookup. In a build with the testhooks tag, a
// lookup before argument parsing ends panics with the variable's name, and the end of parsing
// makes one stat of /dev/null/clikit-parsed, a path that cannot exist, as a marker in system call
// traces. UserAgent returns "product/version (command path)", without the program name in the
// path. The catalogue's contract_digest is the SHA-256 of the RFC 8785 form of every catalogue
// member except build. Its migration member is Program.Migration whole, in every view and as an
// empty list for a program with no table, so a reader of the catalogue sees which old forms the
// program refuses and the new forms it names. A flag named in Declaration.RefusedFlags exits 2
// before the command runs and names the command that takes it.
//
// Each leaf declares Declaration.Right, the right that it needs, or NoRight; Check refuses a leaf
// that declares neither and names it. Program.HeldRights reads the rights that the caller holds,
// with no request: help and completion call it after parsing ends, and only when a command
// declares a right. The root and group help, and completion, leave out each command whose right the
// caller does not hold, and the help ends with "N more commands need the rights R: PROGRAM help
// --all". help --all lists every command. When HeldRights answers that the rights cannot be known,
// the help lists every command; a nil HeldRights holds no right. A left-out command still runs when
// it is typed. help --json prints the same bytes for every caller and names the right of each
// command.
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

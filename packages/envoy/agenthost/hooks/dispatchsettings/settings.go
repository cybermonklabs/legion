// Package dispatchsettings decides, as the plugins' session settings do, whether a hook has a
// Dispatch, at which URL and with which credential: the envoy.json the host names, the Codex role
// receipts, DISPATCH_URL and DISPATCH_TOKEN, token commands and files, the broker and device login.
package dispatchsettings

import (
	"io"

	"github.com/sjawhar/envoy/agenthost/hooks/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

// Env is what the settings read of a hook's environment.
type Env struct {
	Lookup  func(string) (string, bool)
	Environ func() []string
}

// ConfigFile is the envoy.json a session reads: Path, or the Error that says why none could be chosen.
type ConfigFile struct {
	Path  string
	Error string
}

// CommandMode says whether a "!" token command may run in this process.
type CommandMode int

const (
	// RunCommands runs a token command that has not run yet.
	RunCommands CommandMode = iota
	// KeepCommands fails a token command that has not run yet in this process.
	KeepCommands
)

// Options are what a hook passes to Resolve. KeepCommands is the plugins' literal "kept": no token
// command runs and none in progress is joined; Commands is their function form, nil for "run".
type Options struct {
	Cwd          string
	Session      string
	Commands     func() CommandMode
	KeepCommands bool
	TokenFiles   bool
	Held         *kit.Held
	Stderr       io.Writer
}

// Broker marks a broker credential, and whether it trades this machine's device login.
type Broker struct {
	DeviceLogin bool
}

// Missing is what the settings found missing: a link to set Dispatch up, and the notice about an old
// user file.
type Missing struct {
	Link              *string
	OldUserFileNotice *string
}

// Settings is a session's Dispatch. When Enabled is false, exactly one of Error and Notice is set.
type Settings struct {
	Enabled    bool
	URL        string
	PublicURL  *string
	LinkNotice *string
	Broker     *Broker
	Error      *string
	Notice     *string
	Credential dispatchhttp.Credential
}

// Result is sessionDispatchSettings' result.
type Result struct {
	Dispatch Settings
	Warnings []string
	Missing  *Missing
}

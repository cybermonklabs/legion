// Package dispatchsettings decides, as the plugins' session settings do, whether a hook has a
// Dispatch, at which URL and with which credential: the envoy.json the host names, the Codex role
// receipts, DISPATCH_URL and DISPATCH_TOKEN, token commands and files, the broker and device login.
package dispatchsettings

import (
	"context"
	"io"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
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

// SessionConfigFile is sessionConfigFile(host, env).
func SessionConfigFile(host string, env Env) ConfigFile {
	return ConfigFile{Error: "the Dispatch settings are not ported yet"}
}

// HandedConfigFile is handedConfigFile(env): false when ENVOY_CONFIG_FILE is unset or empty.
func HandedConfigFile(env Env) (ConfigFile, bool) {
	return ConfigFile{}, false
}

// CommandMode says whether a "!" token command may run in this process.
type CommandMode int

const (
	// RunCommands runs a token command that has not run yet.
	RunCommands CommandMode = iota
	// KeepCommands fails a token command that has not run yet in this process.
	KeepCommands
)

// Options are what a hook passes to Resolve.
type Options struct {
	Cwd        string
	Session    string
	Commands   func() CommandMode
	TokenFiles bool
	Held       *hookkit.Held
	Stderr     io.Writer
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

// Resolve is sessionDispatchSettings(file, env, options).
func Resolve(ctx context.Context, file ConfigFile, env Env, options Options) Result {
	notice := "Dispatch is off: the Dispatch settings are not ported yet"
	return Result{Dispatch: Settings{Notice: &notice}}
}

// ResolveURL is sessionDispatchUrl(file, env, options): the Dispatch URL, with no credential built and
// no command run.
func ResolveURL(ctx context.Context, file ConfigFile, env Env, options Options) (string, bool) {
	return "", false
}

// CommandTimeout is commandTimeoutMs(env), the bound on one token command.
func CommandTimeout(env Env) time.Duration {
	return 10 * time.Second
}

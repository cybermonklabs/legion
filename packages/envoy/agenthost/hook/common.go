package hook

import (
	"errors"
	"path/filepath"
	"regexp"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

var sessionIDShape = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// SessionDirectory is Dispatch's state directory for one session: DISPATCH_STATE_DIR, else
// $XDG_STATE_HOME/dispatch, else $HOME/.local/state/dispatch, then sessions/<id>.
func (p *Process) SessionDirectory(id string) (string, error) {
	root := p.Env("DISPATCH_STATE_DIR")
	if root == "" {
		state := p.Env("XDG_STATE_HOME")
		if state == "" {
			state = filepath.Join(dispatchsettings.HomeDirectory(p.SettingsEnv()), ".local", "state")
		}
		root = filepath.Join(state, "dispatch")
	}
	if !sessionIDShape.MatchString(id) || id == "." || id == ".." {
		return "", errors.New("dispatch: the session id " + hookkit.QuoteJS(id) + ` is not 1-128 letters, digits, ".", "_" or "-"`)
	}
	return filepath.Join(root, "sessions", id), nil
}

// SettingsEnv is the process environment as the Dispatch settings read it.
func (p *Process) SettingsEnv() dispatchsettings.Env {
	return dispatchsettings.Env{Lookup: p.Lookup, Environ: p.Environ}
}

// Namer is an error that a crash names by its class, such as ZodError or TypeError.
type Namer interface{ Name() string }

// JSError is an error with a JavaScript class name.
type JSError struct {
	Class   string
	Message string
}

func (e *JSError) Error() string { return e.Message }

// Name is the error's class.
func (e *JSError) Name() string { return e.Class }

// Crash writes what a parity scenario keeps of Bun's report of an uncaught error, "<Name>: <message>"
// ("error: <message>" for a plain Error), and gives exit code 1.
func (r *Run) Crash(err error) int {
	var system *hookkit.ErrnoError
	if errors.As(err, &system) {
		r.Err(hookkit.MessageFor(err) + "\n" + system.CrashProperties())
		return 1
	}
	name := "error"
	var namer Namer
	if errors.As(err, &namer) {
		name = namer.Name()
	}
	r.Err(name + ": " + hookkit.MessageFor(err) + "\n")
	return 1
}

// ParseInput is JSON.parse of stdin; a failure is a SyntaxError.
func (r *Run) ParseInput() (any, error) {
	raw, err := r.ReadStdin()
	if err != nil {
		return nil, err
	}
	if _, err := hookkit.ParseJSON(raw); err != nil {
		return nil, &JSError{Class: "SyntaxError", Message: err.Error()}
	}
	return hookkit.DecodeJS(raw)
}

func trimBOM(raw []byte) []byte {
	if len(raw) >= 3 && raw[0] == 0xef && raw[1] == 0xbb && raw[2] == 0xbf {
		return raw[3:]
	}
	return raw
}

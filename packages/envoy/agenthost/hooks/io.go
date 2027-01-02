package hooks

import (
	"fmt"
	"io"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

// ConfiguredEnv is the variable name when it is set to more than white space.
func (p *Process) ConfiguredEnv(name string) (string, bool) {
	value, ok := p.Lookup(name)
	if !ok {
		return "", false
	}
	return kit.Configured(value)
}

// Out writes text to stdout with held secrets withheld.
func (r *Invocation) Out(text string) {
	r.keepFailure(io.WriteString(r.Held.Writer(r.Stdout), text))
}

// Outf formats to stdout with held secrets withheld.
func (r *Invocation) Outf(format string, args ...any) { r.Out(fmt.Sprintf(format, args...)) }

// OutRaw writes text to stdout as it is, for a write that the Bun hook made past its scrub (such as
// Bun.write(Bun.stdout, ...)).
func (r *Invocation) OutRaw(text string) {
	r.keepFailure(io.WriteString(r.Stdout, text))
}

func (r *Invocation) keepFailure(_ int, err error) {
	if err != nil && r.failed == nil {
		r.failed = kit.NodeError(err, "write", "", "")
	}
}

// StdoutFailure is the first failed write to stdout as a Node error ("EPIPE: broken pipe, write",
// "ENOSPC: no space left on device, write"), or nil. Bun reports such a failure of
// process.stdout.write as an uncaught error once the hook next waits; each duty reports it where its
// Bun hook does.
func (r *Invocation) StdoutFailure() error { return r.failed }

// ErrRaw writes text to stderr as it is, for a hook whose Bun process did not scrub its streams
// (codex-hook); such a hook scrubs error texts with Held.MessageFor.
func (r *Invocation) ErrRaw(text string) {
	_, _ = io.WriteString(r.Stderr, text)
}

// Err writes text to stderr with held secrets withheld.
func (r *Invocation) Err(text string) {
	_, _ = io.WriteString(r.Held.Writer(r.Stderr), text)
}

// Warnf writes one line "envoy: <text>" to stderr, as the plugins' hooks report a failure they
// carry on after.
func (r *Invocation) Warnf(format string, args ...any) {
	r.Err("envoy: " + fmt.Sprintf(format, args...) + "\n")
}

// ReadStdin reads the host's whole input once, without a leading byte order mark, as Bun's
// stdin text drops it.
func (r *Invocation) ReadStdin() ([]byte, error) {
	if r.stdin != nil {
		return r.stdin, nil
	}
	raw, err := io.ReadAll(r.Stdin)
	if err != nil {
		return nil, err
	}
	r.stdin = trimBOM(raw)
	return r.stdin, nil
}

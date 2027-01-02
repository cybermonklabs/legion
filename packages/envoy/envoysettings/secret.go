package envoysettings

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const commandBound = 10 * time.Second

// Bearer resolves the bearer the listener takes: it reads ENVOY_TOKEN_FILE's file or runs
// envoy.token's command under the caller's ctx. Each call that finds no kept bearer resolves on its
// own, so a read that blocks holds only its own caller, and the caller stops waiting when its ctx
// ends. A success is kept, and every later call of this Load answers it; a failure is not kept, so
// the next call resolves again. It is empty with no error when Envoy is off or no bearer is set.
func (s Settings) Bearer(ctx context.Context) (string, error) {
	if s.secrets == nil || !s.Enabled || s.BearerSource == "" {
		return "", nil
	}
	c := s.secrets
	c.mu.Lock()
	kept := c.kept
	c.mu.Unlock()
	if kept != nil {
		return *kept, nil
	}
	type resolved struct {
		bearer string
		err    error
	}
	done := make(chan resolved, 1)
	go func() {
		bearer, err := c.resolveBearer(ctx, s.BearerSource)
		done <- resolved{bearer, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return "", r.err
		}
		c.mu.Lock()
		c.kept = &r.bearer
		c.mu.Unlock()
		return r.bearer, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// CompletionBearer is the bearer a completer may carry: ENVOY_TOKEN, or a literal envoy.token of
// an enabled file when the listener URL keeps the file's origin. It reads no file and runs no
// command. ok is false when the bearer would need a file read or a command, or when it is not
// sendable; bearer is empty with ok true when no bearer is set.
func (s Settings) CompletionBearer() (bearer string, ok bool) {
	if s.secrets == nil || !s.Enabled || s.BearerSource == "" {
		return "", true
	}
	c := s.secrets
	switch s.BearerSource {
	case "ENVOY_TOKEN":
		return c.envToken, c.envToken != "" && !unsendable(c.envToken)
	case "ENVOY_TOKEN_FILE":
		return "", false
	}
	value := c.fileToken.value
	if c.namedOrigin != "" && c.namedOrigin != c.fileOrigin || strings.HasPrefix(value, "!") || value == "" || unsendable(value) {
		return "", false
	}
	return value, true
}

// CheckSeed checks envoy.natsSeed as the NATS reader would take it, running its command if it has
// one, and gives its kind ("none", "empty", "literal" or "command"). The seed itself is never
// returned.
func (s Settings) CheckSeed(ctx context.Context) (string, error) {
	if s.secrets == nil || s.SeedKind == "none" || s.SeedKind == "empty" {
		return s.SeedKind, nil
	}
	if _, err := s.secrets.fileSecret(ctx, s.secrets.seed); err != nil {
		return "", err
	}
	return s.SeedKind, nil
}

func (c *secrets) resolveBearer(ctx context.Context, source string) (string, error) {
	switch source {
	case "ENVOY_TOKEN_FILE":
		data, err := os.ReadFile(c.tokenFile)
		if err != nil {
			return "", &Error{Field: "ENVOY_TOKEN_FILE", Reason: "names a file that could not be read"}
		}
		value := trimJSWhitespace(string(data))
		switch {
		case unsendable(value):
			return "", &Error{Field: "ENVOY_TOKEN_FILE", Reason: "names a file that holds whitespace or a control character"}
		case value == "":
			return "", &Error{Field: "ENVOY_TOKEN_FILE", Reason: "names a file that is empty"}
		}
		return value, nil
	case "ENVOY_TOKEN":
		if unsendable(c.envToken) {
			return "", &Error{Field: "ENVOY_TOKEN", Reason: "holds whitespace or a control character"}
		}
		return c.envToken, nil
	default:
		if c.namedOrigin != "" && c.namedOrigin != c.fileOrigin {
			return "", &Error{Path: c.path, Field: "envoy.token", Reason: fmt.Sprintf("is for %s, but ENVOY_URL names %s: set ENVOY_TOKEN or ENVOY_TOKEN_FILE for it", c.fileOrigin, c.namedOrigin)}
		}
		value, err := c.fileSecret(ctx, c.fileToken)
		if err == nil && value == "" {
			err = &Error{Path: c.path, Field: "envoy.token", Reason: "must be a non-empty bearer token"}
		}
		return value, err
	}
}

func (c *secrets) fileSecret(ctx context.Context, v fileValue) (string, error) {
	command, isCommand := strings.CutPrefix(v.value, "!")
	if !isCommand {
		if unsendable(v.value) {
			return "", &Error{Path: c.path, Field: v.field, Reason: "holds whitespace or a control character"}
		}
		return v.value, nil
	}
	refuse := func(reason string) (string, error) {
		return "", &Error{Path: c.path, Field: v.field, Reason: "the command " + reason}
	}
	if strings.ContainsRune(command, 0) {
		return refuse("could not start: it holds a NUL character")
	}
	dir, err := filepath.Abs(filepath.Dir(c.path))
	if err != nil {
		return refuse("could not start: the file's directory could not be resolved")
	}
	out, err := os.CreateTemp("", "envoy-command-")
	if err != nil {
		return refuse("could not start: no temporary file")
	}
	defer func() { _ = os.Remove(out.Name()); _ = out.Close() }()
	bounded, cancel := context.WithTimeout(ctx, commandBound)
	defer cancel()
	cmd := exec.CommandContext(bounded, "/bin/sh", "-c", command)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, out, nil
	inGroup(cmd)
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.Is(bounded.Err(), context.DeadlineExceeded):
		return refuse(fmt.Sprintf("did not finish within %d s", int(commandBound/time.Second)))
	case errors.As(err, &exit):
		if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return refuse("exited with " + signalName(status.Signal()))
		}
		return refuse(fmt.Sprintf("exited with status %d", exit.ExitCode()))
	case err != nil:
		return refuse("could not start")
	}
	data, err := os.ReadFile(out.Name())
	if err != nil {
		return refuse("printed output that could not be read")
	}
	value := trimJSWhitespace(string(data))
	if bytes.IndexByte(data, 0) >= 0 || unsendable(value) {
		return refuse("printed more than one line, or whitespace inside its value")
	}
	if value == "" {
		return refuse("printed nothing")
	}
	return value, nil
}

func isJSWhitespace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func trimJSWhitespace(s string) string { return strings.TrimFunc(s, isJSWhitespace) }

func unsendable(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return isJSWhitespace(r) || r <= 0x1f || r >= 0x7f && r <= 0x9f })
}

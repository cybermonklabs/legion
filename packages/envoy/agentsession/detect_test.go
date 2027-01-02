package agentsession_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
)

type recordedLookup struct {
	mu    sync.Mutex
	env   map[string]string
	names []string
}

func (r *recordedLookup) lookup(name string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.names = append(r.names, name)
	v, ok := r.env[name]
	return v, ok
}

func (r *recordedLookup) read() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.names)
}

func TestTheCasesOfThePredicate(t *testing.T) {
	t.Parallel()
	required := map[string]bool{}
	for _, c := range agentsessiontest.Cases() {
		required[c.Required] = true
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			reads := &recordedLookup{env: c.Env}
			got := agentsession.Detect(reads.lookup, c.Ancestry())
			if got.Agent != c.WantAgent || got.Session != c.WantSession || got.UnknownIdentity != c.WantUnknownIdentity || got.Harness != c.WantHarness {
				t.Fatalf("Detect = agent %t, session %q, unknown identity %t, harness %q (reason %q); want agent %t, session %q, unknown identity %t, harness %q",
					got.Agent, got.Session, got.UnknownIdentity, got.Harness, got.Reason, c.WantAgent, c.WantSession, c.WantUnknownIdentity, c.WantHarness)
			}
			if got.ReplyAddress != c.WantSession {
				t.Errorf("ReplyAddress = %q, want the session %q, which names the reply without a socket", got.ReplyAddress, c.WantSession)
			}
			if got.Socket != "" || got.GoHarness {
				t.Errorf("Socket %q, GoHarness %t; want neither without the socket variables", got.Socket, got.GoHarness)
			}
			if (got.AncestryErr != nil) != (c.AncestryErr != nil && c.WantHarness == "") {
				t.Errorf("AncestryErr = %v; want an error exactly when the read failed before any harness (%v)", got.AncestryErr, c.AncestryErr)
			} else if got.AncestryErr != nil && !errors.Is(got.AncestryErr, c.AncestryErr) {
				t.Errorf("AncestryErr = %v; want the ancestry's own error %v", got.AncestryErr, c.AncestryErr)
			}
			if got.Reason == "" || strings.Contains(got.Reason, "\n") {
				t.Errorf("Reason = %q, want one line", got.Reason)
			}
			for _, part := range c.WantReason {
				if !strings.Contains(got.Reason, part) {
					t.Errorf("Reason = %q, want it to say %q", got.Reason, part)
				}
			}
			for name, value := range c.Env {
				if _, id := agentsession.SessionID(value); !id && len(value) > 3 && strings.Contains(got.Reason, value) {
					t.Errorf("Reason = %q shows the value of %s, which is not a session id", got.Reason, name)
				}
			}
			if read := reads.read(); slices.Contains(read, "AGENT_SECRETS_SESSION") {
				t.Errorf("Detect read AGENT_SECRETS_SESSION (reads %q); the predicate never reads it", read)
			}
		})
	}
	for _, name := range []string{"C1", "C2", "C3"} {
		if !required[name] {
			t.Errorf("no case holds the required case %s", name)
		}
	}
}

func TestASocketReadsNoSessionVariableAndNoAncestry(t *testing.T) {
	t.Parallel()
	env := map[string]string{"ENVOY_AGENT_SOCKET": agentsessiontest.Socket, "OMP_SESSION_ID": agentsessiontest.SessionA, "OMPCODE": "1"}
	reads := &recordedLookup{env: env}
	walked := false
	got := agentsession.Detect(reads.lookup, func() ([]agentsession.Process, error) {
		walked = true
		return agentsessiontest.UnderOhMyPi, nil
	})
	if !got.Agent || got.UnknownIdentity || got.Socket != agentsessiontest.Socket || got.Session != "" || got.ReplyAddress != "" || got.Harness != "" {
		t.Fatalf("Detect = %+v; want an agent with the socket, whose answer names the session, and no session until it answers", got)
	}
	if walked {
		t.Error("Detect read the ancestry with a socket set")
	}
	if read := reads.read(); !slices.Equal(slices.Sorted(slices.Values(read)), []string{"ENVOY_AGENT_SOCKET", "ENVOY_AGENT_SOCKET_KIND"}) {
		t.Errorf("Detect read %q with a socket set; want only ENVOY_AGENT_SOCKET and ENVOY_AGENT_SOCKET_KIND", read)
	}
	if !strings.Contains(got.Reason, "ENVOY_AGENT_SOCKET") {
		t.Errorf("Reason = %q, want it to name ENVOY_AGENT_SOCKET", got.Reason)
	}
}

func TestTheSocketCases(t *testing.T) {
	t.Parallel()
	for _, c := range agentsessiontest.SocketCases() {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			reads := &recordedLookup{env: c.Env}
			var asked []string
			read := c.Reader()
			got, err := agentsession.Resolve(t.Context(), reads.lookup, func() ([]agentsession.Process, error) {
				t.Error("Resolve read the ancestry with a socket set")
				return nil, nil
			}, func(ctx context.Context, socket string) (agentsession.SocketSession, error) {
				asked = append(asked, socket)
				return read(ctx, socket)
			})
			if !slices.Equal(asked, []string{agentsessiontest.Socket}) {
				t.Errorf("the reader was asked for %q, want the socket once", asked)
			}
			if c.WantErr != nil {
				var failed *agentsession.SocketSessionError
				if !errors.Is(err, c.WantErr) || !errors.As(err, &failed) || failed.Socket != agentsessiontest.Socket {
					t.Fatalf("Resolve error = %v, want a *SocketSessionError for %s that wraps %v", err, agentsessiontest.Socket, c.WantErr)
				}
				if got.Session != "" || got.ReplyAddress != "" {
					t.Errorf("a failed socket gave session %q and reply address %q; want none, and no variable in their place", got.Session, got.ReplyAddress)
				}
				if !strings.Contains(err.Error(), agentsessiontest.Socket) {
					t.Errorf("error %q does not name the socket", err)
				}
			} else if err != nil {
				t.Fatalf("Resolve error = %v, want none", err)
			}
			if !got.Agent || got.Session != c.WantSession || got.ReplyAddress != c.WantReplyAddress {
				t.Fatalf("Resolve = agent %t, session %q, reply address %q; want an agent, session %q, reply address %q",
					got.Agent, got.Session, got.ReplyAddress, c.WantSession, c.WantReplyAddress)
			}
			if read := reads.read(); slices.ContainsFunc(read, func(name string) bool { return !strings.HasPrefix(name, "ENVOY_AGENT_SOCKET") }) {
				t.Errorf("Resolve read %q with a socket set; want no session variable", read)
			}
		})
	}
}

func TestASocketWithNoReaderIsRefused(t *testing.T) {
	t.Parallel()
	c := agentsessiontest.SocketCases()[0]
	got, err := agentsession.Resolve(t.Context(), c.Lookup(), agentsessiontest.Case{Processes: agentsessiontest.UnderOhMyPi}.Ancestry(), nil)
	var failed *agentsession.SocketSessionError
	if !errors.Is(err, agentsession.ErrSocketSessionUnavailable) || !errors.As(err, &failed) || got.Session != "" {
		t.Fatalf("Resolve with no reader = %+v, %v; want ErrSocketSessionUnavailable in a *SocketSessionError and no session", got, err)
	}
}

func TestWithoutASocketResolveIsDetectAndReadsNoSocket(t *testing.T) {
	t.Parallel()
	for _, c := range agentsessiontest.Cases() {
		got, err := agentsession.Resolve(t.Context(), c.Lookup(), c.Ancestry(), func(context.Context, string) (agentsession.SocketSession, error) {
			t.Errorf("%s: Resolve asked the socket without a socket set", c.Name)
			return agentsession.SocketSession{}, nil
		})
		want := agentsession.Detect(c.Lookup(), c.Ancestry())
		if err != nil || got.Agent != want.Agent || got.Session != want.Session || got.UnknownIdentity != want.UnknownIdentity || got.ReplyAddress != want.ReplyAddress || got.Reason != want.Reason {
			t.Errorf("%s: Resolve = %+v, %v; want Detect's %+v", c.Name, got, err, want)
		}
		if got.Session != c.WantSession {
			t.Errorf("%s: Resolve session %q, want %q", c.Name, got.Session, c.WantSession)
		}
	}
}

func TestTheGoHarnessKind(t *testing.T) {
	t.Parallel()
	alone := map[string]string{"ENVOY_AGENT_SOCKET_KIND": "go-harness", "OMP_SESSION_ID": agentsessiontest.SessionA}
	got, err := agentsession.Resolve(t.Context(), agentsessiontest.Case{Env: alone}.Lookup(), agentsessiontest.Case{Processes: agentsessiontest.UnderOhMyPi}.Ancestry(), nil)
	if !errors.Is(err, agentsession.ErrGoHarnessWithoutSocket) || !got.GoHarness || got.Session != "" {
		t.Fatalf("the Go harness kind without a socket = %+v, %v; want ErrGoHarnessWithoutSocket and no session", got, err)
	}
	withSocket := map[string]string{"ENVOY_AGENT_SOCKET_KIND": "go-harness", "ENVOY_AGENT_SOCKET": agentsessiontest.Socket}
	got, err = agentsession.Resolve(t.Context(), agentsessiontest.Case{Env: withSocket}.Lookup(), nil,
		func(context.Context, string) (agentsession.SocketSession, error) {
			return agentsession.SocketSession{Session: agentsessiontest.SessionB}, nil
		})
	if err != nil || !got.GoHarness || got.Session != agentsessiontest.SessionB {
		t.Fatalf("the Go harness kind with a socket = %+v, %v; want GoHarness and the socket's session", got, err)
	}
	other := map[string]string{"ENVOY_AGENT_SOCKET_KIND": "terminal", "ENVOY_AGENT_SOCKET": agentsessiontest.Socket}
	if got := agentsession.Detect(agentsessiontest.Case{Env: other}.Lookup(), nil); got.GoHarness {
		t.Errorf("ENVOY_AGENT_SOCKET_KIND=terminal gave GoHarness")
	}
}

func TestWithSocketSessionNeedsASocket(t *testing.T) {
	t.Parallel()
	c := agentsessiontest.Cases()[2]
	d := agentsession.Detect(c.Lookup(), c.Ancestry())
	if _, err := d.WithSocketSession(agentsession.SocketSession{Session: agentsessiontest.SessionB}); !errors.Is(err, agentsession.ErrNoSocket) {
		t.Fatalf("WithSocketSession without a socket = %v, want ErrNoSocket", err)
	}
}

func TestCodexIsKnownByTheNamesOfItsNativeBinary(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		comm, exe string
		codex     bool
	}{
		{comm: "codex", codex: true},
		{exe: "/opt/codex/vendor/x86_64-unknown-linux-musl/bin/codex", codex: true},
		{exe: "/opt/codex/vendor/x86_64-pc-windows-msvc/bin/codex.exe", codex: true},
		{comm: "codex-x86_64-un", codex: true},
		{comm: "codex-aarch64-u", codex: true},
		{comm: "codex-x86_64-app", codex: true},
		{comm: "codex-aarch64-ap", codex: true},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-x86_64-unknown-linux-musl", codex: true},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-aarch64-unknown-linux-musl", codex: true},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-aarch64-unknown-linux-gnu", codex: true},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-x86_64-apple-darwin", codex: true},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-aarch64-apple-darwin", codex: true},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-x86_64-pc-windows-msvc.exe", codex: true},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-aarch64-pc-windows-msvc.exe", codex: true},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-x86_64-unknown-linux-musl (deleted)", codex: true},
		{comm: "codex-home"},
		{exe: "/usr/local/bin/codex-home"},
		{comm: "codex-"},
		{comm: "codex-x86_64-u"},
		{comm: "codex-code-mode"},
		{exe: "/opt/codex/vendor/x86_64-unknown-linux-musl/bin/codex-code-mode-host"},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-x86_64-un"},
		{exe: "/usr/lib/node_modules/@openai/codex/bin/codex-x86_64-unknown-linux-musl.old"},
		{comm: "codexx"},
	} {
		ancestry := agentsessiontest.Case{Processes: []agentsession.Process{{PID: 42, Comm: c.comm, Exe: c.exe}}}.Ancestry()
		got := agentsession.Detect(agentsessiontest.Case{Env: map[string]string{"CODEX_THREAD_ID": agentsessiontest.SessionB}}.Lookup(), ancestry)
		if want := map[bool]agentsession.Harness{true: agentsession.Codex}[c.codex]; got.Harness != want {
			t.Errorf("comm %q, executable %q: harness %q (reason %q), want %q", c.comm, c.exe, got.Harness, got.Reason, want)
		}
	}
}

func TestSessionID(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		agentsessiontest.SessionA:              agentsessiontest.SessionA,
		agentsessiontest.SessionAUpper:         agentsessiontest.SessionA,
		"5d0c3f8e-6A1b-4c2d-9e7f-0a1b2c3d4e5f": agentsessiontest.SessionA,
	} {
		if got, ok := agentsession.SessionID(in); !ok || got != want {
			t.Errorf("SessionID(%q) = %q, %t; want %q, true", in, got, ok, want)
		}
	}
	for _, in := range []string{
		"", "standalone", "image-check", "memory-experiment-job", "sess-request-123",
		" " + agentsessiontest.SessionA, agentsessiontest.SessionA + "\n", "5d0c3f8e6a1b4c2d9e7f0a1b2c3d4e5f",
		"5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5", "5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5f0", "5d0c3f8e-6a1b-4c2d-9e7f_0a1b2c3d4e5f",
		"5d0c3f8g-6a1b-4c2d-9e7f-0a1b2c3d4e5f", "{5d0c3f8e-6a1b-4c2d-9e7f-0a1b2c3d4e5f}",
	} {
		if got, ok := agentsession.SessionID(in); ok || got != "" {
			t.Errorf("SessionID(%q) = %q, %t; want no session id", in, got, ok)
		}
	}
}

func TestVariablesAreTheVariablesThePredicateReads(t *testing.T) {
	t.Parallel()
	read := map[string]bool{}
	for _, c := range agentsessiontest.Cases() {
		reads := &recordedLookup{env: c.Env}
		agentsession.Detect(reads.lookup, c.Ancestry())
		for _, name := range reads.read() {
			read[name] = true
		}
	}
	variables := agentsession.Variables()
	for name := range read {
		if !slices.Contains(variables, name) {
			t.Errorf("Detect read %s, which Variables %q does not name", name, variables)
		}
	}
	for _, name := range variables {
		if !read[name] {
			t.Errorf("Variables names %s, which Detect read in none of the cases", name)
		}
	}
}

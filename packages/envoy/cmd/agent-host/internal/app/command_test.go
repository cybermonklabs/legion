package app

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
)

func TestAgentHostCommand(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		wantCall  string
		wantOut   string
		wantError string
	}{
		{name: "serve auto", args: []string{"serve"}, wantCall: "serve:omp"},
		{name: "serve explicit", args: []string{"serve", "--host", "codex"}, wantCall: "serve:codex"},
		{name: "serve invalid", args: []string{"serve", "--host", "other"}, wantError: "--host must be omp, claude, or codex"},
		{name: "serve blank", args: []string{"serve", "--host="}, wantError: "--host must be omp, claude, or codex"},
		{name: "hook", args: []string{"hook", "session-title", "--host", "claude"}, wantCall: "hook:claude:session-title"},
		{name: "detached answers refresh", args: []string{"hook", "session-hook", "answers-refresh", "session-1", "/dir with spaces", "--host", "codex"}, wantCall: "hook:codex:session-hook:answers-refresh:session-1:/dir with spaces"},
		{name: "hook host required", args: []string{"hook", "session-title"}, wantError: "--host must be claude or codex"},
		{name: "hook host invalid", args: []string{"hook", "session-title", "--host", "omp"}, wantError: "--host must be claude or codex"},
		{name: "hook missing name", args: []string{"hook", "--host", "codex"}, wantError: "Name one hook"},
		{name: "hook help", args: []string{"hook", "--help"}, wantOut: "agent-host hook <name>"},
		{name: "version", args: []string{"version"}, wantOut: "agent-host 1.2.3\n"},
		{name: "version option", args: []string{"--version"}, wantOut: "agent-host 1.2.3\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			call := ""
			program := newProgram("1.2.3", Streams{Out: bufferStream{&stdout}, Err: &stderr}, commands{
				detectHost: func() agentsession.Harness { return agentsession.OhMyPi },
				serve: func(_ context.Context, host agentsession.Harness) error {
					call = "serve:" + string(host)
					return nil
				},
				hook: func(_ context.Context, args []string, host agentsession.Harness) error {
					call = "hook:" + string(host) + ":" + strings.Join(args, ":")
					return nil
				},
			})
			exit := program.Run(context.Background(), tc.args)
			wantExit := 0
			if tc.wantError != "" {
				wantExit = 2
			}
			if exit != wantExit || call != tc.wantCall {
				t.Fatalf("exit = %d, called %q, want %d and %q (stderr %q)", exit, call, wantExit, tc.wantCall, &stderr)
			}
			if tc.wantError == "" && stderr.Len() != 0 || !strings.Contains(stderr.String(), tc.wantError) {
				t.Fatalf("stderr = %q, want %q", &stderr, tc.wantError)
			}
			if tc.wantOut == "" && stdout.Len() != 0 || !strings.Contains(stdout.String(), tc.wantOut) {
				t.Fatalf("stdout = %q, want %q", &stdout, tc.wantOut)
			}
		})
	}
}

type bufferStream struct{ *bytes.Buffer }

func (bufferStream) Close() error { return nil }

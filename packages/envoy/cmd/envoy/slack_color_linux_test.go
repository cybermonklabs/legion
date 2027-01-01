package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

// TestSlackMessageSendColorsItsFieldsOnATerminalUnlessNOCOLORHoldsAValue is spec check
// c-contract-output part (15) for the one colored output of the three leaves: slack message send
// --fields with two names, on a terminal. A NO_COLOR that is set and empty leaves the color, and
// one that holds a value removes it. The values are the fake Slack's.
func TestSlackMessageSendColorsItsFieldsOnATerminalUnlessNOCOLORHoldsAValue(t *testing.T) {
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Fatalf("UNKNOWN: no pseudo-terminal device (%v), so no call runs on a terminal", err)
	}
	envoy := cmdtest.Build(t, "envoy")
	body := filepath.Join(t.TempDir(), "body.txt")
	if err := os.WriteFile(body, []byte("Filed as ACME-12."), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		env   []string
		color bool
	}{
		{"NO_COLOR unset", nil, true},
		{"NO_COLOR set and empty", []string{"NO_COLOR="}, true},
		{"NO_COLOR=1", []string{"NO_COLOR=1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slack := slackposttest.NewSlack(t, slackposttest.Fixed(slackposttest.Posted()), nil)
			broker := slackposttest.NewBroker(t)
			cmd := exec.Command(envoy, "slack", "message", "send", "--channel", "C00000000", "--message-file", body, "--fields", "ts,channel")
			cmd.Env = append(broker.Env("granted", slack.URL), "HOME="+t.TempDir(), "TMPDIR="+t.TempDir(), "SLACK_POST_SECRET_NAME="+slackposttest.SecretName)
			cmd.Env = append(cmd.Env, tc.env...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			master, terminal := openTerminal(t)
			cmd.Stdout = terminal
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			terminal.Close()
			out, _ := io.ReadAll(master)
			if err := cmd.Wait(); err != nil {
				t.Fatalf("slack message send: %v, stderr %q", err, stderr.String())
			}
			stdout := strings.ReplaceAll(string(out), "\r\n", "\n")
			if len(slack.Calls()) != 1 || !strings.Contains(stdout, "1700000000.000200") || !strings.Contains(stdout, "C00000000") {
				t.Fatalf("Slack got %d posts and stdout is %q; want one post, and its ts and channel on stdout", len(slack.Calls()), stdout)
			}
			if colored := strings.Contains(stdout, "\x1b["); colored != tc.color {
				t.Errorf("stdout %q holds color: %t; want %t", stdout, colored, tc.color)
			}
		})
	}
}

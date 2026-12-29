package main

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
)

func TestADenialForAnUnnamedProjectSaysHowToNameIt(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)
	for _, args := range [][]string{
		{"request", "PROJECT_DENIED"},
		{"PROJECT_DENIED", "--", "sh", "-c", "echo ran-the-child"},
	} {
		stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir, nil, args...)
		if exit != exitDenied || !strings.Contains(stderr, projectNotNamedHint+"\n") || strings.Contains(stdout, "ran-the-child") {
			t.Errorf("%q = exit %d stdout %q stderr %q; want exit %d and the line %q", args, exit, stdout, stderr, exitDenied, projectNotNamedHint)
		}
	}
	for _, args := range [][]string{{"request", "DETAIL_DENIED"}, {"request", "DENY_ME"}} {
		_, stderr, _ := runAgentSecrets(t, binary, broker.URL, keyDir, nil, args...)
		if strings.Contains(stderr, cipherclient.ProjectsVar) {
			t.Errorf("%q printed the project line for a denial of another reason: %q", args, stderr)
		}
	}
}

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

func TestLegionGhRefusesAWatchAndNamesTheEnvoyEventThatEndsIt(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf '<%s>\\n' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
		"PATH":              ghWrapperDir(t) + ":" + os.Getenv("PATH"),
	}
	const runTopic, checksTopic = "notifications.github.<owner>.<repo>.workflow.<file>.completed", "notifications.github.<owner>.<repo>.pr.<n>.checks"
	for _, tc := range []struct {
		name  string
		args  []string
		topic string
	}{
		{"run watch", []string{"run", "watch", "42", "-R", "acme/widgets"}, runTopic},
		{"run watch at a slow interval", []string{"-R", "acme/widgets", "run", "watch", "42", "--interval", "120"}, runTopic},
		{"pr checks --watch", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch"}, checksTopic},
		{"pr checks --watch=true", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch=true", "-i", "5"}, checksTopic},
		{"pr checks --watch whose repository cannot be resolved", []string{"pr", "checks", "https://github.com/sjawhar/legion/pull/1", "-R", "acme/widgets", "--watch"}, checksTopic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := legionGh(t, env, tc.args...)
			if code != 2 || stdout != "" {
				t.Errorf("legion gh %q = exit %d, stdout %q; want exit 2 and no run of gh", tc.args, code, stdout)
			}
			if !strings.Contains(stderr, tc.topic) || !strings.Contains(stderr, "so it sends nothing") {
				t.Errorf("legion gh %q's refusal = %q; want it to name the Envoy topic %s", tc.args, stderr, tc.topic)
			}
		})
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"pr checks read once", []string{"pr", "checks", "1", "-R", "acme/widgets"}, "<pr>\n<checks>\n<1>\n<-R>\n<acme/widgets>\n"},
		{"pr checks --watch=false", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch=false"}, "<pr>\n<checks>\n<1>\n<-R>\n<acme/widgets>\n<--watch=false>\n"},
		{"pr checks --watch --web", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch", "--web"}, "<pr>\n<checks>\n<1>\n<-R>\n<acme/widgets>\n<--watch>\n<--web>\n"},
		{"run view", []string{"run", "view", "42", "-R", "acme/widgets", "--json", "jobs"}, "<run>\n<view>\n<42>\n<-R>\n<acme/widgets>\n<--json>\n<jobs>\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := legionGh(t, env, tc.args...)
			if code != 0 || stdout != tc.want || stderr != "" {
				t.Errorf("legion gh %q = exit %d, argv %q, stderr %q; want exit 0, argv %q and nothing on stderr", tc.args, code, stdout, stderr, tc.want)
			}
		})
	}
}

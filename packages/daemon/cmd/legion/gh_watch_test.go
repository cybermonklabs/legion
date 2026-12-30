package main

import (
	"strings"
	"testing"
)

func TestLegionGhRefusesAWatchAndNamesTheEnvoyEventThatEndsIt(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, "")
	const runTopic, checksTopic = "notifications.github.<owner>.<repo>.workflow.<file>.completed", "notifications.github.<owner>.<repo>.pr.<n>.checks"
	for _, tc := range []struct {
		name  string
		args  []string
		topic string
	}{
		{"run watch", []string{"run", "watch", "5", "-R", "acme/widgets"}, runTopic},
		{"run watch at a slow interval", []string{"-R", "acme/widgets", "run", "watch", "42", "--interval", "120"}, runTopic},
		{"pr checks --watch", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch", "-i", "5", "--fail-fast"}, checksTopic},
		{"pr checks --watch=true", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch=true"}, checksTopic},
		{"pr checks --watch whose repository cannot be resolved", []string{"pr", "checks", "https://github.com/sjawhar/legion/pull/1", "-R", "acme/widgets", "--watch"}, checksTopic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, ghCheckAt(t, ghCheckPasses), "", tc.args...)
			if got.code != 2 || got.gh != "" || got.checked != "" {
				t.Errorf("legion gh %q = exit %d, gh %q, check %q; want exit 2 before the leak guard or gh runs", tc.args, got.code, got.gh, got.checked)
			}
			if !strings.Contains(got.stderr, tc.topic) || !strings.Contains(got.stderr, "so it sends nothing") {
				t.Errorf("legion gh %q's refusal = %q; want it to name the Envoy topic %s", tc.args, got.stderr, tc.topic)
			}
		})
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"pr checks read once", []string{"pr", "checks", "1", "-R", "acme/widgets"}},
		{"pr checks --watch=false", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch=false"}},
		{"pr checks --watch --web", []string{"pr", "checks", "1", "-R", "acme/widgets", "--watch", "--web"}},
		{"run view", []string{"run", "view", "42", "-R", "acme/widgets", "--json", "jobs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := run(t, ghCheckAt(t, ghCheckPasses), "", tc.args...)
			if got.code != 7 || strings.Count(got.gh, "gh "+strings.Join(tc.args, " ")+"\n") != 1 || got.checked == "" {
				t.Errorf("legion gh %q = exit %d, gh %q, check %q, stderr %q; want the guard's check, then gh run once as written and its own exit 7", tc.args, got.code, got.gh, got.checked, got.stderr)
			}
		})
	}
}

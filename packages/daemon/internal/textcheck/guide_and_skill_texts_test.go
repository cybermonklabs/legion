package textcheck

import (
	"strings"
	"testing"
)

// The operator texts say what the runtime does. A role's bundle, its Secret, holds at most one token
// per owner its App is installed on, and an issue pod projects only the directories every role of
// the pod holds (runtime/sandbox's ghDirsShared), so the reach of the whole bundle is said of the
// Secret and not of a role in an issue pod. The worker image carries Claude Code's pin and the
// claude-envoy plugin, never Claude Code, which a pod installs at each launch of a Claude role
// (runtime/sandbox's claudeCodeBlock). And an issue runs in one pod: a role that dies is started
// again inside it as its next generation, through its launcher, after any earlier generation of it
// is stopped (runtime/sandbox's relaunch and Suspend), and no pod is named for a role.
func TestTheOperatorTextsSayWhereARoleWritesWhatTheImageCarriesAndWhereARoleRelaunches(t *testing.T) {
	for _, text := range []struct {
		path       string
		want, gone []string
	}{
		{
			path: "docs/kubernetes.md",
			want: []string{
				"A role's Secret therefore holds tokens to push to, open a pull request in and review a pull request of every repository its App reaches on an owner whose directory the bundle holds, as far as that owner's installation grants: a token is read-only where it grants reads alone, and an owner the bundle leaves out is minted no new token, so any token it held expires within the hour.",
				"In an issue pod a role sees only the directories every role of the pod holds, as the projection below says.",
			},
			gone: []string{
				"A role therefore pushes to, opens a pull request in and reviews a pull request of every repository its App reaches",
				"legion-<issue>-<role>-g<n+1>",
				"then deletes the per-pod Secret",
				"the previous generation's pod is deleted",
				"A phase worker or architect pod that dies mid-task",
			},
		},
		{
			path: "docs/site/src/content/docs/legion/concepts.md",
			want: []string{"The role's whole bundle reaches every repository its App reaches, whichever owner holds it, but none of an owner whose directory is left out once any token it held has expired, and writes in each as far as that owner's installation grants: a token is read-only where it grants reads alone."},
			gone: []string{"so a role writes in every repository its App reaches"},
		},
		{
			path: "deploy/kubernetes/daemon/legion.yaml.example",
			want: []string{"In a pod, as in this file, the worker image carries the claude-envoy plugin and Claude Code's pin, not Claude Code. Each launch there installs the pinned release. Under runtime: tmux it needs LEGION_CLAUDE_PLUGIN_DIR (and LEGION_CLAUDE_PATH, LEGION_BUN_PATH, else PATH) in the daemon's environment."},
			gone: []string{"which carries Claude Code and the claude-envoy plugin"},
		},
	} {
		prose := proseOf(shippedText(t, text.path))
		for _, phrase := range text.want {
			if !strings.Contains(prose, phrase) {
				t.Errorf("%s omits %q", text.path, phrase)
			}
		}
		for _, phrase := range text.gone {
			if strings.Contains(prose, phrase) {
				t.Errorf("%s still says %q", text.path, phrase)
			}
		}
	}
}

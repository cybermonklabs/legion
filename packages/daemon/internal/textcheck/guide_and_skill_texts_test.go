package textcheck

import (
	"io/fs"
	"os"
	"strings"
	"testing"
)

// The operator texts say what the runtime does. A role's bundle, its Secret, holds at most one
// token for each owner its App is installed on, cut to that owner's installation grant, and an
// issue pod projects only the directories every role of the pod holds (runtime/sandbox's
// ghDirsShared), so the reach of the whole bundle is said of the Secret and not of a role in an
// issue pod. The worker image carries Claude Code's pin and the
// claude-envoy plugin, never Claude Code, which a pod installs at each launch of a Claude role
// (runtime/sandbox's claudeCodeBlock). And an issue runs in one pod: a role that dies is started
// again inside it as its next generation, through its launcher, after any earlier generation of it
// is stopped (runtime/sandbox's relaunch and Suspend), and no pod is named for a role. A role's
// stop deletes no pod: it sends a stop frame to the role's launcher or nothing (Suspend), a role's
// connection to the worker stream is its own (supervise's StreamClosed), and the issue pod's one
// container is `roles` (runtime.IssuePodContainer), whose PID 1 is the launcher of every role.
func TestTheOperatorTextsSayWhereARoleWritesWhatTheImageCarriesAndWhereARoleRelaunches(t *testing.T) {
	guideProse := kubernetesGuideProse(t)
	for _, text := range []struct {
		path       string
		want, gone []string
	}{
		{
			path: "docs/kubernetes/anatomy-of-a-sandbox-pod.md",
			want: []string{
				"A role's Secret therefore holds tokens to push to, open a pull request in and review a pull request of every repository its App reaches on an owner whose directory the bundle holds, as far as that owner's installation grants",
				"In an issue pod a role sees only the directories every role of the pod holds, as the projection below says.",
			},
			gone: []string{
				"A role therefore pushes to, opens a pull request in and reviews a pull request of every repository its App reaches",
			},
		},
		{
			path: "docs/kubernetes/liveness-rules.md",
			want: []string{
				"A graceful stop of a role sends that role's launcher a stop frame for the recorded generation, with the runtime's stop grace",
				"It ends that role's process alone: the issue's other roles run on in the pod, which stays.",
				"Two generations of a role never run side by side",
				"The relaunch starts only that role, through its launcher in the issue's one pod",
				"the role's stop that follows sends that pod nothing and deletes nothing",
				"when the role's connection to the worker stream closes",
				"a role whose process keeps dying before its `/worker/ready`",
				"crictl ps -q --name roles",
				"That pid is the container's PID 1, the pod's launcher, so its death ends every role of the issue",
			},
			gone: []string{
				"legion-<issue>-<role>-g<n+1>",
				"then deletes the per-pod Secret",
				"the previous generation's pod is deleted",
				"A phase worker or architect pod that dies mid-task",
				"the stop that follows refuses to delete it",
				"retires it and its stop deletes the pod",
				"when the pod's worker stream closes",
				"a pod that keeps dying",
				"whose pod dies while idle",
				"crictl ps -q --name worker",
			},
		},
		{
			path: "docs/site/src/content/docs/legion/concepts.md",
			want: []string{
				"The role's whole bundle reaches every repository its App reaches, whichever owner holds it",
				"and a worker in an issue pod sees only the owners both role Apps are installed on",
			},
			gone: []string{"so a role writes in every repository its App reaches", "Every worker holds a gh bundle of its role's GitHub App", "No directory holds a read-only token"},
		},
		{
			path: "deploy/kubernetes/daemon/legion.yaml.example",
			want: []string{"In a pod, as in this file, the worker image carries the claude-envoy plugin and Claude Code's pin, not Claude Code. Each launch there installs the pinned release. Under runtime: tmux it needs LEGION_CLAUDE_PLUGIN_DIR (and LEGION_CLAUDE_PATH, LEGION_BUN_PATH, else PATH) in the daemon's environment."},
			gone: []string{"which carries Claude Code and the claude-envoy plugin"},
		},
	} {
		prose, guidePage := guideProse[text.path]
		if !guidePage {
			prose = onOneLine(shippedText(t, text.path), true)
		}
		for _, phrase := range text.want {
			if !strings.Contains(prose, phrase) {
				t.Errorf("%s omits %q", text.path, phrase)
			}
		}
		for _, phrase := range text.gone {
			if !guidePage {
				if strings.Contains(prose, phrase) {
					t.Errorf("%s still says %q", text.path, phrase)
				}
				continue
			}
			for name, prose := range guideProse {
				if strings.Contains(prose, phrase) {
					t.Errorf("%s still says %q", name, phrase)
				}
			}
		}
	}
}

// kubernetesGuideProse reads the index and every leaf once for one test. Positive phrases stay
// on their canonical page; phrases removed from the guide must be absent from every page.
func kubernetesGuideProse(t *testing.T) map[string]string {
	t.Helper()
	const kubernetesIndex = "docs/kubernetes.md"
	pages := map[string]string{kubernetesIndex: onOneLine(shippedText(t, kubernetesIndex), true)}
	err := fs.WalkDir(os.DirFS("../../../.."), "docs/kubernetes", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(name, ".md") {
			pages[name] = onOneLine(shippedText(t, name), true)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read Kubernetes guide pages: %v", err)
	}
	if len(pages) == 1 {
		t.Fatal("docs/kubernetes has no Markdown guides")
	}
	return pages
}

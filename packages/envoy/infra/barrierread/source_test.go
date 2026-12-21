package barrierread

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/routes"
)

// recordingKubectl is a kubectl that appends each command line it is given to calls, answers the
// context reads Cluster makes from config.json (a context with no CA), and answers `get <kind>
// <name>` from objects/<namespace>/<kind>/<name>, or nothing with --ignore-not-found when there is
// none, and `get <kind> --selector ...` from objects/<namespace>/<kind>/list. Any other command,
// a write among them, is logged and fails.
const recordingKubectl = `#!/bin/sh
dir="$FAKE_KUBECTL_DIR"
printf '%s\n' "$*" >> "$dir/calls"
case "$*" in
*" config view --minify --output json") exec cat "$dir/config.json" ;;
*" config view --minify --flatten "*) exit 0 ;;
esac
namespace= kind= name= ignore= verb=
while [ "$#" -gt 0 ]; do
  case "$1" in
  --context|--output|--selector) shift ;;
  --namespace) namespace=$2; shift ;;
  --ignore-not-found) ignore=1 ;;
  *) if [ -z "$verb" ]; then verb=$1; elif [ -z "$kind" ]; then kind=$1; else name=$1; fi ;;
  esac
  shift
done
[ "$verb" = get ] || { echo "error: the fake kubectl answers get alone, not $verb" >&2; exit 3; }
file="$dir/objects/$namespace/$kind/${name:-list}"
[ -f "$file" ] && exec cat "$file"
[ -n "$ignore" ] && exit 0
echo "Error from server (NotFound): $kind \"$name\" not found" >&2
exit 1
`

// writeObjects writes s's objects where recordingKubectl answers them from.
func writeObjects(t *testing.T, dir string, s *stack) {
	t.Helper()
	lists := map[string][]map[string]any{}
	for _, item := range s.cluster.items {
		namespace, _ := lookup(item, "metadata", "namespace").(string)
		name, _ := lookup(item, "metadata", "name").(string)
		kindDir := filepath.Join(dir, "objects", namespace, kindOf(item))
		require.NoError(t, os.MkdirAll(kindDir, 0o700))
		body, err := json.Marshal(item)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(kindDir, name), body, 0o600))
		lists[kindDir] = append(lists[kindDir], item)
	}
	for kindDir, items := range lists {
		body, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": items})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(kindDir, "list"), body, 0o600))
	}
}

// The kinds the Source gets, and the verbs that write an object, none of which a read may run.
var (
	sourceKinds = []string{"configmap", "statefulset", "controllerrevision", "pod", "deployment", "replicaset"}
	writeVerbs  = []string{"rollout", "apply", "patch", "annotate", "label", "delete", "scale", "create", "replace", "edit", "set"}
)

// Both reads, through the production Source on routes.OpenKubectlJSON, run kubectl only to read: on
// a barrier read that passes, one that refuses the pod condition, whose remedy is a rollout
// restart of the hub's pods, a step read that passes and one that refuses, every command kubectl
// is given is the context read Cluster makes or a get of a kind the Source names, and none writes.
// A run whose kubectl logged nothing proves nothing, and fails as unknown.
func TestTheReadsMakeNoKubernetesWrite(t *testing.T) {
	for _, row := range []struct {
		name    string
		edit    func(*stack)
		read    func(context.Context, Source, Release, Inputs) (Result, error)
		refusal *Refusal
	}{
		{"barrier-read-pass", func(*stack) {}, Read, nil},
		{"barrier-read-pod-refusal", func(s *stack) {
			set(s.object("pod", "example-nats-1"), olderRev, "metadata", "labels", "controller-revision-hash")
		}, Read, &Refusal{Rule: RuleHubPodOfOtherRevision, Pods: []string{"example-nats-1"}, Object: olderRev, Remedy: RemedyRestartHubPods}},
		{"step-read-pass", func(*stack) {}, StepRead, nil},
		{"step-read-refusal", func(s *stack) { s.rel.compares[floor+"..."+renderCommit] = Behind }, StepRead,
			&Refusal{Rule: RuleRenderReleaseBeforeFloor, Object: renderTag, Commits: []string{renderCommit}, Compared: Behind}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := releaseStack(t)
			row.edit(s)
			dir := t.TempDir()
			t.Setenv("FAKE_KUBECTL_DIR", dir)
			writeObjects(t, dir, s)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"),
				[]byte(`{"current-context":"example-context","clusters":[{"name":"example","cluster":{"server":"https://example-context.example.invalid"}}]}`), 0o600))
			kubectl := filepath.Join(dir, "kubectl")
			require.NoError(t, os.WriteFile(kubectl, []byte(recordingKubectl), 0o700))

			src, err := OpenKubectl(context.Background(), routes.Target{Namespace: s.in.Namespace, StatefulSet: s.in.HubStatefulSet, Kubectl: kubectl, Context: "example-context"})
			require.NoError(t, err)
			result, err := row.read(context.Background(), src, s.rel, s.in)
			if row.refusal == nil {
				requirePassed(t, result, err)
			} else {
				requireRefused(t, result, err, *row.refusal)
			}

			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil || len(strings.TrimSpace(string(calls))) == 0 {
				t.Fatalf("UNKNOWN: kubectl logged no command, so the run shows nothing of what the reads run (%v)", err)
			}
			for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
				words := strings.Fields(line)
				for _, verb := range writeVerbs {
					require.NotContains(t, words, verb, "a read ran kubectl %s", line)
				}
				if strings.HasSuffix(line, " config view --minify --output json") || strings.Contains(line, " config view --minify --flatten ") {
					continue
				}
				get := slices.Index(words, "get")
				require.True(t, get > 0 && get+1 < len(words) && slices.Contains(sourceKinds, words[get+1]) && strings.HasSuffix(line, " --output json"),
					"kubectl %s is no read the Source names", line)
			}
		})
	}
}

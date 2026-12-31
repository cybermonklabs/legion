//go:build hubkind

package gcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optrefresh"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/natslayout"
)

const lateServer = 2

type look struct {
	Pod, Revision, Container string
	Restarts                 int32
	Ready                    bool
	Mounted, Runs            string
	Refusals                 int
}

type partitionCase struct {
	name           string
	earlier, later func() *gcp.ClusteredNatsHubArgs
	runs           func(i int) string
	sameConfigMap  bool
}

func pulumiUp() []int {
	var found []int
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		text, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		argv := strings.Split(string(text), "\x00")
		if filepath.Base(argv[0]) == "pulumi" && strings.Contains(strings.Join(argv, " "), " up ") {
			pid, _ := strconv.Atoi(filepath.Base(dir))
			found = append(found, pid)
		}
	}
	return found
}

func asJSON(value any) string {
	text, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(text)
}

func (h *kindHub) signIn(t *testing.T, i int, user nkeys.KeyPair) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), kindAttempt)
	defer cancel()
	forward := exec.CommandContext(ctx, "kubectl", "--kubeconfig", h.kubeconfig, "--namespace", h.namespace,
		"port-forward", "--address", "127.0.0.1", fmt.Sprintf("pod/%s-%d", kindHubName, i), ":4222")
	var said bytes.Buffer
	forward.Stderr = &said
	output, err := forward.StdoutPipe()
	if err != nil {
		return err.Error()
	}
	if err := forward.Start(); err != nil {
		return err.Error()
	}
	defer func() { cancel(); _ = forward.Wait() }()
	var port int
	if _, err := fmt.Fscanf(output, "Forwarding from 127.0.0.1:%d", &port); err != nil {
		return "no forward: " + said.String()
	}
	public, err := user.PublicKey()
	if err != nil {
		return err.Error()
	}
	conn, err := natsgo.Connect(fmt.Sprintf("nats://127.0.0.1:%d", port), natsgo.Nkey(public, user.Sign), natsgo.Timeout(8*time.Second), natsgo.NoReconnect())
	if err != nil {
		return "refused: " + err.Error()
	}
	conn.Close()
	return "admitted"
}

func TestScratchWayBackWithAPartition(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	scratchAwait = true
	h := newKindHub(t, kindNamespace)
	began := time.Now()
	say := func(format string, args ...any) {
		t.Logf("SCRATCH %4ds "+format, append([]any{int(time.Since(began).Seconds())}, args...)...)
	}
	more, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := more.PublicKey()
	require.NoError(t, err)

	up := func(what string, args *gcp.ClusteredNatsHubArgs) error {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
		defer cancel()
		h.hubStack.args = args
		from := time.Now()
		result, err := h.stack.Up(ctx, optup.Parallel(4))
		changes := "none reported"
		if result.Summary.ResourceChanges != nil {
			changes = asJSON(*result.Summary.ResourceChanges)
		}
		say("%s: error %v after %s, changes %s", what, err != nil, time.Since(from).Round(time.Second), changes)
		if err != nil {
			for _, line := range strings.Split(err.Error(), "\n") {
				if strings.Contains(line, "error:") || strings.Contains(line, "ancell") {
					say("    %s", strings.TrimSpace(line))
				}
			}
			return err
		}
		for _, line := range strings.Split(result.StdOut, "\n") {
			if strings.Contains(line, "StatefulSet") || strings.Contains(line, "ConfigMap") {
				say("    %s", strings.TrimSpace(line))
			}
		}
		return nil
	}
	hub := func() *appsv1.StatefulSet {
		hub, err := h.client.AppsV1().StatefulSets(h.namespace).Get(t.Context(), kindHubName, metav1.GetOptions{})
		require.NoError(t, err)
		return hub
	}
	eventually := func(what string, limit time.Duration, done func() bool) bool {
		from := time.Now()
		for !done() {
			if time.Since(from) > limit {
				say("NOT SEEN in %s: %s", limit, what)
				return false
			}
			time.Sleep(time.Second)
		}
		say("seen after %s: %s", time.Since(from).Round(time.Second), what)
		return true
	}

	for _, c := range []partitionCase{
		{
			name: "one ConfigMap of one name, and the new file has a user fewer", sameConfigMap: true,
			earlier: func() *gcp.ClusteredNatsHubArgs {
				args := flatHub("example.a")
				args.Users = append(args.Users, gcp.NATSUserArgs{Name: "example-more", NKey: public, Permissions: &gcp.PermissionsArgs{
					Publish: nats.RulesArgs{Allow: []string{"example-more.>"}}, Subscribe: nats.RulesArgs{Allow: []string{"_INBOX.>"}},
				}})
				return h.args(args)
			},
			later: func() *gcp.ClusteredNatsHubArgs { return h.args(flatHub("example.a")) },
			runs: func(i int) string {
				switch answer := h.signIn(t, i, more); {
				case answer == "admitted":
					return "earlier"
				case strings.HasPrefix(answer, "refused: nats: Authorization") || strings.HasPrefix(answer, "refused: nats: authorization") || strings.Contains(answer, "imeout"):
					return "new"
				default:
					return answer
				}
			},
		},
		{
			name:    "from a hub without accounts to a file with accounts",
			earlier: func() *gcp.ClusteredNatsHubArgs { return h.args(flatHub("example.a")) },
			later:   func() *gcp.ClusteredNatsHubArgs { return h.args(accountsHub("example.a")) },
		},
		{
			name:    "from one file with accounts to another",
			earlier: func() *gcp.ClusteredNatsHubArgs { return h.args(accountsHub("example.a")) },
			later:   func() *gcp.ClusteredNatsHubArgs { return h.args(accountsHub("example.b")) },
		},
	} {
		say("CASE %s", c.name)
		texts := map[string]string{}
		for name, args := range map[string]*gcp.ClusteredNatsHubArgs{"earlier": c.earlier(), "new": c.later()} {
			settings, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			entry, _ := natslayout.FileEntryOf([]byte(settings.AuthConf))
			say("  the %s file names itself %q", name, entry)
			texts[name] = settings.AuthConf
		}
		require.NotEqual(t, texts["earlier"], texts["new"])
		which := func(same func(text string) bool) string {
			for _, name := range []string{"earlier", "new"} {
				if same(texts[name]) {
					return name
				}
			}
			return "neither"
		}
		runs := c.runs
		if runs == nil {
			runs = func(i int) string {
				output, err := h.kubectl(t, "exec", fmt.Sprintf("%s-%d", kindHubName, i), "--container", "nats", "--", "wget", "-qO-", "http://127.0.0.1:8222/varz")
				var varz struct {
					Metadata map[string]string `json:"metadata"`
				}
				if err != nil || json.Unmarshal([]byte(output), &varz) != nil {
					return "no answer"
				}
				return which(func(text string) bool {
					entry, _ := natslayout.FileEntryOf([]byte(text))
					return entry == varz.Metadata[natslayout.FileEntryKey]
				})
			}
		}
		mounted := func(i int) string {
			text, err := h.kubectl(t, "exec", fmt.Sprintf("%s-%d", kindHubName, i), "--container", "nats", "--", "cat", "/etc/nats-config/auth.conf")
			if err != nil {
				return "no answer"
			}
			return which(func(want string) bool { return want == text })
		}
		peek := func(i int) look {
			name := fmt.Sprintf("%s-%d", kindHubName, i)
			pod, err := h.client.CoreV1().Pods(h.namespace).Get(t.Context(), name, metav1.GetOptions{})
			if err != nil {
				return look{Runs: err.Error()}
			}
			l := look{Pod: string(pod.UID)[:8], Revision: strings.TrimPrefix(pod.Labels["controller-revision-hash"], kindHubName+"-"), Mounted: mounted(i), Runs: runs(i)}
			for _, condition := range pod.Status.Conditions {
				if condition.Type == "Ready" {
					l.Ready = condition.Status == "True"
				}
			}
			for _, status := range pod.Status.ContainerStatuses {
				if status.Name == "nats" {
					l.Container, l.Restarts = strings.TrimPrefix(status.ContainerID, "containerd://"), status.RestartCount
					if len(l.Container) > 8 {
						l.Container = l.Container[:8]
					}
				}
			}
			log, _ := h.kubectl(t, "logs", name, "--container", "nats")
			l.Refusals = strings.Count(log, "config reload not supported")
			return l
		}
		all := func(when string) [3]look {
			var looks [3]look
			for i := range looks {
				looks[i] = peek(i)
				say("  %s: server %d %+v", when, i, looks[i])
			}
			return looks
		}

		h.partition, scratchGate = 0, false
		require.NoError(t, up("the earlier file is applied, with no partition", c.earlier()))
		first := hub()
		say("  the StatefulSet: strategy %s, revision %s, volumes %v", asJSON(first.Spec.UpdateStrategy), first.Status.UpdateRevision, hubVolumes(first.Spec.Template.Spec))
		before := all("at the start")

		scratchGate = true
		done := make(chan error, 1)
		go func() { done <- up("the new file's apply", c.later()) }()
		require.True(t, eventually("server 2 runs the new file and is not ready", 4*time.Minute, func() bool {
			l := peek(lateServer)
			return l.Pod != before[lateServer].Pod && l.Mounted == "new" && l.Runs == "new" && !l.Ready
		}))
		if c.sameConfigMap {
			eventually("servers 0 and 1 have the new file mounted, and refuse the reload", 3*time.Minute, func() bool {
				for i := range 2 {
					if l := peek(i); l.Mounted != "new" || l.Refusals == before[i].Refusals {
						return false
					}
				}
				return true
			})
		}
		stopped := all("before the interrupt")
		pids := pulumiUp()
		require.Len(t, pids, 1)
		require.NoError(t, syscall.Kill(pids[0], syscall.SIGINT))
		require.Error(t, <-done)

		h.partition, scratchGate = 3, false
		h.hubStack.args = c.earlier()
		var preview auto.PreviewResult
		preview, err = h.stack.Preview(t.Context())
		say("the preview of the return: error %v, changes %v", err, preview.ChangeSummary)
		require.NoError(t, up("the return: the earlier file with partition 3 and skipAwait, no refresh", c.earlier()))
		returned := time.Now()
		second := hub()
		say("  the pod template is the earlier one: %v; it still holds the new file's gate: %v, its annotation: %v", asJSON(first.Spec.Template) == asJSON(second.Spec.Template),
			len(second.Spec.Template.Spec.ReadinessGates) > 0, second.Spec.Template.Annotations["scratch.example/new"] != "")
		say("  volumes %v", hubVolumes(second.Spec.Template.Spec))
		say("  strategy %s, skipAwait %q, current revision %s, update revision %s (at the start %s)", asJSON(second.Spec.UpdateStrategy),
			second.Annotations["pulumi.com/skipAwait"], second.Status.CurrentRevision, second.Status.UpdateRevision, first.Status.UpdateRevision)
		for i := range 3 {
			if c.sameConfigMap {
				eventually(fmt.Sprintf("server %d has the earlier file mounted", i), 4*time.Minute, func() bool { return mounted(i) == "earlier" })
				say("  that is %s after the return's apply ended", time.Since(returned).Round(time.Second))
			}
		}
		if rest := 20*time.Second - time.Since(returned); rest > 0 {
			time.Sleep(rest)
		}
		held := all(fmt.Sprintf("%s after the return", time.Since(returned).Round(time.Second)))
		for i := range held {
			say("  server %d has the same pod as before the interrupt: %v, the same container: %v", i, held[i].Pod == stopped[i].Pod, held[i].Container == stopped[i].Container)
		}

		h.partition = 2
		require.NoError(t, up("the next step: the earlier file with partition 2 and skipAwait", c.earlier()))
		eventually("server 2 has another pod, and it is ready", 4*time.Minute, func() bool {
			l := peek(lateServer)
			return l.Pod != held[lateServer].Pod && l.Ready
		})
		deleted := all("after the partition went to 2")

		h.partition = 0
		_ = up("the hold ends: the earlier file with no partition", c.earlier())
		third := hub()
		say("  strategy %s, current revision %s, update revision %s", asJSON(third.Spec.UpdateStrategy), third.Status.CurrentRevision, third.Status.UpdateRevision)
		for i, l := range all("after the hold") {
			say("  server %d has the same pod: %v", i, l.Pod == deleted[i].Pod)
		}

		scratchGate = true
		again := make(chan error, 1)
		go func() { again <- up("the new file's apply, a second time", c.later()) }()
		require.True(t, eventually("server 2 runs the new file and is not ready", 4*time.Minute, func() bool {
			l := peek(lateServer)
			return l.Pod != deleted[lateServer].Pod && l.Mounted == "new" && l.Runs == "new" && !l.Ready
		}))
		late := peek(lateServer).Pod
		pids = pulumiUp()
		require.Len(t, pids, 1)
		require.NoError(t, syscall.Kill(pids[0], syscall.SIGINT))
		require.Error(t, <-again)
		scratchGate = false
		h.hubStack.args = c.earlier()
		urn := "urn:pulumi:test::hub-file::envoy-infra:gcp:ClusteredNatsHub$kubernetes:helm.sh/v4:Chart$kubernetes:apps/v1:StatefulSet::envoy-nats:envoy/envoy-nats"
		_, err = h.stack.Refresh(t.Context(), optrefresh.Target([]string{urn}))
		say("pulumi refresh of the StatefulSet: error %v", err)
		_ = up("the way back of the guide: the earlier file with no partition, after the refresh", c.earlier())
		eventually("server 2 has another pod, and it is ready", 4*time.Minute, func() bool {
			l := peek(lateServer)
			return l.Pod != late && l.Ready
		})
		all("after the guide's way back")
	}
}

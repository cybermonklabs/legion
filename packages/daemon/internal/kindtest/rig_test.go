// legion: tool - brings the kind rig up on this host, clones a private repository of the fake GitHub from a Burstable pod under gVisor and checks that the node refuses a pull from Docker Hub, logging how long each piece took and the runner's and the node's disk; run from packages/daemon with LEGION_TEST_KIND_IMAGE_ARCHIVE=/path/to/worker-image.tar, its manifest digest in /path/to/worker-image.tar.digest, go test -count=1 -timeout 30m -run '^$' -bench '^BenchmarkABurstableGVisorPodOnTheKindRigClonesFromTheFakeGitHub$' -benchtime 1x ./internal/kindtest/

package kindtest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/kindtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// BenchmarkABurstableGVisorPodOnTheKindRigClonesFromTheFakeGitHub brings the rig up on the runner
// and runs an issue pod's shape on it: a Sandbox, which Agent Sandbox's controller turns into a pod
// under gVisor, whose requests are below its limits (Burstable), on the worker image under test as
// the kind job built it (kindtest.Rig.Image), clones a private repository from the fake GitHub as
// https://github.com with a token the fake takes, trusting the fake's certificate through the
// rig's trust store mounted over the image's own (kindtest.TrustFiles). A pod on an image of a
// registry the rig does not name (Docker Hub's busybox) is refused its pull on the node:
// containerd pulls from ghcr.io alone. It logs, by name, how long each piece took, and `df -h` of
// the runner before the rig and with it up: the measurements the kind tests are sized from. It is
// a tool, not a test, so no CI step runs it: every check it makes, every kind test must pass
// anyway, and a person runs it by name with -bench, as the file's first line says.
func BenchmarkABurstableGVisorPodOnTheKindRigClonesFromTheFakeGitHub(b *testing.B) {
	b.Logf("df -h before the rig:\n%s", diskFree())
	rig := kindtest.Start(b)
	// Registered after Start's teardown, so it runs before it, with the rig still up.
	b.Cleanup(func() {
		b.Logf("df -h with the rig up:\n%s", diskFree())
		b.Logf("df -h of the node %s:\n%s", rig.Node, nodeDiskFree(rig))
		rig.Report(b)
	})

	repo := rig.GitHub.NewRepository(b, "acme", "widgets", false)
	const token = "ghs_kind_rig"
	rig.GitHub.Grant(token, false)
	main := revParse(b, repo.Bare, "refs/heads/main")

	// The kubelet expands $(NAME) of a container's env in its command; the script names no variable
	// that way, and reads TOKEN as the shell's own $TOKEN.
	script := strings.Join([]string{
		"set -eu",
		`echo "kernel: $(dmesg 2>/dev/null | head -1)"`,
		"start=$(date +%s%N)",
		`git -c credential.helper= -c 'credential.helper=!f() { echo username=x-access-token; echo "password=$TOKEN"; }; f' clone --quiet ` +
			repo.URL() + " /tmp/widgets",
		"end=$(date +%s%N)",
		`echo "cloned $(git -C /tmp/widgets rev-parse HEAD) in $(( (end - start) / 1000000 )) ms"`,
	}, "\n")
	rig.Measure(b, "clone", func() {
		rig.Apply(b, fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata: {name: rig-clone-token, namespace: legion}
stringData: {token: %q}
---
apiVersion: agents.x-k8s.io/v1beta1
kind: Sandbox
metadata: {name: rig-clone, namespace: legion, labels: {legion.dev/rig: clone}}
spec:
  operatingMode: Running
  podTemplate:
    metadata: {labels: {legion.dev/rig: clone}}
    spec:
      restartPolicy: Never
      runtimeClassName: gvisor
      automountServiceAccountToken: false
      enableServiceLinks: false
      securityContext: {runAsNonRoot: true, runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000}
      containers:
      - name: clone
        image: %s
        command: [/bin/sh, -c, %q]
        env:
        - {name: HOME, value: /tmp}
        - {name: TOKEN, valueFrom: {secretKeyRef: {name: rig-clone-token, key: token}}}
        volumeMounts:
        - {name: %s, mountPath: %s, subPath: %s, readOnly: true}
        resources:
          requests: {cpu: 250m, memory: 256Mi, ephemeral-storage: 256Mi}
          limits: {cpu: "1", memory: 1Gi, ephemeral-storage: 2Gi}
        securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
      volumes:
      - {name: %s, configMap: {name: %s}}
`, token, rig.Image, script, kindtest.TrustVolume, kindtest.TrustFiles[0].Path, kindtest.TrustFiles[0].Key, kindtest.TrustVolume, kindtest.TrustConfigMap))
		b.Cleanup(func() {
			rig.Kubectl(b, "-n", "legion", "delete", "sandbox/rig-clone", "secret/rig-clone-token", "--wait=false")
		})
		pod := waitPod(b, rig, "legion", "legion.dev/rig=clone", 5*time.Minute)
		logs := rig.Kubectl(b, "-n", "legion", "logs", pod.Name)
		b.Logf("the clone pod %s ended %s (exit %d), QoS %s, runtime class %s:\n%s",
			pod.Name, pod.Phase, pod.ExitCode, pod.QOSClass, pod.RuntimeClassName, logs)
		if pod.Phase != "Succeeded" {
			b.Fatalf("the clone pod %s ended %s, exit %d", pod.Name, pod.Phase, pod.ExitCode)
		}
		if pod.QOSClass != "Burstable" || pod.RuntimeClassName != "gvisor" {
			b.Errorf("the clone pod ran in QoS class %q under runtime class %q, want Burstable under gvisor", pod.QOSClass, pod.RuntimeClassName)
		}
		if !strings.Contains(logs, "gVisor") {
			b.Errorf("the clone pod's kernel is not gVisor's: %s", logs)
		}
		cloned := regexp.MustCompile(`(?m)^cloned ([0-9a-f]{40}) in ([0-9]+) ms$`).FindStringSubmatch(logs)
		if cloned == nil || cloned[1] != main {
			b.Fatalf("the clone pod did not clone the fake GitHub's main, %s: %s", main, logs)
		}
		b.Logf("the pod's own clone of %s took %s ms", repo.URL(), cloned[2])
	})

	const image = "docker.io/library/busybox:1.37.0"
	rig.Apply(b, fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: rig-pull-refused, namespace: legion}
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  containers:
  - {name: refused, image: %s, command: [/bin/true]}
`, image))
	b.Cleanup(func() { rig.Kubectl(b, "-n", "legion", "delete", "pod/rig-pull-refused", "--wait=false") })
	var reason, messages string
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		reason = rig.Kubectl(b, "-n", "legion", "get", "pod/rig-pull-refused", "-o", "jsonpath={.status.containerStatuses[0].state.waiting.reason}")
		messages = rig.Kubectl(b, "-n", "legion", "get", "events", "--field-selector", "involvedObject.name=rig-pull-refused,reason=Failed",
			"-o", `jsonpath={range .items[*]}{.message}{"\n"}{end}`)
		if (reason == "ErrImagePull" || reason == "ImagePullBackOff") && messages != "" {
			break
		}
	}
	// kind_sandbox_create sends every registry but ghcr.io to kind_no_registry, 127.0.0.1:1 on the
	// node, where nothing listens.
	if reason != "ErrImagePull" && reason != "ImagePullBackOff" || !strings.Contains(messages, "127.0.0.1:1") {
		b.Fatalf("a pod on %s is waiting for %q, with the events %q; want its pull refused at the node's 127.0.0.1:1", image, reason, messages)
	}
	b.Logf("a pod on %s is refused its pull (%s): %s", image, reason, strings.TrimSpace(messages))
}

// revParse is what ref names in the bare repository bare, read with no configuration of the
// machine's (fixturegit.Isolated).
func revParse(tb testing.TB, bare, ref string) string {
	tb.Helper()
	return fixturegit.Isolated(tb, tb.TempDir()).Run("", "git", "--git-dir="+bare, "rev-parse", ref)
}

// readPod is what the benchmark reads of a pod that ended.
type readPod struct {
	Name             string
	Phase            string
	QOSClass         string
	RuntimeClassName string
	// ExitCode is the first container's, once it terminated; -1 before.
	ExitCode int
}

// waitPod waits up to within for the one pod of namespace that selector selects on rig's cluster
// to end (Succeeded or Failed), and returns it; at the bound it fails tb with the pod's
// description and its namespace's events.
func waitPod(tb testing.TB, rig *kindtest.Rig, namespace, selector string, within time.Duration) readPod {
	tb.Helper()
	kubectl := func(args ...string) (string, error) { return rig.KubectlContext(context.Background(), nil, args...) }
	var pod readPod
	if testwait.Holds(within, 2*time.Second, func() bool {
		out, err := kubectl("-n", namespace, "get", "pods", "-l", selector, "-o", "json")
		if err != nil {
			return false
		}
		var ended bool
		pod, ended = endedPod(out)
		return ended
	}) {
		return pod
	}
	described, _ := kubectl("-n", namespace, "describe", "pods", "-l", selector)
	events, _ := kubectl("-n", namespace, "get", "events", "--sort-by=.lastTimestamp")
	tb.Fatalf("no pod %s of %s ended within %s:\n%s\n%s", selector, namespace, within, described, events)
	return readPod{}
}

// endedPod is the one pod a `kubectl get pods -o json` list holds, once it ended.
func endedPod(out string) (readPod, bool) {
	var list corev1.PodList
	if json.Unmarshal([]byte(out), &list) != nil || len(list.Items) != 1 {
		return readPod{}, false
	}
	item := list.Items[0]
	if item.Status.Phase != corev1.PodSucceeded && item.Status.Phase != corev1.PodFailed {
		return readPod{}, false
	}
	pod := readPod{Name: item.Name, Phase: string(item.Status.Phase), QOSClass: string(item.Status.QOSClass), ExitCode: -1}
	if item.Spec.RuntimeClassName != nil {
		pod.RuntimeClassName = *item.Spec.RuntimeClassName
	}
	if statuses := item.Status.ContainerStatuses; len(statuses) > 0 && statuses[0].State.Terminated != nil {
		pod.ExitCode = int(statuses[0].State.Terminated.ExitCode)
	}
	return pod, true
}

// diskFree is `df -h` of this host, for the benchmark to log what the rig took of the runner's
// disk.
func diskFree() string {
	out, err := exec.Command("df", "-h").CombinedOutput()
	if err != nil {
		return fmt.Sprintf("df -h: %v: %s", err, out)
	}
	return string(out)
}

// nodeDiskFree is `df -h` of rig's node's root and of its containerd's store, which hold the
// images the node pulled and every pod's writable layer.
func nodeDiskFree(rig *kindtest.Rig) string {
	out, err := exec.Command("docker", "exec", rig.Node, "df", "-h", "/", "/var/lib/containerd").CombinedOutput()
	if err != nil {
		return fmt.Sprintf("docker exec %s df -h: %v: %s", rig.Node, err, out)
	}
	return string(out)
}

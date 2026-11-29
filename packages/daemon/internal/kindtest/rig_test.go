// legion: tool - brings the kind rig up on this host, clones a private repository of the fake GitHub from a Burstable pod under gVisor and checks that the node refuses a pull from Docker Hub, logging how long each piece took and the runner's and the node's disk; run from packages/daemon with LEGION_TEST_KIND_IMAGE_ARCHIVE=/path/to/worker-image.oci.tar.zst, its manifest digest in /path/to/worker-image.oci.tar.zst.digest, go test -count=1 -timeout 30m -run '^$' -bench '^BenchmarkABurstableGVisorPodOnTheKindRigClonesFromTheFakeGitHub$' -benchtime 1x ./internal/kindtest/

package kindtest_test

import (
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/kindtest"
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
	b.Logf("df -h before the rig:\n%s", kindtest.DiskFree(b))
	rig := kindtest.Start(b)
	// Registered after Start's teardown, so it runs before it, with the rig still up.
	b.Cleanup(func() {
		b.Logf("df -h with the rig up:\n%s", kindtest.DiskFree(b))
		b.Logf("df -h of the node %s:\n%s", rig.Node, rig.NodeDiskFree(b))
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
		pod := rig.WaitPod(b, "legion", "legion.dev/rig=clone", 5*time.Minute)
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
// machine's.
func revParse(tb testing.TB, bare, ref string) string {
	tb.Helper()
	command := exec.Command("git", "--git-dir="+bare, "rev-parse", ref)
	command.Env = []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=" + tb.TempDir()}
	out, err := command.CombinedOutput()
	if err != nil {
		tb.Fatalf("git rev-parse %s: %v: %s", ref, err, out)
	}
	return strings.TrimSpace(string(out))
}

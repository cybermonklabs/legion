//go:build e2e

// The share volumes live proof's driver (scripts/e2e/share-volumes-kind.sh, which builds it with
// `-tags e2e`, owns the throwaway kind cluster and the NFS server it runs on, and reads, writes and
// probes the shares with kubectl and `legion probe-boot`). Each case's legion.yaml is read by the
// daemon's own loader, and the `shares` case's Agent Sandbox runtime, built by the daemon's own
// sandboxOptions, launches one issue's root on the cluster through Agent Sandbox's controller and
// the gvisor runtime class (share_volumes_kind_test.go and burstable_kind_test.go build both). What
// the proof stands in for lies outside the volume path, as the Burstable proof's does: the agent is
// a sleep stub, the store answers as the daemon's does for an issue's first launch, the repository
// is a public one, the roles' gh files hold a placeholder token, every case's providers Secret
// holds placeholders (putLiveProvidersSecret; the script's probe pods mount it too), and the shared
// public leak check is read from a stand-in GitHub in this process (serveLiveLeakCheck). A separate
// script-owned container serves public project privacy to each config's own Dispatch file bearer:
// without public eligibility the probes would never reach the shares or image, and they run after
// this driver returns.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// TestShareVolumesMountInAnIssuePodLive writes every case's legion.yaml, holds each to the pod
// block the loader must read from it, launches the `shares` case's issue pod, and holds that pod,
// as the API server recorded it, to the block: the claim and the export as volumes, each mounted in
// the roles container, the claim read-only and the export writable, under gVisor. It writes
// `<case> <namespace>/<pod> <legion.yaml>` per case to LEGION_E2E_RESULT (`-` for a case it does
// not launch) for the script.
func TestShareVolumesMountInAnIssuePodLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	env := map[string]string{}
	for _, name := range []string{"LEGION_E2E_KUBECONFIG", "LEGION_E2E_KUBE_CONTEXT", "LEGION_E2E_IMAGE", "LEGION_E2E_STREAM_HOST", "LEGION_E2E_WORK", "LEGION_E2E_RESULT", "LEGION_E2E_SHARE_SERVER", "LEGION_E2E_SHARE_PRIVACY_URL"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is unset; scripts/e2e/share-volumes-kind.sh sets it", name)
		}
	}
	if !strings.HasPrefix(env["LEGION_E2E_KUBE_CONTEXT"], "kind-") {
		t.Fatalf("LEGION_E2E_KUBE_CONTEXT %q is no kind cluster's context (kind-<name>); the proof runs only on the cluster its script creates", env["LEGION_E2E_KUBE_CONTEXT"])
	}
	log := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	server := env["LEGION_E2E_SHARE_SERVER"]
	want := map[string]config.PodConfig{
		"shares":         shareLivePod(shareLiveClaim, server, "/scratch"),
		"missing-claim":  shareLivePod("absent-share", server, "/scratch"),
		"missing-export": shareLivePod(shareLiveClaim, server, "/absent"),
		"silent-server":  shareLivePod(shareLiveClaim, shareLiveSilentServer, "/scratch"),
	}
	var results []string
	for _, tc := range shareLiveCases(server) {
		path := writeBurstableLiveConfig(t, filepath.Join(env["LEGION_E2E_WORK"], tc.name), tc.project, env["LEGION_E2E_STREAM_HOST"],
			env["LEGION_E2E_IMAGE"], env["LEGION_E2E_KUBECONFIG"], env["LEGION_E2E_KUBE_CONTEXT"], tc.pod)
		setShareLiveDispatchURL(t, path, env["LEGION_E2E_SHARE_PRIVACY_URL"])
		cfg, err := config.LoadForValidation(path, nil)
		if err != nil {
			t.Fatalf("%s: load %s: %v", tc.name, path, err)
		}
		if got := cfg.Runtime.Kubernetes.Pod; !reflect.DeepEqual(got, want[tc.name]) {
			t.Fatalf("%s: the loader read the pod block as %+v, want %+v", tc.name, got, want[tc.name])
		}
		fmt.Printf("== %s: %s loads %d volumes, %d mounts\n", tc.name, path, len(cfg.Runtime.Kubernetes.Pod.Volumes), len(cfg.Runtime.Kubernetes.Pod.VolumeMounts))
		if tc.name != "shares" {
			// The script's `legion probe-boot` runs on this file, and its probe pod mounts the
			// project's providers Secret as every pod does.
			putLiveProvidersSecret(ctx, t, cfg, log)
			results = append(results, fmt.Sprintf("%s - %s", tc.name, path))
			continue
		}
		started := time.Now()
		pod := launchBurstableLiveRoot(ctx, t, cfg, log)
		fmt.Printf("   pod %s/%s: runtimeClassName %s, node %s, PodScheduled %s\n", pod.Namespace, pod.Name,
			liveString(pod.Spec.RuntimeClassName), pod.Spec.NodeName, liveCondition(pod, corev1.PodScheduled))
		if liveString(pod.Spec.RuntimeClassName) != "gvisor" {
			t.Errorf("pod %s runs under %q, want gvisor", pod.Name, liveString(pod.Spec.RuntimeClassName))
		}
		for _, volume := range want[tc.name].Volumes {
			var got []corev1.Volume
			for _, v := range pod.Spec.Volumes {
				if v.Name == volume.Name {
					got = append(got, v)
				}
			}
			if len(got) != 1 || !reflect.DeepEqual(got[0].VolumeSource, volume.VolumeSource) {
				t.Errorf("pod %s carries volume %s as %+v, want exactly %+v", pod.Name, volume.Name, got, volume.VolumeSource)
			}
		}
		for _, c := range pod.Spec.Containers {
			mounted := true
			for _, mount := range want[tc.name].VolumeMounts {
				found := false
				for _, m := range c.VolumeMounts {
					found = found || reflect.DeepEqual(m, mount)
				}
				if !found {
					mounted = false
					t.Errorf("container %s mounts %+v, want %+v among them", c.Name, c.VolumeMounts, mount)
				}
			}
			if mounted {
				fmt.Printf("   container %s mounts team at /mnt/team (read-only) and scratch at /mnt/scratch (writable)\n", c.Name)
			}
		}
		for _, c := range pod.Spec.InitContainers {
			for _, m := range c.VolumeMounts {
				if m.Name == "team" || m.Name == "scratch" {
					t.Errorf("init container %s mounts the operator's %s", c.Name, m.Name)
				}
			}
		}
		// The one launched case: every earlier case only loads, and stops the run where it fails.
		if !t.Failed() {
			fmt.Printf("ok %s launched in %s\n", tc.name, time.Since(started).Round(time.Second))
		}
		results = append(results, fmt.Sprintf("%s %s/%s %s", tc.name, pod.Namespace, pod.Name, path))
	}
	if err := os.WriteFile(env["LEGION_E2E_RESULT"], []byte(strings.Join(results, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestShareVolumesPublicPrivacyLive(t *testing.T) {
	t.Parallel()
	host := os.Getenv("LEGION_E2E_SHARE_PRIVACY_HOST")
	if host == "" {
		t.Skip("scripts/e2e/share-volumes-kind.sh supplies the privacy fixture's kind-network host")
	}
	work := os.Getenv("LEGION_E2E_WORK")
	if work == "" {
		t.Fatal("LEGION_E2E_WORK is unset; scripts/e2e/share-volumes-kind.sh sets it")
	}
	capture, err := os.ReadFile(filepath.Join(work, "public-privacy.json"))
	if err != nil {
		t.Fatal(err)
	}
	var public privacyCapturedAnswer
	if err := json.Unmarshal(capture, &public); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: shareLivePrivacyHandler(t, public, work), ReadHeaderTimeout: 10 * time.Second}
	t.Cleanup(func() { _ = server.Close() })
	address := "http://" + net.JoinHostPort(host, strconv.Itoa(listener.Addr().(*net.TCPAddr).Port))
	if err := os.WriteFile(filepath.Join(work, "privacy-url"), []byte(address+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		t.Fatal(err)
	}
}

package kubectl

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The fallback is available only to an unconfigured in-cluster caller that supplied a request
// timeout and no other connection flag. Target, credential, unknown and config commands leave the
// child's environment unchanged.
func TestFallbackSelection(t *testing.T) {
	helper, err := filepath.Abs("fallback.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		args         []string
		config       *string
		existing     bool
		kuberc       bool
		legacy       bool
		inaccessible bool
		env          []string
		want         bool
	}{
		{name: "timeout equals", args: []string{"--request-timeout=5s", "get", "--raw", "/version"}, want: true},
		{name: "timeout separate", args: []string{"--request-timeout", "5s", "get", "--raw", "/version"}, want: true},
		{name: "operation flags", args: []string{"-n", "builds", "--request-timeout=5s", "get", "pods", "-o", "json"}, want: true},
		{name: "namespace named config", args: []string{"-n", "config", "--request-timeout=5s", "get", "pods"}, want: true},
		{name: "output value config", args: []string{"--output", "config", "--request-timeout=5s", "get", "pods"}, want: true},
		{name: "resource named config", args: []string{"--request-timeout=5s", "get", "configmaps", "config"}, want: true},
		{name: "config command after namespace", args: []string{"-n", "config", "--request-timeout=5s", "config", "view"}},
		{name: "flag in place of value", args: []string{"--namespace", "--server=https://other", "--request-timeout=5s", "get", "pods"}},
		{name: "unknown after value flag", args: []string{"--output", "--unknown", "--request-timeout=5s", "get", "pods"}},
		{name: "argument separator", args: []string{"--request-timeout=5s", "get", "pods", "--", "--server=https://other"}},
		{name: "missing timeout value", args: []string{"get", "pods", "--request-timeout"}},
		{name: "empty timeout value", args: []string{"get", "pods", "--request-timeout="}},
		{name: "missing namespace value", args: []string{"--request-timeout=5s", "get", "pods", "-n"}},
		{name: "other service port", args: []string{"--request-timeout=5s", "get", "pods"}, env: []string{"KUBERNETES_SERVICE_PORT=6443"}},
		{name: "missing service host", args: []string{"--request-timeout=5s", "get", "pods"}, env: []string{"KUBERNETES_SERVICE_HOST="}},
		{name: "plugin command", args: []string{"--request-timeout=5s", "my-plugin", "get", "pods"}},
		{name: "create filename", args: []string{"--request-timeout=5s", "create", "-f", "pod.yaml"}, want: true},
		{name: "create stdin", args: []string{"--request-timeout=5s", "create", "-f", "-"}, want: true},
		{name: "create namespace", args: []string{"--request-timeout=5s", "create", "namespace", "example"}, want: true},
		{name: "create subcommand plugin", args: []string{"--request-timeout=5s", "create", "my-plugin"}},
		{name: "verbose", args: []string{"-v=4", "--request-timeout=5s", "get", "--raw", "/version"}, want: true},
		{name: "plain", args: []string{"get", "--raw", "/version"}},
		{name: "server and token", args: []string{"--request-timeout=5s", "--server=https://other", "--token=caller", "get", "pods"}},
		{name: "server short", args: []string{"--request-timeout=5s", "-shttps://other", "get", "pods"}},
		{name: "grouped server flag", args: []string{"--request-timeout=5s", "logs", "pod", "-fshttps://other"}},
		{name: "attached output no equals", args: []string{"--request-timeout=5s", "get", "pods", "-ojson"}},
		{name: "kuberc substring positional", args: []string{"--request-timeout=5s", "get", "configmaps", "x--kuberc=/evil"}},
		{name: "kuberc substring value", args: []string{"--request-timeout=5s", "get", "pods", "-o", "x--kuberc=/evil"}},
		{name: "token", args: []string{"--request-timeout=5s", "--token", "caller", "get", "pods"}},
		{name: "context", args: []string{"--request-timeout=5s", "--context=other", "get", "pods"}},
		{name: "kubeconfig", args: []string{"--request-timeout=5s", "--kubeconfig=/other", "get", "pods"}},
		{name: "user", args: []string{"--request-timeout=5s", "--user=other", "get", "pods"}},
		{name: "client certificate", args: []string{"--request-timeout=5s", "--client-certificate=/other", "get", "pods"}},
		{name: "client key", args: []string{"--request-timeout=5s", "--client-key=/other", "get", "pods"}},
		{name: "certificate authority", args: []string{"--request-timeout=5s", "--certificate-authority=/other", "get", "pods"}},
		{name: "cluster", args: []string{"--request-timeout=5s", "--cluster=other", "get", "pods"}},
		{name: "insecure", args: []string{"--request-timeout=5s", "--insecure-skip-tls-verify", "get", "pods"}},
		{name: "impersonate", args: []string{"--request-timeout=5s", "--as=other", "get", "pods"}},
		{name: "unknown", args: []string{"--request-timeout=5s", "--not-a-known-option", "get", "pods"}},
		{name: "config write", args: []string{"--request-timeout=5s", "config", "set-cluster", "other"}},
		{name: "existing config", args: []string{"--request-timeout=5s", "get", "pods"}, existing: true},
		{name: "inaccessible kube directory", args: []string{"--request-timeout=5s", "get", "pods"}, inaccessible: true},
		{name: "default kuberc", args: []string{"--request-timeout=5s", "get", "pods"}, kuberc: true},
		{name: "explicit kuberc env", args: []string{"--request-timeout=5s", "get", "pods"}, env: []string{"KUBERC=/other"}},
		{name: "disabled kuberc env", args: []string{"--request-timeout=5s", "get", "pods"}, env: []string{"KUBERC=off"}, want: true},
		{name: "master env", args: []string{"--request-timeout=5s", "get", "pods"}, env: []string{"KUBERNETES_MASTER=https://other"}},
		{name: "explicit empty config env", args: []string{"--request-timeout=5s", "get", "pods"}, config: new("")},
		{name: "explicit config env", args: []string{"--request-timeout=5s", "get", "pods"}, config: new("/other")},
		{name: "legacy kubeconfig", args: []string{"--request-timeout=5s", "get", "pods"}, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			sa := filepath.Join(root, "sa")
			fallback := filepath.Join(root, "fallback")
			for _, d := range []string{home, sa} {
				if err := os.MkdirAll(d, 0755); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range []string{filepath.Join(sa, "token"), filepath.Join(sa, "ca.crt"), fallback} {
				if err := os.WriteFile(f, []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.existing {
				if err := os.MkdirAll(filepath.Join(home, ".kube"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, ".kube", "config"), []byte("existing"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.inaccessible {
				if os.Geteuid() == 0 {
					t.Skip("root can traverse mode-000 directories")
				}
				dir := filepath.Join(home, ".kube")
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "config"), []byte("existing"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(dir, 0000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			}
			if tc.kuberc {
				if err := os.MkdirAll(filepath.Join(home, ".kube"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, ".kube", "kuberc"), []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.legacy {
				if err := os.MkdirAll(filepath.Join(home, ".kube"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, ".kube", ".kubeconfig"), []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			script := `. "$1"; shift; legion_kubectl_incluster "$@"; status=$?; printf '%s:%s\n' "$status" "${KUBECONFIG-UNSET}"`
			args := append([]string{"-c", script, "test", helper, sa, fallback}, tc.args...)
			cmd := exec.CommandContext(testwait.Context(t), "/bin/bash", args...)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "KUBERNETES_SERVICE_HOST=10.0.0.1", "KUBERNETES_SERVICE_PORT=443"}
			if tc.config != nil {
				cmd.Env = append(cmd.Env, "KUBECONFIG="+*tc.config)
			}
			cmd.Env = append(cmd.Env, tc.env...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("helper: %v: %s", err, out)
			}
			want := "1:UNSET"
			if tc.want {
				want = "0:" + fallback
			} else if tc.config != nil {
				want = "1:" + *tc.config
			}
			if got := strings.TrimSuffix(string(out), "\n"); got != want {
				t.Fatalf("KUBECONFIG %q, want %q", got, want)
			}
		})
	}
}

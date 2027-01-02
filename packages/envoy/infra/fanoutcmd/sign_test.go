package fanoutcmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCommandNamesWhatItTakes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		args    []string
		code    int
		problem string
	}{
		{"no-word", nil, 2, "envoy-infra fanout: the commands are sign and recover\nusage: "},
		{"another-word", []string{"signs"}, 2, "envoy-infra fanout: the commands are sign and recover\nusage: "},
		{"help", []string{"--help"}, 0, "usage: NATS_URLS=<urls> "},
		{"help-of-sign", []string{"sign", "--help"}, 0, "usage: NATS_URLS=<urls> "},
		{"help-of-recover", []string{"recover", "--help"}, 0, "usage: NATS_URLS=<urls> [NATIVE_NATS_URLS=<urls>] envoy-infra fanout recover "},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			require.Equal(t, c.code, Command(context.Background(), c.args, &stdout, &stderr))
			require.Equal(t, c.problem, stderr.String()[:len(c.problem)])
			require.Empty(t, stdout.String())
		})
	}
}

func TestSignRefusesWhatItCannotUse(t *testing.T) {
	t.Parallel()
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(kubeconfig, []byte("not a kubeconfig"), 0o600))
	const url = "nats://127.0.0.1:1"
	whole := []string{"--token-file", "token", "--kubeconfig", kubeconfig, "--namespace", "hub", "--statefulset", "log"}
	with := func(more ...string) []string { return append(slices.Clone(whole), more...) }
	outside := func(servers string, more ...string) []string {
		return append([]string{"--token-file", "token", "--servers", servers}, more...)
	}
	for _, c := range []struct {
		name        string
		args        []string
		log, native string
		code        int
		problem     string
	}{
		{"no-credential", whole[2:], url, "", 2, "exactly one of --token-file and --seed-file is required"},
		{"two-credentials", with("--seed-file", "seed"), url, "", 2, "exactly one of --token-file and --seed-file is required"},
		{"no-statefulset", whole[:6], url, "", 2, "--kubeconfig, --namespace and --statefulset are required"},
		{"no-address", whole, "", "", 2, "NATS_URLS is required"},
		{"second-address-alone", whole, url, url, 2, "NATIVE_NATS_URLS, --native-namespace and --native-statefulset go together"},
		{"second-statefulset-alone", with("--native-statefulset", "mail"), url, "", 2, "NATIVE_NATS_URLS, --native-namespace and --native-statefulset go together"},
		{"second-namespace-alone", with("--native-namespace", "mail"), url, "", 2, "NATIVE_NATS_URLS, --native-namespace and --native-statefulset go together"},
		{"second-set-without-a-namespace", with("--native-statefulset", "mail"), url, url, 2, "NATIVE_NATS_URLS, --native-namespace and --native-statefulset go together"},
		{"second-sets-login-alone", with("--native-stepdown-token-file", "token"), url, "", 2, "--native-stepdown-token-file is for the servers of NATIVE_NATS_URLS"},
		{"one-namespace-twice", with("--native-namespace", "hub", "--native-statefulset", "mail"), url, url, 2, "--namespace and --native-namespace name one namespace"},
		{"one-name-in-two-namespaces", with("--native-namespace", "mail", "--native-statefulset", "log"), url, url, 1, "usable explicit Kubernetes configuration"},
		{"address-with-a-credential", whole, url + ",nats://somebody:secret@127.0.0.1:1", "", 2, "NATS_URLS entry 2: it holds a credential"},
		{"malformed-address", whole, "nats://127.0.0.1:port", "", 2, "NATS_URLS entry 1: "},
		{"commas-alone", whole, " ,", "", 2, "NATS_URLS is required"},
		{"freeze-without-a-time", with("--freeze-ends", "tomorrow"), url, "", 2, "a value that it cannot parse"},
		{"a-word-after-the-flags", with("3"), url, "", 2, "it takes flags alone"},
		{"damaged-kubeconfig", whole, url, "", 1, "usable explicit Kubernetes configuration"},
		{"servers-and-kubernetes", with("--servers", "one"), url, "", 2, "--servers does not go with --kubeconfig, --namespace, --statefulset"},
		{"servers-and-a-second-address", outside("one"), url, url, 2, "--servers does not go with NATIVE_NATS_URLS"},
		{"servers-and-a-second-sets-login", outside("one", "--native-stepdown-token-file", "token"), url, "", 2, "--servers does not go with --native-stepdown-token-file"},
		{"servers-and-a-freeze", outside("one", "--freeze-ends", "2026-12-30T05:00:00Z"), url, "", 2, "--servers does not go with --freeze-ends"},
		{"two-servers", outside("one,two"), url, "", 2, "--servers takes one name or three different names"},
		{"four-servers", outside("one,two,three,four"), url, "", 2, "--servers takes one name or three different names"},
		{"a-server-twice", outside("one,two,one"), url, "", 2, "--servers takes one name or three different names"},
		{"a-server-twice-beside-a-blank", outside("one, two, one"), url, "", 2, "--servers takes one name or three different names"},
		{"a-server-without-a-name", outside("one,,three"), url, "", 2, "--servers takes one name or three different names"},
		{"servers-alone", outside("one"), url, "", 1, "connect to the servers of NATS_URLS: natscred: --token-file names a service token file that could not be read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{logURLsSetting: c.log, nativeURLsSetting: c.native}
			var stdout, stderr bytes.Buffer
			code := sign(context.Background(), c.args, func(name string) string { return env[name] }, time.Now, &stdout, &stderr)
			require.Equal(t, c.code, code, stderr.String())
			require.Contains(t, stderr.String(), c.problem)
			require.NotContains(t, stderr.String(), "secret")
			require.Empty(t, stdout.String())
		})
	}
}

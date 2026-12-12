package streams_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// serviceHub starts a lone server whose user service, with token as its password, holds grant, as
// the auth service answers the identity token presents, and an admin every credential-less
// connection is. Its file store limit holds ENVOY_CI_REVISIONS' byte limit (hubConfig).
func serviceHub(t *testing.T, token string, grant natsgrant.Permissions) (string, natsgo.JetStreamContext) {
	t.Helper()
	quote := func(subjects []string) string {
		quoted := make([]string, len(subjects))
		for index, subject := range subjects {
			quoted[index] = fmt.Sprintf("%q", subject)
		}
		return strings.Join(quoted, ", ")
	}
	config := fmt.Sprintf(`jetstream { max_file_store: %d }
authorization {
  users = [
    { user: "admin", password: "admin" },
    { user: %q, password: %q, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }
  ]
}
no_auth_user: "admin"
`, int64(testnats.LargeFileStoreLimit), natscred.ServiceUser, token, quote(grant.Publish), quote(grant.Subscribe))
	_, url := testnats.StartConfig(t, config, []string{"-js"}, true)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	require.NoError(t, err)
	return url, js
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := streams.Command(t.Context(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// `streams check`'s flags (Command, which writerhold.StreamsCommand hands the words after check): a
// usage it cannot run is exit 2 naming what is missing, and check, as the measurement job's
// identity, fails naming a missing stream and is clean once every declared stream is made. The
// copies are the hub's, so `--replicas` is a flag check no longer takes: a usage error before it
// connects, where a check that still took it would try the closed port and fail its connect.
func TestTheStreamsCommandWords(t *testing.T) {
	for name, args := range map[string][]string{
		"no NATS URL":          {"--token-file", "x"},
		"no credential":        {"--nats-url", "nats://127.0.0.1:1"},
		"a retired --replicas": {"--nats-url", "nats://127.0.0.1:1", "--token-file", "x", "--replicas", "3"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := run(t, args...)
			require.Equal(t, 2, code, "%s", stderr)
			require.Contains(t, stderr, "usage:")
		})
	}

	t.Run("check", func(t *testing.T) {
		url, js := serviceHub(t, "measure-token", natsgrant.ForCallout(natsgrant.Measure()))
		token := writeFile(t, "token", "measure-token\n")
		code, stdout, stderr := run(t, "--nats-url", url, "--token-file", token)
		require.Equal(t, 1, code, "%s%s", stdout, stderr)
		require.Contains(t, stdout, "FAIL "+bus.Stream+": missing")
		admin, err := natsgo.Connect(url)
		require.NoError(t, err)
		defer admin.Close()
		makeDeclaredOn(t, admin, js, streamset.Settings{})
		measure, _ := streamset.Find(streamset.Declared(streamset.Settings{}), streamset.MeasureStream)
		_, err = js.AddStream(&measure.Config)
		require.NoError(t, err)
		code, stdout, stderr = run(t, "--nats-url", url, "--token-file", token)
		require.Equal(t, 0, code, "%s%s", stdout, stderr)
		require.Equal(t, "CLEAN\n", stdout)
	})
}

// `streams check` takes the copies from the hub it connects to (reconcile.Copies), and a clustered
// hub's are the table's three however many of its members run. One of three members is stopped,
// one that does not lead the JetStream meta group, so the meta leader stays and counts two members
// online (Cluster.AwaitReady); ENVOY_MEASURE is then made at two copies, both on running members,
// so it keeps a leader. check, run through its words against the two members that run, still
// wants three: every store at three copies reads clean, and ENVOY_MEASURE is the run's one
// failure, num_replicas is 2, want 3. It fails under a Copies that counts the members that run in
// place of topology.Replicas on a clustered server, for instance one returning
// min(len(conn.Servers()), topology.Replicas), here the two URLs the run was given, or the meta
// leader's online peers: check then wants two, reads the two-copy ENVOY_MEASURE as clean like every
// other store (streamset.Drift reports only copies below the count), and exits 0 with CLEAN.
func TestStreamsCheckReadsThreeCopiesWithAMemberDown(t *testing.T) {
	h := startHub(t, 3, natsgrant.ForCallout(natsgrant.Measure()))
	three := streamset.Settings{Replicas: 3}
	h.makeDeclared(t, three)
	leader := h.cluster.MetaLeader()
	require.NotEqual(t, -1, leader, "no member leads the meta group")
	stopped := (leader + 1) % len(h.cluster.Servers)
	h.redialTo(t, h.cluster.Servers[leader].URL())
	h.cluster.Servers[stopped].Stop(t)
	h.cluster.AwaitReady(t)
	twoCopies, _ := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 2}), streamset.MeasureStream)
	_, err := h.js.AddStream(&twoCopies.Config)
	require.NoError(t, err)
	h.awaitReadable(t, three, h.cluster.Name(stopped))

	var running []string
	for i, server := range h.cluster.Servers {
		if i != stopped {
			running = append(running, server.URL())
		}
	}
	token := writeFile(t, "token", serviceToken+"\n")
	code, stdout, stderr := run(t, "--nats-url", strings.Join(running, ","), "--token-file", token)
	require.Equal(t, "FAIL "+streamset.MeasureStream+": num_replicas is 2, want 3\nFAIL\n", stdout, "%s", stderr)
	require.Equal(t, 1, code, "%s%s", stdout, stderr)
}

// A word `streams check` cannot read as its own is never echoed, since an nkey seed may have been
// pasted there, as `envoy-infra buckets` and `hold` refuse one (internal/flagerr): a stray word is
// refused by its position, an unknown flag not at all, and a flag value that holds a seed by the
// flag. Each is a usage error, 2, before anything connects. The seed is a real one (testnats.User).
// Control: the flag package's own parse, which printed an unknown flag whole and a stray word not
// at all.
func TestNoWordTheStreamsCheckCannotReadIsEchoed(t *testing.T) {
	seed, _ := testnats.User(t)
	const nowhere = "nats://127.0.0.1:1"
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"an unknown flag", []string{"--nats-url", nowhere, "--" + seed}, "a flag this command does not take, or a malformed one"},
		{"an unknown flag with a value", []string{"--nats-url", nowhere, "--x=" + seed}, "a flag this command does not take, or a malformed one"},
		{"a stray word", []string{"--nats-url", nowhere, "--token-file", "x", seed}, `word 6 after "streams" is no flag and no flag's value`},
		{"a seed as --nats-url", []string{"--nats-url", seed, "--token-file", "x"}, "--nats-url: an nkey seed, which is never an argument"},
		{"a seed inside --token-file", []string{"--nats-url", nowhere, "--token-file", "/x/" + seed}, "--token-file: an nkey seed, which is never an argument"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := run(t, c.args...)
			if strings.Contains(stdout+stderr, seed) || strings.Contains(stdout+stderr, seed[:20]) {
				t.Fatalf("%s echoed the seed (exit %d):\n%s%s", c.name, code, stdout, stderr)
			}
			require.Equal(t, 2, code, "%s", stderr)
			require.Contains(t, stderr, c.says)
		})
	}
}

// A credential file `streams check` cannot read is refused naming its flag and never its path,
// where a pasted token or seed may sit: the token file as natscred.ServiceFile reads it, and the
// seed file by the system's reason alone. Control: the command's own reads, which printed the
// path whole beside the system's error.
func TestStreamsCheckNamesACredentialFileByItsFlagAlone(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "SECRETDIR", "file")
	for flag, says := range map[string]string{
		"--token-file":     "--token-file names a service token file that could not be read",
		"--nkey-seed-file": "--nkey-seed-file names a seed file that could not be read",
	} {
		code, stdout, stderr := run(t, "--nats-url", "nats://127.0.0.1:1", flag, missing)
		require.Equal(t, 2, code, "%s %s", flag, stderr)
		require.Contains(t, stderr, says, "%s", flag)
		require.NotContains(t, stdout+stderr, "SECRETDIR", "%s printed the file's path", flag)
	}
}

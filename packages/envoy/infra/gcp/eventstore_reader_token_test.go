package gcp

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/eventstore"
)

const readerTokenIssued = 1_800_000_000

type readerTokenRig struct {
	volume, token, started, bin, reader, seen, pinged string
	writes                                            int
}

func newReaderTokenRig(t *testing.T) *readerTokenRig {
	t.Helper()
	dir := t.TempDir()
	r := &readerTokenRig{
		volume:  filepath.Join(dir, "token volume"),
		started: filepath.Join(dir, "started", "token-mtime"),
		bin:     filepath.Join(dir, "bin"),
		seen:    filepath.Join(dir, "seen"),
		pinged:  filepath.Join(dir, "pinged"),
	}
	r.token = filepath.Join(r.volume, natsTokenFile)
	r.reader = filepath.Join(r.bin, "redpanda-connect")
	for _, d := range []string{r.volume, filepath.Dir(r.started), r.bin} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	require.NoError(t, os.WriteFile(r.reader, []byte("#!/bin/sh\nprintf '%s\\n' \"$"+eventstore.ReaderNATSPasswordEnv+"\" \"$@\" >"+core.ShellQuote(r.seen)+"\n"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(r.bin, "wget"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >"+core.ShellQuote(r.pinged)+"\nexit \"${FAKE_PING_EXIT:-0}\"\n"), 0o755))
	return r
}

func (r *readerTokenRig) issue(t *testing.T, token string, at int64) {
	t.Helper()
	r.writes++
	stamped := filepath.Join(r.volume, "..token_"+strconv.Itoa(r.writes))
	require.NoError(t, os.Mkdir(stamped, 0o755))
	file := filepath.Join(stamped, natsTokenFile)
	require.NoError(t, os.WriteFile(file, []byte(token), 0o600))
	require.NoError(t, os.Chtimes(file, time.Unix(at, 0), time.Unix(at, 0)))
	next := filepath.Join(r.volume, "..data_next")
	require.NoError(t, os.Symlink(filepath.Base(stamped), next))
	require.NoError(t, os.Rename(next, filepath.Join(r.volume, "..data")))
	if _, err := os.Lstat(r.token); os.IsNotExist(err) {
		require.NoError(t, os.Symlink(filepath.Join("..data", natsTokenFile), r.token))
	}
}

func (r *readerTokenRig) run(t *testing.T, script string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := shellCommand(t, append([]string{"-c", script}, args...)...)
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + r.bin + string(os.PathListSeparator) + os.Getenv("PATH")}, env...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *readerTokenRig) start(t *testing.T) (string, error) {
	t.Helper()
	return r.run(t, eventStoreReaderStartScript(r.reader, r.token, r.started), []string{eventstore.ReaderNATSPasswordEnv + "=a-stale-password"},
		"reader", "run", "/etc/legion/reader/redpanda-connect.yaml")
}

func (r *readerTokenRig) live(t *testing.T, env ...string) (string, error) {
	t.Helper()
	require.NoError(t, os.RemoveAll(r.pinged))
	return r.run(t, eventStoreReaderLiveScript(r.token, r.started, eventstore.ReaderHTTPPort), env)
}

func TestTheReaderStartScriptHandsTheTokenToTheReader(t *testing.T) {
	t.Parallel()
	r := newReaderTokenRig(t)
	const token = "example-header.example-payload.example_signature-0"
	r.issue(t, token, readerTokenIssued)
	out, err := r.start(t)
	require.NoError(t, err, out)
	seen, err := os.ReadFile(r.seen)
	require.NoError(t, err)
	require.Equal(t, token+"\nrun\n/etc/legion/reader/redpanda-connect.yaml\n", string(seen),
		"the reader runs with its own arguments and the token as its NATS password, not the one the environment held")
	started, err := os.ReadFile(r.started)
	require.NoError(t, err)
	require.Equal(t, strconv.Itoa(readerTokenIssued)+"\n", string(started), "the script records the time of the token file the symlink names")
}

func TestTheReaderStartScriptRefusesATokenOfAnotherForm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, token string }{
		{"an empty file", ""},
		{"a token with a space", "refused token"},
		{"a token of two lines", "refused\ntoken"},
		{"a token with a quote", "refused\"token"},
		{"a token with a dollar", "refused$token"},
		{"a token of letters alone", "refusedtoken"},
		{"a token of two parts", "refused.token"},
		{"a token of four parts", "refused.token.of.four"},
		{"a token with an empty part", "refused..token"},
		{"a token with a dot first", ".refused.token"},
		{"a token with a dot last", "refused.token."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newReaderTokenRig(t)
			r.issue(t, row.token, readerTokenIssued)
			out, err := r.start(t)
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, out)
			require.Contains(t, out, "holds no token of a JWT's form")
			if row.token != "" {
				require.NotContains(t, out, row.token, "the refusal does not echo the file")
			}
			require.NoFileExists(t, r.seen, "the reader never starts")
		})
	}
	t.Run("no token file", func(t *testing.T) {
		t.Parallel()
		r := newReaderTokenRig(t)
		out, err := r.start(t)
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, out)
		require.NoFileExists(t, r.seen, "the reader never starts")
	})
}

func TestTheReaderLivenessProbeFailsOnceTheTokenIsRenewed(t *testing.T) {
	t.Parallel()
	r := newReaderTokenRig(t)
	r.issue(t, "first.token.a", readerTokenIssued)
	out, err := r.live(t)
	require.Error(t, err, "before the reader starts there is no record, and the probe fails: %s", out)

	out, err = r.start(t)
	require.NoError(t, err, out)
	out, err = r.live(t)
	require.NoError(t, err, out)
	pinged, err := os.ReadFile(r.pinged)
	require.NoError(t, err)
	require.Equal(t, "-q\n-T\n4\n-O\n/dev/null\nhttp://127.0.0.1:"+strconv.Itoa(eventstore.ReaderHTTPPort)+"/ping\n", string(pinged))

	out, err = r.live(t, "FAKE_PING_EXIT=1")
	require.Error(t, err, "a reader that does not answer its ping fails the probe as before: %s", out)

	r.issue(t, "second.token.b", readerTokenIssued+2880)
	out, err = r.live(t)
	require.Error(t, err, "the kubelet renewed the token after the reader read it")
	require.Contains(t, out, "the NATS token was renewed after the reader started")
	require.NoFileExists(t, r.pinged, "the probe fails before it asks the reader")

	out, err = r.start(t)
	require.NoError(t, err, out)
	seen, err := os.ReadFile(r.seen)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(seen), "second.token.b\n"), "the restarted reader signs in with the renewed token: %q", seen)
	out, err = r.live(t)
	require.NoError(t, err, out)
}

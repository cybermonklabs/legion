package streams_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/testnatscallout"
)

// serviceHub starts a lone server behind the NATS auth service of a broker whose
// BROKER_NATS_STREAMS_OPERATOR_MADE is on, with options, which lists one service, entry, and admits
// token as its account's, and returns the server's URL and a connection of an admin. Its store takes
// testnats.LargeFileStoreLimit, which holds the byte limits of the topology table's streams.
func serviceHub(t *testing.T, entry, token string, options ...testnatscallout.Option) (string, *natsgo.Conn) {
	t.Helper()
	const account = "system:serviceaccount:example-ns:example-service"
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	everything := []string{">"}
	_, url := testnats.LargeFileStoreLimit.StartConfig(t,
		testnats.CalloutAuthorization(keys, testnats.StaticUser{NKey: adminKey, Publish: everything, Subscribe: everything}),
		[]string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
	seeds := t.TempDir()
	require.NoError(t, keys.WriteSeeds(seeds))
	services, err := config.ParseNATSServices(entry+"="+account, boot.Settings{})
	require.NoError(t, err)
	protected, err := calloutinventory.Of(services, nil)
	require.NoError(t, err)
	issued := time.Now()
	deps := natscallout.Deps{StreamsOperatorMade: true, ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
		if raw != token {
			return identity.Caller{}, errors.New("not the service's token")
		}
		return identity.Caller{Account: identity.Account{Kind: kubernetes.Kind, Address: account}, IssuedAt: issued, Expiry: issued.Add(time.Hour)}, nil
	}}
	for _, option := range options {
		option(t, &deps)
	}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs:           []string{url},
		SeedFile:       filepath.Join(seeds, "service.seed"),
		IssuerSeedFile: filepath.Join(seeds, "issuer.seed"),
		XKeySeedFile:   filepath.Join(seeds, "xkey.seed"),
		Services:       services,
		Protected:      protected,
	}, deps)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testnats.Context(t)))
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	return url, admin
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
// usage it cannot run is exit 2 naming what is missing, and check, admitted by the auth service as
// the measurement job, fails naming a missing stream and is clean once every declared stream is made.
func TestTheStreamsCommandWords(t *testing.T) {
	for name, args := range map[string][]string{
		"no NATS URL":               {"--token-file", "x"},
		"no credential":             {"--nats-url", "nats://127.0.0.1:1"},
		"a replica count past five": {"--nats-url", "nats://127.0.0.1:1", "--token-file", "x", "--replicas", "6"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := run(t, args...)
			require.Equal(t, 2, code, "%s", stderr)
			require.Contains(t, stderr, "usage:")
		})
	}

	t.Run("check", func(t *testing.T) {
		url, admin := serviceHub(t, "measure/-/*", "measure-token")
		token := writeFile(t, "token", "measure-token\n")
		code, stdout, stderr := run(t, "--nats-url", url, "--token-file", token)
		require.Equal(t, 1, code, "%s%s", stdout, stderr)
		require.Contains(t, stdout, "FAIL "+bus.Stream+": missing")
		js, err := admin.JetStream()
		require.NoError(t, err)
		makeDeclaredOn(t, admin, js, streamset.Settings{})
		measure, _ := streamset.Find(streamset.Declared(streamset.Settings{}), streamset.MeasureStream)
		_, err = js.AddStream(&measure.Config)
		require.NoError(t, err)
		code, stdout, stderr = run(t, "--nats-url", url, "--token-file", token)
		require.Equal(t, 0, code, "%s%s", stdout, stderr)
		require.Equal(t, "CLEAN\n", stdout)
	})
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

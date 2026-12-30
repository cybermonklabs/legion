package writerhold

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A flag value that holds an nkey seed is refused before anything reads it, naming the flag and
// never the value (flagerr.Parse), and --nats is such a flag: `hold set`, `streams update` and
// `streams census` given a seed as --nats, whole or inside a URL's user info, exit 2 naming --nats,
// and print no part of the seed. The control is --nats as a flags.Func, whose String() is always
// "", so the seed check never saw what --nats was given and each run went on to its other checks.
func TestASeedGivenAsNatsIsRefusedUnechoed(t *testing.T) {
	seed, _ := testnats.User(t)
	words := map[string]func(args []string, stdout, stderr *bytes.Buffer) int{
		"hold set": func(args []string, stdout, stderr *bytes.Buffer) int {
			return Command(context.Background(), append([]string{actionSet}, args...), stdout, stderr, Deps{})
		},
		"streams update": func(args []string, stdout, stderr *bytes.Buffer) int {
			return StreamsCommand(context.Background(), append([]string{"update"}, args...), stdout, stderr, Deps{})
		},
		"streams census": func(args []string, stdout, stderr *bytes.Buffer) int {
			return StreamsCommand(context.Background(), append([]string{"census"}, args...), stdout, stderr, Deps{})
		},
	}
	for word, command := range words {
		for name, value := range map[string]string{
			"the seed whole":         seed,
			"the seed as a password": (&url.URL{Scheme: "nats", User: url.UserPassword("operator", seed), Host: "hub.internal.example:4222"}).String(),
		} {
			t.Run(word+", "+name, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				code := command([]string{"--nats", value, "--reason", "r"}, &stdout, &stderr)
				out := stdout.String() + stderr.String()
				require.NotContains(t, out, seed[:20], "%s printed the seed", word)
				require.Equal(t, 2, code, "%s with a seed as --nats: %s", word, out)
				require.Contains(t, stderr.String(), "--nats: an nkey seed, which is never an argument")
			})
		}
	}
}

// `hold release` and `hold abort` dial the hub to remove barrier keys before their row moves.
// Without --nats each command is a usage error, 2, naming --nats, before anything opens.
// The control is a command that takes no --nats, which opens the broker's routes.
func TestHoldReleaseAndAbortTakeNats(t *testing.T) {
	for _, action := range []string{actionAbort, actionRelease} {
		t.Run(action, func(t *testing.T) {
			opened := false
			deps := Deps{Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
				opened = true
				return nil, errors.New("the broker's routes, which a usage error never opens")
			}}
			var stdout, stderr bytes.Buffer
			code := Command(context.Background(), append([]string{action, "--hold", "h", "--reason", "r"}, commonArgs...), &stdout, &stderr, deps)
			require.Equal(t, 2, code, "%s with no --nats: %s%s", action, stdout.String(), stderr.String())
			require.Contains(t, stderr.String(), "--nats is required")
			require.False(t, opened, "%s with no --nats opened the broker's routes", action)
		})
	}
}

// The broker's token is read from --token-file at each request, and a file that cannot be read is
// refused naming neither its path nor the OS error that quotes it, as the operator's NATS connect
// reads the same flag (natscred.ServiceFile): a token pasted as the flag's value sits in the path.
// The control is tokenFromFile, whose error printed "read the token file <path>: open <path>: …".
func TestTheBrokerTokenFilesPathIsNotPrinted(t *testing.T) {
	public, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "eyJhbGciOiJSUzI1NiJ9.a-pasted-token")
	records, err := openRecords(context.Background(), HubFlags{BrokerURL: "http://127.0.0.1:1", TokenFile: path,
		VerifyKeys: base64.RawURLEncoding.EncodeToString(public)}, false, nil)
	require.NoError(t, err)
	_, err = records.Row(context.Background())
	require.Error(t, err)
	require.Contains(t, err.Error(), "--token-file", "the refusal names the flag")
	require.False(t, strings.Contains(err.Error(), "a-pasted-token"), "the refusal printed the token file's path: %v", err)
}

// The hold's probe presents the operator's own token, read from --token-file at each dial, so a
// token the kubelet rewrites mid-hold is the one the next dial presents. A file that cannot be read
// is UNKNOWN before any dial, naming the flag and not the file's path.
func TestTheProbePresentsTheOperatorsTokenFileAtEachDial(t *testing.T) {
	path := filepath.Join(t.TempDir(), "operator-token")
	op := NewOperator(HubFlags{TokenFile: path}, factsHost{})
	var presented []string
	op.probeDial = func(_ context.Context, _, token string) error {
		presented = append(presented, token)
		return nil
	}
	err := op.Probe(context.Background(), "nats://hub")
	var unknown *Unknown
	require.ErrorAs(t, err, &unknown, "a probe with no token file")
	require.ErrorContains(t, err, "--token-file")
	require.NotContains(t, err.Error(), path)
	for _, token := range []string{"first", "rewritten"} {
		require.NoError(t, os.WriteFile(path, []byte(token+"\n"), 0o600))
		require.NoError(t, op.Probe(context.Background(), "nats://hub"))
	}
	require.Equal(t, []string{"first", "rewritten"}, presented)
}

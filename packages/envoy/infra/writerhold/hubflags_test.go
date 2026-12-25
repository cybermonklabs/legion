package writerhold

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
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

// `hold prepare` dials the hub to read the live sessions' builds before its row move, and `hold
// release` and `hold abort` to remove barrier keys before theirs. A hub-restore abort also
// reconciles the daemon stores on an operator connection.
// Without --nats each command is a usage error, 2, naming --nats, before anything opens.
// The control is a command that takes no --nats, which opens the broker's routes.
func TestHoldPrepareReleaseAndAbortTakeNats(t *testing.T) {
	for action, args := range map[string][]string{
		actionPrepare: {"--workflow", string(holdrecord.WorkflowHubRestore)},
		actionAbort:   {"--hold", "h"},
		actionRelease: {"--hold", "h"},
	} {
		t.Run(action, func(t *testing.T) {
			opened := false
			deps := Deps{Records: func(context.Context, HubFlags, bool) (*holdrecord.Client, error) {
				opened = true
				return nil, errors.New("the broker's routes, which a usage error never opens")
			}}
			var stdout, stderr bytes.Buffer
			code := Command(context.Background(), slices.Concat([]string{action, "--reason", "r"}, args, commonArgs), &stdout, &stderr, deps)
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

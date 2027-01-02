package serversbuild_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const (
	programVariable = "NATS_SERVER_PROGRAM"

	keptAccount  = "  EXAMPLE_KEPT {}\n"
	streamImport = `      {"stream": {"account": "EXAMPLE_A", "subject": "_INBOX.example-reply.machine-9.>"}}` + "\n"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

type difference struct{ name, from, to, said string }

var differences = []difference{
	{"an account too few", keptAccount, "", `lacks the account "EXAMPLE_KEPT"`},
	{"a crossing between two accounts", streamImport, "", `"EXAMPLE_B" lacks 1 stream import`},
	{"a mapping of a subject", `"example.project-7.new"`, `"example.project-7.newer"`, `"EXAMPLE_A" lacks 1 mapping of the file, has 1`},
	{"an account too many", "accounts {\n", "accounts {\n  EXAMPLE_NEW {}\n", `has the account "EXAMPLE_NEW"`},
}

func replacedOnce(t *testing.T, text, from, to string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(text, from), "%q stands once in the file", from)
	return strings.Replace(text, from, to, 1)
}

func logProgram(t *testing.T, path string) {
	t.Helper()
	file, err := os.Open(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, file.Close()) }()
	hash := sha256.New()
	_, err = io.Copy(hash, file)
	require.NoError(t, err)
	t.Logf("nats-server %s, SHA-256 %x", path, hash.Sum(nil))
}

type census struct{ seed, user string }

func (c census) text(t *testing.T) string {
	t.Helper()
	steps := natslayout.Steps()
	layout, err := os.ReadFile(filepath.Join("..", "core", "testdata", "authorization-"+string(steps[len(steps)-1])+".golden"))
	require.NoError(t, err)
	grant := natsgrant.HoldCensus()
	rules := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
	user := fmt.Sprintf("  \"$SYS\" {\n    users: [\n      { nkey: %q, permissions: %s }\n    ]\n  }\n", c.user, rules.Config())
	text := replacedOnce(t, string(layout), "accounts {\n", "accounts {\n"+user+keptAccount+accountgatetest.Accounts)
	return replacedOnce(t, text, "auth_users: [", fmt.Sprintf("auth_users: [%q, ", c.user))
}

type hub struct {
	*accountgatetest.Hub
	file   string
	census *nats.Conn
}

func start(t *testing.T, program string, c census, file string) hub {
	t.Helper()
	h := hub{Hub: accountgatetest.StartProgram(t, program, file), file: file}
	for i, name := range accountgatetest.Members {
		t.Logf("%s reports %s", name, version(t, h.MonitorURL(i)))
	}
	conn, err := nats.Connect(h.ClientURL(0), testnats.SeedOption(t, c.seed), nats.CustomInboxPrefix(natsgrant.HoldCensusInbox),
		nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	h.census = conn
	h.Write(file)
	return h
}

func version(t *testing.T, monitor string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, monitor+"/varz", nil)
	require.NoError(t, err)
	answer, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer func() { require.NoError(t, answer.Body.Close()) }()
	var server struct {
		Version   string `json:"version"`
		GitCommit string `json:"git_commit"`
	}
	require.NoError(t, json.NewDecoder(answer.Body).Decode(&server))
	require.NotEmpty(t, server.Version, "the version that the server reports")
	return "version " + server.Version + ", commit " + server.GitCommit
}

func (h hub) signedIn(t *testing.T) (digest string, err error) {
	t.Helper()
	wait := 150 * time.Millisecond
	return natsproof.Compare(testwait.Context(t), natsproof.Hub{
		Servers: accountgatetest.Members,
		File:    func(context.Context) ([]byte, error) { return []byte(h.file), nil },
		Read: func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
			read, err := natscensus.ReadAccounts(ctx, h.census, natscensus.Options{Servers: accountgatetest.Members, Wait: wait})
			if errors.Is(err, natscensus.ErrServerSilent) {
				wait *= 2
			}
			return read, err
		},
	}, natsproof.Look{
		Stores: []natscensus.Store{{Name: "EXAMPLE_KEPT", Subjects: []string{"example-kept.>"}}},
		Read: func(ctx context.Context) ([]natscensus.JSZ, error) {
			servers := make([]natscensus.MonitoredServer, len(accountgatetest.Members))
			for i, name := range accountgatetest.Members {
				servers[i] = natscensus.MonitoredServer{Name: name, URL: h.MonitorURL(i)}
			}
			return natscensus.ReadMonitoredStores(ctx, servers, 0)
		},
	})
}

func (h hub) byJob(t *testing.T) (digest string, err error) {
	t.Helper()
	var stdout, stderr strings.Builder
	code := accountgate.Command(testwait.Context(t), []string{"--namespace", accountgatetest.Namespace, "--statefulset", accountgatetest.StatefulSet, "--service", accountgatetest.Service}, &stdout, &stderr, h.OpenAsJob)
	if code != 0 {
		return "", errors.New(stderr.String())
	}
	words := strings.Fields(stdout.String())
	return words[len(words)-1], nil
}

var readers = map[string]func(h hub, t *testing.T) (digest string, err error){
	"signed in as the census": hub.signedIn,
	"the command of the Job":  hub.byJob,
}

func saidOfEach(refusal string) map[string]string {
	said, server := map[string]string{}, ""
	for _, part := range strings.Split(refusal, "; ") {
		for _, name := range accountgatetest.Members {
			if strings.Contains(part, strconv.Quote(name)) {
				server = name
			}
		}
		said[server] += part + "; "
	}
	return said
}

// The nats-server of go.mod. It refuses a program of the caller's, which it would leave untested.
func TestLiveAccountsPinnedServerIsComparedWithTheFile(t *testing.T) {
	t.Parallel()
	_, given := os.LookupEnv(programVariable)
	require.False(t, given, "this test runs the nats-server of go.mod: give %s to serversbuild_natslive", programVariable)
	requireComparedWithTheFile(t, cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Dir: filepath.Join("..", ".."), Target: "github.com/nats-io/nats-server/v2"}))
}

func requireComparedWithTheFile(t *testing.T, program string) {
	t.Helper()
	logProgram(t, program)
	for name, differing := range map[string][]int{"one server differs": {2}, "every server differs": {0, 1, 2}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var c census
			c.seed, c.user = testnats.User(t)
			file := accountgatetest.Named(t, c.text(t))
			h := start(t, program, c, file)
			for reader, compare := range readers {
				digest, err := compare(h, t)
				require.NoError(t, err, reader)
				require.Equal(t, h.Digest(file), digest, reader)
			}
			other := file
			for _, d := range differences {
				other = replacedOnce(t, other, d.from, d.to)
			}
			for _, server := range differing {
				h.Stop(server)
				h.Restart(server, other)
			}
			h.AwaitLeader()
			for reader, compare := range readers {
				_, err := compare(h, t)
				require.ErrorContains(t, err, natsproof.ErrDiffers.Error(), reader)
				require.NotContains(t, err.Error(), "could not compare", reader)
				said := saidOfEach(err.Error())
				for i, server := range accountgatetest.Members {
					if !slices.Contains(differing, i) {
						require.NotContains(t, err.Error(), server, reader)
						continue
					}
					for _, d := range differences {
						require.Contains(t, said[server], d.said, "%s, %s, %s", reader, server, d.name)
					}
				}
				accountgatetest.RequireNoPrivate(t, err.Error())
			}
		})
	}
}

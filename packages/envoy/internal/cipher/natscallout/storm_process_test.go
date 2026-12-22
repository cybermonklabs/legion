//go:build unix

package natscallout

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// timedDecide wraps Decide and calls observe with every decision's request, error, and elapsed
// duration, including decisions that returned an error: a decision past its budget that failed is
// still past it.
func timedDecide(observe func(req Request, err error, took time.Duration)) DecideFunc {
	return func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		began := time.Now()
		decision, err := Decide(ctx, deps, services, req)
		observe(req, err, time.Since(began))
		return decision, err
	}
}

// The restart storm (TestACalloutStormAfterAServerRestartAdmitsEveryConnection) runs its hub and
// its returning service each in a process of its own (testnats.Process): the hub as the hubprocess
// command (stormHub), and the service as this test binary run again as the helper test below,
// which checks its variable first and skips without it, so a run of the package's tests does not
// run it as a helper.
const (
	stormServiceHelper = "TestHelperProcessStormService"
	// stormServiceEnv names, in the storm service's process, the directory it reads its keys, its
	// sessions and the hub's URL from, and writes its decisions and its reporter's log to.
	stormServiceEnv = "NATSCALLOUT_STORM_SERVICE_DIR"
)

// stormHub is the storm's hub, testnats's hubprocess command, with no race detector
// (testnats.HubProcess says why): under Bazel the hubprocess_test_plain binary ENVOY_TEST_BINARIES
// names, else a host go build. That build runs with this process's environment, so -race=false
// overrides a GOFLAGS of -race.
var stormHub = cmdtest.Command{Name: "hubprocess", Dir: "../../testnats/cmd/hubprocess", Flags: []string{"-race=false"}}

// stormServiceFiles is what the storm's service process reads from its directory.
type stormServiceFiles struct {
	URL      string
	Keys     testnats.CalloutKeys
	Sessions []stormServiceSession
}

// stormServiceSession is one session as the service's introspection answers it.
type stormServiceSession struct {
	Token  string
	Answer oauthwire.Introspection
}

// stormService is the restart storm's returning service, back, in a process of its own
// (TestHelperProcessStormService). It decides as the service does, introspecting each of sessions
// as introspector does, and keeps a line for each introspection and for each decision, with how
// long the decision took and, for one that returned no error, the request's nonce, and its
// reporter's log, which decisions reads once it has stopped.
type stormService struct {
	dir     string
	process *testnats.Process
}

// startStormService starts back on the hub at url with keys' seeds and returns once its
// subscription has reached the hub, as startService does.
func startStormService(t *testing.T, url string, keys testnats.CalloutKeys, sessions []*session) *stormService {
	t.Helper()
	files := stormServiceFiles{URL: url, Keys: keys, Sessions: make([]stormServiceSession, len(sessions))}
	for index, s := range sessions {
		files.Sessions[index] = stormServiceSession{Token: s.token, Answer: s.answer}
	}
	body, err := json.Marshal(files)
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "service.json"), body, 0o600))
	process, _ := testnats.StartProcess(t, os.Args[0], stormServiceHelper, stormServiceEnv+"="+dir)
	return &stormService{dir: dir, process: process}
}

// stormDecisions is what back did, read once it has stopped: the nonce of each request it decided
// with no error, how many tokens it introspected, its slowest decision, one that returned an error
// among them, and its reporter's log.
type stormDecisions struct {
	decided      *decidedNonces
	introspected int64
	slowest      time.Duration
	log          string
}

// decisions stops back, which writes its reporter's last line, and reads what it did.
func (s *stormService) decisions(t *testing.T) stormDecisions {
	t.Helper()
	s.process.Stop(t)
	body, err := os.ReadFile(filepath.Join(s.dir, "decisions"))
	require.NoError(t, err, "read the storm service's decisions")
	read := stormDecisions{decided: newDecidedNonces()}
	for line := range strings.Lines(string(body)) {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 1 && fields[0] == "introspected":
			read.introspected++
		case len(fields) == 3 && fields[0] == "decided":
			took, err := strconv.ParseInt(fields[2], 10, 64)
			require.NoError(t, err, "a decision the storm service wrote: %q", line)
			read.decided.add(fields[1])
			read.slowest = max(read.slowest, time.Duration(took))
		case len(fields) == 2 && fields[0] == "failed":
			took, err := strconv.ParseInt(fields[1], 10, 64)
			require.NoError(t, err, "a failed decision the storm service wrote: %q", line)
			read.slowest = max(read.slowest, time.Duration(took))
		default:
			require.Failf(t, "a line the storm service wrote", "%q", line)
		}
	}
	log, err := os.ReadFile(filepath.Join(s.dir, "log"))
	require.NoError(t, err, "read the storm service's log")
	read.log = string(log)
	return read
}

// TestHelperProcessStormService is no test of its own: it runs the restart storm's returning
// service in the process startStormService starts, until that process's stdin closes, and skips
// everywhere else.
func TestHelperProcessStormService(t *testing.T) {
	t.Parallel()
	dir := os.Getenv(stormServiceEnv)
	if dir == "" {
		t.Skip("runs the storm's service only in the process startStormService starts")
	}
	body, err := os.ReadFile(filepath.Join(dir, "service.json"))
	require.NoError(t, err)
	var files stormServiceFiles
	require.NoError(t, json.Unmarshal(body, &files))
	answers := make(map[string]oauthwire.Introspection, len(files.Sessions))
	for _, s := range files.Sessions {
		answers[s.Token] = s.Answer
	}
	decisions, err := os.Create(filepath.Join(dir, "decisions"))
	require.NoError(t, err)
	log, err := os.Create(filepath.Join(dir, "log"))
	require.NoError(t, err)
	var mu sync.Mutex
	lines := bufio.NewWriter(decisions)
	write := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(lines, format, args...)
	}
	deps := Deps{
		Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) {
			write("introspected\n")
			return answers[token], nil
		},
		Log: slog.New(slog.NewTextHandler(log, nil)),
	}
	decide := timedDecide(func(req Request, err error, took time.Duration) {
		if err == nil {
			write("decided %s %d\n", req.Nonce, int64(took))
		} else {
			write("failed %d\n", int64(took))
		}
	})
	service := startService(t, files.URL, files.Keys, deps, decide)
	fmt.Println(testnats.ProcessReady + "the storm's service is subscribed")
	testnats.AwaitStop()
	service.Close()
	mu.Lock()
	defer mu.Unlock()
	require.NoError(t, lines.Flush())
	require.NoError(t, decisions.Close())
	require.NoError(t, log.Close())
}

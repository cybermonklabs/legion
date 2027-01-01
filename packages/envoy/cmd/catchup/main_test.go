package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

var update = flag.Bool("update", false, "write testdata/served-series.txt from what the program serves now")

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

func TestHelpAndTheReadmeNameEverySetting(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Zero(t, run(t.Context(), []string{"--help"}, nil, &stdout, &stderr))
	require.Empty(t, stderr.String())
	readme, err := os.ReadFile("README.md")
	require.NoError(t, err)
	var listed []string
	for line := range strings.Lines(string(readme)) {
		if rest, ok := strings.CutPrefix(line, "| `ENVOY_"); ok {
			listed = append(listed, "ENVOY_"+rest[:strings.Index(rest, "`")])
		}
	}
	var settings []string
	for _, setting := range catchup.Settings() {
		settings = append(settings, setting.Name)
		require.Contains(t, stdout.String(), setting.Name)
	}
	require.Equal(t, settings, listed)
}

func TestAWrongStartNamesWhatIsWrong(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		args, environ []string
		says          string
	}{
		"no setting":       {nil, nil, "ENVOY_CATCHUP_NATS_URLS"},
		"an argument":      {[]string{"serve"}, nil, "unexpected argument"},
		"an unknown flag":  {[]string{"--port=1"}, nil, "flag provided but not defined"},
		"a missing secret": {nil, []string{"ENVOY_CATCHUP_NATS_URLS=nats://127.0.0.1:4222"}, "ENVOY_CATCHUP_NATS_TOKEN_FILE"},
	} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, run(t.Context(), row.args, row.environ, &stdout, &stderr), name)
		require.Contains(t, stderr.String(), row.says, name)
	}
}

func hub(t *testing.T, token string) string {
	t.Helper()
	entry := func(user string, grant natsgrant.Permissions) string {
		list := func(subjects []string) string { return `[ "` + strings.Join(subjects, `", "`) + `" ]` }
		return fmt.Sprintf("{ user: %q, password: %q, permissions: { publish: { allow: %s }, subscribe: { allow: %s } } }",
			user, token, list(grant.Publish), list(grant.Subscribe))
	}
	config := fmt.Sprintf("authorization { users = [\n{ user: admin, password: admin }\n%s\n%s\n] }\nno_auth_user: admin\n",
		entry(natsgrant.KindCatchupAnswer, natsgrant.CatchupAnswer()), entry(natsgrant.KindCatchupStore, natsgrant.CatchupStore()))
	_, url := testnats.StartConfig(t, config, []string{"-js"}, true)
	testnats.CreateStreamOn(t, testnats.Connect(t, url), natsgo.StreamConfig{
		Name: "KV_" + native.PresenceBucket, Subjects: []string{"$KV." + native.PresenceBucket + ".>"}, Storage: natsgo.FileStorage, Replicas: 1,
		MaxMsgsPerSubject: 1, MaxAge: time.Hour, Discard: natsgo.DiscardNew, DenyDelete: true, AllowDirect: true,
	})
	return url
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	response, err := http.Get(url)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(body)
}

func TestTheProgramServesItsHealthAndEverySeriesOfItsListAndStops(t *testing.T) {
	t.Parallel()
	const secret = "a-service-token"
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte(secret), 0o600))
	reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{})
	require.NoError(t, err, "reserve a port on every address")
	t.Cleanup(func() { _ = syscall.Close(reservation) })
	health := fmt.Sprintf("http://127.0.0.1:%d", port)
	environ := []string{
		"ENVOY_CATCHUP_NATS_URLS=" + hub(t, secret), "ENVOY_CATCHUP_NATS_TOKEN_FILE=" + token,
		fmt.Sprintf("ENVOY_CATCHUP_HEALTH_PORT=%d", port),
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	logs, code := &logtest.Buffer{}, make(chan int, 1)
	go func() { code <- run(ctx, nil, environ, io.Discard, logs) }()
	testwait.Until(t, "the program to be ready or to end", func() (string, bool) {
		status, body := get(t, health+"/readyz")
		return body + logs.String(), status == http.StatusOK || len(code) > 0
	})
	require.Empty(t, code, "the program ended before it was ready, its log:\n%s", logs)
	status, _ := get(t, health+"/healthz")
	require.Equal(t, http.StatusOK, status)
	_, body := get(t, health+"/metrics")
	var served []string
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		switch sample, _, _ := strings.Cut(line, " "); {
		case strings.HasPrefix(line, "# TYPE "):
			served = append(served, line)
		case strings.Contains(sample, `outcome="`):
			served = append(served, sample)
		}
	}
	slices.Sort(served)
	require.NotEmpty(t, served, "/metrics answered\n%s", body)
	file := filepath.Join("testdata", "served-series.txt")
	if *update {
		require.NoError(t, os.WriteFile(file, []byte(strings.Join(served, "\n")+"\n"), 0o644))
	}
	listed, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, strings.TrimSpace(string(listed)), strings.Join(served, "\n"),
		"go test $(scripts/nats-server-stamp.sh) -run '^TestTheProgramServesItsHealthAndEverySeriesOfItsListAndStops$' ./cmd/catchup/ -update writes the list again")

	stop()
	require.Zero(t, testwait.Receive(t, "the program to stop", code), "its log:\n%s", logs)
	require.NotContains(t, logs.String(), secret)
}

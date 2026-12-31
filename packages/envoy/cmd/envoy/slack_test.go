package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/slackpost/slackposttest"
)

func TestSlackScripts(t *testing.T) {
	for _, tags := range [][]string{nil, {"testhooks"}} {
		t.Run("tags="+strings.Join(tags, ","), func(t *testing.T) {
			clitest.Scripts(t, cmdtest.Build(t, "envoy", tags...), testscript.Params{
				Dir:  filepath.Join("testdata", "slack"),
				Cmds: map[string]func(*testscript.TestScript, bool, []string){"exits": exitsCommand},
				Setup: func(env *testscript.Env) error {
					bin := filepath.Join(env.WorkDir, "broker")
					if err := os.Mkdir(bin, 0o755); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(bin, "agent-secrets"), []byte(slackposttest.BrokerScript), 0o755); err != nil {
						return err
					}
					env.Setenv("PATH", bin+":/usr/bin:/bin")
					env.Setenv("FAKE_ARGS", filepath.Join(env.WorkDir, "args"))
					return nil
				},
			})
		})
	}
}

type failedPosterOutput struct{}

func (failedPosterOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestSlackPosterSendsTheCommandUserAgentAndReportsAWriteFailure(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path+" "+r.UserAgent())
		mu.Unlock()
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"ok":true,"channel":{"is_im":false,"is_mpim":false}}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"ts":"12.34"}`)
	}))
	defer slack.Close()

	t.Setenv("SLACK_POST_BOT_TOKEN", "fixture-token")
	program := newProgram(migration)
	program.Root.Version = "7.8.9"
	program.Root.SetIn(strings.NewReader(fmt.Sprintf(`{"api":%q,"channel":"C98765432","text":"hello"}`, slack.URL)))
	program.Root.SetOut(failedPosterOutput{})
	var stderr bytes.Buffer
	program.Root.SetErr(&stderr)

	if exit := program.Run(t.Context(), []string{"slack-poster", "serve"}); exit != 1 || !strings.Contains(stderr.String(), io.ErrClosedPipe.Error()) {
		t.Errorf("exit %d, stderr %q, want exit 1 and the write error", exit, stderr.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(requests, "\n"); got != "GET /conversations.info envoy/7.8.9 (slack-poster serve)\nPOST /chat.postMessage envoy/7.8.9 (slack-poster serve)" {
		t.Errorf("requests %q, want both Slack requests with the poster's User-Agent", got)
	}
}

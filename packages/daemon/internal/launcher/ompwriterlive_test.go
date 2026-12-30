package launcher

// A live test for a scratch branch only: the real Oh My Pi over ACP under a launcher that has the session writer
// token, in the namespaces of a role, with a scripted model.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestTheRealOhMyPiOverACPWritesItsSessionUnderTheWriterCheck(t *testing.T) {
	omp := os.Getenv("LEGION_TEST_OMP")
	if omp == "" {
		t.Fatal("LEGION_TEST_OMP names no Oh My Pi")
	}
	requireRoleNamespaces(t)
	useTraceScope(t, "1\n")
	dsn := testdb.PlainDatabase(t, "legion_launcher_omp_writer_live")
	conn, err := ompsessions.ConnectURL(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if err := ompsessions.CreateTables(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	database, dialer := sessionDatabaseAt(t, dsn)
	database.ImpersonateServiceAccount, database.WriterAudience = testServiceAccount, testWriterAudience
	asked := 0
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked++
		w.Header().Set("content-type", "text/event-stream")
		for _, chunk := range []string{
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"DONE"},"finish_reason":null}]}`,
			`{"id":"c1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":10,"total_tokens":110}}`,
			"[DONE]",
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
		}
	}))
	t.Cleanup(model.Close)

	const role, generation = "a", 1
	f := newFleetDialedOf(t, Config{StopGrace: 5 * time.Second, SessionDatabase: database, SessionDialer: dialer.build}, role)
	daemon := f.role(role)
	daemon.acknowledgeWith(shimwire.LauncherHelloAck{AgentRuns: true})
	scratch := filepath.Dir(f.rolesDir)
	a := &agentLive{
		conn: daemon, log: f.stderr, private: filepath.Join(f.rolesDir, role, RolePrivateDir), roleView: filepath.Join(f.fixed, RolePrivateDir),
		state: filepath.Join(scratch, "state"), work: filepath.Join(scratch, "work"), self: ownExecutable(t),
	}
	for path, text := range map[string]string{
		filepath.Join(f.rolesDir, SessionWriterDirName, SessionWriterTokenFile): testWriterToken,
		filepath.Join(a.state, "made"):                                          "",
		filepath.Join(a.work, ".omp/agent/config.yml"):                          "{}\n",
		filepath.Join(a.work, ".omp/agent/models.yml"): "providers:\n  fake:\n    baseUrl: " + model.URL + "/v1\n    api: openai-completions\n    apiKey: none\n    models:\n" +
			"      - id: m\n        name: m\n        input: [text]\n        contextWindow: 128000\n        maxTokens: 8000\n        cost: { input: 1, output: 2, cacheRead: 1, cacheWrite: 1 }\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	order := a.order(role, generation)
	order.Argv = []string{omp, "acp"}
	order.Env = append(order.Env, "PATH="+os.Getenv("PATH"), "PGPASSWORD="+os.Getenv("PGPASSWORD"),
		"TOKIO_WORKER_THREADS=4", "RAYON_NUM_THREADS=4", "PI_WALK_WORKERS=4", "UV_THREADPOOL_SIZE=4",
		ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
		ompsessions.DSNFileVariable+"="+filepath.Join(generationDir(a.roleView, generation), ompsessions.DSNFileName))
	order.Agent.Program, order.Agent.Executable, order.Agent.Model = shimwire.AgentProgramOhMyPi, omp, "fake/m"
	if result := a.conn.start(order); !result.OK {
		t.Fatalf("the start of the real Oh My Pi: %q; the launcher's log:\n%s", result.Error, a.log.String())
	}
	conversation := a.conversation(t)
	if answer, ok := a.prompt(t, generation, conversation, "Say DONE.").(launcherwire.TurnStarted); !ok {
		t.Fatalf("the message was answered %#v, want a started turn; the launcher's log:\n%s", answer, a.log.String())
	}
	ended := a.turnEnd(t)
	t.Logf("the end of the turn: %+v; the model was asked %d times; the proxy dialed %d times", ended.End, asked, dialer.dials())
	if ended.End.Reason != "completed" || !strings.Contains(ended.End.Model, "m") || ended.End.CostUSD <= 0 {
		t.Errorf("the end of the turn is %+v, want it completed, with its model and its cost", ended.End)
	}
	log := a.log.String()
	if strings.Contains(log, "refused a connection") {
		t.Errorf("the proxy refused a connection of the agent:\n%s", log)
	}
	if !strings.Contains(log, "with the launcher's writer token") {
		t.Errorf("the proxy did not serve with the writer token:\n%s", log)
	}
	t.Logf("the launcher's log:\n%s", log)
}

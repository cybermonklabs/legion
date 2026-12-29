package main

import (
	"context"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/access"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/gateway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/tools"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
)

func TestNoTodoTool(t *testing.T) {
	t.Parallel()
	isTodo := func(name string) bool {
		name = strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(name))
		return strings.Contains(name, "todo")
	}
	reg, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if names := reg.Allowed(nil); len(names) == 0 {
		t.Fatal("the built-in tool registry returned no tools")
	} else {
		for _, name := range names {
			if isTodo(name) {
				t.Errorf("the harness exposes a to-do tool: %s", name)
			}
		}
	}
	golden, err := os.ReadFile(treeGolden)
	if err != nil {
		t.Fatal(err)
	}
	for _, tree := range []string{treeOf(newHarnessRoot(io.Discard, io.Discard)), string(golden)} {
		found := false
		for line := range strings.SplitSeq(tree, "\n") {
			path, _, _ := strings.Cut(line, "\t")
			if sub, ok := strings.CutPrefix(path, "legion-harness "); ok {
				found = true
				if isTodo(sub) {
					t.Errorf("the harness exposes a to-do command: %s", path)
				}
			}
		}
		if !found {
			t.Fatal("the command tree returned no harness subcommands")
		}
	}

	dsn := testdb.Database(t, "harness_interfaces")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	log, err := sessionlog.Open(ctx, dsn, sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	if _, err := log.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	g, err := gateway.New(ctx, log, gateway.Options{Agent: "default", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	const tokenText = "harness-interface-test-token"
	served := make(chan error, 1)
	go func() {
		served <- g.Serve(ctx, ln, []access.Caller{{Actor: event.Person("client@example.com"), Token: []byte(tokenText)}})
	}()
	t.Cleanup(func() { cancel(); <-served })
	ext := legionacp.Extensions()
	if len(ext.Methods) == 0 {
		t.Fatal("the Legion extension inventory returned no methods")
	}
	for _, name := range append(ext.Methods, ext.Notifications...) {
		if isTodo(name) {
			t.Errorf("the harness exposes a to-do method: %s", name)
		}
	}
	token := writeFile(t, "token", tokenText+"\n")
	args := []string{"client", "--connect", ln.Addr().String(), "--token-file", token, "--legion"}
	const newSession = `session/new {"cwd":"/w","mcpServers":[]}`
	if code, _, stderr := harnessRun(t, append(args, newSession, `_dev.theorem.legion/state {"sessionId":"$1.sessionId"}`)...); code != 0 {
		t.Fatalf("the gateway did not serve its ACP and Legion positive controls (exit %d): %s", code, stderr)
	}
	for _, prefix := range []string{"session/", "_dev.theorem.legion/"} {
		for _, name := range []string{"todo", "todos", "todo/list", "todo/write", "todo_list", "todo_write", "todoList", "todoWrite"} {
			method := prefix + name
			_, stdout, stderr := harnessRun(t, append(args, method+` {}`)...)
			got := clientMessages(t, stdout)
			if len(got) == 0 {
				t.Fatalf("the gateway did not answer %s: %s", method, stderr)
			}
			if last := got[len(got)-1]; last.Error == nil || last.Error.Code != -32601 {
				t.Errorf("the harness exposes a to-do method: %s answered %+v", method, last)
			}
		}
	}
}

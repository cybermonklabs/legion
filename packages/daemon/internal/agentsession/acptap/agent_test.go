package acptap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const agentEnv = "ACPTAP_TEST_AGENT"

func TestMain(m *testing.M) {
	if role := os.Getenv(agentEnv); role != "" {
		os.Exit(testAgent(role))
	}
	os.Exit(m.Run())
}

func testAgent(role string) int {
	in := bufio.NewReader(os.Stdin)
	switch role {
	case "echo":
		if _, err := io.Copy(os.Stdout, in); err != nil {
			return 1
		}
	case "respond":
		for {
			line, err := in.ReadBytes('\n')
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if json.Unmarshal(line, &req) == nil && req.ID != nil && req.Method != "" {
				fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":{}}`+"\n", req.ID)
			}
			if err != nil {
				return 0
			}
		}
	case "stderr":
		fmt.Fprintln(os.Stderr, "log line")
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"x"}`)
		_, _ = io.Copy(io.Discard, in)
	case "exit3":
		return 3
	case "block":
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","method":"started"}`)
		time.Sleep(time.Hour)
	default:
		fmt.Fprintf(os.Stderr, "no test agent role %q\n", role)
		return 2
	}
	return 0
}

func agentCommand(t *testing.T, role string) []string {
	t.Helper()
	if err := agentCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return []string{"env", agentEnv + "=" + role, os.Args[0]}
}

func agentCopyRefusal() error {
	if role := os.Getenv(agentEnv); role != "" {
		return fmt.Errorf("this process has %s=%s, so a test started it as a test agent, but it runs the tests: this build of the tests has no TestMain that runs the agent, and a copy started here would run the tests again", agentEnv, role)
	}
	return nil
}

func TestAProcessStartedAsTheTestAgentStartsNoCopy(t *testing.T) {
	t.Setenv(agentEnv, "")
	if err := agentCopyRefusal(); err != nil {
		t.Fatalf("with %s empty: %v, want no refusal", agentEnv, err)
	}
	t.Setenv(agentEnv, "echo")
	if err := agentCopyRefusal(); err == nil || !strings.Contains(err.Error(), agentEnv+"=echo") {
		t.Fatalf("with %s=echo: %v, want a refusal that names it", agentEnv, err)
	}
}

func TestACopyStartedAsTheTestAgentRunsAsTheAgent(t *testing.T) {
	t.Parallel()
	argv := append(agentCommand(t, "echo"), "-h")
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin = strings.NewReader("echoed\n")
	out, err := cmd.Output()
	if err != nil || string(out) != "echoed\n" {
		t.Fatalf("a copy started as the echo agent with -h: %v, stdout %q, want exit 0 and %q", err, out, "echoed\n")
	}
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func readLog(t *testing.T, path string) []Record {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []Record
	for line := range bytes.Lines(data) {
		var r Record
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		records = append(records, r)
	}
	if len(records) == 0 {
		t.Fatalf("the log %s holds no record", path)
	}
	return records
}

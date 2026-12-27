//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const rankClientsDriver = "packages/claude-envoy/tests/delivery-rank-clients.ts"

var rankClientForms = []string{"next-issue", "delivery-rank-project", "delivery-rank-keys"}

var rankClientNames = map[string]string{
	"codex": "the Codex plugin's dispatch tool",
	"cli":   "the session's own dispatch command",
}

type rankClientSend struct {
	Client  string   `json:"client"`
	Form    string   `json:"form"`
	Args    []string `json:"args"`
	Exit    *int     `json:"exit"`
	IsError bool     `json:"is_error"`
	Output  string   `json:"output"`
	Stderr  string   `json:"stderr"`
	Failure string   `json:"failure"`
}

type rankClientsReport struct {
	Sends []rankClientSend `json:"sends"`
}

func (p *deliveryRankProof) clients() {
	board := p.board()
	a := board.project("A", 1)
	a3 := a.file("A3: P1 at place 30", 1, nil)
	a2 := a.file("A2: P2 at place 20", 2, nil)
	a1 := a.file("A1: P3 at place 10", 3, nil)
	board.order(a1, a2, a3)
	a.todo(a1, a2, a3)
	sent := []string{a3.Key, a2.Key, a1.Key}
	answer, _ := board.across(bearing(board.server.token), sent...)
	board.ordered(answer, []scratchIssue{a1, a2, a3}, nil)
	want := answer.keys()

	out, code := (cliShell{t: p.t, dir: p.t.TempDir(), session: scratchSession,
		base: board.server.base, token: board.server.token}).bun([]string{"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0"},
		filepath.Join(p.root, rankClientsDriver), append([]string{a.cfg.Project}, sent...)...)
	var report rankClientsReport
	if err := json.Unmarshal(out.stdout, &report); code != 0 || err != nil {
		p.t.Fatalf("%s: exit %d (%v), stdout %q, stderr %q", rankClientsDriver, code, err, out.stdout, out.stderr)
	}
	if len(report.Sends) != 2*len(rankClientForms) {
		p.t.Fatalf("%s reports %d sends, want %d: %s", rankClientsDriver, len(report.Sends), 2*len(rankClientForms), out.stdout)
	}
	for i, send := range report.Sends {
		client, form := "codex", rankClientForms[i%len(rankClientForms)]
		if i >= len(rankClientForms) {
			client = "cli"
		}
		if send.Client != client || send.Form != form {
			p.t.Fatalf("send %d of %s is %s %s, want %s %s", i+1, rankClientsDriver, send.Client, send.Form, client, form)
		}
		got, err := rankClientOrder(form, send.Output)
		if send.Failure != "" || send.Exit == nil || *send.Exit != 0 || send.IsError || err != nil || !slices.Equal(got, want) {
			p.t.Fatalf("%s: dispatch %s: exit %s, tool error %t, failure %q, order %v (%v); printed %q, stderr %q; want exit 0 and Dispatch's order %v",
				rankClientNames[client], strings.Join(send.Args, " "), rankClientExit(send.Exit), send.IsError, send.Failure, got, err, send.Output, send.Stderr, want)
		}
		p.note("%s: dispatch %s exits 0 and prints %v, Dispatch's order: %s", rankClientNames[client], strings.Join(send.Args, " "), got, rankClientPrinted(send.Output))
	}
	p.codexToolTest()
}

func rankClientOrder(form, output string) ([]string, error) {
	switch form {
	case "next-issue":
		return strings.Fields(output), nil
	case "delivery-rank-project":
		var decision struct {
			Bands  []dispatch.RankBand `json:"bands"`
			Unread *json.RawMessage    `json:"unread"`
		}
		if err := json.Unmarshal([]byte(output), &decision); err != nil {
			return nil, err
		}
		if decision.Unread != nil || len(decision.Bands) != 1 || decision.Bands[0].Band != "all" || len(decision.Bands[0].Returned) != 0 {
			return nil, fmt.Errorf("the decision is no one band of new starts")
		}
		return decision.Bands[0].Starting, nil
	default:
		var across rankAcross
		if err := json.Unmarshal([]byte(output), &across); err != nil {
			return nil, err
		}
		if across.Unread != nil {
			return nil, fmt.Errorf("the answer is unread: %s", across.Unread.Reason)
		}
		return across.keys(), nil
	}
}

func rankClientExit(exit *int) string {
	if exit == nil {
		return "none"
	}
	return strconv.Itoa(*exit)
}

func rankClientPrinted(output string) string {
	var compact bytes.Buffer
	if json.Compact(&compact, []byte(output)) == nil {
		return compact.String()
	}
	return strings.Join(strings.Fields(output), " ")
}

var rankBunCount = regexp.MustCompile(`(?m)^\s*(\d+) (pass|fail|skip|todo)$`)

func (p *deliveryRankProof) codexToolTest() {
	p.t.Helper()
	dir := p.t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		p.t.Fatal(err)
	}
	args := []string{"test", "--timeout=150000", "--preload", "@legion/test-fixtures/row-deadline", "tests/codex-dispatch-tool.test.ts"}
	bun, err := hosttool.Path("bun")
	if err != nil {
		p.t.Fatalf("packages/claude-envoy's tests/codex-dispatch-tool.test.ts runs under bun: %v", err)
	}
	cmd := exec.CommandContext(testwait.Context(p.t), bun, args...)
	cmd.WaitDelay = time.Second
	cmd.Dir = filepath.Join(p.root, "packages", "claude-envoy")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + testtmp.Dir(p.t, "codex-dispatch-e2e-00000000/s/p.sock"),
		"XDG_CONFIG_HOME=" + filepath.Join(dir, "config"),
		"XDG_STATE_HOME=" + filepath.Join(dir, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
	}
	out, err := cmd.CombinedOutput()
	counts := map[string]int{}
	for _, match := range rankBunCount.FindAllStringSubmatch(string(out), -1) {
		n, _ := strconv.Atoi(match[1])
		counts[match[2]] = n
	}
	if err != nil || counts["fail"] != 0 || counts["pass"] == 0 {
		p.t.Fatalf("bun %s in packages/claude-envoy: %v, %d pass, %d fail, %d skip:\n%s", strings.Join(args, " "), err, counts["pass"], counts["fail"], counts["skip"], out)
	}
	p.note("bun %s in packages/claude-envoy exits 0: %d pass, %d fail, %d skip, %d todo", strings.Join(args, " "), counts["pass"], counts["fail"], counts["skip"], counts["todo"])
}

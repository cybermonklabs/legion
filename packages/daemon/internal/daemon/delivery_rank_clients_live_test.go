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

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// c-clients: the Codex plugin's dispatch tool and a session whose AskGate runs in block mode each
// send dispatch next-issue and both forms of dispatch delivery-rank to the branch's Dispatch, and
// each prints the order of Dispatch's answer across projects. Each command only reads, so neither
// gate refuses or holds it. The driver (rankClientsDriver) makes the six sends and one gated write
// in the AskGate session, and reports what each printed; this step judges them.

// rankClientsDriver is the driver, from the repository root.
const rankClientsDriver = "packages/claude-envoy/tests/delivery-rank-clients.ts"

// rankClientForms are the three reads each client sends, in the driver's order: next-issue, the
// project form of delivery-rank with the keys as new starts, and its keys-only form.
var rankClientForms = []string{"next-issue", "delivery-rank-project", "delivery-rank-keys"}

// rankClientNames names each client of the driver's report.
var rankClientNames = map[string]string{
	"codex":   "the Codex plugin's dispatch tool",
	"askgate": "the session whose AskGate runs in block mode",
}

// rankClientSend is one send of the driver's report: Output is the tool's text before its
// `[exit N]` line for the Codex tool, and the command's standard output for the AskGate session.
// Exit is null where the send never ended, as Failure then says.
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
	Probe rankClientSend   `json:"probe"`
}

// rankAskgateRefusal is what the CLI prints where a block-mode AskGate refuses a gated write that
// no marker was minted for (dispatch-cli.ts).
const rankAskgateRefusal = "was not called: AskGate is on for this session"

// clients is c-clients: three todo issues of A at three places, filed against the board order
// and each priority against it too, read through both clients and compared with Dispatch's answer
// across projects, which the shared agent token the clients present reads.
func (p *deliveryRankProof) clients() {
	board := p.board()
	a := board.project("A", 1)
	a3 := a.file("A3: P1 at place 30", 1, nil)
	a2 := a.file("A2: P2 at place 20", 2, nil)
	a1 := a.file("A1: P3 at place 10", 3, nil)
	board.order(a1, a2, a3)
	a.todo(a1, a2, a3)
	// The clients send the keys in an order other than Dispatch's, so an echo of them fails.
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
			client = "askgate"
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
	probe := report.Probe
	if probe.Client != "askgate" || probe.Exit == nil || *probe.Exit != 1 || !strings.Contains(probe.Output, rankAskgateRefusal) {
		p.t.Fatalf("%s: dispatch %s: exit %s, failure %q, stdout %q, stderr %q; want exit 1 and the refusal %q, which shows the record is live",
			rankClientNames["askgate"], strings.Join(probe.Args, " "), rankClientExit(probe.Exit), probe.Failure, probe.Output, probe.Stderr, rankAskgateRefusal)
	}
	p.note("%s refuses the gated write dispatch %s with no marker, exit 1: %s", rankClientNames["askgate"], strings.Join(probe.Args, " "), strings.TrimSpace(probe.Output))
	p.codexToolTest()
}

// rankClientOrder is the order of keys a send of form printed: next-issue's lines, the one band
// of the project form's decision, whose new starts Dispatch orders, or the keys-only form's order.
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

// rankClientPrinted is what a send printed, on one line: compacted where it is JSON.
func rankClientPrinted(output string) string {
	var compact bytes.Buffer
	if json.Compact(&compact, []byte(output)) == nil {
		return compact.String()
	}
	return strings.Join(strings.Fields(output), " ")
}

// rankBunCount is one count of a bun test summary line (" 52 pass").
var rankBunCount = regexp.MustCompile(`(?m)^\s*(\d+) (pass|fail|skip|todo)$`)

// codexToolTest runs the Codex dispatch tool's own test file, which holds DISPATCH_TOOL_COMMANDS
// to every subcommand the bundled dispatch.js lists, with the package's own command for one file
// (packages/claude-envoy/README.md, "Local checks"). Beside the preloads of the package's
// bunfig.toml, which a bare `bun test` loads too, that command (package.json's `test` script) adds
// --timeout=150000, the file's guard, and --preload @legion/test-fixtures/row-deadline, whose row
// mark the file's settled waits end by: a bare `bun test` of the file gets Bun's 5 s and no row
// mark. Nothing of the proof's environment reaches it but PATH and TMPDIR; it turns the transpiler
// cache off with the same BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 that the step gives the driver.
func (p *deliveryRankProof) codexToolTest() {
	p.t.Helper()
	dir := p.t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		p.t.Fatal(err)
	}
	cmd := exec.CommandContext(p.t.Context(), "bun", "run", "test", "tests/codex-dispatch-tool.test.ts")
	cmd.Dir = filepath.Join(p.root, "packages", "claude-envoy")
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + os.TempDir(),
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
		p.t.Fatalf("bun run test tests/codex-dispatch-tool.test.ts in packages/claude-envoy: %v, %d pass, %d fail, %d skip:\n%s", err, counts["pass"], counts["fail"], counts["skip"], out)
	}
	p.note("bun run test tests/codex-dispatch-tool.test.ts in packages/claude-envoy exits 0: %d pass, %d fail, %d skip, %d todo", counts["pass"], counts["fail"], counts["skip"], counts["todo"])
}

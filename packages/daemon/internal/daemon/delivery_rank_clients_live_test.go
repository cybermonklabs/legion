//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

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
	driver := os.Getenv("DELIVERY_RANK_CLIENT_DRIVER")
	codex := os.Getenv("DELIVERY_RANK_CODEX_ROOT")
	cli := os.Getenv("DELIVERY_RANK_CLI")
	if driver == "" || codex == "" || cli == "" {
		p.t.Fatal("c-clients requires DELIVERY_RANK_CLIENT_DRIVER, DELIVERY_RANK_CODEX_ROOT and DELIVERY_RANK_CLI from the Bun builds")
	}
	board := p.board()
	a := board.createProject(board.server, "A")
	a3 := a.file("A3: P1 at place 30", 1, nil)
	a2 := a.file("A2: P2 at place 20", 2, nil)
	a1 := a.file("A1: P3 at place 10", 3, nil)
	board.order(a1, a2, a3)
	a.todo(a1, a2, a3)
	sent := []string{a3.Key, a2.Key, a1.Key}
	want := board.ordered(board.across(sent...), []scratchIssue{a1, a2, a3})

	out, code := (cliShell{t: p.t, dir: p.t.TempDir(), session: scratchSession,
		base: board.server.base, token: board.server.token}).bun([]string{"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0"},
		driver, append([]string{codex, cli, a.cfg.Project}, sent...)...)
	var report rankClientsReport
	if err := json.Unmarshal(out.stdout, &report); code != 0 || err != nil {
		p.t.Fatalf("%s: exit %d (%v), stdout %q, stderr %q", driver, code, err, out.stdout, out.stderr)
	}
	if len(report.Sends) != 2*len(rankClientForms) {
		p.t.Fatalf("%s reports %d sends, want %d: %s", driver, len(report.Sends), 2*len(rankClientForms), out.stdout)
	}
	for i, send := range report.Sends {
		client, form := "codex", rankClientForms[i%len(rankClientForms)]
		if i >= len(rankClientForms) {
			client = "cli"
		}
		if send.Client != client || send.Form != form {
			p.t.Fatalf("send %d of %s is %s %s, want %s %s", i+1, driver, send.Client, send.Form, client, form)
		}
		got, err := rankClientOrder(form, send.Output)
		if send.Failure != "" || send.Exit == nil || *send.Exit != 0 || send.IsError || err != nil || !slices.Equal(got, want) {
			p.t.Fatalf("%s: dispatch %s: exit %s, tool error %t, failure %q, order %v (%v); printed %q, stderr %q; want exit 0 and Dispatch's order %v",
				rankClientNames[client], strings.Join(send.Args, " "), rankClientExit(send.Exit), send.IsError, send.Failure, got, err, send.Output, send.Stderr, want)
		}
		p.note("%s: dispatch %s exits 0 and prints %v, Dispatch's order: %s", rankClientNames[client], strings.Join(send.Args, " "), got, rankClientPrinted(send.Output))
	}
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

func legionPlanted95() {
	x := 95
	x = x // planted 95
	_ = x
}

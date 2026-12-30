package codex_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
)

// The rows in testdata are the session updates that codex-acp 2.18.0 sent on ACP version 1 in two runs
// on 2026-12-30, without the model's own text and reasoning: background-command.jsonl a foreground
// command, then `sleep 20; echo BGW$((6*7))7FEECE` that the model left running in the background as a
// terminal (run S4); background-jobs.jsonl a foreground command, two commands that the model detached
// with `& disown`, which kept their terminals open past the turn, and a subagent started in the
// background (run S2). The agent's prompts in both runs said to end the turn at once.
func rows(t *testing.T, name string) []acpclient.Update {
	t.Helper()
	file, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var updates []acpclient.Update
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		updates = append(updates, update(t, lines.Text()))
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return updates
}

func update(t *testing.T, params string) acpclient.Update {
	t.Helper()
	var head struct {
		Session acp.SessionId `json:"sessionId"`
		Update  struct {
			Kind string `json:"sessionUpdate"`
		} `json:"update"`
	}
	if err := json.Unmarshal([]byte(params), &head); err != nil {
		t.Fatalf("the row %s: %v", params, err)
	}
	return acpclient.Update{SessionID: head.Session, Kind: head.Update.Kind, Raw: json.RawMessage(params)}
}

func ended(program *codex.Codex, updates []acpclient.Update) []agentrun.Job {
	var jobs []agentrun.Job
	for _, u := range updates {
		if signal := program.Update(u); signal.Ended != nil {
			jobs = append(jobs, *signal.Ended)
		}
	}
	return jobs
}

func text(blocks []acp.ContentBlock) string {
	var all []string
	for _, block := range blocks {
		if block.Text != nil {
			all = append(all, block.Text.Text)
		}
	}
	return strings.Join(all, "\n")
}

type want struct {
	id    string
	holds []string
}

func check(t *testing.T, got []agentrun.Job, wanted []want, never ...string) {
	t.Helper()
	if len(got) != len(wanted) {
		t.Fatalf("got %d results %+v, want %d", len(got), got, len(wanted))
	}
	for i, w := range wanted {
		said := text(got[i].Blocks)
		if got[i].ID != w.id {
			t.Errorf("result %d has the ID %q, want %q", i, got[i].ID, w.id)
		}
		for _, part := range w.holds {
			if !strings.Contains(said, part) {
				t.Errorf("result %d lacks %q: %s", i, part, said)
			}
		}
		for _, part := range never {
			if strings.Contains(said, part) {
				t.Errorf("result %d holds %q, from a job that ended in its own turn: %s", i, part, said)
			}
		}
	}
}

func TestEachJobThatEndsAfterItsTurnGivesItsResultOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		rows  string
		want  []want
		never []string
	}{
		"a background terminal": {
			rows:  "background-command.jsonl",
			want:  []want{{"job:call_wgSLujmmHCE8beriiB84waJ1", []string{"sleep 20; echo BGW$((6*7))7FEECE", "exit code 0", "BGW427FEECE"}}},
			never: []string{"TOOLDCCE9E"},
		},
		"two detached commands and a background subagent": {
			rows: "background-jobs.jsonl",
			want: []want{
				{"job:call_2en8YsIKLoej2RkwwOebGxLT", []string{"sleep 20; echo BGW357A1A", "exit code 0", "ok"}},
				{"job:call_6ZQ30L475xtU8zYebb6hnHk0", []string{"sleep 20; echo BGW314850", "exit code 0", "STARTED"}},
				{"job:01a2c51f-3226-7030-9e94-c5110ce5f317:subagent:01a2c522-9efe-7e81-8f0a-0ab990339c84", []string{"BGW4AEA23"}},
			},
			never: []string{"TOOL199C85", "Waiting for the command"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			check(t, ended(program, rows(t, tc.rows)), tc.want, tc.never...)
		})
	}
}

func TestAReplayOfTheConversationGivesNoResult(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"background-command.jsonl", "background-jobs.jsonl"} {
		program, _ := prepare(t)
		var replay []acpclient.Update
		for _, u := range rows(t, name) {
			if u.Kind != "session_info_update" {
				replay = append(replay, u)
			}
		}
		if got := ended(program, replay); len(got) != 0 {
			t.Errorf("%s without a turn that runs gave %+v", name, got)
		}
	}
}

const root = "01a2c527-3ef7-7612-afb3-0eb6ca2fe3a7"

func status(kind string) string {
	return `{"sessionId":"` + root + `","update":{"sessionUpdate":"session_info_update","_meta":{"codex":{"threadStatus":{"type":"` + kind + `"}}}}}`
}

func command(id, title string) string {
	return `{"sessionId":"` + root + `","update":{"sessionUpdate":"tool_call","toolCallId":"` + id + `","kind":"execute","title":"` + title + `","status":"in_progress","content":[{"type":"terminal","terminalId":"` + id + `"}],"_meta":{"terminal_info":{"cwd":"/work","terminal_id":"` + id + `"}}}}`
}

func output(id, data string) string {
	quoted, _ := json.Marshal(data)
	return `{"sessionId":"` + root + `","update":{"sessionUpdate":"tool_call_update","toolCallId":"` + id + `","_meta":{"terminal_output_delta":{"data":` + string(quoted) + `,"terminal_id":"` + id + `"}}}}`
}

func exit(id, code, signal string) string {
	return `{"sessionId":"` + root + `","update":{"sessionUpdate":"tool_call_update","toolCallId":"` + id + `","status":"completed","_meta":{"terminal_exit":{"exit_code":` + code + `,"signal":` + signal + `,"terminal_id":"` + id + `"}}}}`
}

func updates(t *testing.T, params ...string) []acpclient.Update {
	t.Helper()
	var all []acpclient.Update
	for _, p := range params {
		all = append(all, update(t, p))
	}
	return all
}

func TestACommandThatEndsInALaterTurnGivesItsResult(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	got := ended(program, updates(t,
		status("active"), command("call_1", "make test"), status("idle"),
		status("active"), output("call_1", "PASS LATER7\n"), exit("call_1", "0", "null"), status("idle"),
	))
	check(t, got, []want{{"job:call_1", []string{"make test", "exit code 0", "PASS LATER7"}}})
}

func TestTheResultSaysHowACommandEndedWithoutACode(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	got := ended(program, updates(t,
		status("active"), command("call_1", "sleep 300"), command("call_2", "serve"), command("call_3", "false"), status("idle"),
		exit("call_1", "null", "null"), exit("call_2", "null", `"SIGTERM"`), exit("call_3", "1", "null"),
	))
	check(t, got, []want{{"job:call_1", []string{"sleep 300", "no exit code"}}, {"job:call_2", []string{"serve", "SIGTERM"}}, {"job:call_3", []string{"false", "exit code 1"}}})
}

func TestTheResultKeepsTheEndOfALongOutput(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	long := strings.Repeat("noise line\n", 5_000)
	got := ended(program, updates(t, status("active"), command("call_1", "make"), status("idle"),
		output("call_1", "FIRST9\n"), output("call_1", long), output("call_1", "LAST9\n"), exit("call_1", "0", "null")))
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	said := text(got[0].Blocks)
	if !strings.Contains(said, "LAST9") || strings.Contains(said, "FIRST9") || len(said) > 20_000 {
		t.Errorf("a result of %d characters, with the end %t and the start %t", len(said), strings.Contains(said, "LAST9"), strings.Contains(said, "FIRST9"))
	}
}

func TestTheUpdatesOfASubagentAreNested(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	child, nested, top := "01a2c51f-3226-7030-9e94-c5110ce5f317:subagent:01a2c522-9efe-7e81-8f0a-0ab990339c84", 0, 0
	for _, u := range rows(t, "background-jobs.jsonl") {
		program.Update(u)
		switch got := program.Nested(u); {
		case got && u.SessionID != acp.SessionId(child):
			t.Errorf("an update of the agent itself is nested: %s", u.Raw)
		case !got && u.SessionID == acp.SessionId(child):
			t.Errorf("an update of the subagent is not nested: %s", u.Raw)
		case got:
			nested++
		default:
			top++
		}
	}
	if nested == 0 || top == 0 {
		t.Errorf("%d nested and %d other updates, want some of each", nested, top)
	}
}

func TestCodexIsAskedForTheSessionsOfItsSubagents(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	if program.Capabilities().Subagents == nil {
		t.Error("the launcher does not ask Codex for the sessions of its subagents, so their ends do not come")
	}
}

package codex_test

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
		jobs = append(jobs, program.Update(u).Ended...)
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
				{"job:01a2c51f-3226-7030-9e94-c5110ce5f317:subagent:01a2c522-9efe-7e81-8f0a-0ab990339c84#msg_0481f31677d4223b016b3483d4b77c87d188537b91eb853d1e", []string{"BGW4AEA23"}},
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

// codex-acp forgets a command's terminal and how much of its output it sent when the next turn starts. The
// end then has no terminal_exit, and has the whole output again if codex-acp sent none or only a part of it
// in that turn. The first of these ends is one that codex-acp 2.18.0 sent on 2026-12-30.
func TestACommandThatEndsInALaterTurnGivesItsResult(t *testing.T) {
	t.Parallel()
	completed := func(id, more string) string {
		return `{"sessionId":"` + root + `","update":{"sessionUpdate":"tool_call_update","toolCallId":"` + id + `","name":"exec_command","status":"completed","rawOutput":{"exit_code":0}` + more + `}}`
	}
	for name, tc := range map[string]struct{ earlier, later []string }{
		"all its output in that turn": {nil, []string{output("call_1", "PASS LATER7\n"), completed("call_1", "")}},
		"all its output before that turn": {[]string{output("call_1", "PASS LATER7\n")},
			[]string{completed("call_1", `,"_meta":{"terminal_output_delta":{"data":"PASS LATER7\n","terminal_id":"call_1"}}`)}},
		"output before and in that turn": {[]string{output("call_1", "PASS LAT")},
			[]string{output("call_1", "ER7\n"), completed("call_1", `,"content":[{"type":"content","content":{"type":"text","text":"PASS LATER7\n"}}]`)}},
		"output that comes only with the end": {nil,
			[]string{completed("call_1", `,"_meta":{"terminal_output_delta":{"data":"PASS LATER7\n","terminal_id":"call_1"}}`)}},
		"a terminal that codex-acp still knows": {nil, []string{output("call_1", "PASS LATER7\n"), exit("call_1", "0", "null")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			got := ended(program, updates(t, slices.Concat(
				[]string{status("active"), command("call_1", "make test")}, tc.earlier, []string{status("idle"), status("active")}, tc.later, []string{status("idle")},
			)...))
			check(t, got, []want{{"job:call_1", []string{"make test", "exit code 0"}}})
			if said := text(got[0].Blocks); !strings.HasSuffix(said, "Its output:\n\nPASS LATER7\n") {
				t.Errorf("the result does not hold the output once: %q", said)
			}
		})
	}
}

// Codex ends the command that the model waits for when a person stops the turn, and does not wait for its end.
func TestACommandThatAStopEndsGivesNoResult(t *testing.T) {
	t.Parallel()
	ends := strings.Replace(exit("call_1", "-1", "null"), "completed", "failed", 1)
	for name, lines := range map[string][]string{
		"before the end of the turn": {ends, status("idle")},
		"after the end of the turn":  {status("idle"), ends},
		"in the next turn":           {status("idle"), status("active"), ends},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			got := ended(program, updates(t, append([]string{status("active"), command("call_1", "sleep 300")}, lines...)...))
			if len(got) != 0 {
				t.Errorf("got %+v from a command that the stop ended", got)
			}
		})
	}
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

const helper = root + ":subagent:01a2c651-0368-7912-9598-5511a953b97f"

func subagent(id, state string) string {
	return `{"sessionId":"` + root + `","update":{"sessionUpdate":"subagent_update","sessionId":"` + id + `","state":` + state + `}}`
}

func says(session, message, text string) string {
	return `{"sessionId":"` + session + `","update":{"sessionUpdate":"agent_message_chunk","messageId":"` + message + `","content":{"type":"text","text":"` + text + `"}}}`
}

const answered = `{"sessionId":"` + root + `","update":{"sessionUpdate":"usage_update","used":11894,"size":258400}}`

// Codex itself gives the model the end of a subagent in the turn that runs, and the model then goes on, maybe
// with an empty answer. Codex drops the end when a person stops that turn, and starts no turn for an end that
// comes too late for it.
func TestTheEndOfASubagentInATurnGivesItsResultOnlyWhenTheModelDidNotGoOn(t *testing.T) {
	t.Parallel()
	const runs, done = `{"state":"running"}`, `{"state":"idle","stopReason":"end_turn"}`
	started := []string{status("active"), subagent(helper, runs), says(helper, "msg_c1", "HELPER7")}
	later := append(slices.Clone(started), status("idle"), status("active"))
	for name, tc := range map[string]struct {
		before, after []string
		results       int
	}{
		"a later turn, and the model says more":                               {later, []string{says(root, "msg_2", "Got it.")}, 0},
		"a later turn, and the model calls a tool":                            {later, []string{command("call_2", "ls")}, 0},
		"a later turn that ends":                                              {later, nil, 1},
		"a later turn that ends with the message that the model was writing":  {later, []string{says(root, "msg_1", " Done.")}, 1},
		"a later turn that ends with a warning of codex-acp, which has no ID": {later, []string{says(root, "", "Warning: the model is slow.")}, 1},
		"a later turn, and the model answers with nothing":                    {later, []string{answered, answered}, 0},
		"a later turn that ends with the answer that the model was giving":    {later, []string{answered}, 1},
		"its own turn, and the model says more":                               {started, []string{says(root, "msg_2", "Got it.")}, 0},
		"its own turn that ends":                                              {started, nil, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			lines := append(slices.Clone(tc.before), says(root, "msg_1", "I look."), subagent(helper, done))
			got := ended(program, updates(t, append(append(lines, tc.after...), status("idle"), status("active"), status("idle"))...))
			if len(got) != tc.results {
				t.Fatalf("got %d results %+v, want %d", len(got), got, tc.results)
			}
			if tc.results == 1 && !strings.Contains(text(got[0].Blocks), "HELPER7") {
				t.Errorf("the result lacks what the subagent said: %s", text(got[0].Blocks))
			}
		})
	}
}

func TestEachSubagentThatTheModelDidNotHearOfGivesItsResult(t *testing.T) {
	t.Parallel()
	const runs, done = `{"state":"running"}`, `{"state":"idle","stopReason":"end_turn"}`
	program, _ := prepare(t)
	other := root + ":subagent:01a2c651-0368-7912-9598-000000000002"
	got := ended(program, updates(t, status("active"), subagent(helper, runs), subagent(other, runs),
		says(helper, "msg_c1", "HELPER7"), says(other, "msg_c2", "OTHER8"), subagent(helper, done), subagent(other, done), status("idle")))
	check(t, got, []want{{"job:" + helper + "#msg_c1", []string{"HELPER7"}}, {"job:" + other + "#msg_c2", []string{"OTHER8"}}})
}

// codex-acp cancels each subagent when a person stops the turn, and does not wait for it. The model hears
// nothing of that from Codex, but it knows of a subagent that it ended itself.
func TestASubagentThatAStopEndsIsAQuietJob(t *testing.T) {
	t.Parallel()
	const runs, cancelled, done = `{"state":"running"}`, `{"state":"idle","stopReason":"cancelled"}`, `{"state":"idle","stopReason":"end_turn"}`
	named := `{"sessionId":"` + root + `","update":{"sessionUpdate":"subagent_update","sessionId":"` + helper + `","title":"Bgw subagent 3"}}`
	quiet := []want{{"job:" + helper + "#msg_c1", []string{`The stop ended your background subagent "Bgw subagent 3" (01a2c651-0368-7912-9598-5511a953b97f),`, "Its task: Look."}}}
	for name, tc := range map[string]struct {
		lines []string
		want  []want
	}{
		"before the end of the turn":              {[]string{subagent(helper, cancelled), status("idle")}, quiet},
		"after the end of the turn":               {[]string{status("idle"), subagent(helper, cancelled)}, quiet},
		"by the model itself, which then goes on": {[]string{subagent(helper, cancelled), says(root, "msg_2", "I ended it."), status("idle")}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			task := `{"sessionId":"` + root + `","update":{"sessionUpdate":"session_message","messageId":"call_1","senderSessionId":"` + root +
				`","recipientSessionId":"` + helper + `","content":[{"type":"text","text":"Look."}]}}`
			got := ended(program, updates(t, append([]string{status("active"), subagent(helper, runs), named, task, says(helper, "msg_c1", "HALF7")}, tc.lines...)...))
			check(t, got, tc.want, "HALF7")
			for _, job := range got {
				if !job.Quiet {
					t.Errorf("%+v is not quiet, so it starts a turn after a person's stop", job)
				}
			}
			again := []string{status("active"), subagent(helper, runs), says(helper, "msg_c2", "WHOLE8"), status("idle"), subagent(helper, done)}
			got = ended(program, updates(t, again...))
			check(t, got, []want{{"job:" + helper + "#msg_c2", []string{`Your background subagent "Bgw subagent 3" (01a2c651-0368-7912-9598-5511a953b97f) ended`, "WHOLE8"}}})
			if got[0].Quiet {
				t.Error("the subagent ended by itself, and its result starts no turn")
			}
		})
	}
}

// Codex's first version of subagents tells the model only the first end of a subagent, and its second
// version each end. This subagent gets a second task, and ends again in a later turn.
func TestTheSecondEndOfASubagentInALaterTurnGivesItsResultWhenCodexDoesNotTellIt(t *testing.T) {
	t.Parallel()
	const runs, done = `{"state":"running"}`, `{"state":"idle","stopReason":"end_turn"}`
	first := want{"job:" + helper + "#msg_c1", []string{"FIRST7"}}
	tells := `{"sessionId":"` + root + `","update":{"sessionUpdate":"session_message","messageId":"amsg_1","senderSessionId":"` + helper +
		`","recipientSessionId":"` + root + `","content":[{"type":"text","text":"FIRST7"}]}}`
	for name, tc := range map[string]struct {
		told []string
		want []want
	}{
		"the first version":  {nil, []want{first, {"job:" + helper + "#msg_c2", []string{"SECOND8"}}}},
		"the second version": {[]string{tells}, []want{first}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			lines := []string{status("active"), subagent(helper, runs), says(helper, "msg_c1", "FIRST7"), status("idle"), subagent(helper, done), status("active")}
			lines = append(append(lines, tc.told...), subagent(helper, runs), says(helper, "msg_c2", "SECOND8"), status("idle"),
				status("active"), subagent(helper, done), says(root, "msg_9", "I go on."), status("idle"))
			check(t, ended(program, updates(t, lines...)), tc.want)
		})
	}
}

// codex-acp sends the state of a subagent's own subagent on the session of the first one.
func TestTheSubagentOfASubagentIsNestedAndGivesTheAgentNoResult(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	inner := root + ":subagent:01a2c651-0368-7912-9598-000000000003"
	state := func(state string) string {
		return strings.Replace(subagent(inner, state), `{"sessionId":"`+root, `{"sessionId":"`+helper, 1)
	}
	got := ended(program, updates(t, status("active"), subagent(helper, `{"state":"running"}`), state(`{"state":"running"}`),
		says(inner, "msg_i1", "INNER9"), status("idle"), state(`{"state":"idle","stopReason":"end_turn"}`)))
	if len(got) != 0 {
		t.Errorf("got %+v from the subagent of a subagent", got)
	}
	if !program.Nested(update(t, says(inner, "msg_i1", "INNER9"))) {
		t.Error("an update of the subagent of a subagent counts as one of the agent")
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

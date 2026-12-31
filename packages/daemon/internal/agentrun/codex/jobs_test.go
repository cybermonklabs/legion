package codex_test

import (
	"bufio"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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

// check compares the jobs, and what the runner says of each when the program did not tell the model. An ID
// that ends with # can go on.
func check(t *testing.T, got []agentrun.Job, wanted []want, never ...string) {
	t.Helper()
	if len(got) != len(wanted) {
		t.Fatalf("got %d results %+v, want %d", len(got), got, len(wanted))
	}
	for i, w := range wanted {
		blocks := got[i].Blocks
		if got[i].Untold != nil {
			blocks = got[i].Untold()
		}
		said := text(blocks)
		if got[i].ID != w.id && !(strings.HasSuffix(w.id, "#") && strings.HasPrefix(got[i].ID, w.id)) {
			t.Errorf("result %d has the ID %q, want %q", i, got[i].ID, w.id)
		}
		for _, part := range append([]string{"Your background " + got[i].Name + " ended"}, w.holds...) {
			if !strings.Contains(said, part) {
				t.Errorf("result %d lacks %q: %s", i, part, said)
			}
		}
		for _, part := range never {
			if strings.Contains(said, part) {
				t.Errorf("result %d holds %q: %s", i, part, said)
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
				{"job:01a2c51f-3226-7030-9e94-c5110ce5f317:subagent:01a2c522-9efe-7e81-8f0a-0ab990339c84#", []string{"subagent 01a2c522-9efe-7e81-8f0a-0ab990339c84 ended (end_turn)"}},
			},
			never: []string{"TOOL199C85", "Waiting for the command", "BGW4AEA23"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, settings := prepare(t)
			sent := rows(t, tc.rows)
			keepEnds(t, settings, sent)
			check(t, ended(program, sent), tc.want, tc.never...)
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

// keepEnds writes the ends of the commands into the conversation of the agent or subagent that started them, as Codex
// does before it says that one ended. The model waited for each command that ended in the turn that started it, so its
// call has the end for an answer.
func keepEnds(t *testing.T, settings codex.Settings, sent []acpclient.Update) {
	t.Helper()
	rows := make(map[acp.SessionId][]string)
	started := make(map[string]acp.SessionId)
	for _, u := range sent {
		var line struct {
			Update struct {
				Call   string `json:"toolCallId"`
				Status string `json:"status"`
			} `json:"update"`
		}
		if err := json.Unmarshal(u.Raw, &line); err != nil {
			t.Fatal(err)
		}
		call := line.Update.Call
		switch {
		case u.Kind == "tool_call":
			started[call] = u.SessionID
		case strings.Contains(string(u.Raw), `"threadStatus":{"type":"idle"`):
			maps.DeleteFunc(started, func(_ string, by acp.SessionId) bool { return by == u.SessionID })
		case line.Update.Status == "completed" || line.Update.Status == "failed":
			rows[u.SessionID] = append(rows[u.SessionID], `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"`+call+`","process_id":"45447"}}}`)
			if started[call] != "" {
				rows[u.SessionID] = append(rows[u.SessionID],
					`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{}","call_id":"`+call+`"}}`,
					`{"type":"response_item","payload":{"type":"function_call_output","call_id":"`+call+`","output":"Process exited with code 0"}}`)
			}
		}
	}
	for session, kept := range rows {
		thread := session[strings.LastIndexByte(string(session), ':')+1:]
		keep(t, settings, "rollout-2026-12-30T05-36-53-"+string(thread)+".jsonl", kept...)
	}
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

// The rows are as Codex writes them: the calls of the model with their answers, and the end of each command when it
// comes. Codex 0.180.0 also writes which commands run on after their first answer, where that changed. It names 16 at
// the most, also ended ones whose output the model did not collect. Codex 0.171.0 has no such list.
func TestACommandThatEndsInItsOwnTurnGivesItsResultWhenTheModelDidNotHearOfIt(t *testing.T) {
	t.Parallel()
	const (
		// The command began at 22:30:36 and ended at 22:30:40.639.
		end    = `{"timestamp":"2026-12-30T22:30:40.639Z","ordinal":46,"type":"event_msg","payload":{"type":"item_completed","thread_id":"` + root + `","item":{"type":"CommandExecution","id":"call_1","process_id":"45447","source":"unified_exec_startup","status":"completed","aggregated_output":"MARK42e1\n","exit_code":0},"started_at_ms":1798669836000,"completed_at_ms":1798669840639}}`
		runsOn = `{"45447":{"session_id":45447,"status":"Running","in_use":false}}`
		exited = `{"45447":{"status":"Exited"}}`

		runs      = `"Chunk ID: 30f1\nWall time: 1.0 seconds\nProcess running with session ID 45447\nOriginal token count: 0\nOutput:\n"`
		ends      = `"Chunk ID: 30f2\nWall time: 4.6 seconds\nProcess exited with code 0\nOriginal token count: 3\nOutput:\nMARK42e1\n"`
		closed    = `"write_stdin failed: stdin is closed for this session; rerun exec_command with tty=true to keep stdin open"`
		stopped   = `"Wall time: 4.7 seconds\naborted by user"`
		cellRuns  = `[{"type":"input_text","text":"Script running with cell ID g2:1\nWall time 1.0 seconds\nOutput:\n"}]`
		cellNames = `[{"type":"input_text","text":"Script completed\nWall time 1.0 seconds\nOutput:\n"},{"type":"input_text","text":"{\"chunk_id\":\"6f\",\"session_id\":45447,\"output\":\"\"}"}]`
		cellFails = `[{"type":"input_text","text":"Script failed\nWall time 0.2 seconds\nOutput:\n"},{"type":"input_text","text":"Error: write_stdin failed: Unknown process id 8032"}]`
		cellEnds  = `[{"type":"input_text","text":"Script completed\nWall time 4.7 seconds\nOutput:\n"},{"type":"input_text","text":"done"}]`
	)
	response := func(at, payload string) string {
		return `{"timestamp":"2026-12-30T22:30:` + at + `Z","type":"response_item","payload":` + payload + `}`
	}
	call := func(at, id, name, arguments string) string {
		return response(at, `{"type":"function_call","name":"`+name+`","arguments":`+strconv.Quote(arguments)+`,"call_id":"`+id+`"}`)
	}
	script := func(at, id, code string) string {
		return response(at, `{"type":"custom_tool_call","name":"exec","input":`+strconv.Quote(code)+`,"call_id":"`+id+`"}`)
	}
	answer := func(at, id, output string) string {
		return response(at, `{"type":"function_call_output","call_id":"`+id+`","output":`+output+`}`)
	}
	told := func(full bool, sessions string) string {
		return `{"timestamp":"2026-12-30T22:30:37.500Z","ordinal":45,"type":"world_state","payload":{"full":` + strconv.FormatBool(full) + `,"state":{"command_sessions":{"sessions":` + sessions + `}}}}`
	}
	cell := func(text string) string {
		return strings.Replace(cellEnds, `"done"`, strconv.Quote(text), 1)
	}
	prints := func(end, output string) string {
		return strings.Replace(end, `"MARK42e1\n"`, strconv.Quote(output), 1)
	}
	var (
		starts   = call("35.900", "call_1", "exec_command", `{"cmd":"make test","yield_time_ms":1000}`)
		first    = answer("37.000", "call_1", runs)
		collects = call("38.000", "call_2", "write_stdin", `{"session_id":45447,"chars":"","yield_time_ms":30000}`)
		starting = script("35.900", "call_1s", `const r = await tools.exec_command({cmd: "make test"}); text("done");`)
		earlier  = script("34.000", "call_0", `await tools.exec_command({cmd: "make lint"}); text("done");`)
		waiting  = call("38.000", "call_2", "wait", `{"cell_id":"g2:1","yield_time_ms":30000}`)
		scripted = script("38.000", "call_2", `const r = await tools.write_stdin({session_id: 45447}); text(r.output);`)
		stored   = script("38.000", "call_2", `await eval(load("poll"))(45447);`)
		variable = script("38.000", "call_2", `await eval(load("poll"))(load("tests"));`)
		another  = strings.NewReplacer("call_1", "call_0", "45447", "8032").Replace(end)
		over     = []string{status("idle")}
	)
	const (
		quoted = "All 128 checks of the \"harbour\" model passed"
		long   = "All 128 checks passed: tide, wind, crane, quay, buoy, lock, ferry, pilot, anchor, beacon, dredger, fender, gangway, hawser, jetty, keel."
	)
	for name, tc := range map[string]struct {
		rows []string
		over []string
		said bool
	}{
		"the model waited for it":                                                       {[]string{starts, end, answer("40.700", "call_1", ends)}, over, false},
		"the model waited for it, and had the answer before":                            {[]string{starts, answer("40.600", "call_1", ends), end}, over, false},
		"the model waited for it, and it printed the words of a script that runs on":    {[]string{starts, end, answer("40.700", "call_1", strings.Replace(ends, "MARK42e1", "Script running with cell ID 7", 1))}, over, false},
		"it ran on, and the model did not ask again":                                    {[]string{starts, first, end}, over, true},
		"it ended beside a longer call":                                                 {[]string{starts, end, answer("41.000", "call_1", runs)}, over, true},
		"it ended beside a longer call, with a list from before":                        {[]string{told(false, `{"8032":{"session_id":8032,"status":"Running"}}`), starts, end, answer("41.000", "call_1", runs)}, over, true},
		"the model collected the output":                                                {[]string{starts, first, collects, end, answer("40.700", "call_2", ends)}, over, false},
		"the model asked before its end":                                                {[]string{starts, first, collects, answer("39.000", "call_2", runs), end}, over, true},
		"an answer that says it runs came after its end":                                {[]string{starts, first, collects, end, answer("40.700", "call_2", runs)}, over, true},
		"the model collected the output of another one":                                 {[]string{starts, first, call("38.000", "call_2", "write_stdin", `{"session_id":8032}`), end, answer("40.700", "call_2", ends)}, over, true},
		"its input was closed":                                                          {[]string{starts, first, collects, answer("38.100", "call_2", closed), end}, over, true},
		"a stop took its answer from the model, which waited for it":                    {[]string{starts, end, answer("40.700", "call_1", stopped)}, over, false},
		"a stop took the answer to the collecting of its output":                        {[]string{starts, first, collects, end, answer("40.700", "call_2", stopped)}, over, true},
		"a script waited for it":                                                        {[]string{starting, end, answer("40.700", "call_1s", cellEnds)}, over, false},
		"a script waited for it, and printed the words of a script that runs on":        {[]string{starting, end, answer("40.700", "call_1s", strings.Replace(cellEnds, "done", "Script running with cell ID 7", 1))}, over, false},
		"a script that ran on waited for it":                                            {[]string{starting, answer("37.000", "call_1s", cellRuns), waiting, end, answer("40.700", "call_2", cellEnds)}, over, false},
		"a script that ran on waited for it, and the model did not wait for the script": {[]string{starting, answer("37.000", "call_1s", cellRuns), end}, over, true},
		"a script left it running":                                                      {[]string{starting, answer("37.000", "call_1s", cellEnds), end}, over, true},
		"a script left it running, and said so":                                         {[]string{starting, answer("37.000", "call_1s", cellNames), end}, over, true},
		"a script left it running, and a later one worked on":                           {[]string{starting, answer("37.000", "call_1s", cellEnds), script("38.000", "call_2", `await tools.exec_command({cmd: "ls"});`), end, answer("40.700", "call_2", cellEnds)}, over, true},
		"a script left it running, and an earlier one that ran on ended after it":       {[]string{earlier, answer("35.000", "call_0", cellRuns), starting, answer("37.000", "call_1s", cellEnds), waiting, end, answer("40.700", "call_2", cellEnds)}, over, true},
		"it ran on, and an earlier script that ran on ended after it":                   {[]string{earlier, answer("35.000", "call_0", cellRuns), starts, first, waiting, end, answer("40.700", "call_2", cellEnds)}, over, true},
		"one of two scripts left it running, and the other one worked on":               {[]string{earlier, starting, answer("37.000", "call_0", cellEnds), end, answer("40.700", "call_1s", cellEnds)}, over, true},
		"one of two scripts waited for it":                                              {[]string{earlier, starting, end, answer("40.700", "call_1s", cellEnds)}, over, false},
		"a script collected the output":                                                 {[]string{starts, first, scripted, end, answer("40.700", "call_2", cell("MARK42e1\n"))}, over, false},
		"a script asked before its end, and does not show it":                           {[]string{starts, first, scripted, end, answer("40.700", "call_2", cellEnds)}, over, true},
		"a script asked before its end, and says that it runs":                          {[]string{starts, first, scripted, end, answer("40.700", "call_2", cell("running"))}, over, true},
		"a script asked before its end, and shows an earlier line like the last one":    {[]string{starts, first, scripted, prints(end, "linking\nerror 7\nlinking\n"), answer("40.700", "call_2", cell("linking"))}, over, true},
		"a script asked before its end, and only Codex's words have the last line":      {[]string{starts, first, scripted, prints(end, "7\n"), answer("40.700", "call_2", cell("running"))}, over, true},
		"a script asked before its end, and does not show an output in escapes":         {[]string{starts, first, scripted, prints(end, `\u0045\u0052\u0052`), answer("40.700", "call_2", cell("running"))}, over, true},
		"a script asked after its end, and failed before that":                          {[]string{starts, first, end, script("41.000", "call_2", `for (const id of [8032, 45447]) text((await tools.write_stdin({session_id: id})).output);`), answer("41.200", "call_2", cellFails)}, over, true},
		"a script asked and answered before its end":                                    {[]string{starts, first, scripted, answer("39.000", "call_2", cellEnds), end}, over, true},

		"a stored script collected the output":                        {[]string{starts, first, stored, end, answer("40.700", "call_2", cell("MARK42e1\n"))}, over, false},
		"a stored script asked after its end":                         {[]string{starts, first, end, script("41.000", "call_2", `await eval(load("poll"))(45447);`), answer("41.010", "call_2", cell("exit code 0"))}, over, false},
		"a stored script asked, and it runs on for the model":         {[]string{starts, first, stored, end, answer("40.700", "call_2", cell(`{"session":45447,"output":"MARK42e1\n"}`))}, over, true},
		"a script names the number for another reason":                {[]string{starts, first, script("38.000", "call_2", `await tools.exec_command({cmd: "make lint LIMIT=45447 && seq 45447"});`), end, answer("40.700", "call_2", cell("MARK42e1\n"))}, over, true},
		"a script without the number shows the end":                   {[]string{starts, first, variable, prints(end, quoted+"\n"), answer("40.700", "call_2", cell(quoted))}, over, false},
		"a script without the number shows the end in JSON":           {[]string{starts, first, variable, prints(end, quoted+"\n"), answer("40.700", "call_2", cell(`{"exit_code":0,"output":`+strconv.Quote(quoted+"\n")+`}`))}, over, false},
		"a script without the number shows the end in JSON in JSON":   {[]string{starts, first, variable, prints(end, quoted+"\n"), answer("40.700", "call_2", cell(strconv.Quote(`{"exit_code":0,"output":`+strconv.Quote(quoted+"\n")+`}`)))}, over, false},
		"a script without the number shows the end of a long line":    {[]string{starts, first, variable, prints(end, long), answer("40.700", "call_2", cell(long[len(long)-110:]))}, over, false},
		"a script without the number shows an end of two commands":    {[]string{starts, first, variable, prints(another, quoted), prints(end, quoted), answer("40.700", "call_2", cell(quoted))}, over, true},
		"a script without the number shows an end that is short":      {[]string{starts, first, variable, prints(end, "ok\n"), answer("40.700", "call_2", cell("ok"))}, over, true},
		"a script without the number showed its last line before":     {[]string{starts, first, variable, answer("39.000", "call_2", cell(quoted)), prints(end, quoted)}, over, true},
		"it printed nothing, and a stored script asked":               {[]string{starts, first, stored, prints(end, ""), answer("40.700", "call_2", cell(`{"exit_code":0,"output":""}`))}, over, false},
		"it printed nothing, and a script without the number worked":  {[]string{starts, first, variable, prints(end, ""), answer("40.700", "call_2", cell("done"))}, over, true},
		"a script left it running, and named it in words of its own":  {[]string{starting, end, answer("40.700", "call_1s", cell(`{"session":45447}`))}, over, true},
		"a script left it running, and gave the number alone":         {[]string{starting, end, answer("40.700", "call_1s", cell("45447"))}, over, true},
		"a script left it running, and gave the number in a name":     {[]string{starting, end, answer("40.700", "call_1s", cell("bg_45447"))}, over, true},
		"a script left it running, and gave the number in a line":     {[]string{starting, end, answer("40.700", "call_1s", cell("started\n45447\n"))}, over, true},
		"a script left it running, and gave the number in JSON lines": {[]string{starting, end, answer("40.700", "call_1s", cell(`{"output":"started\n45447\n"}`))}, over, true},

		"the list has it as running":                         {[]string{starts, first, told(false, runsOn), end}, over, true},
		"the list has it as ended":                           {[]string{starts, first, told(false, runsOn), end, told(false, exited)}, over, false},
		"the list has it as ended, before its row":           {[]string{starts, first, told(false, runsOn), told(false, exited), end}, over, false},
		"the list let go of it when the model had it":        {[]string{starts, first, told(false, runsOn), collects, end, answer("40.700", "call_2", ends), told(false, `{"45447":null}`)}, over, false},
		"another one of the list ended":                      {[]string{starts, first, told(false, runsOn), end, told(false, `{"8032":{"status":"Exited"}}`)}, over, true},
		"only its use changed in the list":                   {[]string{starts, first, told(false, runsOn), told(false, `{"45447":{"in_use":true}}`), end}, over, true},
		"the list of a compaction has it as running":         {[]string{starts, first, told(true, runsOn), end}, over, true},
		"the list of a compaction has nothing of it":         {[]string{starts, first, told(false, runsOn), collects, end, answer("40.700", "call_2", ends), told(true, `{}`)}, over, false},
		"the list has no place for it":                       {[]string{starts, first, told(false, `{"8032":{"session_id":8032,"status":"Running"}}`), end}, over, true},
		"the list has no place for it any more":              {[]string{starts, first, told(false, runsOn), told(false, `{"45447":null}`), end}, over, true},
		"the list has no place for it, and the model had it": {[]string{starts, first, told(false, `{"8032":{"session_id":8032,"status":"Running"}}`), collects, end, answer("40.700", "call_2", ends)}, over, false},

		"Codex died":                       {[]string{starts, first, end}, nil, true},
		"nobody can read the conversation": {[]string{}, over, true},
		"a conversation without a file":    {nil, over, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, settings := prepare(t)
			const file = "rollout-2026-12-30T05-36-53-" + root + ".jsonl"
			switch {
			case len(tc.rows) > 0:
				keep(t, settings, file, tc.rows...)
			case tc.rows != nil:
				if err := os.MkdirAll(filepath.Join(settings.Home, "sessions", "2026", "12", "30", file), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if got := ended(program, updates(t, status("active"), command("call_1", "make test"), output("call_1", "MARK42e1\n"), exit("call_1", "0", "null"))); len(got) != 0 {
				t.Fatalf("in the turn, which can still tell the model: %+v", got)
			}
			if tc.over == nil {
				program.Ending(acp.PromptResponse{}, &acp.RequestError{Code: 1001, Message: "The Codex app-server was killed."})
				if waits := program.Background(); !slices.Equal(ids(waits), []string{"job:call_1"}) || waits[0].Blocks == nil {
					t.Errorf("nobody was told of the end yet, and the launcher would keep %+v, want the command with its result", waits)
				}
			}
			got := ended(program, updates(t, append(tc.over, status("active"), status("idle"))...))
			if !tc.said {
				check(t, got, nil)
				return
			}
			check(t, got, []want{{"job:call_1", []string{"make test", "exit code 0", "MARK42e1"}}})
		})
	}
}

// The rows are from two runs of codex-cli 0.171.0, the version of our image, behind codex-acp 2.18.0. In the first,
// the model collected the output of one command and waited for another. In the second, a command ended beside a
// later call, and the model answered without a word about it.
func TestTheRowsOfCodex0171SayOfWhichEndTheModelHeard(t *testing.T) {
	t.Parallel()
	conversation, err := os.ReadFile(filepath.Join("testdata", "conversation-0.171.0.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	program, settings := prepare(t)
	keep(t, settings, "rollout-2026-12-31T07-35-59-"+root+".jsonl", strings.TrimSpace(string(conversation)))
	turn := []string{status("active")}
	for _, call := range []string{"call_q4hcXn4IOynjQ6mfBwRNI39Z", "call_8XAmkJgmzOOEL14SKi4WN7pl", "call_GDfvmlnir1B91HmTiNKLB2Lm", "call_q7Kd6Dbxwebj3RFwolGGcqcT"} {
		turn = append(turn, command(call, "a command"), exit(call, "0", "null"))
	}
	got := ended(program, updates(t, append(turn, status("idle"))...))
	if want := []string{"job:call_GDfvmlnir1B91HmTiNKLB2Lm"}; !slices.Equal(ids(got), want) {
		t.Errorf("the ends %q give a result, want %q", ids(got), want)
	}
}

// codex-acp shows a command that searches, reads or lists files without a terminal and without its command
// line. The end of a search or a list has the output in the place of the exit code.
func TestACommandThatSearchesReadsOrListsGivesItsResult(t *testing.T) {
	t.Parallel()
	started := func(kind, title string) string {
		return `{"sessionId":"` + root + `","update":{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"exec_command","kind":"` + kind + `","title":"` + title + `","status":"in_progress"}}`
	}
	ended1 := func(status, raw string) string {
		return `{"sessionId":"` + root + `","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_1","name":"exec_command","status":"` + status + `","rawOutput":` + raw + `}}`
	}
	for name, tc := range map[string]struct {
		start string
		ends  []string
		holds []string
	}{
		"a search":                    {started("search", "Search for 'LATER' in tree"), []string{output("call_1", "tree/a: LATER7\n"), ended1("completed", `"tree/a: LATER7\n"`)}, []string{"Search for 'LATER' in tree", "ended.", "Its output:\n\ntree/a: LATER7\n"}},
		"a search that found nothing": {started("search", "Search for 'LATER' in tree"), []string{ended1("failed", `{"exit_code":1}`)}, []string{"exit code 1", "It wrote no output."}},
		"a search that failed":        {started("search", "Search for 'LATER' in tree"), []string{ended1("failed", `"tree/b: denied\n"`)}, []string{"ended, and failed.", "Its output:\n\ntree/b: denied\n"}},
		"a file that was read":        {started("read", "Read file 'pipe'"), []string{output("call_1", "LATER7\n"), ended1("completed", `{"exit_code":0}`)}, []string{"Read file 'pipe'", "exit code 0", "Its output:\n\nLATER7\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for when, between := range map[string][]string{"while the agent is idle": {status("idle")}, "in a later turn": {status("idle"), status("active")}} {
				program, _ := prepare(t)
				got := ended(program, updates(t, slices.Concat([]string{status("active"), tc.start}, between, tc.ends)...))
				t.Log(when)
				check(t, got, []want{{"job:call_1", tc.holds}})
			}
			program, settings := prepare(t)
			sent := updates(t, slices.Concat([]string{status("active"), tc.start}, tc.ends, []string{status("idle")})...)
			keepEnds(t, settings, sent)
			if got := ended(program, sent); len(got) != 0 {
				t.Errorf("got %+v from a command that ended in its own turn", got)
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

const (
	runs      = `{"state":"running"}`
	done      = `{"state":"idle","stopReason":"end_turn"}`
	cancelled = `{"state":"idle","stopReason":"cancelled"}`
)

// kept are the rows that Codex 0.180.0 writes about a subagent, with this time: the first row of the
// subagent's own file, the row with a result of it for the agent, and what comes after each answer of the model.
func kept(at time.Time) (child, result, answered, aborted string) {
	row := func(kind, payload string) string {
		return `{"timestamp":"` + at.UTC().Format("2006-01-02T15:04:05.000Z") + `","type":"` + kind + `","payload":` + payload + `}`
	}
	return row("session_meta", `{"id":"01a2c651-0368-7912-9598-5511a953b97f","source":{"subagent":{"thread_spawn":{"depth":1}}},"agent_path":"/root/look","multi_agent_version":"v2"}`),
		row("response_item", `{"type":"agent_message","id":"amsg_1","author":"/root/look","recipient":"/root","content":[{"type":"input_text","text":"Message Type: FINAL_ANSWER\nTask name: /root\nSender: /root/look\nPayload:\nHELPER7"}]}`),
		row("token_usage_record", `{"thread_id":"`+root+`","usage":{}}`),
		row("event_msg", `{"type":"turn_aborted","reason":"interrupted"}`)
}

// Codex itself puts the result of a subagent into the conversation, before a request to the model. The agent
// has the result when an answer, or a person's stop, came after it. Until then the launcher says that the
// subagent ended, and the result comes from Codex alone.
func TestTheEndOfASubagentIsSaidUntilTheModelHasItsResult(t *testing.T) {
	t.Parallel()
	child, result, answered, aborted := kept(time.Now().Add(time.Minute))
	_, earlier, _, _ := kept(time.Now().Add(-time.Minute))
	again := strings.Replace(result, "amsg_1", "amsg_2", 1)
	for name, tc := range map[string]struct {
		ends int
		rows []string
		said bool
	}{
		"no result yet":                                 {1, []string{answered}, true},
		"a result, and no request after it":             {1, []string{answered, result}, true},
		"a result that the model has":                   {1, []string{result, answered}, false},
		"a result in a turn that a person stopped":      {1, []string{result, aborted}, false},
		"a result, and then only a compaction":          {1, []string{answered, result, answered, compacted}, true},
		"a result that the model has, and a compaction": {1, []string{result, answered, answered, compacted}, false},
		"the result of another subagent":                {1, []string{strings.ReplaceAll(result, "/root/look", "/root/look_again"), answered}, true},
		"a message of the subagent that is no result":   {1, []string{strings.Replace(result, "FINAL_ANSWER", "MESSAGE", 1), answered}, true},
		"a result from before this run":                 {1, []string{earlier, answered}, true},
		"the second end, with one result":               {2, []string{result, answered}, true},
		"the second end, with the same row twice":       {2, []string{result, result, answered}, true},
		"the second end, with two results":              {2, []string{result, answered, again, answered}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, settings := prepare(t)
			var got []agentrun.Job
			for range tc.ends {
				got = ended(program, updates(t, status("active"), subagent(helper, runs), status("idle"), subagent(helper, done)))
			}
			if len(got) != 1 || got[0].Quiet {
				t.Fatalf("got %+v, want one end that is not quiet", got)
			}
			keep(t, settings, "rollout-2026-12-30T05-40-06-01a2c651-0368-7912-9598-5511a953b97f.jsonl", child)
			keep(t, settings, "rollout-2026-12-30T05-36-53-"+root+".jsonl", tc.rows...)
			said := text(got[0].Untold())
			if (said != "") != tc.said {
				t.Errorf("the launcher says %q, want something: %t", said, tc.said)
			}
			if strings.Contains(said, "HELPER7") {
				t.Errorf("the launcher says the result, which Codex brings itself: %q", said)
			}
		})
	}
}

func TestTheSecondTaskOfASubagentHasAnEndOfItsOwn(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	task := func() (end agentrun.Job, child, result, answered string) {
		got := ended(program, updates(t, status("active"), subagent(helper, runs), subagent(helper, done), status("idle")))
		if len(got) != 1 {
			t.Fatalf("got %+v, want one end", got)
		}
		time.Sleep(2 * time.Millisecond)
		child, result, answered, _ = kept(time.Now())
		time.Sleep(2 * time.Millisecond)
		return got[0], child, result, answered
	}
	first, child, result, answered := task()
	second, _, again, _ := task()
	if first.ID == second.ID {
		t.Errorf("both ends have the ID %q", first.ID)
	}
	keep(t, settings, "rollout-2026-12-30T05-40-06-01a2c651-0368-7912-9598-5511a953b97f.jsonl", child)
	keep(t, settings, "rollout-2026-12-30T05-36-53-"+root+".jsonl", result, answered)
	if said := text(second.Untold()); said == "" {
		t.Error("the launcher takes the result of the first task for the one of the second")
	}
	keep(t, settings, "rollout-2026-12-30T05-36-53-"+root+".jsonl", result, answered, strings.Replace(again, "amsg_1", "amsg_2", 1), answered)
	if said := text(second.Untold()); said != "" {
		t.Errorf("the launcher says %q, and the model has both results", said)
	}
}

// codex-acp cancels each subagent when a person stops the turn, and does not wait for it. Codex tells the
// model nothing of that. What comes before the end of the turn does not say that the model knows it.
func TestASubagentThatAStopEndsIsAQuietJob(t *testing.T) {
	t.Parallel()
	answered := `{"sessionId":"` + root + `","update":{"sessionUpdate":"usage_update","used":11894,"size":258400}}`
	says := `{"sessionId":"` + root + `","update":{"sessionUpdate":"agent_message_chunk","messageId":"msg_2","content":{"type":"text","text":"I look."}}}`
	named := `{"sessionId":"` + root + `","update":{"sessionUpdate":"subagent_update","sessionId":"` + helper + `","title":"Bgw subagent 3"}}`
	const name = `subagent "Bgw subagent 3" (01a2c651-0368-7912-9598-5511a953b97f)`
	for when, lines := range map[string][]string{
		"before the end of the turn":        {subagent(helper, cancelled), status("idle")},
		"after the end of the turn":         {status("idle"), subagent(helper, cancelled)},
		"before the last words of the turn": {subagent(helper, cancelled), answered, says, command("call_2", "ls"), answered, answered, status("idle")},
	} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			got := ended(program, updates(t, append([]string{status("active"), subagent(helper, runs), named}, lines...)...))
			if len(got) != 1 || !got[0].Quiet || got[0].Name != name {
				t.Fatalf("got %+v, want one quiet end of the %s", got, name)
			}
			got = ended(program, updates(t, status("active"), subagent(helper, runs), status("idle"), subagent(helper, done)))
			check(t, got, []want{{"job:" + helper + "#", []string{name}}})
			if got[0].Quiet {
				t.Error("the subagent ended by itself, and its end is quiet")
			}
		})
	}
}

// The rows are what codex-acp 2.18.0 sent on 2026-12-31, with Codex 0.180.0. It says failed of the command when the turn of
// the subagent ends, and says the true end 15 seconds later. Only the conversation of the subagent has the output.
func TestTheCommandThatASubagentLeftGivesItsTrueEnd(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	recorded := rows(t, "subagent-leaves-a-command.jsonl")
	last := len(recorded) - 1
	for _, job := range ended(program, recorded[:last]) {
		if strings.HasPrefix(job.Name, "command") {
			t.Errorf("the command runs, and the agent hears of its end: %q", text(job.Blocks))
		}
	}
	if got := program.Background(); len(got) != 1 || !strings.HasPrefix(got[0].Name, "command `sleep 15; echo W02AED0` of the subagent ") {
		t.Fatalf("the jobs that run are %+v, want the command", got)
	}
	keep(t, settings, "rollout-2026-12-30T05-36-53-01a2c651-0368-7912-9598-5511a953b97f.jsonl",
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"exec-5eababe3-bdd1-475a-aa2c-e8490f07a67a","process_id":"55368","status":"completed","aggregated_output":"W02AED0\n","exit_code":0}}}`)
	check(t, ended(program, recorded[last:]), []want{{"job:exec-5eababe3-bdd1-475a-aa2c-e8490f07a67a", []string{"with exit code 0", "Its output:\n\nW02AED0"}}})
}

// Codex does not wake a subagent for its own job, so nobody would hear of one that outlives its turn.
func TestWhatASubagentLeavesRunningIsAJobOfTheAgent(t *testing.T) {
	t.Parallel()
	inner := root + ":subagent:01a2c651-0368-7912-9598-000000000003"
	on := func(line string) string {
		return strings.Replace(line, `{"sessionId":"`+root, `{"sessionId":"`+helper, 1)
	}
	const of = " of the subagent 01a2c651-0368-7912-9598-5511a953b97f"
	for name, tc := range map[string]struct {
		starts, ends, id, name string
		row                    string
		heard                  []string
	}{
		"a command": {
			on(command("call_9", "make build")), on(exit("call_9", "0", "null")), "job:call_9", "command `make build`" + of,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"call_9","process_id":"45447"}}}`,
			[]string{`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{}","call_id":"call_9"}}`,
				`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_9","output":"Process exited with code 0"}}`},
		},
		"a subagent": {
			on(subagent(inner, runs)), on(subagent(inner, done)), "job:" + inner + "#", "subagent 01a2c651-0368-7912-9598-000000000003" + of,
			`{"timestamp":"2099-12-30T22:30:41.000Z","type":"response_item","payload":{"type":"agent_message","id":"m1","author":"/root/look/inner","content":[{"type":"input_text","text":"Message Type: FINAL_ANSWER"}]}}`,
			[]string{`{"timestamp":"2099-12-30T22:30:42.000Z","type":"token_usage_record","payload":{}}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			ended(program, updates(t, status("active"), subagent(helper, runs), status("idle"), tc.starts))
			if got := program.Background(); len(got) != 1 || !strings.HasPrefix(got[0].ID, "job:"+helper) {
				t.Fatalf("the subagent works, and the jobs are %+v, want it alone", got)
			}
			ended(program, updates(t, subagent(helper, done)))
			if got := program.Background(); len(got) != 1 || got[0].Name != tc.name {
				t.Fatalf("the subagent ended before its job, and the jobs are %+v, want the %s", got, tc.name)
			}
			check(t, ended(program, updates(t, tc.ends)), []want{{tc.id, nil}})
			if got := program.Background(); len(got) != 0 {
				t.Errorf("all ended, and the jobs are %+v", got)
			}

			for _, heard := range []bool{true, false} {
				busy, settings := prepare(t)
				ended(busy, updates(t, status("active"), subagent(helper, runs), status("idle"), tc.starts))
				if got := ended(busy, updates(t, tc.ends)); len(got) != 0 {
					t.Errorf("the subagent works, and the agent gets the result of its job: %+v", got)
				}
				rows := []string{tc.row}
				if heard {
					rows = append(rows, tc.heard...)
				}
				keep(t, settings, "rollout-2026-12-30T05-36-53-01a2c651-0368-7912-9598-5511a953b97f.jsonl", rows...)
				keep(t, settings, "rollout-2026-12-30T05-36-54-01a2c651-0368-7912-9598-000000000003.jsonl", `{"type":"session_meta","payload":{"agent_path":"/root/look/inner"}}`)
				got := ended(busy, updates(t, subagent(helper, done)))
				if told := slices.ContainsFunc(got, func(job agentrun.Job) bool { return job.Name == tc.name }); told == heard {
					t.Errorf("the subagent heard of the end of its job: %t, and the agent hears of %+v", heard, got)
				}
			}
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
		status("idle"), state(done)))
	if len(got) != 0 {
		t.Errorf("got %+v from the subagent of a subagent", got)
	}
	ended(program, updates(t, subagent(helper, done), status("active"), state(runs), status("idle")))
	if got := program.Background(); len(got) != 1 || !strings.HasPrefix(got[0].ID, "job:"+inner) {
		t.Errorf("the agent gave it a task while the first subagent rested, and the jobs are %+v", got)
	}
	ended(program, updates(t, subagent(helper, runs)))
	if got := program.Background(); len(got) != 1 || !strings.HasPrefix(got[0].ID, "job:"+helper+"#") {
		t.Errorf("it gave the first one a task while the agent rested, and the jobs are %+v", got)
	}
	if !program.Nested(update(t, `{"sessionId":"`+inner+`","update":{"sessionUpdate":"usage_update"}}`)) {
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

func ids(jobs []agentrun.Job) []string {
	var all []string
	for _, job := range jobs {
		all = append(all, job.ID)
	}
	return all
}

// The ID and the name of a job that runs are those of its end, so that the runner can put one in the place of
// the other.
func TestTheJobsThatRunOnAreThoseWhoseEndsCome(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	hear := func(lines ...string) []agentrun.Job { return ended(program, updates(t, lines...)) }
	hear(status("active"), command("call_1", "make"), command("call_2", "ls"), exit("call_2", "0", "null"))
	if got := ids(program.Background()); len(got) != 0 {
		t.Errorf("%q run on, and their turn is not over", got)
	}
	hear(subagent(helper, runs), status("idle"))
	on := program.Background()
	hear(status("active"), command("call_3", "sleep 300"))
	if got := ids(program.Background()); !slices.Equal(got, ids(on)) {
		t.Errorf("in the next turn %q run on, want %q", got, ids(on))
	}
	got := hear(exit("call_1", "0", "null"), subagent(helper, done))
	slices.SortFunc(got, func(a, b agentrun.Job) int { return strings.Compare(a.ID, b.ID) })
	if len(on) != 2 || !slices.EqualFunc(on, got, func(a, b agentrun.Job) bool { return a.ID == b.ID && a.Name == b.Name }) {
		t.Errorf("%+v ran on, and the ends of %+v came", on, got)
	}
	if left := ids(program.Background()); len(left) != 0 {
		t.Errorf("%q still run on", left)
	}
}

// codex-acp ends the turn that runs with an error of its own when Codex dies. Before that it says failed of each
// command that this turn started, and unknown of each subagent, also of one that ended before. That one alone can
// also have left Codex's memory.
func TestTheDeathOfCodexIsSaidOnceAndTakesItsJobs(t *testing.T) {
	t.Parallel()
	const unknown = `{"state":"unknown"}`
	fails := func(code int) func(*codex.Codex) {
		return func(program *codex.Codex) {
			program.Ending(acp.PromptResponse{}, &acp.RequestError{Code: code, Message: "error"})
		}
	}
	for name, tc := range map[string]struct {
		before []string
		fails  func(*codex.Codex)
		after  []string
		died   bool
		lost   int
	}{
		"in a turn": {[]string{status("active"), command("call_2", "sleep 300")}, fails(1001), []string{status("active")}, true, 3},
		"in a turn, whose command failed first": {[]string{status("active"), command("call_2", "sleep 300"),
			`{"sessionId":"` + root + `","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_2","status":"failed"}}`}, fails(1001), []string{status("active")}, true, 3},
		"in a turn, and Codex does not start again": {[]string{status("active"), command("call_2", "sleep 300")}, func(program *codex.Codex) {
			fails(1001)(program)
			fails(1001)(program)
		}, []string{status("active")}, true, 3},
		"while a subagent runs":                   {nil, fails(0), []string{subagent(helper, unknown)}, true, 2},
		"another error of a turn":                 {[]string{status("active")}, fails(-32603), []string{status("active")}, false, 0},
		"a subagent that ended leaves the memory": {[]string{subagent(helper, done)}, fails(0), []string{subagent(helper, unknown)}, false, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := prepare(t)
			ended(program, updates(t, slices.Concat([]string{status("active"), command("call_1", "make"), subagent(helper, runs), status("idle")}, tc.before)...))
			tc.fails(program)
			ran := program.Background()
			if len(ran) == 0 {
				t.Error("no job runs any more, and nobody was told of the death")
			}
			if slices.ContainsFunc(ran, func(job agentrun.Job) bool { return job.Blocks != nil }) {
				t.Errorf("a job that ran has a result: %+v", ran)
			}
			var died []bool
			var lost []agentrun.Job
			for _, u := range updates(t, append(tc.after, status("idle"))...) {
				signal := program.Update(u)
				died, lost = append(died, signal.Died), append(lost, signal.Lost...)
			}
			if want := []bool{tc.died, false}; !slices.Equal(died, want) {
				t.Fatalf("the updates say %v that Codex died, want %v", died, want)
			}
			if len(lost) != tc.lost {
				t.Errorf("the jobs that Codex took with it are %+v, want %d", lost, tc.lost)
			}
			if runs := len(program.Background()) > 0; runs == tc.died {
				t.Errorf("a job runs on: %t, and Codex died: %t", runs, tc.died)
			}
			if got := ended(program, updates(t, exit("call_1", "0", "null"))); len(got) > 0 == tc.died {
				t.Errorf("the end of the command gives %+v, and Codex died: %t", got, tc.died)
			}
		})
	}
}

// The results that came before the death of Codex do not count for a subagent that works again after it.
func TestAfterTheDeathOfCodexASubagentCountsFromAnew(t *testing.T) {
	t.Parallel()
	program, settings := prepare(t)
	ended(program, updates(t, status("active"), subagent(helper, runs), status("idle"), subagent(helper, done)))
	program.Ending(acp.PromptResponse{}, &acp.RequestError{Code: 1001})
	time.Sleep(2 * time.Millisecond)
	got := ended(program, updates(t, status("active"), subagent(helper, runs), status("idle"), subagent(helper, done)))
	child, result, answered, _ := kept(time.Now().Add(time.Minute))
	keep(t, settings, "rollout-2026-12-30T05-40-06-01a2c651-0368-7912-9598-5511a953b97f.jsonl", child)
	keep(t, settings, "rollout-2026-12-30T05-36-53-"+root+".jsonl", result, answered)
	if len(got) != 1 {
		t.Fatalf("got %+v, want one end", got)
	}
	if said := text(got[0].Untold()); said != "" {
		t.Errorf("the launcher says %q, and the model has the only result that can come", said)
	}
}

func TestTheEndOfAFailedSubagentNamesItsError(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
	got := ended(program, updates(t, status("active"), subagent(helper, runs), status("idle"),
		subagent(helper, `{"state":"idle","stopReason":"refusal","error":{"message":"no credits"}}`)))
	check(t, got, []want{{"job:" + helper + "#", []string{"(refusal: no credits)"}}})
}

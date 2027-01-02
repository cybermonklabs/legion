package codex

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
)

const (
	longestTitle = 4000
	endedByCodex = -1
)

// Unanswered reads the newest file of the conversation. Codex answers a shell command that takes long while the command
// still runs, and asks for the rest with write_stdin or with a script. So a command has its answer when its end is in
// the file after the call, and a question about it is no call of its own. Codex gives the number of an ended process again.
func (c *Codex) Unanswered(id string) ([]journal.Call, error) {
	type line struct {
		Payload struct {
			Type      string          `json:"type"`
			Call      string          `json:"call_id"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Script    string          `json:"input"`
			Output    json.RawMessage `json:"output"`
			Item      struct {
				Process string `json:"process_id"`
				Code    *int   `json:"exit_code"`
			} `json:"item"`
		} `json:"payload"`
	}
	type made struct {
		journal.Call
		row      int
		script   bool
		answered bool
		runs     []string
	}
	files, err := c.files(id)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	var calls []*made
	read, ended := 0, make(map[string]int)
	cells, asks := make(map[string]string), make(map[string]string)
	_, err = rows.Read(files[len(files)-1], 0, turn, func(line line) bool {
		read++
		switch row := line.Payload; row.Type {
		case "task_started":
			calls = nil
		case "item_completed":
			if row.Item.Process != "" && (row.Item.Code == nil || *row.Item.Code != endedByCodex) {
				ended[row.Item.Process] = read
			}
		case "function_call", "custom_tool_call":
			if cell := waits.FindStringSubmatch(row.Arguments); cell != nil {
				asks[row.Call] = cells[cell[1]]
			} else if row.Name != "write_stdin" {
				calls = append(calls, &made{row: read, Call: journal.Call{ID: row.Call, Title: title(row.Name, row.Arguments, row.Script)}, script: row.Script != ""})
			}
		case "function_call_output", "custom_tool_call_output":
			said, id := string(row.Output), cmp.Or(asks[row.Call], row.Call)
			at := slices.IndexFunc(calls, func(call *made) bool { return call.ID == id })
			if cell := runsOn.FindStringSubmatch(said); cell != nil {
				cells[cell[1]] = id
			} else if at >= 0 && !stops.MatchString(said) {
				leaves := commandLeaves
				if calls[at].script {
					leaves = scriptLeaves
				}
				calls[at].answered = true
				for _, process := range all(leaves, said) {
					if !slices.ContainsFunc(calls, func(call *made) bool { return slices.Contains(call.runs, process) }) {
						calls[at].runs = append(calls[at].runs, process)
					}
				}
			}
		}
		return true
	})
	var open []journal.Call
	for _, call := range calls {
		if !call.answered || slices.ContainsFunc(call.runs, func(process string) bool { return ended[process] < call.row }) {
			open = append(open, call.Call)
		}
	}
	return open, err
}

func title(tool, arguments, script string) string {
	var input struct {
		Command string `json:"cmd"`
	}
	_ = json.Unmarshal([]byte(arguments), &input)
	text := cmp.Or(input.Command, tool)
	if script != "" {
		text = tool + ": " + script
	}
	if len(text) > longestTitle {
		text = strings.ToValidUTF8(text[:longestTitle], "") + "…"
	}
	return text
}

var (
	turn          = []string{`"type":"task_started"`, `"type":"CommandExecution"`, `"type":"function_call`, `"type":"custom_tool_call`}
	commandLeaves = regexp.MustCompile(`^(?:\[\{"type":"input_text","text":)?"(?:Chunk ID: \w+\\n)?Wall time: [\d.]+ seconds\\nProcess running with session ID (\d+)`)
	scriptLeaves  = regexp.MustCompile(`session_id\\*"\s*:\s*(\d+)`)
)

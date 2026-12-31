package codex

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

type row struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Type    string `json:"type"`
		ID      string `json:"id"`
		Author  string `json:"author"`
		Role    string `json:"role"`
		Content []part `json:"content"`
		Passed  struct {
			Kinds []string `json:"content_item_kinds"`
		} `json:"internal_chat_message_metadata_passthrough"`
		Item struct {
			ID      string            `json:"id"`
			Client  string            `json:"client_id"`
			Content []json.RawMessage `json:"content"`
		} `json:"item"`
	} `json:"payload"`
}

const lostPicture = "images."

var picture = part{Type: "input_image"}

type part struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Shows reads each file of the conversation, because Codex begins a new one when a message is taken back. Codex
// writes two rows for a message, and only the second one has the ID under which it came.
func (c *Codex) Shows(id string, sent []string) (agentrun.Shown, error) {
	files, err := c.files(id)
	var shown agentrun.Shown
	for i := 0; i < len(files) && err == nil; i++ {
		here, before := false, shown.Read
		var there []string
		_, err = rows.Read(files[i], 0, marks, func(line row) bool {
			item := line.Payload.Item
			if item.Client != "" {
				there = append(there, item.Client)
			}
			switch {
			case slices.Contains(sent, item.Client):
				here, before = true, false
				shown = agentrun.Shown{ID: item.Client, Message: item.ID, Blocks: len(item.Content)}
			case line.Type == "compacted":
				shown.Read = before
			case line.seen():
				before, shown.Read = shown.Read, shown.Read || here
			}
			return true
		})
		if err == nil && here {
			err = c.disk.Keep(files[i], shown.ID, slices.Values(there))
		}
	}
	if err != nil {
		return agentrun.Shown{}, err
	}
	return shown, nil
}

// Size is the number of the blocks: the adapter makes one of each.
func (*Codex) Size(blocks []acp.ContentBlock) int { return len(blocks) }

// seen says whether the model saw each message that is in the conversation before this row. At the end of a
// turn, Codex writes what waits and asks the model nothing more, so a message alone does not say it. The answer
// to a request after it does say it, and so does a person's stop after it: the request that was stopped had the
// message, or else the next one has it. But the request right before the row of a compaction only wrote the summary,
// and the agent does nothing on it.
func (r row) seen() bool {
	return r.Type == "token_usage_record" || r.Payload.Type == "turn_aborted"
}

// Place looks only into the newest file and after its last compaction. The model can still see an older
// message, and the runner then gives it the whole message again.
func (c *Codex) Place(id string, sought agentrun.Sought) (agentrun.Place, error) {
	files, err := c.files(id)
	if err != nil || len(files) == 0 {
		return agentrun.Place{}, err
	}
	var place agentrun.Place
	_, err = rows.Read(files[len(files)-1], 0, marks, func(line row) bool {
		switch {
		case line.Type == "compacted":
			place = agentrun.Place{}
		case line.is(sought):
			place = agentrun.Place{Row: line.Payload.ID}
		case place.Row != "" && line.isMessage():
			place.Later++
		}
		return true
	})
	return place, err
}

func (c *Codex) files(id string) ([]string, error) {
	paths := []string{filepath.Join(c.settings.Home, "sessions")}
	for range []string{"year", "month", "day", "file"} {
		var below []string
		for _, path := range paths {
			names, err := rolefile.ReadNames(path)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR) {
				continue
			}
			if err != nil {
				return nil, err
			}
			for _, name := range names {
				below = append(below, filepath.Join(path, name))
			}
		}
		paths = below
	}
	return slices.DeleteFunc(paths, func(path string) bool {
		name := filepath.Base(path)
		return !strings.HasPrefix(name, "rollout-") || !strings.Contains(name, "-"+id) || !strings.HasSuffix(name, ".jsonl")
	}), nil
}

func (r row) isMessage() bool {
	kinds := r.Payload.Passed.Kinds
	return r.Type == "response_item" && r.Payload.Role == "user" && len(kinds) > 0 &&
		(strings.HasPrefix(kinds[0], "user.") || strings.HasPrefix(kinds[0], lostPicture))
}

func (r row) content() []part {
	content := slices.Clone(r.Payload.Content)
	for i, kind := range r.Payload.Passed.Kinds {
		if i < len(content) && strings.HasPrefix(kind, lostPicture) {
			content[i] = picture
		}
	}
	return content
}

func (r row) is(sought agentrun.Sought) bool {
	switch {
	case !r.isMessage():
		return false
	case sought.ID != "":
		return r.Payload.ID == sought.ID
	}
	want := written(sought.Blocks)
	return len(want) > 0 && sought.At(r.Timestamp) && slices.Equal(r.content(), want)
}

// heard says of each job, a command that ended, whether the model heard of its end.
//
// With a request, Codex 0.180.0 tells the model which commands run on after their first answer and which of them
// ended, where that changed, and writes the same into the conversation. What this list says of a command is right.
// But it names 16 at the most, and Codex 0.171.0 has no such list. Of a command that no list names, the answers that
// the model got say it (answer.tells).
//
// Codex writes the end of a command before it says that it ended. So one is missing here only when it had no such
// end, or when nobody can read the conversation. But the answer that has the end can come before that row, so the
// ends are read first.
func (c *Codex) heard(agent string, jobs []agentrun.Job) map[string]bool {
	type line struct {
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			Full  bool  `json:"full"`
			Began int64 `json:"started_at_ms"`
			Ended int64 `json:"completed_at_ms"`
			Item  struct {
				ID      string `json:"id"`
				Process string `json:"process_id"`
				Output  string `json:"aggregated_output"`
			} `json:"item"`
			State struct {
				Commands struct {
					Sessions map[string]*struct {
						Status string `json:"status"`
					} `json:"sessions"`
				} `json:"command_sessions"`
			} `json:"state"`
			Type      string          `json:"type"`
			Call      string          `json:"call_id"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Script    string          `json:"input"`
			Output    json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	files, err := c.files(agent)
	read := func(marks []string, visit func(line)) {
		for i := 0; i < len(files) && err == nil; i++ {
			_, err = rows.Read(files[i], 0, marks, func(line line) bool {
				visit(line)
				return true
			})
		}
	}
	ends, heard := make(map[string]*end), make(map[string]bool)
	read([]string{`"type":"CommandExecution"`}, func(line line) {
		if item := line.Payload.Item; item.ID != "" {
			output := flat(item.Output)
			ends[jobID(item.ID)] = &end{process: item.Process, began: time.UnixMilli(line.Payload.Began), ended: time.UnixMilli(line.Payload.Ended), output: output, last: output[max(0, len(output)-60):]}
		}
	})
	for _, job := range jobs {
		if ends[job.ID] != nil {
			heard[job.ID] = false
		}
	}
	list, calls, scripts := make(map[string]string), make(map[string]call), make(map[string]call)
	read(commands, func(line line) {
		row := line.Payload
		if row.Full {
			clear(list)
		}
		for process, command := range row.State.Commands.Sessions {
			if command == nil {
				delete(list, process)
			} else if command.Status != "" {
				list[process] = command.Status
			}
		}
		made := call{job: jobID(row.Call)}
		switch row.Type {
		case "custom_tool_call":
			made.script, made.asks = line.Timestamp, all(argument, row.Script)
			for job := range heard {
				if e := ends[job]; e.by != job && !made.script.After(e.began) {
					e.by = made.job
				}
			}
			calls[row.Call] = made
		case "function_call":
			if e := ends[made.job]; e != nil {
				e.by = made.job
			}
			if cell := waits.FindStringSubmatch(row.Arguments); cell != nil {
				made = scripts[cell[1]]
			} else if row.Name == "write_stdin" {
				made.asks = all(process, row.Arguments)
			}
			calls[row.Call] = made
		case "function_call_output", "custom_tool_call_output":
			said := string(row.Output)
			if cell := runsOn.FindStringSubmatch(said); cell != nil {
				scripts[cell[1]] = calls[row.Call]
				break
			}
			a := answer{call: calls[row.Call], at: line.Timestamp, said: said}
			if !a.script.IsZero() {
				a.completed, a.said = completes.MatchString(said), words(row.Output)
				a.flat = flat(a.said)
			}
			for job, told := range heard {
				heard[job] = told || a.tells(job, ends)
				if e := ends[job]; !a.script.IsZero() && !a.script.After(e.began) && !a.at.Before(e.began) && a.at.Before(e.ended) {
					e.by = ""
				}
			}
		}
	})
	if err != nil {
		return nil
	}
	for job := range heard {
		if status := list[ends[job].process]; status != "" {
			heard[job] = status == "Exited"
		}
	}
	return heard
}

// wrote gives the output of a command from the row of its end.
func (c *Codex) wrote(agent, call string) (output string) {
	type ending struct {
		Payload struct {
			Item struct {
				ID     string `json:"id"`
				Output string `json:"aggregated_output"`
			} `json:"item"`
		} `json:"payload"`
	}
	files, err := c.files(agent)
	for i := 0; i < len(files) && err == nil; i++ {
		_, err = rows.Read(files[i], 0, []string{`"type":"CommandExecution"`}, func(line ending) bool {
			if line.Payload.Item.ID == call {
				output = line.Payload.Item.Output
			}
			return true
		})
	}
	return output
}

// end is the end of a command. By is the call that started it: one of its own, or else the last script that began
// before it. It is empty when a script that can have started it answered while it ran, because scripts can run side
// by side, and that one may have left it running. Output is flat, and last is its end.
type end struct {
	process      string
	began, ended time.Time
	by           string
	output, last string
}

// call is a call of the model. Script is the time when it began, if it is a script. Asks are the processes whose
// output it collects: for a script, each number that it gives to a function, whose name can be the model's own.
type call struct {
	job    string
	script time.Time
	asks   []string
}

// answer is the last answer of a call. A script that runs on has it with a later call, which waits for the script.
// Said is the answer as it is in the conversation, or for a script its own words, and flat are these words flat.
// Completed says of a script that it did not fail, and that nobody stopped it.
type answer struct {
	call
	at         time.Time
	completed  bool
	said, flat string
}

// tells says whether this answer told the model of the end of a command. The answer to the command's own call says
// that it runs on, that it ended, or that a person's stop took it from the model, which waited for it. The one to a call
// that collects its output says that it ended, or that the call failed. Both can come some milliseconds before the end.
//
// What a script answers are the model's own words, and they know of the end only if they come after it. If they name
// the process, the command runs on for the model, even beside its output. If not, the model had the end from the script
// that started the command, or that asked for its output after the end and completed. One that asked before the end can
// answer with what the command said while it ran, so it must show the end of the output. A script can also have the
// number from a variable. Then the end of the output alone says it, but only a long one that no other command printed,
// because many builds end alike.
func (a answer) tells(job string, ends map[string]*end) bool {
	e := ends[job]
	asks := slices.Contains(a.asks, e.process)
	switch {
	case a.script.IsZero():
		return (a.job == job || asks && strings.Contains(a.said, "Process exited with code")) && !slices.Contains(all(process, a.said), e.process)
	case a.at.Before(e.ended):
		return false
	case a.job == e.by || asks && a.completed && !a.script.Before(e.ended):
	case !asks && len(e.last) < 20 || !strings.Contains(a.flat, e.last):
		return false
	case !asks:
		for other, o := range ends {
			if other != job && strings.Contains(o.output, e.last) {
				return false
			}
		}
	}
	// The pattern is slow on a long answer, and most answers do not have the number.
	return !strings.Contains(a.said, e.process) || !slices.Contains(all(number, a.said), e.process)
}

// flat takes the white space and the control characters out of a text, and what JSON writes for them, however often
// one JSON is inside another. So the end of an output looks the same in the answer of each script that shows it.
func flat(text string) string {
	var kept strings.Builder
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\\':
			for i+1 < len(text) && text[i+1] == '\\' {
				i++
			}
			if next := text[i+1:]; strings.HasPrefix(next, "u000") || strings.HasPrefix(next, "u001") {
				i += 5
			} else if next != "" && strings.IndexByte("bfnrt", next[0]) >= 0 {
				i++
			}
		case c > ' ' && c != 0x7f:
			kept.WriteByte(c)
		}
	}
	return kept.String()
}

// words gives what a script itself answered, without the lines of Codex in front of it.
func words(output json.RawMessage) string {
	var whole string
	if json.Unmarshal(output, &whole) != nil {
		whole = text(output)
	}
	if _, own, found := strings.Cut(whole, "\nOutput:\n"); found {
		return own
	}
	return whole
}

// all gives the first group of each match.
func all(pattern *regexp.Regexp, text string) (groups []string) {
	for _, match := range pattern.FindAllStringSubmatch(text, -1) {
		groups = append(groups, match[1])
	}
	return groups
}

// knows says whether the model has this many results of a subagent from after since, as the agent's own
// files show it. Codex puts such a result into the conversation as a row whose author is the subagent's path,
// which the first row of the subagent's own file gives.
func (c *Codex) knows(agent, thread string, since time.Time, ends int) bool {
	own, err := c.files(thread)
	if err != nil || len(own) == 0 {
		return false
	}
	type head struct {
		Payload struct {
			Path string `json:"agent_path"`
		} `json:"payload"`
	}
	var path string
	_, err = rows.Read(own[0], 0, []string{`"type":"session_meta"`}, func(first head) bool {
		path = first.Payload.Path
		return false
	})
	if err != nil || path == "" {
		return false
	}
	files, err := c.files(agent)
	waiting, seen, before := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	for _, file := range files {
		if err != nil {
			return false
		}
		_, err = rows.Read(file, 0, results, func(line row) bool {
			switch {
			case line.Type == "compacted":
				seen = before
			case line.seen():
				before = maps.Clone(seen)
				maps.Copy(seen, waiting)
			case line.Payload.Type == "agent_message" && line.Payload.Author == path && line.Timestamp.After(since) &&
				len(line.Payload.Content) > 0 && strings.HasPrefix(line.Payload.Content[0].Text, "Message Type: FINAL_ANSWER"):
				waiting[line.Payload.ID] = true
			}
			return true
		})
	}
	return err == nil && len(seen) >= ends
}

func written(blocks []acp.ContentBlock) []part {
	content := make([]part, 0, len(blocks))
	for _, block := range blocks {
		switch {
		case block.Text != nil:
			content = append(content, part{Type: "input_text", Text: block.Text.Text})
		case block.ResourceLink != nil:
			content = append(content, part{Type: "input_text", Text: link(block.ResourceLink.Name, block.ResourceLink.Uri)})
		case block.Image != nil:
			content = append(content, picture)
		case block.Resource != nil && block.Resource.Resource.TextResourceContents != nil:
			file := block.Resource.Resource.TextResourceContents
			content = append(content, part{Type: "input_text", Text: link("", file.Uri) + "\n<context ref=\"" + file.Uri + "\">\n" + file.Text + "\n</context>"})
		case block.Resource != nil && block.Resource.Resource.BlobResourceContents != nil && block.Resource.Resource.BlobResourceContents.MimeType != nil:
			content = append(content, picture)
		default:
			return nil
		}
	}
	return content
}

func link(name, uri string) string {
	path, isFile := strings.CutPrefix(uri, "file://")
	switch {
	case name != "":
		return "[@" + name + "](" + uri + ")"
	case isFile:
		return "[@" + path[strings.LastIndexByte(path, '/')+1:] + "](" + uri + ")"
	default:
		return uri
	}
}

var (
	marks    = []string{`"role":"user"`, `"type":"compacted"`, `"type":"UserMessage"`, `"type":"token_usage_record"`, `"type":"turn_aborted"`}
	results  = []string{`"type":"agent_message"`, `"type":"compacted"`, `"type":"token_usage_record"`, `"type":"turn_aborted"`}
	commands = []string{`"type":"world_state"`, `"type":"function_call`, `"type":"custom_tool_call`}
	process  = regexp.MustCompile(`session(?:_id\W+| ID )(\d+)`)
	argument = regexp.MustCompile(`[(\[,:]\s*(\d+)\b`)
	// A script can answer with the number in a name of its own, such as bg_45447.
	number = regexp.MustCompile(`(\d+)`)
	// Only at the start of an answer: a command can print these words too.
	runsOn    = regexp.MustCompile(`^(?:\[\{"type":"input_text","text":)?"Script running with cell ID ([\w:.-]+)`)
	completes = regexp.MustCompile(`^(?:\[\{"type":"input_text","text":)?"Script completed`)
	waits     = regexp.MustCompile(`"cell_id"\s*:\s*"([^"]+)"`)
)

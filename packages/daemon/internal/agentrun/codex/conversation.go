package codex

import (
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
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
		Started   int64 `json:"started_at_ms"`
		Completed int64 `json:"completed_at_ms"`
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
		here, asked, from := false, false, int64(0)
		var there []string
		visit := func(line row) bool {
			item := line.Payload.Item
			if item.Client != "" {
				there = append(there, item.Client)
			}
			switch {
			case slices.Contains(sent, item.Client):
				here, asked = true, false
				shown = agentrun.Shown{ID: item.Client, Message: item.ID, Blocks: len(item.Content)}
			case line.answers():
				asked = here
			case line.starts(), line.Type == "compacted":
				asked = false
			case line.goesOn():
				shown.Read = shown.Read || asked
			}
			return true
		}
		from, err = rows.Read(files[i], 0, marks, func(line row) bool { return visit(line) && !here })
		if err == nil && here {
			_, err = rows.Read(files[i], from, append(slices.Clone(marks), after...), visit)
		}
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

func (r row) answers() bool { return r.Type == "token_usage_record" }

func (r row) starts() bool { return r.Payload.Type == "task_started" }

func (r row) goesOn() bool {
	return strings.HasSuffix(r.Payload.Type, "_output") || r.Payload.Type == "task_complete" || r.Payload.Type == "turn_aborted"
}

func (r row) seen() bool { return r.answers() || r.Payload.Type == "turn_aborted" }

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

// Times reads each file of the conversation, as Shows does. Codex writes a row at the end of each message, thought and
// call, with when it began, and the adapter sends each of them again under the ID in that row.
func (c *Codex) Times(id string) (agentrun.Times, error) {
	files, err := c.files(id)
	times := agentrun.Times{}
	for i := 0; i < len(files) && err == nil; i++ {
		_, err = rows.Read(files[i], 0, []string{`"type":"item_completed"`}, func(line row) bool {
			ended := line.Timestamp
			if line.Payload.Completed != 0 {
				ended = time.UnixMilli(line.Payload.Completed)
			}
			began := ended
			if line.Payload.Started != 0 {
				began = time.UnixMilli(line.Payload.Started)
			}
			times.Add(line.Payload.Item.ID, began)
			times.Add(line.Payload.Item.ID, ended)
			return true
		})
	}
	return times, err
}

func (c *Codex) files(id string) ([]string, error) { return Files(c.settings.Home, id) }

const sessionsDir = "sessions"

// Files are the files of a conversation in the home of a Codex, the oldest first.
func Files(home, id string) ([]string, error) {
	if !claudelaunch.IsSessionID(id) {
		return nil, fmt.Errorf("%q is no ID of a Codex conversation", id)
	}
	paths := []string{filepath.Join(home, sessionsDir)}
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
	return slices.DeleteFunc(paths, func(path string) bool { return !Keeps(home, path, id) }), nil
}

// Keeps says whether a Codex with this home keeps the conversation in a file of this path.
func Keeps(home, path, id string) bool {
	below, inside := strings.CutPrefix(path, filepath.Join(home, sessionsDir)+"/")
	name := filepath.Base(path)
	return inside && filepath.Clean(path) == path && strings.Count(below, "/") == 3 &&
		strings.HasPrefix(name, "rollout-") && strings.Contains(name, "-"+id) && strings.HasSuffix(name, ".jsonl")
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

func (c *Codex) heard(agent string) map[string]bool {
	type line struct {
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			Full  bool  `json:"full"`
			Began int64 `json:"started_at_ms"`
			Ended int64 `json:"completed_at_ms"`
			Item  struct {
				ID      string `json:"id"`
				Process string `json:"process_id"`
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
	list, ends, calls, scripts := make(map[string]string), make(map[string]end), make(map[string]call), make(map[string]call)
	var answers []answer
	for i := 0; i < len(files) && err == nil; i++ {
		_, err = rows.Read(files[i], 0, commands, func(line line) bool {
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
			if row.Item.ID != "" {
				ends[row.Item.ID] = end{process: row.Item.Process, began: time.UnixMilli(row.Began), ended: time.UnixMilli(row.Ended)}
			}
			switch row.Type {
			case "function_call", "custom_tool_call":
				made := call{id: row.Call}
				if row.Type == "custom_tool_call" {
					made.script = line.Timestamp
				} else if cell := waits.FindStringSubmatch(row.Arguments); cell != nil {
					made = scripts[cell[1]]
				}
				if strings.Contains(row.Name+row.Script, "write_stdin") {
					made.asks = append(made.asks, all(process, row.Arguments+row.Script)...)
				}
				calls[row.Call] = made
			case "function_call_output", "custom_tool_call_output":
				said := string(row.Output)
				if cell := runsOn.FindStringSubmatch(said); cell != nil {
					scripts[cell[1]] = calls[row.Call]
					break
				}
				answers = append(answers, answer{calls[row.Call], line.Timestamp, all(process, said), strings.Contains(said, "Process exited with code"), succeeds.MatchString(said), stops.MatchString(said)})
			}
			return true
		})
	}
	if err != nil {
		return nil
	}
	heard := make(map[string]bool)
	for id, e := range ends {
		if _, direct := calls[id]; !direct {
			for _, made := range calls {
				if made.script.After(e.script) && !made.script.After(e.began) {
					e.script = made.script
				}
			}
		}
		status := list[e.process]
		heard[jobID(id)] = status == "Exited" ||
			status == "" && slices.ContainsFunc(answers, func(a answer) bool { return a.tells(id, e) })
	}
	return heard
}

type end struct {
	process              string
	began, ended, script time.Time
}

type call struct {
	id     string
	script time.Time
	asks   []string
}

type answer struct {
	call
	at      time.Time
	running []string
	exited  bool
	whole   bool
	stopped bool
}

func (a answer) tells(id string, e end) bool {
	asked := slices.Contains(a.asks, e.process)
	switch {
	case slices.Contains(a.running, e.process):
		return false
	case a.script.IsZero():
		return a.id == id || asked && a.exited
	default:
		own := a.script.Equal(e.script)
		return !a.at.Before(e.ended) && (a.whole && (asked || own) || a.stopped && own)
	}
}

func all(pattern *regexp.Regexp, text string) (groups []string) {
	for _, match := range pattern.FindAllStringSubmatch(text, -1) {
		groups = append(groups, match[1])
	}
	return groups
}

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
	waiting, seen, before, turns := make(map[string]bool), make(map[string]bool), make(map[string]bool), false
	for _, file := range files {
		if err != nil {
			return false
		}
		_, err = rows.Read(file, 0, results, func(line row) bool {
			switch {
			case line.starts():
				before, turns = maps.Clone(seen), true
			case line.Type == "compacted":
				seen = maps.Clone(before)
			case line.seen():
				if !turns {
					before = maps.Clone(seen)
				}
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
	marks    = []string{`"role":"user"`, `"type":"compacted"`, `"type":"UserMessage"`, `"type":"token_usage_record"`, `"type":"task_started"`}
	after    = []string{`_output"`, `"type":"task_complete"`, `"type":"turn_aborted"`}
	results  = []string{`"type":"agent_message"`, `"type":"compacted"`, `"type":"task_started"`, `"type":"token_usage_record"`, `"type":"turn_aborted"`}
	commands = []string{`"type":"world_state"`, `"type":"CommandExecution"`, `"type":"function_call`, `"type":"custom_tool_call`}
	process  = regexp.MustCompile(`session(?:_id\W+| ID )(\d+)`)
	runsOn   = regexp.MustCompile(`^(?:\[\{"type":"input_text","text":)?"Script running with cell ID ([\w:.-]+)`)
	succeeds = regexp.MustCompile(`^(?:\[\{"type":"input_text","text":)?"Script completed`)
	stops    = regexp.MustCompile(`^"(?:Wall time: [\d.]+ seconds\\n)?aborted by user`)
	waits    = regexp.MustCompile(`"cell_id"\s*:\s*"([^"]+)"`)
)

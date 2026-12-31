package codex

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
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
			ID string `json:"id"`
		} `json:"item"`
	} `json:"payload"`
}

const lostPicture = "images."

var picture = part{Type: "input_image"}

type part struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Shows reads each file of the conversation, because Codex begins a new one when a message is taken back.
func (c *Codex) Shows(id string, sought agentrun.Sought) ([]agentrun.Place, error) {
	files, err := c.files(id)
	var places []agentrun.Place
	seen := 0
	for _, file := range files {
		if err != nil {
			break
		}
		newest := false
		_, err = rows.Read(file, 0, marks, func(line row) bool {
			switch {
			case line.is(sought):
				places, newest = append(places, line.place(sought)), true
			case newest && line.Payload.Item.ID != "":
				places[len(places)-1].Message, newest = line.Payload.Item.ID, false
			case line.isMessage():
				newest = false
			case line.seen():
				seen = len(places)
			}
			return true
		})
	}
	if sought.Seen {
		places = places[:seen]
	}
	return places, err
}

// seen says whether the model saw each message that is in the conversation before this row. At the end of a
// turn, Codex writes what waits and asks the model nothing more, so a message alone does not say it. The answer
// to a request after it does say it, and so does a person's stop after it: the request that was stopped had the
// message, or else the next one has it.
func (r row) seen() bool {
	return r.Type == "token_usage_record" || r.Payload.Type == "turn_aborted"
}

// Place looks only into the newest file and after its last compaction. The model can still see an older
// message, and the runner then gives it the whole message again. When Codex sends the conversation again,
// it names a message by the ID of the item in the row after the message's own.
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
			place = line.place(sought)
		case place.Row != "" && place.Message == "" && place.Later == 0 && line.Payload.Item.ID != "":
			place.Message = line.Payload.Item.ID
		case place.Row != "" && line.isMessage():
			place.Later++
		}
		return true
	})
	return place, err
}

func (c *Codex) files(id string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(c.settings.Home, "sessions", "*", "*", "*", "rollout-*-"+id+"*.jsonl"))
	slices.Sort(files)
	return files, err
}

func (r row) isMessage() bool {
	kinds := r.Payload.Passed.Kinds
	return r.Type == "response_item" && r.Payload.Role == "user" && len(kinds) > 0 &&
		(strings.HasPrefix(kinds[0], "user.") || strings.HasPrefix(kinds[0], lostPicture))
}

// content is the message without the data of its pictures. Codex makes a large picture smaller, and has a text
// in the place of one that it cannot use.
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
	case !sought.At(r.Timestamp):
		return false
	}
	want, held := written(sought.Blocks), r.content()
	return begins(held, want, sought.More) || r.noted() && begins(held[1:], want, sought.More)
}

func (r row) noted() bool {
	return len(r.Payload.Content) > 0 && strings.HasPrefix(r.Payload.Content[0].Text, agentrun.StoppedNote)
}

func (r row) place(sought agentrun.Sought) agentrun.Place {
	place, want := agentrun.Place{Row: r.Payload.ID}, written(sought.Blocks)
	if len(want) > 0 && len(r.Payload.Content) > len(want) {
		place.Blocks = len(want)
		if r.noted() && !begins(r.content(), want, true) {
			place.Block = 1
		}
	}
	return place
}

func begins(held, want []part, more bool) bool {
	return len(want) > 0 && (len(held) == len(want) || more && len(held) > len(want)) && slices.Equal(held[:len(want)], want)
}

// heard says of each job, a command that ended, whether the model heard of its end. Before a request, Codex tells
// the model which commands run on after their first answer and which of them ended, where that changed, and writes
// the same into the conversation. So a command that the model waited for is never there, and one that is there as
// running ended after the last request began. Codex writes the end of a command before it says that it ended. So
// one is missing here only when it had no such end, or when nobody can read the conversation.
//
// Codex names 16 at the most, and keeps an ended one until the model collects its output. While it leaves some
// out, the calls say of a command that it does not name whether the model heard of its end.
func (c *Codex) heard(agent string) map[string]bool {
	type state struct {
		Payload struct {
			Full  bool  `json:"full"`
			Began int64 `json:"started_at_ms"`
			Ended int64 `json:"completed_at_ms"`
			Item  struct {
				ID      string `json:"id"`
				Process string `json:"process_id"`
			} `json:"item"`
			State struct {
				Commands struct {
					Omitted  *int `json:"omitted"`
					Sessions map[string]*struct {
						Status string `json:"status"`
					} `json:"sessions"`
				} `json:"command_sessions"`
			} `json:"state"`
		} `json:"payload"`
	}
	type end struct {
		process      string
		began, ended time.Time
	}
	files, err := c.files(agent)
	last, omitted, ends := make(map[string]string), 0, make(map[string]end)
	for i := 0; i < len(files) && err == nil; i++ {
		_, err = rows.Read(files[i], 0, commands, func(line state) bool {
			now := line.Payload.State.Commands
			if line.Payload.Full {
				clear(last)
				omitted = 0
			}
			if now.Omitted != nil {
				omitted = *now.Omitted
			}
			if item := line.Payload.Item; item.ID != "" {
				ends[jobID(item.ID)] = end{item.Process, time.UnixMilli(line.Payload.Began), time.UnixMilli(line.Payload.Ended)}
			}
			for process, command := range now.Sessions {
				if command == nil {
					delete(last, process)
				} else if command.Status != "" {
					last[process] = command.Status
				}
			}
			return true
		})
	}
	var said calls
	if omitted > 0 && err == nil {
		said, err = readCalls(files)
	}
	if err != nil {
		return nil
	}
	heard := make(map[string]bool)
	for job, e := range ends {
		status := last[e.process]
		outlasted := said.named[e.process] || said.outlasted(e.began, e.ended)
		heard[job] = status == "Exited" || status == "" && (omitted == 0 || !outlasted || !said.asked[e.process].Before(e.ended))
	}
	return heard
}

// calls says when all calls of a request had their answers, for each request, and when a call that collects the
// output of a command's process had its last answer. An answer that names a process says that it runs on.
type calls struct {
	answered []time.Time
	asked    map[string]time.Time
	named    map[string]bool
}

func readCalls(files []string) (calls, error) {
	type call struct {
		Timestamp time.Time `json:"timestamp"`
		Payload   struct {
			Type      string          `json:"type"`
			Call      string          `json:"call_id"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Script    string          `json:"input"`
			Output    json.RawMessage `json:"output"`
		} `json:"payload"`
	}
	said, names := calls{asked: make(map[string]time.Time), named: make(map[string]bool)}, make(map[string][][]string)
	var err error
	for i := 0; i < len(files) && err == nil; i++ {
		_, err = rows.Read(files[i], 0, asks, func(line call) bool {
			switch line.Payload.Type {
			case "token_count":
				said.answered = append(said.answered, line.Timestamp)
			case "function_call", "custom_tool_call":
				if strings.Contains(line.Payload.Name+line.Payload.Script, "write_stdin") {
					names[line.Payload.Call] = process.FindAllStringSubmatch(line.Payload.Arguments+line.Payload.Script, -1)
				}
			default:
				for _, name := range names[line.Payload.Call] {
					said.asked[name[1]] = line.Timestamp
				}
				for _, name := range process.FindAllSubmatch(line.Payload.Output, -1) {
					said.named[string(name[1])] = true
					delete(said.asked, string(name[1]))
				}
			}
			return true
		})
	}
	return said, err
}

// outlasted says whether a command ran on while the model got the answers of a request. Codex gives the first answer
// of a command after 250 ms at the least, when the command did not end before.
func (c calls) outlasted(began, ended time.Time) bool {
	return slices.ContainsFunc(c.answered, func(at time.Time) bool {
		return at.Sub(began) >= 250*time.Millisecond && at.Before(ended)
	})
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
	waiting, seen := make(map[string]bool), make(map[string]bool)
	for _, file := range files {
		if err != nil {
			return false
		}
		_, err = rows.Read(file, 0, results, func(line row) bool {
			switch {
			case line.seen():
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
	results  = []string{`"type":"agent_message"`, `"type":"token_usage_record"`, `"type":"turn_aborted"`}
	commands = []string{`"type":"world_state"`, `"type":"CommandExecution"`}
	asks     = []string{`"type":"token_count"`, `"type":"function_call`, `"type":"custom_tool_call`}
	process  = regexp.MustCompile(`session(?:_id\W+| ID )(\d+)`)
)

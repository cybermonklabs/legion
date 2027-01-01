package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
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
	for _, file := range files {
		if err != nil {
			break
		}
		before, seen, newest := len(places), len(places), false
		_, err = rows.Read(file, 0, marks, func(line row) bool {
			switch {
			case line.is(sought):
				places, newest = append(places, line.place(sought)), true
			case newest && line.Payload.Item.ID != "":
				places[len(places)-1].Message, newest = line.Payload.Item.ID, false
			case line.isMessage():
				newest = false
			case line.Type == "compacted":
				seen = before
			case line.seen():
				before, seen = seen, len(places)
			}
			return true
		})
		if sought.Seen {
			places = places[:seen]
		}
	}
	return places, err
}

// seen says whether the model saw each message that is in the conversation before this row. At the end of a
// turn, Codex writes what waits and asks the model nothing more, so a message alone does not say it. The answer
// to a request after it does say it, and so does a person's stop after it: the request that was stopped had the
// message, or else the next one has it. But the request right before the row of a compaction only wrote the summary,
// and the agent does nothing on it.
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
	return inside && filepath.Clean(path) == path && strings.Count(below, "/") == 3 && isFileOf(path, id)
}

func isFileOf(path, id string) bool {
	name := filepath.Base(path)
	return strings.HasPrefix(name, "rollout-") && strings.Contains(name, "-"+id) && strings.HasSuffix(name, ".jsonl")
}

// bringConversation copies the conversation from the file that the claim names, up to its last whole line: a Codex
// that was killed while it wrote can leave a part of one. A copy in this home that has all of that stays. One that
// lacks a line is from a start that failed, after which Codex went on in the other home.
func bringConversation(settings Settings) error {
	if settings.ConversationFile == "" {
		return nil
	}
	held, err := Files(settings.Home, settings.Conversation)
	if err != nil {
		return err
	}
	_, name, inside := strings.Cut(settings.ConversationFile, "/"+sessionsDir+"/")
	if !inside || !filepath.IsLocal(name) || !isFileOf(name, settings.Conversation) {
		return errors.New("it is no file of this conversation in the sessions of a home of Codex")
	}
	path := filepath.Join(settings.Home, sessionsDir, name)
	if len(held) != 0 && !slices.Equal(held, []string{path}) {
		return nil
	}
	old, err := rolefile.OpenFile(settings.ConversationFile, unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = old.Close() }()
	size, err := wholeLines(old)
	if err != nil {
		return err
	}
	if len(held) != 0 {
		copied, err := rolefile.OpenFile(path, unix.O_RDONLY, 0)
		if err != nil {
			return err
		}
		defer func() { _ = copied.Close() }()
		if whole, err := HasLinesOf(copied, io.NewSectionReader(old, 0, size)); err != nil || whole {
			return err
		}
	}
	if err := rolefile.MakeDirectories(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	dirfd, name, err := rolefile.Walk(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(dirfd)
	// Files takes each file of the conversation's name for the conversation, so a copy gets it once it is whole.
	part := name + ".part"
	if err := rolefile.Unlinkat(dirfd, part, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove what an interrupted copy left: %w", err)
	}
	file, err := rolefile.OpenRegular(dirfd, part, path+".part", unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, io.NewSectionReader(old, 0, size))
	if err = errors.Join(err, file.Sync(), file.Close()); err == nil {
		err = unix.Renameat(dirfd, part, dirfd, name)
	}
	if err != nil {
		return errors.Join(err, rolefile.Unlinkat(dirfd, part, 0))
	}
	return nil
}

// wholeLines gives the size of the file without what follows its last newline.
func wholeLines(file *os.File) (int64, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	block := make([]byte, 64<<10)
	for end := info.Size(); end > 0; {
		from := max(0, end-int64(len(block)))
		read := block[:end-from]
		if _, err := file.ReadAt(read, from); err != nil {
			return 0, err
		}
		if at := bytes.LastIndexByte(read, '\n'); at >= 0 {
			return from + int64(at) + 1, nil
		}
		end = from
	}
	return 0, nil
}

// HasLinesOf says whether a copy of a conversation begins with the whole lines of another one. Empty lines do not
// count: the keeper of the conversation adds some.
func HasLinesOf(copied, other io.Reader) (bool, error) {
	held, wanted := bufio.NewReader(copied), bufio.NewReader(other)
	for {
		want, err := nextLine(wanted)
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		line, err := nextLine(held)
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if !bytes.Equal(line, want) {
			return false, nil
		}
	}
}

func nextLine(lines *bufio.Reader) ([]byte, error) {
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil || len(bytes.TrimSpace(line)) > 0 {
			return line, err
		}
	}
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

// heard says of each job, a command that ended, whether the model heard of its end.
//
// With a request, Codex 0.180.0 tells the model which commands run on after their first answer and which of them
// ended, where that changed, and writes the same into the conversation. What this list says of a command is right.
// But it names 16 at the most, and Codex 0.171.0 has no such list. Of a command that no list names, the answers that
// the model got say it (answer.tells).
//
// Codex writes the end of a command before it says that it ended. So one is missing here only when it had no such
// end, or when nobody can read the conversation.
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
				answers = append(answers, answer{calls[row.Call], line.Timestamp, all(process, said), strings.Contains(said, "Process exited with code")})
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

// end is the end of a command. Script is the time when the script that started it began: the last one before the
// command. It is zero when the model started the command with a call of its own.
type end struct {
	process              string
	began, ended, script time.Time
}

// call is a call of the model. Script is the time when it began, if it is a script. Asks are the processes whose
// output it collects.
type call struct {
	id     string
	script time.Time
	asks   []string
}

// answer is the last answer of a call. A script that runs on has it with a later call, which waits for the script.
// Running are the processes of which it says that they run on.
type answer struct {
	call
	at      time.Time
	running []string
	exited  bool
}

// tells says whether this answer told the model of the end of a command. The answer to the command's own call says
// that it runs on, that it ended, or that a person's stop took it from the model, which waited for it. The one to a call
// that collects its output says that it ended, or that the call failed. Both can come some milliseconds before the end.
// What a script answers are the model's own words. It had the end when it started the command, or collected its output,
// and answered after the end.
func (a answer) tells(id string, e end) bool {
	asked := slices.Contains(a.asks, e.process)
	switch {
	case slices.Contains(a.running, e.process):
		return false
	case a.script.IsZero():
		return a.id == id || asked && a.exited
	default:
		return !a.at.Before(e.ended) && (asked || a.script.Equal(e.script))
	}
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
	commands = []string{`"type":"world_state"`, `"type":"CommandExecution"`, `"type":"function_call`, `"type":"custom_tool_call`}
	process  = regexp.MustCompile(`session(?:_id\W+| ID )(\d+)`)
	// Only at the start of an answer: a command can print these words too.
	runsOn = regexp.MustCompile(`^(?:\[\{"type":"input_text","text":)?"Script running with cell ID ([\w:.-]+)`)
	waits  = regexp.MustCompile(`"cell_id"\s*:\s*"([^"]+)"`)
)

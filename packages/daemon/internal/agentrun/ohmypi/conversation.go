package ohmypi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

type row struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	CopyOf    string          `json:"copyOf"`
	Timestamp time.Time       `json:"timestamp"`
	FirstKept string          `json:"firstKeptEntryId"`
	Custom    string          `json:"customType"`
	Tag       string          `json:"tag"`
	Data      json.RawMessage `json:"data"`
	Message   struct {
		Role    string `json:"role"`
		Writer  string `json:"attribution"`
		Call    string `json:"toolCallId"`
		Tag     string `json:"tag"`
		Model   string `json:"model"`
		Reason  string `json:"stopReason"`
		Status  int    `json:"errorStatus"`
		Kinds   int64  `json:"errorId"`
		Details struct {
			Type string `json:"type"`
		} `json:"stopDetails"`
		Error   string `json:"errorMessage"`
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Tool  string          `json:"name"`
			Input json.RawMessage `json:"arguments"`
		} `json:"content"`
		Usage struct {
			Cost struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	} `json:"message"`
}

// Oh My Pi's flags for a content filter of the provider and for a full context, in the errorId of a row.
const (
	contentBlocked  = 0x8000
	contextOverflow = 0x0080_0000
)

type work struct {
	model      string
	cost       float64
	failed     bool
	status     int
	message    string
	refused    bool
	full       bool
	replaced   bool // Oh My Pi's own new try took the place of the failed answer
	unanswered bool // a message of a person came last, and no answer of the model
	compacted  bool
}

// since reads the model's work that it has not read before, and looks into the sessions database, where that has
// the conversation, for no longer than bound. It knows each row by its ID and not by its place, because Oh My Pi 18
// writes the whole conversation again, and shorter, when it takes pictures out of it. Of a row from before missed,
// which belongs to an earlier turn, it counts only the cost. It counts the cost of each model call once: when Oh My
// Pi puts a turn back after a recovery, it copies its rows under new IDs, and each copy names the row of the call
// (copyOf).
func (o *OhMyPi) since(bound time.Duration) (work, error) {
	var done work
	last := ""
	err := o.scan(o.id, []string{`"role":"assistant"`, compaction, replaced, `"role":"user"`}, bound, func(line row) bool {
		if o.read[line.ID] {
			return true
		}
		ours := !line.Timestamp.Before(o.missed)
		switch {
		case line.isMessage():
			o.read[line.ID] = true
			done.unanswered = ours
		case line.replaces(last):
			done.replaced = true
		case line.Type == "compaction":
			o.read[line.ID] = true
			done.compacted = done.compacted || ours
		case line.Message.Role == "assistant":
			o.read[line.ID] = true
			done.model = line.Message.Model
			if call := line.call(); !o.paid[call] {
				o.paid[call] = true
				done.cost += line.Message.Usage.Cost.Total
			}
			if ours {
				last, done.unanswered, done.replaced = line.ID, false, false
				done.failed, done.status, done.message = line.Message.Reason == "error", line.Message.Status, line.Message.Error
				done.full = line.Message.Kinds&contextOverflow != 0
				done.refused = done.failed && (line.Message.Kinds&contentBlocked != 0 ||
					line.Message.Details.Type == "refusal" || line.Message.Details.Type == "sensitive")
			}
		}
		return true
	})
	return done, err
}

// Shows finds a message by the runner's ID of it, which Oh My Pi keeps as the tag of its row. Oh My Pi writes the row
// before the request that gives the message to the model, so each later answer of the model read it, unless a
// compaction took the row away before. When Oh My Pi sends the conversation again, it names that tag beside each message.
func (o *OhMyPi) Shows(id string, sent []string) (agentrun.Shown, error) {
	var shown agentrun.Shown
	at, place, seen := map[string]int{}, 0, false
	err := o.present(id, func(line row) bool {
		at[line.ID] = len(at)
		tag := cmp.Or(line.Message.Tag, line.Tag)
		switch {
		case tag != "" && slices.Contains(sent, tag):
			shown, place, seen = agentrun.Shown{ID: tag, Message: tag}, at[line.ID], true
		case line.Type == "compaction":
			kept, known := at[line.FirstKept]
			seen = seen && known && kept <= place
		case line.answers():
			shown.Read = shown.Read || seen
		}
		return true
	})
	if err == nil && shown.ID != "" && o.sessionsDir != "" {
		err = o.keep(id, shown.ID)
	}
	if err != nil {
		return agentrun.Shown{}, err
	}
	return shown, nil
}

// SentAt finds the messages by the tags of their rows, as Shows does. A cursor of Oh My Pi names the row of its message.
func (o *OhMyPi) SentAt(id string) (map[string]string, error) {
	sent := map[string]string{}
	err := o.present(id, func(line row) bool {
		if tag := cmp.Or(line.Message.Tag, line.Tag); tag != "" {
			sent["before:"+line.ID] = tag
		}
		return true
	})
	return sent, err
}

func (o *OhMyPi) keep(id, message string) error {
	path, err := o.file(id)
	if err != nil {
		return err
	}
	return o.disk.Keep(path, message, slices.Values([]string{message}))
}

func (*OhMyPi) Size(blocks []acp.ContentBlock) int { return len(blocks) }

// Place looks for the newest such message that the model still sees. After a compaction, the model sees the rows
// from the first one that it kept.
func (o *OhMyPi) Place(id string, sought agentrun.Sought) (agentrun.Place, error) {
	var place agentrun.Place
	at := map[string]int{}
	err := o.present(id, func(line row) bool {
		at[line.ID] = len(at)
		switch {
		case line.Type == "compaction":
			if kept, known := at[line.FirstKept]; !known || at[place.Row] < kept {
				place = agentrun.Place{}
			}
		case line.is(sought):
			place = agentrun.Place{Row: line.ID}
		case place.Row != "" && line.isMessage():
			place.Later++
		}
		return true
	})
	return place, err
}

// lookup bounds one look into the sessions database. The runner does nothing else while it reads the end of a
// turn, so that look has the shorter bound atTheEnd.
const (
	lookup   = 30 * time.Second
	atTheEnd = 5 * time.Second
)

// scan is rows.Read of the conversation.
func (o *OhMyPi) scan(id string, marks []string, bound time.Duration, visit func(row) bool) error {
	content, err := o.content(id, bound)
	if err != nil {
		return err
	}
	_, err = rows.Scan(bytes.NewReader(content), 0, marks, visit)
	return err
}

// present is scan of each row that the conversation has now. What a person took back stays in the file or
// the database.
func (o *OhMyPi) present(id string, visit func(row) bool) error {
	content, err := o.content(id, lookup)
	if err != nil {
		return err
	}
	path, err := branch(content)
	if err != nil {
		return err
	}
	_, err = rows.Scan(bytes.NewReader(content), 0, []string{`"id":`}, func(line row) bool { return !path[line.ID] || visit(line) })
	return err
}

type link struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	Parent json.RawMessage `json:"parentId"`
	Leaf   json.RawMessage `json:"activeLeafId"`
}

// branch gives the IDs of the rows from the first one to the present end of the conversation, as Oh My Pi finds them
// when it loads it. The last row is that end, or names it when it came late, such as the cost of an earlier request.
// A row without a parent that the conversation has goes on from the row before it in the file, and one with null is
// the first.
func branch(content []byte) (map[string]bool, error) {
	parents := map[string]string{}
	before, end, newest := "", "", ""
	_, err := rows.Scan(bytes.NewReader(content), 0, []string{`"id":`}, func(line link) bool {
		if line.Type == "session" {
			return true
		}
		parent := ""
		if err := json.Unmarshal(line.Parent, &parent); err != nil {
			parent = before
		} else if _, known := parents[parent]; parent != "" && !known {
			parent = before
		}
		parents[line.ID], before = parent, line.ID
		if line.Leaf == nil {
			end, newest = line.ID, line.ID
			return true
		}
		end = ""
		return json.Unmarshal(line.Leaf, &end) == nil
	})
	if err != nil {
		return nil, err
	}
	if _, known := parents[end]; end != "" && !known {
		end = newest
	}
	path := map[string]bool{}
	for id := end; id != "" && !path[id]; id = parents[id] {
		path[id] = true
	}
	return path, nil
}

// content is the conversation, in its file or in the sessions database, and nothing when Oh My Pi has not kept it
// yet. It looks into the database for no longer than bound.
func (o *OhMyPi) content(id string, bound time.Duration) ([]byte, error) {
	if o.sessionsDir == "" {
		return o.databaseContent(id, bound)
	}
	path, err := o.file(id)
	if err != nil || path == "" {
		return nil, err
	}
	file, err := rolefile.OpenFile(path, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return io.ReadAll(file)
}

func (o *OhMyPi) file(id string) (string, error) {
	folders, err := os.ReadDir(o.sessionsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var unread error
	for _, folder := range folders {
		path := filepath.Join(o.sessionsDir, folder.Name())
		files, err := os.ReadDir(path)
		if err != nil {
			if unread == nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ENOTDIR) {
				unread = err
			}
			continue
		}
		for _, file := range files {
			if strings.HasSuffix(file.Name(), "_"+id+".jsonl") {
				return filepath.EvalSymlinks(filepath.Join(path, file.Name()))
			}
		}
	}
	return "", unread
}

func (o *OhMyPi) databaseContent(id string, bound time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	var conn *ompsessions.Conn
	var err error
	if o.databaseURL != "" {
		conn, err = ompsessions.ConnectURL(ctx, o.databaseURL)
	} else {
		conn, err = ompsessions.Connect(ctx, o.databaseFile)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	path, found, _, err := ompsessions.FindByID(ctx, conn, id)
	if err != nil || !found {
		return nil, err
	}
	content, kept, err := ompsessions.Read(ctx, conn, path)
	if err != nil || !kept {
		return nil, err
	}
	return content, nil
}

func (r row) isMessage() bool {
	return r.Type == "message" && r.Message.Role == "user" && r.Message.Writer == "user"
}

// call is the ID of the row of the model call that this row records: its own, or that of the row it is a copy of.
func (r row) call() string {
	if r.CopyOf != "" {
		return r.CopyOf
	}
	return r.ID
}

func (r row) answers() bool {
	return r.Type == "message" && r.Message.Role == "assistant" && slices.Contains([]string{"stop", "length", "toolUse"}, r.Message.Reason)
}

func (r row) is(sought agentrun.Sought) bool {
	switch {
	case !r.isMessage():
		return false
	case sought.ID != "":
		return r.ID == sought.ID
	case !sought.At(r.Timestamp):
		return false
	}
	text, pictures := written(sought.Blocks)
	return (text != "" || pictures > 0) && r.text() == text && r.pictures() == pictures
}

func (r row) text() string {
	var texts []string
	for _, part := range r.Message.Content {
		if part.Type == "text" {
			texts = append(texts, part.Text)
		}
	}
	return strings.Join(texts, between)
}

func (r row) pictures() int {
	count := 0
	for _, part := range r.Message.Content {
		if part.Type == "image" {
			count++
		}
	}
	return count
}

func written(blocks []acp.ContentBlock) (text string, pictures int) {
	for _, block := range blocks {
		switch {
		case block.Image != nil:
			pictures++
		case block.Text == nil && (block.Resource == nil || block.Resource.Resource.TextResourceContents == nil):
			return "", 0
		}
	}
	return agentrun.Joined(blocks), pictures
}

const between = "\n\n"

const compaction = `"type":"compaction"`

// replaced is the type of the row by which Oh My Pi 18 says that its own new try replaced an answer that failed.
const replaced = "retry-replaced-turn"

// replaces tells whether the row says this of the answer with this ID.
func (r row) replaces(id string) bool {
	var of struct {
		Row string `json:"entryId"`
	}
	return r.Custom == replaced && id != "" && json.Unmarshal(r.Data, &of) == nil && of.Row == id
}

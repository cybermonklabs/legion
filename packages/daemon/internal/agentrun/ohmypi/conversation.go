package ohmypi

import (
	"bytes"
	"context"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

type row struct {
	Type      string    `json:"type"`
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	FirstKept string    `json:"firstKeptEntryId"`
	Message   struct {
		Role    string `json:"role"`
		Writer  string `json:"attribution"`
		Model   string `json:"model"`
		Reason  string `json:"stopReason"`
		Status  int    `json:"errorStatus"`
		Error   string `json:"errorMessage"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			Cost struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
	} `json:"message"`
}

type work struct {
	model     string
	cost      float64
	failed    bool
	status    int
	message   string
	compacted bool
}

// since reads the model's work that it has not read before, and looks into the sessions database for no
// longer than bound. It knows each row by its ID and not by its place, because Oh My Pi 18 writes the whole
// conversation again, and shorter, when it takes pictures out of it. Of a row from before missed, which belongs to
// an earlier turn, it counts only the cost.
func (o *OhMyPi) since(bound time.Duration) (work, error) {
	var done work
	err := o.scan(o.id, []string{`"role":"assistant"`, compaction}, bound, func(line row) bool {
		if o.read[line.ID] {
			return true
		}
		ours := !line.Timestamp.Before(o.missed)
		switch {
		case line.Type == "compaction":
			o.read[line.ID] = true
			done.compacted = done.compacted || ours
		case line.Message.Role == "assistant":
			o.read[line.ID] = true
			done.model, done.cost = line.Message.Model, done.cost+line.Message.Usage.Cost.Total
			if ours {
				done.failed, done.status, done.message = line.Message.Reason == "error", line.Message.Status, line.Message.Error
			}
		}
		return true
	})
	return done, err
}

// Shows reads the conversation in the sessions database.
func (o *OhMyPi) Shows(id string, sought agentrun.Sought) (bool, error) {
	found := false
	err := o.scan(id, marks, lookup, func(line row) bool {
		found = line.is(sought)
		return !found
	})
	return found, err
}

// Place looks for the newest such message that the model still sees. After a compaction, the model sees the rows
// from the first one that it kept.
func (o *OhMyPi) Place(id string, sought agentrun.Sought) (agentrun.Place, error) {
	var place agentrun.Place
	at := map[string]int{}
	err := o.scan(id, []string{`"id":`}, lookup, func(line row) bool {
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

// scan is rows.Read of the conversation in the sessions database. A conversation that Oh My Pi has not kept yet
// has no rows.
func (o *OhMyPi) scan(id string, marks []string, bound time.Duration, visit func(row) bool) error {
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
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	path, found, _, err := ompsessions.FindByID(ctx, conn, id)
	if err != nil || !found {
		return err
	}
	content, kept, err := ompsessions.Read(ctx, conn, path)
	if err != nil || !kept {
		return err
	}
	_, err = rows.Scan(bytes.NewReader(content), 0, marks, visit)
	return err
}

func (r row) isMessage() bool {
	return r.Type == "message" && r.Message.Role == "user" && r.Message.Writer == "user"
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
	rest, begins := strings.CutPrefix(r.text(), text)
	if text == "" && pictures == 0 || !begins {
		return false
	}
	if sought.More {
		return (rest == "" || strings.HasPrefix(rest, between)) && r.pictures() >= pictures
	}
	return rest == "" && r.pictures() == pictures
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
	var texts []string
	for _, block := range blocks {
		switch {
		case block.Text != nil:
			texts = append(texts, block.Text.Text)
		case block.Image != nil:
			pictures++
		case block.Resource != nil && block.Resource.Resource.TextResourceContents != nil:
			texts = append(texts, block.Resource.Resource.TextResourceContents.Text)
		default:
			return "", 0
		}
	}
	return strings.TrimSpace(strings.Join(texts, between)), pictures
}

const between = "\n\n"

const compaction = `"type":"compaction"`

var marks = []string{`"role":"user"`, compaction}

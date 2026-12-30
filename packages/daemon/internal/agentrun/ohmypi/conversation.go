package ohmypi

import (
	"path/filepath"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/rows"
)

type row struct {
	Type      string    `json:"type"`
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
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
	model   string
	cost    float64
	failed  bool
	status  int
	message string
}

func (o *OhMyPi) since() (work, error) {
	var done work
	path, err := o.path(o.id)
	if err != nil || path == "" {
		return done, err
	}
	o.read, err = rows.Read(path, o.read, []string{`"role":"assistant"`}, func(line row) bool {
		if line.Message.Role == "assistant" {
			done.model, done.cost = line.Message.Model, done.cost+line.Message.Usage.Cost.Total
			done.failed, done.status, done.message = line.Message.Reason == "error", line.Message.Status, line.Message.Error
		}
		return true
	})
	return done, err
}

// Shows reads the file in which Oh My Pi keeps the conversation.
func (o *OhMyPi) Shows(id string, sought agentrun.Sought) (bool, error) {
	path, err := o.path(id)
	if err != nil || path == "" {
		return false, err
	}
	found := false
	_, err = rows.Read(path, 0, marks, func(line row) bool {
		found = line.is(sought)
		return !found
	})
	return found, err
}

// Place looks for the newest such message after the last compaction, because the model sees no older one.
func (o *OhMyPi) Place(id string, sought agentrun.Sought) (agentrun.Place, error) {
	path, err := o.path(id)
	if err != nil || path == "" {
		return agentrun.Place{}, err
	}
	var place agentrun.Place
	_, err = rows.Read(path, 0, marks, func(line row) bool {
		switch {
		case line.Type == "compaction":
			place = agentrun.Place{}
		case line.is(sought):
			place = agentrun.Place{Row: line.ID}
		case place.Row != "" && line.isMessage():
			place.Later++
		}
		return true
	})
	return place, err
}

func (o *OhMyPi) path(id string) (string, error) {
	found, err := filepath.Glob(filepath.Join(o.sessions, "*", "*_"+id+".jsonl"))
	if err != nil || len(found) == 0 {
		return "", err
	}
	return found[0], nil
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

var marks = []string{`"role":"user"`, `"type":"compaction"`}

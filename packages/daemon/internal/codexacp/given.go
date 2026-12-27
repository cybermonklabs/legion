package codexacp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const childAnswer = "Message Type: FINAL_ANSWER\n"

// GivenEnds reads which ends of background work the model was given, for Wakes.Given. ACP carries neither fact.
// Codex records a child's answer, or its failure, in the thread's transcript as an agent_message of the type
// FINAL_ANSWER, and the model has it once a later response was sampled. The plugin's PostToolUse hook appends the ID of each command whose final output the model got.
type GivenEnds struct {
	transcript, commands tail
	answers              []string
}

// OpenGivenEnds starts reading at the present end of both files. The commands file may not exist yet.
func OpenGivenEnds(transcript, commands string) (*GivenEnds, error) {
	g := &GivenEnds{transcript: tail{path: transcript}, commands: tail{path: commands}}
	if err := g.transcript.skip(); err != nil {
		return nil, fmt.Errorf("open the Codex transcript: %w", err)
	}
	if err := g.commands.skip(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("open the ended Codex commands: %w", err)
	}
	return g, nil
}

// Read answers the ends the model was given since the last call: a command by its tool call ID, a child by its path.
func (g *GivenEnds) Read() ([]string, error) {
	var given []string
	lines, err := g.transcript.read()
	if err != nil {
		return nil, fmt.Errorf("read the Codex transcript: %w", err)
	}
	for line := range bytes.Lines(lines) {
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string `json:"type"`
				Author  string `json:"author"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		switch {
		case record.Type == "response_item" && record.Payload.Type == "agent_message" && len(record.Payload.Content) != 0 &&
			strings.HasPrefix(record.Payload.Content[0].Text, childAnswer):
			g.answers = append(g.answers, record.Payload.Author)
		case record.Type == "token_usage_record":
			given = append(given, g.answers...)
			g.answers = nil
		}
	}
	lines, err = g.commands.read()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read the ended Codex commands: %w", err)
	}
	for line := range bytes.Lines(lines) {
		given = append(given, string(bytes.TrimSpace(line)))
	}
	return given, nil
}

type tail struct {
	path   string
	offset int64
}

func (t *tail) skip() error {
	info, err := os.Stat(t.path)
	if err != nil {
		return err
	}
	t.offset = info.Size()
	return nil
}

func (t *tail) read() ([]byte, error) {
	file, err := os.Open(t.path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Seek(t.offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	whole := data[:bytes.LastIndexByte(data, '\n')+1]
	t.offset += int64(len(whole))
	return whole, nil
}

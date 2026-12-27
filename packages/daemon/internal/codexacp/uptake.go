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

// Given is what one read of an Uptake found new.
type Given struct {
	// Ends are the ends of background work the model was given, for Wakes.Given: a command by its tool call ID, and a
	// child by its path, once for each answer.
	Ends []string
	// Messages are the texts that entered the conversation, in order: each prompt's, and each steered message's.
	Messages []string
}

// Uptake reads what reached the model of a Codex session. ACP carries none of it.
//
// Codex drops a steered message when the turn is cancelled before it lands, although the adapter answered "injected".
// So a client keeps each message that it steered until Messages has it, and starts a turn with the ones that the
// ended turn left out. The thread's transcript is complete when the prompt answers.
//
// Codex records a child's answer, or its failure, in the transcript as an agent_message of the type FINAL_ANSWER, and
// the model has it once a later response was sampled. The plugin's PostToolUse hook appends the ID of each command
// whose final output the model got.
type Uptake struct {
	transcript, commands tail
	answers              []string
}

// OpenUptake starts reading at the present end of both files. The commands file may not exist yet.
func OpenUptake(transcript, commands string) (*Uptake, error) {
	u := &Uptake{transcript: tail{path: transcript}, commands: tail{path: commands}}
	if err := u.transcript.skip(); err != nil {
		return nil, fmt.Errorf("open the Codex transcript: %w", err)
	}
	if err := u.commands.skip(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("open the ended Codex commands: %w", err)
	}
	return u, nil
}

type transcriptText struct {
	Text string `json:"text"`
}

// Read answers what reached the model since the last call.
func (u *Uptake) Read() (Given, error) {
	var given Given
	lines, err := u.transcript.read()
	if err != nil {
		return Given{}, fmt.Errorf("read the Codex transcript: %w", err)
	}
	for line := range bytes.Lines(lines) {
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string           `json:"type"`
				Author  string           `json:"author"`
				Content []transcriptText `json:"content"`
				Item    struct {
					Type    string           `json:"type"`
					Content []transcriptText `json:"content"`
				} `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		payload := record.Payload
		switch {
		case record.Type == "response_item" && payload.Type == "agent_message" && len(payload.Content) != 0 &&
			strings.HasPrefix(payload.Content[0].Text, childAnswer):
			u.answers = append(u.answers, payload.Author)
		case record.Type == "token_usage_record":
			given.Ends = append(given.Ends, u.answers...)
			u.answers = nil
		case record.Type == "event_msg" && payload.Type == "item_completed" && payload.Item.Type == "UserMessage":
			var text strings.Builder
			for _, part := range payload.Item.Content {
				text.WriteString(part.Text)
			}
			given.Messages = append(given.Messages, text.String())
		}
	}
	lines, err = u.commands.read()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Given{}, fmt.Errorf("read the ended Codex commands: %w", err)
	}
	for line := range bytes.Lines(lines) {
		given.Ends = append(given.Ends, string(bytes.TrimSpace(line)))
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

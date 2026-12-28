package modelfake

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type AnthropicAnswer struct {
	ID, Model string
	Blocks    []int
}

func ReadAnthropicStream(stream string) (AnthropicAnswer, error) {
	var answer AnthropicAnswer
	started := false
	for _, line := range strings.Split(stream, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var e struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message struct {
				ID    string `json:"id"`
				Model string `json:"model"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return answer, fmt.Errorf("an event's data is no JSON object: %w: %s", err, line)
		}
		switch e.Type {
		case "message_start":
			if started {
				return answer, errors.New("the stream holds a second message_start")
			}
			started = true
			answer.ID, answer.Model = e.Message.ID, e.Message.Model
		case "content_block_start":
			answer.Blocks = append(answer.Blocks, e.Index)
		}
	}
	if !started {
		return answer, errors.New("the stream holds no message_start, so the answer has no id")
	}
	return answer, nil
}

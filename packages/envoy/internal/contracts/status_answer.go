package contracts

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type StatusListAnswer struct {
	Statuses []StatusObservation
}

type statusListBody struct {
	Statuses []map[string]any `json:"statuses"`
}

func StatusListAnswerBody(statuses []map[string]any) json.RawMessage {
	if statuses == nil {
		statuses = []map[string]any{}
	}
	body, _ := json.Marshal(statusListBody{Statuses: statuses})
	return body
}

func DecodeStatusListAnswer(body json.RawMessage) (StatusListAnswer, error) {
	var decoded struct {
		Statuses *[]map[string]any `json:"statuses"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return StatusListAnswer{}, fmt.Errorf("decode a status list answer: %w", err)
	}
	if decoded.Statuses == nil {
		return StatusListAnswer{}, errors.New("decode a status list answer: it holds no statuses member")
	}
	answer := StatusListAnswer{Statuses: make([]StatusObservation, 0, len(*decoded.Statuses))}
	for i, status := range *decoded.Statuses {
		observation := StatusObservation{
			ID:          nestedNumberString(status, "id"),
			Context:     checkName(stringValue(status["context"])),
			State:       strings.ToLower(stringValue(status["state"])),
			CreatedAt:   truncateWithEllipsis(stringValue(status["created_at"]), maxEnvelopeTextRunes),
			URL:         truncateWithEllipsis(stringValue(status["target_url"]), maxEnvelopeTextRunes),
			Description: truncateWithEllipsis(stringValue(status["description"]), maxEnvelopeTextRunes),
		}
		if observation.Context == "" || observation.State == "" || observation.CreatedAt == "" {
			return StatusListAnswer{}, fmt.Errorf("decode a status list answer: status %d names no context, state or created_at", i)
		}
		answer.Statuses = append(answer.Statuses, observation)
	}
	return answer, nil
}

package contracts

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// StatusListAnswer is the body of a repair or backfill answer of one status context (plan D7's need
// 5, D15, D17): the context's newest status GitHub gave, none where it gave none. The answer's
// CIRepair names the context (ObjectName) and the commit (HeadSHA); a status here carries neither
// Owner, Repo nor SHA.
type StatusListAnswer struct {
	Statuses []StatusObservation
}

// statusListBody is a StatusListAnswer as JSON: GitHub's REST status objects whole.
type statusListBody struct {
	Statuses []map[string]any `json:"statuses"`
}

// StatusListAnswerBody is the JSON body of a status answer: statuses, GitHub's REST status objects
// as GitHub gives them (id, state, context, created_at, target_url, description, creator).
func StatusListAnswerBody(statuses []map[string]any) json.RawMessage {
	if statuses == nil {
		statuses = []map[string]any{}
	}
	// A list of JSON objects decoded from GitHub always encodes.
	body, _ := json.Marshal(statusListBody{Statuses: statuses})
	return body
}

// DecodeStatusListAnswer reads a status answer's body (StatusListAnswerBody). Each status maps as
// a delivery's does (GithubStatusEventObservation): every state, each text capped, a context past
// the cap kept as its digest; its creator is the list's creator, and a null creator, or GitHub's
// ghost placeholder, is an unknown one. A status with no context, no state or no created_at is an
// error.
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
		if login := nestedString(status, "creator", "login"); login != "" && !strings.EqualFold(login, githubGhostLogin) {
			observation.CreatorLogin = truncateWithEllipsis(login, maxEnvelopeTextRunes)
			observation.CreatorID = nestedNumberString(status, "creator", "id")
		}
		answer.Statuses = append(answer.Statuses, observation)
	}
	return answer, nil
}

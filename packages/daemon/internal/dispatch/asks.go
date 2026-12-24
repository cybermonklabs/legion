package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

type AskWrite struct {
	Question string
	Options  []string
	Urgency  string
}

func (c *HTTPClient) OpenAsk(ctx context.Context, key string, ask AskWrite, idempotencyKey string) (string, error) {
	type option struct {
		Label string `json:"label"`
	}
	body := struct {
		Question string   `json:"question"`
		Options  []option `json:"options,omitempty"`
		Urgency  string   `json:"urgency,omitempty"`
		Actor    actor    `json:"actor"`
	}{Question: ask.Question, Urgency: ask.Urgency, Actor: c.actor(key)}
	if len(ask.Options) != 0 {
		body.Options = make([]option, len(ask.Options))
		for i, label := range ask.Options {
			body.Options[i].Label = label
		}
	}
	var answer struct {
		ID string `json:"id"`
	}
	path := "/api/v2/issues/" + url.PathEscape(key) + "/asks"
	if err := c.requestKeyed(ctx, http.MethodPost, path, idempotencyKey, body, &answer); err != nil {
		return "", err
	}
	if answer.ID == "" {
		return "", fmt.Errorf("Dispatch did not return the ID of the ask on %s", key)
	}
	return answer.ID, nil
}

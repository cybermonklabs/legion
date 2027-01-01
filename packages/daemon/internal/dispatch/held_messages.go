package dispatch

import (
	"context"
	"net/http"
	"net/url"
)

const HeldTurnRunning = "turn_running"

type HeldMessages struct {
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

func (c *HTTPClient) ReportHeldMessages(ctx context.Context, session string, held HeldMessages) error {
	return c.request(ctx, http.MethodPatch, "/api/v2/agents/"+url.PathEscape(session), struct {
		Actor        actor        `json:"actor"`
		HeldMessages HeldMessages `json:"held_messages"`
	}{sessionActor(session), held}, nil)
}

package dispatch

import "context"

const HeldTurnRunning = "turn_running"

type HeldMessages struct {
	Count  int    `json:"count"`
	Reason string `json:"reason"`
}

func (c *HTTPClient) ReportHeldMessages(ctx context.Context, session string, held HeldMessages) error {
	return nil
}

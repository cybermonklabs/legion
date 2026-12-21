package dispatch

import (
	"context"
	"net/http"
	"net/url"
)

type TakeInRequest struct {
	Parent          string  `json:"parent"`
	ExpectedParent  *string `json:"expected_parent"`
	Tree            string  `json:"tree"`
	Session         string  `json:"session"`
	Operation       string  `json:"operation"`
	BlockID         string  `json:"block_id"`
	IncludeChildren bool    `json:"include_children"`
}

type TakeInReceipt struct {
	Operation string `json:"operation"`
	Session   string `json:"session"`
	BlockID   string `json:"block_id"`
	Tree      string `json:"tree"`
}

type TakeInAnswer struct {
	Issue   Issue
	TakenIn TakeInReceipt
	Changed bool
}

func (c *HTTPClient) TakeIn(ctx context.Context, key string, req TakeInRequest) (TakeInAnswer, error) {
	var answer struct {
		Issue   issueResponse `json:"issue"`
		TakenIn TakeInReceipt `json:"taken_in"`
		Changed bool          `json:"changed"`
	}
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/take-in", req.Operation, req, &answer); err != nil {
		return TakeInAnswer{}, err
	}
	return TakeInAnswer{Issue: answer.Issue.issue(), TakenIn: answer.TakenIn, Changed: answer.Changed}, nil
}

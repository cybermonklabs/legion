package dispatch

import (
	"context"
	"net/http"
	"net/url"
)

type TakeInRequest struct {
	Parent          string   `json:"parent"`
	ExpectedParent  *string  `json:"expected_parent"`
	Tree            string   `json:"tree"`
	Session         string   `json:"session"`
	Operation       string   `json:"operation"`
	BlockID         string   `json:"block_id"`
	IncludeChildren bool     `json:"include_children"`
	Kind            string   `json:"kind,omitempty"`
	BlockIDs        []string `json:"block_ids,omitempty"`
	Generation      uint64   `json:"generation,omitempty"`
}

type TakeInReceipt struct {
	Operation  string   `json:"operation"`
	Session    string   `json:"session"`
	BlockID    string   `json:"block_id"`
	Tree       string   `json:"tree"`
	Kind       string   `json:"kind"`
	Revision   uint64   `json:"revision"`
	Issues     []string `json:"issues,omitempty"`
	BlockIDs   []string `json:"block_ids,omitempty"`
	Generation uint64   `json:"generation,omitempty"`
}

type TakeInAnswer struct {
	Issue   Issue
	TakenIn TakeInReceipt
}

func (c *HTTPClient) TakeIn(ctx context.Context, key string, req TakeInRequest) (TakeInAnswer, error) {
	var answer struct {
		Issue   issueResponse `json:"issue"`
		TakenIn TakeInReceipt `json:"taken_in"`
	}
	var request any = req
	if req.Kind == "subset" {
		request = struct {
			Kind       string   `json:"kind"`
			Tree       string   `json:"tree"`
			Session    string   `json:"session"`
			Operation  string   `json:"operation"`
			BlockIDs   []string `json:"block_ids"`
			Generation uint64   `json:"generation"`
		}{req.Kind, req.Tree, req.Session, req.Operation, req.BlockIDs, req.Generation}
	}
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/take-ins", req.Operation, request, &answer); err != nil {
		return TakeInAnswer{}, err
	}
	return TakeInAnswer{Issue: answer.Issue.issue(), TakenIn: answer.TakenIn}, nil
}

type TakeOverRequest struct {
	Tree             string   `json:"tree"`
	Parent           *string  `json:"parent"`
	Session          string   `json:"session"`
	Operation        string   `json:"operation"`
	ExpectedRevision uint64   `json:"expected_revision"`
	Acknowledged     []string `json:"acknowledged,omitempty"`
	IncludeChildren  bool     `json:"include_children"`
	BlockID          string   `json:"block_id"`
}

type TakeOverAnswer struct {
	Issue     Issue
	TakenOver TakeInReceipt
	Changed   bool
}

func (c *HTTPClient) TakeOver(ctx context.Context, key string, req TakeOverRequest) (TakeOverAnswer, error) {
	var answer struct {
		Issue     issueResponse `json:"issue"`
		TakenOver TakeInReceipt `json:"taken_over"`
		Changed   bool          `json:"changed"`
	}
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/takeovers", req.Operation, req, &answer); err != nil {
		return TakeOverAnswer{}, err
	}
	return TakeOverAnswer{Issue: answer.Issue.issue(), TakenOver: answer.TakenOver, Changed: answer.Changed}, nil
}

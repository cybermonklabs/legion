package dispatch

import (
	"context"
	"net/http"
	"net/url"
)

type TakeInRequest struct {
	Parent           *string  `json:"parent"`
	ExpectedParent   *string  `json:"expected_parent"`
	Tree             string   `json:"tree"`
	Session          string   `json:"session"`
	Operation        string   `json:"operation"`
	BlockID          string   `json:"block_id"`
	IncludeChildren  bool     `json:"include_children"`
	Kind             string   `json:"kind,omitempty"`
	ExpectedRevision uint64   `json:"-"`
	Acknowledged     []string `json:"acknowledged,omitempty"`
	BlockIDs         []string `json:"block_ids,omitempty"`
	Generation       uint64   `json:"generation,omitempty"`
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
	body := struct {
		TakeInRequest
		ExpectedRevision *uint64 `json:"expected_revision,omitempty"`
	}{TakeInRequest: req}
	if req.Kind == "takeover" {
		body.ExpectedRevision = &req.ExpectedRevision
	}
	var request any = body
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
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/take-in", req.Operation, request, &answer); err != nil {
		return TakeInAnswer{}, err
	}
	return TakeInAnswer{Issue: answer.Issue.issue(), TakenIn: answer.TakenIn}, nil
}

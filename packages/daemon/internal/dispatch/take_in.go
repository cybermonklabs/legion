package dispatch

import (
	"context"
	"net/http"
	"net/url"
)

type TakeInRequest struct {
	Parent           *string            `json:"parent"`
	ExpectedParent   *string            `json:"expected_parent"`
	Tree             string             `json:"tree"`
	Session          string             `json:"session"`
	Operation        string             `json:"operation"`
	BlockID          string             `json:"block_id"`
	IncludeChildren  bool               `json:"include_children"`
	Kind             string             `json:"kind,omitempty"`
	Acknowledged     []string           `json:"acknowledged,omitempty"`
	ExpectedRevision *uint64            `json:"expected_revision,omitempty"`
	Generation       uint64             `json:"-"`
	Children         []SubWorkflowChild `json:"-"`
}

type TakeInReceipt struct {
	Operation string                    `json:"operation"`
	Session   string                    `json:"session"`
	BlockID   string                    `json:"block_id"`
	Tree      string                    `json:"tree"`
	Kind      string                    `json:"kind"`
	Revision  uint64                    `json:"revision"`
	Issues    []string                  `json:"issues,omitempty"`
	Children  []SubWorkflowChildReceipt `json:"children,omitempty"`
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
	var payload any = req
	if req.Kind == "sub_workflow" {
		payload = struct {
			Kind       string             `json:"kind"`
			Tree       string             `json:"tree"`
			Session    string             `json:"session"`
			Operation  string             `json:"operation"`
			Parent     *string            `json:"parent"`
			Generation uint64             `json:"generation"`
			Children   []SubWorkflowChild `json:"children"`
		}{req.Kind, req.Tree, req.Session, req.Operation, req.Parent, req.Generation, req.Children}
	}
	if err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/take-in", req.Operation, payload, &answer); err != nil {
		return TakeInAnswer{}, err
	}
	return TakeInAnswer{Issue: answer.Issue.issue(), TakenIn: answer.TakenIn}, nil
}

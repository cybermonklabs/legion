package dispatch

import (
	"context"
	"net/http"
	"net/url"
)

type SubWorkflowViewRequest struct {
	Parent     string `json:"parent"`
	Generation uint64 `json:"generation"`
	Task       string `json:"task"`
	BlockID    string `json:"block_id"`
	View       bool   `json:"view"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

type SubWorkflowViewReceipt struct {
	Child    string `json:"child"`
	Revision int64  `json:"revision"`
	View     bool   `json:"view"`
}

func (c *HTTPClient) BindSubWorkflowView(ctx context.Context, key string, request SubWorkflowViewRequest) (SubWorkflowViewReceipt, error) {
	var receipt SubWorkflowViewReceipt
	err := c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(request.Parent)+"/sub-workflow-bindings", key, request, &receipt)
	return receipt, err
}

type SubWorkflowChild struct {
	Child       string `json:"child"`
	Task        string `json:"task"`
	BlockID     string `json:"block_id"`
	ManagerRole string `json:"manager_role"`
}

type SubWorkflowChildReceipt struct {
	Child              string `json:"child"`
	ManagementRevision int64  `json:"management_revision"`
}

package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/dispatchblocks"
	"github.com/sjawhar/envoy/dispatchbody"
)

// ErrRouteMissing is an answer from a Dispatch build that lacks a route this daemon needs. It
// wraps no *Error, so a missing route is never read as a permanent refusal of the request.
var ErrRouteMissing = errors.New("Dispatch lacks the route; retry after the server is upgraded")

func routeMissing(method, path string, err error) error {
	var refusal *Error
	if errors.As(err, &refusal) && (refusal.Status == http.StatusNotFound || refusal.Status == http.StatusMethodNotAllowed) {
		return fmt.Errorf("%w: %s %s answered %s", ErrRouteMissing, method, path, refusal.Error())
	}
	return err
}

// WriteMarkdown asks Dispatch's one serializer to write a client-built document tree.
func (c *HTTPClient) WriteMarkdown(ctx context.Context, doc dispatchbody.Node) (string, error) {
	const path = "/api/v2/markdown-writes"
	var answer struct {
		Markdown *string `json:"markdown"`
	}
	if err := c.request(ctx, http.MethodPost, path, struct {
		Doc dispatchbody.Node `json:"doc"`
	}{doc}, &answer); err != nil {
		return "", routeMissing(http.MethodPost, path, err)
	}
	if answer.Markdown == nil {
		return "", errors.New("Dispatch's markdown write answered no markdown")
	}
	return *answer.Markdown, nil
}

// BodyRefusal is Dispatch's refusal of a body's bounds or of an ask block in it. Its message is
// returned unchanged so a caller can quote the server's explanation without parsing its words.
type BodyRefusal struct {
	Code    string
	Message string
}

func (r *BodyRefusal) Error() string       { return r.Message }
func (r *BodyRefusal) DecisionBlock() bool { return r != nil && r.Code == "DECISION_BLOCK_IN_BODY" }

// CheckBody asks the server's read-only computation before a delayed post is recorded. A server
// without the route, a malformed success and any failure other than a body refusal are errors,
// never evidence that the body fits. A caller retries the operation once Dispatch can answer it.
func (c *HTTPClient) CheckBody(ctx context.Context, body string) (*BodyRefusal, error) {
	const path = "/api/v2/body-checks"
	var answer struct{}
	err := c.request(ctx, http.MethodPost, path, struct {
		Body string `json:"body"`
	}{body}, &answer)
	var refusal *Error
	if errors.As(err, &refusal) && refusal.Status == http.StatusBadRequest &&
		(refusal.Code == "CAP_EXCEEDED" || refusal.Code == "DECISION_BLOCK_IN_BODY") {
		return &BodyRefusal{Code: refusal.Code, Message: refusal.Message}, nil
	}
	if err != nil {
		return nil, routeMissing(http.MethodPost, path, err)
	}
	return nil, nil
}

// DocumentBlocks reads the server's display tree and typed-block facts for a stored version.
// Missing fields on an older server fail the read instead of making a requirement disappear.
func (c *HTTPClient) DocumentBlocks(ctx context.Context, artifactID string, version int) ([]dispatchblocks.Block, error) {
	var response struct {
		Markdown     *string                 `json:"markdown"`
		MarkdownTree json.RawMessage         `json:"markdown_tree"`
		TypedBlocks  *[]dispatchblocks.Block `json:"typed_blocks"`
	}
	path := "/api/v1/artifacts/" + url.PathEscape(artifactID) + "/versions/" + strconv.Itoa(version)
	payload, err := c.callWithTrees(ctx, c.httpClient, http.MethodGet, path, "", nil, true, true)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(payload, &response); err != nil {
		return nil, fmt.Errorf("decode Dispatch version tree: %w", err)
	}
	if response.Markdown == nil {
		return nil, fmt.Errorf("Dispatch artifact %q version %d answered no markdown: it is no document", artifactID, version)
	}
	blocks, err := dispatchblocks.Read(response.MarkdownTree, response.TypedBlocks)
	if err != nil {
		return nil, fmt.Errorf("read Dispatch artifact %q version %d: %w; retry after the server is upgraded", artifactID, version, err)
	}
	return blocks, nil
}

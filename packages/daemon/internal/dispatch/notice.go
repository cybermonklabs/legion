package dispatch

import (
	"context"
	"net/http"
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"
)

// PostNoticeComment sends raw queued intent and optional supplementary refusal metadata.
func (c *HTTPClient) PostNoticeComment(ctx context.Context, key, rawBody, idempotencyKey string, refusal *dispatchbody.ArtifactRefusal) error {
	input := struct {
		Body    string                        `json:"body"`
		Actor   actor                         `json:"actor"`
		Refusal *dispatchbody.ArtifactRefusal `json:"artifact_refusal,omitempty"`
	}{Body: rawBody, Actor: c.actor(key), Refusal: refusal}
	return c.requestKeyed(ctx, http.MethodPost, "/api/v2/issues/"+url.PathEscape(key)+"/notice-comments", idempotencyKey, input, nil)
}

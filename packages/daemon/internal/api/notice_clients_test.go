package api

import (
	"context"

	"github.com/sjawhar/envoy/dispatchbody"
)

func (r *statusRecorder) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return r.PostComment(ctx, key, body, id)
}

func (d *retryingWriteFence) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return d.PostComment(ctx, key, body, id)
}

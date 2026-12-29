package daemon

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"
)

func postNoticeForTest(ctx context.Context, post func(context.Context, string, string, string) error, key, rawBody, idempotencyKey string, refusal *dispatchbody.ArtifactRefusal) error {
	if refusal != nil {
		var err error
		rawBody, err = dispatchbody.AppendNoticeRefusal(rawBody, *refusal)
		if err != nil {
			return err
		}
	}
	return post(ctx, key, dispatchbody.EscapeNoticeParties(rawBody), idempotencyKey)
}

func (d *tickDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *gatePublishDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *pilotDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *filteringDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *statusOverHTTP) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *boundLanesDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *blockingDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *refusingDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *boardDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *retryPostingDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *postingDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *laneBoard) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *outboxDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *fenceOrderWriter) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	if err := d.Client.PostNoticeComment(ctx, key, body, id, refusal); err != nil {
		return err
	}
	d.fenced.Store(true)
	d.messages <- body
	return nil
}
func (d fencingDispatch) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *fleetHandoffs) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}
func (d *lateLanding) PostNoticeComment(ctx context.Context, key, body, id string, refusal *dispatchbody.ArtifactRefusal) error {
	return postNoticeForTest(ctx, d.PostComment, key, body, id, refusal)
}

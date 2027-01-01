package asks

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

type askRewriteDrafts struct {
	writer *modelrun.Drafts

	mu        sync.Mutex
	firstText time.Time
}

func (s *Server) newAskRewriteDrafts(run AskRewriteRun) *askRewriteDrafts {
	d := &askRewriteDrafts{}
	d.writer = modelrun.NewDrafts(conversationkit.RewriteDraftPeriod, s.Clock(), func(ctx context.Context, draft json.RawMessage, first bool) error {
		var body *string
		if err := json.Unmarshal(draft, &body); err != nil {
			return err
		}
		firstText, err := run.Rewriting.Draft(ctx, s.Deps.Store.Pool, body, first)
		if err != nil {
			return err
		}
		if first && firstText != nil {
			d.mu.Lock()
			d.firstText = *firstText
			d.mu.Unlock()
		}
		return nil
	})
	return d
}

func (d *askRewriteDrafts) put(ctx context.Context, text reviewer.Text) {
	switch {
	case text.Body == "" && text.Kind == "" && text.Title == "" && text.Options == nil && !text.Multiple:
		d.writer.Reset(ctx)
	case text.Body != "":
		encoded, err := json.Marshal(text.Body)
		if err == nil {
			d.writer.Put(ctx, encoded)
		}
	}
}

func (d *askRewriteDrafts) first() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.firstText
}

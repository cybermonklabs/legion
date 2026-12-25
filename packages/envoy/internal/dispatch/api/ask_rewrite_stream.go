package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const draftStreamPoll = 200 * time.Millisecond

func (s *server) streamAskRewrite(w http.ResponseWriter, r *http.Request) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	id := r.PathValue("id")
	if !s.readsProjectOf(w, r, s.projectOfAsk, errorf(apicode.NotFound, "no ask has the id %s", id)) {
		return
	}
	person, _ := personLogin(actor)
	options := draftstream.Options{Poll: draftStreamPoll, Bound: askRewriteBound(), Clock: s.clock()}
	draftstream.Serve(w, r, options, func(ctx context.Context) (json.RawMessage, bool, error) {
		return s.askRewriteDraft(ctx, id, person)
	})
}

var askRewriteDraftStatement = `
	select case when mine then r.draft end, case when mine then r.draft_options end, running
	from ask_rewrites r,
		lateral (select r.state = 'rewriting' and not ` + stoppedRun("r", askRewriteBound()) + ` as running) l,
		lateral (select running and r.asked_by->>'kind' = 'user' and r.asked_by->>'id' = $2 as mine) m
	where r.ask_id = $1`

type askRewriteDraftText struct {
	Body    string                  `json:"body"`
	Options []askRewriteDraftOption `json:"options,omitempty"`
}

type askRewriteDraftOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

func (s *server) askRewriteDraft(ctx context.Context, id, person string) (json.RawMessage, bool, error) {
	var (
		draft   *string
		options []byte
		running bool
	)
	err := s.deps.Store.Pool.QueryRow(ctx, askRewriteDraftStatement, id, person).Scan(&draft, &options, &running)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, true, nil
	case err != nil:
		return nil, false, err
	case draft == nil:
		return nil, !running, nil
	}
	text := askRewriteDraftText{Body: *draft}
	if len(options) > 0 {
		if err := json.Unmarshal(options, &text.Options); err != nil {
			return nil, false, err
		}
	}
	encoded, err := json.Marshal(text)
	return encoded, false, err
}

const rewriteDraftPeriod = 150 * time.Millisecond

type askRewriteDrafts struct {
	writer *modelrun.Drafts

	mu        sync.Mutex
	firstText time.Time
}

func (s *server) newAskRewriteDrafts(run askRewriteRun) *askRewriteDrafts {
	d := &askRewriteDrafts{}
	d.writer = modelrun.NewDrafts(rewriteDraftPeriod, s.clock(), func(ctx context.Context, draft json.RawMessage, first bool) error {
		var text *askRewriteDraftText
		if err := json.Unmarshal(draft, &text); err != nil {
			return err
		}
		var (
			body    *string
			options []byte
		)
		if text != nil {
			body = &text.Body
			if len(text.Options) > 0 {
				encoded, err := json.Marshal(text.Options)
				if err != nil {
					return err
				}
				options = encoded
			}
		}
		var firstText *time.Time
		err := s.deps.Store.Pool.QueryRow(ctx, `
			update ask_rewrites set draft = $3, draft_options = $5,
				first_text_at = case when $4 then coalesce(first_text_at, now()) else first_text_at end
			where ask_id = $1 and run = $2 and state = 'rewriting'
			returning first_text_at`, run.askID, run.run, body, first, options).Scan(&firstText)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil
		case err != nil:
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
		draft := askRewriteDraftText{Body: text.Body}
		for _, option := range text.Options {
			if option.Label == "" {
				continue
			}
			draft.Options = append(draft.Options, askRewriteDraftOption{Label: option.Label, Description: option.Description})
		}
		encoded, err := json.Marshal(draft)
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

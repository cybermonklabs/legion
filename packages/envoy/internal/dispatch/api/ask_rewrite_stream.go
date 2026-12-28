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
	readAtPresentAccess := s.followAccess(actor)
	draftstream.Serve(w, r, options, func(ctx context.Context) (draft json.RawMessage, done bool, err error) {
		err = readAtPresentAccess(ctx, func(ctx context.Context) (err error) {
			draft, done, err = s.askRewriteDraft(ctx, id, person)
			return err
		})
		return draft, done, err
	})
}

var askRewriteDraftStatement = `
	select case when running and r.asked_by->>'kind' = 'user' and r.asked_by->>'id' = $2 then r.draft end, running
	from ask_rewrites r, lateral (select r.state = 'rewriting' and not ` + stoppedRun("r", askRewriteBound()) + ` as running) l
	where r.ask_id = $1`

func (s *server) askRewriteDraft(ctx context.Context, id, person string) (json.RawMessage, bool, error) {
	var (
		draft   *string
		running bool
	)
	err := s.deps.Store.Pool.QueryRow(ctx, askRewriteDraftStatement, id, person).Scan(&draft, &running)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, true, nil
	case err != nil:
		return nil, false, err
	case draft == nil:
		return nil, !running, nil
	}
	encoded, err := json.Marshal(struct {
		Body string `json:"body"`
	}{*draft})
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
		var body *string
		if err := json.Unmarshal(draft, &body); err != nil {
			return err
		}
		var firstText *time.Time
		err := s.deps.Store.Pool.QueryRow(ctx, `
			update ask_rewrites set draft = $3,
				first_text_at = case when $4 then coalesce(first_text_at, now()) else first_text_at end
			where ask_id = $1 and run = $2 and state = 'rewriting'
			returning first_text_at`, run.askID, run.run, body, first).Scan(&firstText)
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

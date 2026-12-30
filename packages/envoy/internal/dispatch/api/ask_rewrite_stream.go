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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func (s *server) streamAskRewrite(w http.ResponseWriter, r *http.Request) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	id := r.PathValue("id")
	if !s.ReadsProjectOf(w, r, s.projectOfAsk, core.Errorf(apicode.NotFound, "no ask has the id %s", id)) {
		return
	}
	person, _ := core.PersonLogin(actor)
	var started *time.Time
	var invalid bool
	if value := core.V2Query[askRewriteStreamQuery](r).At; value != nil {
		at, err := time.Parse(time.RFC3339Nano, *value)
		started = &at
		invalid = err != nil
	}
	options := draftstream.Options{Poll: core.DraftStreamPoll, Bound: core.AskRewriteBound(), Clock: s.Clock()}
	draftstream.Serve(w, r, options, func(ctx context.Context) (json.RawMessage, bool, error) {
		if invalid {
			return nil, true, nil
		}
		return s.askRewriteDraft(ctx, id, person, started)
	})
}

var askRewriteDraftStatement = `
	select case when running and r.asked_by->>'kind' = 'user' and r.asked_by->>'id' = $2 then r.draft end, running
	from ask_rewrites r, lateral (select r.state = 'rewriting' and not ` + core.StoppedRun("r", core.AskRewriteBound()) + ` as running) l
	where r.ask_id = $1 and ($3::timestamptz is null or r.started_at = $3)`

func (s *server) askRewriteDraft(ctx context.Context, id, person string, started *time.Time) (json.RawMessage, bool, error) {
	var (
		draft   *string
		running bool
	)
	err := s.Deps.Store.Pool.QueryRow(ctx, askRewriteDraftStatement, id, person, started).Scan(&draft, &running)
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

type askRewriteDrafts struct {
	writer *modelrun.Drafts

	mu        sync.Mutex
	firstText time.Time
}

func (s *server) newAskRewriteDrafts(run askRewriteRun) *askRewriteDrafts {
	d := &askRewriteDrafts{}
	d.writer = modelrun.NewDrafts(core.RewriteDraftPeriod, s.Clock(), func(ctx context.Context, draft json.RawMessage, first bool) error {
		var body *string
		if err := json.Unmarshal(draft, &body); err != nil {
			return err
		}
		var firstText *time.Time
		err := s.Deps.Store.Pool.QueryRow(ctx, `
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

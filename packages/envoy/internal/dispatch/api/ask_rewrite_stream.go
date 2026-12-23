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

// ask_rewrite_stream.go serves GET /asks/{id}/rewrites/stream at /api/v1 and /api/v2, the draft
// of a person's Rewrite as the model writes it, and writes that draft into the run's ask_rewrites
// row (askRewriteDrafts), which runAskRewrite (ask_rewrite.go) hands the model's drafts to. The
// draft holds the words of the person who pressed (reviewer's reader words) and is not yet checked
// by Preserve, so the stream serves it to that person alone: any other reader of the ask gets the
// end frame once the run no longer runs, and then reads the applied rewrite or the failure.

// draftStreamPoll is how often a draft stream reads its run's row (draftstream.Options.Poll).
const draftStreamPoll = 200 * time.Millisecond

// streamAskRewrite is GET /asks/{id}/rewrites/stream: the draft of the ask's Rewrite as the model
// writes it (draftstream.Serve), as {"body": <question so far>}, to the person who pressed, until
// the run no longer runs or the run's bound passed. Any other caller who reads the ask gets no
// draft, only the end frame. An ask of a project the caller does not read answers as one that
// does not exist, and an ask with no run in progress one end frame.
func (s *server) streamAskRewrite(w http.ResponseWriter, r *http.Request) {
	// The caller as actingReader resolves it, with its credential kept: the person a person-scope
	// credential acts for is the one a press records as asked_by (actingPerson).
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

// askRewriteDraftStatement reads, $1 an ask's id and $2 a person's login, its run's draft while
// the run still runs (stoppedRun) and that person pressed it (asked_by), else null, with whether
// it runs: no row for an ask no run ever took.
var askRewriteDraftStatement = `
	select case when running and r.asked_by->>'kind' = 'user' and r.asked_by->>'id' = $2 then r.draft end, running
	from ask_rewrites r, lateral (select r.state = 'rewriting' and not ` + stoppedRun("r", askRewriteBound()) + ` as running) l
	where r.ask_id = $1`

// askRewriteDraft is the draft stream's read of the ask id's run for person, the login of the
// stream's caller, "" for a caller who acts for no person (draftstream.Source): the draft so far
// as {"body": …} where person pressed, none for a run with no draft yet or another person's run,
// and done once the run no longer runs or for an ask with no run.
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

// rewriteDraftPeriod is how often a run writes its draft to its row at most (modelrun.Drafts).
const rewriteDraftPeriod = 150 * time.Millisecond

// askRewriteDrafts writes a run's draft, the question so far, into its row as the model writes
// it (modelrun.Drafts), only while the row's run is this run and still rewriting; the first draft
// that holds words marks the row's first_text_at.
type askRewriteDrafts struct {
	writer *modelrun.Drafts

	mu sync.Mutex
	// firstText is when the first draft was stored, zero before it.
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

// put takes one draft of the reviewer's draft callback: a try's start, the zero Text, starts the
// draft again, and a draft whose question holds words is held for the row.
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

// first is when the run's first draft was stored, zero where none was.
func (d *askRewriteDrafts) first() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.firstText
}

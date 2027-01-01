package going

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

const goingRequestColumns = `id::text, author, project, words, created_at, ends_at`

const goingEventColumns = `sequence, name, data`

const goingTerminalWrites = 3

var errGoingRunGone = fmt.Errorf("the record holds no such run: %w", pgx.ErrNoRows)

type GoingRequest struct {
	ID        string                   `json:"id"`
	Author    model.Actor              `json:"author"`
	Project   string                   `json:"project"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	CreatedAt time.Time                `json:"created_at"`
	EndsAt    time.Time                `json:"ends_at"`
}

func (request *GoingRequest) texts(visit graphkit.TextVisit) {
	graphkit.VisitTreeText(visit, &request.WordsTree, request.Words)
}

func (request *GoingRequest) shape(reader *texttrees.Reader) {
	request.texts(reader.Text)
}

type GoingRunState struct {
	Terminal     int
	PastDeadline bool
	Withdrawn    bool
}

func (s *Server) RecordGoingRequest(ctx context.Context, author model.Actor, project, words string) (GoingRequest, error) {
	run := graphstore.Interaction{Author: author.Recorded(), Project: project, Words: words}
	stored, err := json.Marshal(run.Author)
	if err != nil {
		return GoingRequest{}, err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return GoingRequest{}, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, now(), now() + make_interval(secs => $1)`,
		s.runLease().Seconds()).Scan(&run.ID, &run.At, &run.EndsAt); err != nil {
		return GoingRequest{}, err
	}
	nodes, tuples := graphstore.InteractionFacts(run)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return GoingRequest{}, fmt.Errorf("write the interaction node of run %s: %w", run.ID, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into going_requests (id, author, project, words, created_at, ends_at, card_person, asked_by)
		values ($1::uuid, $2::jsonb, $3::text, $4::text, $5, $6, $7, nullif($8, ''))
	`, run.ID, stored, project, words, run.At, run.EndsAt, shortCardPerson(run.Author), access.WriterMark(author)); err != nil {
		return GoingRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return GoingRequest{}, err
	}
	return GoingRequest{ID: run.ID, Author: run.Author, Project: project, Words: words, CreatedAt: run.At, EndsAt: run.EndsAt}, nil
}

// ReadGoingRequest reads question id for a caller whom GoingRunIsTheCallers then holds to the author. Once a project is
// private, it leaves out a question of a project that the caller does not see, and one that another personal token of
// the same author asked, or that no row says which one did. It also leaves out a question of no project from a caller
// whose list names a project that they do not see, since the answer can hold that project's words.
func (s *Server) ReadGoingRequest(ctx context.Context, id string, caller model.Actor) (GoingRequest, error) {
	defer core.AuthTimeOf(ctx).Span()()
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return GoingRequest{}, err
	}
	return scanGoingRequest(s.Deps.Store.Pool.QueryRow(ctx, `
		with reading as materialized (select `+access.ResolveArgumentSQL("$2")+` as viewer)
		select `+goingRequestColumns+` from going_requests, reading where id = $1::uuid
			and (not `+access.ViewerFlag("reading.viewer", "private")+` or (($3::text is null or asked_by = $3)
				and not `+access.ProjectKeyHiddenClause("going_requests.project", "reading.viewer")+`
				and not (going_requests.project = '' and `+access.MissesListedProjectClause("reading.viewer")+`)))
	`, id, credential, access.TokenMark(caller)))
}

// readLiveGoingRun is the run id names as a write made for it reads it (WithinGoingRun): its
func (s *Server) ReadLiveGoingRun(ctx context.Context, id string) (model.Actor, bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	var stored []byte
	var live bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select author, now() < r.ends_at and `+graphstore.RunEndingSQL("r.id")+` is null
		from going_requests r where r.id = $1::uuid
	`, id).Scan(&stored, &live); err != nil {
		return model.Actor{}, false, err
	}
	var author model.Actor
	if err := json.Unmarshal(stored, &author); err != nil {
		return model.Actor{}, false, fmt.Errorf("decode going request author: %w", err)
	}
	return author, live, nil
}

var goingNextFrame = `
	select next.sequence,
	       ` + graphstore.FrameValueSQL("next.sequence", "$2::text", "$3::jsonb") + `,
	       next.ended,
	       now()
	from going_requests r
	cross join lateral (
		select ` + graphstore.RunNextSequenceSQL("r.id") + ` as sequence,
		       ` + graphstore.RunEndingSQL("r.id") + ` is not null as ended
	) next
	where r.id = $1::uuid
	for key share of r`

const goingFrameRow = `
	insert into going_events (request_id, sequence, name, data)
	values ($1::uuid, $2, $3::text, $4::jsonb)
	on conflict do nothing
	returning sequence`

type goingFrameStore interface {
	Begin(context.Context) (pgx.Tx, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

func appendGoingEvent(ctx context.Context, pool goingFrameStore, requestID string, event going.Event) (int, error) {
	data, err := json.Marshal(event.Data)
	if err != nil {
		return 0, err
	}
	tx, err := beginGoingFrame(ctx, pool, requestID)
	if errors.Is(err, errGoingRunNodeHeld) {
		tx, err = beginGoingFrame(ctx, pool, requestID)
	}
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var sequence int
	var value string
	var ended bool
	var at time.Time
	err = tx.QueryRow(ctx, goingNextFrame, requestID, event.Name, data).Scan(&sequence, &value, &ended, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errGoingRunGone
	}
	if err != nil {
		return 0, fmt.Errorf("read the next frame of run %s: %w", requestID, err)
	}
	if ended {
		return 0, pgx.ErrNoRows
	}
	batch := &pgx.Batch{}
	if err := graphstore.QueueFrameTuple(batch, graphstore.FrameTuple(requestID, value, at)); err != nil {
		return 0, fmt.Errorf("append frame %d of run %s: %w", sequence, requestID, err)
	}
	batch.Queue(goingFrameRow, requestID, sequence, event.Name, data)
	results := tx.SendBatch(ctx, batch)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return 0, fmt.Errorf("append frame %d of run %s: %w", sequence, requestID, err)
	}
	rowErr := results.QueryRow().Scan(&sequence)
	if err := results.Close(); rowErr == nil {
		rowErr = err
	}
	if rowErr != nil {
		return 0, rowErr
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return sequence, nil
}

func beginGoingFrame(ctx context.Context, pool goingFrameStore, requestID string) (pgx.Tx, error) {
	tx, err := pool.Begin(store.AsideFromRequest(ctx))
	if err != nil {
		return nil, fmt.Errorf("begin a frame of run %s: %w", requestID, err)
	}
	if err := lockGoingRun(ctx, tx, requestID); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

var errGoingRunNodeHeld = errors.New("the run's interaction node is held by another transaction")

const goingRunNodeTaken = graphstore.NodeRowLockSQL + ` skip locked`

func lockGoingRun(ctx context.Context, tx pgx.Tx, requestID string) error {
	locked, err := graphstore.LockInteraction(ctx, tx, requestID)
	if err != nil || locked {
		return err
	}
	written, err := graphstore.WriteRun(ctx, tx, requestID)
	if err != nil {
		return err
	}
	if !written.Held {
		return errGoingRunGone
	}
	taken, err := tx.Exec(ctx, goingRunNodeTaken, graphstore.KindInteraction, requestID)
	if err != nil {
		return fmt.Errorf("lock the interaction node of run %s: %w", requestID, err)
	}
	if taken.RowsAffected() == 0 {
		return errGoingRunNodeHeld
	}
	return nil
}

func endGoingRun(ctx context.Context, pool goingFrameStore, requestID string, event going.Event) (core.GoingEvent, error) {
	if !event.Terminal() {
		return core.GoingEvent{}, fmt.Errorf("end going run %s: %s is not a terminal event", requestID, event.Name)
	}
	for range goingTerminalWrites {
		sequence, err := appendGoingEvent(ctx, pool, requestID, event)
		if err == nil {
			return core.GoingEvent{Sequence: sequence, Event: event}, nil
		}
		if errors.Is(err, errGoingRunGone) || !errors.Is(err, pgx.ErrNoRows) {
			return core.GoingEvent{}, err
		}
		stored, err := readGoingTerminalEvent(ctx, pool, requestID)
		if err == nil {
			return stored, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return core.GoingEvent{}, err
		}
	}
	return core.GoingEvent{}, fmt.Errorf("end going run %s: %d writes each lost their sequence", requestID, goingTerminalWrites)
}

func readGoingTerminalEvent(ctx context.Context, pool goingFrameStore, requestID string) (core.GoingEvent, error) {
	return scanGoingEvent(pool.QueryRow(ctx, `
		select `+goingEventColumns+`
		from going_events
		where request_id = $1::uuid and name in (`+graphstore.TerminalFrameNamesSQL+`)
	`, requestID))
}

const goingEventsAfter = `
	select ` + goingEventColumns + `
	from going_events
	where request_id = $1::uuid and sequence > $2
	order by sequence`

const goingRunEndingGrace = time.Second

const goingRunLease = 30 * time.Second

func (s *Server) runLease() time.Duration {
	return cmp.Or(s.Deps.GoingRunLease, goingRunLease)
}

var goingRunRenewal = `
	update going_requests r set ends_at = clock_timestamp() + make_interval(secs => $2)
	where r.id = $1::uuid and r.ends_at > clock_timestamp() and ` + graphstore.RunEndingSQL("r.id") + ` is null`

func renewGoingRun(ctx context.Context, pool *store.Pool, id string, lease time.Duration) (bool, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select from going_requests where id = $1::uuid for no key update`, id); err != nil {
		return false, err
	}
	renewed, err := tx.Exec(ctx, goingRunRenewal, id, lease.Seconds())
	if err != nil {
		return false, err
	}
	return renewed.RowsAffected() == 1, tx.Commit(ctx)
}

func (s *Server) keepGoingRunLeased(ctx context.Context, cancel context.CancelCauseFunc, id string) func() {
	lease := s.runLease()
	renewing, stop := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-renewing.Done():
				return
			case <-s.Clock().After(lease / 3):
			}
			renewed, err := renewGoingRun(renewing, s.Deps.Store.Pool, id, lease)
			switch {
			case renewing.Err() != nil:
				return
			case err != nil:
				slog.Warn("dispatch going: renew the run's lease", "request", id, "error", err)
			case !renewed:
				cancel(going.Stop{Code: contracts.GoingErrorAnswerDidNotArrive})
				return
			}
		}
	}()
	return func() { stop(); <-done }
}

func goingRunPastGrace(cut string) string {
	return fmt.Sprintf("%s >= r.ends_at + interval '%d milliseconds'", cut, goingRunEndingGrace.Milliseconds())
}

var goingRunStateOf = `
	select coalesce(` + graphstore.RunEndingSQL("r.id") + `, 0),
	       ` + goingRunPastGrace("coalesce($2::timestamptz, now())") + `,
	       ` + graphstore.RunWithdrawnSQL("r.id") + `
	from going_requests r
	where r.id = $1::uuid`

func (s *Server) ReadGoingStream(ctx context.Context, requestID string, after int) ([]core.GoingEvent, GoingRunState, error) {
	return s.ReadGoingStreamAt(ctx, requestID, after, nil)
}

func (s *Server) ReadGoingStreamAt(ctx context.Context, requestID string, after int, cut *time.Time) ([]core.GoingEvent, GoingRunState, error) {
	var frames []core.GoingEvent
	var state GoingRunState
	batch := &pgx.Batch{}
	batch.Queue(goingEventsAfter, requestID, after).Query(func(rows pgx.Rows) error {
		collected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.GoingEvent, error) {
			return scanGoingEvent(row)
		})
		frames = collected
		return err
	})
	batch.Queue(goingRunStateOf, requestID, cut).QueryRow(func(row pgx.Row) error {
		return row.Scan(&state.Terminal, &state.PastDeadline, &state.Withdrawn)
	})
	if err := s.Deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return nil, GoingRunState{}, err
	}
	return frames, state, nil
}

func (s *Server) goingWithdrawal(ctx context.Context, requestID string, state GoingRunState) (core.GoingEvent, error) {
	ending := state.Terminal
	if ending == 0 {
		stored, err := endGoingRun(ctx, s.Deps.Store.Pool, requestID, graphstore.RunWithdrawal)
		if err != nil {
			return core.GoingEvent{}, err
		}
		ending = stored.Sequence
	}
	return core.GoingEvent{Sequence: ending, Event: graphstore.RunWithdrawal}, nil
}

func (s *Server) RecordGoingSources(ctx context.Context, requestID string, hits []going.Hit, texts map[string]going.Body, counted []string) error {
	if len(hits) == 0 {
		return nil
	}
	kinds, ids := make([]string, 0, len(hits)), make([]string, 0, len(hits))
	var comments, messages []string
	for _, hit := range hits {
		kinds, ids = append(kinds, hit.Kind), append(ids, hit.ID)
		if _, given := texts[hit.Key()]; !given {
			continue
		}
		switch refs.ItemKind(hit.Kind) {
		case refs.ItemComment:
			comments = append(comments, hit.ID)
		case refs.ItemMessage:
			messages = append(messages, hit.ID)
		}
	}
	for _, key := range counted {
		kinds, ids = append(kinds, "issue"), append(ids, key)
	}
	return searchkit.Of(s.Server).ExecRecord(ctx, `
		with sources as (
			insert into going_request_sources (request_id, kind, item_id)
			select $1::uuid, source.kind, source.item_id from unnest($2::text[], $3::text[]) as source(kind, item_id)
			on conflict do nothing
		)
		insert into going_request_posts (request_id, comment_id, message_id)
		select $1::uuid, post, null::uuid from unnest($4::uuid[]) as post
		union all
		select $1::uuid, null::uuid, post from unnest($5::uuid[]) as post
	`, requestID, kinds, ids, comments, messages)
}

func scanGoingRequest(row pgx.Row) (GoingRequest, error) {
	var request GoingRequest
	var author []byte
	if err := row.Scan(&request.ID, &author, &request.Project, &request.Words, &request.CreatedAt, &request.EndsAt); err != nil {
		return GoingRequest{}, err
	}
	if err := json.Unmarshal(author, &request.Author); err != nil {
		return GoingRequest{}, fmt.Errorf("decode going request author: %w", err)
	}
	return request, nil
}

func scanGoingEvent(row pgx.Row) (core.GoingEvent, error) {
	var event core.GoingEvent
	var data []byte
	if err := row.Scan(&event.Sequence, &event.Event.Name, &data); err != nil {
		return core.GoingEvent{}, err
	}
	event.Event.Data = json.RawMessage(data)
	return event, nil
}

var goingOverdueRuns = `
	select r.id::text
	from going_requests r
	where ` + goingRunPastGrace("coalesce($1::timestamptz, now())") + `
	  and ` + graphstore.RunEndingSQL("r.id") + ` is null
	order by r.ends_at, r.id
	limit $2`

func SweepGoingRequests(ctx context.Context, pool *store.Pool, cut *time.Time) error {
	return errors.Join(endOverdueGoingRuns(ctx, pool, cut), goRunsPastTheHour(ctx, pool, cut))
}

func endOverdueGoingRuns(ctx context.Context, pool *store.Pool, cut *time.Time) error {
	deadline := going.Fault(contracts.GoingErrorAnswerDidNotArrive)
	return eachGoingRun(ctx, pool, "read the overdue runs", goingOverdueRuns, []any{cut, apiMoveCore.MaintenanceSweepBatch}, func(id string) error {
		if _, err := endGoingRun(ctx, pool, id, deadline); err != nil && !errors.Is(err, errGoingRunGone) {
			return err
		}
		return nil
	})
}

func eachGoingRun(ctx context.Context, pool *store.Pool, read, statement string, args []any, take func(id string) error) error {
	if apiMoveCore.SweepStopped(ctx) {
		return fmt.Errorf("%s: %w", read, cmp.Or(ctx.Err(), apiMoveCore.ErrSweepCutoff))
	}
	rows, err := pool.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", read, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("%s: %w", read, err)
	}
	var failed []error
	for _, id := range ids {
		if apiMoveCore.SweepStopped(ctx) {
			return errors.Join(append(failed, cmp.Or(ctx.Err(), apiMoveCore.ErrSweepCutoff))...)
		}
		if err := take(id); err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

const goingGoneBatch = 200

var goingSweepActor = model.Actor{Kind: "system", ID: "going-sweep"}

var goingRunsPastTheHour = `
	select r.id::text
	from going_requests r
	where r.created_at < coalesce($3::timestamptz, now()) - make_interval(secs => $1)
	  and not (r.ends_at > coalesce($3::timestamptz, now()) and ` + graphstore.RunEndingSQL("r.id") + ` is null)
	  and not exists (
	        select 1 from graph_nodes n
	        where n.kind = '` + graphstore.KindInteraction + `' and n.id = r.id::text
	          and n.attributes->>'` + graphstore.AttributeSource + `' is distinct from '` + graphstore.SourceGoingRequests + `'
	        offset 0)
	order by r.created_at, r.id
	limit $2`

var goingRowlessRuns = `
	select n.id
	from graph_nodes n
	where ` + graphstore.RowlessRunSQL + `
	  and n.made_at < coalesce($3::timestamptz, now()) - make_interval(secs => $1)
	order by n.made_at
	limit $2`

func goRunsPastTheHour(ctx context.Context, pool *store.Pool, cut *time.Time) error {
	var runsStated, rowlessStated, removed int
	var failed []error
	reads := []struct {
		name      string
		statement string
		stated    *int
	}{
		{"read the runs past the hour", goingRunsPastTheHour, &runsStated},
		{"read the runs past the hour whose rows are gone", goingRowlessRuns, &rowlessStated},
	}
	for _, read := range reads {
		err := eachGoingRun(ctx, pool, read.name, read.statement, []any{contracts.GoingRequestTTL.Seconds(), goingGoneBatch, cut}, func(id string) error {
			done, err := goRunGone(ctx, pool, id)
			if done.stated {
				*read.stated++
			}
			if done.removed {
				removed++
			}
			return err
		})
		if err != nil {
			failed = append(failed, err)
		}
	}
	if runsStated+rowlessStated+removed > 0 {
		slog.Info("dispatch: the going sweep stated the runs past the hour gone",
			"runs_stated_gone", runsStated, "rows_removed", removed, "rowless_nodes_stated_gone", rowlessStated)
	}
	return errors.Join(failed...)
}

type goingRunGone struct {
	stated, removed bool
}

func goRunGone(ctx context.Context, pool *store.Pool, id string) (goingRunGone, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return goingRunGone{}, fmt.Errorf("begin the end of run %s: %w", id, err)
	}
	defer tx.Rollback(ctx)
	err = lockGoingRun(ctx, tx, id)
	if errors.Is(err, errGoingRunGone) || errors.Is(err, errGoingRunNodeHeld) {
		return goingRunGone{}, nil
	}
	if err != nil {
		return goingRunGone{}, err
	}
	node, held, err := graphstore.ReadNode[graphstore.InteractionAttributes](ctx, tx, graphstore.KindInteraction, id)
	if err != nil {
		return goingRunGone{}, err
	}
	if !held || node.Attributes.(graphstore.InteractionAttributes).Source != graphstore.SourceGoingRequests {
		return goingRunGone{}, nil
	}
	var done goingRunGone
	if node.State != graphstore.StateGone {
		if _, err := graphstore.WriteState(ctx, tx, []graphstore.Node{node}, graphstore.StateGone, time.Now().UTC(), goingSweepActor); err != nil {
			return goingRunGone{}, fmt.Errorf("state run %s gone: %w", id, err)
		}
		done.stated = true
	}
	removed, err := tx.Exec(ctx, `delete from going_requests where id = `+store.CanonicalUUID("$1::text"), id)
	if err != nil {
		return goingRunGone{}, fmt.Errorf("remove the rows of run %s: %w", id, err)
	}
	done.removed = removed.RowsAffected() > 0
	if done == (goingRunGone{}) {
		return done, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return goingRunGone{}, fmt.Errorf("commit the end of run %s: %w", id, err)
	}
	return done, nil
}

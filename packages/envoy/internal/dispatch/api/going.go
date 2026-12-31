package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const goingRequestColumns = `id::text, author, project, words, created_at, ends_at`

const goingEventColumns = `sequence, name, data`

const goingTerminalWrites = 3

var errGoingRunGone = fmt.Errorf("the record holds no such run: %w", pgx.ErrNoRows)

func goingRowMissing(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || goingrun.HiddenRow(err)
}

type goingRequest struct {
	ID        string                   `json:"id"`
	Author    model.Actor              `json:"author"`
	Project   string                   `json:"project"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	CreatedAt time.Time                `json:"created_at"`
	EndsAt    time.Time                `json:"ends_at"`
}

func (request *goingRequest) texts(visit core.TextVisit) {
	core.VisitTreeText(visit, &request.WordsTree, request.Words)
}

func (request *goingRequest) shape(reader *texttrees.Reader) {
	request.texts(reader.Text)
}

type goingRunState struct {
	Terminal     int
	PastDeadline bool
	Withdrawn    bool
}

func (s *server) recordGoingRequest(ctx context.Context, author model.Actor, project, words string) (goingRequest, error) {
	run := graphstore.Interaction{Author: author.Recorded(), Project: project, Words: words}
	if _, carried := ctx.Value(core.RequestViewerKey{}).(*core.LazyViewer); carried {
		viewer, err := s.RequestViewer(ctx)
		if err != nil {
			return goingRequest{}, err
		}
		if !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, project) {
			run.Project = ""
		}
	}
	stored, err := json.Marshal(run.Author)
	if err != nil {
		return goingRequest{}, err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return goingRequest{}, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, now(), now() + make_interval(secs => $1)`,
		contracts.GoingRunWindow.Seconds()).Scan(&run.ID, &run.At, &run.EndsAt); err != nil {
		return goingRequest{}, err
	}
	nodes, tuples := graphstore.InteractionFacts(run)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return goingRequest{}, fmt.Errorf("write the interaction node of run %s: %w", run.ID, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into going_requests (id, author, project, words, created_at, ends_at, card_person)
		values ($1::uuid, $2::jsonb, $3::text, $4::text, $5, $6, $7)
	`, run.ID, stored, run.Project, words, run.At, run.EndsAt, shortCardPerson(run.Author)); err != nil {
		return goingRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return goingRequest{}, err
	}
	return goingRequest{ID: run.ID, Author: run.Author, Project: project, Words: words, CreatedAt: run.At, EndsAt: run.EndsAt}, nil
}

func (s *server) readGoingRequest(ctx context.Context, id string) (goingRequest, error) {
	return scanGoingRequest(s.Deps.Store.Pool.QueryRow(ctx, `
		select `+goingRequestColumns+` from going_requests where id = $1::uuid
	`, id))
}

// readLiveGoingRun is the run id names as a write made for it reads it (withinGoingRun): its
func (s *server) readLiveGoingRun(ctx context.Context, id string) (model.Actor, bool, error) {
	var stored []byte
	var live bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select author, now() < ends_at from going_requests where id = $1::uuid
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
	       coalesce(next.ending, 0),
	       now()
	from going_requests r
	cross join lateral (
		select ` + graphstore.RunNextSequenceSQL("r.id") + ` as sequence,
		       ` + graphstore.RunEndingSQL("r.id") + ` as ending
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
	var ending int
	var at time.Time
	err = store.AsOwnerIn(ctx, tx, store.OwnerStatesDerivedGraph, func(owner store.Queryer) error {
		return owner.QueryRow(ctx, goingNextFrame, requestID, event.Name, data).Scan(&sequence, &value, &ending, &at)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errGoingRunGone
	}
	if err != nil {
		return 0, fmt.Errorf("read the next frame of run %s: %w", requestID, err)
	}
	if ending != 0 {
		return 0, goingFrameEnded{sequence: ending}
	}
	batch := &pgx.Batch{}
	if err := graphstore.QueueFrameTuple(batch, graphstore.FrameTuple(requestID, value, at)); err != nil {
		return 0, fmt.Errorf("append frame %d of run %s: %w", sequence, requestID, err)
	}
	batch.Queue(goingFrameRow, requestID, sequence, event.Name, data)
	if err := store.AsOwner(ctx, tx, store.OwnerStatesDerivedGraph, func(owner pgx.Tx) error {
		results := owner.SendBatch(ctx, batch)
		if _, err := results.Exec(); err != nil {
			_ = results.Close()
			return fmt.Errorf("append frame %d of run %s: %w", sequence, requestID, err)
		}
		rowErr := results.QueryRow().Scan(&sequence)
		if err := results.Close(); rowErr == nil {
			rowErr = err
		}
		return rowErr
	}); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return sequence, nil
}

func beginGoingFrame(ctx context.Context, pool goingFrameStore, requestID string) (pgx.Tx, error) {
	tx, err := pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return nil, fmt.Errorf("begin a frame of run %s: %w", requestID, err)
	}
	if err := store.AsOwner(ctx, tx, store.OwnerStatesDerivedGraph, func(owner pgx.Tx) error {
		return lockGoingRun(ctx, owner, requestID)
	}); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

var errGoingRunNodeHeld = errors.New("the run's interaction node is held by another transaction")

type goingFrameEnded struct{ sequence int }

func (goingFrameEnded) Error() string { return "the Going run already has a terminal frame" }

func (goingFrameEnded) Unwrap() error { return pgx.ErrNoRows }

const goingRunNodeTaken = graphstore.NodeRowLockSQL + ` skip locked`

func lockGoingRun(ctx context.Context, tx pgx.Tx, requestID string) error {
	locked, err := graphstore.LockInteraction(ctx, tx, requestID)
	if err != nil || locked {
		return err
	}
	var written graphstore.RunWritten
	err = store.AsOwner(ctx, tx, store.OwnerStatesDerivedGraph, func(owner pgx.Tx) error {
		var err error
		written, err = graphstore.WriteRun(ctx, owner, requestID)
		return err
	})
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
		var ended goingFrameEnded
		if errors.As(err, &ended) {
			stored, readErr := readGoingTerminalEvent(ctx, pool, requestID)
			if errors.Is(readErr, pgx.ErrNoRows) {
				return core.GoingEvent{}, ended
			}
			return stored, readErr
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

func goingRunPastGrace(cut string) string {
	return fmt.Sprintf("%s >= r.ends_at + interval '%d milliseconds'", cut, goingRunEndingGrace.Milliseconds())
}

var goingRunStateOf = `
	select coalesce(` + graphstore.RunEndingSQL("r.id") + `, 0),
	       ` + goingRunPastGrace("coalesce($2::timestamptz, now())") + `,
	       ` + graphstore.RunWithdrawnSQL("r.id") + `
	from going_requests r
	where r.id = $1::uuid`

func readGoingStreamIn(ctx context.Context, q interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}, requestID string, after int, cut *time.Time) ([]core.GoingEvent, goingRunState, error) {
	var frames []core.GoingEvent
	var state goingRunState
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
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, goingRunState{}, err
	}
	return frames, state, nil
}

func (s *server) goingWithdrawal(ctx context.Context, requestID string, state goingRunState) (core.GoingEvent, error) {
	ending := state.Terminal
	if ending == 0 {
		stored, err := endGoingRun(ctx, s.Deps.Store.Pool, requestID, graphstore.RunWithdrawal)
		var ended goingFrameEnded
		if errors.As(err, &ended) {
			ending = ended.sequence
		} else if err != nil {
			return core.GoingEvent{}, err
		} else {
			ending = stored.Sequence
		}
	}
	return core.GoingEvent{Sequence: ending, Event: graphstore.RunWithdrawal}, nil
}

type goingSource struct {
	kind, id      string
	holderUnnamed bool
}

// recordGoingSources stores what a run gives its model: hits, and before them what goingItemTextProtected read for them.
// An answer about an issue counts as unfinished while an agent holds the issue, unless the run already names an agent
// when the issue is stored, or the issue says that the model read no agent's name. Who held it is what that read says:
// the agent can have let the issue go since, and its name stands in the text. No source is given twice, since the row
// policy judges the second one too, and refuses it to a limited member where it says less than the first.
func (s *server) recordGoingSources(ctx context.Context, requestID string, hits []going.Hit, texts map[string]going.Body, read []goingSource) error {
	if len(hits) == 0 {
		return nil
	}
	var kinds, ids, comments, messages []string
	var unnamed []bool
	stored := map[string]bool{}
	add := func(source goingSource) {
		if key := (going.Hit{Kind: source.kind, ID: source.id}).Key(); !stored[key] {
			stored[key] = true
			kinds, ids, unnamed = append(kinds, source.kind), append(ids, source.id), append(unnamed, source.holderUnnamed)
		}
	}
	for _, source := range read {
		add(source)
	}
	for _, hit := range hits {
		add(goingSource{kind: hit.Kind, id: hit.ID, holderUnnamed: hit.Kind == "issue" && texts[hit.Key()].Fields == ""})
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
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockGoingSources(ctx, tx, requestID, kinds, ids, comments, messages); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		with sources as (
			insert into going_request_sources (request_id, kind, item_id, holder_unnamed)
			select $1::uuid, source.kind, source.item_id, source.holder_unnamed
			from unnest($2::text[], $3::text[], $6::boolean[]) as source(kind, item_id, holder_unnamed)
			on conflict do nothing
		)
		insert into going_request_posts (request_id, comment_id, message_id)
		select $1::uuid, post, null::uuid from unnest($4::uuid[]) as post
		union all
		select $1::uuid, null::uuid, post from unnest($5::uuid[]) as post
	`, requestID, kinds, ids, comments, messages, unnamed)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// lockGoingSources takes the sources before their request: a change of a source's keys holds the
// source and then takes the requests that name it.
func lockGoingSources(ctx context.Context, tx pgx.Tx, requestID string, kinds, ids, comments, messages []string) error {
	if err := store.ExecLockWait(ctx, tx, `
		select public.dispatch_lock_going_inputs($1::uuid, $2::text[], $3::text[], $4::uuid[], $5::uuid[])
	`, requestID, kinds, ids, comments, messages); err != nil {
		return err
	}
	return store.ExecLockWait(ctx, tx, `
		select 1 from going_requests where id = $1::uuid for no key update
	`, requestID)
}

func scanGoingRequest(row pgx.Row) (goingRequest, error) {
	var request goingRequest
	var author []byte
	if err := row.Scan(&request.ID, &author, &request.Project, &request.Words, &request.CreatedAt, &request.EndsAt); err != nil {
		return goingRequest{}, err
	}
	if err := json.Unmarshal(author, &request.Author); err != nil {
		return goingRequest{}, fmt.Errorf("decode going request author: %w", err)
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

func sweepGoingRequests(ctx context.Context, pool *store.Pool, cut *time.Time) error {
	return errors.Join(endOverdueGoingRuns(ctx, pool, cut), goRunsPastTheHour(ctx, pool, cut))
}

func endOverdueGoingRuns(ctx context.Context, pool *store.Pool, cut *time.Time) error {
	deadline := going.Fault(contracts.GoingErrorAnswerDidNotArrive)
	return eachGoingRun(ctx, pool, "read the overdue runs", goingOverdueRuns, []any{cut, maintenanceSweepBatch}, func(id string) error {
		if _, err := endGoingRun(ctx, pool, id, deadline); err != nil && !errors.Is(err, errGoingRunGone) {
			return err
		}
		return nil
	})
}

func eachGoingRun(ctx context.Context, pool *store.Pool, read, statement string, args []any, take func(id string) error) error {
	if sweepStopped(ctx) {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: %w", read, err)
		}
		return nil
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
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failed, err)...)
		}
		if sweepStopped(ctx) {
			break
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

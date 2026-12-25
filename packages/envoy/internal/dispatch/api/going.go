package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const goingRequestColumns = `id::text, author, project, words, created_at, ends_at`

const goingEventColumns = `sequence, name, data`

const goingTerminalWrites = 3

var errGoingRunGone = fmt.Errorf("the record holds no such run: %w", pgx.ErrNoRows)

type goingRequest struct {
	ID        string                   `json:"id"`
	Author    model.Actor              `json:"author"`
	Project   string                   `json:"project"`
	Words     string                   `json:"words"`
	WordsTree displaymodel.DisplayTree `json:"words_tree,omitempty"`
	CreatedAt time.Time                `json:"created_at"`
	EndsAt    time.Time                `json:"ends_at"`
}

func (request *goingRequest) texts(visit textVisit) {
	visitTreeText(visit, &request.WordsTree, request.Words)
}

func (request *goingRequest) shape(reader *displayTreeReader) {
	request.texts(reader.text)
}

type goingEvent struct {
	Sequence int
	Event    going.Event
}

type goingRunState struct {
	Terminal     int
	PastDeadline bool
	Withdrawn    bool
}

func (s *server) recordGoingRequest(ctx context.Context, author model.Actor, project, words string) (goingRequest, error) {
	run := graphstore.Interaction{Author: author.Recorded(), Project: project, Words: words}
	stored, err := json.Marshal(run.Author)
	if err != nil {
		return goingRequest{}, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return goingRequest{}, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `select gen_random_uuid()::text, now(), now() + make_interval(secs => $1)`,
		contracts.GoingRunWindow.Seconds()).Scan(&run.ID, &run.At, &run.EndsAt); err != nil {
		return goingRequest{}, err
	}
	nodes, tuples := graphstore.InteractionFacts(run)
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(author)); err != nil {
		return goingRequest{}, err
	}
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		return goingRequest{}, fmt.Errorf("write the interaction node of run %s: %w", run.ID, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into going_requests (id, author, project, words, created_at, ends_at)
		values ($1::uuid, $2::jsonb, $3::text, $4::text, $5, $6)
	`, run.ID, stored, project, words, run.At, run.EndsAt); err != nil {
		return goingRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return goingRequest{}, err
	}
	return goingRequest{ID: run.ID, Author: run.Author, Project: project, Words: words, CreatedAt: run.At, EndsAt: run.EndsAt}, nil
}

func (s *server) readGoingRequest(ctx context.Context, id string) (goingRequest, error) {
	return scanGoingRequest(s.deps.Store.Pool.QueryRow(ctx, `
		select `+goingRequestColumns+` from going_requests where id = $1::uuid
	`, id))
}

// readLiveGoingRun is the run id names as a write made for it reads it (withinGoingRun): its
func (s *server) readLiveGoingRun(ctx context.Context, id string) (model.Actor, bool, error) {
	var stored []byte
	var live bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `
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

// appendGoingEvent stores event as the run's next frame and answers its sequence.
// The recording producer supplies its committed-node plan; other callers discover
// the complete plan without locking before beginning each transaction.
// Each frame opens one tracked graph transaction before its first row lock, declaring
// the interaction and, when absent, every author node WriteRun may write. It then
// takes the interaction row before going_requests. These are separate batches so
// preparing the later statement cannot take a later table before the node's row.
// A missing-node attempt rolls back its transaction and open, then begins once more with a
// newly read plan, in either of two cases: it finds a newly committed node another transaction
// holds (skip locked, errGoingRunNodeHeld), or WriteRun's locked reread finds an author or node
// set other than the plan declared (graphstore.ErrRunPlanChanged). A second failure is its answer.
func appendGoingEvent(ctx context.Context, pool *store.Pool, requestID string, event going.Event, known ...graphstore.RunPlan) (int, error) {
	data, err := json.Marshal(event.Data)
	if err != nil {
		return 0, err
	}
	var plan *graphstore.RunPlan
	if len(known) > 0 {
		plan = &known[0]
	}
	tx, err := beginGoingFrame(ctx, pool, requestID, plan)
	if errors.Is(err, errGoingRunNodeHeld) || errors.Is(err, graphstore.ErrRunPlanChanged) {
		tx, err = beginGoingFrame(ctx, pool, requestID, plan)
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
	batch := store.NewWriteBatch(ctx)
	if err := graphstore.QueueFrameTuple(&batch, graphstore.FrameTuple(requestID, value, at)); err != nil {
		return 0, fmt.Errorf("append frame %d of run %s: %w", sequence, requestID, err)
	}
	batch.Queue("", goingFrameRow, requestID, sequence, event.Name, data).QueryRow(func(row pgx.Row) error {
		return row.Scan(&sequence)
	})
	// The frame's batch is its transaction's last: it carries the commit tail, so the commit sends
	// COMMIT alone.
	if err := batch.SendLast(ctx, tx); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
		return 0, fmt.Errorf("append frame %d of run %s: %w", sequence, requestID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return sequence, nil
}

// Each run writer uses a service identity, not the run's author.
var (
	goingFrameWriter = graphstore.WriterOf(graphstore.FrameWriter)
	goingSweepWriter = graphstore.WriterOf(goingSweepActor)
)

// beginGoingFrame discards the parent request's keyed-write commit step.
func beginGoingFrame(ctx context.Context, pool *store.Pool, requestID string, known *graphstore.RunPlan) (pgx.Tx, error) {
	return beginGoingRun(store.WithoutBeforeCommit(ctx), pool, requestID, goingFrameWriter, "a frame", known)
}

// beginGoingRun discovers the plan before beginning, unless the producer supplies
// its committed-node proof. The first row-lock batch registers that entire plan.
// A refusal rolls back the open too; the next caller reads and plans afresh.
func beginGoingRun(ctx context.Context, pool *store.Pool, requestID string, writer store.GraphWriter, what string, known *graphstore.RunPlan) (pgx.Tx, error) {
	var plan graphstore.RunPlan
	if known == nil {
		discovered, err := graphstore.ReadRunPlan(ctx, pool, requestID)
		if err != nil {
			return nil, err
		}
		plan = discovered
	} else {
		plan = *known
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin %s of run %s: %w", what, requestID, err)
	}
	err = store.EnableGraphTransaction(tx, writer)
	if err == nil {
		err = lockGoingRun(ctx, tx, requestID, plan)
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

var errGoingRunNodeHeld = errors.New("the run's interaction node is held by another transaction")

const goingRunNodeTaken = graphstore.NodeRowLockSQL + ` skip locked`

func lockGoingRun(ctx context.Context, tx pgx.Tx, requestID string, plan graphstore.RunPlan) error {
	locked, err := graphstore.LockInteraction(ctx, tx, plan)
	if err != nil || locked {
		return err
	}
	written, err := graphstore.WriteRun(ctx, tx, plan)
	if err != nil {
		return err
	}
	if !written.Held {
		return errGoingRunGone
	}
	taken := false
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		plan.Register(b)
		b.Queue("", goingRunNodeTaken, graphstore.KindInteraction, requestID).Exec(func(tag pgconn.CommandTag) error {
			taken = tag.RowsAffected() > 0
			return nil
		})
		return nil
	}); err != nil {
		return fmt.Errorf("lock the interaction node of run %s: %w", requestID, err)
	}
	if !taken {
		return errGoingRunNodeHeld
	}
	return nil
}

func endGoingRun(ctx context.Context, pool *store.Pool, requestID string, event going.Event, known ...graphstore.RunPlan) (goingEvent, error) {
	if !event.Terminal() {
		return goingEvent{}, fmt.Errorf("end going run %s: %s is not a terminal event", requestID, event.Name)
	}
	for range goingTerminalWrites {
		sequence, err := appendGoingEvent(ctx, pool, requestID, event, known...)
		if err == nil {
			return goingEvent{Sequence: sequence, Event: event}, nil
		}
		if errors.Is(err, errGoingRunGone) || !errors.Is(err, pgx.ErrNoRows) {
			return goingEvent{}, err
		}
		stored, err := readGoingTerminalEvent(ctx, pool, requestID)
		if err == nil {
			return stored, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return goingEvent{}, err
		}
	}
	return goingEvent{}, fmt.Errorf("end going run %s: %d writes each lost their sequence", requestID, goingTerminalWrites)
}

func readGoingTerminalEvent(ctx context.Context, pool *store.Pool, requestID string) (goingEvent, error) {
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

func (s *server) readGoingStream(ctx context.Context, requestID string, after int) ([]goingEvent, goingRunState, error) {
	return s.readGoingStreamAt(ctx, requestID, after, nil)
}

func (s *server) readGoingStreamAt(ctx context.Context, requestID string, after int, cut *time.Time) ([]goingEvent, goingRunState, error) {
	var frames []goingEvent
	var state goingRunState
	batch := &pgx.Batch{}
	batch.Queue(goingEventsAfter, requestID, after).Query(func(rows pgx.Rows) error {
		collected, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (goingEvent, error) {
			return scanGoingEvent(row)
		})
		frames = collected
		return err
	})
	batch.Queue(goingRunStateOf, requestID, cut).QueryRow(func(row pgx.Row) error {
		return row.Scan(&state.Terminal, &state.PastDeadline, &state.Withdrawn)
	})
	if err := s.deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return nil, goingRunState{}, err
	}
	return frames, state, nil
}

func (s *server) goingWithdrawal(ctx context.Context, requestID string, state goingRunState) (goingEvent, error) {
	ending := state.Terminal
	if ending == 0 {
		stored, err := endGoingRun(ctx, s.deps.Store.Pool, requestID, graphstore.RunWithdrawal)
		if err != nil {
			return goingEvent{}, err
		}
		ending = stored.Sequence
	}
	return goingEvent{Sequence: ending, Event: graphstore.RunWithdrawal}, nil
}

func (s *server) recordGoingPosts(ctx context.Context, requestID string, hits []going.Hit, texts map[string]going.Body) error {
	var comments, messages []string
	for _, hit := range hits {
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
	if len(comments) == 0 && len(messages) == 0 {
		return nil
	}
	_, err := s.deps.Store.Pool.Exec(ctx, `
		insert into going_request_posts (request_id, comment_id, message_id)
		select $1::uuid, post, null::uuid from unnest($2::uuid[]) as post
		union all
		select $1::uuid, null::uuid, post from unnest($3::uuid[]) as post
	`, requestID, comments, messages)
	return err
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

func scanGoingEvent(row pgx.Row) (goingEvent, error) {
	var event goingEvent
	var data []byte
	if err := row.Scan(&event.Sequence, &event.Event.Name, &data); err != nil {
		return goingEvent{}, err
	}
	event.Event.Data = json.RawMessage(data)
	return event, nil
}

var goingOverdueRuns = `
	select r.id::text
	from going_requests r
	where ` + goingRunPastGrace("coalesce($1::timestamptz, now())") + `
	  and ` + graphstore.RunEndingSQL("r.id") + ` is null
	order by r.ends_at, r.id`

func sweepGoingRequests(ctx context.Context, pool *store.Pool, cut *time.Time) error {
	return errors.Join(endOverdueGoingRuns(ctx, pool, cut), goRunsPastTheHour(ctx, pool, cut))
}

func endOverdueGoingRuns(ctx context.Context, pool *store.Pool, cut *time.Time) error {
	deadline := going.Fault(contracts.GoingErrorAnswerDidNotArrive)
	return eachGoingRun(ctx, pool, "read the overdue runs", goingOverdueRuns, []any{cut}, func(id string) error {
		if _, err := endGoingRun(ctx, pool, id, deadline); err != nil && !errors.Is(err, errGoingRunGone) {
			return err
		}
		return nil
	})
}

func eachGoingRun(ctx context.Context, pool *store.Pool, read, statement string, args []any, take func(id string) error) error {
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
	plan, err := graphstore.ReadRunPlan(ctx, pool, id)
	if err != nil {
		return goingRunGone{}, err
	}
	plan, err = plan.DeclaringGone(ctx, pool)
	if err != nil {
		return goingRunGone{}, err
	}
	tx, err := beginGoingRun(ctx, pool, id, goingSweepWriter, "the end", &plan)
	if errors.Is(err, errGoingRunGone) || errors.Is(err, errGoingRunNodeHeld) {
		return goingRunGone{}, nil
	}
	if err != nil {
		return goingRunGone{}, err
	}
	defer tx.Rollback(ctx)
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

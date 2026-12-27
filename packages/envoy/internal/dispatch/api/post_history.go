package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type postHistoryEntry struct {
	Body     string                   `json:"body"`
	BodyTree displaymodel.DisplayTree `json:"body_tree,omitempty"`
	EditedBy model.Actor              `json:"edited_by"`
	EditedAt time.Time                `json:"edited_at"`
	id       int64
}

type postHistoryRead struct {
	DeletedAt *time.Time         `json:"deleted_at"`
	DeletedBy *model.Actor       `json:"deleted_by"`
	Entries   []postHistoryEntry `json:"entries"`
}

func postHistoryOwner(kind refs.ItemKind) (items, column string, err error) {
	if kind != refs.ItemComment && kind != refs.ItemMessage {
		return "", "", fmt.Errorf("read the body history of a %q: only a comment and a message keep one", string(kind))
	}
	return kind.ItemTable()
}

func postBodyHistoryStep(kind refs.ItemKind, itemID, body string, actor model.Actor) (docs.WriteStep, error) {
	_, column, err := postHistoryOwner(kind)
	if err != nil {
		return nil, err
	}
	editedBy, err := encodeJSON(actor)
	if err != nil {
		return nil, err
	}
	return func(b *store.WriteBatch) error {
		b.Queue(fmt.Sprintf("keep the replaced body of %s %s", kind, itemID), `
			insert into post_body_history (`+column+`, body, edited_by) values ($1, $2, $3)
		`, itemID, body, editedBy)
		return nil
	}, nil
}

func queuePostBodyHistory(ledger *docs.Ledger, kind refs.ItemKind, itemID, body string, actor model.Actor) error {
	step, err := postBodyHistoryStep(kind, itemID, body, actor)
	if err != nil {
		return err
	}
	return ledger.Queue(step)
}

const deletedPostDeliveryError = contracts.DeletedPostDeliveryError

const deleteContendedRetryAfter = 1

var errDeleteContended error = &apiError{
	code: apicode.DeleteContended, retryAfter: deleteContendedRetryAfter,
	message: "a send of this post moved while the delete was being written; nothing was written, and the same delete can be sent again",
}

func (s *server) clearDeletedPostBody(
	ctx context.Context,
	tx pgx.Tx,
	kind refs.ItemKind,
	itemID, previousBody string,
	quoteIsBody bool,
	author, actor model.Actor,
	deletedAt time.Time,
) (model.ReferenceChanges, docs.WriteStep, error) {
	statement := `update messages set body = '', deleted_at = $3, deleted_by = $2 where id = $1`
	if kind == refs.ItemComment {
		statement = `update comments set body = '', suggestion = null, deleted_at = $3, deleted_by = $2 where id = $1`
		if quoteIsBody {
			statement = `update comments set body = '', suggestion = null, anchor = jsonb_set(anchor, '{quote}', to_jsonb(''::text)),
				deleted_at = $3, deleted_by = $2 where id = $1`
		}
	}
	history, err := postBodyHistoryStep(kind, itemID, previousBody, actor)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	deletedBy, err := encodeJSON(actor)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	changes, index, err := s.planEditedItem(ctx, tx, author, kind, itemID, previousBody, "", deletedAt, nil)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	return changes, func(b *store.WriteBatch) error {
		if err := history(b); err != nil {
			return err
		}
		b.Queue("", statement, itemID, deletedBy, deletedAt)
		if err := index(b); err != nil {
			return err
		}
		return refs.TombstoneItem(b, kind, itemID)
	}, nil
}

type pendingAttemptsRead struct {
	table, owner, laterRelease, matches string
	witness                             model.AttemptWitness
	args                                []any
	pending                             int
}

type pendingAttemptKey struct {
	target  string
	attempt int
}

type postAttempts[A any] struct {
	table, owner, target, matches string
	laterRelease                  func(w model.AttemptWitness, row string) string
	witness                       model.AttemptWitness
	key                           func(A) pendingAttemptKey
	args                          func([]A) []any
}

var (
	commentPostAttempts = postAttempts[model.CommentDelivery]{
		table:        "comment_deliveries",
		owner:        "comment_id",
		target:       "d.target",
		laterRelease: model.DeletedCommentAttemptLeftSQL,
		matches: `exists (
			select from unnest($3::text[], $4::int[], $5::text[], $6::text[], $7::text[])
				as seen(target, attempt, delivery, session_id, resolve_error)
			where (seen.target, seen.attempt, seen.delivery, seen.session_id, seen.resolve_error)
				is not distinct from (d.target, d.attempt, d.delivery, d.session_id, d.resolve_error)
		)`,
		key: func(attempt model.CommentDelivery) pendingAttemptKey {
			return pendingAttemptKey{attempt.Target, attempt.Attempt}
		},
		args: func(pending []model.CommentDelivery) []any {
			targets := make([]string, len(pending))
			attempts := make([]int32, len(pending))
			modes := make([]string, len(pending))
			sessions := make([]*string, len(pending))
			resolveErrors := make([]*string, len(pending))
			for i, attempt := range pending {
				targets[i], attempts[i], modes[i] = attempt.Target, int32(attempt.Attempt), attempt.Delivery
				sessions[i], resolveErrors[i] = attempt.SessionID, attempt.ResolveError
			}
			return []any{targets, attempts, modes, sessions, resolveErrors}
		},
	}
	messagePostAttempts = postAttempts[model.MessageDelivery]{
		table:        "message_deliveries",
		owner:        "message_id",
		target:       "''",
		laterRelease: model.LaterReleaseMessageAttemptSQL,
		matches: `exists (
			select from unnest($3::int[], $4::text[], $5::text[]) as seen(attempt, delivery, session_id)
			where (seen.attempt, seen.delivery, seen.session_id)
				is not distinct from (d.attempt, d.delivery, d.session_id)
		)`,
		key: func(attempt model.MessageDelivery) pendingAttemptKey {
			return pendingAttemptKey{"", attempt.Attempt}
		},
		args: func(pending []model.MessageDelivery) []any {
			attempts := make([]int32, len(pending))
			modes := make([]string, len(pending))
			sessions := make([]string, len(pending))
			for i, attempt := range pending {
				attempts[i], modes[i], sessions[i] = int32(attempt.Attempt), attempt.Delivery, attempt.SessionID
			}
			return []any{attempts, modes, sessions}
		},
	}
)

func (kind postAttempts[A]) under(w model.AttemptWitness) postAttempts[A] {
	kind.witness = w
	return kind
}

func (kind postAttempts[A]) laterReleasePending(ctx context.Context, q queryer, id string) (func(A) bool, error) {
	rows, err := q.Query(ctx, `
		select `+kind.target+`, d.attempt from `+kind.table+` d
		where d.`+kind.owner+` = $1 and d.state = 'pending' and `+kind.laterRelease(kind.witness, "d"), id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := map[pendingAttemptKey]bool{}
	for rows.Next() {
		var key pendingAttemptKey
		if err := rows.Scan(&key.target, &key.attempt); err != nil {
			return nil, err
		}
		held[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return func(attempt A) bool { return held[kind.key(attempt)] }, nil
}

func (kind postAttempts[A]) read(pending []A) pendingAttemptsRead {
	return pendingAttemptsRead{
		table: kind.table, owner: kind.owner, laterRelease: kind.laterRelease(kind.witness, "d"), matches: kind.matches,
		witness: kind.witness, args: kind.args(pending), pending: len(pending),
	}
}

// queuePendingAttemptLocks comes before the write that clears a deleted post's body. The later
// release's mirror locks a mention's row in that write, and an attempt's sender takes the attempt's
// row before it.
func queuePendingAttemptLocks(b *store.WriteBatch, itemID string, w model.AttemptWitness) {
	for _, lock := range attemptRowLocks(w, `d.comment_id = $1 and d.state = 'pending'`) {
		b.QueueLockWait("", lock, itemID)
	}
}

func queueDeletedPostSettlement(b *store.WriteBatch, itemID string, read pendingAttemptsRead) {
	b.Queue("", `
		update `+read.table+` d set state = 'failed', error = $2, claimed_at = now()
		where d.`+read.owner+` = $1 and d.state = 'pending' and not `+read.laterRelease+`
		returning `+read.matches,
		append([]any{itemID, deletedPostDeliveryError}, read.args...)...,
	).Query(func(rows pgx.Rows) error {
		settled, matched := 0, 0
		for rows.Next() {
			var seen bool
			if err := rows.Scan(&seen); err != nil {
				return err
			}
			settled++
			if seen {
				matched++
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if settled != read.pending || matched != settled {
			return errDeleteContended
		}
		return nil
	})
}

func (s *server) getCommentHistory(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !requireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	s.writePostHistory(w, r, refs.ItemComment)
}

func (s *server) getMessageHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.readableMessageThread(w, r); !ok {
		return
	}
	s.writePostHistory(w, r, refs.ItemMessage)
}

func (s *server) writePostHistory(w http.ResponseWriter, r *http.Request, kind refs.ItemKind) {
	before, err := parseOptionalRFC3339(r.URL.Query(), "before", time.Time{})
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	window := postHistoryWindow{limit: contracts.PostHistoryPageLimit}
	if !before.IsZero() {
		window.before = &postHistoryPosition{at: before}
	}
	read, _, err := s.postHistory(r.Context(), kind, r.PathValue("id"), window)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	for index := range read.Entries {
		reader.body(&read.Entries[index].BodyTree, read.Entries[index].Body)
	}
	reader.resolve()
	WriteJSON(w, http.StatusOK, read)
}

type postHistoryWindow struct {
	after, before *postHistoryPosition
	oldestFirst   bool
	limit, offset int
	counted       bool
}

type postHistoryPosition struct {
	at time.Time
	id int64
}

func (position *postHistoryPosition) args() (*time.Time, *int64) {
	if position == nil {
		return nil, nil
	}
	return &position.at, &position.id
}

type postHistoryTally struct {
	total   int
	reached bool
}

func (s *server) postHistory(ctx context.Context, kind refs.ItemKind, id string, window postHistoryWindow) (postHistoryRead, postHistoryTally, error) {
	items, column, err := postHistoryOwner(kind)
	if err != nil {
		return postHistoryRead{}, postHistoryTally{}, err
	}
	order := "edited_at desc, id desc"
	if window.oldestFirst {
		order = "edited_at asc, id asc"
	}
	bounded := `($2::timestamptz is null or (edited_at, id) < ($2::timestamptz, coalesce($3::bigint, 0)))` +
		` and ($4::timestamptz is null or (edited_at, id) > ($4::timestamptz, $5::bigint))`
	page := `
			select id, body, edited_by, edited_at
			from post_body_history
			where ` + column + ` = p.id and ` + bounded + `
			order by ` + order + `
			limit $6 offset $7`
	tallyRows := `post_body_history
			where ` + column + ` = p.id`
	if cut, atCut := asof.CutFrom(ctx); atCut {
		_, err := s.deps.Store.Pool.CutSchema(ctx)
		if err != nil {
			return postHistoryRead{}, postHistoryTally{}, err
		}
		rowsAtCut := asof.Schema{}.CommentHistoryRowsAtCut
		if kind == refs.ItemMessage {
			rowsAtCut = asof.Schema{}.MessageHistoryRowsAtCut
		}
		kept := `(
				select id, body, edited_by, edited_at
				from (
					select id, body, edited_by, edited_at, row_number() over (order by edited_at, id) as place
					from post_body_history
					where ` + column + ` = p.id
				) numbered
				where numbered.place <= ` + rowsAtCut(cut.Literal()) + `
			) kept`
		page = `
			select id, body, edited_by, edited_at
			from ` + kept + `
			where ` + bounded + `
			order by ` + order + `
			limit $6 offset $7`
		tallyRows = kept
	}
	tally, tallied := `, null::bigint, null::boolean`, ``
	if window.counted {
		tally = `, c.total, c.reached`
		tallied = `
		left join lateral (
			select count(*) filter (where ` + bounded + `) as total,
			       $4::timestamptz is null
			       or coalesce(bool_or((edited_at, id) >= ($4::timestamptz, $5::bigint)), false) as reached
			from ` + tallyRows + `
		) c on true`
	}
	beforeAt, beforeID := window.before.args()
	afterAt, afterID := window.after.args()
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select p.deleted_at, p.deleted_by,
		       case when p.deleted_at is null then h.body else '' end, h.edited_by, h.edited_at, h.id`+tally+`
		from `+items+` p
		left join lateral (`+page+`
		) h on true`+tallied+`
		where p.id = $1
	`, id, beforeAt, beforeID, afterAt, afterID, window.limit, window.offset)
	if err != nil {
		return postHistoryRead{}, postHistoryTally{}, fmt.Errorf("read the body history of %s %s: %w", kind, id, err)
	}
	defer rows.Close()
	read := postHistoryRead{Entries: []postHistoryEntry{}}
	var counted postHistoryTally
	found := false
	for rows.Next() {
		var deletedAt, editedAt *time.Time
		var deletedBy, editedBy []byte
		var body *string
		var total, rowID *int64
		var reached *bool
		if err := rows.Scan(&deletedAt, &deletedBy, &body, &editedBy, &editedAt, &rowID, &total, &reached); err != nil {
			return postHistoryRead{}, postHistoryTally{}, fmt.Errorf("scan a kept body of %s %s: %w", kind, id, err)
		}
		if !found {
			found = true
			if read.DeletedAt, read.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
				return postHistoryRead{}, postHistoryTally{}, err
			}
			if total != nil && reached != nil {
				counted = postHistoryTally{total: int(*total), reached: *reached}
			}
		}
		if editedAt == nil {
			continue
		}
		entry := postHistoryEntry{Body: *body, EditedAt: editedAt.UTC(), id: *rowID}
		if err := json.Unmarshal(editedBy, &entry.EditedBy); err != nil {
			return postHistoryRead{}, postHistoryTally{}, fmt.Errorf("decode the actor of a kept body of %s %s: %w", kind, id, err)
		}
		read.Entries = append(read.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return postHistoryRead{}, postHistoryTally{}, fmt.Errorf("read the body history of %s %s: %w", kind, id, err)
	}
	if !found {
		return postHistoryRead{}, postHistoryTally{}, pgx.ErrNoRows
	}
	return read, counted, nil
}

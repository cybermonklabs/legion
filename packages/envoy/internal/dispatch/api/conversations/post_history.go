package conversations

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	return refs.ItemComment.ItemTable()
}

func postBodyHistoryStep(kind refs.ItemKind, itemID, body string, actor model.Actor) (writequeue.Step, error) {
	if _, _, err := postHistoryOwner(kind); err != nil {
		return nil, err
	}
	editedBy, err := core.EncodeJSON(actor)
	if err != nil {
		return nil, err
	}
	return func(b *store.WriteBatch) error {
		b.Queue(fmt.Sprintf("keep the replaced body of %s %s", kind, itemID), `
			insert into post_body_history (comment_id, body, edited_by) values ($1, $2, $3)
		`, itemID, body, editedBy)
		return nil
	}, nil
}

func queuePostBodyHistory(queue core.WriteQueue, kind refs.ItemKind, itemID, body string, actor model.Actor) error {
	step, err := postBodyHistoryStep(kind, itemID, body, actor)
	if err != nil {
		return err
	}
	return queue.Queue(step)
}

const deletedPostDeliveryError = contracts.DeletedPostDeliveryError

const deleteContendedRetryAfter = 1

var errDeleteContended error = &apicode.Refused{
	Code: apicode.DeleteContended, RetryAfter: deleteContendedRetryAfter,
	Message: "a send of this post moved while the delete was being written; nothing was written, and the same delete can be sent again",
}

func (s *Server) clearDeletedPostBody(
	ctx context.Context,
	tx pgx.Tx,
	kind refs.ItemKind,
	itemID, previousBody string,
	quoteIsBody bool,
	author, actor model.Actor,
	deletedAt time.Time,
) (model.ReferenceChanges, writequeue.Step, error) {
	if kind != refs.ItemComment {
		return model.ReferenceChanges{}, nil, fmt.Errorf("clear the body of a deleted %q: only a comment is deleted", string(kind))
	}
	statement := `update comments set body = '', suggestion = null, deleted_at = $3, deleted_by = $2 where id = $1`
	if quoteIsBody {
		statement = `update comments set body = '', suggestion = null, anchor = jsonb_set(anchor - 'torn_parts', '{quote}', to_jsonb(''::text)),
			deleted_at = $3, deleted_by = $2 where id = $1`
	}
	history, err := postBodyHistoryStep(kind, itemID, previousBody, actor)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	deletedBy, err := core.EncodeJSON(actor)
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

func (s *Server) getCommentHistory(w http.ResponseWriter, r *http.Request) {
	if !core.RequireUUIDPath(w, r, "comment", apicode.CommentIDInput) {
		return
	}
	window, ok := historyWindow(w, r)
	if !ok || !s.AdmitsDirectPostRead(w, r) {
		return
	}
	if err := s.refuseUnreadOpening(r, core.Errorf(apicode.NotFound, "message not found")); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writePostHistory(w, r, refs.ItemComment, window)
}

func (s *Server) getMessageHistory(w http.ResponseWriter, r *http.Request) {
	s.getCommentHistory(w, conversationkit.AsMessageRoute(r, true))
}

func (s *Server) refuseUnreadOpening(r *http.Request, missing error) error {
	ctx := r.Context()
	if !conversationkit.OnMessageRoute(ctx) || !core.ViewerHidesRows(ctx) {
		return nil
	}
	direct, _, opening, _, err := core.DirectPostOwner(ctx, s.Database(), r.PathValue("id"))
	if err != nil || !direct {
		return err
	}
	return s.RefuseUnreadDirectPost(ctx, s.Deps.Store.Pool, opening, missing)
}

func historyWindow(w http.ResponseWriter, r *http.Request) (postHistoryWindow, bool) {
	before, err := core.ParseOptionalRFC3339(r.URL.Query(), "before", time.Time{})
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, err.Error())
		return postHistoryWindow{}, false
	}
	window := postHistoryWindow{limit: contracts.PostHistoryPageLimit}
	if !before.IsZero() {
		window.before = &postHistoryPosition{at: before}
	}
	return window, true
}

func (s *Server) writePostHistory(w http.ResponseWriter, r *http.Request, kind refs.ItemKind, window postHistoryWindow) {
	read, _, err := s.postHistory(r.Context(), kind, r.PathValue("id"), window)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range read.Entries {
		reader.Body(&read.Entries[index].BodyTree, read.Entries[index].Body)
	}
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, read)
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

func (s *Server) postHistory(ctx context.Context, kind refs.ItemKind, id string, window postHistoryWindow) (postHistoryRead, postHistoryTally, error) {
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
		kept := `(
				select id, body, edited_by, edited_at
				from (
					select id, body, edited_by, edited_at, row_number() over (order by edited_at, id) as place
					from post_body_history
					where ` + column + ` = p.id
				) numbered
				where numbered.place <= ` + asof.CommentHistoryRowsAtCut(cut.Literal()) + `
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
	rows, err := s.Deps.Store.Pool.Query(ctx, `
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

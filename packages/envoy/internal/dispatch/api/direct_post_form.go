package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The forms in which a session can be sent a direct post: as a message, which every plugin reads,
// or as the comment that it is stored as, which older plugins refuse. Only a stored setting gives
// the first: a build that knows no such setting sends the comment, and may have dropped its table.
const (
	directPostAsMessage = "message"
	directPostAsComment = "comment"
)

// DirectPostForms are the forms that the setting takes.
var DirectPostForms = []string{directPostAsMessage, directPostAsComment}

const maxAnsweredPreview16 = 160

type directPostFormSettings struct {
	Form      string       `json:"form"`
	UpdatedBy *model.Actor `json:"updated_by"`
	UpdatedAt *time.Time   `json:"updated_at"`
}

func directPostFormOf(ctx context.Context, q queryer) (directPostFormSettings, error) {
	var set directPostFormSettings
	var by []byte
	err := q.QueryRow(ctx, `select form, updated_by, updated_at from direct_post_form_settings where singleton`).
		Scan(&set.Form, &by, &set.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) || store.ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		return directPostFormSettings{Form: directPostAsComment}, nil
	}
	if err != nil {
		return directPostFormSettings{}, fmt.Errorf("read the form of a direct post: %w", err)
	}
	if by == nil {
		return set, nil
	}
	if err := json.Unmarshal(by, &set.UpdatedBy); err != nil {
		return directPostFormSettings{}, fmt.Errorf("decode who set the form of a direct post: %w", err)
	}
	return set, nil
}

func (s *server) getDirectPostForm(w http.ResponseWriter, r *http.Request) {
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	set, err := directPostFormOf(r.Context(), pool)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, set)
}

type putDirectPostFormInput struct {
	Form  string       `json:"form" required:"true" enum:"message,comment"`
	Actor *model.Actor `json:"actor"`
}

func (s *server) putDirectPostForm(w http.ResponseWriter, r *http.Request) {
	var input putDirectPostFormInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.settingsWriter(w, r, input.Actor)
	if !ok {
		return
	}
	if !slices.Contains(DirectPostForms, input.Form) {
		writeError(w, r, apicode.InvalidBody, "form must be message or comment")
		return
	}
	by, err := json.Marshal(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(), `
		insert into direct_post_form_settings (form, updated_by, updated_at) values ($1, $2, now())
		on conflict (singleton) do update
			set form = excluded.form, updated_by = excluded.updated_by, updated_at = excluded.updated_at
			where direct_post_form_settings.form <> excluded.form
	`, input.Form, by); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	set, err := directPostFormOf(r.Context(), tx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, set)
}

// messageFrameOf is a direct post, a broadcast's copy or a system question in the form of a
// message: the frame's event, and what the frame says of the delivery.
func messageFrameOf(
	ctx context.Context, q queryer, comment model.Comment, target string, attempt int, mode string,
) (model.Event, map[string]any, error) {
	message := messageOfComment(comment)
	message.Target, message.Deliveries = &target, []model.MessageDelivery{}
	payload := model.MessageEventPayload{
		Message: message, ReferenceChangesPayload: model.NewReferenceChangesPayload(model.ReferenceChanges{}),
	}
	payload.Body, payload.BodyTruncated = model.EventBody(message.Body)
	if message.InReplyTo != nil {
		answered, err := answeredPostText(ctx, q, *message.InReplyTo, message.ReplyBlock)
		if err != nil {
			return model.Event{}, nil, fmt.Errorf("read the post that %s answers for its frame: %w", comment.ID, err)
		}
		payload.ReplyBody, payload.ThreadTarget = text.HeadRunes(answered, maxAnsweredPreview16), target
	}
	event := model.Event{Type: "message.created", Actor: comment.Author, Payload: payload}
	return event, map[string]any{"attempt": attempt, "mode": mode}, nil
}

func answeredPostText(ctx context.Context, q queryer, id string, block *model.ReplyBlock) (string, error) {
	if block != nil {
		return block.Text, nil
	}
	var answered string
	err := q.QueryRow(ctx, `
		select case when `+commentDeletedSQL("$1::uuid")+` then '' else body end from comments where id = $1::uuid
	`, id).Scan(&answered)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return answered, err
}

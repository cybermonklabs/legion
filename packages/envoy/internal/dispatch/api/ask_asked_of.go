package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inboxwrite"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Handing an ask on: PUT /api/v1/asks/{id}/asked-of, and PATCH /api/v2/asks/{id} with asked_of
// (editAskV2).
//
// An ask waits on one person, and until somebody hands it on that person is the assignee of its
// issue, or, while the issue holds nobody and on a project document, the default assignee of
// its project (askedOfPersonExpression, the three steps every read of an ask's person shares).
// Each route writes the first step of that expression, asks.asked_of: the person a question is
// for, when that is not whoever the two steps below it name. The ask keeps everything else -
// its question, its thread, its followers - and stays open; only whose Inbox it sits in moves.
//
// It is a person's act, so it needs the person scope (its declaration's OAuthScopes at /api/v1,
// askAskedOfAuthority at /api/v2) and nobody else may make it: a credential the deployment
// configured holds no person to hand a question from, and handing a question to somebody is how one
// person asks another. The row records who handed it on and when (asked_of_by, asked_of_at)
// whatever else the write leaves, so the ask card can say it.

// askAskedOfInput is the body of PUT /api/v1/asks/{id}/asked-of: the person the ask waits on
// from now on. It is a plain required string, as the bodies in asks.go are, since the field is
// never null - an ask always waits on somebody, and handing one to the assignee of its own
// issue is what gives the ask back to the issue (the empty stored field below). A body that
// omits it, and one that sends JSON null, both leave it empty, which is 400 INVALID_ASK below.
type askAskedOfInput struct {
	AskedOf string `json:"asked_of" required:"true"`
}

// putAskAskedOf writes the person an open ask waits on.
func (s *server) putAskAskedOf(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	askID, err := parseAskID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var input askAskedOfInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, ok := s.handAskOn(w, r, actor, askID, input.AskedOf, nil)
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, newShapedAsk(answer, wantsDisplayTrees(r)))
}

// handAskOn hands the open ask askID to the person named, for actor, once the route has read its
// body: it writes asks.asked_of and who handed it on and when, appends one ask.asked_of event,
// and, with no readBack, answers the ask read back under its own locks, which PUT
// /api/v1/asks/{id}/asked-of (putAskAskedOf) answers. PATCH /api/v2/asks/{id} with asked_of
// (editAskV2) reads its own answer on the write's transaction (readBack) and is answered the zero
// ask. It writes a refusal itself and answers false.
func (s *server) handAskOn(w http.ResponseWriter, r *http.Request, actor model.Actor, askID, named string, readBack askReadBack) (model.Ask, bool) {
	if named == "" {
		writeError(w, r, apicode.InvalidAsk, "asked_of must be a person's email")
		return model.Ask{}, false
	}
	// Who the ask is handed to, canonicalised and held to having signed in
	// (400 ASSIGNEE_NOT_ALLOWED), resolved before the transaction opens: allowedLogin reads the
	// shared pool, which refuses a second connection to a caller already holding one
	// (store.ErrNestedAcquire), so it cannot run under the transaction below - the reason
	// rewordAsk resolves its acting person before it begins. A caller naming nobody who has
	// signed in is therefore told so before the ask is read.
	askedOf, err := s.allowedLogin(r.Context(), named)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	defer tx.Rollback(r.Context())
	// The owner's lock, which every writer of an ask takes before it reads the ask's state, so
	// the ask read under it holds still until this transaction ends and needs no row lock of its
	// own (readAskForTransition). A closed issue is 409 ISSUE_CLOSED here; a project document is
	// always open, so a document ask passes.
	unlockedAsk, err := s.loadAsk(r.Context(), tx, askID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := s.requireOpenOwner(r.Context(), tx, ownerOf(unlockedAsk.IssueKey, unlockedAsk.ArtifactID)); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask, scope, err := s.readAskForTransition(r.Context(), tx, askID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if ask.State != "open" {
		writeError(w, r, apicode.AskNotOpen, "only open asks may be handed to another person")
		return model.Ask{}, false
	}
	// Whom the ask waited on before this write, read under the owner's lock through the
	// expression every reader of that person shares - so its joins are that expression's own
	// (askedOfPersonJoins): the ask's issue, its own document and their project - and the
	// assignee of its issue beside it (null for a document ask, which has none, and for an issue
	// nobody holds). The person is scanned into a string: every project names a default
	// assignee, so a null there is a broken invariant, which fails the scan rather than naming
	// nobody.
	var waitedOn string
	var assignee *string
	if err := tx.QueryRow(r.Context(), `
		select `+askedOfPersonExpression+`, i.assignee
		from asks a`+askedOfPersonJoins+`
		where a.id = $1
	`, ask.ID).Scan(&waitedOn, &assignee); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	// Handing an ask to the assignee of its own issue empties the field instead of repeating
	// them in it: the ask follows its issue again, so a later reassignment carries it along, and
	// the expression answers the same person either way. Only the issue's own assignee does
	// that. A question handed to the person its project defaults to stores that login and stops
	// following the default, so a later default names somebody else and the question does not
	// move; and a document ask, and one on an issue nobody holds, have no assignee to match, so
	// nothing empties there.
	stored := &askedOf
	if assignee != nil && *assignee == askedOf {
		stored = nil
	}
	handedOnBy := model.CanonicalLogin(actor.ID)
	var handedOnAt time.Time
	if err := tx.QueryRow(r.Context(), `
		update asks
		set asked_of = $2, asked_of_by = $3, asked_of_at = now()
		where id = $1
		returning asked_of_at
	`, ask.ID, stored, handedOnBy).Scan(&handedOnAt); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	ask.AskedOf = stored
	ask.AskedOfBy = &handedOnBy
	ask.AskedOfAt = &handedOnAt

	payload := model.NewAskEventPayload(ask, model.ReferenceChanges{}, scope)
	// The two people the hand-on moved, as an assignee move names them (api/issue_patch.go):
	// the Inbox lists an open ask under the person it waits on, so this write takes it out of
	// one person's list and puts it into the other's, and no other reader's rows move. That is
	// why the event does not carry the ask's thread logins (events.ThreadLoginsOf): somebody
	// who replied in the thread has the same rows after this write as before it.
	payload.ThreadLogins = movedLogins(nil, waitedOn, askedOf)
	// The ask now reaches the person it was handed to, who takes part in its thread, and whoever
	// its delivery stood to loses it - and their part in the thread, where nothing of their own
	// holds them there - under this write's event, in that event's batch right after it
	// (inboxwrite.QueueMoveWaiting), dated at the hand-on's own moment. What orders this write
	// against a move of the project's default is the ask's row: the update above holds it until
	// this transaction ends, and that move locks the asks rows it moves `for no key update` first
	// (QueueMoveWaiting's moveLock), so whichever reaches the row second waits for the other.
	event, err := s.appendEventThen(r.Context(), tx, ownerOf(ask.IssueKey, ask.ArtifactID).event(
		"ask.asked_of", actor, payload,
	), func(b *store.WriteBatch) error {
		return inboxwrite.QueueMoveWaiting(b, inboxwrite.HandedOn(ask.ID, handedOnAt, actor), graphstore.LatestEvent)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	// What /api/v1's 200 answers: the ask as every other read of it answers, read back under this
	// transaction's own locks through the columns those reads share (askReadColumns), so it
	// carries waiting_on and waiting_on_person - which the locked row above carries neither of,
	// and which a handler setting them by hand would be a second rule to keep in step with
	// askedOfPersonExpression at every hand-back. It is written as the shaped read every other
	// ask write answers (display_trees.go), so a caller that sent `Dispatch-Trees: 1` reads the
	// trees of this ask's texts here as it does from an edit or an answer. The event payload
	// stays the locked row, which is the shape every ask.* payload has (ask_rows.go). A /api/v2
	// route reads its own answer on the same transaction (readBack), and this one is not read.
	var answer model.Ask
	if readBack == nil {
		answer, err = s.loadAsk(r.Context(), tx, ask.ID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return model.Ask{}, false
		}
	} else if err := readBack.read(r.Context(), tx, ask.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Ask{}, false
	}
	s.publish(r.Context(), event)
	return answer, true
}

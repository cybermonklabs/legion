package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type askHandoverInput struct {
	DestinationSession string `json:"destination_session"`
	SandboxUID         string `json:"sandbox_uid"`
}

type askHandoverAnswer struct {
	Nonce string `json:"nonce"`
}

type redeemAskHandoverInput struct {
	Nonce string `json:"nonce"`
}

func askHandoverPerson(actor model.Actor) string {
	if actor.Kind != "session" || !actor.Proven || actor.Owner == nil || actor.Credential == nil ||
		actor.ID == "" || actor.Credential.Session != actor.ID || actor.Credential.Delegated ||
		!actor.Credential.Holds(model.ScopePerson) {
		return ""
	}
	return model.CanonicalLogin(*actor.Owner)
}

func askHandoverSandbox(actor model.Actor) string {
	if actor.Credential == nil || !actor.Credential.PersonPod {
		return ""
	}
	return actor.Credential.SandboxUID
}

func (s *server) createAskHandover(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	person := askHandoverPerson(actor)
	if person == "" {
		writeError(w, r, apicode.NotAuthor, "only a session's own credential may authorize the move of its asks")
		return
	}
	var input askHandoverInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	destination, idErr := uuid.Parse(input.DestinationSession)
	sandbox, uidErr := uuid.Parse(input.SandboxUID)
	if idErr != nil || uidErr != nil || destination == uuid.Nil || sandbox == uuid.Nil || destination.String() == actor.ID {
		writeError(w, r, apicode.InvalidAsk, "an ask handover requires a different destination session UUID and its Sandbox UID")
		return
	}
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "Dispatch cannot verify that the source session is live")
		return
	}
	session, err := s.deps.Envoy.Session(ctx, actor.ID)
	if err != nil && !errors.Is(err, dispatchenvoy.ErrNotFound) {
		writeError(w, r, apicode.EnvoyUnavailable, "Dispatch cannot verify that the source session is live")
		return
	}
	if err != nil || session.SessionID != actor.ID || session.State != dispatchenvoy.StateLive {
		writeError(w, r, apicode.NotAuthor, "the source session must be live to authorize the move of its asks")
		return
	}

	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("generate ask handover nonce: %w", err))
		return
	}
	digest := sha256.Sum256(nonce[:])
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// An expired reservation can be retried. A live or redeemed reservation cannot be replaced.
	var source string
	err = tx.QueryRow(ctx, `
        insert into ask_handovers (source_session, destination_session, sandbox_uid, person, nonce_hash, expires_at)
        values ($1, $2, $3::uuid, $4, $5, clock_timestamp() + interval '15 minutes')
        on conflict (source_session) do update
            set destination_session = excluded.destination_session, sandbox_uid = excluded.sandbox_uid,
                person = excluded.person, nonce_hash = excluded.nonce_hash, expires_at = excluded.expires_at
            where ask_handovers.redeemed_at is null and ask_handovers.expires_at <= clock_timestamp()
        returning source_session`, actor.ID, destination.String(), sandbox.String(), person, digest[:]).Scan(&source)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.NotAuthor, "this session already authorized a move of its asks")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("reserve ask handover: %w", err))
		return
	}
	if _, err := tx.Exec(ctx, `delete from ask_handover_grants where source_session = $1`, source); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Preserve open grants through a later verified move of the recipient as well as its own asks.
	// A later move can take inherited grants only from the same authenticated Sandbox and person.
	_, err = tx.Exec(ctx, `
        insert into ask_handover_grants (ask_id, source_session)
        select id, $1 from asks
            where state = 'open' and author->>'kind' = 'session' and author->>'id' = $1
                and author->>'owner' = $2 and author->'proven' = 'true'::jsonb
        union
        select g.ask_id, $1 from ask_handover_grants g
            join ask_handovers h using (source_session) join asks a on a.id = g.ask_id
            where a.state = 'open' and h.destination_session = $1 and h.person = $2
                and h.sandbox_uid = nullif($3, '')::uuid and h.redeemed_at is not null`, source, person, askHandoverSandbox(actor))
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("record open asks for handover: %w", err))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	WriteJSON(w, http.StatusCreated, askHandoverAnswer{Nonce: base64.RawURLEncoding.EncodeToString(nonce[:])})
}

func (s *server) redeemAskHandover(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	person, sandbox := askHandoverPerson(actor), askHandoverSandbox(actor)
	if person == "" || sandbox == "" {
		writeError(w, r, apicode.NotAuthor, "only the destination session on its own pod credential may redeem an ask handover")
		return
	}
	var input redeemAskHandoverInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var nonce [32]byte
	// Check length before decoding into a fixed-size buffer.
	if len(input.Nonce) != base64.RawURLEncoding.EncodedLen(len(nonce)) {
		writeError(w, r, apicode.InvalidAsk, "invalid ask handover nonce")
		return
	}
	if _, err := base64.RawURLEncoding.Strict().Decode(nonce[:], []byte(input.Nonce)); err != nil {
		writeError(w, r, apicode.InvalidAsk, "invalid ask handover nonce")
		return
	}
	digest := sha256.Sum256(nonce[:])
	changed, err := s.deps.Store.Pool.Exec(ctx, `
        update ask_handovers set redeemed_at = clock_timestamp()
        where nonce_hash = $1 and destination_session = $2 and person = $3 and sandbox_uid = $4::uuid
          and redeemed_at is null and expires_at > clock_timestamp()`, digest[:], actor.ID, person, sandbox)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("redeem ask handover: %w", err))
		return
	}
	if changed.RowsAffected() != 1 {
		writeError(w, r, apicode.NotAuthor, "no unused ask handover matches this session and Sandbox")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func askOwnedBy(ctx context.Context, tx pgx.Tx, ask model.Ask, actor, credentialActor model.Actor) (bool, error) {
	if ask.Author.SameAs(actor) {
		return true, nil
	}
	person, sandbox := askHandoverPerson(credentialActor), askHandoverSandbox(credentialActor)
	if ask.Author.Kind != "session" || !credentialActor.SameAs(actor) || person == "" || sandbox == "" {
		return false, nil
	}
	var permitted bool
	err := tx.QueryRow(ctx, `
        select exists (select 1 from ask_handover_grants g join ask_handovers h using (source_session)
          where g.ask_id = $1::uuid and h.destination_session = $2 and h.person = $3
            and h.sandbox_uid = $4::uuid and h.redeemed_at is not null)`, ask.ID, actor.ID, person, sandbox).Scan(&permitted)
	return permitted, err
}

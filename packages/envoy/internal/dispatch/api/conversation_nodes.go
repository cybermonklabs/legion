package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) applyConversationNodes(w http.ResponseWriter, r *http.Request) {
	var input conversationNodeInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	proving, resolved, ok := s.resolveCaller(w, r)
	if !ok {
		return
	}
	var writer model.Actor
	if proving.Credential.Holds(model.ScopePerson) {
		writer, ok = s.actingPerson(w, resolved)
	} else {
		writer, ok = s.requireActor(w, resolved, input.Actor)
	}
	if !ok {
		return
	}
	writer.Credential = proving.Credential
	if credential := writer.Credential; credential.TokenID != "" && credential.Session == "" && !credential.Holds(model.ScopePerson) {
		writer.Act = &model.ActorAct{TokenID: credential.TokenID, TokenName: credential.TokenName, Scopes: actScopes(credential)}
	}
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	written, err := conversationnodes.Apply(ctx, tx, writer, r.PathValue("key"), input.Ops)
	if err != nil {
		s.writeHandlerError(w, r, conversationNodeError(err))
		return
	}
	if err := s.commitConversationChange(ctx, tx, writer, r.PathValue("key"), written.Changed); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, written)
}

func (s *server) commitConversationChange(ctx context.Context, tx pgx.Tx, writer model.Actor, key string, changed bool) error {
	if !changed {
		return tx.Commit(ctx)
	}
	payloads, err := loadIssueEventPayloads(ctx, tx, []string{key})
	if err != nil {
		return err
	}
	payload, ok := payloads[key]
	if !ok {
		return fmt.Errorf("load the issue owning the conversation change: %s not found", key)
	}
	payload.Changed = []string{"nodes"}
	event, err := s.appendEvent(ctx, tx, issueOwner(key).event("issue.updated", writer.Recorded(), payload))
	if err != nil {
		return err
	}
	ctx, digests := graphstore.WithSpecEvents(ctx, s.deps.Events, writer)
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, append([]model.Event{event}, digests()...)...)
	return nil
}

func conversationNodeError(err error) error {
	var source *graphstore.NeedsSourceError
	if errors.As(err, &source) {
		return errorf(apicode.NodeNeedsSource, "%s", source)
	}
	var refusal *conversationnodes.Refusal
	if !errors.As(err, &refusal) {
		return err
	}
	var code apicode.Code
	switch refusal.Code {
	case conversationnodes.InputInvalid:
		code = apicode.NodeOperationInput
	case conversationnodes.KindNotServed:
		code = apicode.NodeKindNotServed
	case conversationnodes.SourceMissing:
		code = apicode.NodeNeedsSource
	case conversationnodes.ControlRequired:
		code = apicode.NegativeControlRequired
	case conversationnodes.NotFound:
		code = apicode.NotFound
	case conversationnodes.IssueNotFound:
		code = apicode.IssueNotFound
	case conversationnodes.Changed:
		return errorf(apicode.NodeChanged, "%s; current revision %s", refusal.Detail, refusal.CurrentRevision)
	case conversationnodes.Gone:
		code = apicode.NodeGone
	case conversationnodes.DeleteNotPermitted:
		code = apicode.DeleteNotPermitted
	case conversationnodes.IssueClosed:
		code = apicode.IssueClosed
	default:
		return err
	}
	return errorf(code, "%s", refusal.Detail)
}

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func bodyNamesDeliveredParty(body []text.Located) bool {
	var parties core.CommentParties
	_, unroutable := core.ReadBodyParties(&parties, map[string]struct{}{}, body)
	return unroutable || len(parties.Targets) > 0
}

func delegationBodyRefusal(route core.ApiRoute, members map[string]json.RawMessage, data []byte) error {
	allowed := core.DelegationMembers(route.Delegation)
	for name := range members {
		if route.DelegationState != "" && strings.EqualFold(name, "state") {
			continue
		}
		if !slices.ContainsFunc(allowed, func(field string) bool { return strings.EqualFold(name, field) }) {
			return core.DelegationRefusal(fmt.Sprintf("member %q is not a text or placement field of this operation", name))
		}
	}
	if route.DelegationState == "" {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return core.DelegationRefusal("a thread resolution requires the resolved state")
	}
	found := false
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		if strings.EqualFold(token.(string), "state") {
			found = true
			var state string
			if json.Unmarshal(raw, &state) != nil || state != route.DelegationState {
				return core.DelegationRefusal("a thread resolution may set only state resolved")
			}
		}
	}
	if !found {
		return core.DelegationRefusal("a thread resolution requires the resolved state")
	}
	return nil
}

func (s *server) gateDelegatedWrite(route core.ApiRoute, decoder *v2Decoder, next http.HandlerFunc) http.HandlerFunc {
	if route.Delegation == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		delegated, err := core.DelegatedCaller(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !delegated {
			next(w, r)
			return
		}
		var data []byte
		if decoder != nil {
			decoded, err := decoder.readBody(markedDelegated(r))
			if err != nil {
				s.writeV2DecodeError(w, r, err)
				return
			}
			r = decoded
		} else {
			if r.Header.Get("Content-Type") != "" && core.JsonContentTypeRefusal(r) != nil {
				s.WriteHandlerError(w, r, core.DelegationRefusal("this operation accepts JSON text, not an upload or form"))
				return
			}
			data, err = core.ReadBounded(r, route.BodyLimit)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			var members map[string]json.RawMessage
			if len(data) != 0 || route.Delegation != core.DelegationResolveForAPI {
				if err := json.Unmarshal(data, &members); err != nil {
					s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidJSON, "invalid JSON body"))
					return
				}
			}
			if err := delegationBodyRefusal(route, members, data); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if err := s.delegationTargets(r, route, data); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) delegationTargets(r *http.Request, route core.ApiRoute, data []byte) error {
	switch route.Delegation {
	case core.DelegationIssueCommentForAPI, core.DelegationDocumentCommentForAPI:
		var input core.CommentInput
		if route.Decoded() {
			input = core.V2Body[core.CommentInput](r)
		} else if err := json.Unmarshal(data, &input); err != nil {
			return core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		if bodyNamesDeliveredParty(text.ExtractAt(pmdoc.LineFeeds(input.Body), s.Deps.Origins)) {
			return core.DelegationRefusal("its body names a session or role outside code, and a delegated write delivers to no party")
		}
		if input.ReplyTo != nil {
			if err := s.delegationTarget(r, commentProject, strings.TrimSpace(*input.ReplyTo)); err != nil {
				return err
			}
		}
		if input.AskID != nil {
			if err := s.delegationTarget(r, askProject, strings.TrimSpace(*input.AskID)); err != nil {
				return err
			}
		}
		if input.Anchor != nil {
			var owner core.Owner
			if route.Delegation == core.DelegationIssueCommentForAPI {
				owner.IssueKey = new(r.PathValue("key"))
			} else {
				owner.ArtifactID = new(r.PathValue("id"))
			}
			artifact, err := s.ReadAnchorArtifact(r.Context(), s.Deps.Store.Pool, owner, strings.TrimSpace(input.Anchor.Artifact))
			if core.Unaddressed(err) {
				return core.DelegationRefusal("the anchor does not resolve within this write's project")
			}
			var refusal *core.ApiError
			if errors.As(err, &refusal) && refusal.Code == apicode.InvalidAnchor {
				return core.DelegationRefusal("the anchor does not resolve within this write's project")
			}
			if err != nil {
				return err
			}
			covers, _, err := s.CallerProject(r)
			if err != nil {
				return err
			}
			if artifact.Project == "" || artifact.Project != covers {
				return core.DelegationRefusal("the anchor does not resolve within this write's project")
			}
		}
	case core.DelegationIssueMessageForAPI:
		var input core.CreateMessageInput
		if route.Decoded() {
			input = core.V2Body[core.CreateMessageInput](r)
		} else if err := json.Unmarshal(data, &input); err != nil {
			return core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		if input.InReplyTo != nil {
			return s.delegationTarget(r, commentProject, strings.TrimSpace(*input.InReplyTo))
		}
	case core.DelegationMessageReplyForAPI:
		var input messageReplyInput
		if route.Decoded() {
			input = core.V2Body[messageReplyInput](r)
		} else if err := json.Unmarshal(data, &input); err != nil {
			return core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		return s.delegationMessageDelivery(r, input.Attempt)
	case core.DelegationCommentReplyForAPI, core.DelegationDirectReplyForAPI:
		if followUp, err := followUpRequested(r); followUp || err != nil {
			return core.DelegationRefusal("a follow-up is not a text answer of this operation")
		}
		var input commentReplyInput
		if route.Decoded() {
			if route.Delegation == core.DelegationDirectReplyForAPI {
				direct := core.V2Body[directReplyInput](r)
				input = commentReplyInput{Attempt: direct.Attempt, Target: direct.Target}
			} else {
				input = core.V2Body[commentReplyInput](r)
			}
		} else if err := json.Unmarshal(data, &input); err != nil {
			return core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		return s.delegationCommentDelivery(r, input.Attempt, input.Target)
	}
	return nil
}

func (s *server) delegationCommentDelivery(r *http.Request, attempt int, target *string) error {
	id := r.PathValue("id")
	comment, err := s.LoadComment(r.Context(), s.Deps.Store.Pool, id)
	if core.Unaddressed(err) {
		return core.DelegationRefusal("the comment does not resolve to an authorized conversation delivery")
	}
	if err != nil {
		return err
	}
	if comment.IssueKey != nil || comment.ArtifactID != nil {
		return nil
	}
	if !core.FitsIntegerColumn(attempt) {
		return core.DelegationRefusal("the conversation reply names no delivery for this subject")
	}
	var mention string
	var session *string
	var state string
	err = s.Deps.Store.Pool.QueryRow(r.Context(), `
		select d.target, d.session_id, d.state
		from comment_deliveries d
		where d.comment_id = $1 and d.target = coalesce($2, d.target) and d.attempt = $3
		order by d.target
		limit 1
	`, comment.ID, target, attempt).Scan(&mention, &session, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return core.DelegationRefusal("the conversation reply names no delivery for this subject")
	}
	if err != nil {
		return err
	}
	actor, _, err := s.BrokerCredentialActor(r)
	if err != nil {
		return err
	}
	if session != nil && *session == actor.ID {
		return nil
	}
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return err
	}
	roleReply, err := s.LookUpRoleHolderReply(r.Context(), mention, session, actor, principal)
	if err != nil {
		return err
	}
	if roleReply.Allows(mention) {
		return nil
	}
	kept, err := s.keptMentionReplier(r.Context(), comment.ID, attempt, &mention)
	if err != nil {
		return err
	}
	if kept.takes(mention, core.Deref(session), state, actor.ID) {
		return nil
	}
	return core.DelegationRefusal("the conversation delivery is not authorized for this subject")
}

func (s *server) delegationTarget(r *http.Request, lookup func(context.Context, core.Queryer, string) (string, bool, error), id string) error {
	project, _, err := lookup(r.Context(), s.Deps.Store.Pool, id)
	if err != nil {
		return err
	}
	covers, scoped, err := s.CallerProject(r)
	if err != nil {
		return err
	}
	if !scoped || project == "" || project != covers {
		return core.DelegationRefusal("a referenced target does not resolve within the delegated project")
	}
	return nil
}

func (s *server) delegationMessageDelivery(r *http.Request, attempt int) error {
	comment, err := s.LoadComment(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if core.Unaddressed(err) {
		return core.DelegationRefusal("the message does not resolve to a project or an authorized conversation delivery")
	}
	if err != nil {
		return err
	}
	switch {
	case comment.IssueKey != nil:
		return s.delegationTarget(r, core.IssueProject, *comment.IssueKey)
	case comment.ArtifactID != nil:
		return s.delegationTarget(r, commentProject, comment.ID)
	}
	return s.delegationCommentDelivery(r, attempt, nil)
}

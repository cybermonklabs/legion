package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func bodyNamesDeliveredParty(body []text.Located) bool {
	var parties threads.Parties
	_, unroutable := threads.ReadParties(&parties, map[string]struct{}{}, body)
	return unroutable || len(parties.Targets) > 0
}

func (s *server) delegatedWriteRefusal(ctx context.Context, q core.Queryer, covers, subject string, route *core.ApiRoute, path core.PathValues, data []byte) (decoded *core.V2Request, delivery *delegatedDelivery, decodeErr, refusal error) {
	if decoded, decodeErr, refusal = decodeDelegatedBody(route, path, data); decodeErr != nil || refusal != nil {
		return nil, nil, decodeErr, refusal
	}
	delivery, refusal = s.delegatedTargetRefusal(ctx, q, covers, subject, route, path, decoded.Body)
	return decoded, delivery, nil, refusal
}

func decodeDelegatedBody(route *core.ApiRoute, path core.PathValues, data []byte) (decoded *core.V2Request, decodeErr, refusal error) {
	judged := data
	if route.Body.Optional && len(data) == 0 {
		judged = []byte("{}")
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(judged, &members); err != nil {
		return nil, core.InvalidJSONBody(err), nil
	}
	if err := delegationBodyRefusal(*route, members, judged); err != nil {
		return nil, nil, err
	}
	decoded, decodeErr = mustV2Decoder(*route).decodeBody(path, data)
	return decoded, decodeErr, nil
}

func delegationBodyRefusal(route core.ApiRoute, members map[string]json.RawMessage, data []byte) error {
	allowed := core.DelegationMembers(route.Delegation)
	for _, name := range slices.Sorted(maps.Keys(members)) {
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
		if route.Delegation == core.DelegationCommentReplyForAPI || route.Delegation == core.DelegationDirectReplyForAPI {
			if followUp, err := conversations.FollowUpRequested(r); followUp || err != nil {
				s.WriteHandlerError(w, r, core.DelegationRefusal("a follow-up is not a text answer of this operation"))
				return
			}
		}
		covers, err := s.CallerProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		actor, _, err := s.BrokerCredentialActor(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		var delivery *delegatedDelivery
		if decoder != nil {
			r = markedDelegated(r)
			data, err := decoder.readJSONBytes(r)
			if err != nil {
				s.writeV2DecodeError(w, r, err)
				return
			}
			decoded, found, decodeErr, err := s.delegatedWriteRefusal(r.Context(), s.Database(), covers.Key(), actor.ID, &route, r, data)
			if decodeErr != nil {
				s.writeV2DecodeError(w, r, decodeErr)
				return
			}
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			r, delivery = withJSONBody(r, decoded, data), found
		} else {
			body, err := readDelegatedV1Body(r, route)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if delivery, err = s.delegatedTargetRefusal(r.Context(), s.Database(), covers.Key(), actor.ID, &route, r, body); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		if delivery != nil {
			if err := s.listenedReplierRefusal(r, actor, *delivery); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		next(w, r)
	}
}

func readDelegatedV1Body(r *http.Request, route core.ApiRoute) (any, error) {
	if r.Header.Get("Content-Type") != "" && core.JsonContentTypeRefusal(r) != nil {
		return nil, core.DelegationRefusal("this operation accepts JSON text, not an upload or form")
	}
	data, err := core.ReadBounded(r, route.BodyLimit)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	var members map[string]json.RawMessage
	if len(data) != 0 || route.Delegation != core.DelegationResolveForAPI {
		if err := json.Unmarshal(data, &members); err != nil {
			return nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
		}
	}
	if err := delegationBodyRefusal(route, members, data); err != nil {
		return nil, err
	}
	return delegationV1Body(route.Delegation, data)
}

func (s *server) listenedReplierRefusal(r *http.Request, actor model.Actor, delivery delegatedDelivery) error {
	defer core.AuthTimeOf(r.Context()).Span()()
	principal, err := s.CallerPrincipal(r)
	if err != nil {
		return err
	}
	roleReply, err := s.LookUpRoleHolderReply(r.Context(), delivery.target, delivery.session, actor, principal)
	if err != nil {
		return err
	}
	if roleReply.Allows(delivery.target) {
		return nil
	}
	kept, err := (&conversations.Server{Server: s.Server}).KeptMentionReplier(r.Context(), delivery.comment, delivery.attempt, &delivery.target)
	if err != nil {
		return err
	}
	if kept.Takes(delivery.target, core.Deref(delivery.session), delivery.state, actor.ID) {
		return nil
	}
	return core.DelegationRefusal("the conversation delivery is not authorized for this subject")
}

func delegationV1Body(operation core.DelegationWriteForAPI, data []byte) (any, error) {
	switch operation {
	case core.DelegationIssueCommentForAPI, core.DelegationDocumentCommentForAPI:
		return delegationInputOf[core.CommentInput](data)
	case core.DelegationIssueMessageForAPI:
		return delegationInputOf[core.CreateMessageInput](data)
	case core.DelegationMessageReplyForAPI:
		return delegationInputOf[conversations.MessageReplyInput](data)
	case core.DelegationCommentReplyForAPI:
		return delegationInputOf[conversations.CommentReplyInput](data)
	}
	return nil, nil
}

func delegationInputOf[T any](data []byte) (any, error) {
	var input T
	if err := json.Unmarshal(data, &input); err != nil {
		return nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	return input, nil
}

type delegatedDelivery struct {
	comment string
	target  string
	attempt int
	session *string
	state   string
}

func (s *server) delegatedTargetRefusal(ctx context.Context, q core.Queryer, covers, subject string, route *core.ApiRoute, path core.PathValues, body any) (*delegatedDelivery, error) {
	defer core.AuthTimeOf(ctx).Span()()
	switch route.Delegation {
	case core.DelegationIssueCommentForAPI, core.DelegationDocumentCommentForAPI:
		return nil, s.delegatedCommentRefusal(ctx, q, covers, route.Delegation, path, body.(core.CommentInput))
	case core.DelegationIssueMessageForAPI:
		if input := body.(core.CreateMessageInput); input.InReplyTo != nil {
			return nil, delegatedTargetOutside(ctx, q, conversations.CommentProject, covers, strings.TrimSpace(*input.InReplyTo))
		}
	case core.DelegationMessageReplyForAPI:
		return s.delegatedReplyRefusal(ctx, q, covers, subject, path.PathValue("id"), body.(conversations.MessageReplyInput).Attempt, nil)
	case core.DelegationCommentReplyForAPI, core.DelegationDirectReplyForAPI:
		switch input := body.(type) {
		case conversations.CommentReplyInput:
			return s.delegatedReplyRefusal(ctx, q, covers, subject, path.PathValue("id"), input.Attempt, input.Target)
		case conversations.DirectReplyInput:
			return s.delegatedReplyRefusal(ctx, q, covers, subject, path.PathValue("id"), input.Attempt, input.Target)
		}
	}
	return nil, nil
}

func (s *server) delegatedCommentRefusal(ctx context.Context, q core.Queryer, covers string, operation core.DelegationWriteForAPI, path core.PathValues, input core.CommentInput) error {
	if bodyNamesDeliveredParty(text.ExtractAt(pmdoc.LineFeeds(input.Body), s.Deps.Origins)) {
		return core.DelegationRefusal("its body names a session or role outside code, and a delegated write delivers to no party")
	}
	if input.ReplyTo != nil {
		if err := delegatedTargetOutside(ctx, q, conversations.CommentProject, covers, strings.TrimSpace(*input.ReplyTo)); err != nil {
			return err
		}
	}
	if input.AskID != nil {
		if err := delegatedTargetOutside(ctx, q, askProject, covers, strings.TrimSpace(*input.AskID)); err != nil {
			return err
		}
	}
	if input.Anchor == nil {
		return nil
	}
	var owner core.Owner
	if operation == core.DelegationIssueCommentForAPI {
		owner.IssueKey = new(path.PathValue("key"))
	} else {
		owner.ArtifactID = new(path.PathValue("id"))
	}
	outside := core.DelegationRefusal("the anchor does not resolve within this write's project")
	outside.Input = "anchor.artifact"
	artifact, err := s.ReadAnchorArtifact(ctx, q, owner, strings.TrimSpace(input.Anchor.Artifact))
	if core.Unaddressed(err) {
		return outside
	}
	var refusal *apicode.Refused
	if errors.As(err, &refusal) && refusal.Code == apicode.InvalidAnchor {
		return outside
	}
	if err != nil {
		return err
	}
	if artifact.Project == "" || artifact.Project != covers {
		return outside
	}
	return nil
}

func delegatedTargetOutside(ctx context.Context, q core.Queryer, lookup func(context.Context, core.Queryer, string) (string, bool, error), covers, id string) error {
	project, _, err := lookup(ctx, q, id)
	if err != nil {
		return err
	}
	if covers == "" || project == "" || project != covers {
		return core.DelegationRefusal("a referenced target does not resolve within the delegated project")
	}
	return nil
}

func (s *server) delegatedReplyRefusal(
	ctx context.Context, q core.Queryer, covers, subject, commentID string, attempt int, target *string,
) (*delegatedDelivery, error) {
	unresolved := core.DelegationRefusal("the comment does not resolve to a project or an authorized conversation delivery")
	id, ok := access.CanonicalID(commentID)
	if !ok {
		return nil, unresolved
	}
	comment, err := s.LoadComment(ctx, q, id)
	switch {
	case core.Unaddressed(err):
		return nil, unresolved
	case err != nil:
		return nil, err
	case comment.IssueKey != nil:
		return nil, delegatedTargetOutside(ctx, q, core.IssueProject, covers, *comment.IssueKey)
	case comment.ArtifactID != nil:
		return nil, delegatedTargetOutside(ctx, q, conversations.CommentProject, covers, comment.ID)
	}
	noDelivery := core.DelegationRefusal("the conversation reply names no delivery for this subject")
	noDelivery.Input = "attempt"
	if !core.FitsIntegerColumn(attempt) {
		return nil, noDelivery
	}
	delivery := delegatedDelivery{comment: comment.ID, attempt: attempt}
	err = q.QueryRow(ctx, `
		select d.target, d.session_id, d.state
		from comment_deliveries d
		where d.comment_id = $1 and d.target = coalesce($2, d.target) and d.attempt = $3
		order by d.target
		limit 1
	`, comment.ID, target, attempt).Scan(&delivery.target, &delivery.session, &delivery.state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, noDelivery
	}
	if err != nil {
		return nil, err
	}
	if delivery.session != nil && *delivery.session == subject {
		return nil, nil
	}
	return &delivery, nil
}

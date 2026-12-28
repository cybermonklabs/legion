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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type delegationWrite string

const (
	delegationIssueComment    delegationWrite = "issue-comment"
	delegationDocumentComment delegationWrite = "document-comment"
	delegationCommentReply    delegationWrite = "comment-reply"
	delegationIssueMessage    delegationWrite = "issue-message"
	delegationMessageReply    delegationWrite = "message-reply"
	delegationResolve         delegationWrite = "resolve"
)

func applyDelegationPolicy(table []apiRoute, declared []routeDecl) []string {
	position := make(map[string]int, len(table))
	answered := map[string]bool{}
	for at, route := range table {
		position[route.Method+" "+route.Pattern] = at
		if !route.columns && route.Successor.Method != "" {
			answered[route.Successor.Method+" "+versionPrefix(apiV2)+route.Successor.Pattern] = true
		}
	}
	type admission struct {
		operation delegationWrite
		state     string
		read      bool
	}
	admitted := map[int]admission{}
	listed := map[string]bool{}
	var faults []string
	for _, declaration := range declared {
		if declaration.Delegation == "" && declaration.DelegationState == "" && !declaration.DelegationRead {
			continue
		}
		name := declaration.Method + " " + declaration.Pattern
		at, mounted := position[name]
		switch {
		case listed[name]:
			faults = append(faults, name+" is listed twice")
			continue
		case !mounted || table[at].Version != apiV1:
			faults = append(faults, name+" is no /api/v1 route the table mounts")
			continue
		case !declaration.DelegationRead && delegationMembers(declaration.Delegation) == nil:
			faults = append(faults, name+" names no text answer operation")
			continue
		}
		listed[name] = true
		next := table[at].Successor
		target := next.Method + " " + versionPrefix(apiV2) + next.Pattern
		row, served := position[target]
		if next.Method == "" || next.Deleted || !served || table[row].Version != apiV2 {
			faults = append(faults, name+" has no /api/v2 route of its own for the token to call ("+target+")")
			continue
		}
		state, body := declaration.DelegationState, table[row].Body
		switch {
		case declaration.DelegationRead && (declaration.Delegation != "" || state != "" ||
			declaration.Method != http.MethodPost || table[row].Method != http.MethodPost || table[row].Kind != kindComputation):
			faults = append(faults, name+" mixes a computation read with a write or a non-computation successor")
			continue
		case !table[row].decoded():
			faults = append(faults, target+" is not read by the body decoder")
			continue
		case state == "" && body.Kind == bodyStateUnion:
			faults = append(faults, name+" names no state for its state-union successor "+target)
			continue
		case state != "" && (body.Kind != bodyStateUnion || body.Arms[state] == nil):
			faults = append(faults, fmt.Sprintf("%s names state %s, which its successor %s does not declare", name, state, target))
			continue
		case state == "" && body.Kind != bodyJSON:
			faults = append(faults, target+" does not read a text answer's JSON body")
			continue
		}
		grant := admission{operation: declaration.Delegation, state: state, read: declaration.DelegationRead}
		if previous, held := admitted[row]; held && previous != grant {
			faults = append(faults, target+" is named by incompatible delegation operations")
			continue
		}
		admitted[at] = admission{operation: declaration.Delegation, read: declaration.DelegationRead}
		admitted[row] = grant
	}
	for _, route := range table {
		if !route.columns || !route.DelegationRead {
			continue
		}
		name := route.Method + " " + route.Pattern
		switch {
		case route.Method != http.MethodPost || route.Kind != kindComputation:
			faults = append(faults, name+" states a computation read but is no POST computation that stores nothing")
		case answered[name]:
			faults = append(faults, name+" states a computation read that the /api/v1 route file answering for it must declare")
		}
	}
	if len(faults) != 0 {
		slices.Sort(faults)
		return slices.Compact(faults)
	}
	for at, grant := range admitted {
		table[at].Delegation, table[at].DelegationState = grant.operation, grant.state
		table[at].DelegationRead = grant.read
	}
	return nil
}

func delegatedCaller(r *http.Request) (bool, error) {
	caller, _, ok := admittedCallerOf(r)
	if !ok {
		return false, errNoAdmittedCaller
	}
	return caller.Credential != nil && caller.Credential.Delegated, nil
}

func delegationAdmits(route apiRoute) bool {
	return route.CallerIntrospection || route.Delegation != "" || route.DelegationRead ||
		(route.Method == http.MethodGet && route.Read.Writes == readWritesNothing)
}

func delegationRefusal(reason string) *apiError {
	return errorf(apicode.DelegationOnlyToken,
		"this credential is a delegation-only token: it may read as its session and write only text answers and thread resolutions in its own project, or reply to its own delivered conversation; %s", reason)
}

func outsideScopeRefusal(callerProject string, delegatedWrite bool) *apiError {
	if delegatedWrite {
		return delegationRefusal("this write does not resolve within the delegated project")
	}
	return outsideProjectScopeError(callerProject)
}

var (
	delegationCommentMembers      = []string{"body", "actor", "anchor", "reply_to", "reply_to_block", "quote", "occurrence", "ask_id", "turn"}
	delegationCommentReplyMembers = []string{"body", "actor", "target", "attempt", "reply_to_block", "quote", "occurrence"}
	delegationMessageMembers      = []string{"body", "actor", "in_reply_to", "in_reply_to_block", "quote", "occurrence"}
	delegationMessageReplyMembers = []string{"body", "actor", "attempt", "in_reply_to_block", "quote", "occurrence"}
	delegationResolveMembers      = []string{"actor"}
)

func delegationMembers(operation delegationWrite) []string {
	switch operation {
	case delegationIssueComment, delegationDocumentComment:
		return delegationCommentMembers
	case delegationCommentReply:
		return delegationCommentReplyMembers
	case delegationIssueMessage:
		return delegationMessageMembers
	case delegationMessageReply:
		return delegationMessageReplyMembers
	case delegationResolve:
		return delegationResolveMembers
	}
	return nil
}

func bodyNamesDeliveredParty(body []text.Located) bool {
	var parties commentParties
	_, unroutable := readBodyParties(&parties, map[string]struct{}{}, body)
	return unroutable || len(parties.targets) > 0
}

func (s *server) delegatedWriteRefusal(ctx context.Context, q queryer, covers, subject string, route *apiRoute, path pathValues, data []byte) (decoded *v2Request, delivery *delegatedDelivery, decodeErr, refusal error) {
	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) == nil {
		if err := delegationBodyRefusal(*route, members, data); err != nil {
			return nil, nil, nil, err
		}
	}
	if decoded, decodeErr = mustV2Decoder(*route).decodeBody(path, data); decodeErr != nil {
		return nil, nil, decodeErr, nil
	}
	delivery, refusal = s.delegatedTargetRefusal(ctx, q, covers, subject, route, path, decoded.body)
	return decoded, delivery, nil, refusal
}

func delegationBodyRefusal(route apiRoute, members map[string]json.RawMessage, data []byte) error {
	allowed := delegationMembers(route.Delegation)
	for name := range members {
		if route.DelegationState != "" && strings.EqualFold(name, "state") {
			continue
		}
		if !slices.ContainsFunc(allowed, func(field string) bool { return strings.EqualFold(name, field) }) {
			return delegationRefusal(fmt.Sprintf("member %q is not a text or placement field of this operation", name))
		}
	}
	if route.DelegationState == "" {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return delegationRefusal("a thread resolution requires the resolved state")
	}
	found := false
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		if strings.EqualFold(token.(string), "state") {
			found = true
			var state string
			if json.Unmarshal(raw, &state) != nil || state != route.DelegationState {
				return delegationRefusal("a thread resolution may set only state resolved")
			}
		}
	}
	if !found {
		return delegationRefusal("a thread resolution requires the resolved state")
	}
	return nil
}

func (s *server) gateDelegatedWrite(route apiRoute, decoder *v2Decoder, next http.HandlerFunc) http.HandlerFunc {
	if route.Delegation == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		delegated, err := delegatedCaller(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !delegated {
			next(w, r)
			return
		}
		covers, _, err := s.callerProject(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		actor, _, err := s.brokerCredentialActor(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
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
			decoded, found, decodeErr, err := s.delegatedWriteRefusal(r.Context(), s.deps.Store.Pool, covers, actor.ID, &route, r, data)
			if decodeErr != nil {
				s.writeV2DecodeError(w, r, decodeErr)
				return
			}
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			r, delivery = withJSONBody(r, decoded, data), found
		} else {
			body, err := readDelegatedV1Body(r, route)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if delivery, err = s.delegatedTargetRefusal(r.Context(), s.deps.Store.Pool, covers, actor.ID, &route, r, body); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if delivery != nil {
			if err := s.listenedReplierRefusal(r, actor, *delivery); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		next(w, r)
	}
}

func readDelegatedV1Body(r *http.Request, route apiRoute) (any, error) {
	if r.Header.Get("Content-Type") != "" && jsonContentTypeRefusal(r) != nil {
		return nil, delegationRefusal("this operation accepts JSON text, not an upload or form")
	}
	data, err := readBounded(r, route.BodyLimit)
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	var members map[string]json.RawMessage
	if len(data) != 0 || route.Delegation != delegationResolve {
		if err := json.Unmarshal(data, &members); err != nil {
			return nil, errorf(apicode.InvalidJSON, "invalid JSON body")
		}
	}
	if err := delegationBodyRefusal(route, members, data); err != nil {
		return nil, err
	}
	return delegationV1Body(route.Delegation, data)
}

func (s *server) listenedReplierRefusal(r *http.Request, actor model.Actor, delivery delegatedDelivery) error {
	target := messageTarget(delivery.message.Target)
	principal, err := s.callerPrincipal(r)
	if err != nil {
		return err
	}
	roleReply, err := s.lookUpRoleHolderReply(r.Context(), target, delivery.session, actor, principal)
	if err != nil {
		return err
	}
	if roleReply.allows(target) {
		return nil
	}
	session := ""
	if delivery.session != nil {
		session = *delivery.session
	}
	kept, err := s.keptMessageReplier(r.Context(), delivery.message.ID, delivery.attempt)
	if err != nil {
		return err
	}
	if kept.takes(target, session, delivery.state, actor.ID) {
		return nil
	}
	return delegationRefusal("the conversation delivery is not authorized for this subject")
}

func delegationV1Body(operation delegationWrite, data []byte) (any, error) {
	switch operation {
	case delegationIssueComment, delegationDocumentComment:
		return delegationInputOf[commentInput](data)
	case delegationIssueMessage:
		return delegationInputOf[createMessageInput](data)
	case delegationMessageReply:
		return delegationInputOf[messageReplyInput](data)
	}
	return nil, nil
}

func delegationInputOf[T any](data []byte) (any, error) {
	var input T
	if err := json.Unmarshal(data, &input); err != nil {
		return nil, errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	return input, nil
}

type delegatedDelivery struct {
	message model.Message
	attempt int
	session *string
	state   string
}

func (s *server) delegatedTargetRefusal(ctx context.Context, q queryer, covers, subject string, route *apiRoute, path pathValues, body any) (*delegatedDelivery, error) {
	switch route.Delegation {
	case delegationIssueComment, delegationDocumentComment:
		return nil, s.delegatedCommentRefusal(ctx, q, covers, route.Delegation, path, body.(commentInput))
	case delegationIssueMessage:
		if input := body.(createMessageInput); input.InReplyTo != nil {
			return nil, delegatedTargetOutside(ctx, q, messageProject, covers, strings.TrimSpace(*input.InReplyTo))
		}
	case delegationMessageReply:
		return s.delegatedReplyRefusal(ctx, q, covers, subject, path.PathValue("id"), body.(messageReplyInput).Attempt)
	}
	return nil, nil
}

func (s *server) delegatedCommentRefusal(ctx context.Context, q queryer, covers string, operation delegationWrite, path pathValues, input commentInput) error {
	if bodyNamesDeliveredParty(text.ExtractAt(pmdoc.LineFeeds(input.Body), s.deps.Origins)) {
		return delegationRefusal("its body names a session or role outside code, and a delegated write delivers to no party")
	}
	if input.ReplyTo != nil {
		if err := delegatedTargetOutside(ctx, q, commentProject, covers, strings.TrimSpace(*input.ReplyTo)); err != nil {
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
	var owner owner
	if operation == delegationIssueComment {
		owner.IssueKey = new(path.PathValue("key"))
	} else {
		owner.ArtifactID = new(path.PathValue("id"))
	}
	outside := delegationRefusal("the anchor does not resolve within this write's project")
	outside.input = "anchor.artifact"
	artifact, err := s.readAnchorArtifact(ctx, q, owner, strings.TrimSpace(input.Anchor.Artifact))
	if unaddressed(err) {
		return outside
	}
	var refusal *apiError
	if errors.As(err, &refusal) && refusal.code == apicode.InvalidAnchor {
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

func delegatedTargetOutside(ctx context.Context, q queryer, lookup func(context.Context, queryer, string) (string, bool, error), covers, id string) error {
	project, _, err := lookup(ctx, q, id)
	if err != nil {
		return err
	}
	if covers == "" || project == "" || project != covers {
		return delegationRefusal("a referenced target does not resolve within the delegated project")
	}
	return nil
}

func (s *server) delegatedReplyRefusal(ctx context.Context, q queryer, covers, subject, messageID string, attempt int) (*delegatedDelivery, error) {
	id, ok := postgresUUID(messageID)
	if !ok {
		return nil, delegationRefusal("the message does not resolve to a project or an authorized conversation delivery")
	}
	message, err := s.loadMessage(ctx, q, "", id)
	if unaddressed(err) {
		return nil, delegationRefusal("the message does not resolve to a project or an authorized conversation delivery")
	}
	if err != nil {
		return nil, err
	}
	if message.IssueKey != nil {
		return nil, delegatedTargetOutside(ctx, q, issueProject, covers, *message.IssueKey)
	}
	if !fitsIntegerColumn(attempt) {
		refusal := delegationRefusal("the conversation reply names no delivery for this subject")
		refusal.input = "attempt"
		return nil, refusal
	}
	delivery := delegatedDelivery{message: message, attempt: attempt}
	err = q.QueryRow(ctx, `
		select session_id, state from message_deliveries where message_id = $1 and attempt = $2
	`, message.ID, attempt).Scan(&delivery.session, &delivery.state)
	if errors.Is(err, pgx.ErrNoRows) {
		refusal := delegationRefusal("the conversation reply names no delivery for this subject")
		refusal.input = "attempt"
		return nil, refusal
	}
	if err != nil {
		return nil, err
	}
	if delivery.session != nil && *delivery.session == subject {
		return nil, nil
	}
	return &delivery, nil
}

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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type delegationWrite string

const (
	delegationIssueComment    delegationWrite = "issue-comment"
	delegationDocumentComment delegationWrite = "document-comment"
	delegationCommentReply    delegationWrite = "comment-reply"
	delegationDirectReply     delegationWrite = "direct-reply"
	delegationIssueMessage    delegationWrite = "issue-message"
	delegationMessageReply    delegationWrite = "message-reply"
	delegationResolve         delegationWrite = "resolve"
)

// A route file's declaration grants its operation to its successor too. A row grants a computation
// read, or the write it states, to each version that mounts it, unless a route file answers for
// the row: that file's declaration grants it then, so both versions of one operation admit alike.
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
	// A row that no /api/v1 route file answers for states its write delegation itself (Delegates),
	// and both of its mounts admit it alike.
	for at, route := range table {
		if !route.columns || route.Delegates == "" {
			continue
		}
		name := route.Method + " " + route.Pattern
		switch {
		case answered[name]:
			faults = append(faults, name+" states a write delegation that the /api/v1 route file answering for it must declare")
			continue
		case delegationMembers(route.Delegates) == nil:
			faults = append(faults, name+" names no text answer operation")
			continue
		case route.Method != http.MethodPost || route.Body.Kind != bodyJSON:
			faults = append(faults, name+" does not read a text answer's JSON body")
			continue
		}
		grant := admission{operation: route.Delegates}
		if previous, held := admitted[at]; held && previous != grant {
			faults = append(faults, name+" is named by incompatible delegation operations")
			continue
		}
		admitted[at] = grant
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

func delegatedRequest(r *http.Request) bool {
	credential := resolvedCredential(r.Context())
	return credential != nil && credential.Delegated
}

func delegationAdmits(route apiRoute) bool {
	return route.CallerIntrospection || route.Delegation != "" || route.DelegationRead ||
		(route.Method == http.MethodGet && route.Read.Writes == readWritesNothing)
}

func delegationRefusal(reason string) *apiError {
	return errorf(apicode.DelegationOnlyToken,
		"this credential is a delegation-only token: it may read as its session and write only text answers and thread resolutions in its own project, or reply to its own delivered conversation; %s", reason)
}

func projectScopeRefusal(r *http.Request, route apiRoute, covers string) *apiError {
	if delegatedRequest(r) && !route.DelegationRead {
		return delegationRefusal("this write does not resolve within the delegated project")
	}
	return outsideProjectScopeError(covers)
}

var (
	delegationCommentMembers      = []string{"body", "actor", "anchor", "reply_to", "reply_to_block", "quote", "occurrence", "ask_id", "turn"}
	delegationCommentReplyMembers = []string{"body", "actor", "target", "attempt", "reply_to_block", "quote", "occurrence"}
	delegationDirectReplyMembers  = []string{"body", "actor", "attempt", "target", "reply_to_block", "quote", "occurrence"}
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
	case delegationDirectReply:
		return delegationDirectReplyMembers
	case delegationIssueMessage:
		return delegationMessageMembers
	case delegationMessageReply:
		return delegationMessageReplyMembers
	case delegationResolve:
		return delegationResolveMembers
	}
	return nil
}

// A comment's handler delivers to each session or role its body names outside code
// (validateCommentMentions). A delegated write sends to no agent, so its body may name none.
func bodyNamesDeliveredParty(body []text.Located) bool {
	var parties commentParties
	_, unroutable := readBodyParties(&parties, map[string]struct{}{}, body)
	return unroutable || len(parties.targets) > 0
}

// Presence, not the last decoded value, decides whether a request attempts another operation.
// In particular, a duplicate suggestion followed by null is not silently discarded.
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
	// A map loses identically spelled duplicate states. Read only this discriminator's
	// occurrences so an earlier forbidden state cannot disappear before the policy sees it.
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

// The run-header layer can look up a key without entering keyedWrites, so this gate must
// precede it too. V2's later body layer reuses this decoded request rather than reading twice.
func (s *server) gateDelegatedWrite(route apiRoute, decoder *v2Decoder, next http.HandlerFunc) http.HandlerFunc {
	if route.Delegation == "" {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !delegatedRequest(r) {
			next(w, r)
			return
		}
		var data []byte
		if decoder != nil {
			decoded, err := decoder.readBody(r)
			if err != nil {
				s.writeV2DecodeError(w, r, err)
				return
			}
			r = decoded
		} else {
			if r.Header.Get("Content-Type") != "" && jsonContentTypeRefusal(r) != nil {
				s.writeHandlerError(w, r, delegationRefusal("this operation accepts JSON text, not an upload or form"))
				return
			}
			var err error
			data, err = readBounded(r, route.BodyLimit)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
			var members map[string]json.RawMessage
			if len(data) != 0 || route.Delegation != delegationResolve {
				if err := json.Unmarshal(data, &members); err != nil {
					s.writeHandlerError(w, r, errorf(apicode.InvalidJSON, "invalid JSON body"))
					return
				}
			}
			if err := delegationBodyRefusal(route, members, data); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		if err := s.delegationTargets(r, route, data); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) delegationTargets(r *http.Request, route apiRoute, data []byte) error {
	switch route.Delegation {
	case delegationIssueComment, delegationDocumentComment:
		var input commentInput
		if route.decoded() {
			input = v2Body[commentInput](r)
		} else if err := json.Unmarshal(data, &input); err != nil {
			return errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		if bodyNamesDeliveredParty(text.ExtractAt(pmdoc.LineFeeds(input.Body), s.deps.Origins)) {
			return delegationRefusal("its body names a session or role outside code, and a delegated write delivers to no party")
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
			var owner owner
			if route.Delegation == delegationIssueComment {
				owner.IssueKey = new(r.PathValue("key"))
			} else {
				owner.ArtifactID = new(r.PathValue("id"))
			}
			artifact, err := s.readAnchorArtifact(r.Context(), s.deps.Store.Pool, owner, strings.TrimSpace(input.Anchor.Artifact))
			if unaddressed(err) {
				return delegationRefusal("the anchor does not resolve within this write's project")
			}
			var refusal *apiError
			if errors.As(err, &refusal) && refusal.code == apicode.InvalidAnchor {
				return delegationRefusal("the anchor does not resolve within this write's project")
			}
			if err != nil {
				return err
			}
			covers, _ := s.callerProject(r)
			if artifact.Project == "" || artifact.Project != covers {
				return delegationRefusal("the anchor does not resolve within this write's project")
			}
		}
	case delegationIssueMessage:
		var input createMessageInput
		if route.decoded() {
			input = v2Body[createMessageInput](r)
		} else if err := json.Unmarshal(data, &input); err != nil {
			return errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		if input.InReplyTo != nil {
			return s.delegationTarget(r, messageProject, strings.TrimSpace(*input.InReplyTo))
		}
	case delegationMessageReply:
		var input messageReplyInput
		if route.decoded() {
			input = v2Body[messageReplyInput](r)
		} else if err := json.Unmarshal(data, &input); err != nil {
			return errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		return s.delegationMessageDelivery(r, input.Attempt)
	case delegationCommentReply, delegationDirectReply:
		// A follow-up is no text answer of its attempt, and it rides in the query, which the
		// body's members do not show: read as the reply routes read it (followUpRequested), a
		// value outside true and false is refused with it.
		if followUp, err := followUpRequested(r); followUp || err != nil {
			return delegationRefusal("a follow-up is not a text answer of this operation")
		}
		var input commentReplyInput
		if route.decoded() {
			if route.Delegation == delegationDirectReply {
				direct := v2Body[directReplyInput](r)
				input = commentReplyInput{Attempt: direct.Attempt, Target: direct.Target}
			} else {
				input = v2Body[commentReplyInput](r)
			}
		} else if err := json.Unmarshal(data, &input); err != nil {
			return errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		return s.delegationCommentDelivery(r, input.Attempt, input.Target)
	}
	return nil
}

// delegationCommentDelivery is the attempt check of a delegated answer to a comment's attempt, on
// the comment side, as delegationMessageDelivery's is on the message side. At direct-replies, and
// at the comment reply routes on a post that no issue or document owns, it admits the attempt's
// session, the role's live holder (lookUpRoleHolderReply) and the replier of an attempt kept for
// the role (keptMentionReplier), and refuses any other delegated caller and a definition's id; an
// issue's or a document's comment at the comment reply routes is left to the project check
// (withinProjectScope).
func (s *server) delegationCommentDelivery(r *http.Request, attempt int, target *string) error {
	id := r.PathValue("id")
	comment, err := s.loadComment(r.Context(), s.deps.Store.Pool, id)
	if unaddressed(err) {
		return delegationRefusal("the comment does not resolve to an authorized conversation delivery")
	}
	if err != nil {
		return err
	}
	if comment.IssueKey != nil || comment.ArtifactID != nil {
		return nil
	}
	if !fitsIntegerColumn(attempt) {
		return delegationRefusal("the conversation reply names no delivery for this subject")
	}
	var mention string
	var session *string
	var state string
	err = s.deps.Store.Pool.QueryRow(r.Context(), `
		select d.target, d.session_id, d.state
		from comment_deliveries d
		where d.comment_id = $1 and d.target = coalesce($2, d.target) and d.attempt = $3
		order by d.target
		limit 1
	`, comment.ID, target, attempt).Scan(&mention, &session, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return delegationRefusal("the conversation reply names no delivery for this subject")
	}
	if err != nil {
		return err
	}
	actor, _ := s.brokerCredentialActor(r)
	if session != nil && *session == actor.ID {
		return nil
	}
	roleReply, err := s.lookUpRoleHolderReply(r.Context(), mention, session, actor, s.callerPrincipal(r))
	if err != nil {
		return err
	}
	if roleReply.allows(mention) {
		return nil
	}
	kept, err := s.keptMentionReplier(r.Context(), comment.ID, attempt, &mention)
	if err != nil {
		return err
	}
	if kept.takes(mention, deref(session), state, actor.ID) {
		return nil
	}
	return delegationRefusal("the conversation delivery is not authorized for this subject")
}

func (s *server) delegationTarget(r *http.Request, lookup func(context.Context, queryer, string) (string, bool, error), id string) error {
	project, _, err := lookup(r.Context(), s.deps.Store.Pool, id)
	if err != nil {
		return err
	}
	covers, scoped := s.callerProject(r)
	if !scoped || project == "" || project != covers {
		return delegationRefusal("a referenced target does not resolve within the delegated project")
	}
	return nil
}

func (s *server) delegationMessageDelivery(r *http.Request, attempt int) error {
	message, err := s.loadMessage(r.Context(), s.deps.Store.Pool, "", r.PathValue("id"))
	if unaddressed(err) {
		return delegationRefusal("the message does not resolve to a project or an authorized conversation delivery")
	}
	if err != nil {
		return err
	}
	if message.IssueKey != nil {
		return s.delegationTarget(r, issueProject, *message.IssueKey)
	}
	if !fitsIntegerColumn(attempt) {
		return delegationRefusal("the conversation reply names no delivery for this subject")
	}
	var session *string
	var state string
	err = s.deps.Store.Pool.QueryRow(r.Context(), `
		select session_id, state from message_deliveries where message_id = $1 and attempt = $2
	`, message.ID, attempt).Scan(&session, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return delegationRefusal("the conversation reply names no delivery for this subject")
	}
	if err != nil {
		return err
	}
	actor, _ := s.brokerCredentialActor(r)
	if session != nil && *session == actor.ID {
		return nil
	}
	roleReply, err := s.lookUpRoleHolderReply(r.Context(), messageTarget(message.Target), session, actor, s.callerPrincipal(r))
	if err != nil {
		return err
	}
	if roleReply.allows(messageTarget(message.Target)) {
		return nil
	}
	sessionID := ""
	if session != nil {
		sessionID = *session
	}
	kept, err := s.keptMessageReplier(r.Context(), message.ID, attempt)
	if err != nil {
		return err
	}
	if kept.takes(messageTarget(message.Target), sessionID, state, actor.ID) {
		return nil
	}
	return delegationRefusal("the conversation delivery is not authorized for this subject")
}

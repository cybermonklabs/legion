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

// A route file's declaration grants its operation to its successor too. A row grants a computation
// read to each version that mounts it, unless a route file answers for the row: that file's
// declaration grants the read then, so both versions of one operation admit alike.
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

// outsideScopeRefusal is the project check's refusal of a write that does not resolve within the
// one project callerProject its credential names: the delegation's own refusal for a delegated
// write (delegatedWrite), and outsideProjectScopeError for every other.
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

// A comment's handler delivers to each session or role its body names outside code
// (validateCommentMentions). A delegated write sends to no agent, so its body may name none.
func bodyNamesDeliveredParty(body []text.Located) bool {
	var parties commentParties
	_, unroutable := readBodyParties(&parties, map[string]struct{}{}, body)
	return unroutable || len(parties.targets) > 0
}

// delegatedWriteRefusal is the delegation's check of a delegated token's write to route's text
// answer operation at path, whose JSON body is data, for a token naming the one project covers and
// proving the session subject, read on q, in the order of the write's layer (gateDelegatedWrite),
// which calls it as judgeStep does: the body's members and state (delegationBodyRefusal), the
// decoder's read of the body (decodeV2Body), whose refusal it answers as decodeErr, then what the
// body names (delegatedTargetRefusal), whose refusal it answers as refusal. It answers the body
// as the decoder read it, and, for a conversation reply whose delivery names another session, that
// delivery, which only the Envoy listener decides (delegatedReplierRefusal).
func (s *server) delegatedWriteRefusal(ctx context.Context, q queryer, covers, subject string, route *apiRoute, path pathValues, data []byte) (decoded *v2Request, delivery *delegatedDelivery, decodeErr, refusal error) {
	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) == nil {
		if err := delegationBodyRefusal(*route, members, data); err != nil {
			return nil, nil, nil, err
		}
	}
	if decoded, decodeErr = decodeV2Body(route, path, data); decodeErr != nil {
		return nil, nil, decodeErr, nil
	}
	delivery, refusal = s.delegatedTargetRefusal(ctx, q, covers, subject, route, path, decoded.body)
	return decoded, delivery, nil, refusal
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

// gateDelegatedWrite holds a delegated token's write of route's text answer operation to the
// delegation: on /api/v2 the body as the decoder reads it (v2Decoder.readJSONBytes) and the
// delegation's check of it (delegatedWriteRefusal), which carries the decoded body on for the
// layers behind; on /api/v1 the body it reads itself (readDelegatedV1Body) and its targets
// (delegatedTargetRefusal); then the Envoy listener's word on a conversation reply whose delivery
// names another session (listenedReplierRefusal).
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
		covers, _ := s.callerProject(r)
		actor, _ := s.brokerCredentialActor(r)
		var delivery *delegatedDelivery
		if decoder != nil {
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

// readDelegatedV1Body reads the body of a delegated token's /api/v1 text answer, which no decoder reads,
// as the input of the operation whose targets the delegation checks (delegationV1Body): refused
// where it is no JSON text or no JSON object, and held to the operation's members and state
// (delegationBodyRefusal). The bytes are put back as r.Body for the route behind.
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

// listenedReplierRefusal is the delegation's refusal of a delegated reply to delivery, which names
// another session than the subject actor: what the Envoy listener says of the message's role and of
// the session that replaced the delivery's (lookUpRoleHolderReply), and, where it names actor for
// neither, of the holder of the role the delivery was kept for (keptMessageReplier), judged by
// delegatedReplierRefusal.
func (s *server) listenedReplierRefusal(r *http.Request, actor model.Actor, delivery delegatedDelivery) error {
	target := messageTarget(delivery.message.Target)
	roleReply, err := s.lookUpRoleHolderReply(r.Context(), target, delivery.session, actor, s.callerPrincipal(r))
	if err != nil {
		return err
	}
	var kept keptRoleReplier
	if !roleReply.allows(target) {
		if kept, err = s.keptMessageReplier(r.Context(), delivery.message.ID, delivery.attempt); err != nil {
			return err
		}
	}
	return delegatedReplierRefusal(roleReply, kept, delivery, actor.ID)
}

// delegationV1Body is the body data of a /api/v1 text answer operation holds, as the input type of
// the operation whose targets the delegation checks, and nil for an operation it checks none of.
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

// delegationInputOf is data decoded as an operation's input T.
func delegationInputOf[T any](data []byte) (any, error) {
	var input T
	if err := json.Unmarshal(data, &input); err != nil {
		return nil, errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	return input, nil
}

// delegatedDelivery is the delivery of a conversation message a delegated reply names whose
// session is not the reply's subject: the message, the attempt, and the session and the state the
// delivery holds. Only the Envoy listener says whether the subject may answer it
// (delegatedReplierRefusal).
type delegatedDelivery struct {
	message model.Message
	attempt int
	session *string
	state   string
}

// delegatedTargetRefusal is the delegation's refusal of the targets a delegated token's text
// answer write to route at path names, for a token naming the one project covers and proving the
// session subject, read on q, with body the operation's decoded input. A comment's body may name
// no session or role outside code, and the comment, the ask and the document it names belong to
// covers; a message replies to a message of covers; and a delivery reply answers a message of an
// issue of covers, or a delivery of a conversation message that names subject. A delivery that
// names another session is answered, unrefused, for the listener's check (delegatedReplierRefusal).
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

// delegatedCommentRefusal is the delegation's refusal of a delegated comment, input, on the issue
// or the document (operation) the path names: a body that names a session or a role outside code,
// and a comment it replies to, an ask it answers or a document its anchor quotes that does not
// belong to covers.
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
	artifact, err := s.readAnchorArtifact(ctx, q, owner, strings.TrimSpace(input.Anchor.Artifact))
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
	if artifact.Project == "" || artifact.Project != covers {
		return delegationRefusal("the anchor does not resolve within this write's project")
	}
	return nil
}

// delegatedTargetOutside is the delegation's refusal of a target id a delegated write names whose
// project, as lookup reads it on q, is not covers.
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

// delegatedReplyRefusal is the delegation's refusal of a delegated delivery reply to the message
// messageID at attempt, read on q: a message no row holds, or one Postgres reads as no uuid
// (postgresUUID); a message of an issue outside covers; and a conversation message whose attempt
// no delivery holds. A conversation delivery that names another session than subject is its
// answer, for the listener's check.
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
		return nil, delegationRefusal("the conversation reply names no delivery for this subject")
	}
	delivery := delegatedDelivery{message: message, attempt: attempt}
	err = q.QueryRow(ctx, `
		select session_id, state from message_deliveries where message_id = $1 and attempt = $2
	`, message.ID, attempt).Scan(&delivery.session, &delivery.state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, delegationRefusal("the conversation reply names no delivery for this subject")
	}
	if err != nil {
		return nil, err
	}
	if delivery.session != nil && *delivery.session == subject {
		return nil, nil
	}
	return &delivery, nil
}

// delegatedReplierRefusal is the delegation's refusal of a delegated reply to delivery, which names
// another session than subject: refused unless the listener named subject as the holder of the
// message's role (roleReply) or as the holder of the role the delivery was kept for (kept).
func delegatedReplierRefusal(roleReply roleHolderReply, kept keptRoleReplier, delivery delegatedDelivery, subject string) error {
	target := messageTarget(delivery.message.Target)
	if roleReply.allows(target) {
		return nil
	}
	session := ""
	if delivery.session != nil {
		session = *delivery.session
	}
	if kept.takes(target, session, delivery.state, subject) {
		return nil
	}
	return delegationRefusal("the conversation delivery is not authorized for this subject")
}

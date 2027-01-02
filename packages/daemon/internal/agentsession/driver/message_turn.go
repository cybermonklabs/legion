package driver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/answerreply"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// MessageTurns is what a deployment that runs migrated Legion roles gives its driver. A message is
// not a work assignment: a turn that a message opened may only read, search and reply to the
// message's origin, and the driver refuses every other call before it runs.
//
// Relay is the gateway's relay caller (gateway.Options.RelayActor): an input that it committed
// with a valid reply grant is a message that the turn holding it may answer, and a turn that such
// messages open is a message turn. RoleOwner owns the role sessions and gives their assigned work
// (gateway.Options.AssignActor): in its sessions every turn that no assignment of its own opened
// or joined is a message turn, with no grant unless the relay gave one. The relay is never the
// role owner. Replies posts a reply to its Dispatch origin; nil refuses such a reply. Without this
// option no turn is a message turn and no session holds reply.
type MessageTurns struct {
	Relay     event.Actor
	RoleOwner event.Actor
	Replies   Replier
}

// WithMessageTurns has the driver classify each turn by its inputs and hold message turns to
// reads, searches and replies to the origins that their messages grant.
func WithMessageTurns(m MessageTurns) Option { return func(d *Driver) { d.messages = m } }

func (m MessageTurns) on() bool { return m.Relay != (event.Actor{}) || m.RoleOwner != (event.Actor{}) }

// KeyedReplies reports whether a driver given m posts replies that carry the answer key: a relay
// grants replies, a role owner owns the sessions, and a Replier posts the replies. A harness
// advertises answer_key/v1 only when it is true.
func (m MessageTurns) KeyedReplies() bool {
	return m.Relay != (event.Actor{}) && m.RoleOwner != (event.Actor{}) && m.Replies != nil
}

// KeyedReplies is MessageTurns.KeyedReplies of the driver's WithMessageTurns.
func (d *Driver) KeyedReplies() bool { return d.messages.KeyedReplies() }

func (m MessageTurns) check() error {
	if m.Relay != (event.Actor{}) && (m.Relay.Kind != event.ActorService || m.Relay.Via != "" || !m.Relay.CanAct()) {
		return fmt.Errorf("driver: the relay %s is not a service", m.Relay)
	}
	if m.RoleOwner != (event.Actor{}) && !m.RoleOwner.CanAct() {
		return fmt.Errorf("driver: the role owner %s cannot act", m.RoleOwner)
	}
	if m.Relay != (event.Actor{}) && m.Relay == m.RoleOwner {
		return fmt.Errorf("driver: the relay %s is also the role owner; a message would open an assigned turn", m.Relay)
	}
	return nil
}

// TurnGrant is what a session's open turn permits: its mode, and the origins that a reply in it
// may go to, one for each message with a reply grant that the turn has shown the model, in the
// order the turn took them. The fenced socket's GET /session reads it.
type TurnGrant struct {
	Turn        int
	Mode        event.TurnKind
	ReplyGrants []listenerwire.AnswerOrigin
}

// OpenTurn is a copy of the grant of sid's open turn, as the loop of this driver that holds sid
// last published it. It is false when this driver does not hold sid, no turn of it is open, or
// the open turn is being cancelled.
func (d *Driver) OpenTurn(sid uuid.UUID) (TurnGrant, bool) {
	d.mu.Lock()
	e := d.sessions[sid]
	d.mu.Unlock()
	if e == nil {
		return TurnGrant{}, false
	}
	g := e.turn.Load()
	if g == nil {
		return TurnGrant{}, false
	}
	out := *g
	out.ReplyGrants = slices.Clone(g.ReplyGrants)
	return out, true
}

func (s *session) publishTurn() error {
	if s.entry == nil {
		return nil
	}
	if !s.facts.open || s.state.Cancel != core.CancelNone || s.state.Lost {
		s.entry.turn.Store(nil)
		return nil
	}
	kind, err := s.turnKind()
	if err != nil {
		return err
	}
	grants, err := s.turnGrants()
	if err != nil {
		return err
	}
	g := TurnGrant{Turn: s.facts.turn.Turn, Mode: kind}
	for _, grant := range grants {
		g.ReplyGrants = append(g.ReplyGrants, grant.origin)
	}
	s.entry.turn.Store(&g)
	return nil
}

func (s *session) unpublishTurn() {
	if s.entry != nil {
		s.entry.turn.Store(nil)
	}
}

func (s *session) roleSession() bool {
	owner := s.d.messages.RoleOwner
	return owner != (event.Actor{}) && s.head.Owner == owner
}

type inputFact struct {
	assigned bool
	grant    *turnGrant
}

type turnGrant struct {
	seq     int64
	origin  listenerwire.AnswerOrigin
	attempt int
	text    string
}

func (s *session) inputFact(seq int64) (inputFact, error) {
	if f, ok := s.inputFacts[seq]; ok {
		return f, nil
	}
	evs, err := s.log().Range(s.ctx(), s.id, seq, seq)
	if err != nil {
		return inputFact{}, fmt.Errorf("read the input at seq %d: %w", seq, err)
	}
	if len(evs) != 1 || evs[0].Seq != seq || evs[0].Kind != event.KindInput {
		return inputFact{}, fmt.Errorf("seq %d of the session's log is no input", seq)
	}
	ev := evs[0]
	in, err := event.Decode[event.Input](ev.Body)
	if err != nil {
		return inputFact{}, fmt.Errorf("the input at seq %d: %w", seq, err)
	}
	var f inputFact
	switch {
	case in.Source == event.SourceAssignment && ev.Author == event.AuthorGateway && ev.Actor == s.head.Owner,
		ev.Author == event.AuthorDriver && (in.Source == event.SourceParent || in.Source == event.SourceChildEnd ||
			in.Source == event.SourceChildQuarantined):
		f.assigned = true
	case in.PermitsAnswerOrigin(ev.Actor, s.d.messages.Relay):
		f.grant = &turnGrant{seq: seq, origin: *in.AnswerOrigin, attempt: in.AnswerAttempt, text: inputText(in)}
	}
	if s.inputFacts == nil {
		s.inputFacts = map[int64]inputFact{}
	}
	s.inputFacts[seq] = f
	return f, nil
}

func inputText(in event.Input) string {
	var b strings.Builder
	for _, item := range in.Items {
		for _, c := range item.Content {
			b.WriteString(c.Text)
			b.WriteByte(' ')
		}
	}
	text := strings.Join(strings.Fields(b.String()), " ")
	if r := []rune(text); len(r) > 160 {
		text = string(r[:160]) + "..."
	}
	return text
}

func (s *session) turnInputs() []int64 {
	return slices.Concat(s.state.Started, s.state.Taken, s.state.Joined)
}

func (s *session) classify(start *event.TurnStarted) error {
	if !s.d.messages.on() {
		return nil
	}
	clear(s.inputFacts)
	start.Kind = event.TurnInteractive
	if s.roleSession() {
		start.Kind = event.TurnMessage
	}
	var grant *turnGrant
	for _, seq := range start.InputSeqs {
		f, err := s.inputFact(seq)
		if err != nil {
			return fmt.Errorf("turn %d: %w", start.Turn, err)
		}
		if f.assigned {
			start.Kind, start.AnswerOrigin, start.AnswerAttempt = event.TurnAssigned, nil, 0
			return nil
		}
		if grant == nil {
			grant = f.grant
		}
	}
	if grant != nil {
		origin := grant.origin
		start.Kind, start.AnswerOrigin, start.AnswerAttempt = event.TurnMessage, &origin, grant.attempt
	}
	return nil
}

func (s *session) turnKind() (event.TurnKind, error) {
	kind := s.facts.turn.Kind
	if !s.d.messages.on() || kind == event.TurnAssigned {
		return cmp.Or(kind, event.TurnInteractive), nil
	}
	for _, seq := range s.turnInputs() {
		f, err := s.inputFact(seq)
		if err != nil {
			return "", err
		}
		if f.assigned {
			return event.TurnAssigned, nil
		}
	}
	if s.roleSession() {
		return event.TurnMessage, nil
	}
	return cmp.Or(kind, event.TurnInteractive), nil
}

func (s *session) turnGrants() ([]turnGrant, error) {
	if !s.d.messages.on() {
		return nil, nil
	}
	var out []turnGrant
	for _, seq := range s.turnInputs() {
		f, err := s.inputFact(seq)
		if err != nil {
			return nil, err
		}
		if f.grant != nil && !slices.ContainsFunc(out, func(g turnGrant) bool { return g.seq == seq }) {
			out = append(out, *f.grant)
		}
	}
	return out, nil
}

const messageOnly = "A message is not a work assignment: a turn that a message opened may only read, search and " +
	"reply to the message's origin. This call did not run."

func (s *session) messageRefusal(plan event.ToolPlanned) (string, error) {
	kind, err := s.turnKind()
	if err != nil || kind != event.TurnMessage {
		return "", err
	}
	switch plan.Name {
	case tools.Reply, tools.History:
		return "", nil
	}
	t, ok := s.d.tools.Lookup(plan.Name)
	if !ok || plan.Placement != event.PlacementDriver || t.Placement != event.PlacementDriver || t.Run == nil ||
		t.MessageTurn == nil || !t.MessageTurn(plan.Args) {
		return messageOnly, nil
	}
	return "", nil
}

func pickGrant(grants []turnGrant, message int64) (turnGrant, string) {
	list := func() string {
		var b strings.Builder
		for _, g := range grants {
			fmt.Fprintf(&b, "\n- %d: %s", g.seq, describeGrant(g))
		}
		return b.String()
	}
	switch {
	case len(grants) == 0:
		return turnGrant{}, "No message of this turn has a reply grant, so a reply has no origin to go to. This call did not run."
	case message != 0:
		for _, g := range grants {
			if g.seq == message {
				return g, ""
			}
		}
		return turnGrant{}, fmt.Sprintf("No message of this turn that you may answer is number %d. This call did not run. "+
			"The messages you may answer are:%s", message, list())
	case len(grants) > 1:
		return turnGrant{}, fmt.Sprintf("This turn holds %d messages that you may answer. This call did not run: "+
			"call reply again with message set to the number of the one this reply answers:%s", len(grants), list())
	}
	return grants[0], ""
}

func describeGrant(g turnGrant) string {
	where := g.origin.Route + " " + g.origin.Origin
	switch g.origin.Route {
	case listenerwire.AnswerCommentReply:
		where = "Dispatch comment " + g.origin.Origin
	case listenerwire.AnswerMessageReply:
		where = "Dispatch message " + g.origin.Origin
	case listenerwire.AnswerEnvoySend:
		where = "Envoy message from " + g.origin.Origin
	case listenerwire.AnswerEnvoyPublish:
		where = "Envoy topic " + g.origin.Origin
	}
	return fmt.Sprintf("%s, to %s: %q", where, g.origin.Recipient, g.text)
}

// Reply posts a.Body, within deadline, to the origin of the turn's message that a.Message names,
// or of its only message with a reply grant, as the original recipient's answer to that delivery,
// with the answer key that the driver derives from the message's grant: the model names only the
// text and the message. A reply that names no message of the turn, or that could go to more than
// one, is refused unrun.
func (s *session) Reply(ctx context.Context, deadline time.Duration, a tools.ReplyArgs, start func() error) (tools.DriverResult, error) {
	refuse := func(why string) (tools.DriverResult, error) {
		return tools.DriverResult{CallToolResult: event.TextResult(why, true), Refused: true}, nil
	}
	grants, err := s.turnGrants()
	if err != nil {
		return tools.DriverResult{}, err
	}
	g, why := pickGrant(grants, a.Message)
	if why != "" {
		return refuse(why)
	}
	if event.AnswerSource(g.origin.Route) != event.SourceDispatch {
		return refuse("This message came through Envoy, and reply posts only to Dispatch. This call did not run.")
	}
	if !s.d.messages.KeyedReplies() {
		return refuse("This harness has no Dispatch reply writer, so the reply was not posted. This call did not run.")
	}
	if err := start(); err != nil {
		return tools.DriverResult{}, err
	}
	callCtx, cancel := context.WithTimeout(ctx, cmp.Or(deadline, tools.DefaultCompiledDeadline))
	defer cancel()
	posted, err := s.d.messages.Replies.Reply(callCtx, s.id, answerreply.Reply{Origin: g.origin, Attempt: g.attempt, Body: a.Body})
	if err == nil {
		return tools.DriverResult{CallToolResult: event.TextResult(postedText(posted), false)}, nil
	}
	if ctx.Err() != nil {
		return tools.DriverResult{}, ctx.Err()
	}
	var refused *answerreply.StatusError
	if errors.As(err, &refused) && refused.Final() {
		return tools.DriverResult{CallToolResult: event.TextResult(fmt.Sprintf(
			"Dispatch refused the reply, so it was not posted: %v. The same reply would be refused again.", err), true)}, nil
	}
	result := tools.DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("The reply may not have been posted: %v. "+
		"Calling reply again is safe: it carries the same answer key, so Dispatch keeps one answer.", err), true)}
	if callCtx.Err() != nil {
		result.Status = event.StatusTimeout
	}
	return result, nil
}

package driver

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/answerreply"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
)

// MessageTurns is what a deployment that runs migrated Legion roles gives its driver. A message is
// not a work assignment: a turn that a message opened may only read, search and reply to the
// message's origin, and the driver refuses every other call before it runs.
//
// Relay is the gateway's relay caller (gateway.Options.RelayActor): an input that it committed
// with a valid reply grant opens a message turn that holds the grant. RoleOwner owns the role
// sessions and gives their assigned work: in its sessions every turn that no assignment of its
// own opened is a message turn, with no grant unless the relay gave one. Replies posts a message
// turn's reply to its Dispatch origin; nil refuses such a reply. Without this option no turn is a
// message turn.
type MessageTurns struct {
	Relay     event.Actor
	RoleOwner event.Actor
	Replies   Replier
}

// WithMessageTurns has the driver classify each turn by its opening input and hold message turns
// to reads, searches and the granted reply.
func WithMessageTurns(m MessageTurns) Option { return func(d *Driver) { d.messages = m } }

// TurnGrant is what a session's open turn permits: its mode and, in a message turn, its reply
// grant, the one origin a reply may go to. The fenced socket's GET /session reads it.
type TurnGrant struct {
	Turn       int
	Mode       event.TurnKind
	ReplyGrant *listenerwire.AnswerOrigin
}

// OpenTurn is the grant of sid's open turn, as the loop of this driver that holds sid last read
// it. It is false when this driver does not hold sid or no turn of it is open.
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
	return *g, true
}

// publishTurn keeps the entry's view of the open turn for OpenTurn.
func (s *session) publishTurn() {
	if s.entry == nil {
		return
	}
	if !s.facts.open {
		s.entry.turn.Store(nil)
		return
	}
	g := TurnGrant{Turn: s.facts.turn.Turn, Mode: s.turnKind()}
	if g.Mode == event.TurnMessage && s.facts.turn.AnswerOrigin != nil {
		grant := *s.facts.turn.AnswerOrigin
		g.ReplyGrant = &grant
	}
	s.entry.turn.Store(&g)
}

func (s *session) roleSession() bool {
	owner := s.d.messages.RoleOwner
	return owner != (event.Actor{}) && s.head.Owner == owner
}

// turnKind is what the open turn permits. In a role session a turn that no assignment opened is a
// message turn, whatever its turn_started says, so a turn whose kind was never recorded is held to
// a message turn's calls.
func (s *session) turnKind() event.TurnKind {
	kind := s.facts.turn.Kind
	switch {
	case s.roleSession() && kind != event.TurnAssigned:
		return event.TurnMessage
	case kind == "":
		return event.TurnInteractive
	}
	return kind
}

// classify sets a new turn's kind and grant from the inputs that open it. An assignment from the
// session's own owner, a parent's task and a child's end make an assigned turn: a child can only
// come from a turn that could start one, which no message turn can. Otherwise an input that the
// relay committed with a valid reply grant makes a message turn with the first such grant.
func (s *session) classify(start *event.TurnStarted) error {
	start.Kind = event.TurnInteractive
	if s.roleSession() {
		start.Kind = event.TurnMessage
	}
	if len(start.InputSeqs) == 0 {
		return nil
	}
	from, to := slices.Min(start.InputSeqs), slices.Max(start.InputSeqs)
	evs, err := s.log().Range(s.ctx(), s.id, from, to)
	if err != nil {
		return fmt.Errorf("read the inputs that open turn %d: %w", start.Turn, err)
	}
	var grant *event.Input
	for _, ev := range evs {
		if ev.Kind != event.KindInput || !slices.Contains(start.InputSeqs, ev.Seq) {
			continue
		}
		in, err := event.Decode[event.Input](ev.Body)
		if err != nil {
			return fmt.Errorf("turn %d's input at seq %d: %w", start.Turn, ev.Seq, err)
		}
		switch {
		case in.Source == event.SourceAssignment && ev.Author == event.AuthorGateway && ev.Actor == s.head.Owner,
			ev.Author == event.AuthorDriver && (in.Source == event.SourceParent || in.Source == event.SourceChildEnd ||
				in.Source == event.SourceChildQuarantined):
			start.Kind, start.AnswerOrigin, start.AnswerAttempt = event.TurnAssigned, nil, 0
			return nil
		case grant == nil && in.PermitsAnswerOrigin(ev.Actor, s.d.messages.Relay):
			grant = &in
		}
	}
	if grant != nil {
		origin := *grant.AnswerOrigin
		start.Kind, start.AnswerOrigin, start.AnswerAttempt = event.TurnMessage, &origin, grant.AnswerAttempt
	}
	return nil
}

const messageOnly = "A message is not a work assignment: a turn that a message opened may only read, search and " +
	"reply to the message's origin. This call did not run."

// messageRefusal is why the open turn may not run plan, "" when it may. A message turn runs only
// the reply, the session's own history and the calls that a compiled-in tool declares reads
// (tools.Tool.MessageTurn); every other call, and every call in the workspace, is refused here,
// before the driver starts it or sends it anywhere.
func (s *session) messageRefusal(plan event.ToolPlanned) string {
	if s.turnKind() != event.TurnMessage {
		return ""
	}
	switch plan.Name {
	case tools.Reply, tools.History:
		return ""
	}
	t, ok := s.d.tools.Lookup(plan.Name)
	if !ok || plan.Placement != event.PlacementDriver || t.Placement != event.PlacementDriver || t.Run == nil ||
		t.MessageTurn == nil || !t.MessageTurn(plan.Args) {
		return messageOnly
	}
	return ""
}

// Reply posts body to the message turn's origin, as its original recipient's answer to that
// delivery, with the answer key the driver derives from the turn's grant: the model names only the
// text. A reply outside a message turn, or without a grant, is refused unrun.
func (s *session) Reply(ctx context.Context, body string, start func() error) (tools.DriverResult, error) {
	refuse := func(why string) (tools.DriverResult, error) {
		return tools.DriverResult{CallToolResult: event.TextResult(why, true), Refused: true}, nil
	}
	turn := s.facts.turn
	if s.turnKind() != event.TurnMessage || turn.AnswerOrigin == nil {
		return refuse("No message with a reply grant opened this turn, so it has no origin to reply to. This call did not run.")
	}
	origin := *turn.AnswerOrigin
	if event.AnswerSource(origin.Route) != event.SourceDispatch {
		return refuse("This message came through Envoy: answer it with the envoy command, which sends only to its origin. This call did not run.")
	}
	if s.d.messages.Replies == nil {
		return refuse("This harness has no Dispatch reply writer, so the reply was not posted. This call did not run.")
	}
	if err := start(); err != nil {
		return tools.DriverResult{}, err
	}
	posted, err := s.d.messages.Replies.Reply(ctx, s.id, answerreply.Reply{Origin: origin, Attempt: turn.AnswerAttempt, Body: body})
	if err != nil {
		if ctx.Err() != nil {
			return tools.DriverResult{}, ctx.Err()
		}
		return tools.DriverResult{CallToolResult: event.TextResult(fmt.Sprintf("The reply may not have been posted: %v. "+
			"Calling reply again is safe: it carries the same answer key, so Dispatch keeps one answer.", err), true)}, nil
	}
	return tools.DriverResult{CallToolResult: event.TextResult(postedText(posted), false)}, nil
}

package codexacp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acpbridge"
)

const steerLimit = time.Minute

// Turns runs the turns of one Codex session. What a turn's model was given, and which of its messages entered the
// conversation, comes from Uptake, because ACP says neither.
type Turns struct {
	*Wakes
	log     *slog.Logger
	session acp.SessionId
	uptake  *Uptake

	agent       Reopener
	home        string
	dir, wanted string

	took    func(ids ...string)
	asking  sync.Mutex
	awaited []acpbridge.Message
	taken   []string
	given   Given
	unread  bool

	mu      sync.Mutex
	message string
	text    strings.Builder
}

// Update reads one session/update for Wakes, and for the text of the turn. A chunk without a message ID is a warning of
// Codex or of the adapter, and no text of the agent. An update of another session is left alone: one Codex can hold
// several.
func (t *Turns) Update(u acpclient.Update) {
	if u.SessionID != t.session {
		t.log.Debug("codex: an update of another session", "session", u.SessionID, "sessionUpdate", u.Kind)
		return
	}
	t.Wakes.Update(u)
	if t.asking.TryLock() {
		if len(t.awaited) != 0 {
			t.observe()
		}
		t.asking.Unlock()
	}
	if u.Kind != "agent_message_chunk" {
		return
	}
	var params struct {
		Update struct {
			MessageID string `json:"messageId"`
			Content   struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	if json.Unmarshal(u.Raw, &params) != nil || params.Update.MessageID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if params.Update.MessageID != t.message {
		t.message = params.Update.MessageID
		t.text.Reset()
	}
	t.text.WriteString(params.Update.Content.Text)
}

// Extension takes nothing: codex-acp says all that Legion needs in its updates.
func (t *Turns) Extension(method string, _ json.RawMessage) {
	t.log.Debug("codex: an extension message", "method", method)
}

// Prompt starts a turn with m and returns when it ended. Where m names a working copy, the session moves there first,
// and a later prompt tries again where it could not: the working copy may not exist yet, and a move would end the
// background work that runs. The turn itself does not wait for a move.
//
// An error says that nothing of m reached Codex. Where ctx ends during the turn, the turn runs on and nobody hears its
// end, so it is Lost.
func (t *Turns) Prompt(ctx context.Context, s *acpclient.Session, m acpbridge.Message) (acpbridge.Turn, error) {
	return t.prompt(ctx, s, m)
}

type promptedSession interface {
	Prompter
	OpenSession
}

func (t *Turns) prompt(ctx context.Context, s promptedSession, m acpbridge.Message) (acpbridge.Turn, error) {
	if _, err := textOf(m); err != nil {
		return acpbridge.Turn{}, err
	}
	if m.Dir != "" {
		t.wanted = m.Dir
	}
	open := t.follow(ctx, s)
	t.asking.Lock()
	t.awaited = append(t.awaited, m)
	if !open {
		defer t.asking.Unlock()
		turn := acpbridge.Turn{Lost: true}
		turn.Taken, turn.Left = t.settle()
		return turn, nil
	}
	t.asking.Unlock()
	t.mu.Lock()
	t.message = ""
	t.text.Reset()
	t.mu.Unlock()
	t.TurnStarted()
	answer, failed := s.Prompt(ctx, acp.PromptRequest{Prompt: m.Blocks})

	t.asking.Lock()
	defer t.asking.Unlock()
	turn := acpbridge.Turn{Usage: ReadUsage(answer), Cancelled: answer.StopReason == acp.StopReasonCancelled}
	turn.Taken, turn.Left = t.settle()
	t.mu.Lock()
	turn.Text = t.text.String()
	t.mu.Unlock()
	var refused *acp.RequestError
	switch {
	case failed == nil:
		return turn, nil
	case errors.Is(failed, acpclient.ErrNotSent):
		return t.withhold(turn, m), failed
	case AgentLost(failed), errors.Is(failed, acpclient.ErrLost):
		turn.Lost = true
		return turn, nil
	case answer.StopReason != "":
		return turn, nil
	case errors.As(failed, &refused):
		data, _ := json.Marshal(refused.Data)
		if turn.Failure = TurnError(refused.Code, refused.Message, data); turn.Failure == nil {
			return t.withhold(turn, m), failed
		}
	case ctx.Err() != nil:
		turn.Lost = true
	default:
		turn.Failure = &acpbridge.TurnFailure{Message: failed.Error()}
	}
	return turn, nil
}

func (t *Turns) withhold(turn acpbridge.Turn, m acpbridge.Message) acpbridge.Turn {
	t.taken = turn.Taken
	t.awaited = slices.DeleteFunc(turn.Left, func(held acpbridge.Message) bool { return held.ID == m.ID })
	return acpbridge.Turn{}
}

func (t *Turns) follow(ctx context.Context, s OpenSession) (open bool) {
	if t.wanted == "" || t.wanted == t.dir {
		return true
	}
	if running := t.Running(); len(running) != 0 {
		t.log.Info("codex: the session keeps its directory, because a move ends its background work", "dir", t.dir, "wanted", t.wanted, "running", running)
		return true
	}
	switch _, err := Move(ctx, t.agent, s, t.home, t.wanted); {
	case errors.Is(err, ErrStayed):
		t.log.Warn("codex: the session keeps its directory for this turn", "dir", t.dir, "wanted", t.wanted, "error", err)
	case err != nil:
		t.log.Error("codex: the session closed for a move and did not open again", "dir", t.dir, "wanted", t.wanted, "error", err)
		return false
	default:
		t.dir = t.wanted
	}
	return true
}

// Steer puts m into the turn that runs. It waits a minute at most for Codex's answer, because the end of the turn waits
// for it: only then can the turn say what became of m.
func (t *Turns) Steer(ctx context.Context, s *acpclient.Session, m acpbridge.Message) error {
	return t.steer(ctx, s, m)
}

type steerer interface {
	Steer(context.Context, []acp.ContentBlock, map[string]any) error
}

func (t *Turns) steer(ctx context.Context, s steerer, m acpbridge.Message) error {
	if _, err := textOf(m); err != nil {
		return err
	}
	t.asking.Lock()
	defer t.asking.Unlock()
	bounded, cancel := context.WithTimeout(ctx, steerLimit)
	defer cancel()
	err := s.Steer(bounded, m.Blocks, nil)
	for _, refused := range []error{acpclient.ErrIdle, acpclient.ErrNoSteering, acpclient.ErrSteerRefused, acpclient.ErrNotSent} {
		if errors.Is(err, refused) {
			return err
		}
	}
	if err != nil {
		t.log.Warn("codex: the end of the turn tells whether a steered message was taken", "message", m.ID, "error", err)
	}
	t.awaited = append(t.awaited, m)
	return nil
}

// Compact compacts the conversation while no turn runs, and returns when that has ended.
func (t *Turns) Compact(ctx context.Context, s *acpclient.Session) error { return t.compact(ctx, s) }

func (t *Turns) compact(ctx context.Context, s Prompter) error {
	t.TurnStarted()
	err := Compact(ctx, s)
	t.asking.Lock()
	defer t.asking.Unlock()
	t.finish()
	return err
}

func (t *Turns) finish() {
	t.observe()
	t.Given(t.given.Ends...)
	t.TurnEnded()
	t.given = Given{}
}

func (t *Turns) observe() {
	given, err := t.uptake.Read()
	if err != nil {
		if !t.unread {
			t.log.Error("codex: what reached the model cannot be read", "error", err)
		}
		t.unread = true
		return
	}
	t.unread = false
	t.given.Ends = append(t.given.Ends, given.Ends...)
	t.given.Messages = append(t.given.Messages, given.Messages...)
	var taken []string
	t.awaited = slices.DeleteFunc(t.awaited, func(m acpbridge.Message) bool {
		text, _ := textOf(m)
		at := slices.Index(t.given.Messages, text)
		if at < 0 {
			return false
		}
		t.given.Messages = slices.Delete(t.given.Messages, at, at+1)
		taken = append(taken, m.ID)
		return true
	})
	if len(taken) == 0 {
		return
	}
	t.taken = append(t.taken, taken...)
	if t.took != nil {
		t.took(taken...)
	}
}

func (t *Turns) settle() (taken []string, left []acpbridge.Message) {
	t.finish()
	taken, left = t.taken, t.awaited
	if t.unread {
		t.log.Error("codex: it is unknown which messages of this turn entered the conversation", "messages", ids(left))
		left = nil
	}
	t.taken, t.awaited = nil, nil
	if len(left) == 0 {
		left = nil
	}
	return taken, left
}

func textOf(m acpbridge.Message) (string, error) {
	var text strings.Builder
	for _, block := range m.Blocks {
		switch {
		case block.Text != nil:
			text.WriteString(block.Text.Text)
		case block.Image == nil:
			return "", fmt.Errorf("the message %s for Codex holds a block that is no text and no image", m.ID)
		}
	}
	return text.String(), nil
}

func ids(messages []acpbridge.Message) []string {
	named := make([]string, 0, len(messages))
	for _, m := range messages {
		named = append(named, m.ID)
	}
	return named
}

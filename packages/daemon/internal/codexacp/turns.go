package codexacp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/acpclient"
)

// Turn is what one turn of a Codex session left.
type Turn struct {
	// Text is the last message that the agent wrote.
	Text string
	// Failure is the model's error, and nil where the turn ended well or did not end at all.
	Failure *TurnFailure
	// Lost says that the Codex process died in the turn.
	Lost bool
	// Usage has the tokens of each model that the turn called.
	Usage []Usage
	// Left are the messages that never entered the conversation, the prompt's own first. Codex drops a steered message
	// without a word when its turn is cancelled first. The caller sends them again.
	Left []string
}

// Turns runs the turns of one Codex session. The caller feeds it every update of that session, also between turns, and
// starts each turn through it, so that Due, which it has from Wakes, knows what the model was given.
type Turns struct {
	*Wakes
	uptake *Uptake

	asking  sync.Mutex
	awaited []string

	mu      sync.Mutex
	message string
	text    strings.Builder
}

// Steerer puts a message into the turn that runs.
type Steerer interface {
	Steer(context.Context, []acp.ContentBlock, map[string]any) error
}

// Update reads one session/update for Wakes, and for the text of the turn. A chunk without a message ID is a warning of
// Codex or of the adapter, and no text of the agent.
func (t *Turns) Update(u Update) {
	t.Wakes.Update(u)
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

// Prompt starts a turn with text and returns when it ended. An error says that what reached the model could not be read,
// so Left is unknown; the rest of the Turn holds. A prompt that got no answer of the adapter at all has neither a
// Failure nor Lost: the connection or the caller's wait ended, and the caller knows which.
func (t *Turns) Prompt(ctx context.Context, session Prompter, text string) (Turn, error) {
	t.asking.Lock()
	t.awaited = []string{text}
	t.asking.Unlock()
	t.mu.Lock()
	t.message = ""
	t.text.Reset()
	t.mu.Unlock()
	t.TurnStarted()
	answer, failed := session.Prompt(ctx, acp.PromptRequest{Prompt: []acp.ContentBlock{acp.TextBlock(text)}})

	t.asking.Lock()
	defer t.asking.Unlock()
	given, err := t.settle()
	turn := Turn{Lost: AgentLost(failed), Usage: ReadUsage(answer)}
	var refused *acp.RequestError
	if errors.As(failed, &refused) {
		data, _ := json.Marshal(refused.Data)
		turn.Failure = TurnError(refused.Code, refused.Message, data)
	}
	t.mu.Lock()
	turn.Text = t.text.String()
	t.mu.Unlock()
	if err == nil {
		turn.Left = without(t.awaited, given.Messages)
	}
	t.awaited = nil
	return turn, err
}

// Steer puts text into the turn that runs. After an error nothing was sent, and the caller sends the message in another
// way. Without one the message is in the conversation, or the turn's Left has it.
func (t *Turns) Steer(ctx context.Context, session Steerer, text string) error {
	t.asking.Lock()
	defer t.asking.Unlock()
	err := session.Steer(ctx, []acp.ContentBlock{acp.TextBlock(text)}, nil)
	for _, refused := range []error{acpclient.ErrIdle, acpclient.ErrNoSteering, acpclient.ErrSteerRefused} {
		if errors.Is(err, refused) {
			return err
		}
	}
	t.awaited = append(t.awaited, text)
	return nil
}

// Compact compacts the conversation while no turn runs, and returns when that has ended.
func (t *Turns) Compact(ctx context.Context, session Prompter) error {
	t.TurnStarted()
	err := Compact(ctx, session)
	_, read := t.settle()
	return errors.Join(err, read)
}

func (t *Turns) settle() (Given, error) {
	given, err := t.uptake.Read()
	t.Given(given.Ends...)
	t.TurnEnded()
	return given, err
}

func without(messages, entered []string) []string {
	left := slices.Clone(messages)
	for _, text := range entered {
		if at := slices.Index(left, text); at >= 0 {
			left = slices.Delete(left, at, at+1)
		}
	}
	if len(left) == 0 {
		return nil
	}
	return left
}

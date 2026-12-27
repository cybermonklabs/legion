package acpbridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// delivery is one message of the plugin, or a turn that the program asked for (own).
type delivery struct {
	id      string // the plugin's name for the line, which the answer repeats
	message string // the Dispatch message of a person, and empty for every other message
	content string
	blocks  []json.RawMessage
	carried string
	answer  chan<- InboxAnswer

	own      bool
	answered bool
	waited   bool // a turn has ended without a word of what became of it
}

func (d *delivery) respond(err error) {
	answer := InboxAnswer{OK: err == nil}
	if err != nil {
		answer.Error = err.Error()
	}
	d.send(answer)
}

func (d *delivery) send(answer InboxAnswer) {
	if d.own || d.answered {
		return
	}
	d.answered = true
	answer.ID = d.id
	d.answer <- answer
}

func (d *delivery) forAgent() Message { return Message{ID: d.id, Blocks: contentBlocks(d)} }

// contentBlocks is the message as ACP blocks. The plugin sends blocks in the form of Claude's
// Messages API. One that is neither text nor an image of its own bytes leaves the message with its
// text, which always says all that the blocks do.
func contentBlocks(d *delivery) []acp.ContentBlock {
	blocks := make([]acp.ContentBlock, 0, len(d.blocks))
	for _, raw := range d.blocks {
		var block struct {
			Type   string `json:"type"`
			Text   string `json:"text"`
			Source struct {
				Type      string `json:"type"`
				MediaType string `json:"media_type"`
				Data      string `json:"data"`
			} `json:"source"`
		}
		switch err := json.Unmarshal(raw, &block); {
		case err == nil && block.Type == "text":
			blocks = append(blocks, acp.TextBlock(block.Text))
		case err == nil && block.Type == "image" && block.Source.Type == "base64":
			blocks = append(blocks, acp.ImageBlock(block.Source.Data, block.Source.MediaType))
		default:
			return []acp.ContentBlock{acp.TextBlock(d.content)}
		}
	}
	if len(blocks) == 0 {
		return []acp.ContentBlock{acp.TextBlock(d.content)}
	}
	return blocks
}

func (b *bridge) deliver(d *delivery) {
	b.queue = append(b.queue, d)
	b.advance()
}

// advance starts what can start now: a turn where none runs, or a steer into the one that does.
// One message is on its way at a time, so that they keep their order. A steer waits until the turn
// is seen to run: one that overtakes the prompt finds an idle agent, and then waits for the end.
func (b *bridge) advance() {
	switch {
	case b.session == nil || b.ending || b.steering != nil || b.pendingStop != nil:
	case b.turn != "":
		if b.underway && !b.held && len(b.queue) > 0 {
			b.steer(b.next())
		}
	case len(b.queue) > 0:
		b.prompt(b.next())
	default:
		if text, due := b.turns.Due(); due {
			b.due++
			b.prompt(&delivery{id: "legion-due-" + strconv.FormatUint(b.due, 10), content: text, own: true})
		}
	}
}

func (b *bridge) next() *delivery {
	d := b.queue[0]
	b.queue = slices.Delete(b.queue, 0, 1)
	b.asked[d.id] = d
	return d
}

func (b *bridge) prompt(d *delivery) {
	b.log.Printf("message %s starts a turn", d.id)
	b.asked[d.id] = d
	b.opener = d
	b.begin()
	go func() {
		turn, err := b.turns.Prompt(b.ctx, b.session, d.forAgent())
		b.mail.put(func() {
			if err != nil {
				b.log.Printf("message %s started no turn: %v", d.id, err)
				delete(b.asked, d.id)
				d.respond(err)
			}
			b.finish(turn, err == nil)
		})
	}()
}

func (b *bridge) steer(d *delivery) {
	b.log.Printf("message %s goes into the running turn", d.id)
	b.steering = d
	go func() {
		err := b.turns.Steer(b.ctx, b.session, d.forAgent())
		b.mail.put(func() {
			b.steering = nil
			if err != nil {
				// Nothing went in. The agent gets it when this turn has ended.
				b.log.Printf("message %s waits for the turn's end: %v", d.id, err)
				delete(b.asked, d.id)
				b.queue = slices.Insert(b.queue, 0, d)
				b.held = b.turn != ""
			}
			b.advance()
		})
	}()
}

func (b *bridge) begin() {
	var id [16]byte
	_, _ = rand.Read(id[:])
	b.turn, b.underway, b.held, b.carried = hex.EncodeToString(id[:]), false, false, ""
	b.emit(shimwire.AgentStart{})
	b.publishTurn()
}

// took answers whoever sent these messages, and shows the daemon the card of each.
func (b *bridge) took(ids ...string) {
	for _, id := range ids {
		d := b.asked[id]
		if d == nil {
			continue
		}
		delete(b.asked, id)
		if d == b.opener {
			// An earlier steer can have come before the turn that it was meant for.
			b.underway, b.held = true, false
		}
		if d.carried != "" {
			b.carried = d.carried
		}
		if !d.own {
			d.respond(nil)
			b.emitMessage(map[string]any{"role": "custom", "customType": "envoy-message", "details": map[string]string{"event_id": d.id}})
		}
	}
}

// finish ends the turn that runs. ran is false where the agent was never given it.
func (b *bridge) finish(turn Turn, ran bool) {
	b.took(turn.Taken...)
	withdrawn := b.settleLeft(turn)
	switch end := map[string]any{"role": "assistant"}; {
	case turn.Failure != nil:
		b.log.Printf("the turn failed: %s", turn.Failure.Message)
		end["stopReason"], end["errorMessage"] = "error", turn.Failure.Message
		b.emitEnd(end)
	case turn.Cancelled:
		end["stopReason"] = "aborted"
		b.emitEnd(end)
	}
	b.emit(shimwire.AgentEnd{})
	if ran && !turn.Lost {
		b.reports.turnEnded(turn.Failure, b.carried)
	}
	outcome := "nothing"
	if turn.Cancelled {
		outcome = "stopped"
	}
	b.answerStop(outcome, withdrawn, nil)
	b.turn, b.opener, b.underway, b.held = "", nil, false, false
	b.publishTurn()
	if turn.Lost {
		b.ending = true
		return
	}
	b.advance()
}

func (b *bridge) emitEnd(message map[string]any) {
	if b.model != "" {
		message["provider"], message["model"] = b.provider, b.model
	}
	b.emitMessage(message)
}

// settleLeft decides for each message that the turn did not take. Where a stop ended the turn, a
// person's message is withdrawn, because the person who stopped it sends anew. A message of a turn
// that failed goes back to its sender, and so does the one that the turn was for: Envoy gives it
// again later. A steer that only came too late starts the next turn.
func (b *bridge) settleLeft(turn Turn) (withdrawn []string) {
	left := make([]*delivery, 0, len(turn.Left))
	for _, m := range turn.Left {
		if d := b.asked[m.ID]; d != nil {
			delete(b.asked, m.ID)
			left = append(left, d)
		}
	}
	if turn.Cancelled {
		reason := "withdrawn by a stop of turn " + b.turn
		withdraw := func(d *delivery) bool {
			if d.message == "" {
				return false
			}
			d.send(InboxAnswer{Error: reason, Code: "withdrawn"})
			withdrawn = append(withdrawn, d.message)
			return true
		}
		left = slices.DeleteFunc(left, withdraw)
		if b.pendingStop != nil {
			before := b.queue[:b.pendingStop.queued]
			kept := len(slices.DeleteFunc(before, withdraw))
			b.queue = slices.Delete(b.queue, kept, len(before))
		}
	}
	again := left[:0]
	for _, d := range left {
		if d.own || turn.Failure != nil || turn.Lost || d == b.opener && !turn.Cancelled {
			d.respond(errNotTaken)
			continue
		}
		again = append(again, d)
	}
	b.queue = append(again, b.queue...)
	// The program can still say at the end of the next turn what became of the rest. After that the
	// sender hears that it was not taken: a message given twice is better than one lost.
	for id, d := range b.asked {
		switch {
		case d == b.steering:
		case d.waited || turn.Lost:
			delete(b.asked, id)
			d.respond(errNotTaken)
		default:
			d.waited = true
		}
	}
	return withdrawn
}

// abandon answers everyone who still waits, because the agent has ended.
func (b *bridge) abandon() {
	for _, d := range b.asked {
		d.respond(errAgentExited)
	}
	for _, d := range b.queue {
		d.respond(errAgentExited)
	}
	b.asked, b.queue = map[string]*delivery{}, nil
	b.answerStop("", nil, errAgentExited)
}

// host is what a program tells the bridge.
type host struct{ b *bridge }

func (h host) TurnBegan() {
	h.b.mail.put(func() {
		if h.b.turn == "" {
			h.b.log.Print("the agent started a turn of its own")
			h.b.begin()
			h.b.underway = true
			h.b.advance()
		}
	})
}

func (h host) TurnEnded(turn Turn) {
	h.b.mail.put(func() {
		if h.b.turn == "" || h.b.opener != nil {
			h.b.took(turn.Taken...)
			return
		}
		h.b.finish(turn, true)
	})
}

func (h host) Took(ids ...string) {
	h.b.mail.put(func() {
		h.b.took(ids...)
		h.b.advance()
	})
}

func (h host) Answered(provider, model string) {
	h.b.mail.put(func() {
		h.b.provider, h.b.model = provider, model
		h.b.emitMessage(map[string]any{"role": "assistant", "provider": provider, "model": model})
	})
}

func (h host) SetModel(provider, model string) {
	h.b.mail.put(func() { h.b.emit(shimwire.LegionSetModel{Provider: provider, ID: model}) })
}

func (h host) UsedTool(id, name string, args json.RawMessage) {
	h.b.mail.put(func() { h.b.emit(shimwire.ToolExecutionStart{ToolCallID: id, ToolName: name, Args: args}) })
}

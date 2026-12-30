package claudebridge

import (
	"encoding/json"
	"slices"
	"time"
)

const (
	cancelPrefix = "legion-cancel-"
	codeNotSaid  = "not_said"

	// No capability names cancel_async_message itself.
	// This one names the cancel of queued inputs by an interrupt, and stands for the versions that also give back a single input.
	cancelCapability = "interrupt_cancel_queued_v1"
)

type askedCancel struct {
	input string
	bound <-chan time.Time
}

func (b *bridge) askBack(d delivery) {
	isAsked := slices.ContainsFunc(b.cancels, func(c askedCancel) bool { return c.input == d.uuid })
	if isControl("ask") || !b.canCancel && !isControl("capability") || !d.notSaid && !isControl("reader") || d.doubted || d.answer == nil || isAsked || b.claudeExited || b.toClaude.closed {
		return
	}
	b.log.Printf("asking Claude Code to give back the input of Envoy delivery %s", d.id)
	b.cancels = append(b.cancels, askedCancel{input: d.uuid, bound: b.cfg.clock().After(initializeTimeout)})
	b.writeControl(cancelPrefix+d.uuid, map[string]string{"subtype": "cancel_async_message", "message_uuid": d.uuid})
}

func (b *bridge) noteCapabilities(capabilities, starts []string) {
	if b.canCancel || !slices.Contains(capabilities, cancelCapability) {
		return
	}
	b.canCancel = true
	for _, d := range b.unsettled {
		if !slices.Contains(starts, d.uuid) {
			b.askBack(d)
		}
	}
}

func (b *bridge) cancelBound() <-chan time.Time {
	if len(b.cancels) == 0 || b.claudeExited || isControl("bound") {
		return nil
	}
	return b.cancels[0].bound
}

func (b *bridge) cancelResponse(input, subtype string, response json.RawMessage) {
	said := decoded[struct {
		Cancelled bool `json:"cancelled"`
	}](response)
	b.log.Printf("cancel control response for input %s: %s, cancelled=%t", input, subtype, said.Cancelled)
	b.cancelEnded(input, subtype == "success" && said.Cancelled)
}

func (b *bridge) expireCancel() {
	input := b.cancels[0].input
	b.log.Printf("no response to the cancel of input %s within %v", input, initializeTimeout)
	b.cancelEnded(input, false)
}

func (b *bridge) cancelEnded(input string, cancelled bool) {
	asked := slices.IndexFunc(b.cancels, func(c askedCancel) bool { return c.input == input })
	if asked < 0 {
		return
	}
	b.cancels = slices.Delete(b.cancels, asked, asked+1)
	if cancelled && !isControl("given-back") {
		b.noteLifecycle(input, "cancelled")
		b.openLifecycle(input, "cancelled")
	}
	open := slices.IndexFunc(b.unsettled, func(d delivery) bool { return d.uuid == input && d.notSaid && !d.doubted })
	if open < 0 {
		return
	}
	d := &b.unsettled[open]
	d.refuse(codeNotSaid, "Claude Code ended the step without saying whether it took the delivery")
	d.answer, d.place, d.doubted = nil, nil, true
}

func (b *bridge) confirm(input string) {
	given, issued := b.issued[input]
	if !issued {
		return
	}
	given.confirmed = true
	b.issued[input] = given
	for i := len(b.queue) - 1; i >= 0; i-- {
		d := b.queue[i]
		if d.first() != given.first || isControl("waiting-repeat") {
			continue
		}
		b.log.Printf("Envoy delivery %s waited while Claude Code confirmed an earlier copy", d.id)
		d.refuse(codeRepeatPending, "Claude Code confirmed an earlier copy of the message")
		b.queue = slices.Delete(b.queue, i, i+1)
		if p := b.pendingStop; p != nil && i < p.queued {
			p.queued--
		}
	}
}

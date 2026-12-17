//go:build e2e

package daemon

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type conflictFilesAgent struct {
	*liveClaimant
	prompts chan shimwire.Prompt
}

func conflictFilesServe(worker *liveClaimant) *conflictFilesAgent {
	a := &conflictFilesAgent{liveClaimant: worker, prompts: make(chan shimwire.Prompt, 8)}
	sh := worker.sh
	sh.serve(func() {
		defer close(a.prompts)
		reply := func(frame shimwire.Frame) bool {
			if err := sh.writer.WriteFrame(frame); err != nil {
				if !sh.ending() {
					worker.p.t.Errorf("answer the %s's %s: %v", worker.role, frame.FrameType(), err)
				}
				return false
			}
			return true
		}
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				worker.p.t.Errorf("decode the %s's frame: %v", worker.role, err)
				return
			}
			switch frame := frame.(type) {
			case shimwire.NegotiateProtocol:
				if !reply(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}) {
					return
				}
			case shimwire.GetState:
				streaming := sh.inTurn.Load()
				data, err := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
				if err != nil {
					worker.p.t.Error(err)
					return
				}
				if !reply(shimwire.Response{ID: frame.ID, Command: shimwire.TypeGetState, Success: true, Data: data}) {
					return
				}
			case shimwire.Prompt:
				if !reply(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true}) {
					return
				}
				select {
				case a.prompts <- frame:
				case <-sh.stopping:
					return
				}
			default:
				worker.p.t.Errorf("the %s received an unmodelled frame: %#v", worker.role, frame)
				return
			}
		}
	})
	return a
}

func (a *conflictFilesAgent) takeTask(want string) shimwire.Prompt {
	t := a.p.t
	t.Helper()
	select {
	case prompt, open := <-a.prompts:
		if !open {
			t.Fatalf("the %s's worker stream ended before its task", a.role)
		}
		if !strings.Contains(prompt.Message, want) {
			t.Fatalf("the %s was prompted %q, want %q", a.role, prompt.Message, want)
		}
		a.startTurn(prompt.ID)
		return prompt
	case <-testwait.Context(t).Done():
		t.Fatalf("the %s received no task saying %q", a.role, want)
		return shimwire.Prompt{}
	}
}

// conflictFilesApprovalMessage fails r's test unless the merger was told of its approval at head
// after the first after messages of its topic, once the outbox has published everything it held.
// Which judgement the message carries is read from the record (approvalOf) and from GitHub's gate,
// never from its words (docs/testing).
func conflictFilesApprovalMessage(r *carryLive, after int, head string) {
	r.t.Helper()
	r.published(r.key)
	messages := r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleMerger))[after:]
	var last string
	for _, message := range messages {
		if strings.Contains(strings.ToLower(message.Message), "approval") && strings.Contains(message.Message, head) {
			last = message.Message
		}
	}
	if last == "" {
		r.t.Fatalf("the merger was told nothing of its approval at %s; role topic received %+v", head, messages)
	}
	r.t.Logf("merger's approval instruction: %s", last)
}

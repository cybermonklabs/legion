package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	handoffType = "handoff"
	compactType = "compact"
)

const handoffPeerRefusal = "this peer answers a handoff and no other request that shortens a session"

const handoffRefusedInATurn = "Cannot hand off while a response is in progress"

const unreadHandoffReason = "Oh My Pi gave a handoff result that is not an object. The daemon cannot say if the session changed."

const handoffRowTask = "Work the issue."

type handoffPeer struct {
	t      *testing.T
	sh     *shim
	answer func(id string) shimwire.Response

	mu       sync.Mutex
	types    []string
	prompts  []shimwire.Prompt
	shortens []string
}

func (p *handoffPeer) serve(d *daemon) {
	reply := func(frame shimwire.Frame) {
		if err := p.sh.writer.WriteFrame(frame); err != nil && !d.stopped.Load() {
			p.t.Errorf("the peer's %s: %v", frame.FrameType(), err)
		}
	}
	for {
		line, err := p.sh.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		var head struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(line, &head); err != nil {
			p.t.Errorf("the daemon wrote a line that is not a JSON object: %q", line)
			continue
		}
		p.mu.Lock()
		p.types = append(p.types, head.Type)
		p.mu.Unlock()
		switch head.Type {
		case shimwire.TypeNegotiateProtocol:
			reply(shimwire.Response{ID: head.ID, Command: head.Type, Success: true})
		case shimwire.TypePrompt:
			var prompt shimwire.Prompt
			if err := json.Unmarshal(line, &prompt); err != nil {
				p.t.Errorf("decode the prompt %q: %v", line, err)
				continue
			}
			p.mu.Lock()
			p.prompts = append(p.prompts, prompt)
			p.mu.Unlock()
			reply(shimwire.Response{ID: head.ID, Command: head.Type, Success: true})
		case handoffType, compactType:
			p.mu.Lock()
			p.shortens = append(p.shortens, strings.TrimSpace(string(line)))
			p.mu.Unlock()
			if head.Type == handoffType {
				reply(p.answer(head.ID))
				continue
			}
			reply(shimwire.Response{ID: head.ID, Command: head.Type, Success: false, Error: handoffPeerRefusal})
		default:
			if head.ID != "" {
				reply(shimwire.Response{ID: head.ID, Command: head.Type, Success: false, Error: handoffPeerRefusal})
			}
		}
	}
}

func (p *handoffPeer) send(frame shimwire.Frame) {
	p.t.Helper()
	if err := p.sh.writer.WriteFrame(frame); err != nil {
		p.t.Fatalf("the peer's %s: %v", frame.FrameType(), err)
	}
}

func (p *handoffPeer) seen() (types []string, prompts []shimwire.Prompt, shortens []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.types), slices.Clone(p.prompts), slices.Clone(p.shortens)
}

type handoffRow struct {
	t       *testing.T
	d       *daemon
	token   claim.Token
	issue   string
	session string
	peer    *handoffPeer
	first   shimwire.Prompt
}

func newHandoffRow(t *testing.T, answer func(id string) shimwire.Response) *handoffRow {
	t.Helper()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	spawn := architect()
	spawn.Task = handoffRowTask
	token := d.spawn(spawn)
	admitIssue(t, cfg, spawn.Issue, claim.RoleArchitect, token)
	launch := lastLaunch(t, rt, token)

	sh := dialShim(t, record.address, launch.BootToken)
	testwait.Eventually(t, "the hello to reach the machine", func() bool {
		return claimHeldIn(d.claim(token), supervise.StateShimConnected, d.stored(token))
	})
	const session = "ses_architect"
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register = %d; body %s", status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration %s: %v", body, err)
	}
	peer := &handoffPeer{t: t, sh: sh, answer: answer}
	sh.serve(func() { peer.serve(d) })
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready = %d; body %s", status, body)
	}
	r := &handoffRow{t: t, d: d, token: token, issue: spawn.Issue, session: session, peer: peer}
	r.first = r.awaitPrompts("the first prompt of the task the claim owes", 1)[0]
	if r.first.DeliveryID == "" {
		t.Fatalf("the claim was prompted %+v, want its task under a delivery id", r.first)
	}
	return r
}

func (r *handoffRow) awaitPrompts(what string, count int) []shimwire.Prompt {
	r.t.Helper()
	var prompts []shimwire.Prompt
	testwait.Eventually(r.t, what, func() bool {
		_, prompts, _ = r.peer.seen()
		return len(prompts) >= count
	})
	return prompts
}

func (r *handoffRow) owesItsTaskOnTheLadder() {
	r.t.Helper()
	r.peer.send(shimwire.AgentStart{})
	testwait.Eventually(r.t, "the first prompt's turn to start", func() bool {
		return claimHeldIn(r.d.claim(r.token), supervise.StateWorking, nil)
	})
	r.peer.send(shimwire.AgentEnd{})
	r.peer.send(shimwire.PromptResult{ID: r.first.ID, AgentInvoked: true, Error: &shimwire.PromptError{
		Message: "overloaded", Provider: "anthropic", HTTPStatus: http.StatusServiceUnavailable, Retryable: true,
	}})
	testwait.Eventually(r.t, "the provider error to leave the claim idle owing its task", func() bool {
		c := r.d.claim(r.token)
		return claimHeldIn(c, supervise.StateIdle, nil) && c.Pending != nil && c.Pending.ID == r.first.DeliveryID && c.Pending.ConfirmedAt == nil
	})
}

type handoffDoor struct {
	name string
	ask  func(r *handoffRow) (int, []byte)
}

func handoffDoors() []handoffDoor {
	return []handoffDoor{
		{"the operator's route legion claims compact posts", func(r *handoffRow) (int, []byte) {
			return r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(r.token)+"/compact", nil, true)
		}},
		{"the controller's compact", func(r *handoffRow) (int, []byte) {
			return r.d.request(http.MethodPost, "/legion/v1/claims/compact",
				api.ClaimRequest{GrantID: r.controllerGrant(), Issue: r.issue, Role: string(claim.RoleArchitect)}, false)
		}},
	}
}

func (r *handoffRow) controllerGrant() string {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		r.t.Fatalf("the controller's secret = %d; body %s", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		r.t.Fatalf("decode %s: %v", body, err)
	}
	const session = "ses_controller"
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register the controller = %d; body %s", status, body)
	}
	var registration api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		r.t.Fatalf("decode %s: %v", body, err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: session, Secret: registration.Secret}, false)
	if status != http.StatusOK {
		r.t.Fatalf("the controller's grant = %d; body %s", status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil || granted.GrantID == "" {
		r.t.Fatalf("decode the controller's grant %s: %v", body, err)
	}
	return granted.GrantID
}

func (r *handoffRow) compact(door handoffDoor) api.CompactResponse {
	r.t.Helper()
	status, body := door.ask(r)
	if status != http.StatusOK {
		r.t.Fatalf("%s = %d, want 200; body %s", door.name, status, body)
	}
	var answer api.CompactResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		r.t.Fatalf("decode the compaction's answer %s: %v", body, err)
	}
	return answer
}

func (r *handoffRow) wantOneHandoff() {
	r.t.Helper()
	types, _, shortens := r.peer.seen()
	if slices.Contains(types, compactType) {
		r.t.Errorf("the daemon wrote a %q line on the worker stream; the lines it wrote are of types %q", compactType, types)
	}
	if len(shortens) != 1 {
		r.t.Fatalf("the daemon wrote %d requests that shorten a session, %q, want one handoff", len(shortens), shortens)
	}
	var asked struct {
		Type               string `json:"type"`
		ID                 string `json:"id"`
		CustomInstructions string `json:"customInstructions"`
	}
	if err := json.Unmarshal([]byte(shortens[0]), &asked); err != nil {
		r.t.Fatalf("decode %q: %v", shortens[0], err)
	}
	if asked.Type != handoffType || asked.ID == "" || !strings.HasPrefix(asked.CustomInstructions, "Write the summary as text.") {
		r.t.Fatalf("the daemon wrote %q, want {type: %q, id, customInstructions: the compaction's instructions}", shortens[0], handoffType)
	}
}

func (r *handoffRow) wantTheOwedTaskSentOnceAfter() {
	r.t.Helper()
	prompts := r.awaitPrompts("the owed task to be sent again after the compaction", 2)
	c := r.d.claim(r.token)
	if c.Session != r.session {
		r.t.Errorf("the claim is on session %q after the compaction, want the session it had, %q", c.Session, r.session)
	}
	if c.Pending == nil || prompts[1].DeliveryID != c.Pending.ID || !strings.Contains(prompts[1].Message, handoffRowTask) {
		r.t.Fatalf("the prompt after the compaction is %+v and the claim holds %+v, want the task it owes", prompts[1], c.Pending)
	}
	time.Sleep(handoffQuiet)
	if _, prompts, _ := r.peer.seen(); len(prompts) != 2 {
		r.t.Fatalf("the claim was prompted %d times, %+v, want twice: the first send and the one after the compaction", len(prompts), prompts)
	}
}

const handoffQuiet = time.Second

// Each door shortens the claim's session with a handoff carrying the compaction's instructions
// and writes no `compact`: the claim keeps its session, the answer says it was shortened, and the
// task it owes goes to it once, after the handoff (dispatch://INFRA-5798 R1).
func TestEachDoorShortensAClaimsSessionWithAHandoffAndSendsTheOwedTaskOnce(t *testing.T) {
	t.Parallel()
	for _, door := range handoffDoors() {
		t.Run(door.name, func(t *testing.T) {
			t.Parallel()
			r := newHandoffRow(t, func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`{}`)}
			})
			r.owesItsTaskOnTheLadder()

			answer := r.compact(door)

			if !answer.Compacted || answer.Reason != "" {
				t.Errorf("the compaction answered %+v, want the session shortened with no reason", answer)
			}
			r.wantOneHandoff()
			r.wantTheOwedTaskSentOnceAfter()
		})
	}
}

// A task whose prompt Oh My Pi has accepted when the handoff is asked for, and whose turn is still
// to run, is sent once. The handoff aborts no turn: the pinned Oh My Pi refuses a handoff while a
// turn runs (handoffRefusedInATurn), and the turn that prompt started is the task's, so its start
// confirms the task and its result settles it. Taken back and sent again, as the daemon did around
// a `compact`, which aborts the turn, the task would reach the agent twice.
func TestATaskWhosePromptIsAcceptedWhenTheHandoffIsAskedForIsSentOnce(t *testing.T) {
	t.Parallel()
	for _, door := range handoffDoors() {
		t.Run(door.name, func(t *testing.T) {
			t.Parallel()
			r := newHandoffRow(t, func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: false, Error: handoffRefusedInATurn}
			})
			testwait.Eventually(t, "the first prompt to be accepted", func() bool {
				p := r.d.claim(r.token).Pending
				return p != nil && p.ID == r.first.DeliveryID && p.DeliveredAt != nil && p.ConfirmedAt == nil
			})

			answer := r.compact(door)

			if answer.Compacted || answer.Reason != handoffRefusedInATurn {
				t.Errorf("the compaction answered %+v, want it not shortened because %q", answer, handoffRefusedInATurn)
			}
			time.Sleep(handoffQuiet)
			if _, prompts, _ := r.peer.seen(); len(prompts) != 1 {
				t.Errorf("the task was prompted %d times, %+v, want once: the handoff aborts no turn, and the turn of its first prompt still runs", len(prompts), prompts)
			}
			r.wantOneHandoff()

			r.peer.send(shimwire.AgentStart{})
			r.peer.send(shimwire.AgentEnd{})
			r.peer.send(shimwire.PromptResult{ID: r.first.ID, AgentInvoked: true})
			testwait.Eventually(t, "the turn of the first prompt to settle the task", func() bool {
				c := r.d.claim(r.token)
				return claimHeldIn(c, supervise.StateIdle, nil) && c.Pending == nil
			})
			if _, prompts, _ := r.peer.seen(); len(prompts) != 1 {
				t.Fatalf("the task was prompted %d times, %+v, want once", len(prompts), prompts)
			}
		})
	}
}

// The answer of a compaction says whether the session was shortened and, when it was not, why
// (dispatch://INFRA-5798 R2): Oh My Pi's own words for a handoff it refused, and the daemon's for
// a handoff it answered with success and no handoff (`data: null`), which committed nothing. A
// success that carries the handoff's result object is a session shortened, with a saved path or
// without one: the pinned Oh My Pi saves the document to a file only for a handoff it starts
// itself, so a handoff the daemon asks for is answered `data: {}`. A success whose data is no
// object — a boolean, an array — is an answer the daemon cannot read, so it claims no change of
// the session. In every row the claim is back and the task it owes goes to it once.
func TestTheAnswerOfAHandoffSaysWhetherTheSessionWasShortened(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(id string) shimwire.Response
		want   api.CompactResponse
	}{
		{
			name: "refused with a reason",
			answer: func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: false, Error: "Nothing to hand off (already compacted)"}
			},
			want: api.CompactResponse{Compacted: false, Reason: "Nothing to hand off (already compacted)"},
		},
		{
			name: "success with data null",
			answer: func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`null`)}
			},
			want: api.CompactResponse{Compacted: false, Reason: "Oh My Pi made no handoff document. The session did not change."},
		},
		{
			name: "success with a saved path",
			answer: func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`{"savedPath":"/sessions/handoff.md"}`)}
			},
			want: api.CompactResponse{Compacted: true},
		},
		{
			name: "success with no saved path",
			answer: func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`{}`)}
			},
			want: api.CompactResponse{Compacted: true},
		},
		{
			name: "success with an object whose savedPath is no string",
			answer: func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`{"savedPath":3}`)}
			},
			want: api.CompactResponse{Compacted: true},
		},
		{
			name: "success with data true",
			answer: func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`true`)}
			},
			want: api.CompactResponse{Compacted: false, Reason: unreadHandoffReason},
		},
		{
			name: "success with an array",
			answer: func(id string) shimwire.Response {
				return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`[]`)}
			},
			want: api.CompactResponse{Compacted: false, Reason: unreadHandoffReason},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHandoffRow(t, tc.answer)
			r.owesItsTaskOnTheLadder()

			answer := r.compact(handoffDoors()[0])

			if answer != tc.want {
				t.Errorf("the compaction answered %+v, want %+v", answer, tc.want)
			}
			r.wantOneHandoff()
			r.wantTheOwedTaskSentOnceAfter()
			if c := r.d.claim(r.token); !claimHeldIn(c, supervise.StateIdle, nil) {
				t.Errorf("the claim is served %s (inTurn %t) after the compaction, want it back idle", c.State, c.InTurn)
			}
		})
	}
}

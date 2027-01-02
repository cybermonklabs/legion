package acpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
)

// The errors this package names. ErrNotOffered, ErrNoSession, ErrBusy and ErrNoSteering wrap the
// agent's *acp.RequestError where one caused them. The others come from an answer that is no
// error, or from no answer at all.
//
// Where the caller's own ctx ended as well, context.Canceled or context.DeadlineExceeded is joined
// to the error, so both read with errors.Is. The agent's answer is the reason: a Load that is
// both ErrNoSession and context.Canceled was refused, and sending it again changes nothing. Read
// the named error first, and the cancellation only where there is none.
var (
	// ErrLost answers a call where the connection ended before the agent answered. Whether the
	// agent acted on the call is unknown: a message that was sent may be in the conversation. An
	// answer that comes at the moment of the end can be lost with it, and reads as this too. It
	// wraps what Conn.Err says, and Conn.Done is closed when a caller reads it.
	ErrLost = errors.New("acpclient: the connection ended before the agent answered")
	// ErrNotSent answers a call whose ctx had ended before it began. The agent got nothing of it.
	// It is joined with context.Canceled or context.DeadlineExceeded. Those without ErrNotSent
	// mean that the call was under way, and what the agent did with it is unknown.
	ErrNotSent = errors.New("acpclient: nothing was sent, because the context had ended")
	// ErrNotOffered answers Load where the agent's initialize answer does not offer
	// that method. Nothing is sent.
	ErrNotOffered = errors.New("acpclient: the agent does not offer this method")
	// ErrNoSession answers Load where the agent does not hold the session.
	ErrNoSession = errors.New("acpclient: the agent does not hold this session")
	// ErrBusy answers Prompt where the agent refused it because a turn runs.
	ErrBusy = errors.New("acpclient: a turn is running")
	// ErrIdle answers Steer where no turn runs. The agent consumed nothing, so the caller can
	// send the same blocks with Prompt.
	ErrIdle = errors.New("acpclient: no turn is running")
	// ErrHeld answers Steer where the message may not start a turn either, as after a person's stop. The
	// agent consumed nothing. Offer the message again when a turn begins or ends.
	ErrHeld = errors.New("acpclient: the agent does not take the message now")
	// ErrNeverTaken answers Prompt and Steer where Legion's launcher refuses the message for good: a
	// person took it back, it would put the agent into plan mode, or it is a message of a role that the
	// session does not hold under the same claim any more. A repeat gets the same answer.
	ErrNeverTaken = errors.New("acpclient: the message never goes into the conversation")
	// ErrNoSteering answers Steer where the agent does not offer _session/steering.
	ErrNoSteering = errors.New("acpclient: the agent does not offer steering")

	// The three other answers a Steer can get. Each one is a different thing for the caller to
	// do, so each has a name: a caller never reads them out of an error's words.
	//
	// ErrSteerRefused answers Steer where the agent says it did not take the message. Nothing
	// went into the conversation, so sending the same blocks again is safe. codex-acp 2.18.0
	// answers "failed" (src/AcpExtensions.ts).
	ErrSteerRefused = errors.New("acpclient: the agent did not take the steered message")
	// ErrSteerStartedTurn answers Steer where the agent put the message in a turn of its own
	// rather than the running one, having been asked for promptRequired. The message is in the
	// conversation: sending it again sends it twice.
	ErrSteerStartedTurn = errors.New("acpclient: the agent started a turn of its own for the steered message")
	// ErrSteerUnknown answers Steer where the agent's outcome is one this package does not know,
	// so whether the message went into the conversation is unknown. A caller that sends it again
	// may send it twice, and one that does not may lose it.
	ErrSteerUnknown = errors.New("acpclient: the agent answered the steer with an outcome this package does not know")
)

// outcomeFailed is the steering outcome codex-acp 2.18.0 adds to the convention's three
// (src/AcpExtensions.ts): the agent did not take the message.
const outcomeFailed = "failed"

// errConnEnded is Err's answer when the connection ended with no cause of its own.
var errConnEnded = errors.New("acpclient: the agent's connection ended")

// The JSON-RPC codes this package reads. ACP version 1 adds no code of its own for a turn that
// runs, so a busy refusal is read from Data by reasonOf; it does state one for a resource an
// agent does not hold.
const (
	// codeMethodNotFound answers a method the agent does not serve. The Go SDK sends it with the
	// message "Method not found" (acp-go-sdk errors.go, NewMethodNotFound); the TypeScript agents
	// send the same code with a message of their own, as pi-acp 0.0.36 did for session/resume.
	codeMethodNotFound = -32601
	// codeResourceNotFound answers a session the agent does not hold: claude-agent-acp v0.120.1
	// (src/v1/acp-agent.ts, RequestError.sessionNotFound), codex-acp v2.18.0
	// (src/CodexThreadErrors.ts, RESOURCE_NOT_FOUND_CODE) and Legion's harness (gateway/errors.go)
	// answer it. Oh My Pi 18.18.6 answered it to a session/prompt, and -32603 to a session/resume
	// it could not serve, which stays an ordinary error here. The agents' Data differs, so the
	// code is read and the Data is not.
	codeResourceNotFound = -32002
)

// The reasons agents state in a refusal's Data. ACP version 1 has no field for a refusal's
// reason, so each agent states it under a key of its own (reasonKeys).
//
//   - reasonBusy: Oh My Pi 18.18.6 answered a session/prompt sent during a turn with -32003 and
//     {"reason":"session_busy","hint":"steer|followUp|wait"}; automatalabs pi-acp 0.9.4 answers
//     -32602 with {"errorKind":"session_busy"} (dist/errors.js). Codex's adapter never refuses
//     such a prompt: it holds it and runs it as a turn of its own afterwards. Claude Code's takes
//     it too, and the first prompt then loses its own reply. So ErrBusy does not arise on either,
//     and a caller puts a message into a running turn with Steer, never with a second Prompt.
//   - reasonUnknownSession: automatalabs pi-acp 0.9.4 answers -32602 with
//     {"errorKind":"unknown_session"} for a session it does not hold (dist/errors.js).
//   - reasonTakenBack: Legion's launcher answers -32600 with {"reason":"taken_back"} for a message
//     that a person took back. Its other reasons for a message that never goes in are
//     legionacp.ReasonPlanMode, legionacp.ReasonProgramDied and legionacp.ReasonRoleMoved, with the same code.
const (
	reasonBusy           = "session_busy"
	reasonTakenBack      = "taken_back"
	reasonUnknownSession = "unknown_session"
)

// reasonKeys are the keys under which an agent is seen to state a refusal's reason in Data: the
// two cited above. A shape with another key is read by its JSON-RPC code or not at all, rather
// than by a key no agent is known to send.
var reasonKeys = [...]string{"reason", "errorKind"}

// requestError reads the agent's answer out of err, where the agent answered one.
func requestError(err error) (*acp.RequestError, bool) {
	var re *acp.RequestError
	if errors.As(err, &re) && re != nil {
		return re, true
	}
	return nil, false
}

// reasonOf is the reason an agent stated in its refusal, and whether it stated one. The reason is
// the value of the first key of reasonKeys that Data holds as a JSON string; a message is never
// read, because words are not a contract (dispatch://INFRA-3538).
func reasonOf(re *acp.RequestError) (string, bool) {
	if re == nil || len(re.Data) == 0 {
		return "", false
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(re.Data, &data); err != nil {
		return "", false
	}
	for _, key := range reasonKeys {
		raw, ok := data[key]
		if !ok {
			continue
		}
		var reason string
		if err := json.Unmarshal(raw, &reason); err != nil {
			continue
		}
		return reason, true
	}
	return "", false
}

// hasReason reports whether err is an agent's answer that states want.
func hasReason(err error, want string) bool { return Reason(err) == want }

// Reason is the reason that the other side's refusal gives in its data, and empty where it gives none.
func Reason(err error) string {
	re, ok := requestError(err)
	if !ok {
		return ""
	}
	reason, _ := reasonOf(re)
	return reason
}

// isMethodNotFound reports whether err is the agent's answer for a method it does not serve.
func isMethodNotFound(err error) bool {
	re, ok := requestError(err)
	return ok && re.Code == codeMethodNotFound
}

// named wraps err in name, keeping the agent's answer readable with errors.As.
func named(name, err error) error {
	if err == nil {
		return name
	}
	return fmt.Errorf("%w: %w", name, err)
}

// request runs send, one request of the SDK, and returns with its answer or when ctx ends. The SDK
// writes the request before it looks at ctx, so where the agent has stopped reading its input,
// send itself returns only when the connection ends.
func request[T any](ctx context.Context, c *Conn, send func(context.Context) (T, error)) (T, error) {
	if ctx.Err() != nil {
		var none T
		return none, stopped(ctx, ErrNotSent)
	}
	// The SDK answers a stopped request with the cause of its ctx. That can be an agent's answer to
	// another call, which would then read as the answer to this one, so the SDK gets no cause.
	sending, end := context.WithCancel(context.WithoutCancel(ctx))
	unlink := context.AfterFunc(ctx, end)
	replied := make(chan reply[T], 1)
	go func() {
		defer end()
		defer unlink()
		value, err := send(sending)
		replied <- reply[T]{value, err}
	}()
	r, ok := first(ctx, replied)
	if !ok {
		return r.value, stopped(ctx, nil)
	}
	return r.value, c.answer(ctx, r.err)
}

// reply is what a request of the SDK came back with.
type reply[T any] struct {
	value T
	err   error
}

// first waits for the reply, and is false where ctx ends before it. Where both are there, the reply
// is worth more than the stop.
func first[T any](ctx context.Context, replied <-chan reply[T]) (reply[T], bool) {
	select {
	case r := <-replied:
		return r, true
	case <-ctx.Done():
	}
	select {
	case r := <-replied:
		return r, true
	default:
		return reply[T]{}, false
	}
}

// answer is err as the caller of a request reads it. The SDK makes a *acp.RequestError of its own
// where the agent never answered: the caller's ctx ended, a write failed or the connection ended.
// None of those stays one here. What still can be one without the agent is a request that does not
// encode, and an answer that does not decode.
func (c *Conn) answer(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if madeBySDK(err) {
		switch {
		case c.lost():
			err = fmt.Errorf("%w: %w", ErrLost, c.Err())
		case ctx.Err() != nil:
			err = nil
		}
	}
	return stopped(ctx, err)
}

// lost reports whether the connection has ended. Where it has, Done is closed and Err says why
// before lost returns: the SDK lets go of a waiting call at the same moment as it wakes the
// goroutine that watches for the end, so the call can come first.
func (c *Conn) lost() bool {
	select {
	case <-c.csc.Done():
	default:
		if c.Err() == nil {
			return false
		}
	}
	c.end(nil)
	return true
}

// stopped joins to err that ctx ended, where it has. The caller's own cause is there in words only.
// It can be the error of another call, as errgroup makes it, and errors.Is and errors.As would then
// find that call's answer in this one. A caller that wants it reads context.Cause.
func stopped(ctx context.Context, err error) error {
	reason := ctx.Err()
	if reason == nil {
		return err
	}
	if cause := context.Cause(ctx); cause != reason {
		reason = fmt.Errorf("%w (%v)", reason, cause)
	}
	return errors.Join(err, reason)
}

// madeBySDK reports whether err has the shape of the errors that acp-go-sdk v0.20.0 makes for a
// request that the agent did not answer (connection.go, SendRequest and waitForResponse; errors.go,
// toReqErr): -32800, or -32603 whose data has "error" and nothing else. An agent can answer the
// same, so answer reads it only where the connection or the caller's ctx has ended.
func madeBySDK(err error) bool {
	re, ok := requestError(err)
	if !ok {
		return false
	}
	if re.Code == codeRequestCancelled {
		return true
	}
	var data map[string]json.RawMessage
	if re.Code != codeInternalError || json.Unmarshal(re.Data, &data) != nil {
		return false
	}
	_, has := data["error"]
	return has && len(data) == 1
}

const (
	codeRequestCancelled = -32800
	codeInternalError    = -32603
)

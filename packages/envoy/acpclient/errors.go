package acpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
)

// The errors this package names. Each one that an agent's answer caused wraps that answer's
// *acp.RequestError, so errors.As reads the agent's own code, message and Data from it.
//
// Where the caller's own ctx ended as well, its cause is joined to the answer, so both read with
// errors.Is. The agent's answer is the reason: a Resume that is both ErrNoSession and
// context.Canceled was refused, and sending it again changes nothing. Read the named error
// first, and the cancellation only where there is none.
var (
	// ErrBacklog ends the connection when the agent sends updates faster than Handler.Update
	// takes them and the queue of backlogSize fills. No update is dropped without it.
	ErrBacklog = errors.New("acpclient: the agent sent updates faster than the handler took them")
	// ErrNotOffered answers Resume or Load where the agent's initialize answer does not offer
	// that method. Nothing is sent.
	ErrNotOffered = errors.New("acpclient: the agent does not offer this method")
	// ErrNoSession answers Resume or Load where the agent does not hold the session.
	ErrNoSession = errors.New("acpclient: the agent does not hold this session")
	// ErrBusy answers Prompt where the agent refused it because a turn runs.
	ErrBusy = errors.New("acpclient: a turn is running")
	// ErrIdle answers Steer where no turn runs. The agent consumed nothing, so the caller can
	// send the same blocks with Prompt.
	ErrIdle = errors.New("acpclient: no turn is running")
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
const (
	reasonBusy           = "session_busy"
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
func hasReason(err error, want string) bool {
	re, ok := requestError(err)
	if !ok {
		return false
	}
	reason, ok := reasonOf(re)
	return ok && reason == want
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

// asked keeps a caller's own cancellation readable. The SDK answers a request whose ctx ended
// with a *acp.RequestError of its own making (-32800, or -32603 where the peer went first), so
// errors.Is(err, context.Canceled) would be false for a call the caller itself stopped. Where
// ctx has ended, its cause joins the agent's answer, and both read.
func asked(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if cause := context.Cause(ctx); cause != nil {
		return errors.Join(cause, err)
	}
	return err
}

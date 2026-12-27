package acpclient

import (
	"encoding/json"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
)

// The errors this package names. Each one that an agent's answer caused wraps that answer's
// *acp.RequestError, so errors.As reads the agent's own code, message and Data from it.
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
)

// errConnEnded is Err's answer when the connection ended with no cause of its own.
var errConnEnded = errors.New("acpclient: the agent's connection ended")

// The JSON-RPC codes this package reads. ACP version 1 adds no code of its own for a turn that
// runs, so a busy refusal is read from Data by reasonOf; it does state one for a resource an
// agent does not hold.
const (
	// codeMethodNotFound answers a method the agent does not serve. The Go SDK sends
	// {"code":-32601,"message":"Method not found","data":{"method":"x/y"}} (acp-go-sdk errors.go,
	// NewMethodNotFound); the TypeScript agents send the same code with a message of their own,
	// as pi-acp 0.0.36 did for session/resume
	// (/work/omp-pi-acp.B8KBwi/exp/runs/pi-base/log.jsonl:167).
	codeMethodNotFound = -32601
	// codeResourceNotFound answers a session the agent does not hold. It is what
	// claude-agent-acp v0.120.1 (src/v1/acp-agent.ts, RequestError.sessionNotFound), codex-acp
	// v2.18.0 (src/CodexThreadErrors.ts, RESOURCE_NOT_FOUND_CODE) and Oh My Pi's ACP mode
	// (/work/omp-pi-acp.B8KBwi/exp/runs/acp-resume/log.jsonl:72) all answer. Their Data differs:
	// sessionId in the first two, uri in the third, so the code is read and the Data is not.
	codeResourceNotFound = -32002
)

// The reasons agents state in a refusal's Data. ACP version 1 has no field for a refusal's
// reason, so each agent states it under a key of its own, and this package reads every key that
// an agent is seen to use (see reasonOf). The values are shared across the agents:
//
//   - reasonBusy: Oh My Pi's ACP mode answers a session/prompt sent during a turn with
//     {"code":-32003,...,"data":{"reason":"session_busy","hint":"steer|followUp|wait"}}
//     (/work/omp-pi-acp.B8KBwi/exp/runs/acp-idle/log.jsonl:90, a recorded run of 2026-12-27);
//     pi-acp answers JSON-RPC -32602 with {"errorKind":"session_busy"}
//     (automatalabs-pi-acp 0.9.4, dist/errors.js, adapterError and INVALID_KINDS); Legion's own
//     worker stream carries it as shimwire.CodeSessionBusy. Claude Code's and Codex's adapters
//     never refuse a prompt for a running turn: they steer it into that turn, so ErrBusy does not
//     arise there.
//   - reasonUnknownSession: pi-acp answers JSON-RPC -32602 with {"errorKind":"unknown_session"}
//     for a session id it does not hold (dist/errors.js, LABELS and INVALID_KINDS), where the
//     others answer codeResourceNotFound.
const (
	reasonBusy           = "session_busy"
	reasonUnknownSession = "unknown_session"
)

// reasonKeys are the keys under which an agent states a refusal's reason in Data.
var reasonKeys = [...]string{"reason", "errorKind", "code"}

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

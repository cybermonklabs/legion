package agentwire

import (
	"encoding/hex"
	"errors"
	"strings"
)

// SocketSetting names the environment setting that carries the path of the server's socket to the
// agent process. It is the only address the agent is given.
const SocketSetting = "DISPATCH_AGENT_SOCKET"

// Subcommand is the argument the server starts its agent process with.
const Subcommand = "agent"

// StartLine is the one line the server writes to the agent's standard input: the hex of the
// secret the agent sends with each call. The server keeps the pipe open for the agent's life, so
// the agent exits when its end reads the end of the file.
func StartLine(secret []byte) string {
	return hex.EncodeToString(secret) + "\n"
}

// ReadStartLine reads the secret out of the line the server wrote.
func ReadStartLine(line string) ([]byte, error) {
	secret, err := hex.DecodeString(strings.TrimSpace(line))
	if err != nil {
		return nil, errors.New("the start line is no hex secret")
	}
	if len(secret) != SecretSize {
		return nil, errors.New("the start line carries no secret of the right size")
	}
	return secret, nil
}

// Package agentrun runs one agent program over ACP, the protocol between a client and an agent
// program. One turn is one prompt and its answer.
//
// The runner is the program's client. It opens the agent's conversation, starts and stops its turns,
// answers the Envoy plugin and the dispatch command on one Unix socket (package launcherwire), and
// tells the daemon how each turn ended. The launcher, the program, the daemon and the network can
// each end at any moment. What must survive that is in the agent's journal and in the directory of
// its saved requests, and the runner saves it there before it acts on it.
//
// The runner knows no pod, no pane and no connection to the daemon: the caller brings a Host and a
// Daemon. What differs between agent programs is in one Program each, such as package claudecode.
package agentrun

import (
	"context"
	"errors"
)

// Run runs the agent until ctx or the program ends, and returns when no process of the program is
// left. It returns nil after the end of ctx, which is the order to end the agent. It returns
// ErrProgramEnded when the program ended by itself, and does not start it again. Each other error is
// from before the first call of Daemon.Changed: the agent did not start.
//
// The socket listens before the program starts, and answers not-open until the conversation is open.
func Run(ctx context.Context, settings Settings, program Program, host Host, daemon Daemon) error {
	return errors.New("not built yet")
}

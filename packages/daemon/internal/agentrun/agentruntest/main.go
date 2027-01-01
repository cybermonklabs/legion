package agentruntest

import (
	"io"
	"os"
	"strings"
)

// The words in a prompt that change what the agent of Main does. Without one, it answers OK. With
// Hold, its turn runs until the client cancels it. With Exit, the program ends in the middle of the
// turn, after the conversation shows the prompt.
const (
	Hold = "HOLD"
	Exit = "EXIT"
)

// UnchangedVariable makes the agent of Main one whose adapter keeps no ID of a message, when it is not empty.
const UnchangedVariable = "AGENTRUNTEST_UNCHANGED"

// Main is the agent as a program of its own: it serves the standard input and output, keeps its
// conversations under CLAUDE_CONFIG_DIR, and does not return. A test binary calls it when it was
// started as the agent.
func Main() {
	agent := &Agent{
		ConfigDir: os.Getenv("CLAUDE_CONFIG_DIR"),
		Unchanged: os.Getenv(UnchangedVariable) != "",
		Play: func(turn *Turn) Outcome {
			switch {
			case strings.Contains(turn.Text(), Hold):
				turn.Show()
				return turn.Hold()
			case strings.Contains(turn.Text(), Exit):
				turn.Show()
				os.Exit(1)
			}
			return turn.Reply("OK")
		},
	}
	if err := agent.Serve(struct {
		io.Reader
		io.Writer
	}{os.Stdin, os.Stdout}); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	os.Exit(0)
}

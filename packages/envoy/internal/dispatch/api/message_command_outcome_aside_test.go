package api

import (
	"fmt"
	"net/http"
	"testing"
)

// A person's / or ! line sent as an Aside runs as a command on both hosts: measured at
// 32d2d9d4 on the local stack, an Aside `/effort low` replied "Thinking set to low." on Oh My Pi
// and "The session's thinking level is now low." on Claude Code, and an Aside `!printf` ran its
// shell on Oh My Pi. R1 covers an Aside as well as a Send
// (dispatch://LINUX-2503/comment/80e8f3a4-312d-45d4-8f1a-d2272fcd70a9): the accepting session
// states the outcome with its reply, Dispatch stores it, and the answers list marks the line as
// a command with that outcome, or not_known when the session took it with no outcome (such as a
// `!` Aside on Claude Code).
func TestAnAcceptedAsideCommandRecordsItsOutcomeAndIsListedAsACommand(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := newCommandReplyFixture(t, version)
			run := f.send("/effort low", "aside", true)
			f.body(run.ID, "Thinking set to low.", "ran", false, http.StatusCreated)
			shell := f.send("!printf hi", "aside", true)
			f.body(shell.ID, "!printf hi\n\n```\nhi\n```", "ran", false, http.StatusCreated)
			refused := f.send("/new", "aside", true)
			f.body(refused.ID, "/new runs only in the session's own terminal; nothing was sent.", "refused", false, http.StatusCreated)
			claudeShell := f.send("!printf cc", "aside", true)

			items := f.answers()
			requireCommandAnswer(t, items, run, "ran")
			requireCommandAnswer(t, items, shell, "ran")
			requireCommandAnswer(t, items, refused, "refused")
			requireCommandAnswer(t, items, claudeShell, "not_known")
		})
	}
}

package api

import (
	"fmt"
	"net/http"
	"testing"
)

// claudeTokenlessRefusal is the reply Claude Code's session stores, at 32d2d9d4 and at main, for a
// Send that starts with "/" and names no command: its router takes every body that starts with
// "/" as a command and never hands it to the model (`prepare` and `runTyped` in
// packages/claude-envoy/src/user-turn-router.ts). Measured on the local stack with Claude Code
// 2.1.310 for "/ T2503-TOKENLESS-CC: reply with the single word banana." and for "/".
const claudeTokenlessRefusal = "This message was not run: the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command's name without the slash)"

// R1 covers every / or ! line a person sends, including a / line with no command name
// (dispatch://LINUX-2503/comment/bf68abac-1347-454d-ae39-5be9d15edc04). Claude Code refuses it as
// a command and states refused with its reply; Oh My Pi 18.18.6 takes it as a user turn with no
// outcome, so the list marks it not_known. At 32d2d9d4 the reply route rejects command_outcome on
// these Sends with 403 REPLY_FORBIDDEN and the list prints all of them as plain direct messages.
func TestATokenlessSlashSendIsListedAsACommand(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := newCommandReplyFixture(t, version)
			words := f.send("/ please reply with the single word banana.", "steer", true)
			f.body(words.ID, claudeTokenlessRefusal, "refused", false, http.StatusCreated)
			bare := f.send("/", "steer", true)
			f.body(bare.ID, claudeTokenlessRefusal, "refused", false, http.StatusCreated)
			prompt := f.send("/ please reply with the single word cherry.", "steer", true)

			items := f.answers()
			requireCommandAnswer(t, items, words, "refused")
			requireCommandAnswer(t, items, bare, "refused")
			requireCommandAnswer(t, items, prompt, "not_known")
		})
	}
}

package claim

import (
	"regexp"
	"strings"
)

// CommandWords gives text as an agent that gets its tasks by command reads it. Where text names an operation of the
// legion tool, it names the command that does the same, or what the agent does where no command does it. Text for
// an agent of the legion tool never passes through it, so that agent keeps its words.
func CommandWords(text string) string {
	for _, w := range commandWords {
		text = w.tool.ReplaceAllString(text, w.command)
	}
	return text
}

type commandWord struct {
	tool    *regexp.Regexp
	command string
}

func same(tool, command string) commandWord {
	return commandWord{tool: regexp.MustCompile(regexp.QuoteMeta(tool)), command: strings.ReplaceAll(command, "$", "$$")}
}

func matching(tool, command string) commandWord {
	return commandWord{tool: regexp.MustCompile(tool), command: command}
}

const acceptanceReport = "report the acceptance of ${1} as the end of its task's text says"

var commandWords = []commandWord{
	same("; withdraw it with withdraw_defect where it is no defect.",
		"; no command withdraws it, so where it is no defect, put that to a person with `dispatch ask`."),
	same(" (read the evidence, then sign_off or request_backward_move)",
		" (read the evidence, then report each acceptance task as the end of its text says)"),
	same("Record each passing check that you decide before `sign_off`.",
		"Record each passing check that you decide before you report `pass`."),
	matching("If a (requirement|statement) is unmet, use `request_backward_move`\\.",
		"If a ${1} is unmet, report `fail` and name the input tasks that need repair in `failed_tasks`."),
	matching("sign (\\S+) off with `sign_off`; its task has no step before the acceptance to move it back to",
		acceptanceReport+"; its task has no step before the acceptance to move it back to"),
	matching("sign (\\S+) off with `sign_off`, or call `request_backward_move` to move it back to [^.]*?(, with a reason|\\.)",
		acceptanceReport+": `pass`, or `fail` with the input tasks that need repair in `failed_tasks`${2}"),
	same("if your work is stale, call `request_backward_move` with a reason",
		"if your work is stale, tell the architect's role with Envoy, with a reason"),
	same("request_backward_move and sign_off on it are refused", "a move back and an acceptance of it are refused"),
	same("It waits on your sign_off,", "It waits on your acceptance,"),
	same("with sign_off, not handoff_complete; this completion changed nothing",
		"in its acceptance task, not in this report; this report changed nothing"),
	same("It stands in no phase that sign_off acts on, so this sign_off changed nothing",
		"It stands in no phase that an acceptance acts on, so this report changed nothing"),
	same("the place with request_backward_move and returnTo, sent by", "the place it returns to, sent by"),
	same("call the same handoff_complete in that task's turn", "send the same report in that task's turn"),
	matching(" Report an unmet (requirement|statement) as a defect with the legion tool's report_defect to start this issue's next change\\.",
		" Send an unmet ${1}, with the affected task and revision, to the architect's role with Envoy."),
	same(" Report the retro with the legion tool's handoff_complete, with plan_rating and plan_reason, and no verdict.",
		" No Dispatch task holds this retro, so do not send it with `dispatch report`: send your rating of the plan and its reason to the architect's role with Envoy, then end your turn."),
	same(" In `handoff_complete`, give `report` as JSON text with `head` set to the commit you checked.",
		" In your report, give the commit you checked as `commit`."),
	same("refresh the issue with `read_record`.", "refresh the issue with `dispatch read --issue`."),
	same("call `handoff_complete` at most once per step", "report as the end of the task's text says at most once per task"),
	same("If blocked, call `declare_wait` once and end the turn.", "If blocked, end the turn and wait as your role's prompt says."),
	same("Then call `handoff_complete` with your `review` handoff as `report`, its `head` ",
		"Then report as the end of your task's text says, its `commit` "),
	same("(`read_state`, or `legion claims list`)", "(`legion controller state`)"),
	same("`read_state` (`legion claims list`)", "`legion controller state`"),
	same("fresh_session (`legion claims retry --fresh-session`)", "`legion controller new-conversation`"),
	same("the `fresh_session` of the controller's `legion` tool, or the operator's", "`legion controller new-conversation`, or the operator's"),
	same("the `stop` of the controller's `legion` tool", "`legion controller stop`"),
	same("the controller's resume operation of its legion tool, which names no issue, its command legion controller resume,",
		"the controller's command legion controller resume,"),
	same("(register_plan)", "(`dispatch plan register`)"),
}

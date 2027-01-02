package agentrun

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type call struct {
	id     acp.ToolCallId
	title  string
	closed bool
	owed   bool
	since  time.Time
	facts  ToolCall
}

type calls []call

func (c *calls) read(update acpclient.Update, turns bool, facts ToolCall) (ended bool) {
	if update.Typed == nil {
		return false
	}
	switch kind := update.Typed.Update; {
	case kind.UserMessageChunk != nil && turns:
		*c = slices.DeleteFunc(*c, func(known call) bool { return !known.owed })
	case kind.ToolCall != nil:
		i := slices.IndexFunc(*c, func(known call) bool { return known.id == kind.ToolCall.ToolCallId })
		begun := call{id: kind.ToolCall.ToolCallId, since: time.Now()}
		switch {
		case i < 0 || begun.id == "":
			i = len(*c)
			*c = append(*c, begun)
		case (*c)[i].closed:
			(*c)[i] = begun
		}
		(*c)[i].title, (*c)[i].closed = kind.ToolCall.Title, closes(kind.ToolCall.Status)
		(*c)[i].facts.add(facts)
	case kind.ToolCallUpdate != nil:
		i := slices.IndexFunc(*c, func(known call) bool { return known.id == kind.ToolCallUpdate.ToolCallId })
		if i < 0 {
			return false
		}
		(*c)[i].facts.add(facts)
		counted := (*c)[i].counts()
		if title, set := kind.ToolCallUpdate.Title.Value(); set && title != "" {
			(*c)[i].title = title
		}
		if status, set := kind.ToolCallUpdate.Status.Value(); set && closes(status) {
			(*c)[i].closed = true
		}
		return counted && !(*c)[i].counts()
	}
	return false
}

func (c *calls) hear(said HiddenCall) (ended bool) {
	i := slices.IndexFunc(*c, func(known call) bool { return string(known.id) == said.ID })
	begun := call{id: acp.ToolCallId(said.ID), title: said.Title, since: time.Now(), facts: ToolCall{Name: said.Name, Waits: true}}
	switch {
	case said.Over && i >= 0:
		ended = (*c)[i].counts()
		(*c)[i].closed = true
	case said.Over:
	case i < 0:
		*c = append(*c, begun)
	case (*c)[i].closed:
		(*c)[i] = begun
	default:
		(*c)[i].facts.Waits = true
	}
	return ended
}

func closes(status acp.ToolCallStatus) bool {
	return status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed
}

func owedCalls(open []journal.Call) (owed calls) {
	for _, known := range open {
		owed = append(owed, call{id: acp.ToolCallId(known.ID), title: known.Title, owed: true})
	}
	return owed
}

func (c *calls) add(open []journal.Call) {
	for _, known := range owedCalls(open) {
		if !slices.ContainsFunc(*c, func(other call) bool { return other.id == known.id }) {
			*c = append(*c, known)
		}
	}
}

func (c calls) open() []journal.Call {
	var open []journal.Call
	for _, known := range c {
		if !known.closed {
			open = append(open, journal.Call{ID: string(known.id), Title: known.title})
		}
	}
	return open
}

func interruptedPrompt(calls []journal.Call, hasTask bool) []acp.ContentBlock {
	text := "A turn of yours was interrupted: the program that runs you ended in the middle of it. Nobody stopped that turn on purpose."
	if len(calls) == 0 {
		text += "\n\nThis conversation shows no tool call of that turn without an answer."
	} else {
		text += "\n\nThe saved records show no answer for these tool calls, so they can have had their effect or not:\n"
		for _, call := range calls {
			text += "\n- `" + strings.ReplaceAll(call.Title, "\n", " ") + "`"
		}
		text += "\n\nCheck what each of them did, and run it again where that is needed."
	}
	text += " A call from right before the end can be missing here. So before you repeat something that has an effect, for example a message that you send, check whether it was done."
	return []acp.ContentBlock{acp.TextBlock(text + goOn(hasTask))}
}

const anew = "\n\nYou were started anew. So first run `dispatch task start` again, also when the text of your task is already in this conversation: without that, a report of yours is refused."

func cancelledMessage(cancelled journal.Cancelled) []acp.ContentBlock {
	overdue := cancelled.Overdue
	since := overdue.Since.UTC().Format(time.RFC3339)
	what := fmt.Sprintf("a call of the model, which began at %s, did not end within %s.", since, overdue.Limit)
	if overdue.ID != journal.ModelCall {
		what = fmt.Sprintf("the tool call `%s` (%s), which began at %s, did not end within %s.",
			strings.ReplaceAll(cmp.Or(overdue.Title, overdue.Name), "\n", " "), overdue.Name, since, overdue.Limit)
	}
	text := "A turn of yours was cancelled, because one call in it did not end: " + what + " Nobody stopped your work on purpose."
	if overdue.ID != journal.ModelCall {
		text += "\n\nThe call can have had its effect or not, so check what it did. When you need it again, run it so that it ends: give it a time limit, or let it run in the background."
	}
	calls := slices.DeleteFunc(slices.Clone(cancelled.Calls), func(known journal.Call) bool { return known.ID == overdue.ID })
	if len(calls) > 0 {
		text += "\n\nThese other tool calls had no answer either, so check what they did too:\n"
		for _, known := range calls {
			text += "\n- `" + strings.ReplaceAll(known.Title, "\n", " ") + "`"
		}
	}
	return []acp.ContentBlock{acp.TextBlock(text)}
}

func goOnPrompt(taskAgain bool) []acp.ContentBlock {
	return []acp.ContentBlock{acp.TextBlock(strings.TrimSpace(goOn(taskAgain)))}
}

func goOn(taskAgain bool) string {
	const over = " A request that a person stopped is over: do not go on with it."
	if taskAgain {
		return anew + " Then go on with your work where it broke off." + over
	}
	return "\n\nGo on with your work where it broke off." + over
}

func failedPrompt(failure journal.TurnError, taskAgain bool) []acp.ContentBlock {
	reason := strings.TrimSpace(strings.Join([]string{failure.Code, failure.Message}, " "))
	if reason == "" {
		reason = "no reason was given"
	}
	return []acp.ContentBlock{acp.TextBlock("A turn of yours failed with an error of the model, which was no fault of yours: " + reason + "\n\nThis is a new try." + goOn(taskAgain))}
}

func pointer(message string) []acp.ContentBlock {
	return []acp.ContentBlock{acp.TextBlock("A message for you is already in this conversation, above, and no turn was started for it. Its ID is `" + message + "`.")}
}

func pointingPrompt(message string, place Place, existing *launcherwire.ExistingMessage) []acp.ContentBlock {
	var where []string
	switch {
	case place.Row == "" && existing != nil:
		place.Row = existing.Row
		if existing.Turn != "" {
			where = append(where, "It came during the turn `"+existing.Turn+"`.")
		}
	case place.Later == 0:
		where = append(where, "It is the newest message above.")
	case place.Later == 1:
		where = append(where, "One newer message came after it.")
	default:
		where = append(where, fmt.Sprintf("%d newer messages came after it.", place.Later))
	}
	if place.Row != "" {
		where = append(where, "In the file of this conversation, its row has the ID `"+place.Row+"`.")
	}
	where = append(where, "Read that message, and act on it now. Each newer message that waits gets a turn of its own.")
	return append(pointer(message), acp.TextBlock(strings.Join(where, " ")))
}

func missingBlock(block acp.ContentBlock) acp.ContentBlock {
	kind, detail := "content", ""
	switch {
	case block.Image != nil:
		kind, detail = "an image", block.Image.MimeType
	case block.Audio != nil:
		kind, detail = "a sound", block.Audio.MimeType
	case block.ResourceLink != nil:
		kind, detail = "a link to a file", block.ResourceLink.Uri
	case block.Resource != nil && block.Resource.Resource.BlobResourceContents != nil:
		blob := block.Resource.Resource.BlobResourceContents
		kind, detail = "a file", blob.Uri
		if blob.MimeType != nil {
			detail += ", " + *blob.MimeType
		}
	case block.Resource != nil && block.Resource.Resource.TextResourceContents != nil:
		kind, detail = "a file", block.Resource.Resource.TextResourceContents.Uri
	}
	return acp.TextBlock(fmt.Sprintf("[The message had %s here (%s), which this program does not take. Ask the sender for it in another form if you need it.]", kind, detail))
}

func shellReport(run *shellRun) string {
	parts := []string{
		"This shell command was run in your directory, by a person. Nothing is asked of you: this is the command and what it printed.",
		"!" + run.Command,
	}
	if run.Result.Output == "" {
		parts = append(parts, "The command printed nothing.")
	} else {
		fence := "```"
		for strings.Contains(run.Result.Output, fence) {
			fence += "`"
		}
		parts = append(parts, fence+"\n"+run.Result.Output+"\n"+fence)
	}
	if run.Cut {
		parts = append(parts, fmt.Sprintf("The output was cut at %d characters.", shellCharacters))
	}
	switch code := run.Result.ExitCode; {
	case run.Result.Ended == legionacp.ShellLimit:
		parts = append(parts, fmt.Sprintf("The command was ended after %v, the longest that one can run.", shellLimit))
	case run.Result.Ended == legionacp.ShellClosing:
		parts = append(parts, "The command was ended with the program that runs you.")
	case run.Result.Ended == legionacp.ShellUnknown:
		parts = append(parts, "How the command ended is not known, so it can have had its effect or not.")
	case code != nil && *code != 0:
		parts = append(parts, fmt.Sprintf("The command ended with exit status %d.", *code))
	}
	return strings.Join(parts, "\n\n")
}

func refusedPrompt(request savedRequest) []acp.ContentBlock {
	if shimwire.LostToACorrection(request.answer.Status, request.answer.Body) {
		return []acp.ContentBlock{acp.TextBlock(fmt.Sprintf("Dispatch refused a report that you saved, because it already holds another report of the same launch with other facts. The answer has the status %d: %s\n\n"+
			"The refused report is in the file `%s`. Do not do the work again, and do not send this report again: Dispatch keeps the report that it holds. "+
			"If that report has the facts that you meant, for example because it is your correction, run `dispatch task start` and go on. "+
			"If it does not, tell your architect which facts are right and end your turn.", request.answer.Status, request.answer.Body, request.path))}
	}
	if request.wait() {
		return []acp.ContentBlock{acp.TextBlock(fmt.Sprintf("Dispatch refused a wait that you declared, so it does not hold. The answer has the status %d: %s\n\n"+
			"The wait is still in the file `%s`. If you still have to wait, correct what the answer names and declare the wait again with `dispatch declare-wait`. "+
			"If you do not, run `dispatch task start` and go on.", request.answer.Status, request.answer.Body, request.path))}
	}
	return []acp.ContentBlock{acp.TextBlock(fmt.Sprintf("A report that you saved was refused. The answer has the status %d: %s\n\n"+
		"The report is still in the file `%s`. Do not do the work again. "+
		"Run `dispatch task start`. When you may start, correct what the answer names, or write the report anew, and report again. "+
		"If you cannot, tell your architect why and end your turn.", request.answer.Status, request.answer.Body, request.path))}
}

const startPrompt = "A task of yours waits, and you have not started it. Run `dispatch task start` now, and do the task that it prints. " +
	"If it says that no task is ready, or that the task was taken from you, end your turn."

const openPrompt = "Your last turn ended and left a task of yours open. Then the program that runs you was started again."

func silentPrompt(task journal.Launch, jobs []journal.Held) string {
	text := fmt.Sprintf("Your turn ended, and your task `%s` of %s is still open: there is no report of it, and no wait that you declared is open.\n\n"+
		"If work is left, go on with it. If it is done, or if you cannot do it, send your report with `dispatch report`. "+
		"If you wait for something, say for what and until when with `dispatch declare-wait`. "+
		"A wait ends when your next turn starts, so declare it again if you still wait.", task.Task, task.Issue)
	if len(jobs) > 0 {
		text += "\n\nThese background jobs of yours still run:\n"
		for _, job := range jobs {
			text += "\n- " + job.Name
		}
		text += "\n\nIf you wait for one of them, declare that too, as a wait for a job of your own, with a time at which you look at it again."
	}
	return text + "\n\nWhen you end this turn without a report or a wait, your architect hears of it."
}

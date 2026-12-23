package dispatchtool

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ReadCommands are the dispatch commands the tool runs that write nothing, as the CLI's own help
// says of each (`dispatch --help`, packages/contracts/src/dispatch-tools.ts): with them the agent
// reads any issue, its documents, comments, asks and messages, those written after it stopped
// included, and its own session's answers, limits, steps, plans, results and inbox.
var ReadCommands = []string{
	"read", "doc-read", "search", "related", "issues", "projects", "priorities", "open-asks",
	"answers", "whoami", "limits", "handoff-read", "steps", "plans", "results", "inbox",
}

// WriteCommands are the dispatch commands the tool runs that write: replies in the agent's name,
// and the resolution of a comment thread. A reply aimed where the loop posts the answer itself is
// refused (Place). Every other write — a status, a claim, an ask, a document edit, a handoff, a
// review, an issue — changes an issue, its lifecycle, its documents or its design gate, and Legion
// reads several of them as a person's move when the writer holds no claim in the tree, which a
// stopped agent's session does not.
var WriteCommands = []string{"comment", "message", "send-to-agent", "resolve-comment"}

var marked = []string{"comment", "message", "send-to-agent"}

// Place is where the answer loop posts the reply of the question an answer runs for (Open), as a
// write of the tool names it: the ask on whose thread the reply is posted; the comments of the
// comment thread it is posted in, the ones the question names and every comment that thread held
// when the answer started, a reply to any of which Dispatch puts in that thread (or on the ask the
// thread hangs under); the message it replies to; and the session it is sent to. A write aimed
// there would be a second reply, and the tool refuses it (aimRefusal). The zero Place names none,
// and the tool refuses nothing for it.
type Place struct {
	Ask      string
	Comments []string
	Message  string
	Session  string
}

const commandRefusal = "the daemon runs only these dispatch commands for a stopped agent: the reads %s; and the writes %s. " +
	"Your session holds no claim now, so a status write, a claim, an ask or a document edit would stand as a person's move, " +
	"and the daemon writes only replies in your name. A request for such a write is work your tools cannot do now: say so in your reply."

const fileRefusal = "`%s` hands dispatch a file of the daemon's host, and the daemon hands it none: " +
	"give the text as the call's stdin and write `--<field>-file -`, which reads it."

// PlaceAdvice is what placeRefusal tells the model to do instead of a write aimed where the loop
// posts the answer, which the dispatch tool's description says in the same words
// (internal/answer's dispatchDescription).
const PlaceAdvice = "Put what you would post there in your reply: the daemon posts it there."

const placeRefusal = "`%s` aims this `dispatch %s` where the daemon posts your reply to this question itself, %s, " +
	"so it would be a second reply there. " + PlaceAdvice

// EventBodyMax is the most of a body, in UTF-16 units (Units16), that a Dispatch comment or
// message event carries whole: Dispatch's contracts.DispatchEventBodyMax (DISPATCH_EVENT_BODY_MAX
// in packages/contracts/src/dispatch-tools-constants.ts), which no package of envoy's the daemon
// may import exports, so it is written here and held to that source by a test. The event of a
// longer body carries its first part alone, so a mark at the body's end reaches no reader of the
// event.
const EventBodyMax = 32000

// Units16 is s's length in UTF-16 units, as Dispatch counts a body: a character outside the Basic
// Multilingual Plane is the two units of its surrogate pair, and a byte that is no UTF-8 is the one
// unit of the U+FFFD a JSON encoder writes in its place.
func Units16(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

const eventRefusal = "this body is %d characters (UTF-16 units, as Dispatch counts them), and with the daemon's mark added it passes " +
	"the %d characters a Dispatch event carries of a body whole, so the event would lose the mark that tells the daemon the post is its own. " +
	"Post a body of at most %d characters."

func refusal(argv []string) string {
	if len(argv) == 0 || !slices.Contains(ReadCommands, argv[0]) && !slices.Contains(WriteCommands, argv[0]) {
		command := "dispatch"
		if len(argv) > 0 {
			command += " " + argv[0]
		}
		return fmt.Sprintf("`%s` is none of the commands this tool runs. ", command) +
			fmt.Sprintf(commandRefusal, strings.Join(ReadCommands, ", "), strings.Join(WriteCommands, ", "))
	}
	for i := 1; i < len(argv); i++ {
		name, value, ok, inline := option(argv, i)
		if name == "" {
			continue
		}
		switch {
		case name == "--image":
			return fmt.Sprintf(fileRefusal, argv[i])
		case strings.HasSuffix(name, "-file") && (!ok || value != "-"):
			given := argv[i]
			if ok && !inline {
				given += " " + value
			}
			return fmt.Sprintf(fileRefusal, given)
		}
	}
	return ""
}

func aimRefusal(argv []string, stdin string, place Place) string {
	if asksNoWrite(argv) {
		return ""
	}
	for i := 1; i < len(argv); i++ {
		name, value, ok, inline := option(argv, i)
		if !ok {
			continue
		}
		field, fromFile := strings.CutSuffix(name, "-file")
		switch {
		case fromFile && value != "-":
			continue
		case fromFile:
			value = stdin
		}
		if where := place.aimedBy(argv[0], field, value); where != "" {
			given := argv[i]
			if !inline {
				given += " " + argv[i+1]
			}
			return fmt.Sprintf(placeRefusal, given, argv[0], where)
		}
	}
	return ""
}

func (p Place) aimedBy(command, field, value string) string {
	switch {
	case command == "comment" && field == "--reply-to-ask" && namesID(itemID(value, "ask"), p.Ask, true):
		return "on the thread of ask " + p.Ask
	case command == "comment" && field == "--reply-to":
		id := itemID(value, "comment")
		for _, comment := range p.Comments {
			if namesID(id, comment, false) {
				return "in the thread of comment " + comment
			}
		}
	case (command == "message" || command == "send-to-agent") && field == "--in-reply-to" && namesID(itemID(value, "message"), p.Message, false):
		return "under message " + p.Message
	case command == "send-to-agent" && field == "--session" && p.Session != "" && value == p.Session:
		return "to session " + p.Session
	}
	return ""
}

func itemID(value, kind string) string {
	ref, ok := strings.CutPrefix(value, "dispatch://")
	if !ok {
		return value
	}
	ref, _, _ = strings.Cut(ref, "#")
	at := strings.LastIndex(ref, "/"+kind+"/")
	if at < 0 {
		return value
	}
	return ref[at+len(kind)+2:]
}

func namesID(value, id string, prefixes bool) bool {
	if value == "" || id == "" {
		return false
	}
	want, err := uuid.Parse(id)
	if err != nil {
		return value == id
	}
	whole := value
	if len(value) == 41 && strings.EqualFold(value[:9], "urn:uuid:") {
		whole = value[9:]
	}
	if got, err := uuid.Parse(whole); err == nil {
		return got == want
	}
	return prefixes && idPrefix.MatchString(value) && strings.HasPrefix(want.String(), strings.ToLower(value))
}

var idPrefix = regexp.MustCompile(`^[0-9a-fA-F][0-9a-fA-F-]{7,}$`)

func asksNoWrite(argv []string) bool {
	return len(argv) > 1 && slices.ContainsFunc(argv[1:], func(arg string) bool { return arg == "--help" || arg == "--dry-run" })
}

func option(argv []string, i int) (name, value string, ok, inline bool) {
	if !strings.HasPrefix(argv[i], "--") {
		return "", "", false, false
	}
	if name, value, ok := strings.Cut(argv[i], "="); ok {
		return name, value, true, true
	}
	if i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "--") {
		return argv[i], argv[i+1], true, false
	}
	return argv[i], "", false, false
}

// Mark is what the tool adds to the body of each comment, message and agent's message a call
// posts: the loop's marker (intake.AnswerMarker) naming the call, <question>.<seq>, the answer key
// a gh call's Legion footer names, after a blank line, so the loop answers no message its own tool
// posted (answerloop's carriesLoopMark), and so its own reply's marker, <question> and no more,
// which the loop reads a thread for before posting there again, is never this one.
func Mark(question string, seq int) string {
	return fmt.Sprintf("\n\n%s%s.%d -->", intake.AnswerMarker, question, seq)
}

func withMark(argv []string, stdin, mark string) ([]string, string, int) {
	if !slices.Contains(marked, argv[0]) {
		return argv, stdin, 0
	}
	run, longest, markUnits := slices.Clone(argv), 0, Units16(mark)
	for i := 1; i < len(run); i++ {
		name, value, ok, inline := option(run, i)
		var body int
		switch {
		case !ok:
			continue
		case name == "--body" && inline:
			run[i] += mark
			body = Units16(value)
		case name == "--body":
			run[i+1] += mark
			body = Units16(value)
			i++
		case name == "--body-file" && value == "-":
			body = Units16(stdin)
			stdin += mark
		default:
			continue
		}
		longest = max(longest, body+markUnits)
	}
	return run, stdin, longest
}

// UnknownOutcome is the result a restart records for a dispatch call the daemon stopped while it
// ran: Dispatch is not read for it, since the loop's mark is no key Dispatch can be searched by,
// so the model is told to read before it writes again.
const UnknownOutcome = "The daemon stopped while this call ran; what it did is unknown. Read Dispatch before you repeat a write."

// Write is one dispatch call that writes which the answer loop ran for a question (Writes): its
// seq among the question's calls, its command, and dispatch's exit status, nil where dispatch
// answered none, since it could not start or the daemon stopped while it ran.
type Write struct {
	Seq     int
	Command string
	Exit    *int
}

// Writes are the dispatch calls of calls, as answer_tool_calls records them, that write and that
// dispatch ran, or may have, in their order: every command but ReadCommands, the CLI's own reads,
// so a command the tool does not know counts as a write, and a call the daemon stopped during
// counts too. A call asking for help or a dry run, which posts nothing (asksNoWrite), is none; so
// is a call the tool refused before dispatch started, which it records with its refusal and no
// exit, and a call of another tool.
func Writes(calls []store.AnswerToolCall) []Write {
	var written []Write
	for _, call := range calls {
		if call.Tool != store.ToolDispatch || call.RefusedBeforeRun() || asksNoWrite(call.Args) {
			continue
		}
		command := ""
		if len(call.Args) > 0 {
			command = call.Args[0]
		}
		if slices.Contains(ReadCommands, command) {
			continue
		}
		written = append(written, Write{Seq: call.Seq, Command: command, Exit: call.Exit})
	}
	return written
}

// CallWrites says whether a call the model asks for, by args, its arguments as Call carries them
// (a JSON array of strings), writes (writes): it runs one of WriteCommands, the four writes the
// tool runs, and asks for neither help nor a dry run. Every other call writes nothing: a read, a
// write's help or dry run, and a command the tool does not run or arguments that are no such
// array, which Run refuses before dispatch starts. The answer refuses each call that writes while
// the project is paused (internal/answer's run.startTool), and runs the rest.
func CallWrites(args string) bool {
	argv, err := ghtool.DecodeArgs(args, "dispatch")
	return err == nil && writes(argv)
}

func writes(argv []string) bool {
	return len(argv) > 0 && slices.Contains(WriteCommands, argv[0]) && !asksNoWrite(argv)
}

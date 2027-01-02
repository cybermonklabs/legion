package dispatchtool

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/answercall"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

var ReadCommands = []string{
	"read", "doc-read", "search", "related", "issues", "projects", "priorities", "open-asks",
	"answers", "whoami", "limits", "handoff-read", "steps", "plans", "results", "inbox",
}

var WriteCommands = []string{"comment", "resolve-comment"}

// ReadOnlyCommands are the reads and searches of ReadCommands that Dispatch answers on a GET
// route: the only commands a read-only answer (OpenReadOnly) runs, and the only Dispatch calls a
// harness message turn may make. `dispatch related` asks on POST /api/v1/projects/{key}/related,
// so it is not one of them.
var ReadOnlyCommands = slices.DeleteFunc(slices.Clone(ReadCommands), func(command string) bool { return command == "related" })

const readOnlyRefusal = "`%s` is none of the commands this tool runs now. A message is not a work assignment, so this turn runs " +
	"only Dispatch reads and searches: %s. Say in your reply what you would have done."

// MessageTurnRefusal is why args, a dispatch tool call's arguments as a JSON array of strings, are
// no read or search that a harness message turn may run, and "" when they are one: a command of
// ReadOnlyCommands that hands dispatch no file of the host.
func MessageTurnRefusal(args string) string {
	argv, err := ghtool.DecodeArgs(args, "dispatch")
	if err != nil {
		return err.Error()
	}
	return readRefusal(argv)
}

func readRefusal(argv []string) string {
	if len(argv) == 0 || !slices.Contains(ReadOnlyCommands, argv[0]) {
		command := "dispatch"
		if len(argv) > 0 {
			command += " " + argv[0]
		}
		return fmt.Sprintf(readOnlyRefusal, command, strings.Join(ReadOnlyCommands, ", "))
	}
	return refusal(argv)
}

type Place struct {
	Ask      string
	Comments []string
	Session  string
}

const commandRefusal = "the daemon runs only these dispatch commands for a stopped agent: the reads %s; and the writes %s. " +
	"Your session holds no claim now, so a status write, a claim, an ask or a document edit would stand as a person's move, " +
	"and the daemon writes only replies in your name. A request for such a write is work your tools cannot do now: say so in your reply."

const fileRefusal = "`%s` hands dispatch a file of the daemon's host, and the daemon hands it none: " +
	"give the text as the call's stdin and write `--<field>-file -`, which reads it."

const PlaceAdvice = "Put what you would post there in your reply: the daemon posts it there."

const placeRefusal = "`%s` aims this `dispatch %s` where the daemon posts your reply to this question itself, %s, " +
	"so it would be a second reply there. " + PlaceAdvice

const EventBodyMax = 32000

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
	if command != "comment" {
		return ""
	}
	if field == "--session" && p.Session != "" && value == p.Session {
		return "to session " + p.Session
	}
	for _, kind := range placedBy[field] {
		id := itemID(value, kind)
		if kind == "ask" {
			if namesID(id, p.Ask) {
				return "on the thread of ask " + p.Ask
			}
			continue
		}
		for _, comment := range p.Comments {
			if namesID(id, comment) {
				return "in the thread of comment " + comment
			}
		}
	}
	return ""
}

var placedBy = map[string][]string{
	"--reply-to-ask": {"ask"},
	"--reply-to":     {"comment"},
	"--under":        {"ask", "comment", "message"},
	"--responds-to":  {"ask", "comment"},
}

func itemID(value, kind string) string {
	ref, ok := strings.CutPrefix(value, "dispatch://")
	if !ok {
		return value
	}
	ref, _, _ = strings.Cut(ref, "#b-")
	at := strings.LastIndex(ref, "/"+kind+"/")
	if at < 0 {
		return value
	}
	return ref[at+len(kind)+2:]
}

func namesID(value, id string) bool {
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
	return idPrefix.MatchString(value) && strings.HasPrefix(want.String(), strings.ToLower(value))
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

func Mark(question string, seq int) string {
	return fmt.Sprintf("\n\n%s%s.%d -->", intake.AnswerMarker, question, seq)
}

func withMark(argv []string, stdin, mark string) ([]string, string, int) {
	if argv[0] != "comment" {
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

const UnknownOutcome = "The daemon stopped while this call ran; what it did is unknown. Read Dispatch before you repeat a write."

type Write struct {
	Seq     int
	Command string
	Exit    *int
}

func Writes(calls []answercall.Call) []Write {
	var written []Write
	for _, call := range calls {
		if call.Tool != answercall.Dispatch || call.RefusedBeforeRun() || asksNoWrite(call.Args) {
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

func CallWrites(args string) bool {
	argv, err := ghtool.DecodeArgs(args, "dispatch")
	return err == nil && writes(argv)
}

func writes(argv []string) bool {
	return len(argv) > 0 && slices.Contains(WriteCommands, argv[0]) && !asksNoWrite(argv)
}

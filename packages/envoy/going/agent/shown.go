package agent

// shown.go gives the model each value of a tool result that the issue page writes in words, beside
// the value as the result holds it: an issue's priority as the one the issue works at, its own, 0
// to 3, as P0 to P3, else the one it takes from an issue above it with that issue, "P0 · from
// ACME-1", else "No priority", and a time, an RFC 3339 string, relative to the run's time now, as
// the web's relativeTimeLabel (packages/dispatch/web/src/features/refs/Timestamp.tsx) writes it.
// The answer writes that form, so the answer and the page say each value alike and the model does
// no sum of its own. The time itself stays beside its words, as the result holds it: the answer
// writes a time as a link whose words are these and whose address is that time
// (dispatch-time:2026-11-18T11:35:00Z), which the page draws with the full date on hover.
// packages/contracts/fixtures/shown-values.json holds both rules, written by hand from the web's,
// and a test of the web and one of this package each hold their side to it. The model is given a
// result without a member "unsettled": false of its body, which says only that the text is the
// stored version's own: the model does not need it to read the text, and the chat model's
// content filter refuses calls that carry it beside a document's text (shownResult).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// shownSuffix ends the name of the field that follows a value with its words: priority is
// followed by priority_shown, closed_at by closed_at_shown.
const shownSuffix = "_shown"

// noPriority is the words of a priority that holds none.
const noPriority = "No priority"

// The members of an issue a result holds that say its priority: its own (priority, 0 to 3 or
// null), the one it works at (resolved_priority), and the issue that one comes from
// (priority_from), null where it is the issue's own or there is none.
const (
	priorityKey         = "priority"
	resolvedPriorityKey = "resolved_priority"
	priorityFromKey     = "priority_from"
)

// priorityFromWords joins a priority an issue takes from an issue above it to that issue's key,
// as the issue page draws the two (PrioritySource in
// packages/dispatch/web/src/features/issue/PrioritySource.tsx): "P0 · from ACME-1".
const priorityFromWords = " · from "

// The lengths, in milliseconds, of the units relativeTime writes in.
const (
	minuteMillis = int64(time.Minute / time.Millisecond)
	hourMillis   = 60 * minuteMillis
	dayMillis    = 24 * hourMillis
)

// relativeUnits are the units the web's relativeTimeLabel writes a time in, longest first, each
// with its length (its RELATIVE_UNITS), and what Intl.RelativeTimeFormat writes in English, with
// numeric "auto", for one of it before now and one after.
var relativeUnits = []struct {
	millis     int64
	name       string
	last, next string
}{
	{365 * dayMillis, "year", "last year", "next year"},
	{30 * dayMillis, "month", "last month", "next month"},
	{7 * dayMillis, "week", "last week", "next week"},
	{dayMillis, "day", "yesterday", "tomorrow"},
	{hourMillis, "hour", "1 hour ago", "in 1 hour"},
	{minuteMillis, "minute", "1 minute ago", "in 1 minute"},
}

// relativeTime is at relative to now as the web's relativeTimeLabel writes it: "just now" within
// a minute either side, and otherwise the count of the longest unit at least one of which lies
// between them, rounded as JavaScript's Math.round rounds, a half toward the later time: "5 minutes
// ago", "yesterday", "2 weeks ago", "in 3 days". Both are read to the millisecond, as a
// JavaScript Date holds a time.
func relativeTime(at, now time.Time) string {
	delta := at.UnixMilli() - now.UnixMilli()
	distance := max(delta, -delta)
	if distance < minuteMillis {
		return "just now"
	}
	for _, unit := range relativeUnits {
		if distance < unit.millis {
			continue
		}
		count := floorDiv(2*delta+unit.millis, 2*unit.millis)
		switch {
		case count == -1:
			return unit.last
		case count == 1:
			return unit.next
		case count < 0:
			return grouped(-count) + " " + unit.name + "s ago"
		default:
			return "in " + grouped(count) + " " + unit.name + "s"
		}
	}
	return ""
}

// floorDiv is a divided by b, b above 0, rounded down.
func floorDiv(a, b int64) int64 {
	quotient := a / b
	if a%b != 0 && a < 0 {
		quotient--
	}
	return quotient
}

// grouped is n, 0 or more, with its thousands apart by commas, as English writes a number: 2,027.
func grouped(n int64) string {
	digits := strconv.FormatInt(n, 10)
	var out strings.Builder
	for index, digit := range digits {
		if index > 0 && (len(digits)-index)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(digit)
	}
	return out.String()
}

// timeShape is the shape of a value relativeTime writes: an RFC 3339 time as the server writes one
// (time.RFC3339Nano) and the web reads it (packages/dispatch/web/src/lib/timestamps.ts).
var timeShape = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)

// priorityLevel is value, a token of a decoder that reads numbers as json.Number, as the level of
// a priority, "0" to "3", and whether it is one.
func priorityLevel(value any) (string, bool) {
	number, _ := value.(json.Number)
	if number == "0" || number == "1" || number == "2" || number == "3" {
		return string(number), true
	}
	return "", false
}

// priorityWords is the words the issue page writes for the priority of an issue whose priority,
// resolved_priority and priority_from are own, resolved and from, each a token of a decoder that
// reads numbers as json.Number, nil where its object holds none. It reads the three as the web's
// issuePriority does (packages/dispatch/web/src/features/issue/issue-priority.ts): an own
// priority as P0 to P3; else the priority the issue takes from above, with the issue it comes
// from where priority_from names one, "P0 · from ACME-1"; else "No priority", as for a result
// of a Dispatch that answers no resolved_priority.
func priorityWords(own, resolved, from any) string {
	if level, set := priorityLevel(own); set {
		return "P" + level
	}
	level, set := priorityLevel(resolved)
	if !set {
		return noPriority
	}
	if key, named := from.(string); named {
		return "P" + level + priorityFromWords + key
	}
	return "P" + level
}

// timeWords is the words the issue page writes for value, a token of a decoder that reads
// numbers as json.Number, and whether it writes any: for an RFC 3339 time, the time relative to
// now.
func timeWords(value any, now time.Time) (string, bool) {
	text, isText := value.(string)
	if !isText || !timeShape.MatchString(text) {
		return "", false
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return "", false
	}
	return relativeTime(at, now), true
}

// shownMember is one field shownMembers writes into a body: text, a JSON member, which follows the
// value that ends at the body's byte at, a priority's where priority is set and a time's where not.
type shownMember struct {
	at       int
	text     string
	priority bool
}

// shownMembers is the field that follows each value of body, a tool result's JSON, that the issue
// page writes in words: `,"priority_shown":"P1"` after a priority of 1, `,"priority_shown":"P0 ·
// from ACME-1"` after a priority of null whose object takes P0 from ACME-1 (priorityWords), and
// `,"closed_at_shown":"2 days ago"` after a closed_at two days before now (timeWords). A
// priority's words are written once its whole object is read, since its resolved_priority and
// priority_from follow it. A value in a list names no field and is followed by none. Body is read
// as far as it is JSON, so a body cut short (shortenedNote) gives the members of the values
// before its cut, but for a priority whose object the cut leaves open, and one that is no JSON
// none.
func shownMembers(body []byte, now time.Time) []shownMember {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	// open is the objects and lists the decoder is inside, the innermost last: whether each is
	// an object, and, for an object, the key of the value it reads next, where it has read one,
	// and what it holds of an issue's priority: the place in members of the words of its
	// priority, -1 where it holds no priority that takes words, and its priority,
	// resolved_priority and priority_from as read.
	type container struct {
		object              bool
		key                 string
		keyed               bool
		words               int
		own, resolved, from any
	}
	var open []container
	var members []shownMember
	for {
		token, err := decoder.Token()
		if err != nil {
			// A priority whose object the body ends inside of was given no words.
			return slices.DeleteFunc(members, func(member shownMember) bool { return member.text == "" })
		}
		var inner *container
		if len(open) > 0 {
			inner = &open[len(open)-1]
		}
		if delim, isDelim := token.(json.Delim); isDelim {
			switch delim {
			case '{', '[':
				if inner != nil {
					inner.keyed = false
				}
				open = append(open, container{object: delim == '{', words: -1})
			default:
				if inner.words >= 0 {
					members[inner.words].text = "," + jsonString(priorityKey+shownSuffix) + ":" + jsonString(priorityWords(inner.own, inner.resolved, inner.from))
				}
				open = open[:len(open)-1]
			}
			continue
		}
		if inner == nil || !inner.object {
			continue
		}
		if !inner.keyed {
			inner.key, inner.keyed = token.(string), true
			continue
		}
		inner.keyed = false
		switch inner.key {
		case priorityKey:
			if _, set := priorityLevel(token); set || token == nil {
				inner.words, inner.own = len(members), token
				members = append(members, shownMember{at: int(decoder.InputOffset()), priority: true})
			}
			continue
		case resolvedPriorityKey:
			inner.resolved = token
		case priorityFromKey:
			inner.from = token
		}
		if words, shown := timeWords(token, now); shown {
			members = append(members, shownMember{at: int(decoder.InputOffset()), text: "," + jsonString(inner.key+shownSuffix) + ":" + jsonString(words)})
		}
	}
}

// jsonString is text as a JSON string.
func jsonString(text string) string {
	encoded, _ := json.Marshal(text)
	return string(encoded)
}

// shownResult is result, a tool result as resultText saved it, as the model is given it: the same
// text with each value of its body that the issue page writes in words followed by a field of
// those words (shownMembers), relative to now where it is a time, and without the member
// "unsettled": false of the body's outermost object (settledMember). That member, which a
// document's text read answers, says only that the text is the stored version's own, which the
// model does not need to read the text, and the chat model's content filter refuses calls that
// carry it beside a document's text; a member "unsettled": true stays. The body and its words
// stay within modelResultLimit bytes, and a body the model was given whole stays whole: where the
// words of each of its values do not fit beside it, the words of its priorities go first, then
// those of its times, each in the body's order, as many as fit, and each value past them is given
// as the result holds it. A body given only as its first bytes (shortenedNote) is cut further, so
// each value it gives is followed by its words, and its note names how far into the answer the
// bytes now given reach. A result that holds no call's answer, or neither such a value nor such a
// member, is given as it was saved. The saved step keeps the result as the server answered it,
// which draw_block and ReadSavedResult read.
func shownResult(result string, now time.Time) string {
	saved, start, answered := readResult(result)
	if !answered {
		return result
	}
	body := saved.Body
	tail := result[start+len(body):]
	from, to, settled := settledMember(body)
	if settled {
		// The body is readResult's own copy of the saved text, so it is cut in place.
		body = slices.Delete(body, from, to)
	}
	members := shownMembers(body, now)
	if len(members) == 0 && !settled {
		return result
	}
	var out strings.Builder
	out.Grow(len(result) + modelResultLimit - len(body) + len(shortenedNote))
	out.WriteString(result[:start])
	if !saved.Shortened {
		writeMembers(&out, body, fittingMembers(members, modelResultLimit-len(body)))
		out.WriteString(tail)
		return out.String()
	}
	// kept is how many members fit, added their bytes, and cut the bytes of body given.
	kept, added, cut := 0, 0, len(body)
	for _, member := range members {
		if member.at+added+len(member.text) > modelResultLimit {
			cut = member.at
			break
		}
		added += len(member.text)
		kept++
	}
	cut = min(cut, modelResultLimit-added)
	for cut > 0 && cut < len(body) && !utf8.RuneStart(body[cut]) {
		cut--
	}
	writeMembers(&out, body[:cut], members[:kept])
	// reach is how far into the answer the bytes given go: past the member left out where it
	// stood before the cut.
	reach := cut
	if settled && from < cut {
		reach += to - from
	}
	if sizes := shortenedStart.FindStringSubmatch(tail); sizes != nil {
		total, _ := strconv.Atoi(sizes[1])
		given, _ := strconv.Atoi(sizes[2])
		fmt.Fprintf(&out, shortenedNote, total, reach)
		tail = strings.TrimPrefix(tail, fmt.Sprintf(shortenedNote, total, given))
	}
	out.WriteString(tail)
	return out.String()
}

// fittingMembers is the members of a whole body that fit in room bytes: a priority's before any
// time's, each kind in the body's order until one does not fit, in the body's order.
func fittingMembers(members []shownMember, room int) []shownMember {
	keep := make([]bool, len(members))
	for _, priorities := range []bool{true, false} {
		for index, member := range members {
			if member.priority != priorities {
				continue
			}
			if len(member.text) > room {
				break
			}
			keep[index] = true
			room -= len(member.text)
		}
	}
	fitting := make([]shownMember, 0, len(members))
	for index, member := range members {
		if keep[index] {
			fitting = append(fitting, member)
		}
	}
	return fitting
}

// writeMembers writes body to out with each of members, in the body's order, after its value.
func writeMembers(out *strings.Builder, body []byte, members []shownMember) {
	from := 0
	for _, member := range members {
		out.Write(body[from:member.at])
		out.WriteString(member.text)
		from = member.at
	}
	out.Write(body[from:])
}

// settledKey names the member settledMember finds.
const settledKey = "unsettled"

// settledMember is where body, a tool result's JSON, holds the member "unsettled": false in its
// outermost object: the bytes from from to to, which hold the member and the comma that joins it
// to the member before it, or, where it is the object's first member, to the member after it,
// each with the space before it, so body without them is the same JSON less that member. It is
// false where body is no object, or its object holds no such member before body ends or stops
// being JSON.
func settledMember(body []byte) (from, to int, found bool) {
	if !bytes.Contains(body, []byte(`"`+settledKey+`"`)) {
		return 0, 0, false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return 0, 0, false
	}
	// A member starts where the object's { ends, or the value before it does: from is read before
	// More, which reads past the space after it.
	from = int(decoder.InputOffset())
	for first := true; decoder.More(); first = false {
		key, err := decoder.Token()
		if err != nil {
			return 0, 0, false
		}
		value, err := decoder.Token()
		if err != nil {
			return 0, 0, false
		}
		if key == settledKey && value == false {
			to = int(decoder.InputOffset())
			if rest := bytes.TrimLeft(body[to:], " \t\r\n"); first && len(rest) > 0 && rest[0] == ',' {
				to = len(body) - len(rest) + 1
			}
			return from, to, true
		}
		// A value that is an object or a list is read to its end.
		for depth := 0; ; {
			switch value {
			case json.Delim('{'), json.Delim('['):
				depth++
			case json.Delim('}'), json.Delim(']'):
				depth--
			}
			if depth == 0 {
				break
			}
			if value, err = decoder.Token(); err != nil {
				return 0, 0, false
			}
		}
		from = int(decoder.InputOffset())
	}
	return 0, 0, false
}

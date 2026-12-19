package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
)

// The member a landing writes last, and the members that hold it, outermost first. The Inbox's
// reading column reads the whole comment list of the thread it opens (landingInboxOpenedReads),
// and that list can be megabytes: an owner with thousands of comments, each with its display
// tree. The page draws its first row from everything else in the landing, so a long list
// (landingLaterMinBytes) comes last, after a line break and a flush, and the page parses and draws
// what came before it while the list is still on its way (readLandingBody in
// packages/dispatch/web/src/api/client.ts reads it so). The reader there names the same path.
var landingLaterPath = []string{"page", "inbox", "opened_reads"}

const landingLaterMember = "comments"

// landingLaterMinBytes is the size from which the opened thread's comment list goes last. A list
// that long holds the page's first row behind its parse: the 5,000-comment owner of main's
// Dismissed timing row (inbox-dismissed-timing.e2e.ts) is about 6 MB. A shorter list is written in
// place, where the page parses it with the rest of the answer: 64 KiB is about 1% of that owner's
// list. The page then draws the thread's turns as it draws its first row, so the reads those turns
// make (the authors' agent states, the names their words cite) go out with the page's other first
// reads; a list written last reaches the page only after the page is idle, and those reads then
// come a wave later.
const landingLaterMinBytes = 64 << 10

// writeLanding writes answer with the status and media type WriteJSON gives it. For an Inbox
// landing that carries its opened thread's comment list of landingLaterMinBytes or more, the body
// is the same JSON document in another member order: the list's member is the last of its object,
// and each object along landingLaterPath is the last member of the object holding it, so the list
// is the last value before the body's closing braces. A line break, which compact JSON holds
// nowhere else, stands before the list's member, and everything before it is flushed before the
// list is written.
//
// The list is written as the comments route encoded it (readLandingComments), whose bytes that
// route also sends, so it is not encoded or compacted again here.
func writeLanding(w http.ResponseWriter, answer landingResponse) {
	inbox := answer.Page.Inbox
	if inbox == nil || inbox.OpenedReads == nil {
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	list := bytes.TrimSpace(inbox.OpenedReads.Comments)
	if len(list) < landingLaterMinBytes {
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	head, err := landingHead(answer)
	if err != nil {
		slog.Warn("dispatch: the landing could not put the opened thread's comments last; writing it whole", "error", err)
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	member, _ := json.Marshal(landingLaterMember)
	if _, err := w.Write(head); err != nil {
		return
	}
	// The member's name goes out with the head, so the page that finds the line break finds the
	// rest of the body's form beside it.
	if _, err := fmt.Fprintf(w, "\n%s%s:", separatorAfter(head), member); err != nil {
		return
	}
	_ = http.NewResponseController(w).Flush()
	if _, err := w.Write(list); err != nil {
		return
	}
	_, _ = w.Write([]byte(strings.Repeat("}", len(landingLaterPath)+1) + "\n"))
}

// landingHead encodes answer without its later member, as an unclosed object: every member but
// the later one, with each object along landingLaterPath moved to the end of the object holding
// it and left open, so the later member and one closing brace for each of those objects and for
// the body complete it.
func landingHead(answer landingResponse) ([]byte, error) {
	reads := *answer.Page.Inbox.OpenedReads
	reads.Comments = nil
	inbox := *answer.Page.Inbox
	inbox.OpenedReads = &reads
	answer.Page.Inbox = &inbox
	whole, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	return openAlong(whole, landingLaterPath)
}

// openAlong answers object, a JSON object, unclosed, with the member path names moved to its end
// and opened the same way, down the path; the object at the path's end loses landingLaterMember.
func openAlong(object []byte, path []string) ([]byte, error) {
	members, err := objectMembers(object)
	if err != nil {
		return nil, err
	}
	if len(path) == 0 {
		kept := members[:0]
		for _, member := range members {
			if member.name != landingLaterMember {
				kept = append(kept, member)
			}
		}
		return openObject(kept), nil
	}
	at := -1
	for index, member := range members {
		if member.name == path[0] {
			at = index
		}
	}
	if at < 0 {
		return nil, fmt.Errorf("the landing holds no member %q", path[0])
	}
	inner, err := openAlong(members[at].value, path[1:])
	if err != nil {
		return nil, err
	}
	name, _ := json.Marshal(path[0])
	rest := append(members[:at:at], members[at+1:]...)
	opened := openObject(rest)
	opened = append(opened, separatorAfter(opened)...)
	opened = append(opened, name...)
	opened = append(opened, ':')
	return append(opened, inner...), nil
}

type landingMember struct {
	name  string
	value json.RawMessage
}

// objectMembers reads a JSON object's members in their order.
func objectMembers(object []byte) ([]landingMember, error) {
	decoder := json.NewDecoder(bytes.NewReader(object))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var members []landingMember
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var member landingMember
		member.name, _ = token.(string)
		if err := decoder.Decode(&member.value); err != nil {
			return nil, err
		}
		members = append(members, member)
	}
	return members, nil
}

// openObject encodes members as an object with no closing brace.
func openObject(members []landingMember) []byte {
	opened := []byte{'{'}
	for index, member := range members {
		if index > 0 {
			opened = append(opened, ',')
		}
		name, _ := json.Marshal(member.name)
		opened = append(opened, name...)
		opened = append(opened, ':')
		opened = append(opened, member.value...)
	}
	return opened
}

// separatorAfter is what goes between opened, an unclosed object, and its next member: nothing
// after the brace that opens it, else a comma.
func separatorAfter(opened []byte) string {
	if bytes.HasSuffix(opened, []byte{'{'}) {
		return ""
	}
	return ","
}

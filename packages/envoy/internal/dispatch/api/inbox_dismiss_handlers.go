package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The HTTP side of the dismiss routes, POST /api/v1/me/inbox/dismiss, POST
// /api/v1/me/inbox/dismiss-by-type and POST /api/v1/me/inbox/mute: their bodies, what each reads
// and refuses in one, and the three handlers. The work all hand their request to - the plan, the
// reads, the locks and the writes - is api/inbox_dismiss.go's, from dismissInboxUnder down.

// inboxDismissRequest is the body: either the row ids to change, with what the page drew in each
// of them (seen_replies), or the list's own narrowing (inboxThreadFilters, api/inbox_scope.go,
// which the mark-all takes too) with the mark to change through, never both; and restore, which
// puts the threads back in the Inbox instead of taking them out.
type inboxDismissRequest struct {
	Threads []string `json:"threads"`
	// SeenReplies is one object per row threads names, keyed by the row id threads names it
	// with, holding what the page drew in that row: inboxDismissSeenReply for a reply: row and
	// inboxDismissSeenAgent for an agent: one. A mark is written only where the thread still
	// holds what the page drew, so a write that landed since is never dismissed unread
	// (readInboxDismissSeen). The entries stay raw here so each is read in the shape its own
	// row's kind takes, and refused in this route's words rather than the decoder's.
	SeenReplies    map[string]json.RawMessage `json:"seen_replies"`
	DismissThrough *string                    `json:"dismiss_through"`
	Restore        bool                       `json:"restore"`
	inboxThreadFilters
}

// inboxMuteRequest is the body of POST /api/v1/me/inbox/mute: the row ids to mute and what the
// page drew in each, as a dismissal that names its rows carries them. A mute is a route of its
// own rather than a member of the dismissal's body because a build that does not know the member
// ignores it (cmd/dispatch/README.md, "Two builds at once", Request bodies), and would answer a
// mute pressed while a release rolls with a plain dismissal that the next write ends. It takes
// no narrowing: a mute outlasts every later write in the thread, so it is written only on a row
// the page drew and the person pressed on. Restore is read only to be refused by name (muteInbox):
// a caller that sent it meant to end a mute, and a body that ignored it would write one.
type inboxMuteRequest struct {
	Threads     []string                   `json:"threads"`
	SeenReplies map[string]json.RawMessage `json:"seen_replies"`
	Restore     bool                       `json:"restore"`
}

// inboxTypedDismissRequest is the body of POST /api/v1/me/inbox/dismiss-by-type: the list's
// narrowing by type (inboxTypedThreadFilters, api/inbox_scope.go) with the mark to change through,
// and restore. It names no rows: a press that names its rows names them by id, whatever their type,
// on the route by kind.
type inboxTypedDismissRequest struct {
	DismissThrough *string `json:"dismiss_through"`
	Restore        bool    `json:"restore"`
	inboxTypedThreadFilters
}

// inboxDismissSeenReply and inboxDismissSeenAgent carry what the page saw in each row.
// packages/contracts/src/dispatch-api-inbox.ts defines InboxDismissSeenReply and
// InboxDismissSeenAgent. A Reply row carries only the version returned by GET /api/v1/me/replies.
// inboxDismissMarkThreads writes the mark under that version. An Agent row carries no version.
// It carries newest_reply (the displayed reply.id) and unread_replies (the displayed
// unread_reply_ids, which may be empty). inboxDismissCheckAgentRoots checks both fields.
//
// A row's entry is read in its own kind's shape and no other, and a member that shape does not
// declare is ignored there (readInboxDismissSeenEntry), so an entry of the other kind is refused
// for carrying none of this kind's fields rather than for the fields it does carry. Each field
// is a pointer, so an entry that leaves one out and one that carries it zero are different
// requests (readInboxDismissSeen).
type inboxDismissSeenReply struct {
	Version *int64 `json:"version"`
}

type inboxDismissSeenAgent struct {
	NewestReply   *string   `json:"newest_reply"`
	UnreadReplies *[]string `json:"unread_replies"`
}

// inboxDismissResponse answers how many threads the request changed: the Reply threads whose mark
// moved plus the Agent threads whose dismissal row it wrote or deleted. A request that changes
// nothing answers 0.
type inboxDismissResponse struct {
	Dismissed int `json:"dismissed"`
}

// parseInboxDismissRows reads the threads list: `reply:<thread id>` and `agent:<message id>`, each
// id a uuid, sorted so two requests over one set of rows write them in one order. An Ask row's id is
// refused with its own words, since the Inbox draws no Dismiss on one, and any other spelling is
// refused as the shape it is not.
func parseInboxDismissRows(values []string) (inboxDismissRows, error) {
	rows := inboxDismissRows{}
	for _, value := range values {
		row := strings.TrimSpace(value)
		if strings.HasPrefix(row, inboxDismissAskPrefix) {
			return rows, errorf(apicode.InvalidQuery,
				"an ask is answered or snoozed, not dismissed; threads takes %s<id> and %s<id>",
				inboxDismissReplyPrefix, inboxDismissAgentPrefix)
		}
		kind, id, found := strings.Cut(row, ":")
		if !found || (kind+":" != inboxDismissReplyPrefix && kind+":" != inboxDismissAgentPrefix) {
			return rows, errorf(apicode.InvalidQuery,
				"threads takes %s<id> and %s<id>", inboxDismissReplyPrefix, inboxDismissAgentPrefix)
		}
		parsed, err := uuid.Parse(id)
		if err != nil {
			return rows, errorf(apicode.InvalidQuery,
				"%s%s names no thread: the id must be a uuid", kind, ":"+id)
		}
		if kind+":" == inboxDismissReplyPrefix {
			rows.threads = append(rows.threads, parsed.String())
			continue
		}
		rows.roots = append(rows.roots, parsed.String())
	}
	slices.Sort(rows.threads)
	rows.threads = slices.Compact(rows.threads)
	slices.Sort(rows.roots)
	rows.roots = slices.Compact(rows.roots)
	return rows, nil
}

// inboxDismissSeenTakesReply and inboxDismissSeenTakesAgent are what each kind of row carries,
// and the words an entry of any other shape is refused in: what a row's kind takes is one fact,
// so a page that sent something else - a value of the wrong type, a field of the other kind, or
// one of its own left out - is told that whole fact once.
const (
	inboxDismissSeenTakesReply = "takes version alone: a " + inboxDismissReplyPrefix +
		"<id> row is one user_threads row, and what the page drew in it is that row's version," +
		" a non-negative integer"
	inboxDismissSeenTakesAgent = "takes newest_reply and unread_replies: an " +
		inboxDismissAgentPrefix + "<id> row has no user_threads row and so no version, and what" +
		" the page drew in it is the newest session reply it showed and the ids it drew as unread"
)

// readInboxDismissSeen reads seen_replies onto the rows a dismissal named: what the page drew in
// each of them, which is what the writes hold the row to (inboxDismissMarkThreads and
// inboxDismissCheckAgentRoots). It is the page's answer to the question the filtered form
// answers out of the database, the server being the page there (readInboxDismissThreads).
//
// Five refusals of its own, each 400 INVALID_QUERY: a row threads names and seen_replies leaves
// out, since a dismissal with nothing to hold a row to is a dismissal nothing can check; a key
// naming a row threads does not, which is a page asking about a row it did not ask to dismiss;
// a reply: entry that is not that row's own version; an agent: entry that is not the two things
// the page drew of its thread; and an id that is not a uuid. The other two - seen_replies on a
// restore, and with the filtered form - belong to the handler, which knows the direction and the
// form (dismissInbox). The POST /api/v1/me/inbox/dismiss route description lists all seven.
// press is what the route calls the write, "a dismissal" or "a mute", in the words a row left out
// is refused in.
func readInboxDismissSeen(rows *inboxDismissRows, seen map[string]json.RawMessage, press string) error {
	drawn, err := inboxDismissSeenByRow(rows, seen)
	if err != nil {
		return err
	}
	rows.seenVersions = make(map[string]int64, len(rows.threads))
	for _, thread := range rows.threads {
		row := inboxDismissReplyPrefix + thread
		entry := inboxDismissSeenReply{}
		if err := readInboxDismissSeenEntry(drawn, row, press, inboxDismissSeenTakesReply, &entry); err != nil {
			return err
		}
		if entry.Version == nil || *entry.Version < 0 {
			return inboxDismissSeenRefused(row, inboxDismissSeenTakesReply)
		}
		rows.seenVersions[thread] = *entry.Version
	}
	rows.seenNewest = make(map[string]string, len(rows.roots))
	for _, root := range rows.roots {
		row := inboxDismissAgentPrefix + root
		entry := inboxDismissSeenAgent{}
		if err := readInboxDismissSeenEntry(drawn, row, press, inboxDismissSeenTakesAgent, &entry); err != nil {
			return err
		}
		if entry.NewestReply == nil || entry.UnreadReplies == nil {
			return inboxDismissSeenRefused(row, inboxDismissSeenTakesAgent)
		}
		newest, err := uuid.Parse(*entry.NewestReply)
		if err != nil {
			return inboxDismissSeenNoReply(row, "newest_reply")
		}
		rows.seenNewest[root] = newest.String()
		for _, unread := range *entry.UnreadReplies {
			parsed, err := uuid.Parse(unread)
			if err != nil {
				return inboxDismissSeenNoReply(row, "unread_replies")
			}
			rows.seenUnread = append(rows.seenUnread, parsed.String())
		}
	}
	// The check binds every root's drawn unread replies as one set (inboxDismissCheckAgentRoots),
	// so an id two rows drew is bound once.
	slices.Sort(rows.seenUnread)
	rows.seenUnread = slices.Compact(rows.seenUnread)
	return nil
}

// inboxDismissSeenByRow keys the entries by the row each is about, so the two loops above read
// every row the request named rather than whatever the body happened to key its entries by.
func inboxDismissSeenByRow(
	rows *inboxDismissRows, seen map[string]json.RawMessage,
) (map[string]json.RawMessage, error) {
	drawn := make(map[string]json.RawMessage, len(seen))
	for key, value := range seen {
		// The key is read as a row id by the parser threads itself is read by, so a key spelled
		// in another casing names the row it means. A key of no shape at all names no row the
		// request named, which is the one refusal both it and an unnamed row answer.
		named, err := parseInboxDismissRows([]string{key})
		row := ""
		switch {
		case err != nil:
		case len(named.threads) == 1 && slices.Contains(rows.threads, named.threads[0]):
			row = inboxDismissReplyPrefix + named.threads[0]
		case len(named.roots) == 1 && slices.Contains(rows.roots, named.roots[0]):
			row = inboxDismissAgentPrefix + named.roots[0]
		}
		if row == "" {
			return nil, errorf(apicode.InvalidQuery,
				"seen_replies names %s, which threads does not: it takes one entry per row"+
					" threads names", key)
		}
		drawn[row] = value
	}
	return drawn, nil
}

// readInboxDismissSeenEntry reads one row's entry into the shape its kind takes. A member that
// shape does not declare is ignored, as decodeJSON ignores one in the body around it: a page of
// a newer build may carry a member of its own in what it drew, and a release rolls with that
// page's requests reaching this build (packages/envoy/cmd/dispatch/README.md, "Two builds at
// once"). What still refuses an entry of the other kind is the caller's own read of what the
// shape took: a Reply row's entry is refused where it carries no version, and an Agent row's
// where it carries no newest_reply or no unread_replies (readInboxDismissSeen), and an entry of
// the other kind carries none of them, whatever else it holds. takes is what this kind carries,
// and the words a row left out or an entry of another shape is refused in; press is what the
// route calls the write (readInboxDismissSeen).
func readInboxDismissSeenEntry(
	drawn map[string]json.RawMessage, row, press, takes string, entry any,
) error {
	value, carried := drawn[row]
	if !carried {
		return errorf(apicode.InvalidQuery,
			"seen_replies leaves %s out: %s carries what the page drew in every row"+
				" threads names", row, press)
	}
	if err := json.Unmarshal(value, entry); err != nil {
		return inboxDismissSeenRefused(row, takes)
	}
	return nil
}

// inboxDismissSeenRefused is that refusal, and inboxDismissSeenNoReply the one an id that is not
// a uuid answers, whichever field of whichever kind carried it.
func inboxDismissSeenRefused(row, takes string) error {
	return errorf(apicode.InvalidQuery, "seen_replies[%s] %s", row, takes)
}

func inboxDismissSeenNoReply(row, field string) error {
	return errorf(apicode.InvalidQuery,
		"seen_replies[%s].%s names no reply: a reply the page drew is named by its id, a uuid",
		row, field)
}

// dismissInbox answers POST /api/v1/me/inbox/dismiss.
func (s *server) dismissInbox(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input inboxDismissRequest
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := parseInboxDismissRows(input.Threads)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Which form the body is, read once here and once in the transaction's own read
	// (readInboxDismissThreads). The two are exclusive: a request carrying both would leave it to
	// the server to decide whether the filters narrow the named rows or name rows of their own.
	named := rows.named()
	if named && (input.DismissThrough != nil || input.narrows()) {
		writeError(w, r, apicode.InvalidQuery,
			"name threads or the list's filters with dismiss_through, not both")
		return
	}
	// seen_replies belongs to a dismissal that named its rows and to nothing else: a restore
	// holds a row to nothing, and under the list's filters the read that chooses the rows draws
	// them (readInboxDismissThreads), the server standing in for the page there.
	if input.SeenReplies != nil && input.Restore {
		writeError(w, r, apicode.InvalidQuery,
			"a restore clears the marks and takes no seen_replies")
		return
	}
	if input.SeenReplies != nil && !named {
		writeError(w, r, apicode.InvalidQuery,
			"seen_replies goes with threads: under the list's filters the server draws the rows"+
				" itself and holds each of them to what it drew")
		return
	}
	if named && !input.Restore {
		if err := readInboxDismissSeen(&rows, input.SeenReplies, "a dismissal"); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	// The narrowing a filtered request matches its rows by. A request that named its rows is read
	// by those ids alone (readInboxDismissThreads), so this stands unread for it.
	scope := inboxReadScope{reply: true, agent: true, priorityNone: true, projectNone: true, urgencyNone: true}
	if !named {
		// Without named rows the request is the list's own filters, and it needs the mark they are
		// matched against (inboxDismissMark).
		if !s.inboxDismissMark(w, r, input.DismissThrough) {
			return
		}
		scope, err = parseInboxReadScope(input.inboxThreadFilters)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	move := inboxMoveDismiss
	if input.Restore {
		move = inboxMoveRestore
	}
	s.dismissInboxUnder(w, r, actor, inboxDismissPlanOf(move, input.DismissThrough), rows, scope)
}

// muteInbox answers POST /api/v1/me/inbox/mute: the named dismissal, each row written as a mute.
// Its rows and what the page drew in them are read and refused as the dismissal's own named form
// reads them, and the same plan writes them, with the mute's statements (inboxMoveMute).
func (s *server) muteInbox(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input inboxMuteRequest
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Restore {
		writeError(w, r, apicode.InvalidQuery,
			"a mute takes no restore: Move to Inbox, which ends a mute with its dismissal, is POST"+
				" /api/v1/me/inbox/dismiss with restore")
		return
	}
	rows, err := parseInboxDismissRows(input.Threads)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !rows.named() {
		writeError(w, r, apicode.InvalidQuery,
			"threads is required: a mute names each row it mutes, with what the page drew in it")
		return
	}
	if err := readInboxDismissSeen(&rows, input.SeenReplies, "a mute"); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.dismissInboxUnder(w, r, actor, inboxDismissPlanOf(inboxMoveMute, nil), rows, namedRowsScope)
}

// dismissInboxByType answers POST /api/v1/me/inbox/dismiss-by-type: the dismissal, or the restore,
// by the list's narrowing alone, narrowed by thread type.
func (s *server) dismissInboxByType(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input inboxTypedDismissRequest
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !s.inboxDismissMark(w, r, input.DismissThrough) {
		return
	}
	scope, err := parseInboxTypedScope(input.inboxTypedThreadFilters)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	move := inboxMoveDismiss
	if input.Restore {
		move = inboxMoveRestore
	}
	s.dismissInboxUnder(w, r, actor, inboxDismissPlanOf(move, input.DismissThrough), inboxDismissRows{}, scope)
}

// inboxDismissMark checks the mark a dismissal by the list's narrowing matches its rows against,
// read as every mark on these routes is read (RFC3339, no further ahead of the server clock than a
// minute) and carried on as the caller's own text, or writes the refusal and answers false.
func (s *server) inboxDismissMark(w http.ResponseWriter, r *http.Request, through *string) bool {
	if through == nil {
		writeError(w, r, apicode.InvalidState, "dismiss_through is required")
		return false
	}
	if _, err := parseAgentStateCutoff(s.clock().Now(), "dismiss_through", through); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	return true
}

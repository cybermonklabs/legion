package inbox

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type inboxDismissRequest struct {
	Threads        []string                   `json:"threads"`
	SeenReplies    map[string]json.RawMessage `json:"seen_replies"`
	DismissThrough *string                    `json:"dismiss_through"`
	Restore        bool                       `json:"restore"`
	inboxThreadFilters
}

type inboxMuteRequest struct {
	Threads     []string                   `json:"threads" required:"true"`
	SeenReplies map[string]json.RawMessage `json:"seen_replies" required:"true"`
}

type inboxTypedDismissRequest struct {
	DismissThrough *string `json:"dismiss_through"`
	Restore        bool    `json:"restore"`
	inboxTypedThreadFilters
}

type inboxDismissSeenReply struct {
	Version *int64 `json:"version"`
}

type inboxDismissSeenAgent struct {
	NewestReply   *string   `json:"newest_reply"`
	UnreadReplies *[]string `json:"unread_replies"`
}

type inboxDismissResponse struct {
	Dismissed int `json:"dismissed"`
}

func parseInboxDismissRows(values []string) (inboxDismissRows, error) {
	rows := inboxDismissRows{}
	for _, value := range values {
		row := strings.TrimSpace(value)
		if strings.HasPrefix(row, inboxDismissAskPrefix) {
			return rows, core.Errorf(apicode.InvalidQuery,
				"an ask is answered or snoozed, not dismissed; threads takes %s<id> and %s<id>",
				inboxDismissReplyPrefix, inboxDismissAgentPrefix)
		}
		kind, id, found := strings.Cut(row, ":")
		if !found || (kind+":" != inboxDismissReplyPrefix && kind+":" != inboxDismissAgentPrefix) {
			return rows, core.Errorf(apicode.InvalidQuery,
				"threads takes %s<id> and %s<id>", inboxDismissReplyPrefix, inboxDismissAgentPrefix)
		}
		parsed, err := uuid.Parse(id)
		if err != nil {
			return rows, core.Errorf(apicode.InvalidQuery,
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

const (
	inboxDismissSeenTakesReply = "takes version alone: a " + inboxDismissReplyPrefix +
		"<id> row is one user_threads row, and what the page drew in it is that row's version," +
		" a non-negative integer"
	inboxDismissSeenTakesAgent = "takes newest_reply and unread_replies: an " +
		inboxDismissAgentPrefix + "<id> row has no user_threads row and so no version, and what" +
		" the page drew in it is the newest session reply it showed and the ids it drew as unread"
)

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
	rows.seenUnread = make(map[string][]string, len(rows.roots))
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
		replies := make([]string, 0, len(*entry.UnreadReplies))
		for _, unread := range *entry.UnreadReplies {
			parsed, err := uuid.Parse(unread)
			if err != nil {
				return inboxDismissSeenNoReply(row, "unread_replies")
			}
			replies = append(replies, parsed.String())
		}
		rows.seenUnread[root] = replies
	}
	return nil
}

func inboxDismissSeenByRow(
	rows *inboxDismissRows, seen map[string]json.RawMessage,
) (map[string]json.RawMessage, error) {
	drawn := make(map[string]json.RawMessage, len(seen))
	for key, value := range seen {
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
			return nil, core.Errorf(apicode.InvalidQuery,
				"seen_replies names %s, which threads does not: it takes one entry per row"+
					" threads names", key)
		}
		drawn[row] = value
	}
	return drawn, nil
}

func readInboxDismissSeenEntry(
	drawn map[string]json.RawMessage, row, press, takes string, entry any,
) error {
	value, carried := drawn[row]
	if !carried {
		return core.Errorf(apicode.InvalidQuery,
			"seen_replies leaves %s out: %s carries what the page drew in every row threads names", row, press)
	}
	if err := json.Unmarshal(value, entry); err != nil {
		return inboxDismissSeenRefused(row, takes)
	}
	return nil
}

func inboxDismissSeenRefused(row, takes string) error {
	return core.Errorf(apicode.InvalidQuery, "seen_replies[%s] %s", row, takes)
}

func inboxDismissSeenNoReply(row, field string) error {
	return core.Errorf(apicode.InvalidQuery,
		"seen_replies[%s].%s names no reply: a reply the page drew is named by its id, a uuid",
		row, field)
}

func (s *Server) dismissInbox(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input inboxDismissRequest
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := parseInboxDismissRows(input.Threads)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	named := rows.named()
	if named && (input.DismissThrough != nil || input.narrows()) {
		core.WriteError(w, r, apicode.InvalidQuery,
			"name threads or the list's filters with dismiss_through, not both")
		return
	}
	if input.SeenReplies != nil && input.Restore {
		core.WriteError(w, r, apicode.InvalidQuery,
			"a restore clears the marks and takes no seen_replies")
		return
	}
	if input.SeenReplies != nil && !named {
		core.WriteError(w, r, apicode.InvalidQuery,
			"seen_replies goes with threads: under the list's filters the server draws the rows"+
				" itself and holds each of them to what it drew")
		return
	}
	if named && !input.Restore {
		if err := readInboxDismissSeen(&rows, input.SeenReplies, "a dismissal"); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	scope := namedRowsScope
	if named {
		if r, err = (&apiaccess.Server{Server: s.Server}).MarkHiddenThreads(r, slices.Concat(rows.threads, rows.roots)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else {
		if !s.inboxDismissMark(w, r, input.DismissThrough) {
			return
		}
		scope, err = parseInboxReadScope(input.inboxThreadFilters)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.dismissInboxUnder(w, r, actor, inboxDismissPlanOf(input), rows, scope)
}

func (s *Server) refuseNewInboxMute() *apicode.Refused {
	if s.Deps.InboxMuteEnabled {
		return nil
	}
	return core.Errorf(apicode.InboxMuteHeld, "new Inbox mutes are disabled on this server")
}

func (s *Server) muteInbox(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if refusal := s.refuseNewInboxMute(); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	input := core.V2Body[inboxMuteRequest](r)
	decoded, _ := core.DecodedV2(r)
	for name := range decoded.Members {
		switch strings.ToLower(name) {
		case "restore", "dismiss_through", "filter", "set", "items", "kind", "priority", "project", "urgency", "issue", "artifact", "type":
			core.WriteError(w, r, apicode.InvalidQuery, "mute takes named threads with seen_replies and has no restore or filters")
			return
		}
	}
	rows, err := parseInboxDismissRows(input.Threads)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !rows.named() {
		core.WriteError(w, r, apicode.InvalidQuery, "threads must name at least one Reply or Agent thread")
		return
	}
	if err := readInboxDismissSeen(&rows, input.SeenReplies, "a mute"); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r, err = (&apiaccess.Server{Server: s.Server}).MarkHiddenThreads(r, slices.Concat(rows.threads, rows.roots))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.dismissInboxUnder(w, r, actor, inboxMutePlan(), rows, namedRowsScope)
}

func (s *Server) dismissInboxByType(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input inboxTypedDismissRequest
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !s.inboxDismissMark(w, r, input.DismissThrough) {
		return
	}
	scope, err := parseInboxTypedScope(input.inboxTypedThreadFilters)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	plan := inboxDismissPlanOf(inboxDismissRequest{DismissThrough: input.DismissThrough, Restore: input.Restore})
	s.dismissInboxUnder(w, r, actor, plan, inboxDismissRows{}, scope)
}

func (s *Server) inboxDismissMark(w http.ResponseWriter, r *http.Request, through *string) bool {
	if through == nil {
		core.WriteError(w, r, apicode.InvalidState, "dismiss_through is required")
		return false
	}
	if _, err := parseAgentStateCutoff(s.Clock().Now(), "dismiss_through", through); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

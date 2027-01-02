package inbox

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type inboxMuteRequest struct {
	Threads     []string                   `json:"threads" required:"true"`
	SeenReplies map[string]json.RawMessage `json:"seen_replies" required:"true"`
}

var inboxMuteThreads = `
	update user_threads t
	set dismissed_at = coalesce(t.dismissed_at, least($2::text::timestamptz, now())),
	    read_through = greatest(t.read_through, t.replied_at, now()),
	    muted = true
	from unnest($3::uuid[], $4::text[], $5::bigint[]) as seen(thread_id, project_key, version)
	join user_threads prior on prior.login = $1 and prior.thread_id = seen.thread_id
	where t.login = $1 and t.thread_id = seen.thread_id and t.project_key = seen.project_key
	  and not t.muted and t.version = seen.version and ` + store.ProjectThreadPartSQL("t") + `
	  and (t.replied_at is not null or t.dismissed_at is not null)
	  and ` + inboxsql.ReplyIsNotOpenAskFor("t.thread_id", "$1") + `
	returning t.project_key, prior.dismissed_at is null`

func inboxMutePlan() inboxDismissPlan {
	return inboxDismissPlan{markThreads: inboxMuteThreads}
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
	if len(rows.roots) > 0 {
		core.WriteError(w, r, apicode.InboxMuteAgentThread,
			inboxDismissAgentPrefix+rows.roots[0]+" names an Agent thread: mute takes "+inboxDismissReplyPrefix+"<id> threads alone")
		return
	}
	if !rows.named() {
		core.WriteError(w, r, apicode.InvalidQuery, "threads must name at least one Reply thread")
		return
	}
	if err := readInboxDismissSeen(&rows, input.SeenReplies, "a mute"); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	r, err = (&apiaccess.Server{Server: s.Server}).MarkHiddenThreads(r, slices.Clone(rows.threads))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	scope := inboxReadScope{reply: true, priorityNone: true, projectNone: true, urgencyNone: true}
	s.dismissInboxUnder(w, r, actor, inboxMutePlan(), rows, scope)
}

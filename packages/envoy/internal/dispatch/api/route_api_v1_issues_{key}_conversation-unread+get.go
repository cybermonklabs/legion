package api

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/conversation-unread",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Count comment and question threads with activity at or after since. A comment's resolution or decided suggestion closes its thread. All question states other than open are closed. Filter is all, open, or closed. The answer is one number, without the threads.",
	Handler:     (*server).getConversationUnread,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: 0, Params: conversationUnreadQuery{}},
})

type conversationUnreadQuery struct {
	Since  string `query:"since" required:"true"`
	Filter string `query:"filter" enum:"all,open,closed" required:"true"`
}

func conversationActivityAtOrAfter(column string) string {
	return `(` + column + ` > $2 or (` + column + ` = $2 and $4 = 0))`
}

func conversationTextActivityAtOrAfter(text string) string {
	micro := `regexp_replace(` + text + `, '(\.\d{6})\d+', '\1')::timestamptz`
	nanos := `coalesce(rpad(substring(` + text + ` from '\.\d{6}(\d{1,3})'), 3, '0')::int, 0)`
	return `(` + micro + ` > $2 or (` + micro + ` = $2 and ` + nanos + ` >= $4))`
}

var conversationUnreadSQL = `
select
 (select count(*) from comments root
  where root.issue_key = $1 and root.reply_to is null and root.ask_id is null
    and ($3 = 'all' or ($3 = 'closed') = (root.resolved or root.suggestion->>'accepted' is not null))
    and (` + conversationActivityAtOrAfter("root.created_at") + ` or exists (
      select 1 from comments reply
      where reply.issue_key = root.issue_key and reply.reply_to = root.id
        and reply.ask_id is null and ` + conversationActivityAtOrAfter("reply.created_at") + `)))
 + (select count(*) from asks a
  where a.issue_key = $1
    and ($3 = 'all' or ($3 = 'open') = (` + asks.NodeStateOf("a") + ` = 'open'))
    and (` + conversationActivityAtOrAfter("a.created_at") + `
      or ` + conversationTextActivityAtOrAfter(asks.NodeAnsweredAtTextOf("a")) + `
      or ` + conversationTextActivityAtOrAfter(`(`+asks.NodeResolutionOf("a")+`)->>'at'`) + `
      or exists (select 1 from comments c where c.ask_id = a.id and ` + conversationActivityAtOrAfter("c.created_at") + `)))`

func (s *server) getConversationUnread(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return
	}
	query := r.URL.Query()
	since, err := time.Parse(time.RFC3339Nano, query.Get("since"))
	if err != nil || len(query["since"]) != 1 {
		writeError(w, r, apicode.InvalidQuery, "since must be one RFC 3339 timestamp")
		return
	}
	filter := query.Get("filter")
	if len(query["filter"]) != 1 || (filter != "all" && filter != "open" && filter != "closed") {
		writeError(w, r, apicode.InvalidQuery, "filter must be all, open, or closed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	var count int
	if err := s.deps.Store.Pool.QueryRow(ctx, conversationUnreadSQL, key, since.Truncate(time.Microsecond), filter, since.Nanosecond()%1000).Scan(&count); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, count)
}

package inbox

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var myAgentRootIsDirect = `
		exists (
			select 1 from (
				select m.id, m.issue_key, m.in_reply_to, m.target, m.author, m.body
				from messages m where m.id = d.message_id
				offset 0
			) root
			where ` + inboxsql.MyAgentRootFilter("root") + `
			offset 0
		)`

var (
	myAgentDismissedRootsHead = inboxsql.MyAgentMarks + `
	roots as (
		select d.message_id as root_id, d.dismissed_at
		from user_agent_thread_dismissed d
		where d.login = $1
		  and ` + myAgentRootIsDirect
	myAgentDismissedCursor = `
		  and (d.dismissed_at, d.message_id) < ($5::text::timestamptz, $6::uuid)`
	myAgentDismissedPageCut = `
		order by d.dismissed_at desc, d.message_id desc
		limit $4
	)`
	myAgentDismissedRootsEnd = `
	)`
	myAgentDismissedRoots = myAgentDismissedRootsHead + myAgentDismissedRootsEnd
	myAgentDismissedPage  = myAgentDismissedRootsHead + myAgentDismissedPageCut
	myAgentDismissedFrom  = myAgentDismissedRootsHead + myAgentDismissedCursor + myAgentDismissedPageCut
)

const myAgentRowsOrder = `
	order by agent.replied_at desc, r.root_id desc
	limit $4`

const myAgentCountedColumns = inboxsql.MyAgentRowColumns + `,
	       count(*) over ()::int as total`

func myAgentCountedRowsSelect(viewer string) string {
	return myAgentCountedColumns + inboxsql.MyAgentRootsWithFacts(viewer)
}

var (
	myAgentRowsQuery             = inboxsql.MyAgentUnreadRoots("") + inboxsql.MyAgentRowsSelect("") + myAgentRowsOrder
	myAgentCountedRowsQuery      = inboxsql.MyAgentUnreadRoots("") + myAgentCountedRowsSelect("") + myAgentRowsOrder
	myAgentInboxRowsQuery        = inboxsql.MyAgentInboxRoots + inboxsql.MyAgentRowsSelect("") + myAgentRowsOrder
	myAgentCountedInboxRowsQuery = inboxsql.MyAgentInboxRoots + myAgentCountedRowsSelect("") + myAgentRowsOrder
	myAgentDismissedRowsQuery    = myAgentDismissedPage + inboxsql.MyAgentRowsSelect("")
	myAgentDismissedFromQuery    = myAgentDismissedFrom + inboxsql.MyAgentRowsSelect("")
)

func myAgentRootSeen(root, viewerParam string) string {
	return myAgentRootWhere(root, access.ConversationClause("seen_root", viewerParam))
}

func myAgentRootWhere(root, condition string) string {
	return `exists (select 1 from messages seen_root where seen_root.id = ` + root + ` and ` + condition + ` offset 0)`
}

func withSeenConversations(roots, viewerParam string) string {
	return roots + `,
	` + inboxsql.SeenConversations(`with roots as (select root_id from roots)`, viewerParam)
}

func heldMyAgentPageQuery(state string, from *myRepliesCursor, counted, forward bool, viewerParam string) string {
	if state == myRepliesStateDismissed {
		head := myAgentDismissedRootsHead + `
		  and ` + myAgentRootWhere("d.message_id", access.ConversationClause("seen_root", viewerParam)+`
			and `+inboxsql.MyAgentRootAnswered("seen_root", viewerParam))
		if forward {
			return myAgentDismissedForward(head, from, viewerParam)
		}
		if from != nil {
			head += myAgentDismissedCursor
		}
		return head + myAgentDismissedPageCut + inboxsql.MyAgentRowsSelect(viewerParam)
	}
	roots, rows := inboxsql.MyAgentUnreadRoots(viewerParam), inboxsql.MyAgentRowsSelect(viewerParam)
	if state == myRepliesStateInbox {
		roots = inboxsql.MyAgentInboxRoots
	}
	if counted {
		rows = myAgentCountedRowsSelect(viewerParam)
	}
	return withSeenConversations(roots, viewerParam) + rows + `
	where ` + inboxsql.ConversationSeen("r.root_id", viewerParam) + myAgentRowsOrder
}

func myAgentPageQuery(state string, from *myRepliesCursor, counted bool) string {
	switch state {
	case myRepliesStateInbox:
		if counted {
			return myAgentCountedInboxRowsQuery
		}
		return myAgentInboxRowsQuery
	case myRepliesStateDismissed:
		if from != nil {
			return myAgentDismissedFromQuery
		}
		return myAgentDismissedRowsQuery
	default:
		if counted {
			return myAgentCountedRowsQuery
		}
		return myAgentRowsQuery
	}
}

func (s *Server) ScanMyAgentRows(rows pgx.Rows, counted bool) ([]displaymodel.MyReplyRow, int, error) {
	read := []displaymodel.MyReplyRow{}
	total := 0
	for rows.Next() {
		var extra []any
		if counted {
			extra = append(extra, &total)
		}
		row, err := scanMyAgentRow(rows, s.Deps.Origins, extra...)
		if err != nil {
			return nil, 0, err
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list my agent threads: %w", err)
	}
	return read, total, nil
}

func scanMyAgentRow(scanned pgx.Row, origins text.Origins, extra ...any) (displaymodel.MyReplyRow, error) {
	row := displaymodel.MyReplyRow{Kind: myReplyKindAgent, Reply: displaymodel.MyReplyReply{Kind: "reply"}}
	var session, subject, body string
	var author []byte
	var repliedAt time.Time
	if err := scanned.Scan(append([]any{
		&row.ThreadID, &session, &repliedAt, &row.DismissedAt, &subject,
		&row.Reply.ID, &author, &body, &row.Reply.CreatedAt,
		&row.UnreadCount, &row.UnreadReplyIDs,
	}, extra...)...); err != nil {
		return displaymodel.MyReplyRow{}, fmt.Errorf("scan my agent thread: %w", err)
	}
	if err := json.Unmarshal(author, &row.Reply.Author); err != nil {
		return displaymodel.MyReplyRow{}, fmt.Errorf("decode my agent reply author: %w", err)
	}
	row.Ref = "/agents/" + session + "/live"
	row.Subject, row.SubjectPiece = refs.FirstLine(subject, origins)
	row.Reply.FirstLine, _ = refs.FirstLine(body, origins)
	row.NamedDocument = model.NamedDocumentOf(model.TextScope{Named: true})
	row.Reply.NamedDocument = row.NamedDocument
	row.Unread = row.UnreadCount > 0
	row.Session = &model.MyReplySession{ID: session}
	return row, nil
}

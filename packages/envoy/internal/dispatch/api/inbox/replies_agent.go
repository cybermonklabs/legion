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
				select c.id, c.direct_session_id, c.reply_to, c.author, c.body
				from comments c where c.id = d.thread_id
				offset 0
			) root
			where ` + inboxsql.MyAgentRootFilter("root") + `
			offset 0
		)`

func myAgentDismissedRootsHead(viewer string) string {
	return inboxsql.MyAgentMarks + `
	roots as (
		select d.thread_id as root_id, d.dismissed_at, d.read_through, d.dismissed_at as dismissal
		from ` + inboxsql.AgentDismissals(viewer) + ` d
		where ` + myAgentRootIsDirect
}

func myAgentDismissedRoots(viewer string) string {
	return myAgentDismissedRootsHead(viewer) + `
	)`
}

var (
	myAgentDismissedCursor = `
		  and (d.dismissed_at, d.thread_id) < ($5::text::timestamptz, $6::uuid)`
	myAgentDismissedPageCut = `
		order by d.dismissed_at desc, d.thread_id desc
		limit $4
	)`
	myAgentDismissedPage = myAgentDismissedRootsHead(inboxsql.EveryRow) + myAgentDismissedPageCut
	myAgentDismissedFrom = myAgentDismissedRootsHead(inboxsql.EveryRow) + myAgentDismissedCursor + myAgentDismissedPageCut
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
	myAgentRowsQuery             = inboxsql.MyAgentUnreadRoots(inboxsql.EveryRow) + inboxsql.MyAgentRowsSelect(inboxsql.EveryRow) + myAgentRowsOrder
	myAgentCountedRowsQuery      = inboxsql.MyAgentUnreadRoots(inboxsql.EveryRow) + myAgentCountedRowsSelect(inboxsql.EveryRow) + myAgentRowsOrder
	myAgentInboxRowsQuery        = inboxsql.MyAgentInboxRoots(inboxsql.EveryRow) + inboxsql.MyAgentRowsSelect(inboxsql.EveryRow) + myAgentRowsOrder
	myAgentCountedInboxRowsQuery = inboxsql.MyAgentInboxRoots(inboxsql.EveryRow) + myAgentCountedRowsSelect(inboxsql.EveryRow) + myAgentRowsOrder
	myAgentDismissedRowsQuery    = myAgentDismissedPage + inboxsql.MyAgentRowsSelect(inboxsql.EveryRow)
	myAgentDismissedFromQuery    = myAgentDismissedFrom + inboxsql.MyAgentRowsSelect(inboxsql.EveryRow)
)

func myAgentRootListed(root, viewerParam string) string {
	return `case when ` + access.EveryRowSeen(viewerParam) + ` then true else exists (
			select 1 from comments seen_root where seen_root.id = ` + root + ` and ` + access.ConversationClause("seen_root", viewerParam) + `
			and ` + inboxsql.MyAgentRootAnswered("seen_root", viewerParam) + ` offset 0) end`
}

func heldMyAgentPageQuery(state string, from *myRepliesCursor, counted, forward bool, viewerParam string) string {
	if state == myRepliesStateDismissed {
		head := myAgentDismissedRootsHead(viewerParam) + `
		  and ` + myAgentRootListed("d.thread_id", viewerParam)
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
		roots = inboxsql.MyAgentInboxRoots(viewerParam)
	}
	if counted {
		rows = myAgentCountedRowsSelect(viewerParam)
	}
	return roots + `,
	` + inboxsql.SeenConversations(`with roots as (select root_id from roots)`, viewerParam) + rows + `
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

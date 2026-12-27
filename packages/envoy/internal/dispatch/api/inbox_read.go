package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func inboxReplyMatchQuery(source, mark string) string {
	return `
	with recursive reply_visibility as materialized (select ` + access.ResolveArgumentSQL("$9") + ` as arg),
	matched as materialized (
		select u.thread_id, u.` + mark + `
		` + source + `
	), owned as materialized (
		select m.thread_id, owner.issue_key, owner.artifact_id, owner.version, owner.project_key
		from matched m
		join lateral (
			select u.kind, u.issue_key, u.artifact_id, u.project_key, u.version
			from user_threads u
			where u.login = $1 and u.thread_id = m.thread_id
			offset 0
		) owner on true
		where m.` + mark + ` <= least($4::text::timestamptz, now())
		  and ` + inboxsql.ThreadVisible("owner.project_key", "(select arg from reply_visibility)") + `
		  and ($7::text[] is null or owner.project_key = any($7::text[]))
		  and ($8::text[] is null or case owner.kind
			when 'ask' then (select ` + inboxsql.AskThreadTypeOf("a") + ` from asks a where a.id = m.thread_id)
			else owner.kind end = any($8::text[]))
	), subjects as (
		select distinct o.issue_key as key
		from owned o
		where $5::int[] is not null and o.issue_key is not null
	), ` + refs.IssuePriorityTerms + `
	select o.thread_id::text, o.issue_key, o.artifact_id::text, o.version, o.project_key
	from owned o
	` + refs.IssuePriorityJoinOn("o.issue_key") + `
	where $5::int[] is null or ` + refs.IssuePriorityResolved + ` = any($5::int[])
	   or ($6::boolean and ` + refs.IssuePriorityResolved + ` is null)
	order by o.thread_id`
}

var inboxReadReplyThreads = inboxReplyMatchQuery(inboxsql.MyRepliesUnread, "replied_at")

func inboxAgentRootsQuery(roots, replies, match string) string {
	return roots + `
	select r.root_id::text, agent.session_id, ` + replies + `, ` + inboxAgentNewestReply +
		inboxsql.MyAgentRootsWithFacts + `
	where ` + match + `
	order by r.root_id`
}

const (
	inboxAgentUnreadReplies  = `agent.unread_reply_ids`
	inboxAgentRepliedThrough = `agent.replied_at <= least($4::text::timestamptz, now())`
	inboxAgentNewestReply    = `agent.reply_id::text`
)

var inboxReadAgentThreads = inboxAgentRootsQuery(
	inboxsql.MyAgentUnreadRoots, inboxAgentUnreadReplies, inboxAgentRepliedThrough)

const inboxReadLockThreads = `
	select 1 from user_threads t
	join unnest($2::uuid[], $3::text[]) as captured(thread_id, project_key)
	  on t.thread_id = captured.thread_id and t.project_key = captured.project_key
	where t.login = $1
	order by t.thread_id
	for no key update of t`

func lockInboxThreads(ctx context.Context, tx pgx.Tx, login string, threads []string, projects map[string]string) error {
	if err := store.ExecLockWait(ctx, tx, inboxReadLockThreads, login, threads, inboxDismissSeenOf(projects, threads)); err != nil {
		return fmt.Errorf("lock the caller's threads: %w", err)
	}
	return nil
}

const inboxReadMarkThreads = `
	update user_threads t set read_through = least($2::text::timestamptz, now())
	from unnest($3::uuid[], $4::text[]) as captured(thread_id, project_key)
	where t.login = $1 and t.thread_id = captured.thread_id and t.project_key = captured.project_key
	  and t.read_through < least($2::text::timestamptz, now())
	returning t.project_key`

const inboxReadMarkAgentReplies = `
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $1, wanted.session_id, wanted.reply_id
	from unnest($2::text[], $3::uuid[]) with ordinality as wanted(session_id, reply_id, position)
	where not exists (
		select 1 from messages
		join user_agent_read on user_agent_read.login = $1 and user_agent_read.session_id = wanted.session_id
		where messages.id = wanted.reply_id and messages.created_at <= user_agent_read.read_through
	)
	order by wanted.position
	on conflict do nothing
	returning session_id, reply_id::text`

const inboxReadStatementTimeout = 10 * time.Second

func (s *server) boundInboxStatements() string {
	return fmt.Sprintf("set local statement_timeout = '%dms'", cmp.Or(s.inboxStatementBound, inboxReadStatementTimeout).Milliseconds())
}

type inboxReadRequest struct {
	ReadThrough *string `json:"read_through"`
	inboxThreadFilters
}

type inboxTypedReadRequest struct {
	ReadThrough *string `json:"read_through"`
	inboxTypedThreadFilters
}

type inboxReadResponse struct {
	Marked int `json:"marked"`
}

type inboxReadThreads struct {
	threads       []string
	projects      map[string]string
	documents     []string
	issues        []string
	sessions      []string
	replies       []string
	roots         map[string]string
	agentRoots    []string
	rootSessions  map[string]string
	replyVersions map[string]int64
	rootVersions  map[string]string
	drawnUnread   []string
}

func newInboxReadThreads() inboxReadThreads {
	return inboxReadThreads{
		projects: map[string]string{},
		roots:    map[string]string{}, rootSessions: map[string]string{},
		replyVersions: map[string]int64{}, rootVersions: map[string]string{},
	}
}

func (read inboxReadThreads) selectThreads(threads, roots []string) inboxReadThreads {
	selected := newInboxReadThreads()
	for _, thread := range threads {
		if project, captured := read.projects[thread]; captured {
			selected.threads = append(selected.threads, thread)
			selected.projects[thread] = project
			selected.replyVersions[thread] = read.replyVersions[thread]
		}
	}
	for _, root := range roots {
		if session, captured := read.rootSessions[root]; captured {
			selected.agentRoots = append(selected.agentRoots, root)
			selected.rootSessions[root] = session
			selected.rootVersions[root] = read.rootVersions[root]
		}
	}
	for index, reply := range read.replies {
		if _, captured := selected.rootSessions[read.roots[reply]]; captured {
			selected.replies = append(selected.replies, reply)
			selected.sessions = append(selected.sessions, read.sessions[index])
			selected.roots[reply] = read.roots[reply]
		}
	}
	selected.drawnUnread = read.drawnUnread
	return selected
}

func (s *server) markInboxRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input inboxReadRequest
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.markInboxReadUnder(w, r, actor, input.ReadThrough, func() (inboxReadScope, error) {
		return parseInboxReadScope(input.inboxThreadFilters)
	})
}

func (s *server) markInboxReadByType(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input inboxTypedReadRequest
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.markInboxReadUnder(w, r, actor, input.ReadThrough, func() (inboxReadScope, error) {
		return parseInboxTypedScope(input.inboxTypedThreadFilters)
	})
}

func (s *server) markInboxReadUnder(
	w http.ResponseWriter, r *http.Request, actor model.Actor, readThrough *string,
	scopeOf func() (inboxReadScope, error),
) {
	if readThrough == nil {
		writeError(w, r, apicode.InvalidState, "read_through is required")
		return
	}
	if _, err := parseAgentStateCutoff(s.clock().Now(), "read_through", readThrough); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	scope, err := scopeOf()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	marked, events, err := s.markInboxReadThreads(r, actor, *readThrough, scope)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), events...)
	WriteJSON(w, http.StatusOK, inboxReadResponse{Marked: marked})
}

// markInboxReadThreads captures eligible threads and their projects, takes their owners, writes
// the three marks and appends one event per project and per session it touched. It answers how
// many threads it marked and the events to publish once it has committed. Row locks and updates
// retain the captured login, thread and project pairs; events name only rows actually moved.
//
// This comment is where the Inbox's read-mark lock order is written down. putThreadRead
// (api/replies.go), the dismiss route (api/inbox_dismiss.go), the lock statements above and the
// race tests point here rather than saying it again.
//
// The order is the person's marks lock, then document owners, issue owners and project owners,
// then the root of every Agent thread a dismissal writes a mark for, then the caller's rows,
// then the agent rows it writes.
// Mark all read takes neither step 3 nor step 5 because it writes no dismissal.
// An own Agent reply takes the person's marks lock, then its root in the write phase, then
// writes the individual reply read marks and no dismissal (createStoredMessage, own_dismiss.go).
// An Agent thread has no issue or document owner to lock.
//
//  0. the advisory lock of the caller's marks
//     (lockPersonMarks, marksBesideTheInbox), before it reads the threads it marks;
//  1. the owner of every thread it marks, in shared mode (store.LockOwnersShared), documents
//     then issues, each statement taking its own in ascending lock-key order
//     (lockInboxReadOwners);
//  2. every captured project, exclusively through store.LockOwners, in sorted lock-key order;
//  3. the root message of every Agent thread a dismissal writes a mark for, `for update`, in
//     ascending id order (inboxDismissLockAgentRoots, api/inbox_dismiss.go), which the version
//     check that follows reads each thread under (inboxDismissCheckAgentRoots) before the insert
//     writes any mark;
//  4. the caller's captured user_threads rows, `for no key update`, in ascending thread_id order
//     (inboxReadLockThreads), which the update that follows re-locks;
//  5. the caller's own user_agent_thread_dismissed rows, `for no key update`, in ascending
//     message_id order (inboxDismissLockAgentThreads, api/inbox_dismiss.go), which the insert
//     or the delete that follows re-locks;
//  6. the caller's dead user_agent_reply_read rows, `for no key update`, in ascending reply_id
//     order, which the same statement deletes (pruneAgentReplies, api/state.go); the other
//     writer of that table, putUserAgentState, takes them in that order too.
//
// Step 3 comes before the caller's rows because that is the order a session's reply takes those
// two in. Postgres fires a table's row triggers in name order, so on messages
// user_agent_thread_dismissed_clear (migration 20261105093507) runs before user_threads_message
// (0095, attached by 0097) on an issue message, and on an Agent thread's reply it is the only
// one of the two that runs at all: that other trigger returns at once for a message with no
// issue key, and an Agent thread's messages carry none. So a session's reply takes the thread's
// root - the row the clear trigger locks before its delete - before any row of this caller's it
// reaches. A dismiss that took the caller's rows first and the root second would be the opposite
// order, and the two would meet each holding what the other waits for.
//
// PUT /api/v1/me/threads/{id}/read retains its exclusive item-owner boundary, then takes the
// captured project before its guarded update (putThreadRead, api/replies.go). Named v2 read
// marks already take exclusive item owners in their bulk read phase and call writeThreadReadIn
// without acquiring them again. Dismiss-only bulk marks use shared document and issue owners.
//
// Two presses of this button by one person - two tabs, two devices, a narrowed press against an
// unfiltered one - serialize on their captured projects. Step 4 still takes the caller's rows
// in one order before an update: a plan may otherwise reach them in heap order or index order.
// Both the lock pass and update constrain each row by the captured login, thread and project.
// A row inserted after capture or replaced with another project's row remains unchanged.
// A press that moves nothing appends nothing, even if it acquired captured project owners.
//
// An ordinary writer is ordered by the owner instead. A comment, an answer or an issue message
// takes its issue's or document's owner lock (store.LockOwner) before its trigger moves the
// user_threads rows of everyone in the thread; that exclusive lock conflicts with the shared one
// taken here, and every row such a trigger moves belongs to a thread on the owner it holds,
// which is an owner this transaction holds too, since it locks the owner of every
// thread it marks. One of the two therefore waits at the owner while holding nothing the other
// wants, whichever order the writer itself reaches the project in: a block ask's answer appends
// an anchor refresh, and so takes the project, before its own update moves those rows, and it
// is ordered all the same.
//
// The node and tuple store (internal/dispatch/graphstore) adds five invariants rather than a
// sequence of its own. Its writers do not all run their steps in one order - one learns its
// event id before it has a node to write, another writes the node first and moves source_event
// later - so a numbered step would be false for some of them, while each of these holds for
// every writer:
//
//  1. the owner's lock comes first, through store.LockOwner (store/ownerlock.go) or
//     lockArtifactOwner (docs/service.go), as it does for every other writer above: the advisory
//     lock, taken before the read phase reads what the write phase writes, and so before any
//     row of the store is taken. A write that stands under several owners takes all of their
//     locks first, in one call that takes each once, documents no issue owns before issues and
//     then by hash within each kind (store.LockOwners, which store.LockOwnerRows and
//     events.Broker.LockOwners call). The owner's row is taken later, in the write phase, where an
//     event the writer appends takes it;
//  2. a node's graph_nodes row is written before any projection row whose foreign key names it
//     (document_blocks, block_refs and comments, migration 20261109022248), so the write that
//     makes a node and the write that points at it never meet in the opposite order;
//  3. the event is appended before the tuples whose cause it is, so a tuple's source_event
//     names a row the log already holds;
//  4. a graph_nodes write touching several nodes takes them in ascending (kind, id)
//     (graphstore's queueNodes), so two such writes cannot each hold what the other waits for;
//  5. a writer under the revision fence (R23 of this change: the version write, the
//     block index reconciliation tick and the backfill) takes the document's owner lock, through
//     lockArtifactOwner or store.LockOwnerRows, then the document's document_block_versions row
//     `for no key update` (indexOwedDocument, refs' queueStand, graphcensus's
//     lockBlockDocuments, and a document settlement's lockSettlementFence, which takes it before
//     the asks the settlement opens are followed), before it writes a node, a tuple or a
//     projection row, so two passes over one document queue at the fence and the one that loses
//     it has written nothing.
//
// Appending a tuple locks no row of another table: graph_tuples has no foreign key and nothing
// updates or deletes a tuple, so where the append falls in a writer's sequence moves no lock,
// and invariant 3 is about which rows exist, not about which are held. A writer owning no
// issue and no document - an operator's own write, a session-addressed event - takes no owner
// lock at all, and invariant 1 says nothing about it.
//
// The pointer type rules (graphstore's pointerRules) add one row lock to a write's node step. A
// write that asserts or retracts a lens's has_kind tuple without writing that lens's node itself
// takes the lens's graph_nodes row `for no key update`, in a statement of its write phase queued
// after the node rows it writes and before the append of its tuples (graphstore's pointerCheck),
// so two writes asserting a kind of one lens queue at that row and the second reads the first's
// tuple; graphstore.Retarget takes the row of the node whose pointer it moves first, then reads
// the pointers that node holds, and only then writes the move in one graphstore.Write. The
// reasoning write (writeReasoningNodes) takes its issue's owner lock first, as invariant 1 says
// (lockIssueOwner), and writes its nodes in one graphstore.Write. A write that asserts a risk's
// prevented_by - the pointer route's append and retarget, the risk route and the pre-mortem
// conversion - stands under its issue and under the document of each check it points at, which
// another issue may own. It takes all of their owner locks before it reads a node, in one
// store.LockOwnerRows call (api's lockReasoningOwners), so two such writes naming each other's
// issues take the locks they share in one order, and only then reads the check and whether its
// document is retired (graphstore's pointerCheck); its writeReasoningNodes or
// writeReasoningPointer then takes again an issue lock it holds, which returns at once. A
// retirement (docs.RetireDocument, through lockArtifactOwner) and the index pass that marks a
// block gone (under the revision fence, invariant 5) take that document's owner lock first too,
// so an assertion that races either runs wholly before it, and is retracted with the rest, or
// wholly after it, and reads the document retired or the check gone, and is refused.
//
// A run of the command bar (api/going.go) owns no issue and no document, so none of its writes
// takes an owner lock. Its record (recordGoingRequest) writes the run's interaction node, its
// author's node and their tuples in one graphstore.Write, and only then the going_requests row
// that projects the node. A frame of a run takes the run's interaction graph_nodes row
// `for no key update` first, in a transaction of its own (appendGoingEvent, which the answer, a
// reader at the deadline and the sweep all write through), so two frames of one run queue at that
// row and the second reads the sequence the first took. A run a pod of the release before
// recorded with no node gets its node there first: graphstore.WriteRun takes the run's
// going_requests row `for no key update`, writes the node and its tuples in one graphstore.Write,
// and the frame then takes the node's row, which is its own and no other transaction's. Where
// another write committed the node in between and another transaction holds it, the frame takes
// that row without waiting, finds it held, lets its transaction go and begins again once, taking
// the node's row first (lockGoingRun, errGoingRunNodeHeld), so no frame waits on a node's row
// while it holds the run's: the sweep holds a run's node row and then deletes the run's row, which
// waits on that hold, so a frame that waited for the node there would wait on the sweep as the
// sweep waits on it. Then the frame takes the run's going_requests row `for key share`, the lock
// the going_events foreign key takes, appends the frame value tuple and writes the going_events
// row. No frame takes the revision fence. A run is readable for one hour; then the sweep states it
// gone in a transaction of its own (goRunGone), in the frame's order: the run's interaction node
// row `for no key update` (lockGoingRun, which writes the node of a run with no node first, as a
// frame does), one graphstore.WriteState of that node, and then the delete of the run's
// going_requests row, whose foreign key cascades to its going_events rows. It deletes no row of
// graph_nodes or graph_tuples.
//
// A write made for a run (store.WithRun, which withinGoingRun puts on a request that names its
// run, and which every write phase built for that request carries) adds no statement and no
// lock: the append graphstore.QueueWrite and graphstore.QueueCaused queue reads, in its own
// statement, which of the nodes the write marks changed already hold that run's changed_by_run
// tuple, and appends with the write's own tuples those still owed. The read takes no row, so it
// moves no step of the order, and two writes of one node for one run are ordered by what each
// holds before it reads - the node's row, or the owner lock a pointer's write takes first - so the
// second reads the tuple the first committed and appends none.
//
// Six writers write a node only because a run asked them to name what they changed: an issue's
// own field write made for a run (writeIssue, the write core the PATCH and each step of a status
// change run), an edit of an ask's or a comment's words made for one (editAsk, editComment), and
// an edit or a delete of an issue message or a delete of a comment made for one (editMessage,
// deleteMessage, deleteComment). Each takes its owner's lock first - for writeIssue the issue's
// owner lock, which it takes itself before it reads the issue (lockPatchOwners, or
// lockPatchOwnersAndParent for a write of the status or the parent), and the owner of the ask,
// the comment or the message for the others - and plans the node in its read phase
// (graphstore.PlanChangedForRun). Its write phase writes its row (the issue's, or the ask's, the
// comment's or the message's) and every document it writes, then the node (graphstore.QueueNodes),
// the last node row its transaction takes, then its own event, and then what that node states with
// its changed_by_run under that event (graphstore.QueueCaused).
func (s *server) markInboxReadThreads(
	r *http.Request, actor model.Actor, readThrough string, scope inboxReadScope,
) (int, []model.Event, error) {
	ctx := r.Context()
	if scope.wantsReplyThreads() {
		credential, err := s.requestCredentialArgument(r)
		if err != nil {
			return 0, nil, err
		}
		scope.replyCredential = credential
	}
	login := model.CanonicalLogin(actor.ID)
	tx, err := s.begin(ctx)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return 0, nil, fmt.Errorf("bound the mark-all's statements: %w", err)
	}
	if err := lockPersonMarks(ctx, tx, login, marksBesideTheInbox); err != nil {
		return 0, nil, err
	}
	read, err := readInboxReadThreads(ctx, tx, actor, login,
		inboxReadReplyThreads, inboxReadAgentThreads, readThrough, scope)
	if err != nil {
		return 0, nil, err
	}
	if err := lockInboxReadOwners(ctx, tx, read, store.LockOwnersShared); err != nil {
		return 0, nil, err
	}
	if err := lockInboxProjects(ctx, tx, read.projects); err != nil {
		return 0, nil, err
	}

	events := []model.Event{}
	marked := 0
	if len(read.threads) > 0 {
		projects, err := writeInboxThreadMarks(ctx, tx, login, read, inboxReadMarkThreads, []any{readThrough})
		if err != nil {
			return 0, nil, fmt.Errorf("mark the inbox's threads read: %w", err)
		}
		marked += projects.marked
		for _, project := range projects.keys {
			events = append(events, projectOwner(project).event(
				"user_thread_state.updated", actor, model.UserThreadStateEventPayload{Login: login},
			))
		}
	}
	if len(read.replies) > 0 {
		sessions, roots, err := s.markInboxReadAgentReplies(ctx, tx, login, read)
		if err != nil {
			return 0, nil, err
		}
		marked += roots
		for _, session := range sessions {
			events = append(events, userAgentStateEvent(actor, session))
		}
	}
	return s.commitInboxMarks(ctx, tx, marked, events)
}

func (s *server) commitInboxMarks(
	ctx context.Context, tx pgx.Tx, changed int, events []model.Event,
) (int, []model.Event, error) {
	if len(events) == 0 {
		return 0, nil, tx.Rollback(ctx)
	}
	appended := make([]model.Event, 0, len(events))
	for _, event := range events {
		written, err := s.appendEvent(ctx, tx, event)
		if err != nil {
			return 0, nil, err
		}
		appended = append(appended, written)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, nil, err
	}
	return changed, appended, nil
}

func readInboxReadThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string,
	replyThreads, agentThreads string, mark any, scope inboxReadScope,
) (inboxReadThreads, error) {
	read := newInboxReadThreads()
	if scope.wantsReplyThreads() {
		if err := readInboxReplyRows(ctx, tx, &read, replyThreads,
			login, scope.issue, scope.artifact, mark,
			scope.priorities, scope.priorityNone, scope.projects, scope.types, scope.replyCredential); err != nil {
			return read, err
		}
	}
	if scope.wantsAgentThreads() {
		args := append(unreadDirectRepliesArgs(actor.ID, nil), mark)
		if err := readInboxAgentRows(ctx, tx, &read, agentThreads, args); err != nil {
			return read, err
		}
	}
	return read, nil
}

func readInboxReplyRows(
	ctx context.Context, tx pgx.Tx, read *inboxReadThreads, query string, args ...any,
) error {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read the inbox's threads: %w", err)
	}
	defer rows.Close()
	documents, issues := map[string]struct{}{}, map[string]struct{}{}
	var thread string
	var project string
	var issueKey, artifactID *string
	var version int64
	for rows.Next() {
		if err := rows.Scan(&thread, &issueKey, &artifactID, &version, &project); err != nil {
			return fmt.Errorf("scan one of the inbox's threads: %w", err)
		}
		read.threads = append(read.threads, thread)
		read.replyVersions[thread] = version
		read.projects[thread] = project
		if issueKey != nil {
			issues[*issueKey] = struct{}{}
		} else if artifactID != nil {
			documents[*artifactID] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the inbox's threads: %w", err)
	}
	read.documents = slices.Sorted(maps.Keys(documents))
	read.issues = slices.Sorted(maps.Keys(issues))
	return nil
}

func readInboxAgentRows(
	ctx context.Context, tx pgx.Tx, read *inboxReadThreads, query string, args []any,
) error {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read the inbox's agent threads: %w", err)
	}
	defer rows.Close()
	sessions := map[string]string{}
	var root, session, newest string
	var replies []string
	for rows.Next() {
		if err := rows.Scan(&root, &session, &replies, &newest); err != nil {
			return fmt.Errorf("scan one of the inbox's agent threads: %w", err)
		}
		read.agentRoots = append(read.agentRoots, root)
		read.rootSessions[root] = session
		read.rootVersions[root] = newest
		for _, reply := range replies {
			read.replies = append(read.replies, reply)
			read.roots[reply] = root
			sessions[reply] = session
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the inbox's agent threads: %w", err)
	}
	slices.Sort(read.agentRoots)
	slices.Sort(read.replies)
	read.sessions = make([]string, 0, len(read.replies))
	for _, reply := range read.replies {
		read.sessions = append(read.sessions, sessions[reply])
	}
	return nil
}

func lockInboxReadOwners(
	ctx context.Context, tx pgx.Tx, read inboxReadThreads,
	lock func(context.Context, store.OwnerLocker, ...store.Owner) error,
) error {
	documents := make([]store.Owner, 0, len(read.documents))
	for _, document := range read.documents {
		documents = append(documents, store.ArtifactOwner(document))
	}
	if err := lock(ctx, tx, documents...); err != nil {
		return fmt.Errorf("lock the marked threads' documents: %w", err)
	}
	issues := make([]store.Owner, 0, len(read.issues))
	for _, issue := range read.issues {
		issues = append(issues, store.IssueOwner(issue))
	}
	if err := lock(ctx, tx, issues...); err != nil {
		return fmt.Errorf("lock the marked threads' issues: %w", err)
	}
	return nil
}

func lockInboxProjects(ctx context.Context, tx pgx.Tx, projects map[string]string) error {
	unique := make(map[string]struct{}, len(projects))
	owners := make([]store.Owner, 0, len(projects))
	for _, project := range projects {
		if _, found := unique[project]; !found {
			unique[project] = struct{}{}
			owners = append(owners, store.ProjectOwner(project))
		}
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return fmt.Errorf("lock the captured threads' projects: %w", err)
	}
	return nil
}

type inboxReadMarked struct {
	marked int
	keys   []string
}

func writeInboxThreadMarks(
	ctx context.Context, tx pgx.Tx, login string, read inboxReadThreads, query string, mark []any, seen ...any,
) (inboxReadMarked, error) {
	moved := inboxReadMarked{}
	if err := lockInboxThreads(ctx, tx, login, read.threads, read.projects); err != nil {
		return moved, err
	}
	args := inboxMarkArgs(login, mark, read.threads, inboxDismissSeenOf(read.projects, read.threads))
	rows, err := tx.Query(ctx, query, append(args, seen...)...)
	if err != nil {
		return moved, err
	}
	defer rows.Close()
	projects := map[string]struct{}{}
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return moved, err
		}
		moved.marked++
		projects[project] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return moved, err
	}
	moved.keys = slices.Sorted(maps.Keys(projects))
	return moved, nil
}

func inboxMarkArgs(login string, mark []any, rows []string, seen ...any) []any {
	return append(append(append([]any{login}, mark...), rows), seen...)
}

func (s *server) markInboxReadAgentReplies(
	ctx context.Context, tx pgx.Tx, login string, read inboxReadThreads,
) ([]string, int, error) {
	rows, err := tx.Query(ctx, inboxReadMarkAgentReplies, login, read.sessions, read.replies)
	if err != nil {
		return nil, 0, fmt.Errorf("mark the inbox's agent replies read: %w", err)
	}
	defer rows.Close()
	sessions, roots := map[string]struct{}{}, map[string]struct{}{}
	for rows.Next() {
		var session, reply string
		if err := rows.Scan(&session, &reply); err != nil {
			return nil, 0, fmt.Errorf("scan a marked agent reply: %w", err)
		}
		sessions[session] = struct{}{}
		roots[read.roots[reply]] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("mark the inbox's agent replies read: %w", err)
	}
	touched := slices.Sorted(maps.Keys(sessions))
	if len(touched) > 0 {
		if _, err := tx.Exec(ctx, pruneAgentReplies, login, touched); err != nil {
			return nil, 0, fmt.Errorf("prune the agent replies the read marks cover: %w", err)
		}
	}
	return touched, len(roots), nil
}

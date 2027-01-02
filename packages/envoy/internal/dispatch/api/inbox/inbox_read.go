package inbox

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
		  and owner.project_key is not null
		  and ` + inboxsql.ThreadVisible("owner.project_key", "(select arg from reply_visibility)") + `
		  and ($7::text[] is null or owner.project_key = any($7::text[]))
		  and ($8::text[] is null or case
			when owner.kind = 'ask' then (select a.type from ` + askrows.Judged(askrows.ID, askrows.Type) + ` a where a.id = m.thread_id)
			when owner.kind in ('comment', 'message') and exists (
				select from check_ins ci where ci.thread_id = m.thread_id and ci.state <> 'removed'
			) then '` + inboxThreadTypeCheckIn + `'
			when owner.kind = 'message' then 'comment'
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

const agentVisibility = `(select arg from agent_visibility)`

func agentVisibilityOf(credential string) string {
	return `,
	agent_visibility as materialized (select ` + access.ResolveArgumentSQL(credential) + ` as arg)`
}

func inboxAgentRootsQuery(roots, replies, match string) string {
	return roots + agentVisibilityOf("$5") + `,
	matched as materialized (
		select r.root_id, agent.session_id, ` + replies + ` as replies, ` + inboxAgentNewestReply + ` as newest` +
		inboxsql.MyAgentRootsWithFacts(agentVisibility) + `
		where ` + match + `
	)
	select root_id::text, session_id, replies, newest from matched
	order by root_id`
}

func inboxSeenAgentRootsQuery(roots, replies, match string) string {
	return inboxAgentRootsQuery(roots, replies, match+` and `+agentRootSeen("r.root_id", agentVisibility))
}

func agentRootSeen(root, viewer string) string {
	return `case when ` + access.EveryRowSeen(viewer) + ` then true else exists (
			select from comments root where root.id = ` + root + ` and ` + access.ConversationClause("root", viewer) + ` offset 0) end`
}

const (
	inboxAgentUnreadReplies  = `agent.unread_reply_ids`
	inboxAgentRepliedThrough = `agent.replied_at <= least($4::text::timestamptz, now())`
	inboxAgentNewestReply    = `agent.reply_id::text`
)

var inboxReadAgentThreads = inboxSeenAgentRootsQuery(
	inboxsql.MyAgentUnreadRoots(""), inboxAgentUnreadReplies, inboxAgentRepliedThrough)

const inboxReadLockThreads = `
	select 1 from user_threads t
	join unnest($2::uuid[], $3::text[]) as found(thread_id, project_key)
	  on t.thread_id = found.thread_id and t.project_key = found.project_key
	where t.login = $1
	order by t.thread_id
	for no key update of t`

func lockInboxThreads(ctx context.Context, tx pgx.Tx, login string, read inboxReadThreads) error {
	if _, err := store.LockRows(ctx, tx, inboxReadLockThreads, login, read.threads, read.threadProjects()); err != nil {
		return fmt.Errorf("lock the caller's threads: %w", err)
	}
	return nil
}

const inboxReadMarkThreads = `
	update user_threads t set read_through = least($2::text::timestamptz, now())
	from unnest($3::uuid[], $4::text[]) as found(thread_id, project_key)
	where t.login = $1 and t.thread_id = found.thread_id and t.project_key = found.project_key
	  and t.read_through < least($2::text::timestamptz, now())
	returning t.project_key`

const inboxReadMarkAgentReplies = `
	insert into user_agent_reply_read (login, session_id, reply_id)
	select $1, wanted.session_id, wanted.reply_id
	from unnest($2::text[], $3::uuid[]) with ordinality as wanted(session_id, reply_id, position)
	where not exists (
		select 1 from comments
		join user_agent_read on user_agent_read.login = $1 and user_agent_read.session_id = wanted.session_id
		where comments.id = wanted.reply_id and comments.created_at <= user_agent_read.read_through
	)
	order by wanted.position
	on conflict do nothing
	returning session_id, reply_id::text`

const inboxReadStatementTimeout = 10 * time.Second

func (s *Server) boundInboxStatements() string {
	return store.StatementTimeoutSetting(cmp.Or(s.InboxStatementBound, inboxReadStatementTimeout))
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

type lastMarkStep func(tx pgx.Tx, changed int, appended []model.Event) error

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

func (read inboxReadThreads) threadProjects() []string {
	return inboxDismissSeenOf(read.projects, read.threads)
}

func (read inboxReadThreads) only(threads []string) inboxReadThreads {
	only := newInboxReadThreads()
	for _, thread := range threads {
		if project, found := read.projects[thread]; found {
			only.threads = append(only.threads, thread)
			only.projects[thread] = project
		}
	}
	return only
}

func (s *Server) markInboxRead(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input inboxReadRequest
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.markInboxReadUnder(w, r, actor, input.ReadThrough, func() (inboxReadScope, error) {
		return parseInboxReadScope(input.inboxThreadFilters)
	})
}

func (s *Server) markInboxReadByType(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input inboxTypedReadRequest
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.markInboxReadUnder(w, r, actor, input.ReadThrough, func() (inboxReadScope, error) {
		return parseInboxTypedScope(input.inboxTypedThreadFilters)
	})
}

func (s *Server) markInboxReadUnder(
	w http.ResponseWriter, r *http.Request, actor model.Actor, readThrough *string,
	scopeOf func() (inboxReadScope, error),
) {
	if readThrough == nil {
		core.WriteError(w, r, apicode.InvalidState, "read_through is required")
		return
	}
	if err := checkAgentStateCutoff(s.Clock().Now(), "read_through", readThrough); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	scope, err := scopeOf()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var response inboxReadResponse
	events, committed, err := s.markInboxReadThreads(r, actor, *readThrough, scope, func(tx pgx.Tx, marked int, appended []model.Event) error {
		response.Marked = marked
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: response, Events: appended})
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), committed, events...)
	routing.WriteJSON(w, http.StatusOK, response)
}

// markInboxReadThreads is the one transaction: it reads the threads, takes their owners and
// their projects, writes the three marks and appends one event per project and per session it
// touched. It gives last how many threads it marked, and answers the events to publish once it
// has committed. Its opening takes every lock up to step 5 and runs again after each wait, but it
// reads the threads only once: a thread that comes while the press waits stays as it is.
//
// This comment is where the lock order of the Inbox's marks is written down. Every route that
// calls this function or dismissInboxThreads (inbox_dismiss.go) follows it: the POST routes read,
// read-by-type, dismiss and dismiss-by-type under /api/v1/me/inbox, and PATCH /api/v2/me/marks with
// a filter. PUT /api/v1/me/threads/{id}/read and the PATCH routes that name items follow the part of
// it that is given below the list.
//
// The order is the person's marks lock, then the owners of the threads, documents before issues,
// then the threads' projects, then the root of every Agent thread a dismissal writes a mark for,
// then the caller's rows, then the agent rows it writes.
// Mark all read takes neither step 3 nor step 5 because it writes no dismissal.
// An own Agent reply takes the person's marks lock, then the post that it answers and the root of its
// thread, each `for no key update` (core.LockDirectPost), then in its write phase the root again, `for update`.
// It writes the individual reply read marks and no dismissal (conversationkit's WriteComment, api/core/sightkit/own_dismiss.go).
// An Agent thread has no issue or document owner to lock.
//
//  0. the advisory lock of the caller's marks
//     (core.LockPersonMarks, core.MarksBesideTheInbox);
//  1. the owner of every thread it marks, in shared mode (store.LockOwnersShared), documents
//     then issues, each statement taking its own in ascending lock-key order
//     (lockInboxReadOwners);
//  2. the project of every thread it marks, exclusively, in one call that takes each once in
//     ascending lock-key order, and then the rows of these projects, which its events number, in
//     ascending key order (lockInboxProjects);
//  3. the root comment of every Agent thread a dismissal writes a mark for, `for update`, in
//     ascending id order (inboxDismissLockAgentRoots, inbox_dismiss.go), which the version
//     check that follows reads each thread under (inboxDismissCheckAgentRoots) before the insert
//     writes any mark;
//  4. the caller's user_threads rows, `for no key update`, in ascending thread_id order
//     (inboxReadLockThreads), which the update that follows re-locks;
//  5. the caller's own user_agent_comment_thread_dismissed rows, `for no key update`, in ascending
//     comment_id order (inboxDismissLockAgentThreads, inbox_dismiss.go), which the insert
//     or the delete that follows re-locks;
//  6. the caller's dead user_agent_reply_read rows, `for no key update`, in ascending reply_id
//     order, which the delete that follows re-locks (pruneAgentReplies, state.go); the other
//     writer of that table, putUserAgentState, takes them in that order too.
//
// Steps 1 and 2 come before every row, so this transaction holds no transaction id while it
// waits for another writer of an owner. The projects are the ones the read found the threads in,
// and step 4 and the update name each thread together with that project. A row that another
// transaction inserts after the read, or moves to another project, therefore stays as it is, and
// no event names a project whose lock this transaction does not hold. A press that moves no row
// appends no event.
//
// Step 3 comes before the caller's rows because that is the order a session's reply takes those
// two in. Postgres fires a table's row triggers in name order, so on comments
// user_agent_comment_thread_dismissed_clear (migration 20261230200007) runs before
// user_threads_comment (0095) on a comment, and on an Agent thread's reply it is the only one of
// the two that does anything at all: that other trigger records no row for a comment with no
// issue and no document, and an Agent thread's posts carry neither. So a session's reply takes the
// thread's root - the row the clear trigger locks before its delete - before any row of this
// caller's it reaches. A dismiss that took the caller's rows first and the root second would be
// the opposite order, and the two would meet each holding what the other waits for.
//
// PUT /api/v1/me/threads/{id}/read takes steps 1, 2 and 4 for its one thread, step 1 exclusively
// (lockThreadRead, replies.go). A PATCH of /api/v2/me/marks that names items and a PATCH of
// /api/v2/me/marks/{kind}/{id} take steps 0 to 5 once for all the marks the request names
// (writeMarksIn and lockMarkTargets, mark_writes.go): step 0 exclusively (core.MarksAlone), step 1
// exclusively where the request moves a thread's read mark, and step 2 with the projects of the
// issues and the asks it marks as well.
//
// Two presses of this button by one person - two tabs, two devices, a narrowed press against an
// unfiltered one - take turns at step 2, since a row they share gives them a project they share.
// A press served by an earlier build takes its projects after its rows, so it meets a press of
// this build at the rows. Step 4 is for that meeting a pass of its own rather than the update's
// own row locks: an update locks what its plan reaches in the order it reaches it, and the plans
// differ with the size of the press, in heap order or in thread_id order. The pass costs one scan
// of the rows the press named.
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
//     locks first, in one call that takes each once in ascending lock key (store.LockOwners,
//     which events.LockOwnerRows and events.Broker.LockOwners call). The owner's row is taken
//     later, in the write phase, where an event the writer appends takes it; while an earlier
//     build, which serialises on the row, is in the fleet, the row is taken right after the
//     advisory lock (store.LockOwners);
//  2. a node's graph_nodes row is written before any projection row whose foreign key names it
//     (document_blocks, block_refs and comments, migration 20261109022248), so the write that
//     makes a node and the write that points at it never meet in the opposite order;
//  3. the event is appended before the tuples whose cause it is, so a tuple's source_event
//     names a row the log already holds;
//  4. a graph_nodes write touching several nodes takes them in ascending (kind, id)
//     (graphstore's queueNodes), so two such writes cannot each hold what the other waits for;
//  5. a writer under the revision fence (R23 of this change: the version write and the
//     block index reconciliation tick) takes the document's owner lock, through
//     lockArtifactOwner or events.LockOwnerRows, then the document's document_block_versions row
//     `for no key update` (refs' queueStand, and lockSettlementFence in the block index's pass and
//     in a document settlement, which takes it before the asks the settlement opens are followed),
//     before it writes a node, a tuple or a projection row, so two passes over one document queue
//     at the fence and the one that loses it has written nothing.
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
// events.LockOwnerRows call (api's LockReasoningOwners), so two such writes naming each other's
// issues take the locks they share in one order, and only then reads the check and whether its
// document is retired (graphstore's pointerCheck); its writeReasoningNodes or
// writeReasoningPointer then takes again an issue lock it holds, which returns at once. A
// retirement (docs.RetireDocument, through lockArtifactOwner) and the index pass that marks a
// block gone (under the revision fence, invariant 5) take that document's owner lock first too,
// so an assertion that races either runs wholly before it, and is retracted with the rest, or
// wholly after it, and reads the document retired or the check gone, and is refused.
//
// A run of the command bar (api/going/going.go) owns no issue and no document, so none of its writes
// takes an owner lock. Its record (RecordGoingRequest) writes the run's interaction node, its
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
// row `for no key update` (lockGoingRun), one graphstore.WriteState of that node, and then the delete of the run's
// going_requests row, whose foreign key cascades to its going_events rows. It deletes no row of
// graph_nodes or graph_tuples.
//
// A write made for a run (store.WithRun, which WithinGoingRun puts on a request that names its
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
// change run), an edit of an ask's or a comment's words made for one (asks.Reword, editComment), and
// an edit or a delete of an issue message or a delete of a comment made for one (editMessage,
// deleteMessage, deleteComment). Each takes its owner's lock first - for writeIssue the issue's
// owner lock, which it takes itself before it reads the issue (lockPatchOwners, or
// lockPatchOwnersAndParent for a write of the status or the parent), and the owner of the ask,
// the comment or the message for the others - and plans the node in its read phase
// (graphstore.PlanChangedForRun). Its write phase writes its row (the issue's, or the ask's, the
// comment's or the message's) and every document it writes, then the node (graphstore.QueueNodes),
// the last node row its transaction takes, then its own event, and then what that node states with
// its changed_by_run under that event (graphstore.QueueCaused).
func (s *Server) markInboxReadThreads(
	r *http.Request, actor model.Actor, readThrough string, scope inboxReadScope, last lastMarkStep,
) ([]model.Event, time.Time, error) {
	ctx := r.Context()
	credential, err := s.RequestCredentialArgument(r)
	if err != nil {
		return nil, time.Time{}, err
	}
	scope.credential = credential
	login := model.CanonicalLogin(actor.ID)
	read, tx, err := s.beginInboxMarks(ctx, login, &readThrough, nil, func(ctx context.Context, tx pgx.Tx) (inboxReadThreads, error) {
		return readInboxReadThreads(ctx, tx, actor, login,
			inboxReadReplyThreads, inboxReadAgentThreads, readThrough, scope)
	})
	if err != nil {
		return nil, time.Time{}, err
	}
	defer tx.Rollback(ctx)

	events := []model.Event{}
	marked := 0
	if len(read.threads) > 0 {
		projects, err := writeInboxThreadMarks(ctx, tx, login, read, inboxReadMarkThreads, []any{readThrough})
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("mark the inbox's threads read: %w", err)
		}
		marked += projects.marked
		for _, project := range projects.keys {
			events = append(events, model.UserThreadStateUpdated.New(
				model.Event{ProjectKey: &project}, actor, model.UserThreadStateEventPayload{Login: login},
			))
		}
	}
	if len(read.replies) > 0 {
		sessions, roots, err := s.markInboxReadAgentReplies(ctx, tx, login, read)
		if err != nil {
			return nil, time.Time{}, err
		}
		marked += roots
		for _, session := range sessions {
			events = append(events, userAgentStateEvent(actor, session))
		}
	}
	return s.commitInboxMarks(ctx, tx, marked, events, last)
}

func (s *Server) beginInboxMarks(
	ctx context.Context, login string, through *string, dismissal *inboxDismissPlan,
	find func(ctx context.Context, tx pgx.Tx) (inboxReadThreads, error),
) (inboxReadThreads, pgx.Tx, error) {
	var found *inboxReadThreads
	tx, err := s.beginMarkInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
			return fmt.Errorf("bound the Inbox marks' statements: %w", err)
		}
		if err := capCutoffs(ctx, tx, through); err != nil {
			return err
		}
		if err := core.LockPersonMarks(ctx, tx, login, core.MarksBesideTheInbox); err != nil {
			return err
		}
		if found == nil {
			read, err := find(ctx, tx)
			if err != nil {
				return err
			}
			found = &read
		}
		if err := lockInboxReadOwners(ctx, tx, *found, store.LockOwnersShared); err != nil {
			return err
		}
		if err := lockInboxProjects(ctx, tx, found.threadProjects()); err != nil {
			return err
		}
		if dismissal != nil && !dismissal.restore {
			if err := lockInboxAgentRoots(ctx, tx, found.agentRoots); err != nil {
				return err
			}
		}
		if err := lockInboxThreads(ctx, tx, login, *found); err != nil || dismissal == nil {
			return err
		}
		return lockInboxAgentThreads(ctx, tx, login, found.agentRoots)
	})
	if err != nil {
		return inboxReadThreads{}, nil, err
	}
	return *found, tx, nil
}

func (s *Server) commitInboxMarks(
	ctx context.Context, tx pgx.Tx, changed int, events []model.Event, last lastMarkStep,
) ([]model.Event, time.Time, error) {
	if len(events) == 0 {
		return nil, time.Time{}, tx.Rollback(ctx)
	}
	appended := make([]model.Event, 0, len(events))
	for _, event := range events {
		written, err := s.AppendEvent(ctx, tx, event)
		if err != nil {
			return nil, time.Time{}, err
		}
		appended = append(appended, written)
	}
	if err := last(tx, changed, appended); err != nil {
		return nil, time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, time.Time{}, err
	}
	committed := s.Deps.Events.CommitReturned()
	return appended, committed, nil
}

func readInboxReadThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string,
	replyThreads, agentThreads string, mark any, scope inboxReadScope,
) (inboxReadThreads, error) {
	read := newInboxReadThreads()
	if scope.wantsReplyThreads() {
		if err := readInboxReplyRows(ctx, tx, &read, replyThreads,
			login, scope.issue, scope.artifact, mark,
			scope.priorities, scope.priorityNone, scope.projects, scope.types, scope.credential); err != nil {
			return read, err
		}
	}
	if scope.wantsAgentThreads() {
		args := append(core.UnreadDirectRepliesArgs(actor.ID, nil), mark, scope.credential)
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
	var thread, project string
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
	lock func(context.Context, pgx.Tx, ...store.Owner) error,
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

func lockInboxProjects(ctx context.Context, tx pgx.Tx, projects []string) error {
	projects = slices.Compact(slices.Sorted(slices.Values(projects)))
	owners := make([]store.Owner, 0, len(projects))
	for _, project := range projects {
		owners = append(owners, store.ProjectOwner(project))
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return fmt.Errorf("lock the marks' projects: %w", err)
	}
	return events.LockProjectRows(ctx, tx, projects...)
}

type inboxReadMarked struct {
	marked int
	keys   []string
}

func writeInboxThreadMarks(
	ctx context.Context, tx pgx.Tx, login string, read inboxReadThreads, query string, mark []any, seen ...any,
) (inboxReadMarked, error) {
	moved := inboxReadMarked{}
	args := append(inboxMarkArgs(login, mark, read.threads), read.threadProjects())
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

func inboxMarkArgs(login string, mark []any, rows []string) []any {
	return append(append([]any{login}, mark...), rows)
}

func (s *Server) markInboxReadAgentReplies(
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
		if err := pruneAgentReplies(ctx, tx, login, touched); err != nil {
			return nil, 0, err
		}
	}
	return touched, len(roots), nil
}

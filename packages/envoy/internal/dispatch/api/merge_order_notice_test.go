package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mergeOrderNoticeRig is one Dispatch server whose listener is the package's stand-in with one
// live session, s1 (sessionListener), so a notice sent to a session goes through the targeted
// message's own send and is recorded where the listener took it. Project MO holds a chain
// root > parent > dependent and, apart from it, the predecessor the dependent's merge is ordered
// after. Every issue is alice's, as its creator, and so is the project's default.
type mergeOrderNoticeRig struct {
	handler  http.Handler
	database *store.Store
	server   *server
	listener string
	// sent is every send the stand-in listener took, which it appends as each request comes in.
	sent *[]map[string]any

	root, parent, dependent, predecessor string
}

func newMergeOrderNoticeRig(t *testing.T) *mergeOrderNoticeRig {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	rig := &mergeOrderNoticeRig{handler: handler, database: database, server: served, listener: listener.URL, sent: &sent}
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "MO", "name": "Merge order",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project MO: status=%d body=%s", response.Code, response.Body.String())
	}
	rig.root = rig.issue(t, "Root", "")
	rig.parent = rig.issue(t, "Parent", rig.root)
	rig.dependent = rig.issue(t, "Dependent", rig.parent)
	rig.predecessor = rig.issue(t, "Predecessor", "")
	return rig
}

// restarted is a second server on the rig's database and listener: the process that serves the
// database after the rig's own died, or a second process beside it, on a pool of its own.
func (rig *mergeOrderNoticeRig) restarted(t *testing.T) *server {
	t.Helper()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: storetest.SecondProcess(t, rig.database), envoyURL: rig.listener,
	})
	return served
}

// issue creates one issue of MO, under parent when it names one, and answers its key.
func (rig *mergeOrderNoticeRig) issue(t *testing.T, title, parent string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "MO", "title": title, "spec": "A spec",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
	}
	key := decodeBody[model.Issue](t, response).Key
	if parent != "" {
		moved := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"parent": parent}, "alice")
		if moved.Code != http.StatusOK {
			t.Fatalf("put %s under %s: status=%d body=%s", key, parent, moved.Code, moved.Body.String())
		}
	}
	return key
}

// architect publishes session as the architect of issue, as the daemon's own token's publication
// stores it: daemon-proven (putIssueRoleHolders).
func (rig *mergeOrderNoticeRig) architect(t *testing.T, issue, session string) {
	t.Helper()
	seedExec(t, rig.database, "the architect of "+issue, `
		insert into issue_role_holders (issue_key, role, session, daemon_proven) values ($1, 'architect', $2, true)
	`, issue, session)
}

// claim gives issue's claim to session, as a claim write stores it.
func (rig *mergeOrderNoticeRig) claim(t *testing.T, issue, session string) {
	t.Helper()
	seedExec(t, rig.database, "the claim of "+issue, `
		update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now()
		where key = $1
	`, issue, session)
}

// due inserts one due notice of dependent's order after predecessor, as the merge window's
// posting transaction does, and answers the message id it reserved.
func (rig *mergeOrderNoticeRig) due(t *testing.T, dependent, reason, detail string, createdAt time.Time) string {
	t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into merge_order_attention (dependent, predecessor, relation_created_at, reason, detail, created_at)
		values ($1, $2, now(), $3, $4, $5)
		returning message_id::text
	`, dependent, rig.predecessor, reason, detail, createdAt).Scan(&id); err != nil {
		t.Fatalf("insert the due %s notice of %s: %v", reason, dependent, err)
	}
	return id
}

// dueMany inserts count due notices of dependent's order after the rig's predecessor, each of a
// link generation of its own, created a millisecond apart from createdAt on, as count posts of the
// merge window would. tried is how many passes already tried each and found no destination.
func (rig *mergeOrderNoticeRig) dueMany(t *testing.T, dependent, reason string, count, tried int, createdAt time.Time) {
	t.Helper()
	seedExec(t, rig.database, fmt.Sprintf("%d due %s notices of %s", count, reason, dependent), `
		insert into merge_order_attention (dependent, predecessor, relation_created_at, reason, created_at, attempts, last_error)
		select $1, $2, now() - make_interval(secs => g), $3, $4::timestamptz + make_interval(secs => g / 1000.0),
			$6, case when $6 > 0 then 'an earlier pass found no destination' end
		from generate_series(1, $5::int) g
	`, dependent, rig.predecessor, reason, createdAt, count, tried)
}

// mergeOrderAttentionRow is a notice's row as the sweep leaves it: delivered, or ended with no
// notice and why, or still due.
type mergeOrderAttentionRow struct {
	delivered   bool
	recipient   *mergeOrderNoticeRecipient
	ended       bool
	endedReason *string
	attempts    int
	lastError   *string
}

func (rig *mergeOrderNoticeRig) row(t *testing.T, messageID string) mergeOrderAttentionRow {
	t.Helper()
	var row mergeOrderAttentionRow
	var recipient []byte
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select delivered_at is not null, recipient, ended_at is not null, ended_reason, attempts, last_error
		from merge_order_attention where message_id = $1::uuid
	`, messageID).Scan(&row.delivered, &recipient, &row.ended, &row.endedReason, &row.attempts, &row.lastError); err != nil {
		t.Fatalf("read the notice row %s: %v", messageID, err)
	}
	if recipient != nil {
		row.recipient = &mergeOrderNoticeRecipient{}
		if err := json.Unmarshal(recipient, row.recipient); err != nil {
			t.Fatalf("decode the recipient %s of %s: %v", recipient, messageID, err)
		}
	}
	return row
}

// stored counts what is stored under the reserved id: messages and asks.
func (rig *mergeOrderNoticeRig) stored(t *testing.T, id string) (messages, asks int) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from messages where id = $1::uuid), (select count(*) from asks where id = $1::uuid)
	`, id).Scan(&messages, &asks); err != nil {
		t.Fatalf("count what is stored under %s: %v", id, err)
	}
	return messages, asks
}

// storedNoticeMessage is the message stored under id: its issue, its target, its author and its
// body.
type storedNoticeMessage struct {
	issue, target string
	author        model.Actor
	body          string
}

func (rig *mergeOrderNoticeRig) message(t *testing.T, id string) storedNoticeMessage {
	t.Helper()
	var message storedNoticeMessage
	var target *string
	var author []byte
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select issue_key, target, author, body from messages where id = $1::uuid
	`, id).Scan(&message.issue, &target, &author, &message.body); err != nil {
		t.Fatalf("read the message %s: %v", id, err)
	}
	if target != nil {
		message.target = *target
	}
	if err := json.Unmarshal(author, &message.author); err != nil {
		t.Fatalf("decode the author of %s: %v", id, err)
	}
	return message
}

// sends are the listener's sends of the message id, in the order it took them.
func (rig *mergeOrderNoticeRig) sends(id string) []map[string]any {
	var of []map[string]any
	for _, send := range *rig.sent {
		if key, _ := send["idempotency_key"].(string); strings.HasPrefix(key, id+":") {
			of = append(of, send)
		}
	}
	return of
}

// pass runs one pass of the sweep on served, which must not fail.
func pass(t *testing.T, served *server) {
	t.Helper()
	if err := served.runMergeOrderAttention(context.Background()); err != nil {
		t.Fatalf("a pass of the merge order notice sweep: %v", err)
	}
}

// requireSessionNotice holds the notice under id to one message on dependent, by the sweep's
// system actor, targeted at session and sent to it once through the listener in the Aside mode,
// and its row to delivered with that session as its recipient after one try.
func requireSessionNotice(t *testing.T, rig *mergeOrderNoticeRig, id, dependent, session string) storedNoticeMessage {
	t.Helper()
	if messages, asks := rig.stored(t, id); messages != 1 || asks != 0 {
		t.Fatalf("stored under %s: %d message(s) and %d ask(s), want one message", id, messages, asks)
	}
	message := rig.message(t, id)
	if message.issue != dependent || message.target != "session:"+session || message.author != mergeOrderNoticeActor {
		t.Fatalf("the notice is on %s targeted %q by %+v, want on %s targeted session:%s by %+v",
			message.issue, message.target, message.author, dependent, session, mergeOrderNoticeActor)
	}
	sends := rig.sends(id)
	if len(sends) != 1 || sends[0]["target_session"] != session || sends[0]["idempotency_key"] != id+":aside" {
		t.Fatalf("the listener took %#v for %s, want one Aside send to %s", sends, id, session)
	}
	if frame := decodeDeliveryFrame(t, sends[0]); frame.Event.Payload.ID != id || frame.Delivery.Attempt != 1 {
		t.Fatalf("the send's frame names message %s attempt %d, want %s attempt 1", frame.Event.Payload.ID, frame.Delivery.Attempt, id)
	}
	row := rig.row(t, id)
	if !row.delivered || row.recipient == nil || *row.recipient != (mergeOrderNoticeRecipient{Kind: "session", ID: session}) || row.attempts != 1 {
		t.Fatalf("the notice row = %+v (recipient %+v), want delivered to session %s after one try", row, row.recipient, session)
	}
	return message
}

// noticeAsk is an Inbox row as the notice test reads it.
type noticeAsk struct {
	ID              string            `json:"id"`
	IssueKey        *string           `json:"issue_key"`
	Question        string            `json:"question"`
	Options         []model.AskOption `json:"options"`
	Author          model.Actor       `json:"author"`
	WaitingOnPerson string            `json:"waiting_on_person"`
}

// inboxAsk is the ask id in login's own Inbox (?assignee=me), and whether it is listed there.
func (rig *mergeOrderNoticeRig) inboxAsk(t *testing.T, login, id string) (noticeAsk, bool) {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/inbox?assignee=me", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's Inbox: status=%d body=%s", login, response.Code, response.Body.String())
	}
	for _, ask := range decodeBody[[]noticeAsk](t, response) {
		if ask.ID == id {
			return ask, true
		}
	}
	return noticeAsk{}, false
}

// requirePersonNotice holds the notice under id to one open ask on dependent, by the sweep's
// system actor, waiting on person and listed in that person's Inbox, offering the three choices;
// nothing is sent to a session; and its row to delivered with that person as its recipient.
func requirePersonNotice(t *testing.T, rig *mergeOrderNoticeRig, id, dependent, person string) noticeAsk {
	t.Helper()
	if messages, asks := rig.stored(t, id); messages != 0 || asks != 1 {
		t.Fatalf("stored under %s: %d message(s) and %d ask(s), want one ask", id, messages, asks)
	}
	ask, listed := rig.inboxAsk(t, person, id)
	if !listed {
		t.Fatalf("the notice's ask %s is not in %s's Inbox", id, person)
	}
	if ask.IssueKey == nil || *ask.IssueKey != dependent || ask.Author != mergeOrderNoticeActor || ask.WaitingOnPerson != person {
		t.Fatalf("the notice's ask = %+v, want one on %s by %+v waiting on %s", ask, dependent, mergeOrderNoticeActor, person)
	}
	labels := make([]string, 0, len(ask.Options))
	for _, option := range ask.Options {
		labels = append(labels, option.Label)
		if option.Description == "" {
			t.Fatalf("the choice %q says nothing of what it costs", option.Label)
		}
	}
	if want := []string{"Turn the order into blocked_by", "Remove the order", "Keep it"}; !slices.Equal(labels, want) {
		t.Fatalf("the notice's choices = %q, want %q", labels, want)
	}
	if sends := rig.sends(id); len(sends) != 0 {
		t.Fatalf("the listener took %#v for the ask %s, want nothing: an ask reaches a person's Inbox", sends, id)
	}
	row := rig.row(t, id)
	if !row.delivered || row.recipient == nil || *row.recipient != (mergeOrderNoticeRecipient{Kind: "user", ID: person}) || row.attempts != 1 {
		t.Fatalf("the notice row = %+v (recipient %+v), want delivered to %s after one try", row, row.recipient, person)
	}
	return ask
}

// The closest published architect wins: the parent's, over the grandparent's above it and over
// the session that holds the dependent's claim.
func TestMergeOrderNoticeReachesTheNearestArchitectAbove(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	rig.architect(t, rig.root, "s-far")
	rig.architect(t, rig.parent, "s1")
	rig.claim(t, rig.dependent, "s-claim")
	id := rig.due(t, rig.dependent, "closed_unmerged", "", time.Now())

	pass(t, rig.server)

	requireSessionNotice(t, rig, id, rig.dependent, "s1")
}

// A dependent that holds an architect of its own is the nearest issue with one.
func TestMergeOrderNoticeReachesTheDependentsOwnArchitect(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	rig.architect(t, rig.parent, "s-parent")
	rig.architect(t, rig.dependent, "s1")
	id := rig.due(t, rig.dependent, "parked", "", time.Now())

	pass(t, rig.server)

	requireSessionNotice(t, rig, id, rig.dependent, "s1")
}

// With no architect anywhere on the chain, the dependent's claim session is told.
func TestMergeOrderNoticeWithNoArchitectReachesTheClaimSession(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	rig.claim(t, rig.dependent, "s1")
	id := rig.due(t, rig.dependent, "cancelled", "", time.Now())

	pass(t, rig.server)

	requireSessionNotice(t, rig, id, rig.dependent, "s1")
}

// With neither, the notice is an ask on the dependent, in its assignee's Inbox.
func TestMergeOrderNoticeWithNoClaimAsksTheAssignee(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	assignIssue(t, rig.handler, rig.dependent, "bob")
	id := rig.due(t, rig.dependent, "closed_unmerged", "", time.Now())

	pass(t, rig.server)

	requirePersonNotice(t, rig, id, rig.dependent, "bob")
	if _, listed := rig.inboxAsk(t, "alice", id); listed {
		t.Fatalf("the notice's ask is in alice's Inbox too, want bob's alone")
	}
}

// A claim held by a person is no session to tell: the ask goes to the assignee.
func TestMergeOrderNoticeOfAPersonsClaimAsksTheAssignee(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	seedExec(t, rig.database, "alice's claim", `
		update issues set claimed_by = '{"kind":"user","id":"alice"}', claimed_at = now() where key = $1
	`, rig.dependent)
	assignIssue(t, rig.handler, rig.dependent, "bob")
	id := rig.due(t, rig.dependent, "closed_unmerged", "", time.Now())

	pass(t, rig.server)

	requirePersonNotice(t, rig, id, rig.dependent, "bob")
}

// With no assignee either, the ask waits on the project's default assignee.
func TestMergeOrderNoticeWithNoAssigneeAsksTheProjectDefault(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	seedExec(t, rig.database, "no assignee and bob as MO's default", `
		with unassigned as (update issues set assignee = null where key = $1)
		update projects set default_assignee = 'bob' where key = 'MO'
	`, rig.dependent)
	id := rig.due(t, rig.dependent, "unreadable", "", time.Now())

	pass(t, rig.server)

	requirePersonNotice(t, rig, id, rig.dependent, "bob")
}

// The chain a notice climbs stays in the dependent's project, as owningArchitectSQL's does: the
// architect of a parent in another project is not the dependent's, and is told nothing of it. With
// no architect in its own project and no claim, the notice is an ask in its assignee's Inbox.
func TestMergeOrderNoticeSkipsTheArchitectOfAParentInAnotherProject(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "OT", "name": "Another project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project OT: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "OT", "title": "Another project's parent", "spec": "A spec",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create OT's parent: status=%d body=%s", created.Code, created.Body.String())
	}
	foreign := decodeBody[model.Issue](t, created).Key
	rig.architect(t, foreign, "s1")
	dependent := rig.issue(t, "A dependent under another project's issue", foreign)
	assignIssue(t, rig.handler, dependent, "bob")
	id := rig.due(t, dependent, "closed_unmerged", "", time.Now())

	pass(t, rig.server)

	requirePersonNotice(t, rig, id, dependent, "bob")
}

// An architect pair that no daemon's own token published (daemon_proven false) is not the
// dependent's architect, as owningArchitectSQL decides, and is told nothing: the notice goes to
// the session that holds the dependent's claim.
func TestMergeOrderNoticeSkipsAnArchitectNoDaemonProved(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	seedExec(t, rig.database, "an unproven architect of "+rig.parent, `
		insert into issue_role_holders (issue_key, role, session, daemon_proven) values ($1, 'architect', 's-unproven', false)
	`, rig.parent)
	rig.claim(t, rig.dependent, "s1")
	id := rig.due(t, rig.dependent, "parked", "", time.Now())

	pass(t, rig.server)

	requireSessionNotice(t, rig, id, rig.dependent, "s1")
}

// A closed dependent merges nothing more, so a notice on its merge order is moot: the pass stores
// nothing, sends nothing, and ends the row with why, whether or not a session is left to tell -
// with no architect its claim went with the close and a closed issue takes no ask, and with one
// the message would only say an order that holds nothing. The next pass leaves the row alone.
func TestMergeOrderNoticeOfAClosedDependentEndsWithWhy(t *testing.T) {
	t.Parallel()
	for _, destination := range []struct {
		name      string
		architect bool
	}{{"with no session to tell", false}, {"with its architect published", true}} {
		t.Run(destination.name, func(t *testing.T) {
			t.Parallel()
			rig := newMergeOrderNoticeRig(t)
			if destination.architect {
				rig.architect(t, rig.parent, "s1")
			}
			closeIssue(t, rig.handler, rig.dependent)
			id := rig.due(t, rig.dependent, "coverage_lost", "", time.Now())

			for try := 1; try <= 2; try++ {
				pass(t, rig.server)
				if messages, asks := rig.stored(t, id); messages != 0 || asks != 0 {
					t.Fatalf("after pass %d: %d message(s) and %d ask(s) under %s, want nothing stored", try, messages, asks, id)
				}
				if sends := rig.sends(id); len(sends) != 0 {
					t.Fatalf("after pass %d the listener took %#v for %s, want nothing", try, sends, id)
				}
				row := rig.row(t, id)
				if row.delivered || row.recipient != nil || !row.ended || row.endedReason == nil ||
					!strings.Contains(*row.endedReason, rig.dependent+" is closed") || row.attempts != 1 {
					t.Fatalf("after pass %d the row = %+v (why %v), want it ended after one try, saying %s is closed",
						try, row, deref(row.endedReason), rig.dependent)
				}
			}
		})
	}
}

// A row the pass cannot store stays due, each pass counting its try and saying why: here the
// message id the row reserved already holds another ask on the dependent, which is not this notice.
func TestMergeOrderNoticeThatCannotBeStoredStaysDue(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	id := createIssueAsk(t, rig.handler, rig.dependent, "Which transport?")
	seedExec(t, rig.database, "a due notice whose reserved id another ask holds", `
		insert into merge_order_attention (dependent, predecessor, relation_created_at, reason, message_id)
		values ($1, $2, now(), 'coverage_lost', $3::uuid)
	`, rig.dependent, rig.predecessor, id)

	for try := 1; try <= 2; try++ {
		pass(t, rig.server)
		if messages, asks := rig.stored(t, id); messages != 0 || asks != 1 {
			t.Fatalf("after pass %d: %d message(s) and %d ask(s) under %s, want the other ask alone", try, messages, asks, id)
		}
		row := rig.row(t, id)
		if row.delivered || row.recipient != nil || row.ended || row.attempts != try ||
			row.lastError == nil || !strings.Contains(*row.lastError, "is not the merge order notice") {
			t.Fatalf("after pass %d the row = %+v (error %v), want it due with %d tries and why it was not stored",
				try, row, deref(row.lastError), try)
		}
	}
}

// Rows that a pass does not deliver never hold back a newer notice that one would: a pass takes
// at most mergeOrderNoticeBatch rows, and a full batch of rows older than the new one must not
// keep it out of a pass for good - neither rows on a dependent that has closed, which no pass can
// deliver, nor rows earlier passes tried and failed. The new row is on another tree, whose
// published architect is the listener's live session.
func TestMergeOrderNoticeRowsNoPassDeliversHoldBackNoNewerOne(t *testing.T) {
	t.Parallel()
	for _, stuck := range []struct {
		name string
		// strand leaves the dependent as the stuck rows find it.
		strand func(t *testing.T, rig *mergeOrderNoticeRig)
		// tried is how many passes already tried each stuck row, passes how many run before the
		// new row must be delivered, and ended whether the stuck rows must have ended by then.
		tried, passes int
		ended         bool
	}{
		{name: "a closed dependent's rows", strand: func(t *testing.T, rig *mergeOrderNoticeRig) {
			closeIssue(t, rig.handler, rig.dependent)
		}, passes: 3, ended: true},
		{name: "rows earlier passes tried", strand: func(*testing.T, *mergeOrderNoticeRig) {}, tried: 3, passes: 1},
	} {
		t.Run(stuck.name, func(t *testing.T) {
			t.Parallel()
			rig := newMergeOrderNoticeRig(t)
			stuck.strand(t, rig)
			rig.dueMany(t, rig.dependent, "coverage_lost", mergeOrderNoticeBatch, stuck.tried, time.Now().Add(-time.Hour))
			other := rig.issue(t, "Another tree", "")
			rig.architect(t, other, "s1")
			id := rig.due(t, other, "closed_unmerged", "", time.Now())

			for range stuck.passes {
				pass(t, rig.server)
			}

			requireSessionNotice(t, rig, id, other, "s1")
			if stuck.ended {
				var ended int
				if err := rig.database.Pool.QueryRow(context.Background(), `
					select count(*) from merge_order_attention where dependent = $1 and ended_at is not null and delivered_at is null
				`, rig.dependent).Scan(&ended); err != nil || ended != mergeOrderNoticeBatch {
					t.Fatalf("%d of the %d rows of the closed %s ended (%v), want every one", ended, mergeOrderNoticeBatch, rig.dependent, err)
				}
			}
		})
	}
}

// mergeOrderReasonWords is the phrase each reason's notice says what happened in.
var mergeOrderReasonWords = map[string]string{
	"closed_unmerged": "was closed without merging",
	"cancelled":       "was cancelled",
	"parked":          "is parked",
	"unreadable":      "could not read",
	"coverage_lost":   "no longer requires the merge window's check",
	"unenforceable":   "share a pull request head",
	"queued_alias":    "stays queued",
}

// Every reason's notice names the dependent and the predecessor as links, says what happened in
// its own words, carries the row's detail, and gives the three choices - as a message to a
// session and as an ask to a person alike. The sweep takes the due rows oldest first.
func TestMergeOrderNoticeOfEachReasonNamesBothIssuesAndWhatToDo(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	rig.architect(t, rig.parent, "s1")
	unowned := rig.issue(t, "Unowned dependent", "")
	assignIssue(t, rig.handler, unowned, "bob")
	reasons := []string{"closed_unmerged", "cancelled", "parked", "unreadable", "coverage_lost", "unenforceable", "queued_alias"}
	const detail = "The window read the order at head 0a1b2c3."
	start := time.Now().Add(-time.Hour)
	messages, asks := map[string]string{}, map[string]string{}
	for index, reason := range reasons {
		messages[reason] = rig.due(t, rig.dependent, reason, detail, start.Add(time.Duration(2*index)*time.Second))
		asks[reason] = rig.due(t, unowned, reason, detail, start.Add(time.Duration(2*index+1)*time.Second))
	}

	pass(t, rig.server)

	bodies := map[string]bool{}
	for _, reason := range reasons {
		message := requireSessionNotice(t, rig, messages[reason], rig.dependent, "s1")
		ask := requirePersonNotice(t, rig, asks[reason], unowned, "bob")
		for _, notice := range []struct{ what, text, dependent string }{
			{"message", message.body, rig.dependent},
			{"ask", ask.Question, unowned},
		} {
			for _, want := range []string{"dispatch://" + notice.dependent, "dispatch://" + rig.predecessor, mergeOrderReasonWords[reason], detail} {
				if !strings.Contains(notice.text, want) {
					t.Errorf("the %s notice's %s does not say %q:\n%s", reason, notice.what, want, notice.text)
				}
			}
		}
		for _, choice := range []string{"Turn the order into `blocked_by`", "Remove the order", "Keep it"} {
			if !strings.Contains(message.body, choice) {
				t.Errorf("the %s notice's message does not offer %q:\n%s", reason, choice, message.body)
			}
		}
		bodies[message.body] = true
	}
	if len(bodies) != len(reasons) {
		t.Errorf("%d reasons wrote %d distinct notices, want one each", len(reasons), len(bodies))
	}

	rows, err := rig.database.Pool.Query(context.Background(), `
		select id::text from (
			select id, created_at from messages where id = any($1::uuid[])
			union all select id, created_at from asks where id = any($1::uuid[])
		) stored order by created_at, id
	`, append(slices.Collect(maps.Values(messages)), slices.Collect(maps.Values(asks))...))
	if err != nil {
		t.Fatalf("read the notices' order: %v", err)
	}
	order, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the notices' order: %v", err)
	}
	var want []string
	for _, reason := range reasons {
		want = append(want, messages[reason], asks[reason])
	}
	if !slices.Equal(order, want) {
		t.Errorf("the notices were stored in the order %q, want the rows' own, oldest first: %q", order, want)
	}
}

// A process that stored the notice and died before it marked its row leaves the row due. The
// process that serves next finds the notice under the reserved id and completes the row: one
// notice stored, sent once, whichever destination it went to.
func TestMergeOrderNoticeStoredBeforeACrashIsCompletedOnceAfterARestart(t *testing.T) {
	t.Parallel()
	for _, destination := range []string{"session", "person"} {
		t.Run(destination, func(t *testing.T) {
			t.Parallel()
			rig := newMergeOrderNoticeRig(t)
			if destination == "session" {
				rig.architect(t, rig.parent, "s1")
			} else {
				assignIssue(t, rig.handler, rig.dependent, "bob")
			}
			id := rig.due(t, rig.dependent, "queued_alias", "", time.Now())
			due, err := dueMergeOrderAttention(context.Background(), rig.database.Pool)
			if err != nil || len(due) != 1 || due[0].MessageID != id {
				t.Fatalf("the due rows = %+v (%v), want the one notice %s", due, err, id)
			}
			// The dying process's pass: the notice is stored, and nothing after it runs.
			if _, moot, err := rig.server.noticeMergeOrder(context.Background(), due[0]); err != nil || moot != "" {
				t.Fatalf("store the notice before the crash: %v (moot: %q)", err, moot)
			}
			if row := rig.row(t, id); row.delivered || row.attempts != 0 {
				t.Fatalf("after the crash the row = %+v, want it due and untried", row)
			}

			pass(t, rig.restarted(t))

			if destination == "session" {
				requireSessionNotice(t, rig, id, rig.dependent, "s1")
			} else {
				requirePersonNotice(t, rig, id, rig.dependent, "bob")
			}
			// A later pass, and a later restart, find nothing due and store nothing more.
			pass(t, rig.server)
			pass(t, rig.restarted(t))
			if destination == "session" {
				requireSessionNotice(t, rig, id, rig.dependent, "s1")
			} else {
				requirePersonNotice(t, rig, id, rig.dependent, "bob")
			}
		})
	}
}

// Two processes' passes at once, both past their check that nothing is stored under the
// reserved id and waiting on the dependent's owner lock to store it: the first stores and sends
// the notice, the second's insert meets it and completes the row with nothing more.
func TestMergeOrderNoticeTwoSweepsAtOnceStoreOneNotice(t *testing.T) {
	t.Parallel()
	for _, destination := range []string{"session", "person"} {
		t.Run(destination, func(t *testing.T) {
			t.Parallel()
			rig := newMergeOrderNoticeRig(t)
			if destination == "session" {
				rig.claim(t, rig.dependent, "s1")
			} else {
				assignIssue(t, rig.handler, rig.dependent, "bob")
			}
			id := rig.due(t, rig.dependent, "unenforceable", "", time.Now())
			other := rig.restarted(t)
			hold := beginGateHold(t, rig.database, "the dependent's owner lock")
			if err := store.LockOwner(context.Background(), hold.tx, store.IssueOwner(rig.dependent)); err != nil {
				t.Fatalf("hold the dependent's owner lock: %v", err)
			}
			passed := make(chan error, 2)
			for _, served := range []*server{rig.server, other} {
				go func() { passed <- served.runMergeOrderAttention(context.Background()) }()
			}
			awaitLockWaiters(t, rig.database, 2)
			hold.release()
			for range 2 {
				if err := testwait.Receive(t, "a pass to end", passed); err != nil {
					t.Fatalf("a pass: %v", err)
				}
			}

			if destination == "session" {
				requireSessionNotice(t, rig, id, rig.dependent, "s1")
			} else {
				requirePersonNotice(t, rig, id, rig.dependent, "bob")
			}
		})
	}
}

// The maintenance loop of a registered server runs the sweep: the work cmd/dispatch starts.
func TestTheMaintenanceLoopRunsTheMergeOrderNoticeSweep(t *testing.T) {
	t.Parallel()
	rig := newMergeOrderNoticeRig(t)
	rig.architect(t, rig.parent, "s1")
	id := rig.due(t, rig.dependent, "closed_unmerged", "", time.Now())
	background := Register(http.NewServeMux(), t.Context(), rig.server.deps)
	t.Cleanup(func() { testwait.Returns(t, "the registered server's background work to end", background.Wait) })

	runSweep(t, func(ctx context.Context) {
		RunMaintenanceSweep(ctx, rig.database.Pool, 50*time.Millisecond, sweepLeases(t, rig.database),
			background.ResumeDeliveries, background.RunMergeOrderAttention)
	})
	waitUntil(t, "the maintenance loop's notice of the due row", func() bool { return rig.row(t, id).delivered })

	requireSessionNotice(t, rig, id, rig.dependent, "s1")
}

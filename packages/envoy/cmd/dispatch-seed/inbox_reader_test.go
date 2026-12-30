package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestInboxReaderSeedsAHeavyReadersInbox seeds the expert-press profile at --scale 0.001 with
// --inbox-reader, and reads the reader's Inbox with the one read: 50 open asks of each type wait
// on the reader, 600 threads are in the Inbox (80 unread), 40 agent conversations (10 unread),
// and the reader's 1,000 dismissed threads and 300 answered asks are in no entry.
func TestInboxReaderSeedsAHeavyReadersInbox(t *testing.T) {
	t.Parallel()
	const reader = "inbox-reader@example.com"
	ctx := t.Context()
	database := storetest.Open(t)
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"--database-url", databaseURLOf(t, database), "--profile", "expert-press",
		"--scale", "0.001", "--no-migrate", "--inbox-reader", reader}, &stdout, &stderr); code != 0 {
		t.Fatalf("seed exited %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full')`, reader); err != nil {
		t.Fatalf("register the Inbox reader: %v", err)
	}
	actor := model.BrowserActor(reader)
	credential, err := access.CredentialArgument(actor)
	if err != nil {
		t.Fatalf("bind the Inbox reader credential: %v", err)
	}
	var publicSeen, privateSeen, privateHidden int
	if err := database.Pool.QueryRow(ctx, `
		with viewer as materialized (select `+access.ResolveArgumentSQL("$1")+` as arg)
		select count(*) filter (where p.visibility = 'public' and visible),
		       count(*) filter (where p.visibility = 'private' and visible),
		       count(*) filter (where p.visibility = 'private' and not visible)
		from viewer cross join projects p
		cross join lateral (select `+access.ProjectClause("p.key", "viewer.arg")+` as visible) seen`,
		credential).Scan(&publicSeen, &privateSeen, &privateHidden); err != nil {
		t.Fatalf("resolve the Inbox reader's project access: %v", err)
	}
	if publicSeen != 8 || privateSeen != 0 || privateHidden != 2 {
		t.Fatalf("reader sees %d public and %d private projects, with %d private hidden; want 8, 0, 2",
			publicSeen, privateSeen, privateHidden)
	}
	page, err := inbox.Read(ctx, database.Pool, inbox.Request{
		Reader: reader, Who: actor, Credential: credential, State: inbox.StateInbox,
		WaitingOn: inbox.WaitingOnMe, RewriteBound: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]int{}
	for _, entry := range page.Entries {
		if entry.Kind == inbox.KindAsk {
			types[entry.Type]++
		}
	}
	if types[inbox.TypeQuestion] != 50 || types[inbox.TypeDecision] != 50 || types[inbox.TypeApproval] != 50 || len(page.Asks) != 150 {
		t.Errorf("ask entries by type %v (%d), want 50 of each of question, decision and approval; the reader's asks not listed: %s",
			types, len(page.Asks), unlistedReaderAsks(t, database, page.Asks))
	}
	if len(page.Threads) != 600 || len(page.Agents) != 40 {
		t.Errorf("%d thread entries and %d agent entries, want 600 and 40", len(page.Threads), len(page.Agents))
	}
	if page.Counts.AsksWaiting != 150 || page.Counts.ThreadsUnread != 90 {
		t.Errorf("counts %+v, want 150 asks waiting and 90 unread threads (80 comment threads, 10 conversations)", page.Counts)
	}
	approvalIDs := make([]string, 50)
	for k := range approvalIDs {
		approvalIDs[k] = uuidFor("inbox-reader-ask", 100+k)
	}
	var emptyOptions, indexedApprovals, queuedApprovals int
	var dismissed, answered, mentions int
	if err := database.Pool.QueryRow(ctx, `
		with approvals as materialized (
			select id, kind, options from asks where id = any($2::uuid[])
		)
		select count(*) filter (where kind = 'comment' and dismissed_at is not null),
		       count(*) filter (where kind = 'ask' and dismissed_at is not null),
		       (select count(*) from comments where body like '%dispatch://person/' || $1 || '%'),
		       (select count(*) from approvals where kind = 'approval' and options = '[]'::jsonb),
		       (select count(*) from approvals a join ask_block_state b on b.ask_id = a.id where b.owed_at is null),
		       (select count(*) from approvals a join search_items_queue q on q.kind = 'ask' and q.item_id = a.id::text)
		from user_threads where login = $1`, reader, approvalIDs).Scan(
		&dismissed, &answered, &mentions, &emptyOptions, &indexedApprovals, &queuedApprovals); err != nil {
		t.Fatal(err)
	}
	if dismissed != 1000 || answered != 300 || mentions != 30 {
		t.Errorf("%d dismissed threads, %d answered asks' threads, %d comments mentioning the reader; want 1000, 300, 30", dismissed, answered, mentions)
	}
	if emptyOptions != 50 || indexedApprovals != 50 || queuedApprovals != 0 {
		t.Errorf("converted approvals: %d with empty options, %d with settled block indexes, %d search item queue rows; want 50, 50, 0",
			emptyOptions, indexedApprovals, queuedApprovals)
	}
	if !bytes.Contains(stdout.Bytes(), []byte("inbox reader "+reader+": 150 open asks waiting, 600 Inbox threads (80 unread), 1300 dismissed threads, 40 conversations")) {
		t.Errorf("the report names no inbox reader line:\n%s", stdout.String())
	}
}

func unlistedReaderAsks(t *testing.T, database *store.Store, listed []inbox.AskRow) string {
	t.Helper()
	var opened []string
	for k := range 3 * inboxReaderAsksOfEachType {
		opened = append(opened, uuidFor("inbox-reader-ask", k))
	}
	present := make([]string, 0, len(listed))
	for _, ask := range listed {
		present = append(present, ask.ID)
	}
	rows, err := database.Pool.Query(t.Context(), `
		select planned.id::text || ' ' || coalesce(a.kind || ' ' || a.state, '<missing>') ||
		       ' node=' || coalesce(`+asks.NodeStateOf("a")+`, '-') ||
		       ' asked_of=' || coalesce(a.asked_of, '-') || ' issue ' ||
		       coalesce(i.key || ' ' || i.status || ' closed_at=' || coalesce(i.closed_at::text, '-'), '-') ||
		       ' project ' || coalesce(p.key || ' ' || p.visibility, '-')
		from unnest($1::uuid[]) as planned(id)
		left join asks a on a.id = planned.id
		left join issues i on i.key = a.issue_key
		left join artifacts d on d.id = a.artifact_id
		left join projects p on p.key = coalesce(i.project_key, d.project_key)
		where not (planned.id = any($2::uuid[]))
		order by planned.id`, opened, present)
	if err != nil {
		t.Fatal(err)
	}
	described, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(described, "; ")
}

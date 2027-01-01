package main

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// TestInboxReaderSeedsTheReadersInbox seeds the expert-press profile with a small Inbox reader,
// and reads the reader's Inbox with the one read: its open asks of each type, its threads and its
// agent conversations are entries, and its dismissed threads and answered asks are in none. Its
// decisions take the paragraphs of more than one document, and its questions and approvals
// outnumber the issues.
func TestInboxReaderSeedsTheReadersInbox(t *testing.T) {
	t.Parallel()
	const reader = "inbox-reader@example.com"
	small := newExpertPressSizes(minScale)
	small.reader = inboxReaderSizes{
		Login:               reader,
		AsksOfEachType:      paragraphsPerVersion + 3,
		Answered:            4,
		Threads:             14,
		Unread:              10,
		Mentions:            2,
		Dismissed:           8,
		Conversations:       6,
		UnreadConversations: 1,
	}
	ctx := t.Context()
	database := storetest.Open(t)
	facts.DropHandWrittenRows(t, database.Pool)
	output := seedOutputFile(t, 1)
	var report bytes.Buffer
	if _, err := seed(ctx, database, small, io.MultiWriter(&report, output)); err != nil {
		t.Fatalf("seed: %v\n%s", err, report.String())
	}
	storetest.RequireItemsFollowTheGraph(t, database)
	if _, err := database.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full')`, reader); err != nil {
		t.Fatalf("register the Inbox reader: %v", err)
	}
	actor := modeltest.BrowserActor(reader)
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
	each := small.reader.AsksOfEachType
	if types[inbox.TypeQuestion] != each || types[inbox.TypeDecision] != each || types[inbox.TypeApproval] != each || len(page.Asks) != 3*each {
		t.Errorf("ask entries by type %v (%d), want %d of each of question, decision and approval; the reader's asks not listed: %s",
			types, len(page.Asks), each, unlistedReaderAsks(t, database, small.reader, page.Asks))
	}
	if len(page.Threads) != 14 || len(page.Agents) != 6 {
		t.Errorf("%d thread entries and %d agent entries, want 14 and 6", len(page.Threads), len(page.Agents))
	}
	if page.Counts.AsksWaiting != 3*each || page.Counts.ThreadsUnread != 11 {
		t.Errorf("counts %+v, want %d asks waiting and 11 unread threads (10 comment threads, 1 conversation)", page.Counts, 3*each)
	}
	var dismissed, answered, mentions int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where kind = 'comment' and dismissed_at is not null),
		       count(*) filter (where kind = 'ask' and dismissed_at is not null),
		       (select count(*) from comments where body like '%dispatch://person/' || $1 || '%')
		from user_threads where login = $1`, reader).Scan(&dismissed, &answered, &mentions); err != nil {
		t.Fatal(err)
	}
	if dismissed != 8 || answered != 4 || mentions != 2 {
		t.Errorf("%d dismissed threads, %d answered asks' threads, %d comments mentioning the reader; want 8, 4, 2", dismissed, answered, mentions)
	}
	if line := fmt.Sprintf("inbox reader %s: %d open asks waiting, 14 Inbox threads (10 unread), 12 dismissed threads, 6 conversations", reader, 3*each); !strings.Contains(report.String(), line) {
		t.Errorf("the report names no inbox reader line:\n%s", report.String())
	}
}

func TestTheInboxReadersAsksAndCommentsAreOfOpenPublicIssues(t *testing.T) {
	t.Parallel()
	r := seedRun{sizes: seedSizes(expertPressProfile, 0.001, "inbox-reader@example.com")}
	if err := r.startDraw(); err != nil {
		t.Fatal(err)
	}
	p := r.plan
	private := func(project int) bool { return project >= len(p.projects)-len(p.expertPressPrivateProjects()) }
	var closedPublic, openPrivate int
	for _, issue := range p.issues {
		switch {
		case issue.closed() && !private(issue.Project):
			closedPublic++
		case !issue.closed() && private(issue.Project):
			openPrivate++
		}
	}
	if closedPublic == 0 || openPrivate == 0 {
		t.Fatalf("the plan holds %d closed public issues and %d open private ones, want at least one of each", closedPublic, openPrivate)
	}
	check := func(kind string, k, issue, document int) {
		if issue < 0 && document < 0 {
			t.Errorf("the reader's %s %d is of no issue and no document", kind, k)
		}
		if issue >= 0 && (p.issues[issue].closed() || private(p.issues[issue].Project)) {
			t.Errorf("the reader's %s %d is of issue %s, which is closed or private", kind, k, p.issues[issue].Key)
		}
		if document >= 0 && private(p.documents[document].Project) {
			t.Errorf("the reader's %s %d is of a document of a private project", kind, k)
		}
	}
	for k, ask := range p.asks[p.reader.firstAsk:] {
		check("ask", k, ask.Issue, ask.Document)
	}
	for k, comment := range p.comments[p.reader.firstComment:] {
		check("comment", k, comment.Issue, comment.Document)
	}
}

func TestTheInboxReadersPlanHoldsWhatItsHelpPromises(t *testing.T) {
	t.Parallel()
	r := seedRun{sizes: seedSizes(expertPressProfile, 0.001, "inbox-reader@example.com")}
	if err := r.startDraw(); err != nil {
		t.Fatal(err)
	}
	reader := r.plan.reader
	questions, decisions, approvals := len(reader.questions), len(reader.decisions), len(reader.approvals)
	if questions != decisions || decisions != approvals {
		t.Errorf("the plan holds %d questions, %d decisions and %d approvals, want as many of each", questions, decisions, approvals)
	}
	mentions := 0
	for _, comment := range r.plan.comments[reader.firstComment:] {
		if comment.MentionsPerson == reader.Login {
			mentions++
		}
	}
	if mentions != 30 {
		t.Errorf("%d planned comments mention the reader, want 30", mentions)
	}
	var help bytes.Buffer
	if code := run(t.Context(), []string{"-h"}, io.Discard, &help); code != 2 {
		t.Fatalf("run -h = %d, want 2", code)
	}
	dismissed := len(reader.roots) - reader.Threads
	planned := fmt.Sprintf("%d open asks waiting on it, %d Inbox threads (%d unread), %d agent conversations (%d unread), %d,%03d dismissed threads and %d answered asks",
		questions+decisions+approvals, reader.Threads, reader.Unread, reader.Conversations, reader.UnreadConversations, dismissed/1000, dismissed%1000, len(reader.answered))
	if !strings.Contains(help.String(), planned) {
		t.Errorf("the plan holds %s, and the help of --inbox-reader promises another reader:\n%s", planned, help.String())
	}
}

func TestFlagSizesGiveTheInboxReaderOnlyUnderExpertPress(t *testing.T) {
	t.Parallel()
	const reader = "inbox-reader@example.com"
	got, err := flagSizes(expertPressProfile, 0.001, " "+reader+" ")
	if err != nil {
		t.Fatalf("flagSizes(%q, 0.001, %q) = %v, want the reader's sizes", expertPressProfile, reader, err)
	}
	if want := heavyInboxReader(reader); got.reader != want {
		t.Errorf("--inbox-reader %s gives the reader %+v, want %+v", reader, got.reader, want)
	}
	for _, refused := range []struct{ profile, login string }{
		{"", reader},
		{expertPressProfile, "inbox-reader"},
		{expertPressProfile, "inbox reader@example.com"},
	} {
		if _, err := flagSizes(refused.profile, 0.001, refused.login); err == nil || !strings.Contains(err.Error(), "--inbox-reader") {
			t.Errorf("flagSizes(%q, 0.001, %q) = %v, want the refusal of --inbox-reader", refused.profile, refused.login, err)
		}
	}
}

func unlistedReaderAsks(t *testing.T, database *store.Store, reader inboxReaderSizes, listed []inbox.AskRow) string {
	t.Helper()
	var opened []string
	for k := range 3 * reader.AsksOfEachType {
		opened = append(opened, uuidFor("inbox-reader-ask", k))
	}
	present := make([]string, 0, len(listed))
	for _, ask := range listed {
		present = append(present, ask.ID)
	}
	rows, err := database.Pool.Query(t.Context(), `
		select planned.id::text || ' ' || coalesce(a.kind || ' ' || a.state, '<missing>') ||
		       ' node=' || coalesce(`+askrows.NodeStateOf("a")+`, '-') ||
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

package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writeBaseIssue writes, by SQL as the build before release 1 stored them, the project of key and
// the issue key, the issue numbered 1 of it, each with its created event.
func writeBaseIssue(t *testing.T, database *store.Store, project, key string) {
	t.Helper()
	execAll(t, database, "write the base's project and issue",
		[]any{`insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project},
		[]any{`insert into issues (key, project_key, number, title, created_by, rank)
		       values ($1, $2, 1, 'A cited issue', '{"kind":"user","id":"alice"}', 'U0001')`, key, project},
	)
	appendBaseEvent(t, database, "", project, "project.created",
		map[string]any{"key": project, "name": project, "open_asks": 0, "gated_steps": []string{}})
	var issue model.Issue
	if err := database.Pool.QueryRow(context.Background(), `
		select key, project_key, number, title, status, rank, created_at, updated_at from issues where key = $1`, key,
	).Scan(&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Status, &issue.Rank, &issue.CreatedAt, &issue.UpdatedAt); err != nil {
		t.Fatalf("read the base's issue: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	issue.CreatedBy, issue.Labels, issue.BlockedBy, issue.Advances = &alice, []string{}, []string{}, []model.IssueAdvance{}
	issue.Components = model.IssueComponents{Mode: "inherit", IDs: []string{}, Unknown: []string{}}
	issue.ExternalLinks = []model.ExternalLink{}
	appendBaseEvent(t, database, key, "", "issue.created", model.NewIssueEventPayload(issue, model.ReferenceChanges{}))
}

// referencedTargets is each of key and ask that post's references name, from its own refs rows and
// the links its blocks hold, as "<kind> <id>", sorted.
func referencedTargets(t *testing.T, database *store.Store, post, key, ask string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select distinct e.to_kind || ' ' || e.to_id from (
			select r.to_kind, r.to_id from refs r where r.from_kind = 'comment' and r.from_id = $1
			union all
			select b.to_kind, b.to_id from comment_block_refs b where b.comment_id = $1::uuid
		) e
		where (e.to_kind = 'issue' and e.to_id = $2) or (e.to_kind = 'ask' and e.to_id = $3)
		order by 1`, post, key, ask)
	if err != nil {
		t.Fatalf("read the references of post %s: %v", post, err)
	}
	targets, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the references of post %s: %v", post, err)
	}
	return targets
}

// backlinkCountReader is one caller K's counts and references are read as.
type backlinkCountReader struct {
	name string
	read func(path string) *httptest.ResponseRecorder
}

// issueBacklinkCounts is what one read of issue key answers as reader at each version: the issue's
// referenced_by_count and that of ask among its open_asks, keyed by version.
func issueBacklinkCounts(t *testing.T, reader backlinkCountReader, key, ask string) map[string][2]int {
	t.Helper()
	counts := map[string][2]int{}
	for version, path := range map[string]string{
		"v1": "/api/v1/issues/" + key,
		"v2": "/api/v2/issues/" + key + "?include=referenced_by_count,open_asks",
	} {
		response := reader.read(path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", path, reader.name, response.Code, response.Body.String())
		}
		read := decodeBody[struct {
			ReferencedByCount *int               `json:"referenced_by_count"`
			OpenAsks          []askBacklinkCount `json:"open_asks"`
		}](t, response)
		if read.ReferencedByCount == nil {
			t.Fatalf("GET %s as %s answers no referenced_by_count: %s", path, reader.name, response.Body.String())
		}
		at := slices.IndexFunc(read.OpenAsks, func(open askBacklinkCount) bool { return open.ID == ask })
		if at < 0 || read.OpenAsks[at].ReferencedByCount == nil {
			t.Fatalf("GET %s as %s answers no referenced_by_count of the open ask %s: %s", path, reader.name, ask, response.Body.String())
		}
		counts[version] = [2]int{*read.ReferencedByCount, *read.OpenAsks[at].ReferencedByCount}
	}
	return counts
}

// issueReferenceNodes is each node of reader's reference list of issue key that holds one of ids,
// as "<kind> <id>", once per entry of the list, and the list's body.
func issueReferenceNodes(t *testing.T, reader backlinkCountReader, key string, ids ...string) ([]string, string) {
	t.Helper()
	path := "/api/v1/issues/" + key + "/references"
	response := reader.read(path)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s", path, reader.name, response.Code, response.Body.String())
	}
	read := decodeBody[model.IssueReferences](t, response)
	var nodes []string
	for _, link := range slices.Concat(read.Links, read.LinkedFrom) {
		if slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(link.Node.ID, id) }) {
			nodes = append(nodes, link.Node.Kind+" "+link.Node.ID)
		}
	}
	return nodes, response.Body.String()
}

// documentReferencedBy is each source of reader's referenced-by list of the document id, as
// "<kind> <id>", keyed by version.
func documentReferencedBy(t *testing.T, reader backlinkCountReader, id string) map[string][]string {
	t.Helper()
	sources := map[string][]string{}
	for version, path := range map[string]string{
		"v1": "/api/v1/artifacts/" + id + "/references",
		"v2": "/api/v2/artifacts/" + id + "/references",
	} {
		response := reader.read(path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", path, reader.name, response.Code, response.Body.String())
		}
		read := decodeBody[struct {
			ReferencedBy []model.ReferencedBy `json:"referenced_by"`
			Items        []model.ReferencedBy `json:"items"`
		}](t, response)
		for _, source := range slices.Concat(read.ReferencedBy, read.Items) {
			sources[version] = append(sources[version], source.Kind+" "+source.ID)
		}
	}
	return sources
}

// TestADirectPostCountsTowardNoReferencedByCount: a reference whose source is a post of no issue
// and no document, or the message side of one, raises no referenced_by_count, for any reader.
// Issue K, its ask A and a direct message to S naming both by their dispatch:// addresses are
// written as the release before this one stored them, and release 1's copy carries the message to
// a comment; a release-1 direct post to S names both and a document D; a release-1 reply in the
// carried conversation names K, and the mirror keeps its message side, from which the test writes
// a refs row to K by SQL, since no build indexes a reference from a message with no issue. Each
// post's references are drained. Then K's referenced_by_count at v1 and v2, and A's among K's
// open_asks at each version, read as S, as T, a session outside the conversation, and as bob, a
// person outside it, live before and while a private project exists and once the kept count's
// worker has filled A's row, are each what they were before any post's references were written,
// where an issue comment naming K, A and D raised K's and A's by one; A's filled row holds that
// count. While the private project exists, K's reference list holds each post's comment node once
// and no message-side node for S and none of the posts for T or bob, and D's referenced-by list at
// both versions holds the direct post for S and not for T or bob, as the session rule admits each:
// the lists let a direct post past main's drop of a node of no project (directPostIDs).
//
// Controls, each shown once: the count's arms counting a direct post's references, and bob's count
// of K rises; the issue arm counting a source message of no issue, and bob's count of K rises by
// the seeded row; the copy owing the carried post no reference queue, and S's list misses the
// carried post; the reference list, or the referenced-by list, dropping a direct post as main drops
// every node of no project, and S's list of K, or of D, misses the posts.
func TestADirectPostCountsTowardNoReferencedByCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key := brokerTestProject + "-1"
	var ask, historical string
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		writeBaseIssue(t, database, brokerTestProject, key)
		if err := database.Pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Ship it?') returning id::text`,
			key).Scan(&ask); err != nil {
			t.Fatalf("write the base's ask: %v", err)
		}
		appendBaseEvent(t, database, key, "", "ask.opened", map[string]any{"id": ask})
		if err := database.Pool.QueryRow(ctx, `
			insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
			directText("The base's direct message naming dispatch://"+key+" and dispatch://"+key+"/ask/"+ask+"."),
			"session:"+directSession).Scan(&historical); err != nil {
			t.Fatalf("write the base's direct message to S: %v", err)
		}
	})
	rig := newDirectPostRigOn(t, testServerOptions{store: database})
	var owner *string
	if err := rig.database.Pool.QueryRow(ctx, `select direct_session_id from comments where id = $1 and issue_key is null and artifact_id is null`,
		historical).Scan(&owner); err != nil || owner == nil || *owner != directSession {
		t.Fatalf("the copy carried the base's direct message as a post owned by %v (%v), want a post of no issue and no document owned by %s", owner, err, directSession)
	}

	byToken := func(token string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return rig.asSession(t, token, http.MethodGet, path, nil)
		}
	}
	s := backlinkCountReader{"S by its own token", byToken(rig.sessionToken(directSession, false))}
	outside := backlinkCountReader{"T, a session outside the conversation, by its own token", byToken(rig.sessionToken(outsideSession, false))}
	bob := backlinkCountReader{"bob, a person outside the conversation", func(path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
	}}
	readers := []backlinkCountReader{s, outside, bob}
	names := " dispatch://" + key + " and dispatch://" + key + "/ask/" + ask + "."
	document := createProjectDocument(t, rig.handler, brokerTestProject, "Cited notes", "# Cited notes\n\nThe document the posts cite.\n")
	cites := " dispatch://" + brokerTestProject + "/artifact/" + document.Slug + "."

	before := map[string]map[string][2]int{}
	for _, reader := range readers {
		before[reader.name] = issueBacklinkCounts(t, reader, key, ask)
	}
	issueComment := postID(t, rig.answeredComment(t, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": directText("An issue comment naming") + names + cites}))
	want := map[string]map[string][2]int{}
	for _, reader := range readers {
		want[reader.name] = issueBacklinkCounts(t, reader, key, ask)
		for version, counts := range want[reader.name] {
			if was := before[reader.name][version]; counts != [2]int{was[0] + 1, was[1] + 1} {
				t.Fatalf("%s's counts of %s and its ask at %s are %v after an issue comment names both, want each one more than %v", reader.name, key, version, counts, was)
			}
		}
	}
	if targets := referencedTargets(t, rig.database, historical, key, ask); len(targets) != 0 {
		t.Fatalf("the carried post names %v before its references are drained, want nothing", targets)
	}

	post := rig.post(t, "v1", directSession, directText("A direct post naming")+names+cites)
	replied := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/agents/"+directSession+"/comments",
		map[string]any{"body": directText("A reply in the carried conversation naming") + " dispatch://" + key + ".", "delivery": "steer", "reply_to": historical}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("alice's reply in the carried conversation: status=%d body=%s, want 201", replied.Code, replied.Body.String())
	}
	reply := postID(t, replied)
	awaitIntentsSettled(t, rig.database, reply)
	var mirrored bool
	if err := rig.database.Pool.QueryRow(ctx, `select exists (select 1 from messages where id = $1::uuid and issue_key is null)`, reply).Scan(&mirrored); err != nil || !mirrored {
		t.Fatalf("the mirror keeps the reply's message side: %t (%v), want a message of no issue with its id", mirrored, err)
	}
	reconcileBlockIndexPass(t, rig.served.deps)
	posts := map[string]string{"the carried post": historical, "the direct post": post, "the reply": reply}
	for what, id := range posts {
		named := []string{"ask " + ask, "issue " + key}
		if id == reply {
			named = []string{"issue " + key}
		}
		if targets := referencedTargets(t, rig.database, id, key, ask); !slices.Equal(targets, named) {
			t.Errorf("%s's drained references name %v, want %v", what, targets, named)
		}
	}
	seedExec(t, rig.database, "the reply's message side's reference to K",
		`insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('message', $1, 'mentions', 'issue', $2)`, reply, key)

	requireCounts := func(when string) {
		t.Helper()
		for _, reader := range readers {
			for version, counts := range issueBacklinkCounts(t, reader, key, ask) {
				if counts != want[reader.name][version] {
					t.Errorf("%s: %s's counts of %s and of its ask at %s are %v, want %v, the counts without the posts",
						when, reader.name, key, version, counts, want[reader.name][version])
				}
			}
		}
	}
	requireList := func(when string, reader backlinkCountReader, seesPosts bool) {
		t.Helper()
		ids := slices.Collect(maps.Values(posts))
		nodes, body := issueReferenceNodes(t, reader, key, ids...)
		if !strings.Contains(body, issueComment) {
			t.Errorf("%s: K's reference list as %s lists no issue comment %s: %s", when, reader.name, issueComment, body)
		}
		var wantNodes []string
		if seesPosts {
			for _, id := range ids {
				wantNodes = append(wantNodes, "comment "+id)
			}
		}
		slices.Sort(nodes)
		slices.Sort(wantNodes)
		if !slices.Equal(nodes, wantNodes) {
			t.Errorf("%s: K's reference list as %s holds the nodes %v of the posts, want %v", when, reader.name, nodes, wantNodes)
		}
		if !seesPosts {
			for what, id := range posts {
				if strings.Contains(body, id) {
					t.Errorf("%s: K's reference list as %s names %s %s: %s", when, reader.name, what, id, body)
				}
			}
		}
		sources := documentReferencedBy(t, reader, document.ID)
		for _, version := range []string{"v1", "v2"} {
			listed := sources[version]
			if !slices.Contains(listed, "comment "+issueComment) {
				t.Errorf("%s: D's referenced-by list at %s as %s lists no issue comment %s: %v", when, version, reader.name, issueComment, listed)
			}
			if got := slices.Contains(listed, "comment "+post); got != seesPosts {
				t.Errorf("%s: D's referenced-by list at %s as %s lists the direct post %s: %t, want %t (%v)", when, version, reader.name, post, got, seesPosts, listed)
			}
		}
	}
	requireCounts("read live")

	// From here every caller that does not see every row is held to main's sight gate, and S is
	// tied to alice and has acted in the private project, as in c-direct-post's fixture.
	rig.privateProject(t, "PRBC")
	seedExec(t, rig.database, "the filled session pairs", `insert into session_projects_filled default values`)
	seedExec(t, rig.database, "S's act in the private project", `insert into session_projects (session_id, project_key) values ($1, 'PRBC')`, directSession)
	if err := access.TieSession(ctx, rig.database.Pool, directSession, brokerTestPerson); err != nil {
		t.Fatalf("tie S to alice: %v", err)
	}
	requireCounts("read live while a private project exists")
	requireList("while a private project exists", s, true)
	requireList("while a private project exists", outside, false)
	requireList("while a private project exists", bob, false)

	workerContext, stopWorker := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		(&refs.KeptCounts{Pool: rig.database.Pool}).Run(workerContext, nil)
	}()
	defer func() { stopWorker(); <-stopped }()
	kept := testwait.Until(t, "the kept count's worker to fill ask "+ask+"'s row of backlink_counts, with no mark or pending row left",
		func() (int, bool) {
			var count int
			err := rig.database.Pool.QueryRow(ctx, `
				select c.count from backlink_counts c
				where c.target_kind = 'ask' and c.target_id = $1
					and not exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = c.target_id)
					and not exists (select 1 from backlink_pending)`, ask).Scan(&count)
			return count, err == nil
		})
	if wantAsk := want[s.name]["v1"][1]; kept != wantAsk {
		t.Errorf("ask %s's filled row of backlink_counts holds %d, want %d, the count without the posts", ask, kept, wantAsk)
	}
	requireCounts("with the kept count filled, while a private project exists")
}

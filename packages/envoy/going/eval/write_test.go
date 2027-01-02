package eval

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	dispatchapp "github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var seededTemplate = storetest.Filled{Key: "going/eval seed", Fill: func(ctx context.Context, database *store.Store) error {
	seed, err := LoadSeed(Files)
	if err != nil {
		return err
	}
	if _, err := database.Pool.Exec(ctx, `drop table issue_role_holders`); err != nil {
		return fmt.Errorf("drop the older role-holder table: %w", err)
	}
	written, err := WriteSeed(ctx, database, seed)
	if err == nil && !written {
		err = errors.New("WriteSeed wrote nothing on an empty database")
	}
	return err
}}

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m, seededTemplate)) }

// If this test fails because it is brittle, delete it.
func TestTheSeededStoreHoldsTheSeed(t *testing.T) {
	ctx := context.Background()
	seed, err := LoadSeed(Files)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.OpenFilled(t, seededTemplate)

	for _, want := range seed.Issues {
		var title, status, route, claimedBy string
		var labels []string
		var priority *int16
		var parent, assignee *string
		var created time.Time
		var closed, claimed *time.Time
		var specVersions int
		var specAt *time.Time
		if err := database.Pool.QueryRow(ctx, `
			select i.title, i.status, i.labels, i.priority, i.parent_key, i.assignee, coalesce(i.route, ''),
			       i.created_at, i.closed_at, coalesce(i.claimed_by->>'id', ''), i.claimed_at,
			       (select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
			         where a.issue_key = i.key and a.is_primary),
			       (select v.created_at from artifact_versions v join artifacts a on a.id = v.artifact_id
			         where a.issue_key = i.key and a.is_primary and v.number = 1)
			from issues i where i.key = $1
		`, want.Key).Scan(&title, &status, &labels, &priority, &parent, &assignee, &route, &created, &closed,
			&claimedBy, &claimed, &specVersions, &specAt); err != nil {
			t.Fatalf("read issue %s: %v", want.Key, err)
		}
		if title != want.Title || status != want.Status || !slices.Equal(labels, orEmpty(want.Labels)) {
			t.Errorf("issue %s holds %q %s %v, want %q %s %v", want.Key, title, status, labels, want.Title, want.Status, want.Labels)
		}
		if (priority == nil) != (want.Priority == nil) || (priority != nil && int(*priority) != *want.Priority) {
			t.Errorf("issue %s holds the priority %v, want %v", want.Key, priority, want.Priority)
		}
		if value(parent) != want.Parent || value(assignee) != want.Assignee || route != sessionRoute(want.Route) {
			t.Errorf("issue %s holds the parent %q, assignee %q and route %q, want %q, %q and %q",
				want.Key, value(parent), value(assignee), route, want.Parent, want.Assignee, sessionRoute(want.Route))
		}
		if !created.Equal(want.CreatedAt) || !sameTime(closed, want.ClosedAt) {
			t.Errorf("issue %s was created at %s and closed at %v, want %s and %v", want.Key, created, closed, want.CreatedAt, want.ClosedAt)
		}
		var wantClaim string
		var wantClaimed *time.Time
		if want.Claim != nil {
			wantClaim, wantClaimed = want.Claim.Session, &want.Claim.At
		}
		if claimedBy != wantClaim || !sameTime(claimed, wantClaimed) {
			t.Errorf("issue %s is claimed by %q at %v, want %q at %v", want.Key, claimedBy, claimed, wantClaim, wantClaimed)
		}
		wantHolders := slices.SortedFunc(slices.Values(want.RoleHolders), func(a, b RoleHolder) int {
			return cmp.Or(strings.Compare(a.Role, b.Role), strings.Compare(a.Session, b.Session))
		})
		var holders []RoleHolder
		var atCreation bool
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(jsonb_agg(jsonb_build_object('role', role, 'session', session) order by role collate "C", session collate "C"), '[]'),
			       coalesce(bool_and(recorded_at = $2), true)
			from issue_role_session_holders where issue_key = $1
		`, want.Key, want.CreatedAt).Scan(&holders, &atCreation); err != nil {
			t.Fatalf("read the role holders of issue %s: %v", want.Key, err)
		}
		if !slices.Equal(holders, wantHolders) || !atCreation {
			t.Errorf("issue %s holds the role holders %v (each recorded at its creation: %t), want %v, each recorded then", want.Key, holders, atCreation, wantHolders)
		}
		if specVersions != 1 || !sameTime(specAt, &want.CreatedAt) {
			t.Errorf("the spec of issue %s holds %d versions, the first at %v; want 1 at %s", want.Key, specVersions, specAt, want.CreatedAt)
		}
	}

	for _, link := range seed.Links {
		var held bool
		query := `select exists (select 1 from issue_links where issue_key = $2 and kind = 'blocked_by' and target_key = $1)`
		if link.Kind == LinkRelates {
			query = `select exists (select 1 from refs r join comments c on c.id::text = r.from_id
			          where r.from_kind = 'comment' and c.issue_key = $1 and r.to_kind = 'issue' and r.to_id = $2)`
		}
		if err := database.Pool.QueryRow(ctx, query, link.From, link.To).Scan(&held); err != nil {
			t.Fatalf("read the link from %s to %s: %v", link.From, link.To, err)
		}
		if !held {
			t.Errorf("the store holds no %s link from %s to %s", link.Kind, link.From, link.To)
		}
	}

	for _, ask := range seed.Asks {
		var state, author string
		var answer []byte
		var created time.Time
		var openedSeq *int
		var ownerSeq int
		if err := database.Pool.QueryRow(ctx, `
			select a.state, a.author->>'id', a.answer, a.created_at,
			       (select e.seq from events e where e.type = 'ask.opened' and e.payload->>'id' = a.id::text
			         and e.issue_key is not distinct from a.issue_key and e.artifact_id is not distinct from a.artifact_id),
			       coalesce((select last_seq from issues where key = a.issue_key), (select last_seq from artifacts where id = a.artifact_id))
			from asks a where a.id = $1
		`, ItemID("ask", ask.ID)).Scan(&state, &author, &answer, &created, &openedSeq, &ownerSeq); err != nil {
			t.Fatalf("read ask %s: %v", ask.ID, err)
		}
		if state != ask.State || author != ask.AskedBy || !created.Equal(ask.CreatedAt) {
			t.Errorf("ask %s is %s by %s at %s, want %s by %s at %s", ask.ID, state, author, created, ask.State, ask.AskedBy, ask.CreatedAt)
		}
		if ask.Answer != nil {
			var stored struct {
				User     string    `json:"user"`
				Selected []string  `json:"selected"`
				Text     string    `json:"text"`
				At       time.Time `json:"at"`
			}
			if err := json.Unmarshal(answer, &stored); err != nil || stored.User != ask.Answer.By ||
				!slices.Equal(stored.Selected, ask.Answer.Selected) || stored.Text != ask.Answer.Text || !stored.At.Equal(ask.Answer.At) {
				t.Errorf("ask %s holds the answer %s, want %+v", ask.ID, answer, *ask.Answer)
			}
		}
		if openedSeq == nil || *openedSeq > ownerSeq {
			t.Errorf("ask %s has the opening event %v under an owner whose last sequence is %d, want one at or below it", ask.ID, openedSeq, ownerSeq)
		}
	}

	for _, comment := range seed.Comments {
		var body, author string
		var created time.Time
		var eventBody *string
		var eventSeq *int
		var ownerSeq int
		if err := database.Pool.QueryRow(ctx, `
			select c.body, c.author->>'id', c.created_at, e.payload->>'body', e.seq,
			       coalesce((select last_seq from issues where key = c.issue_key), (select last_seq from artifacts where id = c.artifact_id))
			from comments c
			left join events e on e.type = 'comment.created' and e.payload->>'id' = c.id::text
			  and e.issue_key is not distinct from c.issue_key and e.artifact_id is not distinct from c.artifact_id
			where c.id = $1
		`, ItemID("comment", comment.ID)).Scan(&body, &author, &created, &eventBody, &eventSeq, &ownerSeq); err != nil {
			t.Fatalf("read comment %s: %v", comment.ID, err)
		}
		if body != comment.Body || author != comment.Author || !created.Equal(comment.CreatedAt) {
			t.Errorf("comment %s holds %q by %s at %s, want %q by %s at %s", comment.ID, body, author, created, comment.Body, comment.Author, comment.CreatedAt)
		}
		if eventSeq == nil || *eventSeq > ownerSeq || eventBody == nil || *eventBody != comment.Body {
			t.Errorf("comment %s has the comment.created event %v with the body %v under an owner whose last sequence is %d, want one at or below it with the comment's body",
				comment.ID, eventSeq, eventBody, ownerSeq)
		}
		var stored model.Actor
		var nodeKind, nodeAddress *string
		var nodeHeld bool
		var authoredKinds, authoredIDs []string
		if err := database.Pool.QueryRow(ctx, `
			select c.author, c.node_kind, c.node_address,
			       exists (select 1 from graph_nodes n where n.kind = c.node_kind and n.id = c.node_address),
			       coalesce(array_agg(t.to_kind order by t.seq) filter (where t.seq is not null), '{}'),
			       coalesce(array_agg(t.to_id order by t.seq) filter (where t.seq is not null), '{}')
			from comments c
			left join graph_tuples t on t.from_kind = $2 and t.from_id = c.id::text and t.kind = $3 and t.asserted
			  and exists (select 1 from graph_nodes a where a.kind = t.to_kind and a.id = t.to_id)
			where c.id = $1
			group by c.id
		`, ItemID("comment", comment.ID), graphstore.KindComment, graphstore.TupleAuthoredBy).Scan(
			&stored, &nodeKind, &nodeAddress, &nodeHeld, &authoredKinds, &authoredIDs); err != nil {
			t.Fatalf("read the store's comment %s: %v", comment.ID, err)
		}
		wantKind, wantID, _ := graphstore.AuthorOf(stored)
		if value(nodeKind) != graphstore.KindComment || value(nodeAddress) != ItemID("comment", comment.ID) || !nodeHeld {
			t.Errorf("comment %s names the node %q %q (held %t), want its own comment node, held", comment.ID, value(nodeKind), value(nodeAddress), nodeHeld)
		}
		if !slices.Equal(authoredKinds, []string{wantKind}) || !slices.Equal(authoredIDs, []string{wantID}) {
			t.Errorf("comment %s is authored_by %v %v, want one tuple to the held node %s %s", comment.ID, authoredKinds, authoredIDs, wantKind, wantID)
		}
	}
	for _, message := range seed.Messages {
		var issue, author string
		var created time.Time
		var eventBody *string
		var eventAt *time.Time
		var mentions []string
		if err := database.Pool.QueryRow(ctx, `
			select c.issue_key, c.author->>'id', c.created_at, e.payload->>'body', e.created_at,
			  array(select m.target from comment_mentions m where m.comment_id = c.id order by m.target)
			from comments c
			left join events e on e.type = 'comment.created' and e.payload->>'id' = c.id::text and e.issue_key = c.issue_key
			where c.id = $1
		`, ItemID("message", message.ID)).Scan(&issue, &author, &created, &eventBody, &eventAt, &mentions); err != nil {
			t.Fatalf("read message %s: %v", message.ID, err)
		}
		if issue != message.Issue || author != message.Author || !created.Equal(message.CreatedAt) {
			t.Errorf("message %s is on %s by %s at %s, want %s by %s at %s", message.ID, issue, author, created, message.Issue, message.Author, message.CreatedAt)
		}
		if want := slices.DeleteFunc([]string{sessionRoute(message.To)}, func(target string) bool { return target == "" }); !slices.Equal(mentions, want) {
			t.Errorf("message %s mentions %v, want %v", message.ID, mentions, want)
		}
		if eventBody == nil || *eventBody != message.Body || eventAt == nil || !eventAt.Equal(message.CreatedAt) {
			t.Errorf("message %s has the comment.created event with the body %v at %v, want one on %s with the message's body at %s",
				message.ID, eventBody, eventAt, message.Issue, message.CreatedAt)
		}
	}
	type wantEvent struct {
		owner, kind string
		at          time.Time
		holds       map[string]any
	}
	var wants []wantEvent
	titles := rosterTitles(seed)
	for _, issue := range seed.Issues {
		status := issue.Status
		if issue.ClosedAt != nil {
			status = "todo"
		}
		wants = append(wants, wantEvent{issue.Key, "issue.created", issue.CreatedAt,
			map[string]any{"key": issue.Key, "title": issue.Title, "status": status, "closed_at": nil, "claim": nil}})
		if issue.Claim != nil {
			holder := map[string]any{"id": issue.Claim.Session, "origin": map[string]any{"session_title": titles[issue.Claim.Session]}}
			wants = append(wants, wantEvent{issue.Key, "issue.claimed", issue.Claim.At,
				map[string]any{"key": issue.Key, "reason": "claimed", "claim": map[string]any{"actor": holder}}})
		}
		if issue.ClosedAt != nil {
			wants = append(wants, wantEvent{issue.Key, "issue.closed", *issue.ClosedAt,
				map[string]any{"key": issue.Key, "status": "done", "changed": []string{"status", "closed_at"}}})
		}
	}
	for _, ask := range seed.Asks {
		if ask.Answer != nil {
			wants = append(wants, wantEvent{ask.Owner, "ask.answered", ask.Answer.At,
				map[string]any{"id": ItemID("ask", ask.ID), "state": "answered", "answer": map[string]any{"user": ask.Answer.By}}})
		}
	}
	for _, artifact := range seed.Artifacts {
		wants = append(wants, wantEvent{artifact.Owner + "/artifact/" + artifact.Slug, "artifact.created", artifact.CreatedAt,
			map[string]any{"artifact": map[string]any{"id": artifactID(artifact.Owner, artifact.Slug), "slug": artifact.Slug}}})
	}
	for _, want := range wants {
		holds, err := json.Marshal(want.holds)
		if err != nil {
			t.Fatal(err)
		}
		var found int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from events
			where type = $1 and created_at = $2 and payload @> $3::jsonb
			  and (payload->>'last_seq' is null or (payload->>'last_seq')::int = seq)
		`, want.kind, want.at, string(holds)).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if found != 1 {
			t.Errorf("%s has %d %s events at %s holding %s, want one", want.owner, found, want.kind, want.at, holds)
		}
	}
	var disordered []string
	rows, err := database.Pool.Query(ctx, `
		select coalesce(issue_key, artifact_id::text) || ' ' || seq || ' ' || type
		from (select *, lag(created_at) over (partition by issue_key, artifact_id order by seq) as before from events) e
		where before > created_at order by 1
	`)
	if err != nil {
		t.Fatal(err)
	}
	if disordered, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if len(disordered) > 0 {
		t.Errorf("these events are numbered after a later event of their owner: %v", disordered)
	}
	for _, artifact := range seed.Artifacts {
		var content []byte
		var markdown *string
		if err := database.Pool.QueryRow(ctx, `
			select v.content, v.markdown from artifact_versions v
			join artifacts a on a.id = v.artifact_id where a.slug = $1 and v.number = 1
		`, artifact.Slug).Scan(&content, &markdown); err != nil {
			t.Fatalf("read %s/%s: %v", artifact.Owner, artifact.Slug, err)
		}
		stored := value(markdown)
		if content != nil {
			stored = string(content)
		}
		if artifact.Kind != ArtifactDocument && stored != artifact.Body {
			t.Errorf("the %s %s holds %d bytes, want the %d of its seed", artifact.Kind, artifact.Slug, len(stored), len(artifact.Body))
		}
		if first := strings.SplitN(artifact.Body, "\n", 2)[0]; artifact.Kind == ArtifactDocument && !strings.Contains(stored, strings.TrimPrefix(first, "# ")) {
			t.Errorf("the document %s holds %q, which lacks its first line %q", artifact.Slug, stored, first)
		}
	}

	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	defer func() { _ = service.Shutdown(ctx) }()
	read := func(owner, slug, markdown string) {
		t.Helper()
		text, _, err := service.TextWithToken(ctx, artifactID(owner, slug))
		first := strings.TrimPrefix(strings.SplitN(markdown, "\n", 2)[0], "# ")
		if err != nil || !strings.Contains(text, first) {
			t.Errorf("the text of %s/%s reads %q (%v), which lacks its first line %q", owner, slug, text, err, first)
		}
	}
	for _, artifact := range seed.Artifacts {
		if artifact.Kind == ArtifactDocument {
			read(artifact.Owner, artifact.Slug, artifact.Body)
		}
	}
	for _, issue := range seed.Issues {
		if issue.Spec != "" {
			read(issue.Key, "spec", issue.Spec)
			continue
		}
		if text, _, err := service.TextWithToken(ctx, artifactID(issue.Key, "spec")); err != nil || strings.TrimSpace(text) != "" {
			t.Errorf("the text of %s/spec, which the seed gives none, reads %q (%v), want an empty text", issue.Key, text, err)
		}
	}

	for _, issue := range seed.Issues {
		if issue.ClosedAt == nil {
			continue
		}
		if err := reopen(ctx, database, service, issue.Key); err != nil {
			t.Errorf("reopen %s: %v", issue.Key, err)
		}
	}

	var unnumbered int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from projects p where p.next_number <> (select max(number) + 1 from issues where project_key = p.key)
	`).Scan(&unnumbered); err != nil || unnumbered != 0 {
		t.Errorf("%d projects number their next issue at another number than one past their last (%v)", unnumbered, err)
	}

	again, err := WriteSeed(ctx, database, seed)
	if err != nil || again {
		t.Errorf("WriteSeed on the seeded database = %v, %v; want nothing written and no error", again, err)
	}
	var issues int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues`).Scan(&issues); err != nil || issues != len(seed.Issues) {
		t.Errorf("the store holds %d issues after a second write, want %d (%v)", issues, len(seed.Issues), err)
	}

	other := storetest.Open(t)
	for _, statement := range []string{
		`insert into people (email) values ('x@example.com')`,
		`insert into projects (key, name, default_assignee) values ('ELSE', 'Something else', 'x@example.com')`,
	} {
		if _, err := other.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if written, err := WriteSeed(ctx, other, seed); written || err == nil || !strings.Contains(err.Error(), "ELSE") {
		t.Errorf("WriteSeed on a database holding project ELSE = %v, %v; want a refusal naming ELSE", written, err)
	}
}

func readerOf(seed *Seed, key string) string {
	for _, project := range seed.Projects {
		if project.Key == key && project.Private() {
			return project.Owner
		}
	}
	return seed.People[0].Login
}

func TestASeededClaimNamesItsHolderByTitle(t *testing.T) {
	seed, err := LoadSeed(Files)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.OpenFilled(t, seededTemplate)
	server := seededServer(t, database)
	titles := rosterTitles(seed)
	claims := 0
	for _, issue := range seed.Issues {
		if issue.Claim == nil {
			continue
		}
		claims++
		want := titles[issue.Claim.Session]
		if want == "" {
			t.Fatalf("session %s, which claims %s, has no title on the seed's roster", issue.Claim.Session, issue.Key)
		}
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/issues/"+issue.Key, nil)
		request.Header.Set("X-Dispatch-User", readerOf(seed, projectOf(issue.Key)))
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/issues/%s answered %d: %s", issue.Key, response.Code, response.Body.String())
		}
		var read struct {
			Claim *model.IssueClaim `json:"claim"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode the read of %s: %v", issue.Key, err)
		}
		claim := read.Claim
		if claim == nil || claim.Actor.Kind != "session" || claim.Actor.ID != issue.Claim.Session ||
			claim.Actor.Origin == nil || claim.Actor.Origin.SessionTitle != want {
			t.Errorf("the read of %s gives the claim %+v, want session %s with the title %q in its origin", issue.Key, claim, issue.Claim.Session, want)
		}
	}
	if claims == 0 {
		t.Fatal("the seed holds no claim to read")
	}
}

func TestTheSeedPlacesEachSessionInTheProjectsItActedIn(t *testing.T) {
	ctx := context.Background()
	seed, err := LoadSeed(Files)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.OpenFilled(t, seededTemplate)
	var filled int
	if err := database.Pool.QueryRow(ctx, `select count(*) from session_projects_filled`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	if filled != 1 {
		t.Errorf("session_projects_filled holds %d rows, want 1: without it the roster of a deployment with a private project shows no other session", filled)
	}
	rows, err := database.Pool.Query(ctx, `select session_id, project_key from session_projects`)
	if err != nil {
		t.Fatal(err)
	}
	placed := map[string][]string{}
	for rows.Next() {
		var session, project string
		if err := rows.Scan(&session, &project); err != nil {
			t.Fatal(err)
		}
		placed[session] = append(placed[session], project)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sessions := map[string]bool{}
	for _, session := range seed.Sessions {
		sessions[session.ID] = true
	}
	projects := map[string]bool{}
	for _, project := range seed.Projects {
		projects[project.Key] = true
	}
	for session, keys := range placed {
		for _, key := range keys {
			if !sessions[session] || !projects[key] {
				t.Errorf("session_projects places %s in %s, which are not a session and a project of the seed", session, key)
			}
		}
	}
	claims := 0
	for _, issue := range seed.Issues {
		if issue.Claim == nil {
			continue
		}
		claims++
		if project := projectOf(issue.Key); !slices.Contains(placed[issue.Claim.Session], project) {
			t.Errorf("session %s claims %s but session_projects places it in %v, not %s", issue.Claim.Session, issue.Key, placed[issue.Claim.Session], project)
		}
	}
	if claims == 0 || len(placed) == 0 {
		t.Fatalf("the seed holds %d claims and places %d sessions, so the test proves nothing", claims, len(placed))
	}
	for _, project := range seed.Projects {
		if project.Visibility != ProjectPrivate {
			continue
		}
		for session, keys := range placed {
			if slices.Contains(keys, project.Key) && !actsIn(seed, session, project.Key) {
				t.Errorf("session %s is placed in the private project %s, where it did nothing", session, project.Key)
			}
		}
	}
}

func TestEachPersonOfTheSeedSeesEverySessionThatActedInTheirProjects(t *testing.T) {
	ctx := context.Background()
	seed, err := LoadSeed(Files)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.OpenFilled(t, seededTemplate)
	placed, err := pgx.CollectRows(must(database.Pool.Query(ctx, `select session_id, project_key from session_projects`)),
		pgx.RowToStructByPos[struct{ Session, Project string }])
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(seed.Sessions))
	for index, session := range seed.Sessions {
		ids[index] = session.ID
	}
	checked, hidden := 0, 0
	for _, person := range seed.People {
		var holds []string
		for _, project := range seed.Projects {
			if !project.Private() || project.Owner == person.Login || slices.Contains(project.Members, person.Login) {
				holds = append(holds, project.Key)
			}
		}
		viewer := model.Viewer{Person: person.Login, Open: true, Sees: holds, AnyPrivate: true}
		listed, err := pgx.CollectRows(must(database.Pool.Query(ctx, access.RosterSessionsSQL, ids, access.VisibilityArgument(viewer))), pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		hidden += len(ids) - len(listed)
		for _, pair := range placed {
			if !slices.Contains(holds, pair.Project) {
				continue
			}
			checked++
			if !slices.Contains(listed, pair.Session) {
				var in []string
				for _, other := range placed {
					if other.Session == pair.Session {
						in = append(in, other.Project)
					}
				}
				t.Errorf("session %s acted in %v and %s holds %s, but the roster hides the session from %s: a task that %s asks about it has no answer but \"no such session\"",
					pair.Session, in, person.Login, pair.Project, person.Login, person.Login)
			}
		}
	}
	if checked == 0 || hidden == 0 {
		t.Fatalf("checked %d pairs and the roster hid %d sessions from the people of the seed: the check cannot fail", checked, hidden)
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func actsIn(seed *Seed, session, project string) bool {
	for _, issue := range seed.Issues {
		if projectOf(issue.Key) != project {
			continue
		}
		if (issue.Claim != nil && issue.Claim.Session == session) || issue.Route == session {
			return true
		}
		for _, holder := range issue.RoleHolders {
			if holder.Session == session {
				return true
			}
		}
	}
	for _, message := range seed.Messages {
		if message.Author == session && projectOf(message.Issue) == project {
			return true
		}
	}
	for _, comment := range seed.Comments {
		if comment.Author == session && projectOfReference(comment.Owner) == project {
			return true
		}
	}
	for _, ask := range seed.Asks {
		if ask.AskedBy == session && projectOfReference(ask.Owner) == project {
			return true
		}
	}
	return false
}

func TestTheSeededServerServesThePicturesAndTheLargeFileFromTheirRows(t *testing.T) {
	seed, err := LoadSeed(Files)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.OpenFilled(t, seededTemplate)
	server := seededServer(t, database)
	files := 0
	for _, artifact := range seed.Artifacts {
		if artifact.Kind == ArtifactDocument {
			continue
		}
		files++
		path := "/api/v1/issues/" + artifact.Owner + "/artifacts/" + artifact.Slug + "/versions/1"
		if !strings.Contains(artifact.Owner, "-") {
			path = "/api/v1/projects/" + artifact.Owner + "/artifacts/" + artifact.Slug + "/versions/1"
		}
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+path, nil)
		request.Header.Set("X-Dispatch-User", readerOf(seed, projectOf(artifact.Owner)))
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Errorf("GET %s answered %d: %s", path, response.Code, clip(response.Body.String()))
			continue
		}
		if got := response.Body.String(); got != artifact.Body {
			t.Errorf("GET %s gave %d bytes, want the %d of the seed", path, len(got), len(artifact.Body))
		}
		if got := response.Header().Get("Content-Type"); got != artifact.ContentType {
			t.Errorf("GET %s gave the content type %q, want %q", path, got, artifact.ContentType)
		}
	}
	if files == 0 {
		t.Fatal("the seed holds no file or picture to read")
	}
}

func TestAPrivateProjectOfTheSeedIsReadByItsPeopleAndNoOther(t *testing.T) {
	seed, err := LoadSeed(Files)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(seed.Projects, func(p Project) bool { return p.Private() })
	if at < 0 {
		t.Fatal("the seed holds no private project")
	}
	private := seed.Projects[at]
	database := storetest.OpenFilled(t, seededTemplate)
	server := seededServer(t, database)
	count := func(route, field, person string) (int, int) {
		request := httptest.NewRequest(http.MethodGet, "http://dispatch.test"+route+"?project="+private.Key+"&limit=5", nil)
		request.Header.Set("X-Dispatch-User", person)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			return response.Code, 0
		}
		var read map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode the read of %s as %s: %v", private.Key, person, err)
		}
		var rows []json.RawMessage
		if err := json.Unmarshal(read[field], &rows); err != nil {
			t.Fatalf("the read of %s as %s holds no %s: %s", private.Key, person, field, clip(response.Body.String()))
		}
		return response.Code, len(rows)
	}
	for _, person := range append([]string{private.Owner}, private.Members...) {
		if status, rows := count("/api/v2/issues", "items", person); rows == 0 {
			t.Errorf("GET /api/v2/issues answered %d and %d rows to %s, who holds project %s: the check cannot see rows at all",
				status, rows, person, private.Key)
		}
	}
	for _, person := range seed.People {
		if person.Login == private.Owner || slices.Contains(private.Members, person.Login) {
			continue
		}
		if status, rows := count("/api/v2/issues", "items", person.Login); rows > 0 {
			t.Errorf("GET /api/v2/issues answered %d and %d rows of project %s to %s, who holds no part of it: every answer of the command bar is made from this route",
				status, rows, private.Key, person.Login)
		}
		status, rows := count("/api/v1/issues", "issues", person.Login)
		t.Logf("GET /api/v1/issues answers %d and %d rows of project %s to %s, who holds no part of it. A sightUntilPrivate row admits every full member until INFRA-6168's row policies and Wave E's E3 hold those rows; see the walk in internal/dispatch/api/sight_walk_test.go, lines 183-188. No answer of the command bar is made from this route.",
			status, rows, private.Key, person.Login)
	}
}

func seededServer(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	signingKey := auth.SingleSigningKey("going-eval-test-key")
	people := peoplestore.NewPgPeopleStore(database.Pool, signingKey, nil)
	app, err := routes.BuildAppContext(routes.AppContextOptions{
		SigningKey: signingKey,
		People:     people,
		Identity:   identity.HeaderIdentity{People: people},
		Store:      database,
		Docs:       documents,
		Events:     broker,
		Lifetime:   t.Context(),
	})
	if err != nil {
		t.Fatalf("build the server: %v", err)
	}
	handler, background := routes.New(app, dispatchapp.MountAPI, roles.All)
	t.Cleanup(background.Wait)
	return handler
}

func rosterTitles(seed *Seed) map[string]string {
	titles := map[string]string{}
	for _, session := range seed.Sessions {
		titles[session.ID] = session.Title
	}
	return titles
}

func reopen(ctx context.Context, database *store.Store, service *docs.Service, key string) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := tx.Exec(ctx, `update issues set status = 'todo', closed_at = null where key = $1`, key); err != nil {
		return err
	}
	versions, err := service.ClosedIssueVersions(joined, key, nil)
	if err != nil {
		return err
	}
	if err := service.MarkReopenOwedAskDocuments(joined, key, nil); err != nil {
		return err
	}
	if err := service.FollowClosedIssueVersions(joined, key, versions); err != nil {
		return err
	}
	return ledger.Commit(joined)
}

func orEmpty(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func value(pointer *string) string {
	if pointer == nil {
		return ""
	}
	return *pointer
}

func sameTime(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.Equal(*want)
}

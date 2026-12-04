package access

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCredentialCoversDecidesOnlyPrivateProjects (R3, plan D8): a list decides only which private
// projects its credential reaches, for every credential, a limited member's as a full member's
// (its person's limit is Sees', not this test's). carol's token that lists PRIV covers PUB and
// PRIV, and not PRIV2; a person's token that lists none covers the public projects and no private
// one, since a private project needs a token that lists it; the shared token covers PUB and not
// PRIV; a credential of no person that lists PRIV covers PRIV and PUB (R3); a browser lists
// nothing and covers every project. A results token's write is held to its one project, private or
// public (ResultsOnly, withinProjectScope's write rule): one of PRIV covers PRIV alone, and one of
// PUB covers PUB alone. The empty project stands for every project and is not private, so each
// credential covers it except a results token's.
func TestCredentialCoversDecidesOnlyPrivateProjects(t *testing.T) {
	private := map[string]bool{"": false, "PUB": false, "PRIV": true, "PRIV2": true}
	for _, test := range []struct {
		name   string
		cred   Credential
		covers []string
	}{
		{"carol's token that lists PRIV", Credential{Listed: []string{"PRIV"}, Person: true}, []string{"", "PRIV", "PUB"}},
		{"the shared token", Credential{}, []string{"", "PUB"}},
		{"a person's token that lists none", Credential{Person: true}, []string{"", "PUB"}},
		{"a token of no person that lists PRIV", Credential{Listed: []string{"PRIV"}}, []string{"", "PRIV", "PUB"}},
		{"carol's browser", Credential{Person: true, Browser: true}, []string{"", "PRIV", "PRIV2", "PUB"}},
		{"a results token of PRIV", Credential{Listed: []string{"PRIV"}, ResultsOnly: true}, []string{"PRIV"}},
		{"a results token of PUB", Credential{Listed: []string{"PUB"}, ResultsOnly: true}, []string{"PUB"}},
	} {
		for project, isPrivate := range private {
			if got, want := CredentialCovers(test.cred, project, isPrivate), slices.Contains(test.covers, project); got != want {
				t.Errorf("%s: CredentialCovers(%s, private=%t) = %t, want %t", test.name, project, isPrivate, got, want)
			}
		}
	}
}

// TestACredentialOfNoPersonSeesThePrivateProjectsItLists (R3): a credential that names no person
// sees every public project and the private projects its list names, as Resolve answers it: a
// service-account token that lists PRIV sees PRIV and PUB, and one that lists nothing, the shared
// token, sees PUB alone. These two rows are the rule's, read through Resolve. A job's broker token
// also names no person and lists projects, and no row of this test runs that shape.
func TestACredentialOfNoPersonSeesThePrivateProjectsItLists(t *testing.T) {
	database := seedAccess(t)
	for _, test := range []struct {
		name  string
		actor model.Actor
		sees  []string
	}{
		{"a service-account token that lists PRIV", model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{Projects: []string{"PRIV"}}}, []string{"PRIV", "PUB"}},
		{"the shared token, which lists nothing", model.Actor{Credential: &model.Credential{}}, []string{"PUB"}},
	} {
		viewer, err := Resolve(context.Background(), database.Pool, test.actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", test.name, err)
		}
		if !slices.Equal(viewer.Sees, test.sees) || !viewer.Open {
			t.Errorf("%s: Resolve = %+v, want an open viewer that sees %v", test.name, viewer, test.sees)
		}
	}
}

// The people of the list rule's combinations (listRuleCases) beside newbie, whom the broker signs
// in: a full member, a limited member, and a person no people row holds who presents a personal
// token or a browser.
const (
	listRuleFull       = "full@example.com"
	listRuleRestricted = "restricted@other.example"
	listRuleUnrecorded = "unrecorded@example.com"
)

// listRuleCaller is one caller of the list rule's combinations and what the formula reads of it:
// its person ("" for none), whether it is its person's browser, whether its person is a limited
// member, whether it is a broker token, and its list.
type listRuleCaller struct {
	name                string
	actor               model.Actor
	person              string
	browser, restricted bool
	broker              bool
	listed              []string
}

// listRuleWorld is the database listRuleCases seeds, its five projects with which of them are
// private, what each person sees, the lists the tokens carry, and the callers.
type listRuleWorld struct {
	database   *store.Store
	projects   []string
	private    map[string]bool
	personSees map[string][]string
	lists      [][]string
	callers    []listRuleCaller
}

// listRuleCases seeds the list rule's combinations and answers them; TestTheListRuleIsOneInGoAndSQL
// and TestTheRowPoliciesReadExactlyTheProjectsResolveGives share them. PUBSEEN and PRIVSEEN name
// full@ and restricted@ directly, PRIVGROUP names the group crew, whose members they both are, and
// PUBUNSEEN and PRIVUNSEEN name nobody. The callers: the browser of a full member (full@), of a
// limited member (restricted@) and of a person no people row holds (unrecorded@), the personal
// token and the broker token of full@ and restricted@, a broker token of a person no people row
// holds (newbie@), a personal token of unrecorded@, and a token of no person; each token with
// every list of none, one and two of the five projects, and the list of the three private ones.
// What each person sees is stated here (personSees), apart from every form of the rule: a person no
// people row holds is a full member, whatever the credential (a member is full unless marked
// limited), so newbie@ and unrecorded@ see every public project and no private one.
//
// unrecorded@'s personal token is a caller a request can present: agent_tokens.owner references no
// table (0017_agent_tokens), people was made empty after it and copied no owner in (0068_people),
// and api's personalTokenActor reads the owner off the token's own row alone. A browser of such a
// person is not, and is held all the same: every sign-in writes the person's people row before it
// mints the cookie (the routes' authCallback through SignInRule.WriteSignIn, authDevSignIn through
// People.Record), IAP and header identity write it on every request (identity.IAPIdentity.Login,
// identity.HeaderIdentity.Login), a cookie whose person holds no row fails Membership.Confirm, and
// no code deletes a people row.
func listRuleCases(t *testing.T) listRuleWorld {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into people (email, member_kind) values
			('olga@example.com', 'full'), ('full@example.com', 'full'), ('restricted@other.example', 'restricted');
		insert into projects (key, name, default_assignee, visibility) values
			('PUBSEEN', 'Public seen', 'olga@example.com', 'public'),
			('PUBUNSEEN', 'Public unseen', 'olga@example.com', 'public'),
			('PRIVSEEN', 'Private seen', 'olga@example.com', 'private'),
			('PRIVUNSEEN', 'Private unseen', 'olga@example.com', 'private'),
			('PRIVGROUP', 'Private through a group', 'olga@example.com', 'private');
		insert into access_groups (name, owner) values ('crew', 'olga@example.com');
		insert into access_group_members (group_name, person) values ('crew', 'full@example.com'), ('crew', 'restricted@other.example');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PUBSEEN', 'person', 'full@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('PUBSEEN', 'person', 'restricted@other.example', '{"kind":"user","id":"olga@example.com"}'),
			('PRIVSEEN', 'person', 'full@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('PRIVSEEN', 'person', 'restricted@other.example', '{"kind":"user","id":"olga@example.com"}'),
			('PRIVGROUP', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("seed the combinations: %v", err)
	}
	world := listRuleWorld{
		database: database,
		projects: []string{"PRIVGROUP", "PRIVSEEN", "PRIVUNSEEN", "PUBSEEN", "PUBUNSEEN"},
		private:  map[string]bool{"PRIVGROUP": true, "PRIVSEEN": true, "PRIVUNSEEN": true, "PUBSEEN": false, "PUBUNSEEN": false},
		// What each person sees, by the person rule.
		personSees: map[string][]string{
			listRuleFull:       {"PRIVGROUP", "PRIVSEEN", "PUBSEEN", "PUBUNSEEN"},
			listRuleRestricted: {"PRIVGROUP", "PRIVSEEN", "PUBSEEN"},
			newbie:             {"PUBSEEN", "PUBUNSEEN"},
			listRuleUnrecorded: {"PUBSEEN", "PUBUNSEEN"},
		},
		lists: [][]string{nil},
	}
	for i, first := range world.projects {
		world.lists = append(world.lists, []string{first})
		for _, second := range world.projects[i+1:] {
			world.lists = append(world.lists, []string{first, second})
		}
	}
	world.lists = append(world.lists, []string{"PRIVGROUP", "PRIVSEEN", "PRIVUNSEEN"})
	broker := func(person string, list []string) model.Actor {
		session := "ses_broker_" + strings.Split(person, "@")[0]
		return model.Actor{Kind: "session", ID: session, Owner: new(person),
			Credential: &model.Credential{Scopes: model.Scopes, Session: session, Projects: list}}
	}
	for _, person := range []string{listRuleFull, listRuleRestricted, listRuleUnrecorded} {
		world.callers = append(world.callers, listRuleCaller{name: person + "'s browser", actor: cookie(person), person: person, browser: true, restricted: person == listRuleRestricted})
	}
	for _, list := range world.lists {
		for _, person := range []string{listRuleFull, listRuleRestricted} {
			world.callers = append(world.callers,
				listRuleCaller{name: fmt.Sprintf("%s's personal token listing %v", person, list), actor: personalToken(person, list...), person: person, restricted: person == listRuleRestricted, listed: list},
				listRuleCaller{name: fmt.Sprintf("%s's broker token listing %v", person, list), actor: broker(person, list), person: person, restricted: person == listRuleRestricted, broker: true, listed: list})
		}
		world.callers = append(world.callers,
			listRuleCaller{name: fmt.Sprintf("%s's broker token listing %v", newbie, list), actor: broker(newbie, list), person: newbie, broker: true, listed: list},
			listRuleCaller{name: fmt.Sprintf("%s's personal token listing %v", listRuleUnrecorded, list), actor: personalToken(listRuleUnrecorded, list...), person: listRuleUnrecorded, listed: list},
			listRuleCaller{name: fmt.Sprintf("a token of no person listing %v", list),
				actor: model.Actor{Service: new("system:serviceaccount:legion:worker"), Credential: &model.Credential{Projects: list}}, listed: list})
	}
	return world
}

// sees is the formula, written apart from every form of the rule: c sees project when its person
// sees it (a caller of no person has no person's limit) and it is public, or c's list names it,
// or c is its person's browser.
func (w listRuleWorld) sees(c listRuleCaller, project string) bool {
	if c.person != "" && !slices.Contains(w.personSees[c.person], project) {
		return false
	}
	return !w.private[project] || slices.Contains(c.listed, project) || c.browser
}

// TestTheListRuleIsOneInGoAndSQL: the list rule is one formula, which its Go form
// (Credential.Sees, through CredentialCovers) and its SQL form (VisibleProjectsSQL, through
// Resolve) both answer: a caller sees project P when its person sees P and P is public, or its
// list names P, or it is the person's browser; a caller of no person sees P when P is public or its
// list names P. A list narrows private projects only, a limited member's as well as a full
// member's. A person sees P when P's owner is the person, P's access list names the person, P's
// list names a group the person is a member of (a limited member too), or P is public and the
// person is a full member, so a limited member sees no public project whose list does not name it,
// whatever its credential lists.
//
// The callers and what each person sees are listRuleCases', and both forms are held to the
// formula over them (listRuleWorld.sees). With no private project no list decides anything a
// caller reads: each caller sees what its person sees, and Resolve still answers Lists as before.
func TestTheListRuleIsOneInGoAndSQL(t *testing.T) {
	ctx := context.Background()
	world := listRuleCases(t)
	database, projects, private, personSees := world.database, world.projects, world.private, world.personSees
	for _, person := range []string{listRuleFull, listRuleRestricted, listRuleUnrecorded} {
		viewer, err := Resolve(ctx, database.Pool, cookie(person))
		if err != nil {
			t.Fatalf("Resolve %s's browser: %v", person, err)
		}
		if !slices.Equal(viewer.Sees, personSees[person]) {
			t.Errorf("%s sees %v, want %v: the person rule admits a limited member through a group as through a direct listing, and a public project only to a full member or a person its list names",
				person, viewer.Sees, personSees[person])
		}
	}
	compared := 0
	for _, c := range world.callers {
		viewer, err := Resolve(ctx, database.Pool, c.actor)
		if err != nil {
			t.Fatalf("%s: Resolve: %v", c.name, err)
		}
		if viewer.Open == c.restricted {
			t.Errorf("%s: Resolve answers open %t, want %t: a viewer is open when it is not a limited member's", c.name, viewer.Open, !c.restricted)
		}
		cred := Credential{Listed: c.listed, Person: c.person != "", Browser: c.browser, PersonSees: personSees[c.person]}
		for _, project := range projects {
			compared++
			goForm, sqlForm := cred.Sees(project, private[project]), slices.Contains(viewer.Sees, project)
			if goForm != sqlForm {
				t.Errorf("%s, %s (private %t): Credential.Sees = %t, VisibleProjectsSQL = %t", c.name, project, private[project], goForm, sqlForm)
			}
			if w := world.sees(c, project); goForm != w || sqlForm != w {
				t.Errorf("%s, %s (private %t): Go %t, SQL %t, the rule says %t", c.name, project, private[project], goForm, sqlForm, w)
			}
		}
		if c.restricted && slices.Contains(viewer.Sees, "PUBUNSEEN") {
			t.Errorf("%s sees PUBUNSEEN, a public project whose access list does not name the limited member: an open viewer's public arm must not pass a limited member's credential", c.name)
		}
	}
	if wantCompared := (3 + 7*len(world.lists)) * len(projects); compared != wantCompared {
		t.Fatalf("compared %d answers, want %d: not every combination was read", compared, wantCompared)
	}

	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public'`); err != nil {
		t.Fatalf("make every project public: %v", err)
	}
	// With no private project a person sees what it saw and each public project a full member
	// sees; no list decides anything.
	publicSees := map[string][]string{
		listRuleFull:       projects,
		listRuleRestricted: {"PRIVGROUP", "PRIVSEEN", "PUBSEEN"},
		newbie:             projects,
		listRuleUnrecorded: projects,
		"":                 projects,
	}
	for _, c := range world.callers {
		viewer, err := Resolve(ctx, database.Pool, c.actor)
		if err != nil {
			t.Fatalf("with no private project, %s: Resolve: %v", c.name, err)
		}
		if !slices.Equal(viewer.Sees, publicSees[c.person]) {
			t.Errorf("with no private project, %s sees %v, want what its person sees, %v: no list decides anything (R9)", c.name, viewer.Sees, publicSees[c.person])
		}
		cred := Credential{Listed: c.listed, Person: c.person != "", Browser: c.browser, PersonSees: publicSees[c.person]}
		for _, project := range projects {
			if got, w := cred.Sees(project, false), slices.Contains(publicSees[c.person], project); got != w {
				t.Errorf("with no private project, %s, %s: Credential.Sees = %t, want %t", c.name, project, got, w)
			}
		}
		// Lists: every credential's list but a broker token's, which is answered only while some
		// project is private or its person is a limited member, as before projects could be
		// private (R9).
		var wantLists []string
		if !c.browser && len(c.listed) > 0 && (!c.broker || c.restricted) {
			wantLists = c.listed
		}
		if !slices.Equal(viewer.Lists, wantLists) {
			t.Errorf("with no private project, %s resolves Lists %v, want %v", c.name, viewer.Lists, wantLists)
		}
	}
}

// matrixClass is how TestTheRowPoliciesReadExactlyTheProjectsResolveGives reads one row-security
// class whose rule names a project: the one table of the class it reads, the expression that names
// the project of each row matrixSeed writes there, and the condition that picks those rows out of
// the rows the seed's triggers write beside them.
type matrixClass struct{ table, project, where string }

// matrixClasses is each class of store.RowSecurityClasses whose rule names a project, directly or
// through the row another class's rule judges, with the table the matrix reads of it.
var matrixClasses = map[store.RowSecurityClass]matrixClass{
	store.RowSecurityProject:             {"issues", "project_key", "number = 1"},
	store.RowSecurityProjectCounters:     {"search_coverage_project_counts", "project_key", "model = 'matrix'"},
	store.RowSecurityIssue:               {"issue_external_links", "url", "kind = 'matrix'"},
	store.RowSecurityTwoIssues:           {"issue_links", "split_part(issue_key, '-', 1)", "true"},
	store.RowSecurityIssueOrDocument:     {"comments", "body", "true"},
	store.RowSecurityDocuments:           {"artifacts", "project_key", "slug = 'matrix'"},
	store.RowSecurityThroughDocument:     {"artifact_versions", "markdown", "true"},
	store.RowSecurityThroughComment:      {"comment_mentions", "target", "true"},
	store.RowSecurityThroughAsk:          {"ask_followers", "session_id", "true"},
	store.RowSecurityMessages:            {"messages", "body", "issue_key is not null"},
	store.RowSecurityThroughMessage:      {"message_deliveries", "session_id", "true"},
	store.RowSecurityCommentOrMessage:    {"post_body_history", "body", "true"},
	store.RowSecurityEvents:              {"events", "project_key", "type = 'matrix.read'"},
	store.RowSecurityThroughEvent:        {"project_access_changes", "principal", "true"},
	store.RowSecurityGraphNodes:          {"graph_nodes", "project_key", "kind = 'issue' and id like '%-1'"},
	store.RowSecurityGraphTuples:         {"graph_tuples", "split_part(from_id, '-', 1)", "kind = 'matrix'"},
	store.RowSecurityReferences:          {"refs", "split_part(to_id, '-', 1)", "to_kind = 'issue'"},
	store.RowSecurityWorkflow:            {"workflow_nodes", "id", "supertag = 'matrix'"},
	store.RowSecurityPriorities:          {"priority_tuples", "to_id", "kind = 'matrix'"},
	store.RowSecurityGoingRequests:       {"going_events", "name", "true"},
	store.RowSecurityCheckResults:        {"check_result_retractions", "reason", "true"},
	store.RowSecurityEmbeddings:          {"embeddings", "project_key", "id like 'matrix#%'"},
	store.RowSecurityBroadcasts:          {"broadcasts", "body", "true"},
	store.RowSecuritySessions:            {"session_projects", "project_key", "session_id like 'ses_matrix_%'"},
	store.RowSecurityRepositories:        {"delivery_runs", "url", "true"},
	store.RowSecuritySearchRecords:       {"search_records", "words", "true"},
	store.RowSecurityThroughSearchRecord: {"search_opened_hits", "item_id", "true"},
}

// matrixClassesNamingNoProject is each class of store.RowSecurityClasses whose rule names no
// project, with the reason.
var matrixClassesNamingNoProject = map[store.RowSecurityClass]string{
	store.RowSecurityListenerAnswer: "the listener's answer passes every open viewer whole, and the rule functions read it as the owner",
	store.RowSecurityFastPath:       "the fast path alone: an open viewer reads every row while no project is private, and any other viewer reads none",
	store.RowSecurityNoPrivilege:    "dispatch_app holds no privilege on it, so no request reads it",
	store.RowSecurityNone:           "no policy: machinery or identity, no content of a project",
}

// matrixSeed writes one row of project {K} ({k} in lower case) in the table of each class of
// matrixClasses, each with the rest of its class's rule met, so that only the project decides
// whether a viewer reads it: the issues {K}-1 and {K}-2, the rows of an issue on {K}-1, a
// document of the project, the link and the graph tuple from {K}-1 to {K}-2, both of whose nodes
// are written, a reference from a comment of {K}-1 to {K}-2, a priority tuple from {K}-1 to a
// value, which is no end, a check result of {K}-1, a session whose one project is {K}, a broadcast
// whose one copy goes to that session, written by the limited member, the one person whose viewers
// are not open, so every viewer meets the clause's open-or-sender arm, a run of the project's
// default repository, and a search record whose filters name {K} alone, made by a service's broker
// token, which matches every viewer (dispatch_search_record_made_by_viewer).
// search_coverage_project_counts also holds a row of no project (an empty key), which, while a
// project is private, only an open viewer who sees every project reads (migration
// 20261203162743_coverage_counts_of_no_project).
const matrixSeed = `
	update projects set default_repo = 'matrix/{k}' where key = '{K}';
	insert into issues (key, project_key, number, title, created_by, rank) values
		('{K}-1', '{K}', 1, 'One', '{"kind":"user","id":"olga@example.com"}', 'U'),
		('{K}-2', '{K}', 2, 'Two', '{"kind":"user","id":"olga@example.com"}', 'V');
	insert into search_coverage_project_counts (project_key, kind, model, matched, dead, items) values ('{K}', 'issue', 'matrix', true, false, 1);
	insert into issue_external_links (issue_key, url, kind) values ('{K}-1', '{K}', 'matrix');
	insert into issue_links (issue_key, kind, target_key) values ('{K}-1', 'blocked_by', '{K}-2');
	insert into comments (id, issue_key, author, body) values (md5('comment:{K}')::uuid, '{K}-1', '{"kind":"user","id":"olga@example.com"}', '{K}');
	insert into artifacts (id, project_key, slug, name, kind, created_by)
		values (md5('artifact:{K}')::uuid, '{K}', 'matrix', 'matrix.md', 'doc', '{"kind":"user","id":"olga@example.com"}');
	insert into artifact_versions (artifact_id, number, markdown) values (md5('artifact:{K}')::uuid, 1, '{K}');
	insert into comment_mentions (comment_id, target, delivery) values (md5('comment:{K}')::uuid, '{K}', 'btw');
	insert into asks (id, issue_key, author, question) values (md5('ask:{K}')::uuid, '{K}-1', '{"kind":"user","id":"olga@example.com"}', 'Which?');
	insert into ask_followers (ask_id, session_id) values (md5('ask:{K}')::uuid, '{K}');
	insert into messages (id, issue_key, author, body) values (md5('message:{K}')::uuid, '{K}-1', '{"kind":"user","id":"olga@example.com"}', '{K}');
	insert into message_deliveries (message_id, attempt, delivery, session_id, state) values (md5('message:{K}')::uuid, 1, 'btw', '{K}', 'pending');
	insert into post_body_history (comment_id, body, edited_by) values (md5('comment:{K}')::uuid, '{K}', '{"kind":"user","id":"olga@example.com"}');
	with event as (
		insert into events (project_key, seq, type, actor, payload, notify)
		values ('{K}', 1, 'matrix.read', '{"kind":"user","id":"olga@example.com"}', '{}', false) returning id)
	insert into project_access_changes (event_id, principal) select id, '{K}' from event;
	insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key) values
		('issue', '{K}-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, '{K}'),
		('issue', '{K}-2', 'issue', 'project', 'live', now(), '{"kind":"user","id":"olga@example.com"}', 0, '{K}')
		on conflict do nothing;
	insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', '{K}-1', 'matrix', 'issue', '{K}-2', now(), '{"kind":"user","id":"olga@example.com"}', 0);
	insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', md5('comment:{K}')::uuid::text, 'issue', '{K}-2');
	insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('step', '{K}', 'matrix', 'project', 'live', '{"issue":"{K}-1"}', now(), '{"kind":"user","id":"olga@example.com"}', 0);
	insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', '{K}-1', 'matrix', 'value', '{K}', now(), '{"kind":"user","id":"olga@example.com"}', 0);
	insert into going_requests (id, author, project, words, ends_at)
		values (md5('going:{K}')::uuid, '{"kind":"user","id":"olga@example.com"}', '{K}', 'matrix', now() + interval '1 hour');
	insert into going_events (request_id, sequence, name, data) values (md5('going:{K}')::uuid, 1, '{K}', '{}');
	insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values (md5('check:{K}')::uuid, '{K}-1', '{K}-1', md5('artifact:{K}')::uuid, 'matrix', 1, 'matrix', '', repeat('a', 40), 'fail', '{"kind":"user","id":"olga@example.com"}');
	insert into check_result_retractions (result_id, reason, actor) values (md5('check:{K}')::uuid, '{K}', '{"kind":"user","id":"olga@example.com"}');
	insert into embeddings (kind, id, text_snapshot, content_hash, project_key) values ('ask_part', 'matrix#{K}', '{K}', '{K}', '{K}');
	insert into session_projects (session_id, project_key) values ('ses_matrix_{k}', '{K}');
	insert into broadcasts (id, author, body, delivery) values (md5('broadcast:{K}')::uuid, '{"kind":"user","id":"restricted@other.example"}', '{K}', 'btw');
	insert into messages (author, body, target, broadcast_id)
		values ('{"kind":"user","id":"restricted@other.example"}', 'copy', 'session:ses_matrix_{k}', md5('broadcast:{K}')::uuid);
	insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url)
		values ('matrix/{k}', 1, 'pr_checks', repeat('a', 40), now(), now(), '{K}');
	insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only,
			page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values (md5('search:{K}')::uuid, now(), '/api/v1/search', 'broker-token', 'service:matrix', 'matrix', '{K}', false, '{"projects":["{K}"]}', false,
			10, 0, false, 'matrix', '{}', '{}', '[]', 0, 'ok', 'matrix');
	insert into search_opened_hits (search_id, rank, kind, item_id) values (md5('search:{K}')::uuid, 1, 'issue', '{K}');
`

// TestTheRowPoliciesReadExactlyTheProjectsResolveGives: for every caller of listRuleCases,
// the projects whose rows it reads as dispatch_app, on the request pool under the viewer
// ResolveCaller answers it (store.WithViewer), in one table of each row-security class whose rule
// names a project, are the projects Resolve gives it - Sees, and each public project where the
// viewer is open, the policies' project rule (dispatch_sees_project) - and the projects the formula
// gives it (listRuleWorld.sees). The row of no project of the search coverage counts adds the
// empty key to both for an open viewer who reads every project of the world, since the world holds
// a private project, and the formula reads a caller as open when its person is no limited
// member. The test reads the classes off store.RowSecurityClasses and fails for a class it neither
// reads a table of nor says why its rule names no project.
func TestTheRowPoliciesReadExactlyTheProjectsResolveGives(t *testing.T) {
	ctx := context.Background()
	inventory := map[store.RowSecurityClass]bool{}
	for _, entry := range store.RowSecurityClasses {
		inventory[entry.Class] = true
	}
	for class := range inventory {
		_, read := matrixClasses[class]
		_, none := matrixClassesNamingNoProject[class]
		if !read && !none {
			t.Errorf("class %s: give the matrix one table of it (matrixClasses) or the reason its rule names no project (matrixClassesNamingNoProject)", class)
		}
		if read && none {
			t.Errorf("class %s is both in matrixClasses and in matrixClassesNamingNoProject", class)
		}
	}
	for class, read := range matrixClasses {
		if entry, ok := store.RowSecurityClasses[read.table]; !ok || entry.Class != class {
			t.Errorf("class %s: the matrix reads %s, which store.RowSecurityClasses classes %q", class, read.table, entry.Class)
		}
	}
	for class := range matrixClassesNamingNoProject {
		if !inventory[class] {
			t.Errorf("class %s names no project, and no table of store.RowSecurityClasses is in it", class)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	world := listRuleCases(t)
	seed := []string{`insert into session_projects_filled default values;
		insert into search_coverage_project_counts (project_key, kind, model, matched, dead, items) values ('', 'issue', 'matrix', true, false, 1);`}
	for _, project := range world.projects {
		seed = append(seed, strings.NewReplacer("{K}", project, "{k}", strings.ToLower(project)).Replace(matrixSeed))
	}
	if _, err := world.database.Pool.Exec(ctx, strings.Join(seed, "\n")); err != nil {
		t.Fatalf("seed a row of each project in each class's table: %v", err)
	}
	classes := slices.Sorted(maps.Keys(matrixClasses))
	selects := make([]string, 0, len(classes))
	for _, class := range classes {
		read := matrixClasses[class]
		selects = append(selects, fmt.Sprintf(`select '%s', (%s)::text from public.%s where %s`, class, read.project, read.table, read.where))
	}
	union := strings.Join(selects, "\nunion all ")
	read := func(q Querier, ctx context.Context, who string) map[store.RowSecurityClass][]string {
		t.Helper()
		rows, err := q.Query(ctx, union)
		if err != nil {
			t.Fatalf("%s: read the seeded rows: %v", who, err)
		}
		defer rows.Close()
		read := map[store.RowSecurityClass][]string{}
		for rows.Next() {
			var class store.RowSecurityClass
			var project string
			if err := rows.Scan(&class, &project); err != nil {
				t.Fatalf("%s: scan a seeded row: %v", who, err)
			}
			read[class] = append(read[class], project)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: read the seeded rows: %v", who, err)
		}
		for class := range read {
			slices.Sort(read[class])
			read[class] = slices.Compact(read[class])
		}
		return read
	}
	// projectsOf is the projects a viewer is answered for class, with '' for the counters' row of
	// no project where the viewer is open and reads every project of the world: the world holds a
	// private project, and while one is, that row is a reader's who sees every project alone
	// (dispatch_viewer_sees_every_project).
	projectsOf := func(class store.RowSecurityClass, projects []string, open bool) []string {
		if class == store.RowSecurityProjectCounters && open && len(projects) == len(world.projects) {
			projects = append([]string{""}, projects...)
		}
		return projects
	}
	// The owner reads every seeded row, or a viewer's not reading one proves nothing.
	owned := read(world.database.Pool, ctx, "the owner")
	for _, class := range classes {
		if want := projectsOf(class, world.projects, true); !slices.Equal(owned[class], want) {
			t.Errorf("class %s (%s): the owner reads the rows of %q, want %q", class, matrixClasses[class].table, owned[class], want)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	requests := storetest.Request(t, world.database)
	for _, c := range world.callers {
		viewer, err := ResolveCaller(ctx, world.database.Pool, c.actor)
		if err != nil {
			t.Fatalf("%s: ResolveCaller: %v", c.name, err)
		}
		var resolved, formula []string
		for _, project := range world.projects {
			if slices.Contains(viewer.Sees, project) || (viewer.Open && !world.private[project]) {
				resolved = append(resolved, project)
			}
			if world.sees(c, project) {
				formula = append(formula, project)
			}
		}
		viewed := store.WithViewer(ctx, viewer)
		tx, err := requests.Pool.Begin(viewed)
		if err != nil {
			t.Fatalf("%s: begin on the request pool: %v", c.name, err)
		}
		// A failure below ends the test with the transaction open: the deferred roll back gives its
		// connection back, so the request pool's cleanup does not wait on it. After the roll back
		// at the end of the case it does nothing.
		defer tx.Rollback(viewed)
		var user string
		if err := tx.QueryRow(viewed, `select current_user::text`).Scan(&user); err != nil {
			t.Fatalf("%s: read current_user: %v", c.name, err)
		}
		if user != store.RequestRole {
			t.Fatalf("%s: the request pool's transaction runs as %s, want %s", c.name, user, store.RequestRole)
		}
		got := read(tx, viewed, c.name)
		if err := tx.Rollback(viewed); err != nil {
			t.Fatalf("%s: roll back: %v", c.name, err)
		}
		for _, class := range classes {
			table := matrixClasses[class].table
			if want := projectsOf(class, resolved, viewer.Open); !slices.Equal(got[class], want) {
				t.Errorf("%s, class %s (%s): reads the rows of %q, Resolve gives %q (sees %v, open %t)", c.name, class, table, got[class], want, viewer.Sees, viewer.Open)
			}
			if want := projectsOf(class, formula, !c.restricted); !slices.Equal(got[class], want) {
				t.Errorf("%s, class %s (%s): reads the rows of %q, the formula gives %q", c.name, class, table, got[class], want)
			}
		}
	}
	t.Logf("%d cases, %d classes (one table each), %d answers of a project compared", len(world.callers), len(classes), len(world.callers)*len(classes)*len(world.projects))
}

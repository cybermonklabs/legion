package access

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The people TestThePersonRuleReadsAPersonNoPeopleRowHoldsAsAFullMember adds to listRuleCases': a
// full member and a limited member, each with a people row and on no access list, so the public
// arm alone admits the full member to a reader, and no arm admits the limited member.
const (
	personRuleFullUnlisted    = "full-unlisted@example.com"
	personRuleLimitedUnlisted = "limited-unlisted@other.example"
)

// TestThePersonRuleReadsAPersonNoPeopleRowHoldsAsAFullMember (INFRA-7328): a person no people row
// holds is a full member in the person rule too, as VisibleProjectsSQL reads such a person for
// every credential, so their node reaches every reader a full member's node on no access list
// reaches. The rule's two forms are held to it: graph_nodes' policy, which judges a person's node
// by dispatch_node_visible, read as dispatch_app on the request pool under the viewer
// ResolveCaller answers (store.WithViewer), and PersonClause, which a read binds in Go, over the
// same viewer.
//
// The callers are listRuleCases', and the nodes are those of its people - full@, restricted@,
// unrecorded@ and newbie@, the last two with no people row - and of the two people of no access
// list above. What each person sees is listRuleCases' personSees, with full-unlisted@ seeing the
// public projects and limited-unlisted@ none, and a reader reads a node where it is open (its
// person is no limited member), where the node is its own person's, or where it sees a project the
// node's person sees (listRuleWorld.sees). So every limited member's reader, each of which sees
// PUBSEEN, reads the nodes of unrecorded@ and newbie@ as it reads full-unlisted@'s, and never
// limited-unlisted@'s.
func TestThePersonRuleReadsAPersonNoPeopleRowHoldsAsAFullMember(t *testing.T) {
	ctx := context.Background()
	world := listRuleCases(t)
	if _, err := world.database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values
			('full-unlisted@example.com', 'full'), ('limited-unlisted@other.example', 'restricted');
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
			select 'person', login, 'person', 'project', 'live', now(), '{}'::jsonb, 0, null
			from unnest(array['full@example.com', 'restricted@other.example', 'unrecorded@example.com', 'newbie@example.com',
				'full-unlisted@example.com', 'limited-unlisted@other.example']) as login;
	`); err != nil {
		t.Fatalf("seed the people of no access list and every person's node: %v", err)
	}
	personSees := maps.Clone(world.personSees)
	personSees[personRuleFullUnlisted] = []string{"PUBSEEN", "PUBUNSEEN"}
	personSees[personRuleLimitedUnlisted] = nil
	people := slices.Sorted(maps.Keys(personSees))

	const nodes = `select id from graph_nodes where kind = 'person' order by id collate "C"`
	read := func(q Querier, ctx context.Context, who, statement string, args ...any) []string {
		t.Helper()
		rows, err := q.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("%s: read the person nodes: %v", who, err)
		}
		defer rows.Close()
		var read []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("%s: scan a person node: %v", who, err)
			}
			read = append(read, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("%s: read the person nodes: %v", who, err)
		}
		return read
	}
	// The owner reads every node, or a reader's not reading one proves nothing.
	if owned := read(world.database.Pool, ctx, "the owner", nodes); !slices.Equal(owned, people) {
		t.Fatalf("the owner reads the person nodes %q, want %q", owned, people)
	}

	requests := storetest.Request(t, world.database)
	limitedReadersOfTheFullMember := 0
	for _, c := range world.callers {
		var want []string
		for _, person := range people {
			if !c.restricted || person == c.person || slices.ContainsFunc(personSees[person], func(project string) bool { return world.sees(c, project) }) {
				want = append(want, person)
			}
		}
		if c.restricted && slices.Contains(want, personRuleFullUnlisted) {
			limitedReadersOfTheFullMember++
		}
		viewer, err := ResolveCaller(ctx, world.database.Pool, c.actor)
		if err != nil {
			t.Fatalf("%s: ResolveCaller: %v", c.name, err)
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
		policy := read(tx, viewed, c.name, nodes)
		if err := tx.Rollback(viewed); err != nil {
			t.Fatalf("%s: roll back: %v", c.name, err)
		}
		if !slices.Equal(policy, want) {
			t.Errorf("%s: graph_nodes' policy (dispatch_node_visible) passes the person nodes %q, the rule gives %q (sees %v, open %t)", c.name, policy, want, viewer.Sees, viewer.Open)
		}

		clause := read(world.database.Pool, ctx, c.name, `select n.id from graph_nodes n where n.kind = 'person' and `+
			PersonClause("n.id", "$1")+` order by n.id collate "C"`, viewerArg(t, viewer))
		if !slices.Equal(clause, want) {
			t.Errorf("%s: PersonClause passes the person nodes %q, the rule gives %q (sees %v, open %t)", c.name, clause, want, viewer.Sees, viewer.Open)
		}
	}
	if limitedReadersOfTheFullMember == 0 {
		t.Fatalf("no limited member's reader sees a project %s sees, so no reader tells a person no people row holds from a limited member", personRuleFullUnlisted)
	}
	t.Logf("%d readers, %d person nodes, %d of the readers a limited member's that reads %s", len(world.callers), len(people), limitedReadersOfTheFullMember, personRuleFullUnlisted)
}

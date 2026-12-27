package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner: a carried post to a role that no
// session owns, whose node the census's comment pass stated between alice and the role, takes S as
// its owner when release 1 first writes S onto an attempt of it, and its node holds alice and
// session:S as soon as that write commits, with no census pass after it: once when release 1's
// relay sends the post's pending attempt to the role, which the listener resolves to S, and once
// when S, the role's holder, answers the attempt the listener kept for the role. A move that only
// records the owner change for the census leaves the node between alice and the role.
func TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	alice, role, owner := graphstore.PartyPerson("alice"), "role:"+directRole, graphstore.PartySession(directSession)
	for _, row := range []struct {
		name  string
		write func(t *testing.T) string
		names func(t *testing.T, post string)
	}{
		{"the relay sends the role's attempt to S", func(t *testing.T) string {
			return rig.heldRolePost(t, directText("A base message to the role the relay sends"))
		}, func(t *testing.T, post string) {
			seedExec(t, rig.database, "end the back-off of the role post's intent",
				`update delivery_intents set next_attempt_at = null where post_id = $1::uuid and state = 'pending'`, post)
			wakeTheRelay(t, rig.database)
			awaitIntentsSettled(t, rig.database, post)
		}},
		{"S, the role's holder, answers the kept attempt", func(t *testing.T) string {
			return rig.ownerlessRolePost(t, directText("A base message to the role the listener kept"))
		}, func(t *testing.T, post string) {
			response := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/reply",
				map[string]any{"actor": sessionActorOf(directSession), "attempt": 1, "body": directText("S answers the kept role post")})
			if response.Code != http.StatusCreated {
				t.Fatalf("S's answer to the kept attempt: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := row.write(t)
			if _, err := graphcensus.WriteOwedObjectNodes(context.Background(), rig.database, 0); err != nil {
				t.Fatalf("the census's object pass: %v", err)
			}
			rig.requireNodeParties(t, post, "the census's node of the post no session owns", alice, role)
			row.names(t, post)
			var session *string
			if err := rig.database.Pool.QueryRow(context.Background(),
				`select direct_session_id from comments where id = $1::uuid`, post).Scan(&session); err != nil {
				t.Fatalf("read the owner of %s: %v", post, err)
			}
			if session == nil || *session != directSession {
				t.Fatalf("the role post's owner is %v, want %s", session, directSession)
			}
			rig.requireNodeParties(t, post, "the node once release 1 named the owner, with no census pass since", alice, owner)
		})
	}
}

// heldRolePost writes, as a base process writes it, alice's message of body to directRole with no
// issue, its attempt 1 pending with no session, and its delivery intent in an hour's back-off, so
// no relay sends it before the test ends the back-off; the bridge makes it a comment marked
// carried_role that no session owns. It answers the post's id.
func (rig *directPostRig) heldRolePost(t *testing.T, body string) string {
	t.Helper()
	var id string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
		body, "role:"+directRole).Scan(&id); err != nil {
		t.Fatalf("write a base message to role %s: %v", directRole, err)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		with attempt as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			values ($1, 1, 'steer', '', 'pending', '{"kind":"user","id":"alice"}')
		)
		insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, dedupe_id, next_attempt_at)
		values ('message', $1, 'role:' || $2, 1, 'agent:' || $2, $2, 'direct', 'steer', $1::text || ':steer', now() + interval '1 hour')`,
		id, directRole); err != nil {
		t.Fatalf("write the attempt of %s with its intent held: %v", id, err)
	}
	return id
}

// requireNodeParties fails t unless the graph node of comment post holds exactly parties.
func (rig *directPostRig) requireNodeParties(t *testing.T, post, when string, parties ...string) {
	t.Helper()
	var got []string
	err := rig.database.Pool.QueryRow(context.Background(),
		`select coalesce(parties, '{}') from graph_nodes where kind = $1 and id = $2`, graphstore.KindComment, post).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("%s: comment %s has no node", when, post)
	}
	if err != nil {
		t.Fatalf("%s: read the node of %s: %v", when, post, err)
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(parties))
	if !slices.Equal(got, want) {
		t.Errorf("%s: the node of %s holds parties %q, want %q", when, post, got, want)
	}
}

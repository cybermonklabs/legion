package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/access/buckettest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/privatebucket"
)

// removalRow is a people row as TestAnAdminRemovesARegistration reads it: its kind, and its
// signed_in_at and registered_at as Postgres writes them, nil where null.
type removalRow struct {
	Kind       model.MemberKind
	SignedIn   *string
	Registered *string
}

// removalState is what a refused removal leaves as it found it: the person's row, nil where no row
// holds the email, and the bucket's limited-members entry with its revision.
type removalState struct {
	Row      *removalRow
	Entry    string
	Revision uint64
}

func (s removalState) String() string {
	row := "no row"
	if s.Row != nil {
		never := func(at *string) string {
			if at == nil {
				return "never"
			}
			return *at
		}
		row = fmt.Sprintf("kind %s, signed in %s, registered %s", s.Row.Kind, never(s.Row.SignedIn), never(s.Row.Registered))
	}
	return fmt.Sprintf("%s; limited-members %s at revision %d", row, cmp.Or(s.Entry, "absent"), s.Revision)
}

// TestAnAdminRemovesARegistration drives DELETE /api/v2/members/{email}, an administrator's removal
// of their registration of a person, on a server that writes the bucket envoy_private_projects on
// a hub of its own and whose sign-in admits by a domain: an address of @example.com is the
// Workspace's, and a sign-in with no registration gives it the full kind, while any other address
// is outside the Workspace and gets the limited kind (Deps.RegistrationKind).
//
// Only an administrator removes a registration, with a credential that holds the scopes the PUT of
// the same path needs. Afterwards nothing but an access list invites the person to sign in from
// outside the Workspace (access.Invited), and their kind is the one a sign-in gives with no
// registration: limited outside the Workspace, full in it, and full for every address on a server
// whose sign-in admits by no domain. A row no sign-in stamped goes; a signed-in person's row stays,
// with what they wrote. An email with no registration answers 404 MEMBER_NOT_REGISTERED, and a
// removal that would leave a person who is no full member owning a project or an access group 409
// MEMBER_OWNS; each refusal leaves the row, its registration and the bucket's limited-members entry
// as they were. A removal that changes who is limited rewrites limited-members.
func TestAnAdminRemovesARegistration(t *testing.T) {
	t.Parallel()
	const (
		admin     = "admin@example.com"
		colleague = "colleague@example.com" // a full member of the Workspace, and no administrator
		members   = "/api/v2/members"
	)
	writer, _ := buckettest.StartHub(t)
	handler, database, _ := newTestServer(t, testServerOptions{
		admins: []string{admin},
		registrationKind: func(email string) model.MemberKind {
			if strings.HasSuffix(email, "@example.com") {
				return model.MemberFull
			}
			return model.MemberRestricted
		},
		privateBucket: func(system *store.Store) *access.Bucket {
			return access.NewBucket(func(context.Context) (access.BusClient, error) { return writer, nil }, 1, system.Pool)
		},
	})
	seedPeople(t, database, admin, colleague)

	call := func(t *testing.T, handler http.Handler, method, path string, body any, login string, status int, code string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, method, path, body, login)
		if got, _ := answerCode(response); response.Code != status || got != code {
			t.Fatalf("%s %s as %s answered %d %s, want %d %s", method, path, login, response.Code, response.Body, status, code)
		}
		return response
	}
	register := func(t *testing.T, handler http.Handler, email, kind string) {
		t.Helper()
		call(t, handler, http.MethodPut, members+"/"+email, memberInput{MemberKind: kind}, admin, http.StatusOK, "")
	}
	remove := func(t *testing.T, handler http.Handler, email string) {
		t.Helper()
		if removed := call(t, handler, http.MethodDelete, members+"/"+email, nil, admin, http.StatusNoContent, ""); removed.Body.Len() != 0 {
			t.Fatalf("DELETE %s/%s answered 204 with the body %s, want none", members, email, removed.Body)
		}
	}
	listed := func(t *testing.T, handler http.Handler) map[string]model.Member {
		t.Helper()
		answered := decodeBody[page[model.Member]](t, call(t, handler, http.MethodGet, members, nil, admin, http.StatusOK, ""))
		if answered.Total > len(answered.Items) {
			t.Fatalf("GET %s answered %d of %d members on its first page; the test reads one page", members, len(answered.Items), answered.Total)
		}
		byEmail := make(map[string]model.Member, len(answered.Items))
		for _, member := range answered.Items {
			byEmail[member.Email] = member
		}
		return byEmail
	}
	requireMember := func(t *testing.T, handler http.Handler, email, kind string) {
		t.Helper()
		want := model.Member{Email: email, MemberKind: kind, SignedIn: true}
		if got, held := listed(t, handler)[email]; !held || got != want {
			t.Fatalf("GET %s lists %+v (%t), want %+v", members, got, held, want)
		}
	}
	requireInvited := func(t *testing.T, email string, want bool) {
		t.Helper()
		invited, err := access.Invited(t.Context(), database.Pool, email)
		if err != nil {
			t.Fatal(err)
		}
		if invited != want {
			t.Fatalf("access.Invited(%s) = %t, want %t", email, invited, want)
		}
	}
	createProject := func(t *testing.T, key string) {
		t.Helper()
		call(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key, "default_assignee": colleague}, colleague, http.StatusCreated, "")
	}
	// limitedMembers is the bucket's limited-members entry as the hub holds it, with its bytes and
	// its revision: the zero LimitedMembers at revision 0 while the hub holds no bucket or no key.
	limitedMembers := func(t *testing.T) (privatebucket.LimitedMembers, []byte, uint64) {
		t.Helper()
		kv, err := writer.JS().KeyValue(privatebucket.Bucket)
		if errors.Is(err, natsgo.ErrBucketNotFound) {
			return privatebucket.LimitedMembers{}, nil, 0
		}
		if err != nil {
			t.Fatalf("open the bucket %s: %v", privatebucket.Bucket, err)
		}
		entry, err := kv.Get(privatebucket.LimitedMembersKey)
		if errors.Is(err, natsgo.ErrKeyNotFound) {
			return privatebucket.LimitedMembers{}, nil, 0
		}
		if err != nil {
			t.Fatalf("read the key %s: %v", privatebucket.LimitedMembersKey, err)
		}
		value, err := privatebucket.Decode(privatebucket.LimitedMembersKey, entry.Value())
		limited, ok := value.(privatebucket.LimitedMembers)
		if err != nil || !ok {
			t.Fatalf("the key %s holds %s, no limited-members record: %v", privatebucket.LimitedMembersKey, entry.Value(), err)
		}
		return limited, entry.Value(), entry.Revision()
	}
	limitedProjects := func(t *testing.T, email string) ([]string, bool) {
		t.Helper()
		entry, _, _ := limitedMembers(t)
		return entry.Projects(email)
	}
	read := func(t *testing.T, email string) removalState {
		t.Helper()
		var state removalState
		var row removalRow
		err := database.Pool.QueryRow(t.Context(), `select member_kind, signed_in_at::text, registered_at::text from people where email = $1`, email).
			Scan(&row.Kind, &row.SignedIn, &row.Registered)
		switch {
		case err == nil:
			state.Row = &row
		case !errors.Is(err, pgx.ErrNoRows):
			t.Fatalf("read the people row of %s: %v", email, err)
		}
		_, entry, revision := limitedMembers(t)
		state.Entry, state.Revision = string(entry), revision
		return state
	}
	unchanged := func(t *testing.T, what, email string, before removalState) {
		t.Helper()
		if after := read(t, email); after.String() != before.String() {
			t.Fatalf("%s changed %s from %s to %s, want it as it was", what, email, before, after)
		}
	}

	t.Run("removes_the_registration", func(t *testing.T) {
		const email = "registered@outside.example"
		seedPeople(t, database, email)
		register(t, handler, email, "full")
		requireInvited(t, email, true)
		remove(t, handler, email)
		if after := read(t, email); after.Row == nil || after.Row.Registered != nil {
			t.Fatalf("after the removal %s reads %s, want the row kept with no registration", email, after)
		}
		// A sign-in from outside the Workspace by that registration alone is refused now.
		requireInvited(t, email, false)
	})

	t.Run("not_an_admin", func(t *testing.T) {
		const email = "pending-a@outside.example"
		register(t, handler, email, "limited")
		before := read(t, email)
		call(t, handler, http.MethodDelete, members+"/"+email, nil, colleague, http.StatusForbidden, apicode.AdminRequired.Name())
		unchanged(t, "a removal by a member who is no administrator", email, before)
		requireInvited(t, email, true)
	})

	t.Run("without_a_scope", func(t *testing.T) {
		const email = "pending-b@outside.example"
		register(t, handler, email, "limited")
		before := read(t, email)
		// The administrator's own token holding the person scope and not approve, which the PUT of
		// the same path needs.
		personOnly := personalTokenOwnedBy(t, database, admin, model.ScopePerson)
		send := func(method, body string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(method, members+"/"+email, strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+personOnly)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			return response
		}
		put := send(http.MethodPut, `{"member_kind":"full"}`)
		putCode, _ := answerCode(put)
		if put.Code != http.StatusForbidden || putCode != apicode.OAuthScopeRequired.Name() ||
			put.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopeApprove) {
			t.Fatalf("PUT %s/%s on a token holding person alone answered %d %s (challenge %q), want 403 %s naming approve",
				members, email, put.Code, put.Body, put.Header().Get("WWW-Authenticate"), apicode.OAuthScopeRequired.Name())
		}
		removal := send(http.MethodDelete, "")
		if code, _ := answerCode(removal); removal.Code != put.Code || code != putCode ||
			removal.Header().Get("WWW-Authenticate") != put.Header().Get("WWW-Authenticate") {
			t.Fatalf("DELETE %s/%s on that token answered %d %s (challenge %q), want the PUT's scope refusal %d %s (challenge %q)",
				members, email, removal.Code, removal.Body, removal.Header().Get("WWW-Authenticate"), put.Code, putCode, put.Header().Get("WWW-Authenticate"))
		}
		unchanged(t, "a removal on a token without the approve scope", email, before)
	})

	t.Run("outside_person_still_listed_is_limited", func(t *testing.T) {
		const email = "listed@outside.example"
		seedPeople(t, database, email)
		register(t, handler, email, "full")
		createProject(t, "LISTED")
		call(t, handler, http.MethodPut, "/api/v1/projects/LISTED/access/people/"+email, nil, colleague, http.StatusOK, "")
		remove(t, handler, email)
		requireMember(t, handler, email, "limited")
		if after := read(t, email); after.Row == nil || after.Row.Registered != nil {
			t.Fatalf("after the removal %s reads %s, want no registration", email, after)
		}
		requireInvited(t, email, true)
	})

	t.Run("workspace_person_registered_limited_becomes_full", func(t *testing.T) {
		const email = "staff@example.com"
		seedPeople(t, database, email)
		register(t, handler, email, "limited")
		requireMember(t, handler, email, "limited")
		remove(t, handler, email)
		requireMember(t, handler, email, "full")
		if after := read(t, email); after.Row == nil || after.Row.Registered != nil {
			t.Fatalf("after the removal %s reads %s, want no registration", email, after)
		}
	})

	t.Run("no_domain_sign_in_leaves_full", func(t *testing.T) {
		// A server whose sign-in admits by no domain names no kind for a sign-in with no
		// registration (Deps.RegistrationKind nil), so every removal leaves the full kind.
		plain, plainDatabase, _ := newTestServer(t, testServerOptions{admins: []string{admin}})
		const email = "visitor@outside.example"
		seedPeople(t, plainDatabase, admin, email)
		register(t, plain, email, "limited")
		requireMember(t, plain, email, "limited")
		remove(t, plain, email)
		requireMember(t, plain, email, "full")
	})

	t.Run("unsigned_row_goes", func(t *testing.T) {
		const email = "invitee@outside.example"
		register(t, handler, email, "limited")
		if got, held := listed(t, handler)[email]; !held || got.SignedIn {
			t.Fatalf("GET %s lists %+v (%t) after the registration, want %s not signed in", members, got, held, email)
		}
		remove(t, handler, email)
		if got, held := listed(t, handler)[email]; held {
			t.Fatalf("GET %s still lists %+v after the removal of a registration no sign-in stamped", members, got)
		}
		if after := read(t, email); after.Row != nil {
			t.Fatalf("after the removal %s reads %s, want no row", email, after)
		}
		requireInvited(t, email, false)
	})

	t.Run("signed_in_row_stays", func(t *testing.T) {
		const email = "writer@example.com"
		seedPeople(t, database, email)
		register(t, handler, email, "full")
		issue := createInteractionIssue(t, handler, "STAY", "What a removed registration leaves", "The spec.\n")
		const said = "A comment written before the removal."
		written := decodeBody[model.Comment](t, call(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{"body": said}, email, http.StatusCreated, ""))
		before := read(t, email)
		remove(t, handler, email)
		requireMember(t, handler, email, "full")
		after := read(t, email)
		if after.Row == nil || before.Row == nil || after.Row.SignedIn == nil || before.Row.SignedIn == nil ||
			*after.Row.SignedIn != *before.Row.SignedIn || after.Row.Registered != nil {
			t.Fatalf("after the removal %s reads %s, want the row kept, signed in as before (%s), with no registration", email, after, before)
		}
		comment := decodeBody[model.Comment](t, call(t, handler, http.MethodGet, "/api/v2/comments/"+written.ID, nil, admin, http.StatusOK, ""))
		if comment.Body != said || comment.Author.Kind != "user" || comment.Author.ID != email {
			t.Fatalf("GET /api/v2/comments/%s after the removal reads %q by %+v, want %q by the user %s", written.ID, comment.Body, comment.Author, said, email)
		}
	})

	t.Run("no_registration", func(t *testing.T) {
		const nobody = "nobody@outside.example"
		before := read(t, nobody)
		call(t, handler, http.MethodDelete, members+"/"+nobody, nil, admin, http.StatusNotFound, apicode.MemberNotRegistered.Name())
		unchanged(t, "a removal of an email no row holds", nobody, before)

		// A row a sign-in made, which no administrator registered.
		const signedIn = "unregistered@outside.example"
		seedPeople(t, database, signedIn)
		before = read(t, signedIn)
		call(t, handler, http.MethodDelete, members+"/"+signedIn, nil, admin, http.StatusNotFound, apicode.MemberNotRegistered.Name())
		unchanged(t, "a removal of a row no administrator registered", signedIn, before)
	})

	ownershipRefused := func(t *testing.T, email string, projects, groups []string) {
		t.Helper()
		before := read(t, email)
		refused := call(t, handler, http.MethodDelete, members+"/"+email, nil, admin, http.StatusConflict, apicode.MemberOwns.Name())
		if body := decodeBody[memberOwnsBody](t, refused); !slices.Equal(body.Projects, projects) || !slices.Equal(body.Groups, groups) {
			t.Errorf("the refusal names projects %v and groups %v, want %v and %v", body.Projects, body.Groups, projects, groups)
		}
		unchanged(t, "a refused removal", email, before)
	}

	t.Run("owns_a_project", func(t *testing.T) {
		const email = "owner@outside.example"
		seedPeople(t, database, email)
		register(t, handler, email, "full")
		createProject(t, "OWNED")
		call(t, handler, http.MethodPatch, "/api/v1/projects/OWNED/access", map[string]string{"owner": email}, colleague, http.StatusOK, "")
		ownershipRefused(t, email, []string{"OWNED"}, []string{})
	})

	t.Run("owns_only_a_group", func(t *testing.T) {
		const email = "group-owner@outside.example"
		seedPeople(t, database, email)
		register(t, handler, email, "full")
		call(t, handler, http.MethodPut, "/api/v1/access-groups/outsiders", map[string]any{"members": []string{}}, email, http.StatusOK, "")
		ownershipRefused(t, email, []string{}, []string{"outsiders"})
	})

	t.Run("limited_members_entry_follows", func(t *testing.T) {
		// A signed-in person outside the Workspace, registered full, whom FOLLOW's list names: the
		// removal makes them limited, and the entry names them with the project they see.
		const listedFull = "follows@outside.example"
		seedPeople(t, database, listedFull)
		register(t, handler, listedFull, "full")
		createProject(t, "FOLLOW")
		call(t, handler, http.MethodPut, "/api/v1/projects/FOLLOW/access/people/"+listedFull, nil, colleague, http.StatusOK, "")
		if projects, named := limitedProjects(t, listedFull); named {
			t.Fatalf("limited-members names %s, a full member, with %v before the removal", listedFull, projects)
		}
		remove(t, handler, listedFull)
		if projects, named := limitedProjects(t, listedFull); !named || !slices.Equal(projects, []string{"FOLLOW"}) {
			t.Fatalf("after the removal limited-members names %s %t with %v, want them with [FOLLOW]", listedFull, named, projects)
		}

		// A registration of the limited kind no sign-in stamped: the entry names the person until
		// the removal deletes the row.
		const pending = "pending-c@outside.example"
		register(t, handler, pending, "limited")
		if _, named := limitedProjects(t, pending); !named {
			t.Fatalf("limited-members does not name %s, registered limited", pending)
		}
		remove(t, handler, pending)
		if projects, named := limitedProjects(t, pending); named {
			t.Fatalf("limited-members still names %s with %v after the removal deleted the row", pending, projects)
		}
	})
}

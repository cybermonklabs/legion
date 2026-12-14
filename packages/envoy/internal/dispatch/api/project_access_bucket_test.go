package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/privatebucket"
)

// accessBucketHubMaxPayload is the max payload of the access routes' bucket hub: small, so a
// project that lists a few hundred people has a value past it, and large enough for every request
// a write sends.
const accessBucketHubMaxPayload = 8192

// accessBucketLockSQL is the lock every write of the bucket takes (access's bucketLockSQL), which a
// row holds to stage two writes behind it.
const accessBucketLockSQL = `select pg_advisory_xact_lock(hashtext('dispatch-envoy-private-bucket'), 0)`

// startAccessBucketHub starts one nats-server with JetStream and connects two clients to it, as a
// Dispatch that connects with a service token does: writer, whose user holds every subject, and
// putDenied, whose user holds every subject but the bucket's keys ($KV.envoy_private_projects.>),
// so it opens and creates the bucket, and the hub refuses each key it puts.
func startAccessBucketHub(t *testing.T) (writer, putDenied *bus.Client) {
	t.Helper()
	hub := startAccessBucketHubFixture(t)
	return hub.connect(t, "writer"), hub.connect(t, "putdenied")
}

type accessBucketHubFixture struct {
	uri string
}

func startAccessBucketHubFixture(t *testing.T) accessBucketHubFixture {
	t.Helper()
	_, uri := testnats.StartConfig(t, fmt.Sprintf(`max_payload: %d
jetstream {}
authorization {
  users = [
    { user: writer, password: writer, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
    { user: putdenied, password: putdenied, permissions: { publish: { allow: [">"], deny: ["$KV.%s.>"] }, subscribe: { allow: [">"] } } }
  ]
}
`, accessBucketHubMaxPayload, privatebucket.Bucket), []string{"-js"}, false)
	return accessBucketHubFixture{uri: uri}
}

func (hub accessBucketHubFixture) connection(t testing.TB, user string) (string, []bus.ConnectOption) {
	t.Helper()
	target, err := url.Parse(hub.uri)
	if err != nil {
		t.Fatalf("parse the hub URL %q: %v", hub.uri, err)
	}
	target.User = url.UserPassword(user, user)
	return target.String(), []bus.ConnectOption{bus.WithName("dispatch-access-bucket-" + user), bus.WithEnvironment(testnats.SeedOnly(""))}
}

func (hub accessBucketHubFixture) connect(t testing.TB, user string) *bus.Client {
	t.Helper()
	target, options := hub.connection(t, user)
	client, err := bus.Connect([]string{target}, options...)
	if err != nil {
		t.Fatalf("connect %s: %v", user, err)
	}
	testcleanup.Add(t, client.Close)
	return client
}

// settlingPool is the system pool of the rows' bucket, on which the settle of each access write,
// and nothing else of the server, begins its transaction (access.WriteWithBucket): each begin runs
// settles first. A row whose write the hub refuses puts the writer back there, so the settle of a
// put that may have reached the hub writes what the committed tables hold, and the bucket's
// retrier is left nothing to try again after the row.
type settlingPool struct {
	pool    access.Beginner
	settles func()
}

func (p settlingPool) Begin(ctx context.Context) (pgx.Tx, error) {
	p.settles()
	return p.pool.Begin(ctx)
}

// TestTheAccessRoutesAnswerTheBucketNamingNoProjectAndTakeItsLockLast drives the access routes of
// a server that writes the bucket envoy_private_projects on a hub of its own.
//
// A group's owner changes the group whoever owns the projects whose lists name it, so a group write
// rewrites the key of a private project its owner does not see. When the hub refuses that key's
// write, or the project's value is past the hub's max payload, the route answers 503
// PRIVATE_BUCKET_UNAVAILABLE or 422 PRIVATE_BUCKET_VALUE_TOO_LARGE with a fixed sentence, which
// names no project, where the bucket's error names the key and, for the 422, the value's size; the
// write changes nothing.
//
// A PATCH that makes a private project public and gives it to alice, and an administrator's
// downgrade of alice to a limited member, run at the same time on two connections, staged behind
// the bucket's lock that the row holds. The PATCH takes alice's people row before the bucket's
// lock, as every access write takes its locks, so the downgrade waits for the PATCH's commit and
// then refuses, since alice owns the project by then, and neither ends in a deadlock (40P01).
func TestTheAccessRoutesAnswerTheBucketNamingNoProjectAndTakeItsLockLast(t *testing.T) {
	t.Parallel()
	const (
		owner     = "owner@example.com"      // owns every project, and is the server's administrator
		crewOwner = "crew-owner@example.com" // owns the group crew, and sees no private project
		alice     = "alice@example.com"
		crew      = "/api/v1/access-groups/crew"
		// byOwner is the person each list entry the row seeds by SQL records as having added it.
		byOwner = `'{"kind":"user","id":"owner@example.com"}'`
		// The bucket's refusals as the routes answer them: fixed sentences naming no project.
		unavailable = "the bucket envoy_private_projects did not take this access change, so nothing was changed; try again"
		tooLarge    = "this access change would leave a value of the bucket envoy_private_projects larger than the hub's max payload, so nothing was changed"
	)
	writer, putDenied := startAccessBucketHub(t)
	var client atomic.Pointer[bus.Client]
	client.Store(writer)
	handler, database, _ := newTestServer(t, testServerOptions{admins: []string{owner}, privateBucket: func(system *store.Store) *access.Bucket {
		return access.NewBucket(func(context.Context) (access.BusClient, error) { return privatebucket.NewClient(client.Load()), nil }, 1,
			settlingPool{pool: system.Pool, settles: func() { client.Store(writer) }})
	}})
	seedPeople(t, database, owner, crewOwner, alice)
	exec := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	call := func(t *testing.T, method, target string, body any, login string, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, method, target, body, login)
		if response.Code != status {
			t.Fatalf("%s %s as %s = %d %s, want %d", method, target, login, response.Code, response.Body, status)
		}
		return response
	}
	project := func(t *testing.T, key string) {
		t.Helper()
		call(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key, "default_assignee": owner}, owner, http.StatusCreated)
		exec(t, `update projects set visibility = 'private' where key = $1`, key)
	}
	refused := func(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code, message string) {
		t.Helper()
		body := decodeBody[apiErrorBody](t, response)
		if response.Code != status || body.Code != code || body.Error != message {
			t.Fatalf("%s = %d %s, want %d %s reading %q", what, response.Code, response.Body, status, code, message)
		}
	}
	crewUnchanged := func(t *testing.T, what string) {
		t.Helper()
		var members []string
		var listed bool
		if err := database.Pool.QueryRow(t.Context(), `
			select array(select person from access_group_members where group_name = 'crew' order by person),
				exists (select 1 from project_access where project_key = 'SECRET' and principal_kind = 'group' and principal = 'crew')
		`).Scan(&members, &listed); err != nil {
			t.Fatalf("read crew: %v", err)
		}
		if len(members) != 0 || !listed {
			t.Fatalf("after %s crew has members %v and SECRET lists it %t, want no members and still listed", what, members, listed)
		}
	}

	// SECRET is owner's private project, whose list names crew, crewOwner's group.
	project(t, "SECRET")
	call(t, http.MethodPut, crew, map[string]any{"members": []string{}}, crewOwner, http.StatusOK)
	exec(t, `insert into project_access (project_key, principal_kind, principal, added_by) values ('SECRET', 'group', 'crew', `+byOwner+`)`)

	// The hub refuses SECRET's key until the write's settle, which puts the writer back.
	t.Run("refused_key_names_no_project", func(t *testing.T) {
		client.Store(putDenied)
		testcleanup.Add(t, func() { client.Store(writer) })
		refused(t, "crew's owner adding alice to crew while the hub refuses SECRET's key",
			dispatchRequest(t, handler, http.MethodPut, crew, map[string]any{"members": []string{alice}}, crewOwner),
			http.StatusServiceUnavailable, "PRIVATE_BUCKET_UNAVAILABLE", unavailable)
		crewUnchanged(t, "the refused write")
	})

	t.Run("value_too_large_names_no_project", func(t *testing.T) {
		exec(t, `insert into project_access (project_key, principal_kind, principal, added_by)
			select 'SECRET', 'person', format('person-%s@example.com', n), `+byOwner+` from generate_series(100, 499) n`)
		refused(t, "crew's owner adding alice to crew past SECRET's room in the bucket",
			dispatchRequest(t, handler, http.MethodPut, crew, map[string]any{"members": []string{alice}}, crewOwner),
			http.StatusUnprocessableEntity, "PRIVATE_BUCKET_VALUE_TOO_LARGE", tooLarge)
		refused(t, "crew's owner deleting crew past SECRET's room in the bucket",
			dispatchRequest(t, handler, http.MethodDelete, crew, nil, crewOwner),
			http.StatusUnprocessableEntity, "PRIVATE_BUCKET_VALUE_TOO_LARGE", tooLarge)
		crewUnchanged(t, "the refused writes")
		exec(t, `delete from project_access where project_key = 'SECRET' and principal_kind = 'person'`)
	})

	t.Run("owner_and_visibility_beside_a_downgrade_both_land", func(t *testing.T) {
		project(t, "OWNED")
		ctx := t.Context()
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the bucket lock's holder: %v", err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.WithoutCancel(ctx)) })
		if _, err := holder.Exec(ctx, accessBucketLockSQL); err != nil {
			t.Fatalf("hold the bucket's lock: %v", err)
		}
		serve := func(request *http.Request) <-chan *httptest.ResponseRecorder {
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			return answered
		}
		patched := serve(newDispatchRequest(t, http.MethodPatch, "/api/v1/projects/OWNED/access",
			map[string]string{"visibility": model.ProjectPublic, "owner": alice}, owner))
		storetest.WaitForLockWaiters(t, holder, 1)
		downgraded := serve(newDispatchRequest(t, http.MethodPut, "/api/v1/members/"+alice, map[string]string{"member_kind": "limited"}, owner))
		storetest.WaitForLockWaiters(t, holder, 2)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release the bucket's lock: %v", err)
		}
		patch := testwait.Receive(t, "the PATCH's answer", patched)
		downgrade := testwait.Receive(t, "the downgrade's answer", downgraded)
		if patch.Code != http.StatusOK {
			t.Fatalf("the PATCH making OWNED public with owner alice = %d %s, want 200", patch.Code, patch.Body)
		}
		if got := decodeBody[model.ProjectAccess](t, patch); got.Owner != alice || got.Visibility != model.ProjectPublic {
			t.Fatalf("the PATCH answered %+v, want OWNED public and alice's", got)
		}
		if code, _ := answerCode(downgrade); downgrade.Code != http.StatusConflict || code != "MEMBER_OWNS" {
			t.Fatalf("the downgrade of alice beside the PATCH = %d %s, want 409 MEMBER_OWNS: it waits for the PATCH, which gives alice OWNED", downgrade.Code, downgrade.Body)
		}
		var kind string
		if err := database.Pool.QueryRow(ctx, `select member_kind from people where email = $1`, alice).Scan(&kind); err != nil || kind != string(model.MemberFull) {
			t.Fatalf("alice's kind after the refused downgrade = %q, %v; want full", kind, err)
		}
	})
}

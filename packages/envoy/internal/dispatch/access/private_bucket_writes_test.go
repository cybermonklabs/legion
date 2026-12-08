package access

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/privatebucket"
)

// The people the bucket's tests add beside the seed's (seedBucket).
const (
	erin = "erin@example.com" // a full member the rows add to lists and groups
	lena = "lena@example.com" // a limited member no list names, who sees no project
	fay  = "fay@example.com"  // a person with no people row, whom a group write adds
)

// bucketHubMaxPayload is the max payload of the bucket's test hub: small, so a value past it is a
// project of a few hundred people (value_too_large), and large enough for every request a write
// and a reconcile send.
const bucketHubMaxPayload = 8192

// errRolledBack is what a row's write answers after its access write, so WriteWithBucket rolls the
// transaction back and settles it.
var errRolledBack = errors.New("the test rolls the write back")

// noBucket is the bucket write of a test that calls an access write directly in a transaction of
// its own: NoBucket's, which writes nothing.
func noBucket() *BucketWrite { return NoBucket().newWrite() }

// recordInvitedSignIn exercises the access operation and the real subject write in the writer
// matrix's caller transaction. The matrix owns commit and rollback and checks the writes before
// commit; the application adapter's regressions cover the commit-only effects.
func (r *bucketRig) recordInvitedSignIn(tx pgx.Tx, write *BucketWrite, login, subject, refreshToken string) error {
	invited, err := PrepareInvitedMember(r.ctx, tx, write, login)
	if err != nil {
		return err
	}
	if !invited {
		return errors.New("the access writer row has no invitation")
	}
	people := store.NewPgPeopleStore(r.database.Pool, auth.SingleSigningKey("signing-key"), nil)
	_, err = people.SignInSubjectIn(r.ctx, tx, login, subject, refreshToken, true)
	return err
}

// bucketHub is one nats-server with JetStream for a test of the bucket's writes: writer, a client
// that does not connect by an nkey seed (as a service-token Dispatch does) whose user holds every
// subject; refused, a client that does not connect by an nkey seed whose user holds the grant main
// gives Dispatch (natsgrant.Dispatch), which names no subject of the bucket, so the hub refuses
// that client every call on it; bySeed, a client that connects by an nkey seed (bus.Client.ConnectsBySeed)
// whose user holds every subject, so any request it sent would succeed on the hub; and an observer
// on a connection of its own, through which a test reads the bucket while a write's transaction is
// open. server is the hub, which a row freezes to stop the bucket answering (testnats.Server.Freeze).
type bucketHub struct {
	server                            *testnats.Server
	writer, refused, bySeed, observer *bus.Client
}

// bucketHubConfig is the bucket hub's configuration; each password user's password is its name.
func bucketHubConfig(seedKey string, grant natsgrant.Permissions) string {
	quoted := func(subjects []string) string {
		out := make([]string, len(subjects))
		for i, subject := range subjects {
			out[i] = strconv.Quote(subject)
		}
		return strings.Join(out, ", ")
	}
	return fmt.Sprintf(`max_payload: %d
jetstream {}
authorization {
  users = [
    { user: writer, password: writer, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
    { user: refused, password: refused, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }
    { nkey: %q, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
  ]
}
`, bucketHubMaxPayload, quoted(grant.Publish), quoted(grant.Subscribe), seedKey)
}

// bucketHubUserURL is uri as the password user user, whose password is its name (bucketHubConfig).
func bucketHubUserURL(t *testing.T, uri, user string) string {
	t.Helper()
	parsed, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("parse the hub URL %q: %v", uri, err)
	}
	parsed.User = url.UserPassword(user, user)
	return parsed.String()
}

func startBucketHub(t *testing.T) *bucketHub {
	t.Helper()
	seed, seedKey := testnats.User(t)
	grant := natsgrant.Dispatch("example-dispatch")
	server, uri := testnats.StartConfig(t, bucketHubConfig(seedKey, grant), []string{"-js"}, false)
	connect := func(name, target, nkeySeed string, options ...bus.ConnectOption) *bus.Client {
		t.Helper()
		client, err := bus.Connect([]string{target}, append([]bus.ConnectOption{bus.WithName(name), bus.WithEnvironment(testnats.SeedOnly(nkeySeed))}, options...)...)
		if err != nil {
			t.Fatalf("connect %s: %v", name, err)
		}
		t.Cleanup(client.Close)
		return client
	}
	writerURL := bucketHubUserURL(t, uri, "writer")
	writer := connect("dispatch-bucket-writer", writerURL, "")
	refused := connect("dispatch-bucket-refused", bucketHubUserURL(t, uri, "refused"), "")
	// bySeed's read of the deployed subjects, every 60 s, is held off, so it cannot land inside a
	// row's count of what its connection sends (TestASeedClientAsksTheHubForNoBucket).
	bySeed := connect("dispatch-bucket-seed", uri, seed, bus.WithStreamSubjectsRefresh(time.Hour))
	if writer.ConnectsBySeed() || refused.ConnectsBySeed() {
		t.Fatalf("writer (%t) or refused (%t) reads as connecting by a seed", writer.ConnectsBySeed(), refused.ConnectsBySeed())
	}
	if !bySeed.ConnectsBySeed() {
		t.Fatal("bySeed does not read as connecting by a seed")
	}
	return &bucketHub{
		server:   server,
		writer:   writer,
		refused:  refused,
		bySeed:   bySeed,
		observer: connect("dispatch-bucket-observer", writerURL, ""),
	}
}

// kv is the observer's handle on the bucket, and false when the hub holds no bucket.
func (h *bucketHub) kv(t *testing.T) (natsgo.KeyValue, bool) {
	t.Helper()
	kv, err := h.observer.JS().KeyValue(privatebucket.Bucket)
	if errors.Is(err, natsgo.ErrBucketNotFound) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("open the bucket as the observer: %v", err)
	}
	return kv, true
}

// exists reports whether the hub holds the bucket.
func (h *bucketHub) exists(t *testing.T) bool {
	t.Helper()
	_, ok := h.kv(t)
	return ok
}

// value is what key holds, read by the observer, nil when the bucket or the key is absent.
func (h *bucketHub) value(t *testing.T, key string) []byte {
	t.Helper()
	kv, ok := h.kv(t)
	if !ok {
		return nil
	}
	entry, err := kv.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return nil
	}
	if err != nil {
		t.Fatalf("read key %s as the observer: %v", key, err)
	}
	return entry.Value()
}

// put stores data at key as the observer, creating the bucket as Dispatch does when it is absent.
func (h *bucketHub) put(t *testing.T, key string, data []byte) {
	t.Helper()
	kv, ok := h.kv(t)
	if !ok {
		var err error
		if kv, err = h.observer.JS().CreateKeyValue(privatebucket.KeyValueConfig(1)); err != nil {
			t.Fatalf("create the bucket as the observer: %v", err)
		}
	}
	if _, err := kv.Put(key, data); err != nil {
		t.Fatalf("put key %s as the observer: %v", key, err)
	}
}

// deleteKey deletes key as the observer.
func (h *bucketHub) deleteKey(t *testing.T, key string) {
	t.Helper()
	if kv, ok := h.kv(t); ok {
		if err := kv.Delete(key); err != nil {
			t.Fatalf("delete key %s as the observer: %v", key, err)
		}
	}
}

// drop deletes the bucket, so a row starts on a hub that holds none.
func (h *bucketHub) drop(t *testing.T) {
	t.Helper()
	if err := h.observer.JS().DeleteKeyValue(privatebucket.Bucket); err != nil &&
		!errors.Is(err, natsgo.ErrBucketNotFound) && !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("delete the bucket: %v", err)
	}
}

// bucketRig is one row: its own database, seeded (seedBucket), on a hub that holds no bucket, the
// bucket as the writer writes it, counting each time a write asks for the bus, and the bucket as
// the refused user writes it.
type bucketRig struct {
	t        *testing.T
	ctx      context.Context
	hub      *bucketHub
	database *store.Store
	broker   *events.Broker
	by       model.Actor
	bucket   *Bucket
	refused  *Bucket
	connects atomic.Int32
}

func (h *bucketHub) rig(t *testing.T) *bucketRig {
	t.Helper()
	h.drop(t)
	r := &bucketRig{t: t, ctx: t.Context(), hub: h, database: seedBucket(t), broker: events.NewBroker(), by: model.Actor{Kind: "user", ID: olga}}
	r.bucket = NewBucket(func(context.Context) (BusClient, error) {
		r.connects.Add(1)
		return privatebucket.NewClient(h.writer), nil
	}, 1, r.database.Pool)
	r.refused = NewBucket(func(context.Context) (BusClient, error) { return privatebucket.NewClient(h.refused), nil }, 1, r.database.Pool)
	return r
}

// seedBucket is the bucket's seed: PUB public; PRIV private, naming C0PRIV0001, listing carol and
// the group crew, whose member is dave; OTHER private, listing bob; olga owns each; bob and lena
// are limited members, and the rest full. PRIV and OTHER are private since seededPrivateSince.
func seedBucket(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into people (email, member_kind) values
			('olga@example.com', 'full'), ('carol@example.com', 'full'), ('dave@example.com', 'full'),
			('erin@example.com', 'full'), ('bob@other.example', 'restricted'), ('lena@example.com', 'restricted');
		insert into projects (key, name, default_assignee, visibility) values
			('PUB', 'Public', 'olga@example.com', 'public'),
			('PRIV', 'Private', 'olga@example.com', 'private'),
			('OTHER', 'Other', 'olga@example.com', 'private');
		update projects set slack_channels = '{C0PRIV0001}' where key = 'PRIV';
		insert into access_groups (name, owner) values ('crew', 'olga@example.com');
		insert into access_group_members (group_name, person) values ('crew', 'dave@example.com');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}'),
			('PRIV', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}'),
			('OTHER', 'person', 'bob@other.example', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("seed the bucket's tables: %v", err)
	}
	pinPrivateSince(t, database.Pool)
	return database
}

// seededPrivateSince is the private_since of each project a seed or a row's setup makes closing or
// private (pinPrivateSince), so a row's want is one value whatever database the row runs on.
var seededPrivateSince = time.Date(2026, 11, 29, 14, 49, 17, 123456000, time.UTC)

// pinPrivateSince sets the private_since of each closing or private project pool holds, which the
// projects table's trigger gave the statement's time, to seededPrivateSince. A write of
// private_since alone fires no trigger.
func pinPrivateSince(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update projects set private_since = $1 where private_since is not null`, seededPrivateSince); err != nil {
		t.Fatalf("pin the seed's private_since: %v", err)
	}
}

// privateSince is project key's private_since as q reads it, nil where it has none.
func (r *bucketRig) privateSince(q Querier, key string) *time.Time {
	r.t.Helper()
	var since *time.Time
	if err := q.QueryRow(r.ctx, `select private_since from projects where key = $1`, key).Scan(&since); err != nil {
		r.t.Fatalf("read %s's private_since: %v", key, err)
	}
	return since
}

func (r *bucketRig) exec(sql string) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(r.ctx, sql); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

// write runs fn as an access write runs: in a transaction of the rig's database that
// WriteWithBucket ends and settles on bucket.
func (r *bucketRig) write(bucket *Bucket, fn func(tx pgx.Tx, write *BucketWrite) error) error {
	return WriteWithBucket(r.ctx, r.database.Pool.Begin, bucket, fn)
}

// reconcile is the start's reconcile on the writer's bucket.
func (r *bucketRig) reconcile() {
	r.t.Helper()
	if err := ReconcilePrivateBucket(r.ctx, r.bucket); err != nil {
		r.t.Fatalf("reconcile the bucket: %v", err)
	}
}

// tables is everything the bucket's values are computed from, as one text: the projects, the
// lists, the groups and their members, and the people with their kinds.
func (r *bucketRig) tables() string {
	r.t.Helper()
	var state string
	if err := r.database.Pool.QueryRow(r.ctx, `select concat_ws(' | ',
		(select string_agg(key || ':' || coalesce(owner, '') || ':' || visibility || ':' || (closing_since is not null)::text || ':' || coalesce(private_since::text, '') || ':' || array_to_string(slack_channels, ','), ' ' order by key) from projects),
		(select string_agg(project_key || ':' || principal_kind || ':' || principal, ' ' order by project_key, principal_kind, principal) from project_access),
		(select string_agg(name || ':' || owner, ' ' order by name) from access_groups),
		(select string_agg(group_name || ':' || person, ' ' order by group_name, person) from access_group_members),
		(select string_agg(email || ':' || member_kind, ' ' order by email) from people))`).Scan(&state); err != nil {
		r.t.Fatalf("read the tables: %v", err)
	}
	return state
}

// wantProject is the value of project key, naming channels and people, private since
// seededPrivateSince, as Dispatch's one encoder writes it.
func wantProject(t *testing.T, key string, channels []string, people ...string) []byte {
	t.Helper()
	return wantProjectSince(t, key, seededPrivateSince, channels, people...)
}

// wantProjectSince is the value of project key, naming channels and people, private since since.
func wantProjectSince(t *testing.T, key string, since time.Time, channels []string, people ...string) []byte {
	t.Helper()
	return wantValue(t, privatebucket.NewProject(key, channels, people, since))
}

// wantLimited is the value of limited-members naming members.
func wantLimited(t *testing.T, members map[string][]string) []byte {
	t.Helper()
	return wantValue(t, privatebucket.NewLimitedMembers(members))
}

func wantValue(t *testing.T, value privatebucket.Value) []byte {
	t.Helper()
	data, err := privatebucket.Encode(value, bucketHubMaxPayload)
	if err != nil {
		t.Fatalf("encode the value of key %s: %v", value.Key(), err)
	}
	return data
}

// requireValue fails unless key holds want (nil: no value), read by the observer.
func (r *bucketRig) requireValue(what, key string, want []byte) {
	r.t.Helper()
	if got := r.hub.value(r.t, key); !bytes.Equal(got, want) {
		r.t.Fatalf("%s: key %s holds %s, want %s", what, key, got, want)
	}
}

// rewriteRow is one access write that changes what the bucket holds, on a closing or private
// project: the write, the key it
// computes again, and what that key holds as the committed tables have it before the write
// (committed), while the write's transaction is open (during), and once it has committed (after).
// deletesAfterCommit marks the write that ends the project's closing or private state, which
// writes no value before its commit and deletes the key after it.
type rewriteRow struct {
	name               string
	setup              string
	key                string
	write              func(r *bucketRig, tx pgx.Tx, write *BucketWrite) error
	committed          []byte
	during, after      []byte
	deletesAfterCommit bool
}

// rewrites holds the three things of row: refused by the bucket, the write fails and leaves the
// tables and the bucket as they were; rolled back, its settle leaves the committed value at the
// key; committed, another connection reads the new value while its transaction is open, and the
// key holds it after.
func (r *bucketRig) rewrites(row rewriteRow) {
	t := r.t
	if row.setup != "" {
		r.exec(row.setup)
		pinPrivateSince(t, r.database.Pool)
	}
	r.reconcile()
	r.requireValue("after the start's reconcile", row.key, row.committed)
	write := func(tx pgx.Tx, w *BucketWrite) error { return row.write(r, tx, w) }

	tables := r.tables()
	if err := r.write(r.refused, write); !errors.Is(err, ErrBucketUnavailable) {
		t.Fatalf("the write with the bucket refused = %v, want an error matching ErrBucketUnavailable", err)
	}
	if got := r.tables(); got != tables {
		t.Fatalf("the write the bucket refused changed the tables:\nbefore %s\nafter  %s", tables, got)
	}
	r.requireValue("after the write the bucket refused", row.key, row.committed)

	// Cleared first, so only the settle can put the committed value back.
	if !row.deletesAfterCommit {
		r.hub.deleteKey(t, row.key)
	}
	if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
		if err := write(tx, w); err != nil {
			return err
		}
		return errRolledBack
	}); !errors.Is(err, errRolledBack) {
		t.Fatalf("the rolled-back write = %v, want the test's rollback", err)
	}
	if got := r.tables(); got != tables {
		t.Fatalf("the rolled-back write changed the tables:\nbefore %s\nafter  %s", tables, got)
	}
	r.requireValue("after the rolled-back write's settle", row.key, row.committed)

	if !row.deletesAfterCommit {
		r.hub.deleteKey(t, row.key)
	}
	if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
		if err := write(tx, w); err != nil {
			return err
		}
		r.requireValue("while the write's transaction is open", row.key, row.during)
		return nil
	}); err != nil {
		t.Fatalf("the write: %v", err)
	}
	r.requireValue("after the write's commit", row.key, row.after)
	if got := r.tables(); got == tables {
		t.Fatalf("the committed write changed no table: %s", got)
	}
}

// TestEachAccessChangeRewritesTheBucketBeforeItCommits: each access write that changes what the
// bucket holds computes
// again, from the tables its own transaction reads under the bucket's lock, each key of the bucket
// envoy_private_projects it changes, and writes it before its transaction commits, so another
// connection reads the new value while the transaction is open; a bucket that refuses the write
// fails the write and rolls it back; a write that does not commit is settled from the committed
// tables, never by deleting what it wrote; a write that reaches no key asks nothing of the bus;
// and the start's reconcile makes the bucket equal to the tables.
func TestEachAccessChangeRewritesTheBucketBeforeItCommits(t *testing.T) {
	hub := startBucketHub(t)
	privChannels := []string{"C0PRIV0001"}
	priv := wantProject(t, "PRIV", privChannels, carol, dave, olga)
	shut := wantProject(t, "SHUT", nil, carol, olga)
	byOlga := `'{"kind":"user","id":"olga@example.com"}'`

	for _, row := range []rewriteRow{
		{
			name: "set_visibility_private", key: "SHUT",
			setup: `insert into projects (key, name, default_assignee) values ('SHUT', 'Shut', 'olga@example.com');
				update projects set closing_since = now() where key = 'SHUT';
				insert into project_access (project_key, principal_kind, principal, added_by) values ('SHUT', 'person', 'carol@example.com', ` + byOlga + `);`,
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "SHUT", model.ProjectPrivate, r.by)
				return err
			},
			committed: shut, during: shut, after: shut,
		},
		{
			name: "set_visibility_public", key: "PRIV",
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PRIV", model.ProjectPublic, r.by)
				return err
			},
			committed: priv, during: priv, after: nil, deletesAfterCommit: true,
		},
		{
			name: "set_owner", key: "PRIV",
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetOwner(r.ctx, tx, w, r.broker, "PRIV", carol, r.by)
				return err
			},
			committed: priv, during: wantProject(t, "PRIV", privChannels, carol, dave), after: wantProject(t, "PRIV", privChannels, carol, dave),
		},
		{
			name: "give_ownerless", key: "NOOWN",
			setup: `alter table projects disable trigger projects_owner_from_default;
				insert into projects (key, name, default_assignee, visibility) values ('NOOWN', 'No owner', 'gone@example.com', 'private');
				alter table projects enable trigger projects_owner_from_default;
				insert into project_access (project_key, principal_kind, principal, added_by) values ('NOOWN', 'person', 'carol@example.com', ` + byOlga + `);`,
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				return GiveOwnerless(r.ctx, tx, w, r.broker, "NOOWN", olga, model.Actor{Kind: "system", ID: "DISPATCH_PROJECT_OWNER_FALLBACK"})
			},
			committed: wantProject(t, "NOOWN", nil, carol), during: wantProject(t, "NOOWN", nil, carol, olga), after: wantProject(t, "NOOWN", nil, carol, olga),
		},
		{
			name: "add_principal", key: "PRIV",
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, erin, r.by)
				return err
			},
			committed: priv, during: wantProject(t, "PRIV", privChannels, carol, dave, erin, olga), after: wantProject(t, "PRIV", privChannels, carol, dave, erin, olga),
		},
		{
			name: "remove_principal", key: "PRIV",
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				_, _, err := RemovePrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, carol, r.by)
				return err
			},
			committed: priv, during: wantProject(t, "PRIV", privChannels, dave, olga), after: wantProject(t, "PRIV", privChannels, dave, olga),
		},
		{
			name: "put_group", key: "PRIV",
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				_, _, err := PutGroup(r.ctx, tx, w, r.broker, "crew", olga, []string{dave, erin}, r.by)
				return err
			},
			committed: priv, during: wantProject(t, "PRIV", privChannels, carol, dave, erin, olga), after: wantProject(t, "PRIV", privChannels, carol, dave, erin, olga),
		},
		{
			name: "delete_group", key: "PRIV",
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				_, err := DeleteGroup(r.ctx, tx, w, r.broker, "crew", r.by)
				return err
			},
			committed: priv, during: wantProject(t, "PRIV", privChannels, carol, olga), after: wantProject(t, "PRIV", privChannels, carol, olga),
		},
		{
			name: "set_slack_channels", key: "PRIV",
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetSlackChannels(r.ctx, tx, w, r.broker, "PRIV", []string{"C0PRIV0002"}, r.by, nil)
				return err
			},
			committed: priv, during: wantProject(t, "PRIV", []string{"C0PRIV0002"}, carol, dave, olga), after: wantProject(t, "PRIV", []string{"C0PRIV0002"}, carol, dave, olga),
		},
		{
			// An invitation's first sign-in makes a restricted row: limited-members names nora.
			name: "invited_first_sign_in", key: privatebucket.LimitedMembersKey,
			setup: `insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'nora@outside.example', ` + byOlga + `);`,
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				return r.recordInvitedSignIn(tx, w, "nora@outside.example", "subject-nora", "refresh-nora")
			},
			committed: wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}}),
			during:    wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}, "nora@outside.example": {"PRIV"}}),
			after:     wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}, "nora@outside.example": {"PRIV"}}),
		},
		{
			// erin's full row holds no registration, so the invitation's sign-in restricts it.
			name: "invited_sign_in_restricts_a_full_row", key: privatebucket.LimitedMembersKey,
			setup: `insert into project_access (project_key, principal_kind, principal, added_by) values ('PRIV', 'person', 'erin@example.com', ` + byOlga + `);`,
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				return r.recordInvitedSignIn(tx, w, erin, "subject-erin", "refresh-erin")
			},
			committed: wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}}),
			during:    wantLimited(t, map[string][]string{bob: {"OTHER"}, erin: {"PRIV"}, lena: {}}),
			after:     wantLimited(t, map[string][]string{bob: {"OTHER"}, erin: {"PRIV"}, lena: {}}),
		},
		{
			// lena, signed in and registered limited, loses the registration and takes the kind
			// the removal names.
			name: "remove_registration_changes_the_kind", key: privatebucket.LimitedMembersKey,
			setup: `update people set registered_at = now() where email = 'lena@example.com';`,
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				return RemoveRegistration(r.ctx, tx, w, lena, model.MemberFull)
			},
			committed: wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}}),
			during:    wantLimited(t, map[string][]string{bob: {"OTHER"}}),
			after:     wantLimited(t, map[string][]string{bob: {"OTHER"}}),
		},
		{
			// pia, registered limited and never signed in, goes with her registration.
			name: "remove_registration_deletes_an_unsigned_row", key: privatebucket.LimitedMembersKey,
			setup: `insert into people (email, member_kind, signed_in_at, registered_at) values ('pia@outside.example', 'restricted', null, now());`,
			write: func(r *bucketRig, tx pgx.Tx, w *BucketWrite) error {
				return RemoveRegistration(r.ctx, tx, w, "pia@outside.example", model.MemberRestricted)
			},
			committed: wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}, "pia@outside.example": {}}),
			during:    wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}}),
			after:     wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}}),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := hub.rig(t)
			r.rewrites(row)
			if row.name == "remove_principal" {
				value, err := privatebucket.Decode("PRIV", r.hub.value(t, "PRIV"))
				if err != nil {
					t.Fatalf("decode PRIV's value: %v", err)
				}
				if value.(privatebucket.Project).Sees(carol) {
					t.Fatalf("PRIV's value still names %s, whom the write took off its list", carol)
				}
			}
		})
	}

	t.Run("limited_members", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		r.requireValue("after the start's reconcile", privatebucket.LimitedMembersKey, wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}}))
		for _, step := range []struct {
			what  string
			write func(tx pgx.Tx, w *BucketWrite) error
			want  []byte
		}{
			{"erin made limited", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetMemberKind(r.ctx, tx, w, erin, model.MemberRestricted)
				return err
			}, wantLimited(t, map[string][]string{bob: {"OTHER"}, erin: {}, lena: {}})},
			{"erin made full again", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetMemberKind(r.ctx, tx, w, erin, model.MemberFull)
				return err
			}, wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}})},
			{"PUB, a public project, lists lena", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PUB", PrincipalPerson, lena, r.by)
				return err
			}, wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {"PUB"}})},
		} {
			if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
				if err := step.write(tx, w); err != nil {
					return err
				}
				r.requireValue(step.what+", before the commit", privatebucket.LimitedMembersKey, step.want)
				return nil
			}); err != nil {
				t.Fatalf("%s: %v", step.what, err)
			}
			r.requireValue(step.what+", after the commit", privatebucket.LimitedMembersKey, step.want)
		}
		r.requireValue("PUB is public", "PUB", nil)
	})

	// A write whose limited-members value is the one the bucket holds puts nothing there: a new
	// group naming lena, whom no list names, leaves every limited member's projects as they were, so
	// the key keeps its revision. The key still counts as the write's own, so the same write rolled
	// back is settled as one that put it: the settle writes the committed value again, at a new
	// revision.
	t.Run("unchanged_limited_members_not_put", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		revision := func() uint64 {
			t.Helper()
			kv, ok := r.hub.kv(t)
			if !ok {
				t.Fatal("the hub holds no bucket after the start's reconcile")
			}
			entry, err := kv.Get(privatebucket.LimitedMembersKey)
			if err != nil {
				t.Fatalf("read key %s as the observer: %v", privatebucket.LimitedMembersKey, err)
			}
			return entry.Revision()
		}
		stored, before := r.hub.value(t, privatebucket.LimitedMembersKey), revision()
		group := func(name string) func(tx pgx.Tx, w *BucketWrite) error {
			return func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := PutGroup(r.ctx, tx, w, r.broker, name, olga, []string{lena}, r.by)
				return err
			}
		}
		if err := r.write(r.bucket, group("lenas")); err != nil {
			t.Fatalf("make a group naming %s: %v", lena, err)
		}
		if got := revision(); got != before {
			t.Fatalf("a write that leaves limited-members as it is moved the key from revision %d to %d: it put the value again", before, got)
		}
		r.requireValue("after the write", privatebucket.LimitedMembersKey, stored)
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			if err := group("lenas2")(tx, w); err != nil {
				return err
			}
			return errRolledBack
		}); !errors.Is(err, errRolledBack) {
			t.Fatalf("the rolled-back write = %v, want the test's rollback", err)
		}
		if got := revision(); got == before {
			t.Fatalf("the rolled-back write's settle left limited-members at revision %d: the write did not count the key it did not put as its own", got)
		}
		r.requireValue("after the rolled-back write's settle", privatebucket.LimitedMembersKey, stored)
	})

	t.Run("public_change_writes_nothing", func(t *testing.T) {
		r := hub.rig(t)
		r.exec(`insert into access_groups (name, owner) values ('pubcrew', 'olga@example.com');
			insert into access_group_members (group_name, person) values ('pubcrew', 'dave@example.com');`)
		for _, step := range []struct {
			what  string
			write func(tx pgx.Tx, w *BucketWrite) error
		}{
			{"give PUB to carol", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetOwner(r.ctx, tx, w, r.broker, "PUB", carol, r.by)
				return err
			}},
			{"list erin on PUB", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PUB", PrincipalPerson, erin, r.by)
				return err
			}},
			{"list pubcrew on PUB", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PUB", PrincipalGroup, "pubcrew", r.by)
				return err
			}},
			{"name a Slack channel on PUB", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetSlackChannels(r.ctx, tx, w, r.broker, "PUB", []string{"C0PUB00001"}, r.by, nil)
				return err
			}},
			{"put erin in pubcrew", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := PutGroup(r.ctx, tx, w, r.broker, "pubcrew", olga, []string{dave, erin}, r.by)
				return err
			}},
			{"take erin off PUB", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := RemovePrincipal(r.ctx, tx, w, r.broker, "PUB", PrincipalPerson, erin, r.by)
				return err
			}},
			{"take pubcrew off PUB", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := RemovePrincipal(r.ctx, tx, w, r.broker, "PUB", PrincipalGroup, "pubcrew", r.by)
				return err
			}},
			{"delete pubcrew", func(tx pgx.Tx, w *BucketWrite) error {
				_, err := DeleteGroup(r.ctx, tx, w, r.broker, "pubcrew", r.by)
				return err
			}},
			{"make PUB public again", func(tx pgx.Tx, w *BucketWrite) error {
				_, _, err := SetVisibility(r.ctx, tx, w, r.broker, "PUB", model.ProjectPublic, r.by)
				return err
			}},
		} {
			if err := r.write(r.bucket, step.write); err != nil {
				t.Fatalf("%s: %v", step.what, err)
			}
		}
		if asked := r.connects.Load(); asked != 0 {
			t.Fatalf("the writes on a public project that name no limited member asked for the bus %d times, want none", asked)
		}
		if r.hub.exists(t) {
			t.Fatal("the writes on a public project that name no limited member created the bucket")
		}
	})

	// Two writes at once: the first holds its transaction open once it has written, and the second
	// waits on the bucket's lock behind it; after both commit, the value holds both changes.
	concurrently := func(r *bucketRig, first, second func(tx pgx.Tx, w *BucketWrite) error) {
		t := r.t
		answered := make(chan error, 1)
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			if err := first(tx, w); err != nil {
				return err
			}
			go func() { answered <- r.write(r.bucket, second) }()
			storetest.WaitForLockWaiters(t, tx, 1)
			return nil
		}); err != nil {
			t.Fatalf("the first write: %v", err)
		}
		if err := <-answered; err != nil {
			t.Fatalf("the second write: %v", err)
		}
	}

	t.Run("concurrent_limited_members", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		concurrently(r, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetMemberKind(r.ctx, tx, w, bob, model.MemberFull)
			return err
		}, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetMemberKind(r.ctx, tx, w, lena, model.MemberFull)
			return err
		})
		r.requireValue("after both writes", privatebucket.LimitedMembersKey, wantLimited(t, nil))
	})

	t.Run("concurrent_project_key", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		concurrently(r, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, erin, r.by)
			return err
		}, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := PutGroup(r.ctx, tx, w, r.broker, "crew", olga, []string{dave, fay}, r.by)
			return err
		})
		r.requireValue("after both writes", "PRIV", wantProject(t, "PRIV", privChannels, carol, dave, erin, fay, olga))
	})

	t.Run("failed_restore_keeps_later_commit", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		a, err := r.database.Pool.Begin(r.ctx)
		if err != nil {
			t.Fatalf("begin A: %v", err)
		}
		writeA := r.bucket.newWrite()
		if _, _, err := SetSlackChannels(r.ctx, a, writeA, r.broker, "PRIV", []string{"C0PRIVAAAA"}, r.by, nil); err != nil {
			t.Fatalf("A's write: %v", err)
		}
		r.requireValue("while A is open", "PRIV", wantProject(t, "PRIV", []string{"C0PRIVAAAA"}, carol, dave, olga))
		if err := a.Rollback(r.ctx); err != nil {
			t.Fatalf("roll A back: %v", err)
		}
		later := wantProject(t, "PRIV", []string{"C0PRIVBBBB"}, carol, dave, olga)
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetSlackChannels(r.ctx, tx, w, r.broker, "PRIV", []string{"C0PRIVBBBB"}, r.by, nil)
			return err
		}); err != nil {
			t.Fatalf("B's write: %v", err)
		}
		r.requireValue("after B's commit", "PRIV", later)
		if err := r.bucket.settle(r.ctx, writeA.settling(false)); err != nil {
			t.Fatalf("settle A: %v", err)
		}
		r.requireValue("after A's settle", "PRIV", later)
	})

	t.Run("request_role_reads_all", func(t *testing.T) {
		r := hub.rig(t)
		requests := storetest.Request(t, r.database)
		viewing := store.WithViewer(r.ctx, model.Viewer{Person: olga, Open: true, Sees: []string{"PUB"}, AnyPrivate: true})
		var seen []string
		if err := requests.Pool.QueryRow(viewing, `select array(select key from projects order by key)`).Scan(&seen); err != nil {
			t.Fatalf("read the projects under the viewer: %v", err)
		}
		if len(seen) != 1 || seen[0] != "PUB" {
			t.Fatalf("the viewer reads projects %v, want PUB alone", seen)
		}
		if err := WriteWithBucket(viewing, requests.Pool.Begin, r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := AddPrincipal(viewing, tx, w, r.broker, "PUB", PrincipalPerson, lena, r.by)
			return err
		}); err != nil {
			t.Fatalf("list lena on PUB as dispatch_app: %v", err)
		}
		r.requireValue("after the request's write", privatebucket.LimitedMembersKey, wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {"PUB"}}))
	})

	t.Run("value_too_large", func(t *testing.T) {
		r := hub.rig(t)
		r.exec(`insert into projects (key, name, default_assignee, visibility) values ('BIG', 'Big', 'olga@example.com', 'private');
			insert into project_access (project_key, principal_kind, principal, added_by)
			select 'BIG', 'person', format('person-%s@example.com', n), ` + byOlga + ` from generate_series(100, 499) n;`)
		tables := r.tables()
		err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := SetSlackChannels(r.ctx, tx, w, r.broker, "BIG", []string{"C0BIG00001"}, r.by, nil)
			return err
		})
		if !errors.Is(err, privatebucket.ErrValueTooLarge) {
			t.Fatalf("a write of BIG's value of 400 people = %v, want an error matching privatebucket.ErrValueTooLarge", err)
		}
		if sizes := regexp.MustCompile(fmt.Sprintf(`is \d+ bytes and the limit is %d bytes`, bucketHubMaxPayload)); !sizes.MatchString(err.Error()) {
			t.Fatalf("the refusal %q does not name the value's size and the limit", err)
		}
		if got := r.tables(); got != tables {
			t.Fatalf("the refused write changed the tables:\nbefore %s\nafter  %s", tables, got)
		}
		r.requireValue("after the refused write", "BIG", nil)
	})

	t.Run("reconcile_replaces_forged_limited_members", func(t *testing.T) {
		r := hub.rig(t)
		r.exec(`update people set member_kind = 'full' where member_kind = 'restricted'`)
		forged := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_create_response","error":{"code":400}}`)
		empty := wantLimited(t, nil)
		r.hub.put(t, privatebucket.LimitedMembersKey, forged)
		r.reconcile()
		r.requireValue("after the start's reconcile", privatebucket.LimitedMembersKey, empty)

		r.hub.put(t, privatebucket.LimitedMembersKey, forged)
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, erin, r.by)
			return err
		}); err != nil {
			t.Fatalf("list erin on PRIV: %v", err)
		}
		r.requireValue("after a write on PRIV", privatebucket.LimitedMembersKey, empty)

		r.hub.put(t, privatebucket.LimitedMembersKey, forged)
		asked := r.connects.Load()
		if err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PUB", PrincipalPerson, erin, r.by)
			return err
		}); err != nil {
			t.Fatalf("list erin on PUB: %v", err)
		}
		r.requireValue("after a write on PUB naming no limited member", privatebucket.LimitedMembersKey, forged)
		if again := r.connects.Load(); again != asked {
			t.Fatalf("the write on PUB naming no limited member asked for the bus %d times, want none", again-asked)
		}
	})

	t.Run("reconcile", func(t *testing.T) {
		r := hub.rig(t)
		r.hub.put(t, "PUB", wantProject(t, "PUB", nil, olga))
		r.hub.put(t, "PRIV", priv)
		r.reconcile()
		r.requireValue("a stale key", "PUB", nil)
		r.requireValue("a key the tables hold", "PRIV", priv)
		r.requireValue("a missing key", "OTHER", wantProject(t, "OTHER", nil, bob, olga))
		r.requireValue("a missing key", privatebucket.LimitedMembersKey, wantLimited(t, map[string][]string{bob: {"OTHER"}, lena: {}}))

		// Nothing closing, private or limited: the bucket's keys are stale, a project's and
		// limited-members, and the reconcile deletes each one.
		r.nothingPrivate()
		r.reconcile()
		r.requireValue("a stale project key with nothing closing or private", "PRIV", nil)
		r.requireValue("a stale project key with nothing closing or private", "OTHER", nil)
		r.requireValue("a stale key with nobody limited", privatebucket.LimitedMembersKey, nil)

		// And with no bucket, a process that has never seen the bucket creates none, while this
		// one, which has, creates it empty (createsEmpty).
		r.hub.drop(t)
		if err := ReconcilePrivateBucket(r.ctx, NewBucket(func(context.Context) (BusClient, error) { return privatebucket.NewClient(hub.writer), nil }, 1, r.database.Pool)); err != nil {
			t.Fatalf("reconcile the bucket as a process that has never seen it: %v", err)
		}
		if r.hub.exists(t) {
			t.Fatal("the reconcile with nothing closing, private or limited, of a process that never saw the bucket, created the bucket")
		}
		r.reconcile()
		if !r.hub.exists(t) {
			t.Fatal("the reconcile with nothing closing, private or limited, of a process that saw the bucket, did not create it again")
		}
	})

	t.Run("no_bus", func(t *testing.T) {
		r := hub.rig(t)
		if err := r.write(NoBucket(), func(tx pgx.Tx, w *BucketWrite) error {
			_, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, erin, r.by)
			return err
		}); err != nil {
			t.Fatalf("list erin on PRIV with no bus: %v", err)
		}
		named, err := NamesPerson(r.ctx, mustBegin(t, r), "PRIV", erin)
		if err != nil || !named {
			t.Fatalf("PRIV names %s after the write = %t, %v; want the write committed", erin, named, err)
		}
		if r.hub.exists(t) {
			t.Fatal("a write with no bus created the bucket")
		}
	})

	// A rolled-back write whose put reached the bucket, and whose settle then finds the hub
	// answering nothing (frozen), answers after one try of the settle, each bucket call bounded by
	// privatebucket.WriteTimeout; once the hub answers again, the bucket's retrier in the background
	// puts the committed value back.
	t.Run("settle_does_not_hold_the_write", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		r.hub.deleteKey(t, "PRIV")
		var thaw func()
		thawOnce := sync.OnceFunc(func() { thaw() })
		defer thawOnce()
		var settling time.Time
		err := r.write(r.bucket, func(tx pgx.Tx, w *BucketWrite) error {
			if _, _, err := AddPrincipal(r.ctx, tx, w, r.broker, "PRIV", PrincipalPerson, erin, r.by); err != nil {
				return err
			}
			thaw = r.hub.server.Freeze(t)
			// A settle that waits for the hub comes back once this thaws it, and fails the bound
			// below rather than holding the test.
			time.AfterFunc(privatebucket.WriteTimeout+10*time.Second, thawOnce)
			settling = time.Now()
			return errRolledBack
		})
		held := time.Since(settling)
		thawOnce()
		if !errors.Is(err, errRolledBack) {
			t.Fatalf("the rolled-back write = %v, want the test's rollback", err)
		}
		if bound := privatebucket.WriteTimeout + 3*time.Second; held > bound {
			t.Fatalf("the rolled-back write answered %s after its transaction ended, with the hub answering nothing, want at most %s", held, bound)
		}
		testwait.Until(t, "the background settle to put PRIV's committed value back (the value last read)", func() (string, bool) {
			got := r.hub.value(t, "PRIV")
			return string(got), bytes.Equal(got, priv)
		})
	})

	// Two rolled-back writes whose settle the bucket's system pool refuses hand their keys to one
	// retrier: while the retrier's first try waits on the pool, the second write's failed settle
	// starts no try of its own; once the pool answers, the retrier puts both committed values back,
	// the first write's key and then the second's.
	t.Run("failed_settles_share_one_retrier", func(t *testing.T) {
		r := hub.rig(t)
		r.reconcile()
		committed := map[string][]byte{"PRIV": r.hub.value(t, "PRIV"), "OTHER": r.hub.value(t, "OTHER")}
		pool := &gatedPool{pool: r.database.Pool, begins: make(chan chan error)}
		bucket := NewBucket(func(context.Context) (BusClient, error) { return privatebucket.NewClient(hub.writer), nil }, 1, pool)
		refused := errors.New("the test's pool refuses the settle")
		rolledBack := func(project string) <-chan error {
			done := make(chan error, 1)
			go func() {
				done <- r.write(bucket, func(tx pgx.Tx, w *BucketWrite) error {
					if _, _, err := AddPrincipal(r.ctx, tx, w, r.broker, project, PrincipalPerson, erin, r.by); err != nil {
						return err
					}
					return errRolledBack
				})
			}()
			return done
		}
		answered := func(what string, done <-chan error) {
			t.Helper()
			if err := testwait.Receive(t, what, done); !errors.Is(err, errRolledBack) {
				t.Fatalf("%s = %v, want the test's rollback", what, err)
			}
		}

		first := rolledBack("PRIV")
		testwait.Receive(t, "the first write's settle", pool.begins) <- refused
		answered("the first write", first)
		held := testwait.Receive(t, "the retrier's first try", pool.begins)
		second := rolledBack("OTHER")
		testwait.Receive(t, "the second write's settle", pool.begins) <- refused
		answered("the second write", second)
		if bytes.Equal(r.hub.value(t, "OTHER"), committed["OTHER"]) {
			t.Fatal("OTHER holds its committed value before any settle reached the bucket: the second write's put did not reach it")
		}
		testwait.Quiet(t, "a try begun beside the retrier's held one", pool.begins, 4*settleFirstWait,
			"a second retrier would begin its first try settleFirstWait after the second write's settle failed, and nothing the test reads shows a goroutine that has not begun one")

		held <- nil
		testwait.Receive(t, "the retrier's try of the second write's key", pool.begins) <- nil
		for _, key := range []string{"PRIV", "OTHER"} {
			testwait.Until(t, "the retrier to put "+key+"'s committed value back", func() (string, bool) {
				got := r.hub.value(t, key)
				return string(got), bytes.Equal(got, committed[key])
			})
		}
		testwait.Eventually(t, "the retrier to stop with no key pending", func() bool {
			bucket.mu.Lock()
			defer bucket.mu.Unlock()
			return !bucket.retrying && len(bucket.pending) == 0
		})
	})
}

// mustBegin is a transaction of r's database, rolled back when the test ends.
func mustBegin(t *testing.T, r *bucketRig) pgx.Tx {
	t.Helper()
	tx, err := r.database.Pool.Begin(r.ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// gatedPool is a bucket's system pool each Begin of which waits for the test's answer on the
// channel it sends on begins: an error refuses the transaction, and nil opens it on pool.
type gatedPool struct {
	pool   Beginner
	begins chan chan error
}

func (p *gatedPool) Begin(ctx context.Context) (pgx.Tx, error) {
	answer := make(chan error)
	p.begins <- answer
	if err := <-answer; err != nil {
		return nil, err
	}
	return p.pool.Begin(ctx)
}

package access

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/privatebucket"
)

// The bucket envoy_private_projects (privatebucket) holds one key for each closing or
// private project, the key limited-members and the key list (privatebucket.KeyList), and every
// listener reads it to hold such a project's messages to the people who see it. Dispatch writes it
// inside each access write that changes what it holds, before the write's transaction commits, and
// the write fails when the bucket write fails. Each value is computed from the tables as
// the write's own transaction reads them under bucketLockSQL, never patched from the bucket, so
// two writes of one key each read the other's commit and the last one holds both.
//
// The key list names every key Dispatch holds in the bucket, and a listener answers unknown for a
// key it names that the listener's copy lacks, and for every project while the bucket's stream has
// stored a message and the copy holds no valid list: so a purge of the bucket's stream, which leaves
// no delete marker, never reads as a project made public. Every write of a key writes the list too,
// from the tables under the same lock. Before a transaction commits the list only adds: it names
// each key of the committed tables and each key the transaction adds, and still each key the
// transaction takes out (BucketWrite.left), so a listener reads a key that leaves as unknown until
// the commit. After the commit the settle deletes that key and then writes the list without it; a
// transaction that does not commit is settled to the committed tables' list (settling). Either
// order of a key's write and the list's write fails closed at a listener.

// bucketLockSQL takes, for the rest of the transaction, the one lock every write of the bucket
// takes: after every other lock its access write takes (the project's owner lock, the Slack channel
// lock, a group's name lock) and before store.RecordReachedProjects' locks, the last its callers
// take. A Postgres advisory lock holds across the processes of a deployment, the two builds of a
// rolling update among them.
const bucketLockSQL = `select pg_advisory_xact_lock(hashtext('dispatch-envoy-private-bucket'), 0)`

// ErrBucketUnavailable is an access write that needed the bucket and did not write it: the hub
// refused the call, this client connects by an nkey seed (so the hub holds no private project and
// Dispatch asks it for no bucket), the hub did not answer within privatebucket.WriteTimeout, or
// Dispatch has no bus connected to make the call on. The API answers it 503
// PRIVATE_BUCKET_UNAVAILABLE. A value too large for the bucket is privatebucket.ErrValueTooLarge
// instead, which no retry gets past.
var ErrBucketUnavailable = errors.New("the bucket " + privatebucket.Bucket + " did not take the write")

// settleFirstWait and settleLongestWait are the backoff of the bucket's retrier (settlePending)
// between two of its tries: the first wait, doubled after each try that fails, up to the longest.
const (
	settleFirstWait   = 250 * time.Millisecond
	settleLongestWait = 10 * time.Second
)

// BusClient is the bus connection a Bucket's calls go through: the server's own client, or a
// command's, as privatebucket.NewClient wraps it (*privatebucket.Client), whose connection
// (Current) a handle on the bucket is opened on, and again once the client has replaced it.
// ConnectsBySeed reports a client that connects by an nkey seed (bus.Client.ConnectsBySeed): a
// hub that stores a client's seed holds no private project, so the bucket asks it for nothing.
type BusClient interface {
	Connected() bool
	ConnectsBySeed() bool
	Current() privatebucket.Connection
}

// Beginner opens a transaction: the system pool (*store.Pool) the settles' and the reconcile's
// transactions open on.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Bucket is the bucket as Dispatch writes it: through the bus client connect answers, created with
// privatebucket.KeyValueConfig at replicas copies before its first key write, and settled and
// reconciled in transactions of pool, the server's system pool. NoBucket writes nothing.
type Bucket struct {
	connect  func(context.Context) (BusClient, error)
	replicas int
	pool     Beginner

	mu   sync.Mutex
	conn privatebucket.Connection
	kv   privatebucket.Handle
	// seen is whether this process has found the bucket since it started: an open that found it
	// or created it (handle) sets it, and nothing clears it. A write that only deletes a key, and a
	// reconcile with no key to put, create a missing bucket only when it is set (createsEmpty).
	seen bool
	// refused is the connection on which the hub refused an open of the bucket that creates
	// nothing, and refusal is that open's error: a later such open on the same connection is
	// answered the same without a request, since a connection's grant stands until the client
	// replaces it. So an open that creates nothing (a reconcile of tables that
	// hold no closing or private project and no limited member, and a write that only deletes a
	// key, of a process that has not seen the bucket) asks a hub whose grant names no subject of
	// the bucket once for each connection, not at every privatebucket.ReconcileEvery; an open that
	// would create the bucket asks again at each run.
	refused privatebucket.Connection
	refusal error
	// pending is each key whose settle after an access write failed, which the bucket's one
	// retrier settles (retrySettles), and retrying is whether that retrier runs.
	pending  map[string]struct{}
	retrying bool
}

// NewBucket is the bucket written through the client connect answers, each time a write needs it:
// the server's own client, or a command's, which connect dials at its first call. replicas is the
// notification stream's own count (bus.WithReplicas), which a create of the bucket takes; pool is
// the system pool WriteWithBucket settles on and ReconcilePrivateBucket reads.
func NewBucket(connect func(context.Context) (BusClient, error), replicas int, pool Beginner) *Bucket {
	return &Bucket{connect: connect, replicas: replicas, pool: pool}
}

// NoBucket is the bucket of a Dispatch that serves no bus a listener reads
// (DISPATCH_NATS_DISABLED=1), and of this module's test servers unless a test gives one: every
// write through it writes nothing, takes no lock and needs no bus. A nil *Bucket is NoBucket too.
func NoBucket() *Bucket {
	return &Bucket{}
}

// writes reports whether b writes the bucket, false for NoBucket and a nil *Bucket.
func (b *Bucket) writes() bool {
	return b != nil && b.connect != nil
}

// handle is b's handle on the bucket, opened on the client's current connection and kept until the
// client replaces its connection or a call through it finds the bucket gone (onBucket); cached
// reports a handle kept from an earlier open. One read of the connection (BusClient.Current)
// decides whether the kept handle serves, whether a refusal stands, and where an open goes. With
// create, a bucket that does not exist is created there with privatebucket.KeyValueConfig
// (privatebucket.Connection.Ensure), as before a key write; without it, nothing is created
// (privatebucket.Connection.Open) and a missing bucket is an error privatebucket.Missing reports,
// and an open the hub refused is answered again, without a request, on the same connection
// (refused). A client that connects by an nkey seed (BusClient.ConnectsBySeed) asks the hub for
// nothing and answers ErrBucketUnavailable wrapping privatebucket.ErrSeedClient, which
// privatebucket.Refused reports as the hub's refusal of the bucket. An open that finds or creates
// the bucket records that this process has seen it (createsEmpty). A client that is not connected,
// and an open the hub refuses or does not answer within privatebucket.WriteTimeout, are
// ErrBucketUnavailable.
func (b *Bucket) handle(ctx context.Context, create bool) (kv privatebucket.Handle, cached bool, err error) {
	client, err := b.connect(ctx)
	if err != nil {
		return privatebucket.Handle{}, false, fmt.Errorf("%w: %w", ErrBucketUnavailable, err)
	}
	if client.ConnectsBySeed() {
		return privatebucket.Handle{}, false, fmt.Errorf("%w: %w", ErrBucketUnavailable, privatebucket.ErrSeedClient)
	}
	if !client.Connected() {
		return privatebucket.Handle{}, false, fmt.Errorf("%w: NATS is not connected", ErrBucketUnavailable)
	}
	conn := client.Current()
	b.mu.Lock()
	if b.conn == conn && b.kv.Opened() {
		kv = b.kv
		b.mu.Unlock()
		return kv, true, nil
	}
	if !create && b.refusal != nil && b.refused == conn {
		err = b.refusal
		b.mu.Unlock()
		return privatebucket.Handle{}, false, err
	}
	b.mu.Unlock()
	if create {
		kv, err = conn.Ensure(ctx, b.replicas)
	} else {
		kv, err = conn.Open(ctx)
	}
	if err != nil {
		err = fmt.Errorf("%w: open it: %w", ErrBucketUnavailable, err)
		if !create && privatebucket.Refused(err) {
			b.mu.Lock()
			b.refused, b.refusal = conn, err
			b.mu.Unlock()
		}
		return privatebucket.Handle{}, false, err
	}
	b.mu.Lock()
	b.conn, b.kv, b.seen = conn, kv, true
	b.mu.Unlock()
	return kv, false, nil
}

// createsEmpty reports whether a write that only deletes keys, and a reconcile whose tables hold
// no closing or private project and no limited member, create the bucket when it does not exist:
// only once this process has seen the bucket since it started, and then holding the key list
// alone, so a listener that held a key of a bucket the hub lost finds a bucket again within one
// reconcile, and a list that releases each key that turned public meanwhile. A Dispatch
// that has never seen the bucket creates nothing, so an all-public deployment changes nothing,
// and a bucket that does not exist holds no key to delete and takes no key list.
func (b *Bucket) createsEmpty() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seen
}

// onBucket runs do on b's handle (handle), opened to create a missing bucket when the caller puts
// a key (puts) or this process has seen the bucket (createsEmpty). A handle kept from an earlier
// open still names a bucket the hub has deleted since, and each call through it then fails as gone
// (privatebucket.Gone): when do fails so on a kept handle, b drops that handle and runs do once
// more on a handle opened again, which finds the bucket missing or creates it. So the first write
// that meets a lost bucket reads it as a process that never held a handle on it would.
func (b *Bucket) onBucket(ctx context.Context, puts bool, do func(privatebucket.Handle) error) error {
	create := puts || b.createsEmpty()
	kv, cached, err := b.handle(ctx, create)
	if err != nil {
		return err
	}
	if err = do(kv); err == nil || !cached || !privatebucket.Gone(err) {
		return err
	}
	b.mu.Lock()
	b.kv = privatebucket.Handle{}
	b.mu.Unlock()
	if kv, _, err = b.handle(ctx, create); err != nil {
		return err
	}
	return do(kv)
}

// noKeyToDelete is err, the end of a write on the bucket (onBucket), or nil for a write that puts
// no key (puts false) and finds no bucket: a bucket that does not exist holds no key to delete, so
// that write has nothing left to do.
func noKeyToDelete(puts bool, err error) error {
	if !puts && privatebucket.Missing(err) {
		return nil
	}
	return err
}

// absentOrRefused reports whether err, a reconcile's failure to read the bucket, says the bucket
// holds no key: the bucket does not exist (privatebucket.Missing), or the hub refuses it
// (privatebucket.Refused), which no access write can have written either.
func absentOrRefused(err error) bool {
	return privatebucket.Missing(err) || privatebucket.Refused(err)
}

// put writes value at its key, encoded for the connection's max payload. It answers whether the
// write may have reached the bucket (privatebucket.Handle.Put), and privatebucket.ErrValueTooLarge,
// naming both sizes, for a value larger than one message; ErrBucketUnavailable for any other
// failure.
func put(ctx context.Context, kv privatebucket.Handle, value privatebucket.Value) (sent bool, err error) {
	key := value.Key()
	data, err := privatebucket.Encode(value, kv.MaxPayload())
	if err != nil {
		return false, err
	}
	return putData(ctx, kv, key, data)
}

// putData writes data at key, as put does.
func putData(ctx context.Context, kv privatebucket.Handle, key string, data []byte) (sent bool, err error) {
	sent, err = kv.Put(ctx, key, data)
	if err == nil || errors.Is(err, privatebucket.ErrValueTooLarge) {
		return sent, err
	}
	return sent, fmt.Errorf("%w: write key %q: %w", ErrBucketUnavailable, key, err)
}

// deleteKey deletes key from the bucket.
func deleteKey(ctx context.Context, kv privatebucket.Handle, key string) error {
	if err := kv.Delete(ctx, key); err != nil {
		return fmt.Errorf("%w: delete key %q: %w", ErrBucketUnavailable, key, err)
	}
	return nil
}

// limitedMembersStand reports whether limited-members is absent or holds a record
// privatebucket.Decode takes, and that record's bytes, held (nil for an absent key): an absent key
// names no limited member, while anything else stored there, a JetStream answer a client had the
// server store on the key among them, is no record, and the write that reads it replaces it with
// the tables' value.
func limitedMembersStand(ctx context.Context, kv privatebucket.Handle) (held []byte, stands bool, err error) {
	value, found, err := kv.Get(ctx, privatebucket.LimitedMembersKey)
	if err != nil {
		return nil, false, fmt.Errorf("%w: read key %q: %w", ErrBucketUnavailable, privatebucket.LimitedMembersKey, err)
	}
	if !found {
		return nil, true, nil
	}
	if _, err := privatebucket.Decode(privatebucket.LimitedMembersKey, value); err != nil {
		return nil, false, nil
	}
	return value, true, nil
}

// closedProjectKeys is the key of each project of keys that is closing or private as q reads it
// (ClosedToDeveloperBoxesSQL), sorted; with keys nil, of every such project.
func closedProjectKeys(ctx context.Context, q store.Queryer, keys []string) ([]string, error) {
	var closed []string
	if err := q.QueryRow(ctx, `
		select array(select p.key from projects p
			where ($1::text[] is null or p.key = any($1)) and `+ClosedToDeveloperBoxesSQL("p")+`
			order by p.key collate "C")
	`, keys).Scan(&closed); err != nil {
		return nil, fmt.Errorf("read the closing and private projects: %w", err)
	}
	return closed, nil
}

// heldKeyList is the key list (privatebucket.KeyList) of what Dispatch holds in the bucket as q
// reads the tables: the key of each closing or private project, each key of extra, and
// limited-members where the bucket holds that key or the caller writes it (limitedHeld) or q reads
// a limited member, whose value the next reconcile writes where the bucket lacks it. extra is what
// a transaction adds or takes out: the closing key StartClosing writes before closing_since, and
// each key the transaction took out of the closing or private state, which the list names until
// the commit. q runs as the owner, as readProjects' does.
func heldKeyList(ctx context.Context, q store.Queryer, extra []string, limitedHeld bool) (privatebucket.KeyList, error) {
	closed, err := closedProjectKeys(ctx, q, nil)
	if err != nil {
		return privatebucket.KeyList{}, err
	}
	if !limitedHeld {
		if err := q.QueryRow(ctx, `select exists (select 1 from people where member_kind = $1)`,
			string(model.MemberRestricted)).Scan(&limitedHeld); err != nil {
			return privatebucket.KeyList{}, fmt.Errorf("read whether any person is a limited member: %w", err)
		}
	}
	keys := append(closed, extra...)
	if limitedHeld {
		keys = append(keys, privatebucket.LimitedMembersKey)
	}
	return privatebucket.NewKeyList(keys), nil
}

// putKeyList writes list at the key list's key unless the bucket holds those bytes there already,
// and answers whether the write may have reached the bucket (privatebucket.Handle.Put):
// privatebucket.ErrValueTooLarge for a list larger than one message, ErrBucketUnavailable for any
// other failure.
func putKeyList(ctx context.Context, kv privatebucket.Handle, list privatebucket.KeyList) (sent bool, err error) {
	data, err := privatebucket.Encode(list, kv.MaxPayload())
	if err != nil {
		return false, err
	}
	held, _, err := kv.Get(ctx, privatebucket.KeyListKey)
	if err != nil {
		return false, fmt.Errorf("%w: read key %q: %w", ErrBucketUnavailable, privatebucket.KeyListKey, err)
	}
	if bytes.Equal(held, data) {
		return false, nil
	}
	return putData(ctx, kv, privatebucket.KeyListKey, data)
}

// projectPeopleSQL is the people of the project p names who see it, as a text[]: its owner, the
// people its access list names and the members of the groups its list names, each kept only where
// the one visibility rule admits them (store.PersonSeesProjectSQL), a person no people row holds
// reading as a full member.
func projectPeopleSQL(p string) string {
	return `array(select candidate.login from (
			select ` + p + `.owner as login where ` + p + `.owner is not null
			union select listed.principal from project_access listed
				where listed.project_key = ` + p + `.key and listed.principal_kind = 'person'
			union select member.person from project_access listed
				join access_group_members member on member.group_name = listed.principal
				where listed.project_key = ` + p + `.key and listed.principal_kind = 'group'
		) candidate
		left join people person on person.email = candidate.login
		where coalesce(` + store.PersonSeesProjectSQL("candidate.login", "coalesce(person.member_kind, 'full')", p) + `, false))`
}

// readProjects is the value of each project of keys as q reads it, in key order. Each key must be
// a project whose private_since is set: one closing or private, or the project StartClosing is
// starting to close, as every caller's keys are; a key no project holds has no value, and a
// project with no private_since is an error. Each value carries the project's stored
// private_since, so every put of a key writes the time of its first put. q must read every project
// and person: the caller runs it as the owner (store.AsOwner).
func readProjects(ctx context.Context, q store.Queryer, keys []string) ([]privatebucket.Project, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select p.key, p.slack_channels, `+projectPeopleSQL("p")+`, p.private_since
		from projects p where p.key = any($1) order by p.key collate "C"
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the bucket's values of projects %v: %w", keys, err)
	}
	projects, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (privatebucket.Project, error) {
		var key string
		var channels, people []string
		var privateSince *time.Time
		if err := row.Scan(&key, &channels, &people, &privateSince); err != nil {
			return privatebucket.Project{}, err
		}
		if privateSince == nil {
			return privatebucket.Project{}, fmt.Errorf("project %s has no private_since, so it is neither closing nor private", key)
		}
		return privatebucket.NewProject(key, channels, people, *privateSince), nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the bucket's values of projects %v: %w", keys, err)
	}
	return projects, nil
}

// readLimitedMembers is each limited member with the key of every project the one visibility rule
// admits for that person (store.PersonSeesProjectSQL), public or private, as q reads it; empty when
// no person is a limited member. q runs as the owner, as readProjects' does.
func readLimitedMembers(ctx context.Context, q store.Queryer) (map[string][]string, error) {
	rows, err := q.Query(ctx, `
		select person.email, array(select p.key from projects p
			where coalesce(`+store.PersonSeesProjectSQL("person.email", "person.member_kind", "p")+`, false)
			order by p.key collate "C")
		from people person where person.member_kind = $1
	`, string(model.MemberRestricted))
	if err != nil {
		return nil, fmt.Errorf("read the limited members' projects: %w", err)
	}
	type member struct {
		person   string
		projects []string
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (member, error) {
		var m member
		err := row.Scan(&m.person, &m.projects)
		return m, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the limited members' projects: %w", err)
	}
	members := make(map[string][]string, len(read))
	for _, m := range read {
		members[m.person] = m.projects
	}
	return members, nil
}

// lockBucket takes bucketLockSQL in tx.
func lockBucket(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, bucketLockSQL); err != nil {
		return fmt.Errorf("lock the bucket %s: %w", privatebucket.Bucket, err)
	}
	return nil
}

// BucketWrite is one transaction's writes of the bucket: each access write that changes what the
// bucket holds takes it
// and records on it the keys it wrote, and the transaction's end settles it (WriteWithBucket). It
// is never nil; WriteWithBucket makes it, and NoBucket's records nothing.
type BucketWrite struct {
	bucket *Bucket
	// written is each key the transaction wrote that may have reached the bucket, the key list's
	// among them.
	written map[string]struct{}
	// left is each project the transaction took out of the closing or private state, whose key
	// the settle deletes once the transaction has committed (settling), and which every key list
	// the transaction writes still names.
	left map[string]struct{}
}

func (b *Bucket) newWrite() *BucketWrite {
	return &BucketWrite{bucket: b, written: map[string]struct{}{}, left: map[string]struct{}{}}
}

// bucketChange is what one access write changes in the bucket.
type bucketChange struct {
	// projects are the projects whose keys the write computes again, each where it is closing or
	// private as the write's transaction reads it under the bucket's lock.
	projects []string
	// closing is the project whose closing state the write begins (StartClosing), whose key it
	// writes whatever its state, before the closing state itself.
	closing string
	// left is the project the write took out of the closing or private state, whose key the settle
	// deletes once the transaction commits: a delete before the commit would widen access before
	// the database did.
	left string
	// people and groups name who makes the write compute limited-members again: a limited member
	// among people, or a limited member of one of groups.
	people, groups []string
	// limited makes the write compute limited-members again whomever it names: a change of a
	// person's member kind.
	limited bool
}

// rewrite writes, inside tx and before it commits, each key change reaches: it takes the bucket's
// lock, reads under it which keys the change reaches, and puts each one's value computed from the
// tables as tx reads them, as the owner (store.AsOwner), so a request's transaction running as
// dispatch_app under its caller's viewer still reads every project and person. A write that
// reaches the bucket also reads limited-members and replaces a value there that is no record, and
// puts no limited-members value the bucket already holds (put). Before any of those it writes the
// key list (heldKeyList) where the bucket holds another: the list of the committed tables and of
// each key the transaction adds, which still names each key the transaction took out of the closing
// or private state, of this change and of the transaction's earlier ones (left), since that key's
// delete waits for the commit. A change that reaches no key reads and writes nothing of the bucket
// and needs no bus. A write that puts a key creates a bucket that does not exist; one that only
// deletes a key (left) creates it only once this process has seen it (createsEmpty), and otherwise
// reads a missing bucket as holding no key, and writes no list there either.
func (w *BucketWrite) rewrite(ctx context.Context, tx pgx.Tx, change bucketChange) error {
	if !w.bucket.writes() {
		return nil
	}
	if err := lockBucket(ctx, tx); err != nil {
		return err
	}
	return store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		var keys []string
		var limited bool
		if err := tx.QueryRow(ctx, `
			select array(select p.key from projects p
					where p.key = any($1) and `+ClosedToDeveloperBoxesSQL("p")+` order by p.key collate "C"),
				$4 or exists (select 1 from people where email = any($2) and member_kind = $5)
					or exists (select 1 from access_group_members member join people person on person.email = member.person
						where member.group_name = any($3) and person.member_kind = $5)
		`, change.projects, change.people, change.groups, change.limited, string(model.MemberRestricted)).Scan(&keys, &limited); err != nil {
			return fmt.Errorf("read which keys of the bucket %s an access write changes: %w", privatebucket.Bucket, err)
		}
		if change.closing != "" && !slices.Contains(keys, change.closing) {
			keys = append(keys, change.closing)
		}
		if len(keys) == 0 && !limited && change.left == "" {
			return nil
		}
		projects, err := readProjects(ctx, tx, keys)
		if err != nil {
			return err
		}
		// The list names what this transaction adds, closing included, and what it takes out.
		named := append(slices.Collect(maps.Keys(w.left)), keys...)
		if change.left != "" {
			named = append(named, change.left)
		}
		puts := len(keys) > 0 || limited
		err = w.bucket.onBucket(ctx, puts, func(kv privatebucket.Handle) error {
			held, stands, err := limitedMembersStand(ctx, kv)
			if err != nil {
				return err
			}
			writesLimited := limited || !stands
			list, err := heldKeyList(ctx, tx, named, writesLimited || held != nil)
			if err != nil {
				return err
			}
			if err := w.putList(ctx, kv, list); err != nil {
				return err
			}
			for _, project := range projects {
				if err := w.put(ctx, kv, project, nil); err != nil {
					return err
				}
			}
			if writesLimited {
				members, err := readLimitedMembers(ctx, tx)
				if err != nil {
					return err
				}
				if err := w.put(ctx, kv, privatebucket.NewLimitedMembers(members), held); err != nil {
					return err
				}
			}
			return nil
		})
		if err := noKeyToDelete(puts, err); err != nil {
			return err
		}
		if change.left != "" {
			w.left[change.left] = struct{}{}
		}
		return nil
	})
}

// putList writes list, the key list as the transaction leaves it before its commit, unless the
// bucket holds those bytes already (putKeyList), recording the list's key as written when the write
// may have reached the bucket, so a transaction that does not commit settles the list to the
// committed tables' (settling).
func (w *BucketWrite) putList(ctx context.Context, kv privatebucket.Handle, list privatebucket.KeyList) error {
	sent, err := putKeyList(ctx, kv, list)
	if sent {
		w.written[privatebucket.KeyListKey] = struct{}{}
	}
	return err
}

// put writes value, recording its key as written when the write may have reached the bucket. A
// value whose bytes are held, the record the bucket holds at its key, is not put again, and its
// key is recorded as written all the same, so a transaction that does not commit settles it as it
// settles a put (settling).
func (w *BucketWrite) put(ctx context.Context, kv privatebucket.Handle, value privatebucket.Value, held []byte) error {
	data, err := privatebucket.Encode(value, kv.MaxPayload())
	if err != nil {
		return err
	}
	sent := true
	if held == nil || !bytes.Equal(data, held) {
		sent, err = putData(ctx, kv, value.Key(), data)
	}
	if sent {
		w.written[value.Key()] = struct{}{}
	}
	return err
}

// settling is the keys the settle of w's transaction writes, sorted: after a commit, each project
// the transaction took out of the closing or private state, whose key it deletes (a delete before
// the commit would have widened access before the database did); otherwise each key the
// transaction may have written, which it writes as the committed tables now hold it, the key list
// among them. The settle writes the committed tables' key list in either case (settle). None for
// NoBucket.
func (w *BucketWrite) settling(committed bool) []string {
	keys := w.written
	if committed {
		keys = w.left
	}
	if !w.bucket.writes() || len(keys) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(keys))
}

// retrySettles hands keys, whose settle after an access write failed, to the bucket's one retrier
// (settlePending), and starts it when none runs, so the writes a hub that does not take them fails
// hold one goroutine and at most one system-pool connection between them, however many they are.
func (b *Bucket) retrySettles(ctx context.Context, keys []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = map[string]struct{}{}
	}
	for _, key := range keys {
		b.pending[key] = struct{}{}
	}
	if !b.retrying {
		b.retrying = true
		go b.settlePending(ctx)
	}
}

// settlePending is the bucket's retrier: it waits settleFirstWait, counting the try each write made
// itself, and then settles every key pending at once (settle), waiting twice as long after each
// try that fails, up to settleLongestWait, and settleFirstWait again after one that succeeds while a
// later write's keys are pending. A settle computes each key from the committed tables under the
// bucket's lock, so one try of every pending key leaves the bucket as a try of each write's own keys
// would. A key a write hands over during a try waits for the next one, which settles it from the
// tables as they stand after that write ended. The retrier stops once no key is pending; until
// then it tries until it succeeds or the process stops, and the next start's reconcile repairs
// what a process that stopped first left.
func (b *Bucket) settlePending(ctx context.Context) {
	wait := settleFirstWait
	for {
		time.Sleep(wait)
		b.mu.Lock()
		keys := slices.Sorted(maps.Keys(b.pending))
		clear(b.pending)
		b.mu.Unlock()
		err := b.settle(ctx, keys)
		b.mu.Lock()
		if err != nil {
			for _, key := range keys {
				b.pending[key] = struct{}{}
			}
		}
		b.retrying = len(b.pending) > 0
		retrying := b.retrying
		b.mu.Unlock()
		switch {
		case !retrying:
			return
		case err == nil:
			wait = settleFirstWait
		default:
			wait = min(2*wait, settleLongestWait)
			slog.Warn("dispatch: settle the bucket "+privatebucket.Bucket+" after an access write; trying again",
				"keys", keys, "retry_in", wait.String(), "error", err)
		}
	}
}

// settle is one try of a settle: in a transaction of the bucket's system pool, under the bucket's
// lock, it writes each of keys as the committed tables hold it: the value of a closing or private
// project, a delete for any other project, limited-members as the tables name them. It never
// deletes a key only because a transaction wrote it, so a writer that committed in between keeps
// its value. Last it writes the key list of the committed tables (heldKeyList) where the bucket
// holds another, after every delete, so a key leaves the list only once its delete is in the
// bucket, and a transaction that did not commit leaves the list as the committed tables have it.
// keys may name the key list itself, for a transaction that wrote only the list. A settle that puts
// a value creates a bucket that does not exist. One that only deletes keys creates it with the
// committed tables' key list alone, only once this process has seen it (createsEmpty). That list
// can name other committed keys the lost bucket held. Otherwise a missing bucket takes no write.
func (b *Bucket) settle(ctx context.Context, keys []string) error {
	return pgx.BeginFunc(ctx, b.pool, func(tx pgx.Tx) error {
		if err := lockBucket(ctx, tx); err != nil {
			return err
		}
		return store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
			projects := slices.DeleteFunc(slices.Clone(keys), func(key string) bool {
				return key == privatebucket.LimitedMembersKey || key == privatebucket.KeyListKey
			})
			closed, err := closedProjectKeys(ctx, tx, projects)
			if err != nil {
				return err
			}
			values, err := readProjects(ctx, tx, closed)
			if err != nil {
				return err
			}
			limited := slices.Contains(keys, privatebucket.LimitedMembersKey)
			var members map[string][]string
			if limited {
				if members, err = readLimitedMembers(ctx, tx); err != nil {
					return err
				}
			}
			puts := len(values) > 0 || limited
			err = b.onBucket(ctx, puts, func(kv privatebucket.Handle) error {
				for _, project := range values {
					if _, err := put(ctx, kv, project); err != nil {
						return err
					}
				}
				for _, key := range projects {
					if !slices.Contains(closed, key) {
						if err := deleteKey(ctx, kv, key); err != nil {
							return err
						}
					}
				}
				// The list names limited-members where the bucket holds it now or the tables name a
				// limited member.
				held := limited
				if limited {
					if _, err := put(ctx, kv, privatebucket.NewLimitedMembers(members)); err != nil {
						return err
					}
				} else {
					var err error
					if _, held, err = kv.Get(ctx, privatebucket.LimitedMembersKey); err != nil {
						return fmt.Errorf("%w: read key %q: %w", ErrBucketUnavailable, privatebucket.LimitedMembersKey, err)
					}
				}
				list, err := heldKeyList(ctx, tx, nil, held)
				if err != nil {
					return err
				}
				_, err = putKeyList(ctx, kv, list)
				return err
			})
			return noKeyToDelete(puts, err)
		})
	})
}

// WriteWithBucket runs fn, one access write, in a transaction begin opens, with the BucketWrite
// that records its writes of bucket; commits it when fn answers nil and rolls it back otherwise;
// and settles bucket for the transaction's end (settling). It answers fn's error, or the commit's.
// Every caller of an access write that changes what the bucket holds ends its transaction here:
// the API's access
// routes, the project-owner and member-kind commands, the boot's grant of an ownerless project (on
// a savepoint of the boot's transaction) and the switch to private.
//
// The settle runs once the transaction has ended and released its locks, on bucket's system pool,
// under a context its caller's cancel does not end, so a request whose client went away still
// settles. WriteWithBucket makes one try of it, each call on the bucket bounded by
// privatebucket.WriteTimeout, and when that try fails hands its keys to the bucket's one retrier
// (retrySettles) and answers at once: a hub that is down holds no request, command or boot for
// longer than that try, and the retrier tries until it succeeds or the process stops. The settle
// holds a pool hold mark of its own (store.ForConcurrentWorker), since a savepoint's settle runs
// while the transaction around it is still open; rolling the savepoint back released every lock it
// took.
func WriteWithBucket(ctx context.Context, begin func(context.Context) (pgx.Tx, error), bucket *Bucket, fn func(tx pgx.Tx, write *BucketWrite) error) error {
	tx, err := begin(ctx)
	if err != nil {
		return err
	}
	ended := context.WithoutCancel(ctx)
	defer func() { _ = tx.Rollback(ended) }()
	write := bucket.newWrite()
	err = fn(tx, write)
	if err == nil {
		err = tx.Commit(ctx)
	}
	committed := err == nil
	if !committed {
		_ = tx.Rollback(ended)
	}
	settling := write.settling(committed)
	if len(settling) == 0 {
		return err
	}
	settleCtx := store.ForConcurrentWorker(ended)
	if settleErr := bucket.settle(settleCtx, settling); settleErr != nil {
		slog.Warn("dispatch: the settle of an access write did not reach the bucket "+privatebucket.Bucket+"; it goes on in the background",
			"keys", settling, "committed", committed, "error", settleErr)
		bucket.retrySettles(settleCtx, settling)
	}
	return err
}

// ReconcilePrivateBucket makes the bucket equal to the tables, in one transaction of bucket's pool
// under the bucket's lock: it puts the key list (privatebucket.KeyList) of the keys the tables hold
// and then each missing or different key, deletes each key no table holds, and replaces a
// limited-members value that is no valid record, and it writes nothing to a bucket that already
// equals the tables. Dispatch runs it at its start, once its bus is connected, and then every
// privatebucket.ReconcileEvery (ReconcilePrivateBucketEvery), so a bucket the hub lost is created
// again, and a bucket whose stream a purge emptied is written again, with every key the tables
// hold and the list. When the tables hold no closing or private project and no limited member, it
// reads the bucket's keys and deletes each one, limited-members among them, so a key a stopped
// process left after a switch to public goes, and keeps the empty key list there; it creates a
// bucket that does not exist, with the empty list alone, only once this process has seen the bucket
// (createsEmpty), and otherwise reads a bucket that does not exist, or that the hub refuses — or a
// client that connects by an nkey seed, which asks the hub for nothing — as holding no key and
// writes nothing and answers nil. An error is a read of the tables that failed, a bucket the
// reconcile could not read, or a write the bucket did not take, naming each project and limited
// member the reconcile did not write.
func ReconcilePrivateBucket(ctx context.Context, bucket *Bucket) error {
	if !bucket.writes() {
		return nil
	}
	return pgx.BeginFunc(ctx, bucket.pool, func(tx pgx.Tx) error {
		if err := lockBucket(ctx, tx); err != nil {
			return err
		}
		return store.AsOwner(ctx, tx, func(tx pgx.Tx) error { return bucket.reconcile(ctx, tx) })
	})
}

// ReconcilePrivateBucketEvery runs ReconcilePrivateBucket at once and then every period until ctx
// ends: privatebucket.ReconcileEvery in Dispatch, a shorter period in a test. A run that fails is
// logged at ERROR only when the run before it did not fail, so a bucket that takes no write, as on
// a hub that is down, is logged once for each run of failures and not at every period, and the
// first run that succeeds after failures is logged at INFO. NoBucket runs nothing.
func ReconcilePrivateBucketEvery(ctx context.Context, bucket *Bucket, period time.Duration) {
	if !bucket.writes() {
		return
	}
	ticker := time.NewTicker(period)
	defer ticker.Stop()
	failing := false
	for {
		err := ReconcilePrivateBucket(ctx, bucket)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil && !failing:
			slog.Error("dispatch: reconcile the bucket "+privatebucket.Bucket+" with the tables; the reconcile runs again every "+period.String()+", and logs again once a run succeeds",
				"error", err)
		case err == nil && failing:
			slog.Info("dispatch: the reconcile made the bucket " + privatebucket.Bucket + " equal to the tables again after runs that failed")
		}
		failing = err != nil
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// reconcile is ReconcilePrivateBucket's work under the lock, in tx.
func (b *Bucket) reconcile(ctx context.Context, tx pgx.Tx) error {
	closed, err := closedProjectKeys(ctx, tx, nil)
	if err != nil {
		return err
	}
	projects, err := readProjects(ctx, tx, closed)
	if err != nil {
		return err
	}
	members, err := readLimitedMembers(ctx, tx)
	if err != nil {
		return err
	}
	// With nothing closing, private or limited, the bucket should hold no key but the empty key
	// list: the reconcile deletes whatever else it finds, limited-members included, and creates a
	// missing bucket, with that list alone, only once this process has seen it (createsEmpty).
	nothing := len(projects) == 0 && len(members) == 0
	limited := slices.Sorted(maps.Keys(members))
	unwritten := func(keys []string, err error) error {
		var people []string
		if slices.Contains(keys, privatebucket.LimitedMembersKey) {
			people = limited
		}
		list := ""
		if slices.Contains(keys, privatebucket.KeyListKey) {
			list = " and the key list it held before"
		}
		return fmt.Errorf("the reconcile did not write the bucket %s, so a listener reads what it held before for projects %v and limited members %v%s: %w",
			privatebucket.Bucket, slices.DeleteFunc(keys, func(key string) bool {
				return key == privatebucket.LimitedMembersKey || key == privatebucket.KeyListKey
			}), people, list, err)
	}
	want := make([]privatebucket.Value, 0, len(projects)+1)
	keys := make([]string, 0, len(projects)+1)
	for _, project := range projects {
		want, keys = append(want, project), append(keys, project.Key())
	}
	if len(members) > 0 {
		want, keys = append(want, privatebucket.NewLimitedMembers(members)), append(keys, privatebucket.LimitedMembersKey)
	}
	var kv privatebucket.Handle
	held := map[string][]byte{}
	err = b.onBucket(ctx, !nothing, func(handle privatebucket.Handle) error {
		kv = handle
		clear(held)
		if err := handle.Scan(ctx, func(key string, value []byte) { held[key] = value }); err != nil {
			return fmt.Errorf("%w: read its keys: %w", ErrBucketUnavailable, err)
		}
		return nil
	})
	switch {
	case err != nil && nothing && absentOrRefused(err):
		return nil
	case err != nil && nothing:
		return err
	case err != nil:
		return unwritten(append([]string{privatebucket.KeyListKey}, keys...), err)
	}
	if _, found := held[privatebucket.LimitedMembersKey]; found && len(members) == 0 && !nothing {
		// No person is limited, the bucket holds closing or private projects' keys, and the key is
		// there: it holds the valid empty record, never a value that is no record or names a
		// limited member no more.
		want, keys = append(want, privatebucket.NewLimitedMembers(nil)), append(keys, privatebucket.LimitedMembersKey)
	}
	// The key list, of every key the reconcile leaves, goes first: a key it adds is named before
	// the key's put, and one it deletes, which no table holds, answers by its own value until its
	// delete. The obsolete keys' delete below never takes the list.
	want = append([]privatebucket.Value{privatebucket.NewKeyList(keys)}, want...)
	keys = append(keys, privatebucket.KeyListKey)
	var failed []string
	var failures []error
	for _, value := range want {
		data, err := privatebucket.Encode(value, kv.MaxPayload())
		if err == nil && bytes.Equal(held[value.Key()], data) {
			continue
		}
		if err == nil {
			_, err = putData(ctx, kv, value.Key(), data)
		}
		if err != nil {
			failed, failures = append(failed, value.Key()), append(failures, err)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(held)) {
		if slices.Contains(keys, key) {
			continue
		}
		if err := deleteKey(ctx, kv, key); err != nil {
			failed, failures = append(failed, key), append(failures, err)
		}
	}
	if len(failed) > 0 {
		return unwritten(failed, errors.Join(failures...))
	}
	return nil
}

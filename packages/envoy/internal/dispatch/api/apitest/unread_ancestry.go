//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const UnreadGuardClass = "dispatch-user-agent-unread-roots"

const (
	AncestryReparent = `update messages set in_reply_to = $2::uuid where id = $1::uuid`
	AncestryDelete   = `delete from messages where id = $1::uuid`
)

type AncestryRig struct {
	Database *store.Store
	At       time.Time
	mu       sync.Mutex
	Ids      map[string]string
}

func (rig *AncestryRig) Id(name string) string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	if id, held := rig.Ids[name]; held {
		return id
	}
	id := uuid.NewString()
	rig.Ids[name] = id
	return id
}

func (rig *AncestryRig) Ascending(t *testing.T, accept func(ids []string) bool, names ...string) {
	t.Helper()
	for range 1000 {
		ids := make([]string, len(names))
		for index := range ids {
			ids[index] = uuid.NewString()
		}
		slices.Sort(ids)
		if !accept(ids) {
			continue
		}
		rig.mu.Lock()
		for index, name := range names {
			rig.Ids[name] = ids[index]
		}
		rig.mu.Unlock()
		return
	}
	t.Fatalf("no draw of ids for %v met the race's condition", names)
}

func (rig *AncestryRig) Stripe(t *testing.T, id string) int {
	t.Helper()
	var stripe int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select user_agent_unread_stripe($1::uuid)`, id).Scan(&stripe); err != nil {
		t.Fatalf("read the guard stripe of %s: %v", id, err)
	}
	return stripe
}

func (rig *AncestryRig) Apart(t *testing.T, names ...string) {
	t.Helper()
	rig.mu.Lock()
	defer rig.mu.Unlock()
	taken := map[int]bool{}
	for _, id := range rig.Ids {
		taken[rig.Stripe(t, id)] = true
	}
	for _, name := range names {
		if _, held := rig.Ids[name]; held {
			continue
		}
		id := uuid.NewString()
		for taken[rig.Stripe(t, id)] {
			id = uuid.NewString()
		}
		taken[rig.Stripe(t, id)] = true
		rig.Ids[name] = id
	}
}

func (rig *AncestryRig) DifferentStripes(t *testing.T) func(ids []string) bool {
	return func(ids []string) bool { return rig.Stripe(t, ids[0]) != rig.Stripe(t, ids[1]) }
}

func (rig *AncestryRig) insert(ctx context.Context, runner FrozenRunner, name string, author []byte, target, parent string) error {
	var inReplyTo any
	if parent != "" {
		inReplyTo = rig.Id(parent)
	}
	if _, err := runner.Exec(ctx, FrozenInsertMessage, rig.Id(name), nil, author, "Written in an ancestry race.",
		target, inReplyTo, nil, nil, nil, rig.At); err != nil {
		return fmt.Errorf("insert %s: %w", name, err)
	}
	return nil
}

func (rig *AncestryRig) Root(ctx context.Context, runner FrozenRunner, name, login, session string) error {
	return rig.insert(ctx, runner, name, PersonActorJSON(login), "session:"+session, "")
}

func (rig *AncestryRig) Answer(ctx context.Context, runner FrozenRunner, name, parent string) error {
	return rig.insert(ctx, runner, name, SessionActorJSON(CounterSession), "session:"+CounterSession, parent)
}

func (rig *AncestryRig) Follow(ctx context.Context, runner FrozenRunner, name, login, parent string) error {
	return rig.insert(ctx, runner, name, PersonActorJSON(login), "session:"+CounterSession, parent)
}

func (rig *AncestryRig) Exec(ctx context.Context, runner FrozenRunner, statement string, names ...string) error {
	binds := make([]any, len(names))
	for index, name := range names {
		if name != "" {
			binds[index] = rig.Id(name)
		}
	}
	tag, err := runner.Exec(ctx, statement, binds...)
	if err != nil {
		return fmt.Errorf("%s: %w", OneLine(statement), err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s changed no row", OneLine(statement))
	}
	return nil
}

func PersonActorJSON(login string) []byte {
	return []byte(fmt.Sprintf(`{"kind":"user","id":%q}`, login))
}

func (rig *AncestryRig) Begin(t *testing.T, what string) (pgx.Tx, uint32) {
	t.Helper()
	ctx := context.Background()
	conn, err := rig.Database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for %s: %v", what, err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		conn.Release()
		t.Fatalf("begin %s: %v", what, err)
	}
	testcleanup.Add(t, func() {
		_ = tx.Rollback(ctx)
		conn.Release()
	})
	return tx, conn.Conn().PgConn().PID()
}

func (rig *AncestryRig) Behind(t *testing.T, holder pgx.Tx, pid uint32, what, meet string, call func(ctx context.Context) error) <-chan error {
	t.Helper()
	ctx := context.Background()
	answered := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		answered <- call(ctx)
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, what+" to return before its transaction ends", returned)
	})
	answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered)
	if early {
		t.Errorf("%s answered (%v) without waiting on the guard of %s's stripe", what, answer, meet)
		replay := make(chan error, 1)
		replay <- answer
		return replay
	}
	var waiting bool
	if err := holder.QueryRow(ctx, `
		select exists (
			select 1 from pg_locks
			where pid = $1 and not granted and locktype = 'advisory' and objsubid = 2
			  and classid = hashtext($2)::oid and objid = user_agent_unread_stripe($3::uuid)::oid
		)`, pid, UnreadGuardClass, rig.Id(meet)).Scan(&waiting); err != nil {
		t.Fatalf("read what %s waits for: %v", what, err)
	}
	if !waiting {
		waits, err := storetest.LockWaitsOf(ctx, holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("%s waits for %s, not for the guard of %s's stripe", what, waits, meet)
	}
	return answered
}

type UnreadDebt struct {
	Pairs, Seeds, Parents, Kept []string
	Owing                       string
}

func ReadUnreadDebt(t *testing.T, tx pgx.Tx) UnreadDebt {
	t.Helper()
	read := func(what, statement string) []string {
		var rows []string
		if err := tx.QueryRow(context.Background(), statement).Scan(&rows); err != nil {
			t.Fatalf("read the transaction's %s: %v", what, err)
		}
		return rows
	}
	var owing string
	if err := tx.QueryRow(context.Background(), `select coalesce(current_setting('dispatch.kept_values_owed', true), '')`).Scan(&owing); err != nil {
		t.Fatalf("read the transaction's owing mark: %v", err)
	}
	return UnreadDebt{
		Owing: owing,
		Pairs: read("owed pairs", `
			select coalesce(array_agg(o.login || '/' || o.session_id order by o.login, o.session_id), '{}')
			  from pg_temp.user_agent_unread_owed o`),
		Seeds: read("seeds", `
			select coalesce(array_agg(format('%s %s %s %s', s.seed, s.reader, s.exclusive_guard, s.old_view)
			                          order by s.seed, s.reader, s.exclusive_guard, s.old_view), '{}')
			  from pg_temp.user_agent_unread_seeds s`),
		Parents: read("saved old parents", `
			select coalesce(array_agg(format('%s %s %s', p.node, p.parent, p.inserted) order by p.node), '{}')
			  from pg_temp.user_agent_unread_parents p`),
		Kept: read("kept rows", `
			select coalesce(array_agg(format('%s/%s=%s', k.login, k.session_id, k.unread) order by k.login, k.session_id), '{}')
			  from user_agent_unread k`),
	}
}

//go:build unix

package accesslist

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const crew = `with crew as (insert into access_groups (name, owner) values ('crew', 'olga@example.test') returning name),
		members as (insert into access_group_members (group_name, person) select name, person from crew, unnest(array['ana@example.test', 'quinn@example.test']) person)
	insert into project_access (project_key, principal_kind, principal, added_by) select 'KITE', 'group', name, '{}' from crew`

func (r *rig) shortenIdle(t *testing.T, to string) {
	t.Helper()
	var definition string
	require.NoError(t, r.database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('access_list_bound_idle()'::regprocedure)`).Scan(&definition))
	shorter := strings.Replace(definition, "'60 seconds'", "'"+to+"'", 1)
	require.NotEqual(t, definition, shorter)
	r.exec(t, shorter)
}

func requireSoon(t *testing.T, what string, write func() error) {
	t.Helper()
	ended := make(chan error, 1)
	began := time.Now()
	go func() { ended <- write() }()
	err, answered := testwait.Within(ended, 5*time.Second)
	require.True(t, answered, "%s: no answer after 5 seconds", what)
	require.NoError(t, err, what)
	require.Less(t, time.Since(began), time.Second, what)
}

func TestARemovalDoesNotWaitForNATS(t *testing.T) {
	t.Parallel()
	for _, step := range []struct{ name, subject string }{{"while the pass reads the list outside", leaderRead}, {"while the pass writes the list outside", listSubject}} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			held, other := r.newServer(t, nil), r.newServer(t, nil)
			require.NoError(t, held.pass(t.Context()))
			held.waits.read, held.waits.write = time.Minute, time.Minute
			r.write(t, list("KITE", ana))
			withheld := held.nats.Withhold(step.subject, "")
			ctx, stop := context.WithCancel(t.Context())
			ended := make(chan error, 1)
			go func() { ended <- held.pass(ctx) }()
			testwait.Receive(t, "the pass to wait for NATS", withheld.Held())
			requireSoon(t, "a removal while NATS does not answer", func() error { return writeOn(t.Context(), other.store, unlist("KITE", ana)) })
			stop()
			require.Error(t, testwait.Receive(t, "the held pass to end", ended))
		})
	}
}

func TestATransactionLeftOpenHoldsUpNobodyAndIsEnded(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.exec(t, crew)
	r.shortenIdle(t, "3 seconds")
	server, follower := r.newServer(t, nil), r.follower(t)
	server.run(t)
	follower.ask(t, server)
	require.True(t, follower.list.Sees(quinn, "KITE"))

	open, err := r.database.Pool.Begin(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = open.Rollback(context.Background()) })
	_, err = open.Exec(t.Context(), `delete from access_group_members where person = $1`, ana)
	require.NoError(t, err)
	left := time.Now()

	requireSoon(t, "a change beside an open transaction", func() error { return writeOn(t.Context(), r.database, list("KITE", pavel)) })
	asked := make(chan error, 1)
	go func() {
		_, err := server.Answer(context.Background(), accesswire.NewQuestion(follower.record))
		asked <- err
	}()
	testwait.Eventually(t, "the pass to want the lock of the lists", func() bool {
		return r.count(t, `select count(*) from pg_stat_activity where datname = current_database() and state <> 'idle' and query like '%try%dispatch-access-lists%' and pid <> pg_backend_pid()`) > 0
	})
	requireSoon(t, "a removal beside an open transaction and a pass that wants the lock", func() error {
		return writeOn(t.Context(), r.database, func(ctx context.Context, tx pgx.Tx, _ *events.Broker) error {
			_, err := tx.Exec(ctx, `delete from access_group_members where person = $1`, quinn)
			return err
		})
	})
	require.ErrorIs(t, testwait.Receive(t, "the answer to the question", asked), ErrLocked)

	testwait.Eventually(t, "the follower's answer after the database has ended the transaction", func() bool {
		_, err := server.Answer(t.Context(), accesswire.NewQuestion(follower.record))
		return err == nil
	})
	require.Greater(t, time.Since(left), 2*time.Second)
	require.Less(t, time.Since(left), 13*time.Second)
	follower.ask(t, server)
	require.False(t, follower.list.Sees(quinn, "KITE"), "the removal beside the open transaction")
	require.True(t, follower.list.Sees(ana, "KITE"), "the open transaction's own removal did not happen")
	require.True(t, follower.list.Sees(pavel, "KITE"))
	require.Contains(t, server.logs.String(), "a change of access has no number yet")
	require.NotContains(t, server.logs.String(), "example.test", "a line names a person")
}

func TestARemovalIsNumberedWhileAnotherWriteWaitsForALock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, waits string
		hold        func(context.Context, pgx.Tx) error
		write       func(context.Context, pgx.Tx, *events.Broker) error
	}{
		{"of its project", "%owner_lock%", func(ctx context.Context, tx pgx.Tx) error {
			return store.LockOwner(ctx, tx, store.ProjectOwner("LARK"))
		}, list("LARK", nora)},
		{"of a person's sessions", "%" + accessrule.SessionOwnerLock + "%", func(ctx context.Context, tx pgx.Tx) error {
			return accessrule.LockSessionOwners(ctx, tx, []string{quinn})
		}, unlist("LARK", quinn)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.write(t, list("KITE", ana))
			r.write(t, list("LARK", quinn))
			server, follower := r.newServer(t, nil), r.follower(t)
			server.run(t)
			follower.ask(t, server)
			require.True(t, follower.list.Sees(ana, "KITE"))
			before := follower.record.Number()

			holder, err := r.database.Pool.Begin(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			require.NoError(t, row.hold(t.Context(), holder))
			written := make(chan error, 1)
			go func() { written <- writeOn(context.Background(), r.database, row.write) }()
			testwait.Eventually(t, "the write on LARK to wait for the held lock", func() bool {
				waiting, err := storetest.CountLockWaits(t.Context(), r.database, row.waits)
				require.NoError(t, err)
				return waiting == 1
			})

			r.write(t, unlist("KITE", ana))
			require.Equal(t, accesswire.NewList, follower.ask(t, server))
			require.False(t, follower.list.Sees(ana, "KITE"), "the removal on KITE")
			require.Greater(t, follower.record.Number(), before)
			require.Empty(t, written, "the write on LARK ended while the lock was held")

			require.NoError(t, holder.Rollback(t.Context()))
			require.NoError(t, testwait.Receive(t, "the write on LARK once the lock is free", written))
			require.Equal(t, accesswire.NewList, follower.ask(t, server))
		})
	}
}

type halt struct {
	at       string
	after    bool
	once     sync.Once
	reached  chan struct{}
	released chan struct{}
}

func newHalt(at string, after bool) *halt {
	return &halt{at: at, after: after, reached: make(chan struct{}), released: make(chan struct{})}
}

type haltedStatement struct{}

func (h *halt) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, h.at) {
		if h.after {
			return context.WithValue(ctx, haltedStatement{}, true)
		}
		h.stop()
	}
	return ctx
}

func (h *halt) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(haltedStatement{}) != nil {
		h.stop()
	}
}

func (h *halt) stop() {
	h.once.Do(func() {
		close(h.reached)
		<-h.released
	})
}

func TestAPassThatHangsWithTheLockOfTheListsIsEnded(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.shortenIdle(t, "2 seconds")
	halted := newHalt("insert into access_lists", false)
	hung, other := r.newServer(t, halted), r.newServer(t, nil)
	ended := make(chan error, 1)
	go func() { ended <- hung.pass(context.Background()) }()
	t.Cleanup(sync.OnceFunc(func() { close(halted.released); <-ended }))
	testwait.Receive(t, "the pass to hold the lock alone", halted.reached)
	began := time.Now()
	require.NoError(t, writeOn(t.Context(), other.store, unlist("KITE", ana)))
	require.Less(t, time.Since(began), 12*time.Second)
	testwait.Eventually(t, "the other server's pass", func() bool { return other.pass(t.Context()) == nil })
	r.requireStands(t)
}

func TestAFollowerHasARemovalOnAnotherServerWithinFourSeconds(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.write(t, list("KITE", ana))
	asked, other, follower := r.newServer(t, nil), r.newServer(t, nil), r.follower(t)
	asked.waits.gap = defaultWaits.gap
	asked.run(t)
	other.run(t)
	follower.ask(t, asked)
	require.True(t, follower.list.Sees(ana, "KITE"))
	require.NoError(t, writeOn(t.Context(), other.store, unlist("KITE", ana)))
	removed := time.Now()
	require.Equal(t, accesswire.NewList, follower.ask(t, asked))
	require.False(t, follower.list.Sees(ana, "KITE"))
	require.Less(t, time.Since(removed), 4*time.Second-accesswire.MaxWait, "a follower asks again after MaxWait")
}

func TestAQuestionIsAnsweredFromWhatTheDatabaseHoldsAfterItArrived(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.write(t, list("KITE", ana))
	first := r.newServer(t, nil)
	require.NoError(t, first.pass(t.Context()))
	slow := newHalt("jsonb_build_object", true)
	server := r.newServer(t, slow)
	server.run(t)
	testwait.Receive(t, "the slow pass to have read the database", slow.reached)
	r.write(t, unlist("KITE", ana))
	follower := r.follower(t)
	question := accesswire.NewQuestion(accesswire.Record{})
	answered := make(chan accesswire.Answer, 1)
	go func() {
		answer, err := server.Answer(context.Background(), question)
		if err == nil {
			answered <- answer
		}
	}()
	testwait.Eventually(t, "the question to wait", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.asked) == 1
	})
	close(slow.released)
	verdict, err := follower.keys.Judge(question, testwait.Receive(t, "the answer", answered), accesswire.Record{})
	require.NoError(t, err)
	require.False(t, verdict.List.Sees(ana, "KITE"), "the answer is older than the question")
}

func TestAQuestionToAServerThatStopsIsRefusedAsThat(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	halted := newHalt("jsonb_build_object", false)
	server := r.newServer(t, halted)
	refused := make(chan error, 1)
	go func() {
		_, err := server.Answer(context.Background(), accesswire.NewQuestion(accesswire.Record{}))
		refused <- err
	}()
	testwait.Eventually(t, "the question to wait", func() bool {
		server.mu.Lock()
		defer server.mu.Unlock()
		return len(server.asked) == 1
	})
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- server.pass(ctx) }()
	testwait.Receive(t, "the pass to have taken the question", halted.reached)
	stop()
	close(halted.released)
	require.ErrorIs(t, testwait.Receive(t, "the refusal", refused), ErrStopped)
	require.Error(t, testwait.Receive(t, "the pass to end", ended))
}

func TestANewKeySignsTheListOutsideAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	before := r.newServer(t, nil)
	stop := before.run(t)
	old := r.follower(t)
	old.ask(t, before)
	testwait.Eventually(t, "the list outside under the old key", func() bool { return r.outside(t).Record.Number() == old.record.Number() })
	stop()
	was := r.key
	r.key = newKey(t)
	after := r.newServer(t, nil, func(config *Config) { config.OldKeys = append(config.OldKeys, &was.PublicKey) })
	after.run(t)
	both, err := accesswire.NewKeys(&was.PublicKey, &r.key.PublicKey)
	require.NoError(t, err)
	old.keys = both
	require.Equal(t, accesswire.Current, old.ask(t, after))
	current, err := accesswire.NewKeys(&r.key.PublicKey)
	require.NoError(t, err)
	began := time.Now()
	testwait.Eventually(t, "the list outside under the new key", func() bool { return current.VerifyRecord(r.outside(t).Record) == nil })
	require.Less(t, time.Since(began), 10*time.Second)
	require.Equal(t, old.record.Number(), r.outside(t).Record.Number())
	require.Equal(t, 1, r.count(t, `select count(*) from access_lists`))
	after.requireNoAlert(t)
}

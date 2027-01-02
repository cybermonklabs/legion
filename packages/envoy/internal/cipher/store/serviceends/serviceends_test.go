package serviceends_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	podUID       = "0f7c1c0e-1111-4222-8333-444455556666"
	otherPod     = "0f7c1c0e-1111-4222-8333-777788889999"
	podsAccount  = "system:serviceaccount:example-ns:example-reader"
	account      = "example-machine@example-project.iam.gserviceaccount.com"
	otherAccount = "example-other@example-project.iam.gserviceaccount.com"
	skew         = time.Minute
)

var cutoff = time.Date(2026, time.March, 4, 5, 6, 7, 600_000_000, time.UTC)

func fixture(t *testing.T) serviceends.Store {
	t.Helper()
	return serviceends.Store{Pool: storetest.Open(t).Pool}
}

func begin(t *testing.T, s serviceends.Store) pgx.Tx {
	t.Helper()
	tx, err := s.Pool.BeginTx(testwait.Context(t), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func beginWithoutWaiting(t *testing.T, s serviceends.Store) pgx.Tx {
	t.Helper()
	tx := begin(t, s)
	_, err := tx.Exec(t.Context(), `set local lock_timeout = '1ms'`)
	require.NoError(t, err)
	return tx
}

func end(kind, record, reason string) serviceends.End {
	return serviceends.End{Kind: kind, Record: record, Reason: reason, By: "system:serviceaccount:envoy-operator:envoy-operator"}
}

func endedAtCutoff(t *testing.T, s serviceends.Store, kind, record string) {
	t.Helper()
	_, err := s.Pool.Exec(t.Context(), `insert into service_ends (kind, record, ended_at, reason, ended_by) values ($1, $2, $3, 'its token leaked', 'operator')`, kind, record, cutoff)
	require.NoError(t, err)
}

func awaitBehind[A any](t *testing.T, s serviceends.Store, holder pgx.Tx, call string, answered <-chan A) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "it waits for the lock of the other transaction", call, answered, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, s.Pool, holder.Conn().PgConn().PID())
		return waiting, len(waiting) > 0
	})
}

func TestAnEndedPodIsRefusedForEverAndAnAccountUntilItHasANewerToken(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	for _, ended := range [][2]string{{serviceends.KindPod, podUID}, {serviceends.KindAccount, account}, {serviceends.KindPod, ""}, {serviceends.KindAccount, ""}} {
		endedAtCutoff(t, s, ended[0], ended[1])
	}
	rows := []struct {
		name   string
		origin serviceends.Origin
		ended  bool
	}{
		{"an ended pod before the end", serviceends.Origin{Pod: podUID, Account: podsAccount, Issued: cutoff.Add(-time.Hour)}, true},
		{"an ended pod after the end", serviceends.Origin{Pod: podUID, Account: podsAccount, Issued: cutoff.Add(48 * time.Hour)}, true},
		{"another pod of its account", serviceends.Origin{Pod: otherPod, Account: podsAccount, Issued: cutoff.Add(-time.Hour)}, false},
		{"a token without the uid of its pod", serviceends.Origin{Account: podsAccount, Issued: cutoff.Add(-time.Hour)}, false},
		{"an ended account before the end", serviceends.Origin{Account: account, Issued: cutoff.Add(-time.Hour)}, true},
		{"an ended account in the second of the end", serviceends.Origin{Account: account, Issued: cutoff.Truncate(time.Second)}, true},
		{"an ended account in the next second", serviceends.Origin{Account: account, Issued: cutoff.Truncate(time.Second).Add(time.Second)}, false},
		{"an ended account without an issue time", serviceends.Origin{Account: account}, true},
		{"another account", serviceends.Origin{Account: otherAccount, Issued: cutoff.Add(-time.Hour)}, false},
		{"a machine login from before the end", serviceends.LoginOrigin(account, "", cutoff.Add(time.Hour), skew), true},
		{"a machine login with a token of the skew after the end", serviceends.LoginOrigin(account, "", cutoff.Add(skew+time.Hour), skew), true},
		{"a machine login with a token of 61 seconds after the end", serviceends.LoginOrigin(account, "", cutoff.Add(61*time.Second+time.Hour), skew), false},
		{"a login that a person approved", serviceends.LoginOrigin("", "", cutoff, skew), false},
	}
	var origins []serviceends.Origin
	for _, row := range rows {
		origins = append(origins, row.origin)
	}
	together, err := s.Ended(t.Context(), origins...)
	require.NoError(t, err)
	require.Len(t, together, len(rows))
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.ended, together[i], "the answer beside the others")
			err := serviceends.Admit(t.Context(), begin(t, s), serviceends.Origin{Pod: otherPod}, row.origin)
			if row.ended {
				require.ErrorIs(t, err, serviceends.ErrEnded)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestAPodKeepsItsFirstEndAndAnAccountItsLast(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	for _, row := range []struct{ kind, record, kept string }{
		{serviceends.KindPod, podUID, "its token leaked"},
		{serviceends.KindAccount, account, "a repeat"},
	} {
		endedAtCutoff(t, s, row.kind, row.record)
		tx := begin(t, s)
		at, err := serviceends.StoreEnd(t.Context(), tx, end(row.kind, row.record, "a repeat"))
		require.NoError(t, err)
		require.NoError(t, tx.Commit(t.Context()))
		require.Equal(t, row.kind == serviceends.KindPod, at.Equal(cutoff), "the second end of a %s counts from %s, and its first one from %s", row.kind, at, cutoff)

		var stored time.Time
		var reason string
		require.NoError(t, s.Pool.QueryRow(t.Context(), `select ended_at, reason from service_ends where kind = $1`, row.kind).Scan(&stored, &reason))
		require.True(t, stored.Equal(at), "the answer is %s and the row holds %s", at, stored)
		require.Equal(t, row.kept, reason)
	}
}

func TestTheTimeOfAnEndIsTheZeroTimeWhereNothingEnded(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	for _, row := range []struct{ kind, record, other string }{
		{serviceends.KindPod, podUID, otherPod},
		{serviceends.KindAccount, account, otherAccount},
	} {
		endedAtCutoff(t, s, row.kind, row.record)
		at, err := s.EndedAt(t.Context(), row.kind, row.record)
		require.NoError(t, err)
		require.True(t, at.Equal(cutoff), "the end of the %s counts from %s, want %s", row.kind, at, cutoff)
		at, err = s.EndedAt(t.Context(), row.kind, row.other)
		require.NoError(t, err)
		require.True(t, at.IsZero(), "another %s counts as ended from %s", row.kind, at)
	}

	_, err := s.Pool.Exec(t.Context(), `update service_ends set ended_at = 'infinity'`)
	require.NoError(t, err)
	_, err = s.EndedAt(t.Context(), serviceends.KindPod, podUID)
	require.Error(t, err, "a row that cannot be read is not the absence of one")
}

func TestAnEndAndARightWaitForEachOther(t *testing.T) {
	t.Parallel()
	issued := time.Now().Add(-time.Minute)
	for _, row := range []struct {
		kind, record string
		origin       serviceends.Origin
	}{
		{serviceends.KindPod, podUID, serviceends.Origin{Pod: podUID, Account: podsAccount, Issued: issued}},
		{serviceends.KindAccount, account, serviceends.Origin{Account: account, Issued: issued}},
	} {
		t.Run(row.kind+"/the_end_first", func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			ending := begin(t, s)
			require.NoError(t, serviceends.LockEnd(t.Context(), ending, row.kind, row.record))
			_, err := serviceends.StoreEnd(t.Context(), ending, end(row.kind, row.record, "its token leaked"))
			require.NoError(t, err)

			writing := begin(t, s)
			admitted := make(chan error, 1)
			go func() {
				admitted <- serviceends.Admit(testwait.Context(t), writing, row.origin, serviceends.Origin{Pod: "zz-the-last-lock"})
			}()
			awaitBehind(t, s, ending, "the right", admitted)
			require.NoError(t, serviceends.Admit(t.Context(), beginWithoutWaiting(t, s),
				serviceends.Origin{Pod: otherPod, Account: podsAccount}, serviceends.Origin{Account: otherAccount}), "an end holds up another pod or account")
			beside := beginWithoutWaiting(t, s)
			if row.kind == serviceends.KindPod {
				require.NoError(t, serviceends.LockEnd(t.Context(), beside, serviceends.KindPod, "zz-the-last-lock"), "a right that waits for its first lock holds a later one")
			}
			require.NoError(t, beside.Rollback(t.Context()))

			require.NoError(t, ending.Commit(t.Context()))
			require.ErrorIs(t, testwait.Receive(t, "the right that waited for the end", admitted), serviceends.ErrEnded)
		})
		t.Run(row.kind+"/the_right_first", func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			writing := begin(t, s)
			require.NoError(t, serviceends.Admit(t.Context(), writing, row.origin))
			beside := beginWithoutWaiting(t, s)
			require.NoError(t, serviceends.Admit(t.Context(), beside, row.origin), "one right waits for another of the same pod or account")
			require.NoError(t, beside.Commit(t.Context()))

			_, err := serviceends.StoreEnd(t.Context(), beginWithoutWaiting(t, s), end(row.kind, row.record, "its token leaked"))
			require.NoError(t, err, "a right that is being written keeps the end from being stored")
			ending := begin(t, s)
			locked := make(chan error, 1)
			go func() { locked <- serviceends.LockEnd(testwait.Context(t), ending, row.kind, row.record) }()
			awaitBehind(t, s, writing, "the end", locked)
			require.NoError(t, writing.Commit(t.Context()))
			require.NoError(t, testwait.Receive(t, "the end that waited for the right", locked))
		})
	}
}

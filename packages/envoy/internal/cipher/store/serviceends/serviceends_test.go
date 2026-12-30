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
	by           = "system:serviceaccount:envoy-operator:envoy-operator"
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

func end(kind, record string, at time.Time) serviceends.End {
	return serviceends.End{Kind: kind, Record: record, Reason: "its token leaked", By: by, At: at}
}

func storeEnd(t *testing.T, s serviceends.Store, end serviceends.End) time.Time {
	t.Helper()
	tx := begin(t, s)
	at, err := serviceends.StoreEnd(t.Context(), tx, end)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	return at
}

func awaitBehind[A any](t *testing.T, s serviceends.Store, holder pgx.Tx, call string, answered <-chan A) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "it waits for the lock of the other transaction", call, answered, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, s.Pool, holder.Conn().PgConn().PID())
		return waiting, len(waiting) > 0
	})
}

func isEnded(t *testing.T, s serviceends.Store, origin serviceends.Origin) bool {
	t.Helper()
	ended, err := s.Ended(t.Context(), origin)
	require.NoError(t, err)
	require.Len(t, ended, 1)
	return ended[0]
}

func TestAnEndedPodIsRefusedForEverAndAnAccountUntilItHasANewerToken(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	storeEnd(t, s, end(serviceends.KindPod, podUID, cutoff))
	storeEnd(t, s, end(serviceends.KindAccount, account, cutoff))
	storeEnd(t, s, end(serviceends.KindPod, "", cutoff))
	storeEnd(t, s, end(serviceends.KindAccount, "", cutoff))
	rows := []struct {
		name   string
		origin serviceends.Origin
		ended  bool
	}{
		{"an ended pod before the end", serviceends.Origin{Pod: podUID, Account: podsAccount, Issued: cutoff.Add(-time.Hour)}, true},
		{"an ended pod at the end", serviceends.Origin{Pod: podUID, Account: podsAccount, Issued: cutoff}, true},
		{"an ended pod after the end", serviceends.Origin{Pod: podUID, Account: podsAccount, Issued: cutoff.Add(48 * time.Hour)}, true},
		{"another pod of its account", serviceends.Origin{Pod: otherPod, Account: podsAccount, Issued: cutoff.Add(-time.Hour)}, false},
		{"an ended account before the end", serviceends.Origin{Account: account, Issued: cutoff.Add(-time.Hour)}, true},
		{"an ended account at the end", serviceends.Origin{Account: account, Issued: cutoff}, true},
		{"an ended account after the end", serviceends.Origin{Account: account, Issued: cutoff.Add(time.Microsecond)}, false},
		{"an ended account in the second of the end", serviceends.Origin{Account: account, Issued: cutoff.Truncate(time.Second)}, true},
		{"an ended account in the next second", serviceends.Origin{Account: account, Issued: cutoff.Truncate(time.Second).Add(time.Second)}, false},
		{"an ended account without an issue time", serviceends.Origin{Account: account}, true},
		{"another account", serviceends.Origin{Account: otherAccount, Issued: cutoff.Add(-time.Hour)}, false},
		{"an account named as the pod", serviceends.Origin{Account: podUID, Issued: cutoff.Add(-time.Hour)}, false},
		{"a pod named as the account", serviceends.Origin{Pod: account, Issued: cutoff.Add(-time.Hour)}, false},
		{"a token without the uid of its pod", serviceends.Origin{Account: podsAccount, Issued: cutoff.Add(-time.Hour)}, false},
		{"a token without an account", serviceends.Origin{Pod: otherPod, Issued: cutoff.Add(-time.Hour)}, false},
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
			err := serviceends.Admit(t.Context(), begin(t, s), row.origin)
			if row.ended {
				require.ErrorIs(t, err, serviceends.ErrEnded)
			} else {
				require.NoError(t, err)
			}
		})
	}
	require.ErrorIs(t, serviceends.Admit(t.Context(), begin(t, s), serviceends.Origin{Pod: otherPod}, serviceends.Origin{Pod: podUID}), serviceends.ErrEnded,
		"the end of the second of two origins")
}

func TestAStoredTokenThatLacksItsIssueTimeIsOlderThanEveryEnd(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	storeEnd(t, s, end(serviceends.KindAccount, account, cutoff))
	for of, want := range map[string]bool{account: true, otherAccount: false} {
		var ended bool
		require.NoError(t, s.Pool.QueryRow(t.Context(), `select `+serviceends.EndedSQL("null::text", "stored.email", "stored.iat")+`
			from (select $1::text as email, null::timestamptz as iat) stored`, of).Scan(&ended))
		require.Equal(t, want, ended, of)
	}
}

func TestAPodKeepsItsFirstEndAndAnAccountItsLast(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	stored := func(kind string) (at time.Time, reason string) {
		t.Helper()
		require.NoError(t, s.Pool.QueryRow(t.Context(), `select ended_at, reason from service_ends where kind = $1`, kind).Scan(&at, &reason))
		return at, reason
	}
	again := func(kind, record, reason string, at time.Time) time.Time {
		t.Helper()
		repeated := end(kind, record, at)
		repeated.Reason = reason
		return storeEnd(t, s, repeated)
	}
	holds := func(kind string, want time.Time, wantReason string) {
		t.Helper()
		at, reason := stored(kind)
		require.True(t, at.Equal(want), "the %s ended at %s, want %s", kind, at, want)
		require.Equal(t, wantReason, reason)
	}

	require.True(t, again(serviceends.KindPod, podUID, "the first", cutoff).Equal(cutoff))
	require.True(t, again(serviceends.KindPod, podUID, "a repeat", time.Time{}).Equal(cutoff), "a pod's second end moved the time of its first one")
	holds(serviceends.KindPod, cutoff, "the first")
	earlier := cutoff.Add(-time.Hour)
	require.True(t, again(serviceends.KindPod, podUID, "an earlier one", earlier).Equal(earlier))
	holds(serviceends.KindPod, earlier, "an earlier one")

	between := serviceends.Origin{Account: account, Issued: cutoff.Add(time.Minute)}
	require.True(t, again(serviceends.KindAccount, account, "the first", cutoff).Equal(cutoff))
	require.False(t, isEnded(t, s, between))
	second := again(serviceends.KindAccount, account, "a repeat", time.Time{})
	require.True(t, second.After(between.Issued), "an account's second end left the time of its first one")
	require.True(t, isEnded(t, s, between), "the second end refuses no token from between the two")
	require.True(t, again(serviceends.KindAccount, account, "an older one", earlier).Equal(second), "an older end replaced a later one")
	holds(serviceends.KindAccount, second, "a repeat")
}

func eachKind(t *testing.T, run func(t *testing.T, kind, record string, origin serviceends.Origin)) {
	issued := time.Now().Add(-time.Minute)
	t.Run("pod", func(t *testing.T) {
		t.Parallel()
		run(t, serviceends.KindPod, podUID, serviceends.Origin{Pod: podUID, Account: podsAccount, Issued: issued})
	})
	t.Run("account", func(t *testing.T) {
		t.Parallel()
		run(t, serviceends.KindAccount, account, serviceends.Origin{Account: account, Issued: issued})
	})
}

func TestARightThatWaitsForAnEndIsRefused(t *testing.T) {
	t.Parallel()
	eachKind(t, func(t *testing.T, kind, record string, origin serviceends.Origin) {
		s := fixture(t)
		ending := begin(t, s)
		_, err := serviceends.StoreEnd(t.Context(), ending, end(kind, record, time.Time{}))
		require.NoError(t, err)

		writing := begin(t, s)
		admitted := make(chan error, 1)
		go func() { admitted <- serviceends.Admit(testwait.Context(t), writing, origin) }()
		awaitBehind(t, s, ending, "the right", admitted)
		require.NoError(t, serviceends.Admit(t.Context(), beginWithoutWaiting(t, s),
			serviceends.Origin{Pod: otherPod, Account: podsAccount}, serviceends.Origin{Account: otherAccount}), "an end holds up another pod or account")

		require.NoError(t, ending.Commit(t.Context()))
		require.ErrorIs(t, testwait.Receive(t, "the right that waited for the end", admitted), serviceends.ErrEnded)
	})
}

func TestAnEndWaitsForEachRightThatIsBeingWritten(t *testing.T) {
	t.Parallel()
	eachKind(t, func(t *testing.T, kind, record string, origin serviceends.Origin) {
		s := fixture(t)
		writing := begin(t, s)
		require.NoError(t, serviceends.Admit(t.Context(), writing, origin))
		beside := beginWithoutWaiting(t, s)
		require.NoError(t, serviceends.Admit(t.Context(), beside, origin), "one right waits for another of the same pod or account")
		require.NoError(t, beside.Commit(t.Context()))

		type answer struct {
			at  time.Time
			err error
		}
		ending := begin(t, s)
		ended := make(chan answer, 1)
		go func() {
			at, err := serviceends.StoreEnd(testwait.Context(t), ending, end(kind, record, time.Time{}))
			ended <- answer{at, err}
		}()
		awaitBehind(t, s, writing, "the end", ended)
		var written time.Time
		require.NoError(t, writing.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&written))
		require.NoError(t, writing.Commit(t.Context()))

		got := testwait.Receive(t, "the end that waited for the right", ended)
		require.NoError(t, got.err)
		require.False(t, got.at.Before(written), "the end counts from %s, before the right that it waited for was written at %s", got.at, written)
		require.NoError(t, ending.Commit(t.Context()))
		require.True(t, isEnded(t, s, origin))
	})
}

func TestTheLocksOfSeveralOriginsAreTakenInOneOrder(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	ending := begin(t, s)
	_, err := serviceends.StoreEnd(t.Context(), ending, end(serviceends.KindPod, podUID, time.Time{}))
	require.NoError(t, err)

	writing := begin(t, s)
	admitted := make(chan error, 1)
	go func() {
		admitted <- serviceends.Admit(testwait.Context(t), writing, serviceends.Origin{Account: account}, serviceends.Origin{Pod: otherPod}, serviceends.Origin{Pod: podUID})
	}()
	awaitBehind(t, s, ending, "the right", admitted)
	for _, later := range []serviceends.End{end(serviceends.KindPod, otherPod, time.Time{}), end(serviceends.KindAccount, account, time.Time{})} {
		beside := beginWithoutWaiting(t, s)
		_, err := serviceends.StoreEnd(t.Context(), beside, later)
		require.NoError(t, err, "a right that waits for its first lock holds a later one, of the %s %s", later.Kind, later.Record)
		require.NoError(t, beside.Rollback(t.Context()))
	}
	require.NoError(t, ending.Commit(t.Context()))
	require.ErrorIs(t, testwait.Receive(t, "the right that waited for the end", admitted), serviceends.ErrEnded)
}

func TestTwoEndsAtOnceCountEachEnrollmentOnce(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	first := begin(t, s)
	at, err := serviceends.StoreEnd(t.Context(), first, end(serviceends.KindPod, podUID, time.Time{}))
	require.NoError(t, err)
	total, err := serviceends.AddEnrollments(t.Context(), first, end(serviceends.KindPod, podUID, time.Time{}), 2)
	require.NoError(t, err)
	require.EqualValues(t, 2, total)

	beside := beginWithoutWaiting(t, s)
	for _, other := range []serviceends.End{end(serviceends.KindPod, otherPod, time.Time{}), end(serviceends.KindAccount, account, time.Time{})} {
		_, err := serviceends.StoreEnd(t.Context(), beside, other)
		require.NoError(t, err, "the end of the %s %s waits for another one", other.Kind, other.Record)
	}
	total, err = serviceends.AddEnrollments(t.Context(), beside, end(serviceends.KindPod, otherPod, time.Time{}), 5)
	require.NoError(t, err)
	require.EqualValues(t, 5, total)
	require.NoError(t, beside.Commit(t.Context()))

	type answer struct {
		at    time.Time
		total int64
		err   error
	}
	second := begin(t, s)
	repeated := make(chan answer, 1)
	go func() {
		var got answer
		if got.at, got.err = serviceends.StoreEnd(testwait.Context(t), second, end(serviceends.KindPod, podUID, time.Time{})); got.err == nil {
			got.total, got.err = serviceends.AddEnrollments(testwait.Context(t), second, end(serviceends.KindPod, podUID, time.Time{}), 1)
		}
		repeated <- got
	}()
	awaitBehind(t, s, first, "the same end a second time", repeated)
	require.NoError(t, first.Commit(t.Context()))
	got := testwait.Receive(t, "the same end a second time", repeated)
	require.NoError(t, got.err)
	require.True(t, got.at.Equal(at), "the second of two ends at once moved the pod's first one")
	require.EqualValues(t, 3, got.total)
	require.NoError(t, second.Commit(t.Context()))
}

func TestAMachineLoginIsJudgedByWhenItRunsOut(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	storeEnd(t, s, end(serviceends.KindPod, podUID, cutoff))
	storeEnd(t, s, end(serviceends.KindAccount, account, cutoff))
	for _, row := range []struct {
		name         string
		account, pod string
		made         time.Time
		life         time.Duration
		ended        bool
	}{
		{"with a token of a second after the end", account, "", cutoff.Add(time.Second), time.Hour, true},
		{"with a token of the skew after the end", account, "", cutoff.Add(skew), time.Hour, true},
		{"with a token of 61 seconds after the end", account, "", cutoff.Add(61 * time.Second), time.Hour, false},
		{"with a newer token of a shorter life", account, "", cutoff.Add(10 * time.Minute), 30 * time.Minute, true},
		{"of another account", otherAccount, "", cutoff.Add(-time.Hour), time.Hour, false},
		{"of the ended pod", "", podUID, cutoff.Add(48 * time.Hour), time.Hour, true},
		{"of another pod", "", otherPod, cutoff.Add(-time.Hour), time.Hour, false},
		{"that a person approved", "", "", cutoff.Add(-time.Hour), time.Hour, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.ended, isEnded(t, s, serviceends.LoginOrigin(row.account, row.pod, row.made.Add(row.life), skew)))
		})
	}
}

func TestEndsAnswersEachPodAndEachAccountAsItIsStored(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	stored, err := s.Ends(t.Context())
	require.NoError(t, err)
	require.Empty(t, stored)
	want := []serviceends.End{
		end(serviceends.KindPod, podUID, cutoff),
		end(serviceends.KindPod, otherPod, cutoff.Add(time.Second)),
		end(serviceends.KindAccount, account, cutoff.Add(time.Minute)),
	}
	want[1].Reason, want[1].By = "another reason", "another operator"
	for _, end := range want {
		storeEnd(t, s, end)
	}
	stored, err = s.Ends(t.Context())
	require.NoError(t, err)
	for i := range stored {
		stored[i].At = stored[i].At.UTC()
	}
	require.Equal(t, want, stored)
}

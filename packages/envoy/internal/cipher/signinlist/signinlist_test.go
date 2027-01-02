package signinlist_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	cutrows "github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends"
	"github.com/sjawhar/envoy/signinends/signinendstest"
	"github.com/sjawhar/envoy/testpool"
)

const source = "example-signin"

func storeAt(t *testing.T, dsn string) signinlist.Store {
	t.Helper()
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	pool, err := testpool.NewPool(t.Context(), dsn)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return signinlist.Store{Pool: pool, Schema: parsed.Query().Get("search_path"), Source: source}
}

func exec(t *testing.T, s signinlist.Store, sql string, args ...any) {
	t.Helper()
	_, err := s.Pool.Exec(t.Context(), sql, args...)
	require.NoError(t, err)
}

func value[T any](t *testing.T, s signinlist.Store, sql string, args ...any) T {
	t.Helper()
	var got T
	require.NoError(t, s.Pool.QueryRow(t.Context(), sql, args...).Scan(&got))
	return got
}

func read(t *testing.T, s signinlist.Store, client signinends.Client) error {
	t.Helper()
	ctx := testwait.Context(t)
	start, _, err := s.Start(ctx)
	require.NoError(t, err)
	_, err = signinends.Reader{Client: client}.Read(ctx, start, s.Apply)
	return err
}

func following(t *testing.T, s signinlist.Store, client signinends.Client) {
	t.Helper()
	for range 2 {
		require.NoError(t, read(t, s, client))
	}
	require.Positive(t, standing(t, s).Left)
}

func standing(t *testing.T, s signinlist.Store, records ...signinlist.Record) signinlist.Standing {
	t.Helper()
	got, err := s.StandingTogether(1)(testwait.Context(t), append(records, signinlist.Record{}))
	require.NoError(t, err)
	return got
}

func cuts(t *testing.T, s signinlist.Store) []string {
	t.Helper()
	return value[[]string](t, s, `select coalesce(array_agg(kind || ' ' || record || ' ' || cause order by number), '{}') from nats_cuts where kind <> $1`, signinlist.LabelKind)
}

// stops is how many times each connection of the list was to be cut.
func stops(t *testing.T, s signinlist.Store) int {
	t.Helper()
	return value[int](t, s, `select count(*) from nats_cuts where kind = $1 and record = $2 and cause = $3`, signinlist.LabelKind, source, signinlist.Cause)
}

func stored(t *testing.T, s signinlist.Store) string {
	t.Helper()
	return value[string](t, s, `select jsonb_build_array(
		(select jsonb_agg(p order by source) from signin_list_positions p),
		(select jsonb_agg(p order by source, history, number) from signin_list_seen p),
		(select jsonb_agg(e order by kind, record) from signin_list_ends e),
		(select jsonb_agg(c order by number) from nats_cuts c))::text`)
}

func ends(numbers ...int64) []signinends.Entry {
	var all []signinends.Entry
	for _, number := range numbers {
		all = append(all, signinends.Entry{
			Number: number, ID: fmt.Sprintf("h1-%d", number), Time: time.Now(), Kind: "token", RecordID: fmt.Sprintf("token-%d", number),
		})
	}
	return all
}

func TestOnlyAConfirmationAfterTheWholeListLetsAnybodyIn(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	service.End("token", "token-1")
	service.End("credential", "credential-2")
	service.End("token", "token-3")
	require.Equal(t, signinlist.Standing{}, standing(t, s, signinlist.Record{Kind: "token", ID: "token-1"}))

	require.NoError(t, read(t, s, service))
	require.Equal(t, signinlist.Standing{Ended: true}, standing(t, s, signinlist.Record{Kind: "token", ID: "token-1"}))
	require.LessOrEqual(t, standing(t, s).Left, time.Duration(0))
	require.Equal(t, []string{"token token-1 signin_list", "credential credential-2 signin_list", "token token-3 signin_list"}, cuts(t, s))
	_, confirmed, err := s.Start(t.Context())
	require.NoError(t, err)
	require.Zero(t, confirmed)

	require.NoError(t, read(t, s, service))
	got := standing(t, s, signinlist.Record{Kind: "token", ID: "credential-2"}, signinlist.Record{Kind: "credential", ID: "token-1"})
	require.False(t, got.Ended, "the ID of a record of another kind")
	require.Greater(t, got.Left, 9*time.Minute)
	require.LessOrEqual(t, got.Left, signinlist.Contact)
	start, confirmed, err := s.Start(t.Context())
	require.NoError(t, err)
	require.Equal(t, service.Position(), start.Position)
	require.False(t, start.Broken)
	require.WithinDuration(t, start.Asked, confirmed, time.Minute)
	require.Contains(t, string(value[[]byte](t, s, `select state from signin_list_positions`)), "changes h1 3", "the proof of the position")
}

func TestASecondCopyWritesNothingOfAReplyTwice(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	one, two, service := storeAt(t, dsn), storeAt(t, dsn), signinendstest.New("h1")
	following(t, one, service)
	start, _, err := one.Start(t.Context())
	require.NoError(t, err)
	other, _, err := two.Start(t.Context())
	require.NoError(t, err)
	require.Equal(t, start.Position, other.Position)
	service.End("token", "token-1")
	service.End("credential", "credential-2")

	var applied, superseded atomic.Int32
	var copies sync.WaitGroup
	both := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(2)
	for copyOf, begins := range map[*signinlist.Store]signinends.Start{&one: start, &two: other} {
		copies.Go(func() {
			_, err := signinends.Reader{Client: service}.Read(t.Context(), begins, func(ctx context.Context, reply signinends.Reply) error {
				ready.Done()
				<-both
				return copyOf.Apply(ctx, reply)
			})
			switch {
			case err == nil:
				applied.Add(1)
			case errors.Is(err, signinlist.ErrSuperseded):
				superseded.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	ready.Wait()
	close(both)
	copies.Wait()
	require.Equal(t, []int32{1, 1}, []int32{applied.Load(), superseded.Load()}, "the copies that applied the reply, and those that found it applied")
	require.Equal(t, []string{"token token-1 signin_list", "credential credential-2 signin_list"}, cuts(t, one))
	require.Equal(t, 2, value[int](t, one, `select count(*) from signin_list_ends`))
}

func TestTwoCopiesThatReadTheWholeListFirstWriteNothingTwice(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	service := signinendstest.New("h1")
	for i := range 50 {
		service.End("token", fmt.Sprintf("token-%d", i+1))
	}
	var copies sync.WaitGroup
	for range 2 {
		s := storeAt(t, dsn)
		copies.Go(func() {
			start, _, err := s.Start(t.Context())
			if err == nil {
				_, err = signinends.Reader{Client: service}.Read(t.Context(), start, s.Apply)
			}
			if err != nil && !errors.Is(err, signinlist.ErrSuperseded) {
				t.Error(err)
			}
		})
	}
	copies.Wait()
	s := storeAt(t, dsn)
	require.Len(t, cuts(t, s), 50)
	require.Equal(t, 1, value[int](t, s, `select count(*) from signin_list_positions`))
}

func TestACopyWithAnOldPositionStoresNothing(t *testing.T) {
	t.Parallel()
	for _, step := range []signinends.Step{signinends.Seen, signinends.Current, signinends.Broken, signinends.Doubted, signinends.Whole, signinends.CaughtUp, signinends.Unknown} {
		for name, from := range map[string]signinends.Position{
			"none": {}, "an older number": {History: "h1", Number: 1, EntryID: "h1-1"},
			"another entry": {History: "h1", Number: 2, EntryID: "other"}, "another history": {History: "h0", Number: 2, EntryID: "h1-2"},
		} {
			if step == signinends.Current && from == (signinends.Position{}) {
				continue
			}
			t.Run(string(step)+" from "+name, func(t *testing.T) {
				t.Parallel()
				s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
				service.End("token", "token-1")
				service.End("token", "token-2")
				following(t, s, service)
				before := stored(t, s)
				start, _, err := s.Start(t.Context())
				require.NoError(t, err)
				reply := signinends.Reply{Step: step, Start: signinends.Start{Position: from, Asked: start.Asked}, Ends: ends(3)}
				switch step {
				case signinends.Current, signinends.CaughtUp:
					reply.Position, reply.Signed = signinends.Position{History: "h1", Number: 3, EntryID: "h1-3"}, []byte("signed")
				case signinends.Seen:
					reply.Ends, reply.Position = nil, signinends.Position{History: "h1", Number: 3, EntryID: "h1-3"}
				case signinends.Broken, signinends.Doubted:
					reply.Ends, reply.Why = nil, "a fault"
				}
				require.ErrorIs(t, s.Apply(t.Context(), reply), signinlist.ErrSuperseded)
				require.Equal(t, before, stored(t, s))
			})
		}
	}
}

func TestAnOlderRequestMovesNothing(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	following(t, s, service)
	older, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.NoError(t, read(t, s, service))
	before := stored(t, s)
	for _, reply := range []signinends.Reply{
		{Step: signinends.Current, Position: older.Position, Signed: []byte("older")},
		{Step: signinends.Broken, Why: "an alarm of an older request"},
		{Step: signinends.Doubted, Why: "an alarm of an older request"},
		{Step: signinends.Seen, Position: signinends.Position{History: "h1", Number: 9, EntryID: "h1-9"}},
	} {
		reply.Start = older
		require.ErrorIs(t, s.Apply(t.Context(), reply), signinlist.ErrSuperseded)
		require.Equal(t, before, stored(t, s))
	}
}

func TestAnEndIsForGoodAndCutOnce(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	service.End("token", "token-1")
	following(t, s, service)
	first := value[string](t, s, `select to_jsonb(e)::text from signin_list_ends e`)
	service.End("token", "token-1")
	require.NoError(t, read(t, s, service))
	service.Restore("h2")
	require.ErrorIs(t, read(t, s, service), signinends.ErrBroken)
	_, err := s.ClearDoubt(t.Context())
	require.NoError(t, err)
	following(t, s, service)
	require.Equal(t, first, value[string](t, s, `select to_jsonb(e)::text from signin_list_ends e`))
	require.Equal(t, []string{"token token-1 signin_list"}, cuts(t, s))
	require.Equal(t, "h2", value[string](t, s, `select history from signin_list_positions`))
}

func TestASecondEndOfARecordMovesThePositionAndKeepsTheFirstEnd(t *testing.T) {
	t.Parallel()
	const first = `select to_jsonb(e)::text from signin_list_ends e where record = 'token-1'`
	t.Run("in a later reply", func(t *testing.T) {
		t.Parallel()
		s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
		service.End("token", "token-1")
		following(t, s, service)
		before := value[string](t, s, first)
		second := service.End("token", "token-1")
		require.NoError(t, read(t, s, service))
		start, _, err := s.Start(t.Context())
		require.NoError(t, err)
		require.Equal(t, signinends.Position{History: "h1", Number: 2, EntryID: second.ID}, start.Position)
		require.Positive(t, standing(t, s).Left)
		require.Equal(t, before, value[string](t, s, first))
		require.Equal(t, []string{"token token-1 signin_list"}, cuts(t, s))
	})
	t.Run("on a later page", func(t *testing.T) {
		t.Parallel()
		s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
		ended := service.End("token", "token-1")
		service.End("token", "token-2")
		service.End("token", "token-1")
		following(t, s, service)
		require.Equal(t, ended.ID, value[string](t, s, `select entry from signin_list_ends where record = 'token-1'`))
		require.Equal(t, 3, value[int](t, s, `select number from signin_list_positions`))
		require.Equal(t, []string{"token token-1 signin_list", "token token-2 signin_list"}, cuts(t, s))
	})
}

func TestAnUnchangedConfirmationRenewsTheTimeAlone(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	service.End("token", "token-1")
	following(t, s, service)
	const sent = `select sent_at from signin_list_positions`
	position, before, ended := service.Position(), value[time.Time](t, s, sent), cuts(t, s)
	require.NoError(t, read(t, s, service))
	start, confirmed, err := s.Start(t.Context())
	require.NoError(t, err)
	require.Equal(t, position, start.Position)
	require.True(t, confirmed.After(before), "the confirmation of %s did not renew that of %s", confirmed, before)
	require.Equal(t, ended, cuts(t, s))
}

func TestAStopOutlivesARestartUntilTheWholeListIsConfirmed(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	s, service := storeAt(t, dsn), signinendstest.New("h1")
	following(t, s, service)
	other, _, err := s.Start(t.Context())
	require.NoError(t, err)
	service.End("token", "token-1")
	service.Forget(1)
	away := errors.New("the service is away")
	start, _, err := s.Start(t.Context())
	require.NoError(t, err)
	_, err = signinends.Reader{Client: service}.Read(t.Context(), start, func(ctx context.Context, reply signinends.Reply) error {
		if reply.Step == signinends.Whole {
			return away
		}
		return s.Apply(ctx, reply)
	})
	require.ErrorIs(t, err, away)
	require.LessOrEqual(t, standing(t, s).Left, time.Duration(0))

	s = storeAt(t, dsn)
	restarted, confirmed, err := s.Start(t.Context())
	require.NoError(t, err)
	require.True(t, restarted.Broken)
	require.Zero(t, confirmed)
	require.ErrorIs(t, s.Apply(t.Context(), signinends.Reply{
		Step: signinends.Current, Start: signinends.Start{Position: other.Position, Asked: restarted.Asked}, Position: other.Position, Signed: []byte("signed"),
	}), signinlist.ErrSuperseded, "a confirmation of the position that the list does not go on from")

	require.NoError(t, read(t, s, service))
	require.LessOrEqual(t, standing(t, s).Left, time.Duration(0))
	caughtUp, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.False(t, caughtUp.Broken)
	require.NoError(t, read(t, s, service))
	require.Positive(t, standing(t, s).Left)
}

const position = `select to_jsonb(p)::text from signin_list_positions p`

func TestAnUnknownKindStoresTheKnownEndsAndLeavesTheLastConfirmation(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	following(t, s, service)
	before := value[string](t, s, position)
	service.End("token", "token-1")
	service.End(signinendstest.UnknownKind, "room-2")
	service.End("signin", "signin-3")
	for range 2 {
		var unsupported *signinends.UnsupportedKindError
		require.ErrorAs(t, read(t, s, service), &unsupported)
		require.Equal(t, before, value[string](t, s, position))
		require.Equal(t, []string{"token token-1 signin_list", "signin signin-3 signin_list"}, cuts(t, s))
	}
	held := standing(t, s, signinlist.Record{Kind: "signin", ID: "signin-3"})
	require.True(t, held.Ended)
	require.Positive(t, held.Left, "until ten minutes after the last confirmation")

	service.Learn("person")
	require.NoError(t, read(t, s, service))
	require.Equal(t, service.Position().Number, value[int64](t, s, `select number from signin_list_positions`))
	require.Equal(t, []string{"token token-1 signin_list", "signin signin-3 signin_list", "person room-2 signin_list"}, cuts(t, s))
}

func TestAnUnknownKindEndsNoStop(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	following(t, s, service)
	start, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Broken, Start: start, Why: "a fault"}))
	before := stop(t, s)
	service.End("token", "token-1")
	service.End(signinendstest.UnknownKind, "room-2")
	require.Error(t, read(t, s, service))
	require.Equal(t, before, stop(t, s))
	held := standing(t, s, signinlist.Record{Kind: "token", ID: "token-1"})
	require.True(t, held.Ended)
	require.LessOrEqual(t, held.Left, time.Duration(0))
}

func TestADoubtBeforeTheFirstPositionStaysUntilTheCommand(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	s, service := storeAt(t, dsn), signinendstest.New("h1")
	service.End("token", "token-1")
	before := stored(t, s)
	start, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Broken, Start: start, Why: "a gap"}), "the one that asked is told that its reply counts")
	require.Equal(t, before, stored(t, s))
	for range 2 {
		require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Doubted, Start: start, Why: "a fault"}))
	}

	s = storeAt(t, dsn)
	stopped, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.Equal(t, []any{true, true, 0}, []any{stopped.Doubted, stopped.Broken, len(stopped.Seen)}, "no request names the rows of the doubt")
	require.ErrorIs(t, read(t, s, service), signinends.ErrBroken, "a good list")
	for _, step := range []signinends.Step{signinends.Whole, signinends.Unknown, signinends.CaughtUp} {
		require.ErrorIs(t, s.Apply(t.Context(), signinends.Reply{
			Step: step, Start: start, History: "h1", Ends: ends(1), Unknown: 1, Position: service.Position(), Signed: []byte("signed"),
		}), signinlist.ErrSuperseded, "what another copy read before the doubt")
	}
	require.Empty(t, cuts(t, s))
	doubt, err := s.ClearDoubt(t.Context())
	require.NoError(t, err)
	require.Empty(t, doubt.Seen)
	doubt.Seen = nil
	require.Equal(t, signinlist.Doubt{Why: "a fault"}, doubt)
	require.Equal(t, 1, stops(t, s))
	following(t, s, service)
}

func TestTheWholeListEndsNoDoubtThatAnotherCopyStoredMeanwhile(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	following(t, s, service)
	start, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Broken, Start: start, Why: "a gap"}))
	gap, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Doubted, Start: gap, Why: "the list has gone back"}))
	before := stored(t, s)
	require.ErrorIs(t, s.Apply(t.Context(), signinends.Reply{
		Step: signinends.CaughtUp, Start: gap, Position: signinends.Position{History: "h1", Number: 1, EntryID: "h1-1"}, Signed: []byte("signed"),
	}), signinlist.ErrSuperseded)
	require.Equal(t, before, stored(t, s))
}

func TestAnotherEntryThatACopyStoresDuringTheWholeListLeavesNoEnd(t *testing.T) {
	t.Parallel()
	for name, applied := range map[string]bool{"from an empty start": false, "after an applied position": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
			service.End("token", "token-1")
			service.End("token", "token-2")
			if applied {
				following(t, s, service)
			}
			for number := 3; number <= 9; number++ {
				service.End("token", fmt.Sprintf("token-%d", number))
			}
			service.Forget(9)
			before := cuts(t, s)
			start, _, err := s.Start(t.Context())
			require.NoError(t, err)
			_, err = signinends.Reader{Client: service}.Read(t.Context(), start, func(ctx context.Context, reply signinends.Reply) error {
				if reply.Step == signinends.Whole {
					other := signinends.Position{History: "h1", Number: 9, EntryID: "other"}
					if err := s.Apply(ctx, signinends.Reply{Step: signinends.Seen, Start: start, Position: other}); err != nil {
						return err
					}
				}
				return s.Apply(ctx, reply)
			})
			require.ErrorIs(t, err, signinlist.ErrSuperseded)
			require.Equal(t, before, cuts(t, s))
		})
	}
}

func TestEndsWaitForTheCopyThatStoresAContradiction(t *testing.T) {
	t.Parallel()
	for name, applied := range map[string]bool{"before the first position": false, "after an applied position": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dsn := storetest.URL(t)
			s, other, holder, service := storeAt(t, dsn), storeAt(t, dsn), storeAt(t, dsn), signinendstest.New("h1")
			if applied {
				following(t, s, service)
			}
			start, _, err := s.Start(t.Context())
			require.NoError(t, err)
			seen := func(entry string) signinends.Reply {
				return signinends.Reply{Step: signinends.Seen, Start: start, Position: signinends.Position{History: "h1", Number: 9, EntryID: entry}}
			}
			require.NoError(t, s.Apply(t.Context(), seen("A")))

			held, err := holder.Pool.Begin(t.Context())
			require.NoError(t, err)
			defer func() { _ = held.Rollback(context.Background()) }()
			_, err = held.Exec(t.Context(), `lock table signin_list_seen in share mode`)
			require.NoError(t, err)
			var pid int
			require.NoError(t, held.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid))
			apply := func(copyOf signinlist.Store, reply signinends.Reply, waiting int) <-chan error {
				ended := make(chan error, 1)
				go func() { ended <- copyOf.Apply(t.Context(), reply) }()
				testwait.Eventually(t, fmt.Sprintf("%d transactions to wait, or the last one to end", waiting), func() bool {
					return len(ended) > 0 || value[int](t, holder, `with recursive blocked as (
							select pid from pg_stat_activity where $1::int = any(pg_blocking_pids(pid))
							union select more.pid from pg_stat_activity more join blocked on blocked.pid = any(pg_blocking_pids(more.pid)))
						select count(*) from blocked`, pid) >= waiting
				})
				return ended
			}
			contradicts := apply(other, seen("B"), 1)
			ended := apply(s, signinends.Reply{Step: signinends.Whole, Start: start, History: "h1", Ends: ends(1)}, 2)
			require.NoError(t, held.Commit(t.Context()))
			require.NoError(t, testwait.Receive(t, "the copy with the other entry", contradicts))
			require.ErrorIs(t, testwait.Receive(t, "the copy with the end", ended), signinlist.ErrSuperseded)
			require.Empty(t, cuts(t, s))
		})
	}
}

func inDoubt(t *testing.T) (signinlist.Store, *signinendstest.Service) {
	t.Helper()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	for _, token := range []string{"token-1", "token-2", "token-3"} {
		service.End("token", token)
	}
	following(t, s, service)
	service.Rewind(1)
	require.ErrorIs(t, read(t, s, service), signinends.ErrBroken)
	return s, service
}

func stop(t *testing.T, s signinlist.Store) string {
	t.Helper()
	return value[string](t, s, `select stopped_at || ' ' || stopped_why from signin_list_positions`)
}

func TestADoubtOutlivesEachGoodReplyAndANewHistory(t *testing.T) {
	t.Parallel()
	s, service := inDoubt(t)
	doubt := stop(t, s)
	require.Contains(t, doubt, "doubt: the list has gone back from entry 3 to entry 1")
	for _, token := range []string{"token-4", "token-5", "token-6"} {
		service.End("token", token)
		require.ErrorIs(t, read(t, s, service), signinends.ErrBroken, "a list that is longer again, with other entries")
	}
	service.End(signinendstest.UnknownKind, "room-5")
	require.Error(t, read(t, s, service))
	start, confirmed, err := s.Start(t.Context())
	require.NoError(t, err)
	require.Equal(t, []any{true, true, time.Time{}}, []any{start.Doubted, start.Broken, confirmed})
	require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Broken, Start: start, Why: "a gap"}))
	require.Equal(t, doubt, stop(t, s), "the stop after a gap and an unknown kind")
	require.Equal(t, signinlist.Standing{}, standing(t, s, signinlist.Record{Kind: "token", ID: "token-6"}), "an end of a list that contradicts the applied position")

	unaware := start
	unaware.Doubted = false
	require.ErrorIs(t, s.Apply(t.Context(), signinends.Reply{
		Step: signinends.CaughtUp, Start: unaware, Position: start.Position, Signed: []byte("signed"),
	}), signinlist.ErrSuperseded, "the whole list as another copy read it before the doubt")
	require.Equal(t, doubt, stop(t, s))

	service.Learn("person")
	service.Restore("h2")
	for range 2 {
		require.ErrorIs(t, read(t, s, service), signinends.ErrBroken, "a new history")
		require.Equal(t, doubt, stop(t, s))
	}
	_, err = s.ClearDoubt(t.Context())
	require.NoError(t, err)
	following(t, s, service)
	require.Equal(t, service.Position().History, value[string](t, s, `select history from signin_list_positions`))
	require.True(t, standing(t, s, signinlist.Record{Kind: "token", ID: "token-6"}).Ended, "the same end after the command")
}

func TestASignedPositionIsStoredUntilTheListHasPassedIt(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	following(t, s, service)
	start, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.Empty(t, start.Seen)
	before := value[string](t, s, `select to_jsonb(p)::text from signin_list_positions p`)
	seen := func(number int64, entry string) signinends.Reply {
		return signinends.Reply{Step: signinends.Seen, Start: start, Position: signinends.Position{History: "h1", Number: number, EntryID: entry}}
	}
	for _, reply := range []signinends.Reply{seen(2, "h1-2"), seen(4, "h1-4"), seen(2, "h1-2")} {
		require.NoError(t, s.Apply(t.Context(), reply))
	}
	require.Equal(t, before, value[string](t, s, `select to_jsonb(p)::text from signin_list_positions p`), "the applied position and its time")
	restarted, _, err := storeAt(t, s.Pool.Config().ConnString()).Start(t.Context())
	require.NoError(t, err)
	require.Equal(t, []signinends.Position{seen(2, "h1-2").Position, seen(4, "h1-4").Position}, restarted.Seen)

	current := signinends.Reply{
		Step: signinends.Current, Start: restarted, Position: signinends.Position{History: "h1", Number: 3, EntryID: "h1-3"}, Signed: []byte("signed"),
		History: "h1", Ends: ends(1, 2, 3),
	}
	require.ErrorIs(t, s.Apply(t.Context(), current), signinlist.ErrSuperseded, "a read that began before the position was stored")
	require.Empty(t, cuts(t, s))
	current.Seen = restarted.Seen
	require.NoError(t, s.Apply(t.Context(), current))
	after, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.Equal(t, []signinends.Position{seen(4, "h1-4").Position}, after.Seen)
}

func TestTwoEntriesOfOneNumberAreAStopUntilTheCommand(t *testing.T) {
	t.Parallel()
	for name, applied := range map[string]bool{"with an applied position": true, "before the first one": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
			if applied {
				following(t, s, service)
			}
			start, _, err := s.Start(t.Context())
			require.NoError(t, err)
			for _, entry := range []string{"A", "B"} {
				require.NoError(t, s.Apply(t.Context(), signinends.Reply{
					Step: signinends.Seen, Start: start, Position: signinends.Position{History: "h1", Number: 2, EntryID: entry},
				}))
			}
			stopped, _, err := s.Start(t.Context())
			require.NoError(t, err)
			require.Equal(t, []any{true, true, 2}, []any{stopped.Doubted, stopped.Broken, len(stopped.Seen)})
			require.LessOrEqual(t, standing(t, s).Left, time.Duration(0), "before anybody stores a doubt")
			for _, step := range []signinends.Step{signinends.Current, signinends.CaughtUp} {
				if step == signinends.Current && !applied {
					continue
				}
				require.ErrorIs(t, s.Apply(t.Context(), signinends.Reply{
					Step: step, Start: start, Position: signinends.Position{History: "h1", Number: 1, EntryID: "h1-1"}, Signed: []byte("signed"), Ends: ends(1),
				}), signinlist.ErrSuperseded, "a reply that another copy asked for before")
			}
			for _, step := range []signinends.Step{signinends.Whole, signinends.Unknown} {
				require.ErrorIs(t, s.Apply(t.Context(), signinends.Reply{Step: step, Start: start, History: "h1", Ends: ends(1), Unknown: 1}), signinlist.ErrSuperseded)
			}
			require.Empty(t, cuts(t, s), "an end is for good, so none of such a list counts")
			require.Equal(t, 1, stops(t, s))
			require.ErrorIs(t, read(t, s, service), signinends.ErrBroken)
			doubt, err := s.ClearDoubt(t.Context())
			require.NoError(t, err)
			require.Len(t, doubt.Seen, 2)
			require.Equal(t, start.Position, doubt.At)
			following(t, s, service)
		})
	}
}

func TestTwoHistoriesBeforeTheFirstPositionAreAStop(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h2")
	start, _, err := s.Start(t.Context())
	require.NoError(t, err)
	for _, at := range []signinends.Position{{History: "h1", Number: 5, EntryID: "h1-5"}, {History: "h2", Number: 3, EntryID: "h2-3"}} {
		require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Seen, Start: start, Position: at}))
	}
	stopped, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.True(t, stopped.Doubted)
	at := signinends.Position{History: "h2", Number: 3, EntryID: "h2-3"}
	require.ErrorIs(t, s.Apply(t.Context(), signinends.Reply{
		Step: signinends.CaughtUp, Start: start, Position: at, Signed: []byte("signed"), Seen: []signinends.Position{at},
	}), signinlist.ErrSuperseded)
	_, err = s.ClearDoubt(t.Context())
	require.NoError(t, err)
	following(t, s, service)
}

func TestAnotherEntryAtTheAppliedNumberIsAStopBeforeAnybodyStoresTheDoubt(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	service.End("token", "token-1")
	following(t, s, service)
	start, _, err := s.Start(t.Context())
	require.NoError(t, err)
	other := signinends.Position{History: "h1", Number: 1, EntryID: "other"}
	require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Seen, Start: start, Position: other}))
	require.LessOrEqual(t, standing(t, s).Left, time.Duration(0))
	stopped, _, err := s.Start(t.Context())
	require.NoError(t, err)
	require.Equal(t, []any{true, true}, []any{stopped.Doubted, stopped.Broken})
	service.End("token", "token-2")
	require.ErrorIs(t, read(t, s, service), signinends.ErrBroken, "the applied entry is back at its number")
	doubt, err := s.ClearDoubt(t.Context())
	require.NoError(t, err)
	require.Equal(t, start.Position, doubt.At)
	require.Contains(t, doubt.Seen, other)
	following(t, s, service)
}

func TestOnlyADoubtIsClearedAndItTakesThePositionWithIt(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, s signinlist.Store) {
		t.Helper()
		before := stored(t, s)
		_, err := s.ClearDoubt(t.Context())
		require.ErrorIs(t, err, signinlist.ErrNoDoubt)
		require.Equal(t, before, stored(t, s))
	}
	t.Run("a healthy list and a gap", func(t *testing.T) {
		t.Parallel()
		s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
		refused(t, s)
		following(t, s, service)
		refused(t, s)
		start, _, err := s.Start(t.Context())
		require.NoError(t, err)
		require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Seen, Start: start, Position: signinends.Position{History: "h1", Number: 5, EntryID: "h1-5"}}))
		require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: signinends.Broken, Start: start, Why: "a gap"}))
		refused(t, s)
	})
	t.Run("positions that were signed before one was applied", func(t *testing.T) {
		t.Parallel()
		s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
		service.End(signinendstest.UnknownKind, "room-1")
		require.Error(t, read(t, s, service))
		signed := service.Position()
		service.Rewind(0)
		require.ErrorIs(t, read(t, s, service), signinends.ErrBroken, "a list that has lost an entry that nobody had applied")
		refused(t, signinlist.Store{Pool: s.Pool, Schema: s.Schema, Source: "another-source"})
		doubt, err := s.ClearDoubt(t.Context())
		require.NoError(t, err)
		require.Equal(t, signinlist.Doubt{Seen: []signinends.Position{signed}, Why: "the list has gone back from entry 1 to entry 0"}, doubt)
		refused(t, s)
		following(t, s, service)
	})
	t.Run("a doubt", func(t *testing.T) {
		t.Parallel()
		s, service := inDoubt(t)
		refused(t, signinlist.Store{Pool: s.Pool, Schema: s.Schema, Source: "another-source"})
		since := value[time.Time](t, s, `select stopped_at from signin_list_positions`)
		doubt, err := s.ClearDoubt(t.Context())
		require.NoError(t, err)
		require.True(t, since.Equal(doubt.Since))
		doubt.Since = time.Time{}
		require.Empty(t, doubt.Seen)
		doubt.Seen = nil
		require.Equal(t, signinlist.Doubt{
			At: signinends.Position{History: "h1", Number: 3, EntryID: "h1-3"}, Why: "the list has gone back from entry 3 to entry 1",
		}, doubt)
		refused(t, s)
		require.Equal(t, signinlist.Standing{Ended: true}, standing(t, s, signinlist.Record{Kind: "token", ID: "token-3"}), "an end that the list has lost, with no position")
		require.NoError(t, read(t, s, service))
		require.LessOrEqual(t, standing(t, s).Left, time.Duration(0), "before the confirmation that follows on the whole list")
		require.NoError(t, read(t, s, service))
		require.Positive(t, standing(t, s).Left)
		require.Len(t, cuts(t, s), 3)
	})
}

func TestTheSweepDeletesTheListsFinishedRowsAndNoneOfTheBroker(t *testing.T) {
	t.Parallel()
	s := storeAt(t, storetest.URL(t))
	exec(t, s, `insert into nats_cuts (kind, record, cause, finished_at) values
		('credential', 'of the broker', 'revoked', now() - interval '90 days'),
		('credential', 'a day ago', $1, now() - interval '25 hours'),
		('person', 'months ago', $1, now() - interval '90 days'),
		('signin', 'today', $1, now() - interval '23 hours'),
		('binding', 'open', $1, null)`, signinlist.Cause)
	require.NoError(t, cutrows.Store{Pool: s.Pool, Schema: s.Schema}.SweepCause(t.Context(), signinlist.Cause))
	require.Equal(t, []string{"of the broker", "today", "open"}, value[[]string](t, s, `select array_agg(record order by number) from nats_cuts`))
}

func TestAnEndThatFindsNoConnectionRenewsNoConfirmation(t *testing.T) {
	t.Parallel()
	for kind, parts := range map[signinends.Kind][]string{
		"binding":      {"ses_example", "7"},
		"registration": {"pod", "0f7c1c0e-pod", "ses_example", "row-1"},
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
			service.Kinds = signinlist.Kinds()
			following(t, s, service)
			before := value[string](t, s, position)
			service.End("token", "token-1")
			service.End(kind, parts...)
			for range 2 {
				require.ErrorAs(t, read(t, s, service), new(*signinends.UnsupportedKindError))
				require.Equal(t, before, value[string](t, s, position), "the end of a "+string(kind)+" passes by, and its connections stay")
				require.Equal(t, []string{"token token-1 signin_list"}, cuts(t, s))
			}
		})
	}
}

func TestAnEndedPersonIsFoundWhateverTheCapitalsOfTheEnd(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	following(t, s, service)
	service.End("person", "Some.Person@Example.com")
	service.End("service", "Example-Fleet")
	require.NoError(t, read(t, s, service))
	require.True(t, standing(t, s, signinlist.Record{Kind: "person", ID: "some.person@example.com"}).Ended, "the person gets in")
	require.Equal(t, []string{"person some.person@example.com signin_list", "service Example-Fleet signin_list"}, cuts(t, s))
}

func TestAnEntryWithALongIDStopsTheListAndLeavesNoEnd(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	following(t, s, service)
	service.End("token", "token-1")
	service.End("token", "token-2")
	service.Rename(2, strings.Repeat("e", signinends.MaxPlaceID+1))
	for range 2 {
		require.ErrorIs(t, read(t, s, service), signinends.ErrBroken)
		require.Empty(t, cuts(t, s))
		require.Equal(t, 1, stops(t, s))
		require.LessOrEqual(t, standing(t, s).Left, time.Duration(0), "sessions still get in")
	}
}

func TestEachStopHasTheConnectionsOfTheListCutOnce(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	service.End("token", "token-1")
	gap := func() {
		service.End("token", "one more")
		service.Forget(service.Position().Number)
	}
	apply := func(step signinends.Step) {
		t.Helper()
		start, _, err := s.Start(t.Context())
		require.NoError(t, err)
		require.NoError(t, s.Apply(t.Context(), signinends.Reply{Step: step, Start: start, Why: "a fault"}))
	}
	following(t, s, service)
	require.Zero(t, stops(t, s), "the first read of a setup")
	service.End(signinendstest.UnknownKind, "room-2")
	require.Error(t, read(t, s, service))
	service.Learn("person")
	require.NoError(t, read(t, s, service))
	require.Zero(t, stops(t, s), "an unknown kind")
	for want := 1; want <= 2; want++ {
		gap()
		following(t, s, service)
		require.Equal(t, want, stops(t, s), "a gap")
	}
	apply(signinends.Broken)
	apply(signinends.Doubted)
	apply(signinends.Doubted)
	require.Equal(t, 3, stops(t, s), "a gap and the doubt after it")
	_, err := s.ClearDoubt(t.Context())
	require.NoError(t, err)
	following(t, s, service)
	require.Equal(t, 3, stops(t, s), "the command and the list after it")
	service.Rewind(1)
	require.ErrorIs(t, read(t, s, service), signinends.ErrBroken)
	require.ErrorIs(t, read(t, s, service), signinends.ErrBroken)
	require.Equal(t, 4, stops(t, s), "a doubt")
}

func TestAnUnknownKindOnTheFirstPageStoresTheKnownEnds(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	service.End("token", "token-1")
	service.End(signinendstest.UnknownKind, "room-2")
	require.Error(t, read(t, s, service))
	require.Equal(t, signinlist.Standing{Ended: true}, standing(t, s, signinlist.Record{Kind: "token", ID: "token-1"}))
	service.Learn("person")
	following(t, s, service)
	require.Equal(t, []string{"token token-1 signin_list", "person room-2 signin_list"}, cuts(t, s))
}

func losesACommitsAnswer(loses *atomic.Bool) func(context.Context, net.Conn, net.Conn) {
	return func(_ context.Context, client, server net.Conn) {
		go func() {
			_, _ = io.Copy(server, client)
			_ = server.Close()
		}()
		answer := make([]byte, 64<<10)
		for {
			n, err := server.Read(answer)
			if bytes.Contains(answer[:n], []byte("COMMIT\x00")) && loses.CompareAndSwap(true, false) {
				return
			}
			if _, failed := client.Write(answer[:n]); err != nil || failed != nil {
				return
			}
		}
	}
}

func TestAReplyWhoseCommitHadNoAnswerIsAppliedOnce(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	var loses atomic.Bool
	relayed, _ := storetest.Relay(t, dsn, "disable", losesACommitsAnswer(&loses))
	s, service := storeAt(t, relayed), signinendstest.New("h1")
	following(t, s, service)
	service.End("token", "token-1")
	loses.Store(true)
	require.Error(t, read(t, s, service))
	require.False(t, loses.Load(), "no answer to a commit was lost")

	service.End("token", "token-2")
	before := len(service.Requests())
	require.NoError(t, read(t, s, service))
	require.Equal(t, []string{"changes h1 1"}, service.Requests()[before:])
	require.Equal(t, []string{"token token-1 signin_list", "token token-2 signin_list"}, cuts(t, s))
	require.Positive(t, standing(t, s).Left)
}

func TestTheListCountsForTenMinutesFromTheRequest(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	following(t, s, service)
	for name, row := range map[string]struct {
		sent   string
		counts bool
	}{
		"nine minutes":               {"-9 minutes", true},
		"ten minutes":                {"-9 minutes -58 seconds", false},
		"a day":                      {"-1 day", false},
		"a time that is yet to come": {"1 minute", false},
	} {
		exec(t, s, `update signin_list_positions set sent_at = clock_timestamp() + $1::text::interval`, row.sent)
		require.Equal(t, row.counts, standing(t, s).Left > 0, name)
	}
}

func TestSignInsThatAskTogetherEachGetTheirOwnAnswer(t *testing.T) {
	t.Parallel()
	s, service := storeAt(t, storetest.URL(t)), signinendstest.New("h1")
	service.End("token", "token-1")
	following(t, s, service)
	ask := s.StandingTogether(1)
	var signIns sync.WaitGroup
	for i := range 40 {
		signIns.Go(func() {
			records := []signinlist.Record{{Kind: "credential", ID: "token-1"}, {Kind: "token", ID: fmt.Sprintf("token-%d", i)}, {}}
			got, err := ask(t.Context(), records[:1+i%3])
			if err != nil || got.Ended != (i == 1) || got.Left <= 0 {
				t.Errorf("sign-in %d got %+v, %v", i, got, err)
			}
		})
	}
	signIns.Wait()
}

func TestEachStatementFindsItsRowsByTheirKeysAfterTheTablesFilled(t *testing.T) {
	t.Parallel()
	for _, few := range []int{0, 1, 20} {
		t.Run(fmt.Sprintf("plan-kept-from-%d-ends", few), func(t *testing.T) {
			t.Parallel()
			s := storeAt(t, storetest.URL(t))
			config := s.Pool.Config()
			config.MaxConns = 1
			config.ConnConfig.RuntimeParams["enable_seqscan"], config.ConnConfig.RuntimeParams["plan_cache_mode"] = "off", "force_generic_plan"
			config.AfterConnect = s.PrepareStanding
			pool, err := pgxpool.NewWithConfig(t.Context(), config)
			require.NoError(t, err)
			t.Cleanup(pool.Close)
			login, service := signinlist.Store{Pool: pool, Schema: s.Schema, Source: s.Source}, signinendstest.New("h1")
			fill := func(prefix string, count int) {
				t.Helper()
				exec(t, s, `insert into signin_list_positions (source, history, number, entry, state, sent_at)
					select $1::text || i, 'h', 1, 'e', 'signed', now() from generate_series(1, $2::int) i`, prefix, count)
				exec(t, s, `insert into signin_list_seen (source, history, number, entry)
					select $1::text || i, 'h', i, 'e' from generate_series(1, $2::int) i`, prefix, count)
				exec(t, s, `insert into signin_list_ends (kind, record, source, history, number, entry, ended_at)
					select kind, $1::text || i, 'example', 'h', i, 'e' || i, now() from generate_series(1, $2::int) i, unnest('{token,credential}'::text[]) kind`, prefix, count)
				exec(t, s, `insert into nats_cuts (kind, record, cause, finished_at)
					select 'credential', $1::text || i, cause, now() - age from generate_series(1, $2::int) i,
						(values ('revoked', interval '2 days'), ($3::text, interval '1 hour')) as finished (cause, age)`, prefix, count, signinlist.Cause)
			}
			turns := map[string]func(){
				"a sweep": func() {
					require.NoError(t, cutrows.Store{Pool: pool, Schema: s.Schema}.SweepCause(t.Context(), signinlist.Cause))
				},
				"a read of the standing": func() { standing(t, login, signinlist.Record{Kind: "token", ID: "many-10000"}) },
				"a confirmation": func() {
					service.End("token", fmt.Sprintf("token-%d", service.Position().Number))
					require.NoError(t, read(t, login, service))
				},
				"a stop and the whole list": func() {
					service.End("token", fmt.Sprintf("token-%d", service.Position().Number))
					service.Forget(service.Position().Number)
					require.NoError(t, read(t, login, service))
					require.NoError(t, read(t, login, service))
				},
			}
			tuples := func() (rows int) {
				t.Helper()
				_, err := pool.Exec(t.Context(), `select pg_stat_force_next_flush()`)
				require.NoError(t, err)
				return value[int](t, s, `select (select sum(seq_tup_read) from pg_stat_user_tables where schemaname = $1 and relname similar to 'signin_list_%|nats_cuts')
					+ (select sum(idx_tup_read) from pg_stat_user_indexes where schemaname = $1 and relname similar to 'signin_list_%|nats_cuts')`, s.Schema)
			}
			for _, table := range []string{"signin_list_positions", "signin_list_seen", "signin_list_ends", "nats_cuts"} {
				exec(t, s, `alter table `+table+` set (autovacuum_enabled = false)`)
			}
			fill("few-", few)
			exec(t, s, `analyze signin_list_positions, signin_list_seen, signin_list_ends, nats_cuts`)
			following(t, login, service)
			for _, turn := range turns {
				turn()
			}
			fill("many-", 20000)
			for what, turn := range turns {
				before := tuples()
				turn()
				require.Less(t, tuples()-before, 100, "the rows that %s reads of 40000 positions, 40000 ends and 40000 finished rows", what)
			}
		})
	}
}

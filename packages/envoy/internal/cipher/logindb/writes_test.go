package logindb_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type signingIn struct {
	login  *logindb.Database
	writer *pgxpool.Pool
	writes *logindb.Writes
	paths  sessionpath.Store
	lists  sessionlist.Store
}

func signingInTogether(t *testing.T) signingIn {
	t.Helper()
	login := open(t, storetest.URL(t))
	writer, err := login.OpenPool("the writes", 1, func(ctx context.Context, conn *pgx.Conn) error {
		if err := (sessionpath.Store{Schema: login.Schema}).PrepareAdmit(ctx, conn); err != nil {
			return err
		}
		if err := (sessionlist.Store{Schema: login.Schema}).PrepareHold(ctx, conn); err != nil {
			return err
		}
		return logindb.PrepareWrites(ctx, conn)
	})
	require.NoError(t, err)
	t.Cleanup(writer.Close)
	writes := logindb.NewWrites(writer)
	return signingIn{
		login: login, writer: writer, writes: writes,
		paths: sessionpath.Store{Pool: login.Pool, Schema: login.Schema, Writes: writes},
		lists: sessionlist.Store{Pool: login.Pool, Schema: login.Schema, Writes: writes},
	}
}

func (s signingIn) firstPath(ctx context.Context, session string) error {
	admitted, refused, err := s.paths.Admit(ctx, sessionpath.Rules{}, sessionpath.Login{Session: session})
	if err == nil && (refused != nil || admitted.Path != sessionpath.Legacy) {
		err = fmt.Errorf("%s: admitted %+v, refused %+v", session, admitted, refused)
	}
	return err
}

func (s signingIn) list(ctx context.Context, session string) error {
	id, differs, err := s.lists.Hold(ctx, session, sessionlist.List{Access: "person", Projects: []string{"ACME"}, Identity: "person:example-owner"}, time.Minute)
	if err == nil && id == "" {
		err = fmt.Errorf("%s: its list differs in %q", session, differs)
	}
	return err
}

func (s signingIn) transactions(t *testing.T) (count int) {
	t.Helper()
	require.NoError(t, s.login.Pool.QueryRow(t.Context(), `select count(distinct xmin::text) from
		(select xmin from session_paths union all select xmin from session_lists) written`).Scan(&count))
	return count
}

func TestTheSignInsThatWaitAtTheSameMomentShareOneCommit(t *testing.T) {
	t.Parallel()
	const each = 20
	s := signingInTogether(t)
	busy, err := s.writer.Acquire(testwait.Context(t))
	require.NoError(t, err)
	var signingIn sync.WaitGroup
	failed := make([]error, 2*each)
	for n := range each {
		signingIn.Go(func() { failed[n] = s.firstPath(t.Context(), fmt.Sprintf("ses_path_%d", n)) })
		signingIn.Go(func() { failed[each+n] = s.list(t.Context(), fmt.Sprintf("ses_list_%d", n)) })
	}
	testwait.Eventually(t, "each sign-in to wait for the connection", func() bool { return s.writes.Waiting() == 2*each })
	busy.Release()
	testwait.Returns(t, "the sign-ins", signingIn.Wait)
	for _, err := range failed {
		require.NoError(t, err)
	}
	require.Equal(t, 1, s.transactions(t), "the transactions that wrote the rows of %d sign-ins", 2*each)

	require.NoError(t, s.list(t.Context(), "ses_alone"))
	require.Equal(t, 2, s.transactions(t), "the transactions after one more sign-in, which goes out at once")
}

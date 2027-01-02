package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
)

func TestTheBuiltCommandNamesAStoreThatIsMissing(t *testing.T) {
	t.Parallel()
	for stream, row := range map[string]struct {
		statusCode int
		back       string
	}{
		movecheck.SessionStore: {1, "blocked"},
		movecheck.PrivateStore: {0, "moved"},
	} {
		t.Run(stream, func(t *testing.T) {
			t.Parallel()
			s := startMoveStack(t, 1, time.Second)
			s.keeps("m1")
			require.NoError(t, s.stream(s.onLog).DeleteStream(stream))

			status := s.ends(s.start(showRest...))
			require.Equal(t, "status", status.word, status.out)
			require.Equal(t, row.statusCode, status.code, status.out)
			require.Equal(t, standing{"listener", "no"}, status.standing, "the groups' records are there: %s", status.out)

			there := s.ends(s.start(toService...))
			require.Equal(t, "blocked", there.word, there.out)
			require.Contains(t, there.out, "the store "+stream+" does not exist")
			require.Equal(t, standing{"listener", "no"}, there.standing, there.out)

			rolestoretest.Serve(t, s.onLog, roles.Group{Side: roles.GroupService, Roles: []string{}}, roles.Group{Side: roles.GroupService})
			back := s.ends(s.start(toListener...))
			require.Equal(t, row.back, back.word, back.out)
			require.Contains(t, back.out, "the store "+stream+" ")
		})
	}
}

func TestAConnectionThatCannotBeMadeNamesItsSettings(t *testing.T) {
	t.Parallel()
	s := startMoveStack(t, 2, time.Second)
	for _, row := range []struct {
		token, urls string
		breaks      func()
	}{
		{"a token that no server knows", " NATS_URLS", func() {}},
		{moverToken, " NATIVE_NATS_URLS", func() { s.native.Stop(t) }},
	} {
		s.files.file("token", row.token)
		row.breaks()
		call, err := readMoveArguments(toService, nil)
		require.NoError(t, err)
		call, err = call.withSettings(s.env)
		require.NoError(t, err)
		_, err = openMove(slog.New(slog.DiscardHandler))(t.Context(), call, func(error) {})
		require.ErrorContains(t, err, row.urls)
		require.ErrorContains(t, err, "NATS_SERVICE_TOKEN_FILE")
	}
}

func TestTheListOfThePrivateProjectsIsOpenedAgainAfterAWhile(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		tries, isSilent := 0, true
		private := openedLate(func(context.Context) (privateList, error) {
			if tries++; isSilent {
				time.Sleep(5 * time.Second)
				return nil, nats.ErrTimeout
			}
			return func(context.Context) ([]string, error) { return []string{"ACME"}, nil }, nil
		}, slog.New(slog.DiscardHandler))
		require.Zero(t, tries, "nobody has asked yet")
		for range 500 {
			_, err := private(t.Context())
			require.ErrorIs(t, err, nats.ErrTimeout)
		}
		require.Equal(t, 1, tries, "a silent store delays the first of many questions alone")
		isSilent = false
		time.Sleep(openAgain)
		for range 2 {
			list, err := private(t.Context())
			require.NoError(t, err)
			require.Equal(t, []string{"ACME"}, list)
		}
		require.Equal(t, 2, tries)
	})
}

func TestAListOfPrivateProjectsThatFallsSilentEndsWithItsQuestion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		silent := func(ctx context.Context) ([]string, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Minute):
				return nil, nats.ErrTimeout
			}
		}
		for name, open := range map[string]func(context.Context) (privateList, error){
			"while it is opened": func(ctx context.Context) (privateList, error) {
				_, err := silent(ctx)
				return nil, err
			},
			"once it is open": func(context.Context) (privateList, error) { return silent, nil },
		} {
			var log bytes.Buffer
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			began := time.Now()
			_, err := openedLate(open, slog.New(slog.NewTextHandler(&log, nil)))(ctx)
			cancel()
			require.ErrorIs(t, err, context.DeadlineExceeded, name)
			require.Equal(t, time.Second, time.Since(began), name)
			require.Equal(t, 1, strings.Count(log.String(), "nobody can say which projects are public"), "%s: %s", name, log.String())
		}
	})
}

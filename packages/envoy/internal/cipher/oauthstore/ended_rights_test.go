package oauthstore_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachEndedRightIsHandedOnOnceAndTheNewestFirst(t *testing.T) {
	s, pool := newStore(t)
	ctx := testwait.Context(t)
	if _, err := pool.Exec(ctx, `insert into ended_rights (kind, record, cause) select 'token', 'right-' || place, 'token_revoked' from generate_series(1, 5) as place order by place`); err != nil {
		t.Fatal(err)
	}
	all := storetest.EndedRights(t, pool)
	away := errors.New("the login's database is away")
	if _, err := s.HandOnEndedRights(ctx, 2, func(context.Context, []oauthstore.EndedRight) error { return away }); !errors.Is(err, away) {
		t.Fatalf("a write that failed was answered with %v, want its own error", err)
	}
	if left := storetest.EndedRights(t, pool); !slices.Equal(left, all) {
		t.Fatalf("after a write that failed the rights %q are left, want %q", left, all)
	}
	var written []string
	note := func(rights []oauthstore.EndedRight) {
		for _, right := range rights {
			written = append(written, right.Record)
		}
	}
	hand := func(want int, write func(context.Context, []oauthstore.EndedRight) error) {
		t.Helper()
		if handed, err := s.HandOnEndedRights(ctx, 2, write); err != nil || handed != want {
			t.Fatalf("%d rights were handed on with the error %v, want %d", handed, err, want)
		}
	}
	alone := func(_ context.Context, rights []oauthstore.EndedRight) error {
		note(rights)
		return nil
	}
	hand(2, func(_ context.Context, rights []oauthstore.EndedRight) error {
		note(rights)
		hand(2, alone)
		return nil
	})
	hand(1, alone)
	hand(0, func(context.Context, []oauthstore.EndedRight) error {
		t.Error("a write was asked for no right")
		return nil
	})
	if want := []string{"right-5", "right-4", "right-3", "right-2", "right-1"}; !slices.Equal(written, want) {
		t.Errorf("the rights were written in the order %q, want %q", written, want)
	}
	if left := storetest.EndedRights(t, pool); len(left) != 0 {
		t.Errorf("the rights %q are left after all were written", left)
	}
}

func TestACopyThatFreezesKeepsNoEndedRightFromTheNext(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := testwait.Context(t)
	if _, err := pool.Exec(ctx, `insert into ended_rights (kind, record, cause) values ('token', 'right', 'token_revoked')`); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_, err := s.HandOnEndedRights(ctx, 1, func(context.Context, []oauthstore.EndedRight) error {
		testwait.Eventually(t, "the next copy to be given the right that the frozen one holds", func() bool {
			handed, err := s.HandOnEndedRights(ctx, 1, func(context.Context, []oauthstore.EndedRight) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			return handed == 1
		})
		return nil
	})
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the right was handed on after %v, want it within ten seconds of its end", took)
	}
	if err == nil {
		t.Error("the frozen copy forgot its right after its hold was gone")
	}
}

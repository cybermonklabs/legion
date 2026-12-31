package core

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type limitedAnswer struct {
	store.Queryer
	limited bool
	err     error
}

func (a limitedAnswer) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(a)
}

func (a limitedAnswer) QueryRow(context.Context, string, ...any) pgx.Row { return a }

func (a limitedAnswer) Scan(dest ...any) error {
	*dest[0].(*bool) = a.limited
	return a.err
}

func TestAUseGoesUnrecordedOnlyWhereNobodyIsKnownToBeLimited(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		answer limitedAnswer
		want   bool
	}{
		"nobody is limited":      {want: true},
		"somebody is limited":    {answer: limitedAnswer{limited: true}},
		"the answer is not read": {answer: limitedAnswer{err: errors.New("the connection is gone")}},
	} {
		if got := (&Server{}).mayGoUnrecorded(t.Context(), row.answer); got != row.want {
			t.Errorf("where %s, a request may go on without the record: %t, want %t", name, got, row.want)
		}
	}
}

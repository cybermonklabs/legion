package core

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type requiredAnswer struct {
	store.Queryer
	required bool
	err      error
}

func (a requiredAnswer) WithOwnerReads(_ context.Context, _ ownerrule.Rule, read func(store.Queryer) error) error {
	return read(a)
}

func (a requiredAnswer) QueryRow(context.Context, string, ...any) pgx.Row { return a }

func (a requiredAnswer) Scan(dest ...any) error {
	*dest[0].(*bool) = a.required
	return a.err
}

func TestAUseGoesUnrecordedOnlyWhereTheAnswerIsThatItMay(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		answer requiredAnswer
		want   bool
	}{
		"the record is not required": {want: true},
		"the record is required":     {answer: requiredAnswer{required: true}},
		"the answer is not read":     {answer: requiredAnswer{err: errors.New("the connection is gone")}},
	} {
		if got := (&Server{}).mayGoUnrecorded(t.Context(), row.answer, store.SessionUse{Session: "ses_unrecorded"}); got != row.want {
			t.Errorf("where %s, a request may go on without the record: %t, want %t", name, got, row.want)
		}
	}
}

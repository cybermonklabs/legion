package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestAStandingCredentialIsKeptAsOfItsQuestion(t *testing.T) {
	t.Parallel()
	before, asked := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, row := range []struct {
		name   string
		answer error
		want   time.Time
	}{
		{name: "it stands", want: asked},
		{name: "it has ended", answer: errors.New("the credential ended"), want: before},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(asked)
			held := &WriteCredential{Resolved: before}
			request := httptest.NewRequest(http.MethodPost, "/", nil)
			request = request.WithContext(context.WithValue(request.Context(), WriteCredentialKey{}, held))
			err := (&Server{Deps: Deps{Clock: fake}}).AskCredential(request, func() error {
				fake.Advance(10 * time.Second)
				return row.answer
			})
			if !errors.Is(err, row.answer) || !held.Resolved.Equal(row.want) {
				t.Errorf("a question that takes 10 s and answers %v answers %v and is kept as of %s, want %s", row.answer, err, held.Resolved, row.want)
			}
		})
	}
}

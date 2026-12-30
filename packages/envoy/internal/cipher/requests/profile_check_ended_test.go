package requests_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAProfileCheckAsksWhetherItsCallerHasEnded(t *testing.T) {
	t.Parallel()
	const listing = 1
	for _, row := range []struct {
		name     string
		at       int
		answer   error
		refused  error
		minted   int
		skipped  int
		requests int
	}{
		{"before_the_check", listing, serviceends.ErrEnded, serviceends.ErrEnded, 0, 0, 0},
		{"before_the_probes_token", listing + 1, serviceends.ErrEnded, serviceends.ErrEnded, 0, 0, 0},
		{"nobody_can_read_the_ends", listing, errors.New("the ends cannot be read"), nil, 0, 1, 1},
		{"not_ended", 0, nil, nil, 1, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newProfileFixture(t, map[string]int64{standInOwner: 7}, map[string]string{
				"APP_KEY": `{"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read"}}`,
			})
			capture := &logtest.Recorder{}
			f.Log = slog.New(capture)
			asked := 0
			ctx := serviceends.WithJudge(t.Context(), func(context.Context) error {
				if asked++; row.at > 0 && asked >= row.at {
					return row.answer
				}
				return nil
			})
			details := []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "APP_KEY", Actions: []string{"inject"}}}
			signed, err := record.Sign(f.key, checkAudience, details, "read the App key", "", nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			request, err := f.Create(ctx, fixturePrincipal(t, f.Machine, f.enrollmentID), signed, "")
			if !errors.Is(err, row.refused) || (row.refused == nil && request.State != "pending") {
				t.Errorf("Create = %+v, %v, want %v", request, err, row.refused)
			}
			if minted := len(f.stand.tokenRequests()); minted != row.minted {
				t.Errorf("GitHub was asked for %d tokens, want %d", minted, row.minted)
			}
			if skipped := skippedChecks(capture); len(skipped) != row.skipped {
				t.Errorf("the check logged %q %v, want %d lines", requests.NarrowingCheckSkippedMessage, skipped, row.skipped)
			}
			if held, grants, records := heldRows(t, f.Machine); held != row.requests || grants != 0 || records != row.requests {
				t.Errorf("%d requests, %d grants and %d records are stored, want %d, 0 and %d", held, grants, records, row.requests, row.requests)
			}
		})
	}
}

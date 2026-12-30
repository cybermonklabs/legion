package sessionpath

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

func TestNothingNewIsStoredAfterAnEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		answer, want error
	}{
		{"ended", serviceends.ErrEnded, serviceends.ErrEnded},
		{"ends_unread", errors.New("the ends cannot be read"), serviceends.ErrUnjudged},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			asked := 0
			ctx := serviceends.WithJudge(t.Context(), func(context.Context) error { asked++; return row.answer })
			listener := Login{Session: "example-session", Programs: both}

			change := ChangeRequest{Session: "example-session", From: FromNone, To: string(Legacy), By: "operator"}
			if changed, refused, err := s.Change(ctx, offered, change); !errors.Is(err, row.want) {
				t.Errorf("Change = %+v, refused %+v, %v, want %v", changed, refused, err, row.want)
			}
			if standing, err := s.Serves(ctx, offered, listener); !errors.Is(err, row.want) {
				t.Errorf("Serves of a session without a path = %+v, %v, want %v", standing, err, row.want)
			}
			if rows := everyRow(t, s); rows != "" {
				t.Fatalf("the refused writes stored %s", rows)
			}

			connect(t, s, "example-session", Legacy)
			away(t, s, "example-session", "2 days")
			before := everyRow(t, s)
			standing, err := s.Serves(ctx, offered, listener)
			if err != nil || standing.Path != string(Legacy) {
				t.Errorf("Serves of a session with a path = %+v, %v, want the path as it stands: the end took a note alone", standing, err)
			}
			if after := everyRow(t, s); after != before {
				t.Errorf("the day of the last use was stored after the end:\nbefore %s\nafter %s", before, after)
			}
			if asked != 3 {
				t.Errorf("the judge was asked %d times, want once before each of the 3 writes", asked)
			}
			if _, err := s.Serves(ctx, offered, listener); err != nil {
				t.Fatal(err)
			}
			serves(t, s, offered, listener)
			if after := everyRow(t, s); after == before {
				t.Error("the day of the last use is not stored for a caller that has not ended")
			}
		})
	}
}

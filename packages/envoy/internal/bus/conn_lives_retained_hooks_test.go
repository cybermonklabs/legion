//go:build testhooks

package bus

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStatusFollowWithinKeepsLiveAndClosedInitialization(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		closed, ended bool
	}{
		{"live", false, false},
		{"live_after_cancellation", false, true},
		{"closed", true, false},
		{"closed_after_cancellation", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				conn, closeConn := statusContextConnection(t)
				defer closeConn()
				if row.closed {
					conn.Close()
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if row.ended {
					cancel()
				}
				RetainRequests(ctx, func(ctx context.Context) { followStatusWithin(ctx, conn) })
				life := followed(conn)
				if row.closed {
					if life != nil {
						t.Fatal("the status follow registered a life for an already-closed connection")
					}
					return
				}
				if life == nil || !life.reportsUp() {
					t.Fatal("the status follow did not initialize the live connection's connected status")
				}
				connLives.mu.Lock()
				follows := life.follows
				connLives.mu.Unlock()
				if follows != 1 {
					t.Fatalf("the status follow registered %d follows, want one", follows)
				}
			})
		})
	}
}

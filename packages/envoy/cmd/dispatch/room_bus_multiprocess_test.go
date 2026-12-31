//go:build multiprocess && testhooks

package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAKilledSendersSignalIsReread(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "DEAD")
	pair.a.createProject(t, project, "A committed signal outlives its sender")
	issue, artifactID := pair.a.createIssueIn(t, project, "An idle browser learns a lost close", "Only the close changes.")
	browser := currentRoomProofBrowser(t, pair.b, artifactID, "alice")
	setProcessRoomFaults(t, pair.b, processRoomFaults{
		DropReceived: []string{"relay", "signal", "query", "owner"},
		DropLegacy:   legacyRoomStateChannels,
	})
	setProcessRoomFaults(t, pair.a, processRoomFaults{Hold: []string{"signal"}})
	closed := make(chan error, 1)
	go func() {
		_, err := pair.a.tryCallWithin(testwait.Context(t), http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"done"}`, http.StatusOK)
		closed <- err
	}()
	var committed time.Time
	testwait.Until(t, "the close to commit while its sender holds the bus signal unpublished", func() (string, bool) {
		var at *time.Time
		if err := pair.database.Pool.QueryRow(testwait.Context(t), `select closed_at from issues where key = $1`, issue).Scan(&at); err != nil {
			t.Fatalf("read the committed close: %v", err)
		}
		held := readProcessRoomFaults(t, pair.a).Held
		if at != nil {
			committed = *at
		}
		return fmt.Sprintf("committed=%v held=%d", at, held), at != nil && held > 0
	})
	pair.a.kill(t)
	testwait.Receive(t, "the killed sender's HTTP request to end", closed)
	requireRoomEndedBy(t, browser.ended, committed, 15*time.Second, "the receiver's idle browser after its sender died before publish")
	currentRoomProofBrowserWithScope(t, pair.b, artifactID, "alice", "readonly")
	var isClosed bool
	if err := pair.database.Pool.QueryRow(context.Background(), `select closed_at is not null from issues where key = $1`, issue).Scan(&isClosed); err != nil || !isClosed {
		t.Fatalf("the close did not remain stored after sender death: closed=%t error=%v", isClosed, err)
	}
}

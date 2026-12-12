package api

import (
	"fmt"
	"testing"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Resume uses the maintenance context, not the defining person's request. The common frame
// sender still judges current session sight and carries a private source on the private transport.
func TestTheDefinitionRecoverySweepKeepsCurrentSightAndPrivateTransport(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, transport  string
		private, allowed bool
	}{
		{name: "public", allowed: true},
		{name: "private allowed", private: true, allowed: true, transport: "RWD"},
		{name: "private refused", private: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSourceQuestionRig(t)
			ask := rig.ask(rewriteQuestion + " The store holds it.")
			defined, question := rig.sentSideQuestion(ask)
			// Stand the committed definition where a process stopped before sending it. Discard
			// only the fixture's first recorded frame, so requireTransport judges the resumed send.
			rig.listener.mu.Lock()
			rig.listener.sends = nil
			rig.listener.mu.Unlock()
			if row.private {
				rig.private(t, row.allowed)
			}
			if _, err := rig.database.Pool.Exec(t.Context(), `
				update definitions set question_owed = true, created_at = now() - $2::interval - interval '1 second'
				where id = $1::uuid`, defined.ID, intervalOf(dispatchenvoy.CallWindow)); err != nil {
				t.Fatalf("strand the committed side question: %v", err)
			}
			messages := countRows(t, rig.database, `select count(*) from messages`)
			events := countRows(t, rig.database, `select count(*) from events`)
			for pass := range 2 {
				if err := rig.served.resumeOwedDeliveries(store.WithSystemWork(t.Context())); err != nil {
					t.Fatalf("recovery pass %d: %v", pass+1, err)
				}
				frames := rig.definitionFrames(defined.ID)
				stored := rig.storedSideQuestion(defined.ID)
				if stored.owed {
					t.Fatalf("recovery pass %d left the definition owed: %v", pass+1, stored)
				}
				if row.allowed {
					if len(frames) != 1 || !stored.asks(askWriter, question) {
						t.Fatalf("recovery pass %d: frames %+v, stored %v; want the one resumed question %q", pass+1, frames, stored, question)
					}
					rig.requireTransport(t, defined.ID, row.transport)
				} else if len(frames) != 0 || !stored.cleared() {
					t.Fatalf("recovery sent a source-hidden question: frames %+v, stored %v", frames, stored)
				}
			}
			for _, count := range []struct {
				table string
				want  int64
			}{{"messages", messages}, {"events", events}} {
				if got := countRows(t, rig.database, fmt.Sprintf("select count(*) from %s", count.table)); got != count.want {
					t.Errorf("recovery changed %s rows from %d to %d", count.table, count.want, got)
				}
			}
		})
	}
}

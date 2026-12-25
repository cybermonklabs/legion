//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (r *providerErrorLive) awaitTaskTaken(token claim.Token, session, text string) (paneTask, time.Time) {
	r.t.Helper()
	var published paneTask
	r.await(fmt.Sprintf("the listener to store %s's task %q for session %s", token, text, session), 2*time.Minute, func() bool {
		for _, task := range r.envoy.tasksTo(token) {
			if task.Status == http.StatusOK && task.Holder == session && task.EventID != "" &&
				strings.Contains(task.Message, text) {
				published = task
				return true
			}
		}
		return false
	})
	tookAt := r.awaitCardTake(published, cardTakeBound)
	r.note("%s took delivery %s published for session %s as event %s", token, published.DeliveryID, session, published.EventID)
	return published, tookAt
}

func (r *providerErrorLive) awaitCardTake(task paneTask, within time.Duration) time.Time {
	r.t.Helper()
	return r.awaitLogFrom(fmt.Sprintf("%s to take delivery %s from Envoy card %s", task.Claim, task.DeliveryID, task.EventID),
		0, within, func(line loggedRecord) bool {
			return line.Message == taskCardTakenMessage && line.Attrs["claim"] == string(task.Claim) &&
				line.Attrs["delivery"] == task.DeliveryID && line.Attrs["eventID"] == task.EventID
		}).at
}

func (r *providerErrorLive) awaitFirstSend(token claim.Token, task string) time.Time {
	r.t.Helper()
	var at time.Time
	r.await(string(token)+" to be sent the task its start left pending", paneReady, func() bool {
		held := r.claim(token)
		if held.Pending == nil || held.Pending.Task != task || held.Pending.DeliveredAt == nil {
			return false
		}
		at = *held.Pending.DeliveredAt
		return true
	})
	return at
}

func (r *providerErrorLive) publishedUnderNewKeys(token claim.Token, held api.OperatorClaim, sends int) []paneTask {
	r.t.Helper()
	if held.Pending == nil {
		r.t.Fatalf("%s holds no task whose publishes to read", token)
	}
	var stored, elsewhere []paneTask
	r.await(fmt.Sprintf("the listener to store %s's task for its session %d times", token, sends), time.Minute, func() bool {
		stored, elsewhere = nil, nil
		for _, task := range r.envoy.tasksTo(token) {
			switch {
			case task.DeliveryID != held.Pending.ID || task.Status != http.StatusOK:
			case task.Holder != held.Session:
				elsewhere = append(elsewhere, task)
			case task.EventID != "":
				stored = append(stored, task)
			}
		}
		return len(stored) >= sends
	})
	if len(elsewhere) != 0 {
		r.t.Fatalf("the listener stored delivery %s for another session than %s's own, %s: %+v",
			held.Pending.ID, token, held.Session, elsewhere)
	}
	keys := map[string]bool{}
	for _, task := range stored {
		if keys[task.DedupeKey] {
			r.t.Fatalf("the listener stored delivery %s twice under the key %s", task.DeliveryID, task.DedupeKey)
		}
		keys[task.DedupeKey] = true
	}
	r.note("the listener stored delivery %s for session %s under %d distinct keys",
		held.Pending.ID, held.Session, len(stored))
	return stored[:sends]
}

func (r *providerErrorLive) awaitWarmedUp(issue string) {
	r.t.Helper()
	seeded := r.seededFor(issue)
	token := r.token(seeded.key, seeded.role)
	r.await(string(token)+" to answer the warm-up task its start left pending", paneReady, func() bool {
		held := r.claim(token)
		return held.Pending == nil && held.State != string(supervise.StateWorking)
	})
	if got := r.stands[seeded.provider].requestsHolding(seeded.marker); got == 0 {
		r.t.Fatalf("the %s stand-in answered no request carrying %s's warm-up task", seeded.provider, token)
	}
	r.note("%s answered the warm-up task its start left pending (%q) and holds nothing, so what it is given next is this step's",
		token, seeded.task)
}

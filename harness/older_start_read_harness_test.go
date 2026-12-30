package daemon

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestAStartOfAnOlderReleaseLosesNoApprovalThatItDoesNotName(t *testing.T) {
	up, err := os.ReadFile(os.Getenv("APPROVAL_STORAGE_MIGRATION"))
	if err != nil {
		t.Fatal(err)
	}
	back, err := migrations.WayBack(20261230125723)
	if err != nil {
		t.Fatal(err)
	}
	for _, release := range []string{"shared", "older"} {
		for _, tc := range []struct{ state, row, held, told string }{
			{"another-step", "spec artifact-spec 7/8", "outbox:900", "A person approved version 7 of the primary document"},
			{"another-document", "criteria artifact-replaced 7/8", "outbox:900", "A person approved version 7 of the Verification document"},
			{"moved-from-a-replaced-start", "criteria artifact-criteria 7/8", "outbox:901", "A person approved version 7 of the Verification document"},
		} {
			for _, start := range []string{"sent already", "sent by this release", "left with nothing to say"} {
				t.Run(fmt.Sprintf("%s, %s, the start is %s", release, tc.state, start), func(t *testing.T) {
					c := newApprovalRig(t)
					if _, err := c.pool.Exec(t.Context(), back); err != nil {
						t.Fatalf("give the store the older key: %v", err)
					}
					loadApprovalState(t, c.pool, release+"-start-holds-"+tc.state)
					if _, err := c.pool.Exec(t.Context(), string(up)); err != nil {
						t.Fatalf("upgrade the store: %v", err)
					}
					c.approvalsAre("after the upgrade", tc.row+" held by "+tc.held)
					claims, err := snapshotClaims(t.Context(), c.sup.store, "infra")
					if err != nil || len(claims) != 1 || claims[0].Pending == nil {
						t.Fatalf("the claims after the upgrade = %+v (%v), want the architect with its start", claims, err)
					}
					architect, task := claims[0], *claims[0].Pending
					tasks := owingWhatATaskLeaves(keptClaimStore{Store: c.sup.store}, c.sup.store, c.runner.engine)
					if start == "sent by this release" {
						if _, err := c.pool.Exec(t.Context(), "update issues set phase = 'admitted' where key = 'INFRA-12'"); err != nil {
							t.Fatalf("put the root where its start has a text of its own: %v", err)
						}
					}
					if start != "sent already" {
						runtime := &workflowRuntime{pool: c.pool, records: c.runner.records, engine: c.runner.engine, gatedSteps: bothDesignSteps}
						text, kept, news, err := runtime.rootTask(t.Context(), architect, task)
						if err != nil {
							t.Fatalf("write the start's text: %v", err)
						}
						if empty := start == "left with nothing to say"; (text == "") != empty || strings.Contains(text, tc.told) {
							t.Fatalf("the start says %q, want no approval in it, and no text: %t", text, empty)
						}
						task.Task, task.Kept, task.News = text, kept, news
					}
					if task.Task == "" {
						if _, err := tasks.RetireDelivery(t.Context(), architect, task.ID); err != nil {
							t.Fatalf("retire the start as the supervisor retires a task with no text: %v", err)
						}
					} else {
						if err := tasks.PutDelivery(t.Context(), architect.Token, task); err != nil {
							t.Fatalf("store the start's text: %v", err)
						}
						task.ConfirmedAt = c.clock.Add(time.Minute)
						if _, err := tasks.PutClaimAndDelivery(t.Context(), architect, task); err != nil {
							t.Fatalf("confirm the start: %v", err)
						}
					}
					c.approvalsAre("once the start ended", tc.row+" claimed")
					c.queuedOne()
					if said := c.notice.CatchUp.Decided; strings.Count(said, tc.told) != 1 {
						t.Errorf("the catch-up says %q, want %q once", said, tc.told)
					}
					c.sends(notify.Published{}, nil)
					c.approvalsAre("once the architect read the catch-up")
					if left := catchUpRows(t, c.pool, "INFRA-12"); len(left) != 0 {
						t.Errorf("%d catch-ups are left, want none", len(left))
					}
				})
			}
		}
	}
}

// TestAStartThatAnOlderReleaseTookBackLosesNoApproval reads what TestSaveTheStartThatWasTakenBack saved. The task alone names the approval.
func TestAStartThatAnOlderReleaseTookBackLosesNoApproval(t *testing.T) {
	const told = "A person approved version 7 of the Verification document"
	up, err := os.ReadFile(os.Getenv("APPROVAL_STORAGE_MIGRATION"))
	if err != nil {
		t.Fatal(err)
	}
	back, err := migrations.WayBack(20261230125723)
	if err != nil {
		t.Fatal(err)
	}
	for _, release := range []string{"shared", "older"} {
		for _, end := range []string{"sent again", "retired", "taken over by a task launch"} {
			t.Run(release+", the start is "+end, func(t *testing.T) {
				c := newApprovalRig(t)
				if _, err := c.pool.Exec(t.Context(), back); err != nil {
					t.Fatalf("give the store the older key: %v", err)
				}
				loadApprovalState(t, c.pool, release+"-start-was-taken-back")
				c.approvalsAre("in the older release")
				if _, err := c.pool.Exec(t.Context(), string(up)); err != nil {
					t.Fatalf("upgrade the store: %v", err)
				}
				claims, err := snapshotClaims(t.Context(), c.sup.store, "infra")
				if err != nil || len(claims) != 1 || claims[0].Pending == nil {
					t.Fatalf("the claims after the upgrade = %+v (%v), want the architect with its start", claims, err)
				}
				architect, task := claims[0], *claims[0].Pending
				tasks := owingWhatATaskLeaves(keptClaimStore{Store: c.sup.store}, c.sup.store, c.runner.engine)
				var said string
				if end == "retired" {
					if _, err := tasks.RetireDelivery(t.Context(), architect, task.ID); err != nil {
						t.Fatalf("retire the start: %v", err)
					}
				} else {
					if end == "sent again" {
						runtime := &workflowRuntime{pool: c.pool, records: c.runner.records, engine: c.runner.engine, gatedSteps: bothDesignSteps}
						if task.Task, task.Kept, task.News, err = runtime.rootTask(t.Context(), architect, task); err != nil {
							t.Fatalf("write the start's text: %v", err)
						}
						said = task.Task
					} else {
						task.Task, task.Generation = "Do the task default.", 0
						task.TaskLaunch = &claim.TaskLaunch{Issue: "INFRA-12", Task: "default", Attempt: "attempt-1", Launch: 1}
					}
					if err := tasks.PutDelivery(t.Context(), architect.Token, task); err != nil {
						t.Fatalf("store the task's text: %v", err)
					}
					task.ConfirmedAt = c.clock.Add(time.Minute)
					if _, err := tasks.PutClaimAndDelivery(t.Context(), architect, task); err != nil {
						t.Fatalf("confirm the task: %v", err)
					}
				}
				if left := catchUpRows(t, c.pool, "INFRA-12"); len(left) != 0 {
					c.queuedOne()
					said += c.notice.CatchUp.Decided
					c.sends(notify.Published{}, nil)
				}
				if times := strings.Count(said, told); times != 1 {
					t.Errorf("the architect hears %q %d times after the upgrade, want once, in %q", told, times, said)
				}
				c.approvalsAre("once the architect heard it")
			})
		}
	}
}

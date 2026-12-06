package api

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A held task's claim view names the hold its delivery records (supervise.Delivery.BackgroundHold):
// the holder's role, read from the name its token ends in, the kinds its report named and the time
// of the report that opened the hold, on the view both agent surfaces carry (ClaimViewOf), beside
// every other fact of the task. The operator's view of the same claim names those three and the
// hold's episode (operatorView). An agent surface names no token, no holder generation, no episode
// and no notice mark. The hold of the held claim's own work names that claim's own role; a hold
// whose report named no kinds carries no `kinds`; a holder whose token names no agent of an issue
// is served with no role rather than with its token; and a task no hold holds carries no key.
func TestAPendingTaskViewCarriesItsBackgroundHold(t *testing.T) {
	since := time.Date(2026, 12, 6, 9, 30, 0, 0, time.UTC)
	queued := since.Add(-time.Minute)
	holder := claim.Token("legion-legion-legion-209-tester")
	heldBy := func(hold *supervise.BackgroundHold) supervise.Claim {
		return supervise.Claim{
			Token: "legion-legion-legion-209-implementer", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleImplementer,
			Generation: 3, State: supervise.StateReady, Session: "ses_implementer_209",
			Pending: &supervise.Delivery{ID: "dlv-held", Task: "Implement the plan's default task.", Phase: phase.Implementing,
				Generation: 3, QueuedAt: queued, SendFailures: 1, LastSendError: "post the prompt: connection refused",
				BackgroundHold: hold},
		}
	}
	held := &supervise.BackgroundHold{Holder: holder, HolderGeneration: 7, Kinds: []string{"async-job", "subagent"},
		Since: since, Episode: "episode-held-7", NoticeQueued: true}

	for _, tc := range []struct {
		name string
		hold *supervise.BackgroundHold
		want *BackgroundHoldView
	}{
		{name: "another role's work", hold: held,
			want: &BackgroundHoldView{Role: claim.Agent(claim.RoleTester), Kinds: []string{"async-job", "subagent"}, Since: since}},
		{name: "the claim's own work",
			hold: &supervise.BackgroundHold{Holder: "legion-legion-legion-209-implementer", HolderGeneration: 3,
				Kinds: []string{"claude-background-task"}, Since: since, Episode: "episode-own"},
			want: &BackgroundHoldView{Role: claim.Agent(claim.RoleImplementer), Kinds: []string{"claude-background-task"}, Since: since}},
		{name: "a report that named no kinds",
			hold: &supervise.BackgroundHold{Holder: holder, HolderGeneration: 7, Since: since, Episode: "episode-no-kinds"},
			want: &BackgroundHoldView{Role: claim.Agent(claim.RoleTester), Since: since}},
		{name: "a holder whose token names no agent of an issue",
			hold: &supervise.BackgroundHold{Holder: claim.ControllerToken("legion"), HolderGeneration: 1,
				Kinds: []string{"subagent"}, Since: since, Episode: "episode-controller"},
			want: &BackgroundHoldView{Kinds: []string{"subagent"}, Since: since}},
		{name: "no hold"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := heldBy(tc.hold)
			view := ClaimViewOf(c)
			want := &PendingTaskView{Phase: phase.Implementing, QueuedAt: queued, SendFailures: 1,
				LastSendError: "post the prompt: connection refused", BackgroundHold: tc.want}
			if !reflect.DeepEqual(view.PendingTask, want) {
				t.Errorf("the claim view's pendingTask = %+v with hold %+v, want %+v with hold %+v",
					view.PendingTask, view.PendingTask.BackgroundHold, want, tc.want)
			}

			// What the wire carries of it: the three facts, `role` and `kinds` only where they are
			// held, and nothing of the daemon's bookkeeping of the holder's notice.
			task, _ := wireOf(t, view)["pendingTask"].(map[string]any)
			served, carried := task["backgroundHold"].(map[string]any)
			if carried != (tc.want != nil) {
				t.Fatalf("the claim view's pendingTask carries backgroundHold = %v, want %v: %s", carried, tc.want != nil, canonicalOf(t, task))
			}
			if tc.want != nil {
				keys := []string{"since"}
				if tc.want.Role != "" {
					keys = append(keys, "role")
				}
				if len(tc.want.Kinds) > 0 {
					keys = append(keys, "kinds")
				}
				slices.Sort(keys)
				if got := slices.Sorted(maps.Keys(served)); !slices.Equal(got, keys) {
					t.Errorf("the claim view's backgroundHold carries %v, want %v: %s", got, keys, canonicalOf(t, served))
				}
				if served["since"] != since.Format(time.RFC3339) {
					t.Errorf("the claim view's backgroundHold is since %v, want %s", served["since"], since.Format(time.RFC3339))
				}
				encoded, err := json.Marshal(view)
				if err != nil {
					t.Fatalf("marshal the claim view: %v", err)
				}
				for _, leak := range []string{string(tc.hold.Holder), tc.hold.Episode, "holderGeneration", "episode", "noticeQueued"} {
					if strings.Contains(string(encoded), leak) {
						t.Errorf("the claim view carries %q, which no agent surface serves: %s", leak, encoded)
					}
				}
			}

			// The operator's view: the same three facts and the episode.
			operated := operatorView(c, supervise.StepRecord{}).Pending
			if operated == nil {
				t.Fatal("the operator view carries no pending task")
			}
			if tc.want == nil {
				if operated.BackgroundHold != nil {
					t.Errorf("the operator view's pending task carries %+v, want no backgroundHold", operated.BackgroundHold)
				}
				return
			}
			wantOperated := &DeliveryBackgroundHoldView{BackgroundHoldView: *tc.want, Episode: tc.hold.Episode}
			if !reflect.DeepEqual(operated.BackgroundHold, wantOperated) {
				t.Errorf("the operator view's backgroundHold = %+v, want %+v", operated.BackgroundHold, wantOperated)
			}
			pending, _ := wireOf(t, operatorView(c, supervise.StepRecord{}))["pending"].(map[string]any)
			if hold, _ := pending["backgroundHold"].(map[string]any); hold["episode"] != tc.hold.Episode ||
				hold["since"] != since.Format(time.RFC3339) {
				t.Errorf("the operator view's pending.backgroundHold is %v, want the episode %q beside the hold's facts", hold, tc.hold.Episode)
			}
		})
	}
}

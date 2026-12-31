package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAPersonsLinkOfARunningRootIsToldOnce(t *testing.T) {
	t.Parallel()
	r := newPendingBasisRig(t, nil)
	parent, root := r.runningRoot("Quarterly billing overhaul"), r.runningRoot("Ledger export rewrite")
	generation := r.record(root.Key).Generation
	r.linkUnder(root, parent, true, 0)
	toldOnce := func(when string) {
		t.Helper()
		r.dispatchRowsDone(root.Key)
		notices := writtenNotices(t, r.pool, parent.Key, "child-status")
		if len(notices) != 1 {
			t.Fatalf("%s the architect of %s holds %d notices that %s stays its own tree, want one: %+v", when, parent.Key, len(notices), root.Key, notices)
		}
		comments := slices.DeleteFunc(r.daemonPosts(root.Key), func(body string) bool { return !strings.Contains(body, notices[0].Reason) })
		if len(comments) != 1 {
			t.Fatalf("%s %s holds %d comments that it stays its own tree, want one: %q", when, root.Key, len(comments), comments)
		}
	}
	toldOnce("after the link")

	linked := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.changed("parent") })
	r.deliverAgain(root.Key, linked)
	toldOnce("after a second delivery of the link")
	r.restart()
	r.deliverAgain(root.Key, linked)
	toldOnce("after a restart and a third delivery of the link")

	if got := r.record(root.Key); got.Tree != root.Key || got.ToldParent != parent.Key || got.StoppedBy != "" || got.Generation != generation {
		t.Fatalf("%s is recorded in the tree of %s under %v, stopped by %q at generation %d; want its own tree under %s, running on at generation %d",
			root.Key, got.Tree, got.ToldParent, got.StoppedBy, got.Generation, parent.Key, generation)
	}
}

func TestARunningRootStopsWhenAPersonLinksAndParksIt(t *testing.T) {
	t.Parallel()
	r := newPendingBasisRig(t, nil)
	parent := r.runningRoot("Quarterly billing overhaul")
	for _, tc := range []struct {
		title string
		edits []map[string]any
	}{
		{"Harbor crane scheduler", []map[string]any{{"parent": parent.Key, "status": "backlog"}}},
		{"Violin tuning assistant", []map[string]any{{"parent": parent.Key}, {"status": "backlog"}}},
	} {
		root := r.runningRoot(tc.title)
		for _, edit := range tc.edits {
			r.patch(root.Key, asPerson, edit)
		}
		stopped := r.stoppedByItsPark(root)
		if stopped.Tree != root.Key || stopped.Parent == nil || *stopped.Parent != parent.Key {
			t.Fatalf("%s stopped in the tree of %s under %v, want its own tree under %s", root.Key, stopped.Tree, stopped.Parent, parent.Key)
		}
		r.deliverAgain(root.Key, r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool {
			return e.changed("status") && e.status() == "backlog"
		}))
		if again := r.stoppedByItsPark(root); again.Generation != stopped.Generation {
			t.Fatalf("%s stands at generation %d after a second delivery of its park, want %d", root.Key, again.Generation, stopped.Generation)
		}
		if told := outboxWrites(t, r.pool, root.Key, record.OutboxKindReparentSeed); told != 1 {
			t.Errorf("the daemon decided %d times to tell that %s stays its own tree, want once", told, root.Key)
		}
	}
}

func TestAPersonsTodoRunsAParkedRootAgainUnderItsNewParent(t *testing.T) {
	t.Parallel()
	r := newPendingBasisRig(t, nil)
	parent := r.runningRoot("Quarterly billing overhaul")
	for _, tc := range []struct {
		title string
		edits []map[string]any
	}{
		{"Orchard frost warning", []map[string]any{{"parent": parent.Key, "status": "todo"}}},
		{"Glacier telemetry probe", []map[string]any{{"parent": parent.Key}, {"status": "todo"}}},
	} {
		root := r.runningRoot(tc.title)
		r.setStatus(root.Key, "backlog")
		stopped := r.stoppedByItsPark(root)
		launched := r.architectLaunches(root.Key)
		for _, edit := range tc.edits {
			r.patch(root.Key, asPerson, edit)
			if _, resumes := edit["status"]; !resumes {
				testwait.Eventually(t, "the parent edit of "+root.Key+" to apply before its todo", func() bool {
					got := r.record(root.Key)
					return got.ToldParent == parent.Key
				})
				if got := r.record(root.Key); got.StoppedBy != root.Key || got.Generation != stopped.Generation {
					t.Fatalf("the parent edit resumed %s before its todo: stopped by %q at generation %d, want itself at generation %d",
						root.Key, got.StoppedBy, got.Generation, stopped.Generation)
				}
			}
		}
		todo := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool {
			return e.changed("status") && e.status() == "todo"
		})
		settled(t, r.d, "run "+root.Key+" again under "+parent.Key, func(s api.State) bool {
			return slices.Contains(s.Admission.Active, root.Key) && s.Issues[root.Key].Generation == stopped.Generation+1
		})
		if got := r.record(root.Key); got.Tree != root.Key || got.Parent == nil || *got.Parent != parent.Key || got.StoppedBy != "" ||
			got.ReadmittedSeq != todo.Seq {
			t.Fatalf("%s runs again in the tree of %s under %v, stopped by %q on todo %d; want its own tree under %s with no stop on its first todo %d",
				root.Key, got.Tree, got.Parent, got.StoppedBy, got.ReadmittedSeq, parent.Key, todo.Seq)
		}
		testwait.Eventually(t, "the architect of "+root.Key+" to start again under "+parent.Key, func() bool { return r.architectLaunches(root.Key) > launched })
		t.Logf("LIVE the architect of %s was started %d times before its todo at %d and %d times after it", root.Key, launched, todo.Seq, r.architectLaunches(root.Key))
	}
}

func (r *personHandoverRig) runningRoot(title string) scratchIssue {
	r.t.Helper()
	root := r.create(asSession, title, map[string]any{"labels": []string{"legion"}})
	r.admit(root.Key)
	return root
}

func (r *personHandoverRig) stoppedByItsPark(root scratchIssue) record.Issue {
	t := r.t
	t.Helper()
	settled(t, r.d, "release the slot of "+root.Key+" once a person parked it", func(s api.State) bool {
		return !slices.Contains(s.Admission.Active, root.Key)
	})
	r.cleaned(root.Key)
	recorded := r.record(root.Key)
	if recorded.Status != "backlog" || recorded.StoppedBy != root.Key {
		t.Fatalf("%s is recorded at %s, stopped by %q, want it at backlog, stopped by itself", root.Key, recorded.Status, recorded.StoppedBy)
	}
	return recorded
}

func (e scratchEvent) changed(field string) bool {
	var payload struct {
		Changed []string `json:"changed"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	return slices.Contains(payload.Changed, field)
}

func (r *personHandoverRig) deliverAgain(key string, event scratchEvent) {
	t := r.t
	t.Helper()
	js, subject := r.bus(), dispatchSubject(key, event.Type)
	ack, err := js.Publish(testwait.Context(t), subject, r.busMessage(js, subject, event).Data)
	if err != nil {
		t.Fatalf("deliver %s again: %v", event.factID(), err)
	}
	dispatchHandled(t, js, r.cfg.Project, ack.Sequence)
}

func (r *personHandoverRig) bus() jetstream.JetStream {
	r.t.Helper()
	js, err := jetstream.New(testnats.Connect(r.t, r.cfg.NatsURLs[0]))
	if err != nil {
		r.t.Fatalf("open JetStream: %v", err)
	}
	return js
}

func (r *personHandoverRig) busMessage(js jetstream.JetStream, subject string, event scratchEvent) *jetstream.RawStreamMsg {
	t := r.t
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	next := uint64(1)
	return testwait.Until(t, fmt.Sprintf("Dispatch event %s to be on %s", event.factID(), subject), func() (*jetstream.RawStreamMsg, bool) {
		for {
			message, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(subject))
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				return nil, false
			}
			if err != nil {
				t.Fatalf("read the messages on %s from %d: %v", subject, next, err)
			}
			var envelope struct {
				EventID string `json:"event_id"`
			}
			if json.Unmarshal(message.Data, &envelope) == nil && envelope.EventID == event.factID() {
				return message, true
			}
			next = message.Sequence + 1
		}
	})
}

func (r *personHandoverRig) architectLaunches(key string) int {
	architect, launches := r.architectToken(key), 0
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect {
			launches++
		}
	}
	return launches
}

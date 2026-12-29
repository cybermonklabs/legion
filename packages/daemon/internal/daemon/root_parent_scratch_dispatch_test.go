package daemon

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAPersonSetsARootThatRanUnderALiveTree(t *testing.T) {
	t.Parallel()
	r := newPendingBasisRig(t, nil)
	labelled := map[string]any{"labels": []string{"legion"}}
	parent := r.create(asSession, "Quarterly billing overhaul", labelled)
	r.admit(parent.Key)
	running := func(title string) scratchIssue {
		root := r.create(asSession, title, labelled)
		r.admit(root.Key)
		return root
	}
	stopped := func(root scratchIssue) {
		settled(t, r.d, "release the slot of "+root.Key+" once a person parked it", func(s api.State) bool {
			return !slices.Contains(s.Admission.Active, root.Key)
		})
		r.cleaned(root.Key)
		if recorded := r.record(root.Key); recorded.Status != "backlog" || recorded.StoppedBy != root.Key {
			t.Fatalf("%s is recorded at %s, stopped by %q, want it at backlog, stopped by itself", root.Key, recorded.Status, recorded.StoppedBy)
		}
	}

	twice := running("Ledger export rewrite")
	r.linkUnder(twice, parent, true, 0)
	told := func() [2]int {
		return [2]int{len(r.daemonPosts(twice.Key)), len(writtenNotices(t, r.pool, parent.Key, "child-status"))}
	}
	once := told()
	if once[1] != 1 {
		t.Fatalf("the architect of %s was told %d times that %s stays its own tree, want once", parent.Key, once[1], twice.Key)
	}
	r.deliverAgain(twice.Key, r.newestEvent(twice.Key, "issue.updated", func(e scratchEvent) bool { return e.parent() == parent.Key }))
	if again := told(); again != once {
		t.Errorf("after a second delivery %s has %d messages and its parent's architect %d notices, want %d and %d", twice.Key, again[0], again[1], once[0], once[1])
	}
	r.restart()
	r.quiet(twice.Key, parent.Key)
	if again := told(); again != once {
		t.Errorf("after a restart %s has %d messages and its parent's architect %d notices, want %d and %d", twice.Key, again[0], again[1], once[0], once[1])
	}

	oneEdit := running("Harbor crane scheduler")
	r.patch(oneEdit.Key, asPerson, map[string]any{"parent": parent.Key, "status": "backlog"})
	stopped(oneEdit)

	later := running("Violin tuning assistant")
	r.linkUnder(later, parent, true, 0)
	r.setStatus(later.Key, "backlog")
	stopped(later)

	for title, edits := range map[string][]map[string]any{
		"Glacier telemetry probe": {{"parent": parent.Key}, {"status": "todo"}},
		"Orchard frost warning":   {{"parent": parent.Key, "status": "todo"}},
	} {
		parked := running(title)
		r.setStatus(parked.Key, "backlog")
		stopped(parked)
		before := r.record(parked.Key).Generation
		for _, edit := range edits {
			r.patch(parked.Key, asPerson, edit)
		}
		settled(t, r.d, "run "+parked.Key+" again, which a person parked and set to todo under "+parent.Key, func(s api.State) bool {
			return slices.Contains(s.Admission.Active, parked.Key) && s.Issues[parked.Key].Generation == before+1
		})
		if recorded := r.record(parked.Key); recorded.Tree != parked.Key || recorded.Parent == nil || *recorded.Parent != parent.Key {
			t.Errorf("%s runs again in the tree of %s with the parent %v, want its own tree and %s", parked.Key, recorded.Tree, recorded.Parent, parent.Key)
		}
	}
}

func (e scratchEvent) parent() string {
	var payload struct {
		Parent string `json:"parent"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	return payload.Parent
}

// deliverAgain puts a second copy of the event's message in the stream and waits until the daemon has handled it.
func (r *personHandoverRig) deliverAgain(key string, event scratchEvent) {
	t := r.t
	t.Helper()
	r.applied(event)
	js, err := jetstream.New(testnats.Connect(t, r.cfg.NatsURLs[0]))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	subject := dispatchSubject(key, event.Type)
	for seq := uint64(1); ; {
		message, err := stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(subject))
		if err != nil {
			t.Fatalf("find the message of %s on %s from %d: %v", event.factID(), subject, seq, err)
		}
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if json.Unmarshal(message.Data, &envelope) == nil && envelope.EventID == event.factID() {
			ack, err := js.Publish(ctx, subject, message.Data)
			if err != nil {
				t.Fatalf("deliver %s again: %v", event.factID(), err)
			}
			dispatchHandled(t, js, r.cfg.Project, ack.Sequence)
			return
		}
		seq = message.Sequence + 1
	}
}

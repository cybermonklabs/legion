package daemon

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRemovingAParentsLegionLabelStopsARootedChild(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 2)
	r.boot()
	labelled := map[string]any{"labels": []string{"legion"}}
	parent := r.create(asSession, "Pavement repair initiative", labelled)
	r.admit(parent.Key)
	child := r.create(asSession, "Pothole report triage", labelled)
	r.admit(child.Key)
	linked := r.patch(child.Key, asPerson, map[string]any{"parent": parent.Key})
	linkedRootDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, child.Key,
		r.newestEvent(child.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == linked.LastSeq }))
	before := r.record(child.Key)
	state, _ := settled(t, r.d, "read the rooted child's slot", func(api.State) bool { return true })
	if before.Tree != child.Key || linked.Parent == nil || *linked.Parent != parent.Key || before.StoppedBy != "" || !record.InWorkflow(before) ||
		state.Issues[child.Key].Slot == nil || !slices.Contains(state.Admission.Active, child.Key) {
		t.Fatalf("the linked child must still run as its own admitted tree: record %+v, state %+v", before, state.Issues[child.Key])
	}
	removed := r.patch(parent.Key, asPerson, map[string]any{"labels": []string{"waves"}})
	linkedRootDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, parent.Key,
		r.newestEvent(parent.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == removed.LastSeq }))
	after := r.record(child.Key)
	if after.Tree != child.Key || after.StoppedBy != parent.Key || record.InWorkflow(after) {
		t.Fatalf("the parent's label removal did not stop the separately rooted child: before %+v, after %+v", before, after)
	}
	settled(t, r.d, "free the separately rooted child's slot", func(s api.State) bool {
		return s.Issues[child.Key].Slot == nil && !slices.Contains(s.Admission.Active, child.Key)
	})
}

func TestLinkingARunningRootTellsItAndItsParentArchitectOnce(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 2)
	listener := newNoticeListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	r.cfg.EnvoyURL = server.URL
	r.boot()

	labelled := map[string]any{"labels": []string{"legion"}}
	parent := r.create(asSession, "Bridge deck repairs", labelled)
	r.admit(parent.Key)
	root := r.create(asSession, "Bridge inspection report", labelled)
	r.admit(root.Key)
	for _, key := range []string{parent.Key, root.Key} {
		role := string(r.architectToken(key))
		listener.holds(role, r.architects[key].session)
		r.ready(key)
		if before := r.record(key); before.Parent != nil || before.Tree != key || !record.InWorkflow(before) {
			t.Fatalf("before the link, %s must run as a separate root: %+v", key, before)
		}
	}

	linked := r.patch(root.Key, asPerson, map[string]any{"parent": parent.Key})
	if linked.Parent == nil || *linked.Parent != parent.Key {
		t.Fatalf("Dispatch linked %s under %v, want %s", root.Key, linked.Parent, parent.Key)
	}
	event := r.newestEvent(root.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == linked.LastSeq })
	js, delivery := linkedRootDispatchEventHandled(t, r.cfg.NatsURLs[0], r.cfg.Project, root.Key, event)
	if after := r.record(root.Key); after.Parent == nil || *after.Parent != parent.Key || after.Tree != root.Key || !record.InWorkflow(after) {
		t.Fatalf("after the link, %s must still run as its own tree under Dispatch parent %s: %+v", root.Key, parent.Key, after)
	}

	prefix := fmt.Sprintf("%s is now a child of %s in Dispatch, and it stays a tree of its own in Legion:", root.Key, parent.Key)
	topic := notify.RoleTopicPrefix + string(r.architectToken(parent.Key))
	checkDeliveries := func(after string) {
		r.dispatchRowsDone(root.Key)
		testwait.Eventually(t, "the parent tree's child-status notice rows to finish", func() bool {
			var pending bool
			err := r.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'child-status')`,
				parent.Key, record.OutboxKindNotice).Scan(&pending)
			if err != nil {
				t.Fatalf("read the child-status notice rows of %s: %v", parent.Key, err)
			}
			return !pending
		})

		var comments []string
		for _, body := range r.daemonPosts(root.Key) {
			if strings.HasPrefix(body, prefix) {
				comments = append(comments, body)
			}
		}
		if len(comments) != 1 {
			t.Fatalf("after %s, Dispatch comments on %s saying it stays a tree of its own = %q, want one", after, root.Key, comments)
		}
		var notices []record.Notice
		for _, published := range listener.acceptedOn(topic) {
			if !strings.Contains(published.Payload, prefix) {
				continue
			}
			var notice record.Notice
			if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
				t.Fatalf("decode notice on %s: %v", topic, err)
			}
			notices = append(notices, notice)
		}
		commentText, _, _ := strings.Cut(comments[0], "\n\n<!-- legion-outbox:")
		if len(notices) != 1 || notices[0].Kind != "child-status" || notices[0].Role != claim.RoleArchitect || notices[0].Reason != commentText {
			t.Fatalf("after %s, notices to the architect of %s about the link = %+v, want one child-status notice with reason %q",
				after, parent.Key, notices, commentText)
		}
	}
	checkDeliveries("the person's link")

	ctx := testwait.Context(t)
	replay, err := js.Publish(ctx, delivery.Subject, delivery.Data)
	if err != nil {
		t.Fatalf("replay Dispatch event %s: %v", event.factID(), err)
	}
	if replay.Duplicate || replay.Sequence <= delivery.Sequence {
		t.Fatalf("replay of Dispatch event %s returned %+v, want a new delivery after sequence %d", event.factID(), replay, delivery.Sequence)
	}
	dispatchHandled(t, js, r.cfg.Project, replay.Sequence)
	checkDeliveries("a replay of the link")
}

func linkedRootDispatchEventHandled(t *testing.T, natsURL, project, issue string, event scratchEvent) (jetstream.JetStream, *jetstream.RawStreamMsg) {
	t.Helper()
	js, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	subject := dispatchSubject(project+"."+issue, event.Type)
	var delivery *jetstream.RawStreamMsg
	testwait.Eventually(t, fmt.Sprintf("Dispatch event %s on %s", event.factID(), subject), func() bool {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if err != nil || json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != event.factID() {
			return false
		}
		delivery = message
		return true
	})
	dispatchHandled(t, js, project, delivery.Sequence)
	return js, delivery
}

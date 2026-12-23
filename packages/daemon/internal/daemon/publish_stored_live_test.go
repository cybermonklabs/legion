package daemon

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

func TestPublishStoredRepeatNamesTheEventTheListenerStored(t *testing.T) {
	t.Parallel()
	const session, role = "ses_stored_repeat", "legion-demo-tester"
	listener := startIdleRigListener(t, testnats.URL(t), "stored-repeat")
	if status, body := listener.call("/v1/interests/subscribe", map[string]any{
		"session_id": session, "topics": []string{}, "self_subscribed": true,
		"delivery": map[string]any{"consumer": true, "epoch": "stored-repeat"},
	}); status != http.StatusOK {
		t.Fatalf("register session: HTTP %d: %s", status, body)
	}
	if status, body := listener.call("/v1/roles/set", map[string]any{
		"session_id": session, "role": role,
	}); status != http.StatusOK {
		t.Fatalf("claim role: HTTP %d: %s", status, body)
	}

	publisher := notify.New(listener.url, "")
	first, err := publisher.PublishStored(t.Context(), notify.RoleTopicPrefix+role, "a task", nil, "task-1")
	if err != nil || first.Holder != session || first.EventID == "" || first.Duplicate {
		t.Fatalf("first publish = %+v, %v; want a new event for %s", first, err, session)
	}
	repeat, err := publisher.PublishStored(t.Context(), notify.RoleTopicPrefix+role, "a task", nil, "task-1")
	if err != nil || repeat.Holder != session || !repeat.Duplicate || repeat.EventID != first.EventID {
		t.Fatalf("repeat publish = %+v, %v; want duplicate of event %s for %s", repeat, err, first.EventID, session)
	}
}

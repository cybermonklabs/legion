package daemon

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// A refused connection cannot have stored the notice. The core should retry it,
// not wait for a take or expiry of a copy that could not have reached Envoy.
func TestAKeptNoticeWhoseConnectionWasRefusedIsReadAsFailed(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	delivery, err := notify.New(server.URL, "").WithSourceSession(dispatch.DaemonSession("ACME")).PublishKeptNotice(t.Context(),
		"notifications.role.legion-acme-acme-9001-architect", "a notice", "a notice", "legion-outbox:1", notify.NoticeWindow{KeepFor: time.Hour})
	if err == nil {
		t.Fatalf("a publish to a closed port answered %+v with no error", delivery)
	}
	if got := noticeOutcome(delivery, err); got.Kind != notice.Failed {
		t.Fatalf("a refused connection (%v) is read as %+v; want failed, so the core can retry", err, got)
	}
}

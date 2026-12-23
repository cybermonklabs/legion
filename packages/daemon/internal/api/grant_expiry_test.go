package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/credential"
)

func TestExpiredControllerGrantCannotUpdateAnIssuePod(t *testing.T) {
	now := time.Now()
	h, _, _ := newArchitectHarness(t, credential.New(func() time.Time { return now }), nil)
	grant := controllerGrant(t, h)
	now = now.Add(time.Minute)
	refused(t, h.request(http.MethodPost, "/legion/v1/issues/pod-update",
		PodUpdateRequest{GrantID: grant.GrantID, Issue: "LEGION-208"}, nil), http.StatusForbidden, "GRANT_EXPIRED")
}

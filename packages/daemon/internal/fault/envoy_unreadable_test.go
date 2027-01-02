package fault_test

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/controller"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
)

func TestAnUnreadableEnvoy404GivesNeitherCallerARoleVerdict(t *testing.T) {
	const project, session = "demo", "ses_controller"
	role := string(claim.ControllerToken(project))
	for _, tc := range []struct{ name, body string }{
		{"proxy page", "<html>Not Found</html>"},
		{"empty body", ""},
		{"unrelated JSON", `{"status":404,"message":"route not found"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/v1/roles/"+role {
					t.Errorf("lookup was %s %s, want GET /v1/roles/%s", r.Method, r.URL.Path, role)
				}
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer listener.Close()

			probe := controller.NewProber(controller.ProberOptions{
				EnvoyURL: listener.URL, Project: project, Log: slog.New(slog.DiscardHandler),
			})
			if got := probe.Probe(t.Context(), session); got != controller.Unknown {
				t.Errorf("Probe = %q, want unknown and no liveness verdict", got)
			}

			holder, err := notify.New(listener.URL, "").RoleHolder(t.Context(), role)
			var refused *notify.RoleLookupRefused
			var failure *fault.Error
			if holder != (notify.Holder{}) || errors.As(err, &refused) || !errors.As(err, &failure) ||
				failure.Class != fault.Transient || failure.Code != fault.UnknownCode {
				t.Errorf("RoleHolder = (%q, %q, %v), want no holder verdict and a retryable transient (unknown) error", holder.Session, holder.State, err)
			}
		})
	}
}

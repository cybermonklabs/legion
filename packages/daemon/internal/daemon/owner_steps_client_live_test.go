//go:build e2e

package daemon

import (
	"fmt"
	"net/http"
	"strings"
)

func refused(outcome clientOutcome, status int, code string) error {
	if outcome.OK || outcome.Error != "LegionDaemonApiError" || outcome.Status != status || outcome.Code != code {
		return fmt.Errorf("the client %s, want LegionDaemonApiError %d %s", outcome, status, code)
	}
	return nil
}

// staleVersionReason is the daemon's reason for refusing a registration of a plan version that
// Dispatch has not selected (packages/daemon/internal/api/task_plan.go).
const staleVersionReason = "Dispatch selected another document version."

// planRefused reports whether the client's register_plan was refused with 409 PLAN_REFUSED for
// the given reason.
func planRefused(outcome clientOutcome, reason string) error {
	if err := refused(outcome, http.StatusConflict, "PLAN_REFUSED"); err != nil {
		return err
	}
	if !strings.Contains(outcome.Message, reason) {
		return fmt.Errorf("the client %s, want the refusal to say %q", outcome, reason)
	}
	return nil
}

package daemon

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// TestAStepWriteNamingTheDaemonIsTakenOnlyOnItsProof sends one step record body three ways to a
// scratch Dispatch process. The first two use the shared bearer and the third uses the daemon's
// signed credential. The shared bearer acting as another session is refused on identity. The
// shared bearer acting as the issue's own daemon session is refused because the credential does
// not prove that session. The daemon's signed credential writes the same body. Only the second
// case tells the proof check apart from the identity check: with the proof check removed, the
// first case still passes and the second fails.
func TestAStepWriteNamingTheDaemonIsTakenOnlyOnItsProof(t *testing.T) {
	t.Parallel()
	r := newHistoricalStepReader(t)
	daemon := dispatch.DaemonSession(r.cfg.Project)
	id := uuid.NewString()
	path := "/api/v1/issues/" + r.key + "/steps/" + id
	startedAt := time.Now().UTC().Format(time.RFC3339)
	write := func(actor string) map[string]any {
		return map[string]any{
			"actor": map[string]string{"kind": "session", "id": actor}, "task": "default", "step": 1, "kind": "step",
			"role": "planner", "type": "planning", "agent": string(r.token(claim.RolePlanner)), "generation": 1,
			"started_at": startedAt,
		}
	}
	holds := func(t *testing.T) bool {
		t.Helper()
		read, err := r.readSteps()
		if err != nil {
			t.Fatalf("read the steps of %s: %v", r.key, err)
		}
		for _, record := range read.records() {
			if record.ID == id {
				return true
			}
		}
		return false
	}
	refused := func(t *testing.T, actor, guidance string) {
		t.Helper()
		status, answer := dispatchAnswerWith(t, r.dispatch.base, http.MethodPut, path, write(actor), bearing(r.dispatch.token))
		if status != http.StatusForbidden || refusalCode(answer) != steprecord.CodeWriter || !strings.Contains(string(answer), guidance) {
			t.Fatalf("PUT %s as %s with the shared bearer = %d %s, want 403 %s naming %q", path, actor, status, answer, steprecord.CodeWriter, guidance)
		}
		if holds(t) {
			t.Fatalf("after the refused write as %s, the steps of %s hold record %s", actor, r.key, id)
		}
		t.Logf("the shared bearer as %s: %d %s, and the steps of %s hold no record %s", actor, status, strings.TrimSpace(string(answer)), r.key, id)
	}

	t.Run("the shared bearer as another session", func(t *testing.T) {
		refused(t, "ses_step_agent", steprecord.CodeWriter)
	})
	t.Run("the shared bearer as the issue's daemon session", func(t *testing.T) {
		refused(t, daemon, "the credential must prove the daemon session "+daemon)
	})
	t.Run("the daemon's signed credential", func(t *testing.T) {
		proved := &http.Client{Transport: signedScratchDaemonTransport(t, r.cfg.Project, nil), Timeout: 10 * time.Second}
		status, answer := dispatchAnswerWithClient(t, proved, r.dispatch.base, http.MethodPut, path, write(daemon), func(*http.Request) {})
		if status != http.StatusOK {
			t.Fatalf("PUT %s as %s with the daemon's signed credential = %d %s, want 200", path, daemon, status, answer)
		}
		if !holds(t) {
			t.Fatalf("after the daemon's signed write, the steps of %s hold no record %s", r.key, id)
		}
		t.Logf("the daemon's signed credential as %s: %d, and the steps of %s hold record %s", daemon, status, r.key, id)
	})
}

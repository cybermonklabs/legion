package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

// TestOnlyDispatchFencesAClosingProject checks POST /v1/admin/closing-fences: on a broker that
// reads Dispatch's project state, Dispatch's account writes the fence of a project's closing state
// and is answered the project, the closing state's start, when the fence was written and whether
// the broker lists the project's Legion daemon; a second call for the same closing state answers
// the same row; a body that names no single project or no closing_since is 400
// CLOSING_FENCE_INPUT; and every other listed caller is 403 ACCOUNT_LACKS_POWER. A broker that reads
// no project's state (BROKER_PROJECT_ACCESS_URL unset) answers Dispatch 409 PROJECT_STATE_UNREAD and
// writes no fence.
func TestOnlyDispatchFencesAClosingProject(t *testing.T) {
	t.Parallel()
	closingSince := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	type fence struct {
		Project      string    `json:"project"`
		ClosingSince time.Time `json:"closing_since"`
		FencedAt     time.Time `json:"fenced_at"`
		DaemonListed *bool     `json:"daemon_listed"`
	}
	body := func(project string) map[string]any {
		return map[string]any{"project": project, "closing_since": closingSince.Format(time.RFC3339)}
	}

	t.Run("a broker that reads the project state", func(t *testing.T) {
		t.Parallel()
		dispatch := projectaccesstest.NewServer(t, nil, nil)
		rig := ciphertest.NewRig(t, ciphertest.WithProjectAccess(projectaccess.New(dispatch.URL, dispatch.Account, nil)),
			ciphertest.WithAdditionalExchangeAccounts("system:serviceaccount:example-ns:example-daemon=PRIV="+ciphertest.ExchangePerson+"=legion-daemon:PRIV"))
		post := func(bearer string, body any) (int, []byte) {
			t.Helper()
			return rig.Req(t, http.MethodPost, "/v1/admin/closing-fences", map[string]string{"Authorization": "Bearer " + bearer}, body)
		}
		var first fence
		for i, want := range []struct {
			project string
			daemon  bool
		}{{"PRIV", true}, {"PRIV", true}, {"PUBA", false}} {
			status, raw := post(rig.UIToken, body(want.project))
			if status != http.StatusOK {
				t.Fatalf("Dispatch fences %s = %d %s, want 200", want.project, status, raw)
			}
			got := decode[fence](t, raw)
			if got.Project != want.project || !got.ClosingSince.Equal(closingSince) || got.FencedAt.IsZero() || got.DaemonListed == nil || *got.DaemonListed != want.daemon {
				t.Fatalf("Dispatch fences %s = %s, want the project, closing_since %s, a fenced_at and daemon_listed %t", want.project, raw, closingSince.Format(time.RFC3339), want.daemon)
			}
			switch i {
			case 0:
				first = got
			case 1:
				if !got.FencedAt.Equal(first.FencedAt) {
					t.Fatalf("the second fence of PRIV's closing state answered fenced_at %s, want the first call's row, %s", got.FencedAt, first.FencedAt)
				}
			}
		}
		var rows int
		if err := rig.Store.Pool.QueryRow(context.Background(), `select count(*) from closing_fences where project = 'PRIV'`).Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("closing_fences holds %d rows of PRIV (%v), want the one the first call wrote", rows, err)
		}
		for _, bad := range []struct {
			why  string
			body any
		}{
			{"no project", map[string]any{"closing_since": closingSince.Format(time.RFC3339)}},
			{"two projects", body("PRIV ACME")},
			{"a lower-case key", body("priv")},
			{"no closing_since", map[string]any{"project": "PRIV"}},
		} {
			if status, raw := post(rig.UIToken, bad.body); status != http.StatusBadRequest || decode[wireError](t, raw).Code != "CLOSING_FENCE_INPUT" {
				t.Errorf("a fence with %s = %d %s, want 400 CLOSING_FENCE_INPUT", bad.why, status, raw)
			}
		}
		if status, raw := post(rig.ListenerToken, body("PRIV")); status != http.StatusForbidden || decode[wireError](t, raw).Code != "ACCOUNT_LACKS_POWER" {
			t.Errorf("only Dispatch may fence a project: the listener's fence of PRIV = %d %s, want 403 ACCOUNT_LACKS_POWER", status, raw)
		}
	})

	t.Run("a broker that reads no project state", func(t *testing.T) {
		t.Parallel()
		ts, reviewToken, listenerToken := newGrantLogServer(t)
		post := func(bearer string) (int, []byte) {
			t.Helper()
			return ts.req(t, http.MethodPost, "/v1/admin/closing-fences", map[string]string{"Authorization": "Bearer " + bearer}, body("PRIV"))
		}
		if status, raw := post(ts.uiToken); status != http.StatusConflict || decode[wireError](t, raw).Code != "PROJECT_STATE_UNREAD" {
			t.Fatalf("Dispatch fences PRIV on a broker that reads no project state = %d %s, want 409 PROJECT_STATE_UNREAD", status, raw)
		}
		var rows int
		if err := ts.Store.Pool.QueryRow(context.Background(), `select count(*) from closing_fences`).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("closing_fences holds %d rows (%v) after the refused fence, want none", rows, err)
		}
		for name, bearer := range map[string]string{"access-review": reviewToken, "listener": listenerToken} {
			if status, raw := post(bearer); status != http.StatusForbidden || decode[wireError](t, raw).Code != "ACCOUNT_LACKS_POWER" {
				t.Errorf("only Dispatch may fence a project: %s's fence of PRIV = %d %s, want 403 ACCOUNT_LACKS_POWER", name, status, raw)
			}
		}
	})
}

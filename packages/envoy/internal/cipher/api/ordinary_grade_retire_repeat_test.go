package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
)

// A repeated retire request answers the stored request and
// changes nothing, whoever asks: the same installer, or another configured installer, gets 200 with
// the first request's push and requested_at, the store keeps the first installer as the one who
// asked, one admission records a request, and the roster shows the first request's requested_at.
// The stored request is moved an hour back before the repeats, so a repeat that rewrote it could
// not land on the same second and pass unseen. Every name and address here is invented.
func TestOrdinaryGradeRepeatedRetireRequestKeepsTheFirstStoredRequest(t *testing.T) {
	t.Parallel()
	const (
		route  = rosterInstalls + "/retire-request"
		first  = "operator@example.com"
		second = "second@example.com"
	)
	f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
		sources.ConfiguredInstaller = func(actor ordinarygrade.InstallActor) bool {
			return actor.Operator == first || actor.Operator == second
		}
	})
	ctx := t.Context()
	pushedAt := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	admission := f.admit(t, pushedAt, 0)
	run, push := admission.Install.RunUUID, admission.Install.Push.After
	f.seedBudget(t, 6000)
	f.upstream = func(string) (int, string) { return http.StatusOK, rosterRef(push) }
	body := []byte(fmt.Sprintf(`{"run_uuid":%q,"push":%q}`, run, push))
	asFirst := f.session(t, "session", "first-installer", "", "", first)
	asSecond := f.session(t, "session", "second-installer", "", "", second)
	type answer struct {
		AdmissionID     string `json:"admission_id"`
		RetireRequested struct {
			Push        string `json:"push"`
			RequestedAt string `json:"requested_at"`
		} `json:"retire_requested"`
	}

	if out := asFirst(http.MethodPost, route, body); out.Code != http.StatusOK {
		t.Fatalf("retire request from the first installer = %d %s; want 200", out.Code, out.Body)
	}
	var stored time.Time
	if err := f.st.Pool.QueryRow(ctx, `update ordinary_grade_installs set retire_requested_at = retire_requested_at - interval '1 hour'
		where admission_id = $1 and retire_requested_push is not null returning retire_requested_at`, admission.AdmissionID).Scan(&stored); err != nil {
		t.Fatalf("move the stored request an hour back: %v", err)
	}
	stored = stored.UTC()

	for _, tc := range []struct {
		name   string
		caller rosterCaller
	}{
		{"the same installer", asFirst},
		{"another configured installer", asSecond},
	} {
		out := tc.caller(http.MethodPost, route, body)
		var got answer
		decodeErr := json.Unmarshal(out.Body.Bytes(), &got)
		requestedAt, parseErr := time.Parse(time.RFC3339, got.RetireRequested.RequestedAt)
		if out.Code != http.StatusOK || decodeErr != nil || parseErr != nil || got.AdmissionID != admission.AdmissionID ||
			got.RetireRequested.Push != push || !requestedAt.Equal(stored) {
			t.Errorf("repeated retire request from %s = %d %s; want 200 naming admission %s, push %s and the stored requested_at %s",
				tc.name, out.Code, out.Body, admission.AdmissionID, push, stored.Format(time.RFC3339))
		}
	}

	var requestedBy string
	var requestedAt time.Time
	var count int
	if err := f.st.Pool.QueryRow(ctx, `select retire_requested_by, retire_requested_at,
		(select count(*) from ordinary_grade_installs where retire_requested_push is not null)
		from ordinary_grade_installs where admission_id = $1`, admission.AdmissionID).Scan(&requestedBy, &requestedAt, &count); err != nil ||
		requestedBy != first || !requestedAt.Equal(stored) || count != 1 {
		t.Errorf("stored request after the repeats = by %q at %s on %d admissions, %v; want by %q at %s on one",
			requestedBy, requestedAt.UTC().Format(time.RFC3339), count, err, first, stored.Format(time.RFC3339))
	}

	roster, _ := f.roster(t)
	if len(roster.Rows) != 1 || roster.Rows[0].RetireRequested == nil || roster.Rows[0].RetireRequested.Push != push ||
		!roster.Rows[0].RetireRequested.RequestedAt.Equal(stored) {
		t.Errorf("roster after the repeats = %+v; want its row with retire_requested push %s at %s", roster, push, stored.Format(time.RFC3339))
	}
}

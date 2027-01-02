package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheReleaseNamesRouteFreesOnlyWhatTheBrokerCarriesNothingOf(t *testing.T) {
	t.Parallel()
	h, broker := sessionHoldHarness(t)
	owner, boot := h.podRole("LEGION-901", claim.RoleImplementer, 1)
	h.readyAt(owner, "ses_first", h.registered(boot, "ses_first"))
	boot = h.freshSession(owner, 2)
	h.readyAt(owner, "ses_second", h.registered(boot, "ses_second"))
	other, otherBoot := h.podRole("LEGION-902", claim.RoleTester, 1)
	route := "/legion/v1/operator/claims/" + string(owner) + "/release-names"

	ends := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	broker.carry(supervise.CarriedEnrollment{SessionID: "ses_first", EnrollmentID: "enr-1", State: supervise.CarriedDormant, EndsAt: ends})
	refused := h.operator(http.MethodPost, route, nil)
	if body := refused.Body.String(); refused.Code != http.StatusConflict || !strings.Contains(body, "ses_first") ||
		!strings.Contains(body, "enr-1") || !strings.Contains(body, ends.Format(time.RFC3339)) {
		t.Fatalf("the release while the broker carries ses_first = %d %s, want 409 naming ses_first, enr-1 and %s", refused.Code, body, ends.Format(time.RFC3339))
	}
	h.wantSessionRefused(broker, other, otherBoot, "ses_first", owner)

	broker.failCarried(errors.New("dial tcp: connection refused"))
	if outage := h.operator(http.MethodPost, route, nil); outage.Code != http.StatusServiceUnavailable || !strings.Contains(outage.Body.String(), "run it again") {
		t.Fatalf("the release while the broker does not answer = %d %s, want 503 saying to run it again", outage.Code, outage.Body)
	}
	if lines := h.serverLog.lines("api: an operator request failed", "release-names", "did not answer"); len(lines) != 1 {
		t.Fatalf("the 503 logged %q, want one failed-request line", h.serverLog.lines("release-names"))
	}
	broker.failCarried(refusedQuestion{})
	if refusal := h.operator(http.MethodPost, route, nil); refusal.Code != http.StatusBadGateway ||
		!strings.Contains(refusal.Body.String(), "answers the same") || !strings.Contains(refusal.Body.String(), "while the broker rolls") {
		t.Fatalf("the release the broker refuses for good = %d %s, want 502 saying a run again answers the same unless the broker is rolling", refusal.Code, refusal.Body)
	}
	if lines := h.serverLog.lines("api: an operator request failed", "release-names", "refused the question"); len(lines) != 1 {
		t.Fatalf("the 502 logged %q, want one failed-request line", h.serverLog.lines("release-names"))
	}
	broker.failCarried(unlistedCarry{})
	if unlisted := h.operator(http.MethodPost, route, nil); unlisted.Code != http.StatusConflict || !strings.Contains(unlisted.Body.String(), "more enrollments than it can list") {
		t.Fatalf("the release whose answer is too long to read = %d %s, want 409 saying the broker carries more than it can list", unlisted.Code, unlisted.Body)
	}
	broker.failCarried(nil)
	h.wantSessionRefused(broker, other, otherBoot, "ses_first", owner)

	broker.endCarry("ses_first")
	recorder := h.operator(http.MethodPost, route, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the release once the broker carries nothing = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var released ReleasedNames
	if err := json.Unmarshal(recorder.Body.Bytes(), &released); err != nil {
		t.Fatalf("decode the release's answer %s: %v", recorder.Body, err)
	}
	if released.Claim != owner || released.Checked != supervise.CheckedByBroker || released.Abandoned != "ses_first" ||
		!slices.Contains(released.Freed, ReleasedName{Kind: string(supervise.HoldSessionID), Name: "ses_first"}) {
		t.Fatalf("the release answered %+v, want %s's ses_first freed, checked %q, abandoned ses_first", released, owner, supervise.CheckedByBroker)
	}
	if slices.Contains(released.Freed, ReleasedName{Kind: string(supervise.HoldSessionID), Name: "ses_second"}) {
		t.Fatalf("the release freed ses_second, the session %s records: %+v", owner, released)
	}
	if got := h.registered(otherBoot, "ses_first"); got.ClaimToken != other {
		t.Fatalf("%s registering the released ses_first answered %+v, want it admitted", other, got)
	}

	unknown := h.operator(http.MethodPost, "/legion/v1/operator/claims/legion-legion-legion-999-implementer/release-names", nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("the release of an unknown claim = %d, want 404; body %s", unknown.Code, unknown.Body)
	}
}

type refusedQuestion struct{}

func (refusedQuestion) Error() string   { return "broker answered 403 SERVICE_LOGIN_REQUIRED" }
func (refusedQuestion) Permanent() bool { return true }

type unlistedCarry struct{}

func (unlistedCarry) Error() string {
	return "the broker's answer is longer than the 8388608 bytes the daemon reads of one, so it names more enrollments than it can list"
}
func (unlistedCarry) UnlistedCarry() bool { return true }

type releaseOnlyStore struct {
	supervise.Store
	err error
}

func (releaseOnlyStore) ClaimByBootTokenHash(context.Context, []byte) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

func (releaseOnlyStore) ClaimByPriorBootTokenHash(context.Context, []byte) (supervise.Claim, uint64, bool, error) {
	return supervise.Claim{}, 0, false, nil
}

func (s releaseOnlyStore) ReleaseHolds(context.Context, supervise.Claim, []supervise.Hold) ([]supervise.Hold, bool, error) {
	return nil, false, s.err
}

func TestAReleaseRecordsTheBootTokenItsClaimCarries(t *testing.T) {
	t.Parallel()
	const boot = "a-release-boot-token"
	c := supervise.Claim{Token: claim.Token("legion-legion-legion-903-implementer"), Generation: 3, BootTokenHash: supervise.HashBootToken(boot)}
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		err   error
		known bool
	}{
		{name: "refused", err: errors.New("the database refused the claim write"), known: false},
		{name: "taken", known: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := releaseOnlyStore{err: tc.err}
			tokens := NewBootTokens(store)
			if _, _, err := tokens.Recording(store).ReleaseHolds(ctx, c, nil); (err != nil) != (tc.err != nil) {
				t.Fatalf("the release = %v, want error %v", err, tc.err)
			}
			launch, known, err := tokens.Resolve(ctx, boot)
			if err != nil || known != tc.known {
				t.Fatalf("the release's boot token resolves known=%v, %v; want known=%v", known, err, tc.known)
			}
			if known && (launch.Claim != c.Token || launch.Generation != c.Generation) {
				t.Fatalf("the release's boot token resolves to %+v, want %s at generation %d", launch, c.Token, c.Generation)
			}
		})
	}
}

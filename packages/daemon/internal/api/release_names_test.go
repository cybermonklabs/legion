package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheReleaseNamesRouteFreesTheNamesTheClaimNoLongerRecords(t *testing.T) {
	t.Parallel()
	h := sessionHoldHarness(t)
	owner, boot := h.podRole("LEGION-901", claim.RoleImplementer, 1)
	h.readyAt(owner, "ses_first", h.registered(boot, "ses_first"))
	boot = h.freshSession(owner, 2)
	h.readyAt(owner, "ses_second", h.registered(boot, "ses_second"))
	other, otherBoot := h.podRole("LEGION-902", claim.RoleTester, 1)
	route := "/legion/v1/operator/claims/" + string(owner) + "/release-names"
	h.wantSessionRefused(other, otherBoot, "ses_first", owner)

	recorder := h.operator(http.MethodPost, route, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the release = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var released ReleasedNames
	if err := json.Unmarshal(recorder.Body.Bytes(), &released); err != nil {
		t.Fatalf("decode the release's answer %s: %v", recorder.Body, err)
	}
	if released.Claim != owner || released.Checked != supervise.CheckedNoBroker || released.Abandoned != "ses_first" ||
		!slices.Contains(released.Freed, ReleasedName{Kind: string(supervise.HoldSessionID), Name: "ses_first"}) {
		t.Fatalf("the release answered %+v, want %s's ses_first freed, checked %q, abandoned ses_first", released, owner, supervise.CheckedNoBroker)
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

type releaseOnlyStore struct {
	supervise.Store
	err error
}

func (releaseOnlyStore) ClaimByBootTokenHash(context.Context, []byte) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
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

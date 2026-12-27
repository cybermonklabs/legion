package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const releaseRecordsRoute = "/legion/v1/claims/release-records"

func readRecords(token claim.Token, secret, since string) ReleaseRecordsRequest {
	return ReleaseRecordsRequest{ClaimToken: token, Secret: secret, Since: since}
}

func TestClaimReleaseRecordsServeAPodTheProjectsWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, bootToken := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(bootToken, "ses_implementer")

	released := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	releaseID, _, err := h.store.RecordPodRelease(h.ctx, store.PodRelease{
		Project: testProject, Issue: "LEGION-208", Generation: 3,
		Roles: []string{"implementer", "tester"}, At: released, BundleBytes: 4096,
	})
	if err != nil {
		t.Fatalf("record the release: %v", err)
	}
	woke := released.Add(30 * time.Minute)
	var resumeID int64
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		resumeID, _, err = store.RecordPodWakeTx(h.ctx, tx, store.PodResume{
			Release: releaseID, Project: testProject, Issue: "LEGION-208", Role: "implementer",
			Claim: "legion-legion-legion-208-implementer", Kind: "delivery", At: woke,
		})
		return err
	}); err != nil {
		t.Fatalf("record the wake: %v", err)
	}
	if err := h.store.MarkPodResumeReady(h.ctx, resumeID, woke.Add(time.Minute)); err != nil {
		t.Fatalf("stamp the resume ready: %v", err)
	}
	held := released.Add(time.Hour)
	for _, at := range []time.Time{held, held.Add(time.Minute)} {
		if err := h.store.RecordPodHold(h.ctx, store.PodHold{
			Project: testProject, Issue: "LEGION-209", Reason: "background_work", Detail: "subagent", At: at,
		}); err != nil {
			t.Fatalf("record the hold: %v", err)
		}
	}
	if _, _, err := h.store.RecordPodRelease(h.ctx, store.PodRelease{
		Project: testProject, Issue: "LEGION-207", At: released.Add(-2 * time.Hour),
	}); err != nil {
		t.Fatalf("record the older release: %v", err)
	}

	since := released.Add(-time.Minute).Format(time.RFC3339)
	recorder := h.request(http.MethodPost, releaseRecordsRoute, readRecords(token, registered.Secret, since), nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("release-records = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var body ReleaseRecordsResponse
	decodeInto(t, recorder, &body)

	if len(body.Releases) != 1 {
		t.Fatalf("releases = %+v, want only the one inside the window", body.Releases)
	}
	release := body.Releases[0]
	if release.ID != releaseID || release.Issue != "LEGION-208" || release.Generation != 3 || release.BundleBytes != 4096 {
		t.Errorf("release = %+v, want LEGION-208 generation 3 with a 4096-byte bundle", release)
	}
	if len(release.Roles) != 2 || release.Roles[0] != "implementer" || release.Roles[1] != "tester" {
		t.Errorf("release roles = %v, want [implementer tester]", release.Roles)
	}
	if release.At != released.Format(time.RFC3339) {
		t.Errorf("release at = %q, want %q", release.At, released.Format(time.RFC3339))
	}

	if len(body.Resumes) != 1 {
		t.Fatalf("resumes = %+v, want the one wake", body.Resumes)
	}
	resume := body.Resumes[0]
	if resume.ID != resumeID || resume.Release != releaseID || resume.Role != "implementer" || resume.Kind != "delivery" {
		t.Errorf("resume = %+v, want the implementer's delivery wake of release %d", resume, releaseID)
	}
	if resume.At != woke.Format(time.RFC3339) || resume.PodReadyAt != woke.Add(time.Minute).Format(time.RFC3339) {
		t.Errorf("resume times = %q, %q", resume.At, resume.PodReadyAt)
	}
	if resume.FirstTurnAt != "" || resume.Stuck {
		t.Errorf("resume = %+v, want no first turn and no stuck mark", resume)
	}

	if len(body.Holds) != 1 {
		t.Fatalf("holds = %+v, want the one streak the two passes collapse into", body.Holds)
	}
	hold := body.Holds[0]
	if hold.Issue != "LEGION-209" || hold.Reason != "background_work" || hold.Detail != "subagent" || hold.Passes != 2 {
		t.Errorf("hold = %+v, want LEGION-209 held for background work by a subagent over two passes", hold)
	}
	if hold.FirstAt != held.Format(time.RFC3339) || hold.At != held.Add(time.Minute).Format(time.RFC3339) {
		t.Errorf("hold times = %q, %q; want the first and the newest pass", hold.FirstAt, hold.At)
	}
}

func TestClaimReleaseRecordsRefuseACallerThatCannotProveItsClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, bootToken := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(bootToken, "ses_implementer")
	since := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)

	bare := h.request(http.MethodPost, releaseRecordsRoute, ReleaseRecordsRequest{}, nil)
	wantRefusal(t, bare, http.StatusBadRequest, "claimToken is required")

	noSecret := h.request(http.MethodPost, releaseRecordsRoute, readRecords(token, "", since), nil)
	wantRefusal(t, noSecret, http.StatusBadRequest, "secret is required")

	wrongSecret := h.request(http.MethodPost, releaseRecordsRoute, readRecords(token, "not-the-secret", since), nil)
	wantRefusal(t, wrongSecret, claim.InvalidSecret.Status, claim.InvalidSecret.Message)

	unknown := h.request(http.MethodPost, releaseRecordsRoute,
		readRecords("legion-legion-legion-999-implementer", registered.Secret, since), nil)
	wantRefusal(t, unknown, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
}

func TestClaimReleaseRecordsRefuseAnUnreadableSince(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, bootToken := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(bootToken, "ses_implementer")

	missing := h.request(http.MethodPost, releaseRecordsRoute, readRecords(token, registered.Secret, ""), nil)
	wantRefusal(t, missing, http.StatusBadRequest, "since is required")

	unreadable := h.request(http.MethodPost, releaseRecordsRoute, readRecords(token, registered.Secret, "yesterday"), nil)
	if unreadable.Code != http.StatusBadRequest {
		t.Fatalf("an unreadable since = %d, want 400; body %s", unreadable.Code, unreadable.Body)
	}
}

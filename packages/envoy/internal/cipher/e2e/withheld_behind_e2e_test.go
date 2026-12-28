package e2e

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARevokeEndsTheGrantOfAProfileItsProcessHasNotRead: two processes serve one database. The owner of an
// App gives it one more profile at the first, and a session gets that profile and an older one of the App
// at once. The person who runs the session then ends the older grant at the second process, which has read
// nothing of the change: that withholds the App from the session, so its grant of the new profile ends too.
// The grant of another App's profile goes on. The second process still has not read the change afterwards,
// so the revoke took its answer from the committed rows and not from a load.
//
// Its control is the mutant e2e-withhold-reads-the-process-own-set.
func TestARevokeEndsTheGrantOfAProfileItsProcessHasNotRead(t *testing.T) {
	t.Parallel()
	const later = "WIDGETS_READ_LATER"
	behind := newPolicyRig(t, policyRigOptions{})
	ahead := newPolicyRig(t, policyRigOptions{store: behind.Store})

	profile := ahead.repairRow(t, profileP)
	profile.Name = later
	ahead.proposeAndConfirm(t, "one more profile of the App", policyOwner, policyfile.File{
		Format: policyfile.Format, Profiles: []policyrev.ProfileRow{profile},
		Policies: []policyfile.Policy{{ID: "widgets/later", Text: `permit (principal in Person::"` + policyOwner +
			`", action == Action::"use", resource == Profile::"` + later + `") when { context.decision == "automatic" && !context.withheld };`}},
	})
	head := ahead.head(t).Revision
	requireBehind := func(when string) {
		t.Helper()
		if published := behind.Policy.Get().Head.Revision; published >= head {
			t.Fatalf("%s the second process publishes revision %d; this test rests on it being behind %d", when, published, head)
		}
	}
	requireBehind("before the revoke")

	s := ahead.enrol(t, policyOwner)
	revoked, sibling, other := ahead.grant(t, s, profileP), ahead.grant(t, s, later), ahead.grant(t, s, profileQ)
	status, body := behind.send(t, http.MethodPost, "/v1/grants/"+revoked+"/revoke-by-approver",
		map[string]string{"Authorization": "Bearer " + behind.uiToken}, map[string]any{"approver": policyOwner})
	if status != http.StatusOK {
		t.Fatalf("the revoke of the grant of %s answered %d %s", profileP, status, body)
	}
	requireBehind("after the revoke")

	rows, err := behind.Store.Pool.Query(testwait.Context(t), `select id::text from grants where enrollment_id=$1 and revoked_at is null`, s.enrollmentID)
	if err != nil {
		t.Fatalf("read the session's live grants: %v", err)
	}
	live, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the session's live grants: %v", err)
	}
	if !slices.Equal(live, []string{other}) {
		t.Fatalf("after the revoke of %s (%s) the session's live grants are %v; want the one of %s (%s) alone, and the one of %s (%s) ended",
			profileP, revoked, live, profileQ, other, later, sibling)
	}
}

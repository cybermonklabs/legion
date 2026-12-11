package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
)

// LockSession takes the transaction lock of one session, until tx ends: the session name name
// under the principal carry, as enrollments.session_id and enrollments.carry_principal spell them.
// Two writers take it, and nothing else does:
//
//   - an enrollment's adoption (enroll.Service.adopt), before it reads which enrollments of its session
//     it takes from, so an adoption reads its predecessors only once no revoke of a grant of the
//     session is in flight;
//   - every person's revoke of a grant (requests.Machine.RevokeByApprover, in
//     lockSessionEnrollments), whoever revokes, before it locks the session's live and dormant
//     enrollments. It takes the lock before it reads who the grant names (mayRevoke), so it takes
//     it for an approver's revoke too, which withholds nothing; only the operator's revoke then
//     withholds the grant's names from each enrollment. Either way it waits for an adoption in
//     flight to commit, and then locks the enrollment that adoption made.
//
// So an enrollment of the session is either adopted after the revoke committed, and takes the
// withheld names off the boxes it adopts from (enroll.Service.adopt's withheld clause), or committed before
// the revoke locked the session's enrollments, and is among them. Neither can miss the other. This
// is the one statement of the rule; the callers' comments cite it.
//
// The key is the JSON array of "session", the name and the principal, hashed (hashtextextended), so
// no session's key is spelled as another's; two sessions whose hashes collide only wait for each
// other.
func LockSession(ctx context.Context, tx pgx.Tx, name, carry string) error {
	if err := advisory.Xact(ctx, tx, advisory.Session(name, carry)); err != nil {
		return fmt.Errorf("lock the session: %w", err)
	}
	return nil
}

package access

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// invitedSQL is true while something invites the person personParam binds to sign in from outside
// the Workspace: a project's access list names them as a person, or names a group that holds them
// (the person and group arms of store.PersonSeesProjectSQL, read from the other side), or an
// admin's registration of them stands (people.registered_at, which access.SetMemberKind sets and
// RemoveRegistration clears). Owning a project invites nobody, so the rule's owner arm is not here.
func invitedSQL(personParam string) string {
	return fragment("invitedSQL", fmt.Sprintf(`(exists (select 1 from project_access where principal_kind = 'person' and principal = %[1]s offset 0)
		or exists (select 1 from project_access listing join access_group_members member on member.group_name = listing.principal
			where listing.principal_kind = 'group' and member.person = %[1]s offset 0)
		or exists (select 1 from people where email = %[1]s and registered_at is not null offset 0))`, personParam))
}

// Invited reports whether an access list or a registration invites email (invitedSQL), compared in
// its stored form (model.CanonicalLogin). q reads every project: a person signing in has no viewer
// yet, and project_access has row security on the request pool, so the sign-in reads on the system
// pool, as the table owner. Its error never names the email.
func Invited(ctx context.Context, q Querier, email string) (bool, error) {
	var invited bool
	if err := q.QueryRow(ctx, `select `+invitedSQL("$1"), model.CanonicalLogin(email)).Scan(&invited); err != nil {
		return false, fmt.Errorf("read whether an access list or a registration invites a person: %w", err)
	}
	return invited, nil
}

package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrNotInvited is a settlement's answer for an email that nothing invites (InvitedSQL).
var ErrNotInvited = errors.New("no access list names this email, directly or through a group, and no admin registered it")

// InvitedSQL is true while the person personParam names, a canonical login, is invited: a
// project's access list names them as a person, or names a group that holds them, or an admin
// registered them (people.registered_at) and no admin removed that registration. Nothing else
// invites: owning a project or a group is no invitation of its own.
func InvitedSQL(personParam string) string {
	return fragment("InvitedSQL", fmt.Sprintf(`(exists (select 1 from project_access where principal_kind = 'person' and principal = %[1]s offset 0)
		or exists (select 1 from project_access listed join access_group_members member on member.group_name = listed.principal
			where listed.principal_kind = 'group' and member.person = %[1]s offset 0)
		or exists (select 1 from people where email = %[1]s and registered_at is not null offset 0))`, personParam))
}

// Invited reads whether email, in any case and padding, is invited (InvitedSQL). Google's invited
// sign-in, its hourly check, the passkey ceremonies and their recheck, and the passkey-link route
// all read this one answer.
func Invited(ctx context.Context, q store.Queryer, email string) (bool, error) {
	var invited bool
	login := model.CanonicalLogin(email)
	if err := q.QueryRow(ctx, `select `+InvitedSQL("$1"), login).Scan(&invited); err != nil {
		return false, fmt.Errorf("read whether an access list or a registration invites a person: %w", err)
	}
	return invited, nil
}

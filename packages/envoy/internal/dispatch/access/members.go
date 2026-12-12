package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrMemberKindInput is the refusal for a kind the admin API and CLI do not take.
var ErrMemberKindInput = errors.New("member_kind must be full or limited")

// ParseMemberKind translates the admin API and CLI's spelling to the stored kind.
func ParseMemberKind(value string) (model.MemberKind, error) {
	switch value {
	case "full":
		return model.MemberFull, nil
	case "limited":
		return model.MemberRestricted, nil
	default:
		return model.MemberNone, ErrMemberKindInput
	}
}

// MemberKindLabel is the admin API and CLI's spelling of a kind. A browser without a people
// row has a full member's access (VisibleProjectsSQL), so MemberNone answers full here too.
func MemberKindLabel(kind model.MemberKind) string {
	if kind == model.MemberRestricted {
		return "limited"
	}
	return "full"
}

// ListMembers reads one page by email and counts all members in the same snapshot.
func ListMembers(ctx context.Context, q Querier, limit, offset int) ([]model.Member, int, error) {
	rows, err := q.Query(ctx, `
		select listed.email, coalesce(listed.member_kind, ''), coalesce(listed.signed_in, false), tally.total
		from (select count(*) as total from people) tally
		left join (
			select email, member_kind, `+store.PersonSignedInFilterSQL+` as signed_in
			from people order by email limit $1 offset $2
		) listed on true
		order by listed.email
	`, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list members: %w", err)
	}
	defer rows.Close()
	var members []model.Member
	var total int
	for rows.Next() {
		var email *string
		var kind model.MemberKind
		var signedIn bool
		if err := rows.Scan(&email, &kind, &signedIn, &total); err != nil {
			return nil, 0, fmt.Errorf("scan member page: %w", err)
		}
		if email != nil {
			members = append(members, model.Member{Email: *email, MemberKind: MemberKindLabel(kind), SignedIn: signedIn})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list members: %w", err)
	}
	emails := make([]string, len(members))
	for i := range members {
		emails[i] = members[i].Email
	}
	counts, err := store.CountsByEmail(ctx, q, emails)
	if err != nil {
		return nil, 0, err
	}
	for i := range members {
		members[i].Passkeys = counts[members[i].Email]
	}
	return members, total, nil
}

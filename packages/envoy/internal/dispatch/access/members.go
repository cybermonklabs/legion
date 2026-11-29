package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

// ListMembers reads one page by email, including people who have not signed in yet.
func ListMembers(ctx context.Context, q Querier, after string, limit int) (model.MemberPage, error) {
	rows, err := q.Query(ctx, `
		select email, member_kind, signed_in_at is not null from people
		where email > $1 order by email limit $2
	`, after, limit+1)
	if err != nil {
		return model.MemberPage{}, fmt.Errorf("list members: %w", err)
	}
	members, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Member, error) {
		var member model.Member
		var kind model.MemberKind
		err := row.Scan(&member.Email, &kind, &member.SignedIn)
		member.MemberKind = MemberKindLabel(kind)
		return member, err
	})
	if err != nil {
		return model.MemberPage{}, fmt.Errorf("list members: %w", err)
	}
	page := model.MemberPage{Members: members}
	if len(members) > limit {
		page.Members = members[:limit]
		page.Next = members[limit-1].Email
	}
	return page, nil
}

package oauthstore

import (
	"context"
	"errors"
	"math"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// coverage is what the earlier issued rows of a session give of one use: the numbers of those that
// give something, and whether the use brings a person, a service with no person or a project that none
// of them gives. A use whose person or projects are not known is covered by nothing.
type coverage struct {
	by                       []int64
	person, service, project bool
}

func (c coverage) whole() bool { return !c.person && !c.service && !c.project }

const coveringSQL = `select f.number,f.payload from oauth_token_facts f where f.session=$1 and f.number<>$2 and f.number<$3
 and ($4::bigint[] is null or f.number=any($4)) and (
  f.kind='use' and ($4::bigint[] is not null or exists(select 1 from oauth_confirmed_uses c where c.number=f.number))
   and exists(select 1 from oauth_token_facts i where i.session=f.session and i.number<$3 and i.use_number=f.number and i.kind in ('issued_with_yes','issued_with_coverage'))
  or f.kind='issued_without_yes' and ($4::bigint[] is not null or exists(select 1 from oauth_token_facts u join oauth_confirmed_uses c on c.number=u.number
   where u.kind='use' and u.session=f.session and u.principal is not distinct from f.principal and u.person is not distinct from f.person
    and u.service is not distinct from f.service and u.held_for is not distinct from f.held_for and u.projects is not distinct from f.projects))
  or f.kind='dispatch_own' and f.own->>'kind'='use' and not (f.own->>'unresolved')::boolean) order by f.number`

// coverage reads which rows cover the use number of session: those that Dispatch has confirmed, or,
// for an attestation with the number before, the rows that it names.
func (s *Store) coverage(ctx context.Context, session string, number int64, named []int64, before int64) (coverage, error) {
	var use oauthwire.NumberedUse
	if err := s.db(ctx).QueryRow(ctx, `select payload from oauth_token_facts where number=$1 and session=$2 and kind='use'`, number, session).Scan(&use); err != nil {
		return coverage{}, err
	}
	nobody := use.Person == nil || *use.Person == ""
	found := coverage{person: use.Person == nil || !nobody, service: nobody, project: true}
	if use.Person == nil || use.Projects == nil {
		return found, nil
	}
	if before == 0 {
		before = math.MaxInt64
	}
	rows, err := s.db(ctx).Query(ctx, coveringSQL, session, number, before, named)
	if err != nil {
		return coverage{}, err
	}
	defer rows.Close()
	missing := make(map[string]bool, len(*use.Projects))
	for _, project := range *use.Projects {
		missing[project] = true
	}
	identified := false
	for rows.Next() {
		var by int64
		var row oauthwire.NumberedUse
		if err := rows.Scan(&by, &row); err != nil {
			return coverage{}, err
		}
		person, service, projects := row.Person, row.Service, row.Projects
		if row.Own != nil {
			person, service, projects = row.Own.Person, nil, row.Own.Projects
		}
		gives := !identified && person != nil && *person == *use.Person &&
			(!nobody || use.Service != nil && service != nil && *service == *use.Service)
		identified = identified || gives
		if projects != nil {
			for _, project := range *projects {
				if missing[project] {
					delete(missing, project)
					gives = true
				}
			}
		}
		if gives || named != nil {
			found.by = append(found.by, by)
		}
	}
	if err := rows.Err(); err != nil {
		return coverage{}, err
	}
	found.person, found.service, found.project = !identified && !nobody, !identified && nobody, len(missing) != 0
	return found, nil
}

// ValidateUseCoverage checks an attestation that Dispatch sends back: each row that it names has to be
// an earlier issued row of the same session, and together they have to cover its use.
func (s *Store) ValidateUseCoverage(ctx context.Context, attestation oauthwire.NumberedUse) error {
	if attestation.Kind != oauthwire.IssuedWithCoverage || attestation.UseNumber == nil || len(attestation.CoveredBy) == 0 {
		return errors.New("oauthstore: coverage attestation is incomplete")
	}
	found, err := s.coverage(ctx, attestation.Session, *attestation.UseNumber, attestation.CoveredBy, attestation.Number)
	if err != nil {
		return err
	}
	if !found.whole() || !slices.Equal(found.by, attestation.CoveredBy) {
		return errors.New("oauthstore: the rows that a coverage attestation names do not cover its use")
	}
	return nil
}

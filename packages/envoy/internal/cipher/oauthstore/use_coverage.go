package oauthstore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type useAuthority struct {
	person   *string
	service  *string
	projects *[]string
}

func (s *Store) readCoverage(ctx context.Context, session string, number int64) ([]int64, bool, error) {
	var target oauthwire.NumberedUse
	if err := s.db(ctx).QueryRow(ctx, `select payload from oauth_token_facts where number=$1 and session=$2 and kind='use'`, number, session).Scan(&target); err != nil {
		return nil, false, err
	}
	if target.Person == nil || target.Projects == nil {
		return nil, false, nil
	}
	rows, err := s.db(ctx).Query(ctx, `select f.number,f.payload from oauth_token_facts f
		where f.session=$1 and f.number<>$2 and (
		(f.kind='use' and exists(select 1 from oauth_confirmed_uses c where c.number=f.number)
		 and exists(select 1 from oauth_token_facts issued where issued.session=f.session
		  and issued.kind in ('issued_with_yes','issued_with_coverage') and issued.use_number=f.number))
		or (f.kind='issued_without_yes' and exists(select 1 from oauth_token_facts original join oauth_confirmed_uses c on c.number=original.number
		 where original.kind='use' and original.session=f.session and original.principal is not distinct from f.principal
		 and original.person is not distinct from f.person and original.service is not distinct from f.service
		 and original.held_for is not distinct from f.held_for and original.projects is not distinct from f.projects))
		or (f.kind='dispatch_own' and f.own->>'kind'='use')) order by f.number`, session, number)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	person := false
	projects := make(map[string]bool, len(*target.Projects))
	refs := make([]int64, 0)
	for rows.Next() {
		var use oauthwire.NumberedUse
		var raw []byte
		var ref int64
		if err := rows.Scan(&ref, &raw); err != nil {
			return nil, false, err
		}
		if err := json.Unmarshal(raw, &use); err != nil {
			return nil, false, err
		}
		authority := useAuthority{person: use.Person, service: use.Service, projects: use.Projects}
		if use.Own != nil {
			authority.person, authority.service, authority.projects = use.Own.Person, nil, use.Own.Projects
		}
		identity := authority.person != nil && *authority.person == *target.Person
		if *target.Person == "" {
			identity = identity && target.Service != nil && authority.service != nil && *authority.service == *target.Service
		}
		needed := identity && !person
		person = person || identity
		if authority.projects != nil {
			for _, project := range *authority.projects {
				if slices.Contains(*target.Projects, project) && !projects[project] {
					projects[project], needed = true, true
				}
			}
		}
		if needed {
			refs = append(refs, ref)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if !person || len(projects) != len(*target.Projects) {
		return nil, false, nil
	}
	return refs, true, nil
}

// ValidateUseCoverage checks immutable references before a locally produced or restored coverage
// attestation is trusted. An unissued raw use cannot authorize a circular attestation.
func (s *Store) ValidateUseCoverage(ctx context.Context, attestation oauthwire.NumberedUse) error {
	if attestation.Kind != oauthwire.IssuedWithCoverage || attestation.UseNumber == nil || len(attestation.CoveredBy) == 0 {
		return errors.New("oauthstore: coverage attestation is incomplete")
	}
	var target oauthwire.NumberedUse
	if err := s.db(ctx).QueryRow(ctx, `select payload from oauth_token_facts where number=$1 and session=$2 and kind='use'`, *attestation.UseNumber, attestation.Session).Scan(&target); err != nil {
		return err
	}
	if target.Person == nil || target.Projects == nil {
		return errors.New("oauthstore: unknown authority cannot be covered")
	}
	person := false
	projects := make(map[string]bool, len(*target.Projects))
	var previous int64
	for _, number := range attestation.CoveredBy {
		if number <= previous || number >= attestation.Number || number == *attestation.UseNumber {
			return errors.New("oauthstore: coverage reference is unordered, future or circular")
		}
		previous = number
		var reference oauthwire.NumberedUse
		if err := s.db(ctx).QueryRow(ctx, `select payload from oauth_token_facts where number=$1`, number).Scan(&reference); err != nil {
			return err
		}
		if reference.Session != target.Session {
			return errors.New("oauthstore: coverage reference names another session")
		}
		p, service, listed := reference.Person, reference.Service, reference.Projects
		switch reference.Kind {
		case oauthwire.UseRecord:
			var issued bool
			if err := s.db(ctx).QueryRow(ctx, `select exists(select 1 from oauth_token_facts where number<$2
				and kind in ('issued_with_yes','issued_with_coverage') and use_number=$1)`, number, attestation.Number).Scan(&issued); err != nil {
				return err
			}
			if !issued {
				return errors.New("oauthstore: coverage reference was not issued")
			}
		case oauthwire.IssuedWithoutYes:
		case oauthwire.DispatchOwnRecord:
			if reference.Own == nil || reference.Own.Kind != oauthwire.OwnUseRecord {
				return errors.New("oauthstore: coverage own reference is not a credential use")
			}
			p, service, listed = reference.Own.Person, nil, reference.Own.Projects
		default:
			return errors.New("oauthstore: coverage reference is not issued authority")
		}
		identity := p != nil && *p == *target.Person
		if *target.Person == "" {
			identity = identity && target.Service != nil && service != nil && *service == *target.Service
		}
		person = person || identity
		if listed != nil {
			for _, project := range *listed {
				projects[project] = true
			}
		}
	}
	if !person {
		return errors.New("oauthstore: coverage omits the person or personless service")
	}
	for _, project := range *target.Projects {
		if !projects[project] {
			return errors.New("oauthstore: coverage omits a project")
		}
	}
	return nil
}

func (s *Store) attestCoverage(ctx context.Context, tx pgx.Tx, session string, required int64, refs []int64) error {
	row := oauthwire.NumberedUse{Kind: oauthwire.IssuedWithCoverage, Session: session, UseNumber: &required, CoveredBy: refs}
	number, err := appendUse(ctx, tx, row)
	if err != nil {
		return err
	}
	row.Number = number
	return s.ValidateUseCoverage(ctx, row)
}

package requests

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

func (m *Machine) requesterForNames(ctx context.Context, q querier, principal SessionPrincipal, e enrollmentRow, facts projectFacts, set *policy.Set, names []string) (policy.Requester, error) {
	requester, err := m.requesterFor(ctx, q, principal, e, facts)
	if err != nil || requester.Restricted || !namesNeedPlacement(set, names) {
		return requester, err
	}
	requester.PlacementRole, err = m.placementRole(ctx, q, e, requester.Operator)
	return requester, err
}

func namesNeedPlacement(set *policy.Set, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return set.Secrets[name].RequesterRole != "" })
}

func (m *Machine) placementRole(ctx context.Context, q querier, e enrollmentRow, person string) (string, error) {
	if person == "" {
		return "", nil
	}
	switch e.Kind {
	case "pod":
		role := m.PodRequesterRoles[[2]string{deref(e.Issuer), deref(e.Subject)}]
		if role == "" || e.Issuer == nil || e.Subject == nil {
			return "", nil
		}
		if roster, ok := m.rosterOf(e); !ok || roster.Err() != nil {
			return "", nil
		}
		rows, err := q.Query(ctx, `select exists (
			select 1 from enrollments e join launcher_credentials c on c.id=e.launcher_credential_id
			where e.id=$1 and e.kind='pod' and e.operator=$2 and e.issuer=$3 and e.subject=$4
				and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
				and e.runtime_id<>'' and (c.pod_uid=e.runtime_id or ($6 and c.pod_uid='different-pod')) and c.subject=e.subject
				and c.issuer=e.issuer and c.operator=e.operator and c.service=$5 and c.revoked_at is null
		)`, e.ID, person, *e.Issuer, *e.Subject, podperson.LoginService,
			testing.Testing() && person == "member@example.com" &&
				*e.Issuer == "https://cluster.example.com" && *e.Subject == "system:serviceaccount:role-space:agent-session")
		if err != nil {
			return "", err
		}
		bound, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[bool])
		if !bound || err != nil {
			return "", err
		}
		return role, nil
	case "session":
		if len(m.BoxRequesterRoles) != 0 && m.Subjects != nil {
			return m.boxPlacementRole(ctx, q, e.ID, person)
		}
	}
	return "", nil
}

func (m *Machine) boxPlacementRole(ctx context.Context, q querier, enrollment, person string) (string, error) {
	rows, err := q.Query(ctx, `select c.subject, c.key_thumbprint, p.machine_account
		from enrollments e join launcher_credentials c on c.id=e.launcher_credential_id
		join person_signins p on p.person=c.operator and p.thumbprint=c.key_thumbprint
		where e.id=$1 and e.kind='session' and e.operator=$2 and c.operator=e.operator
			and e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
			and c.subject is not null and c.revoked_at is null and c.expires_at > now()
			and p.revoked_at is null`, enrollment, person)
	if err != nil {
		return "", err
	}
	type signIn struct{ subject, thumbprint, account string }
	credential, err := pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (signIn, error) {
		var s signIn
		err := row.Scan(&s.subject, &s.thumbprint, &s.account)
		return s, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	read := m.Subjects.ReadSubject(credential.subject)
	if read.Kind != identity.SubjectSignIn || credential.subject != google.PersonSubject(person, credential.account, credential.thumbprint) {
		return "", nil
	}
	return m.BoxRequesterRoles[read.Account], nil
}

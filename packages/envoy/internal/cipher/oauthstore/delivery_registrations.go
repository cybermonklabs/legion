package oauthstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var ErrDeliveryRegistration = errors.New("oauthstore: no eligible delivery registration")

const edgeDeliveryPrincipal = "edge-delivery:"

// The broker access-token signature is its existing row key, not the raw token. Look
// at the actual row so revocation stops a registration without waiting for its expiry.
const liveDeliveryCredential = `(r.edge or exists (
	select 1 from oauth_access_tokens t where t.signature = r.credential_id
	and t.active and t.expires_at > clock_timestamp()) or exists (
	select 1 from oauth_narrowed_access_tokens n where n.signature = r.credential_id
	and ` + NarrowedLive + `))`

const deliveryColumns = `r.id::text, r.session, r.binding_id::text, r.person,
	r.project_scope, r.projects, r.expires_at, r.active`

func scanDeliveryRegistration(row pgx.Row) (value oauthwire.DeliveryRegistration, err error) {
	err = row.Scan(&value.ID, &value.Session, &value.BindingID, &value.Person,
		&value.ProjectScope, &value.Projects, &value.ExpiresAt, &value.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrDeliveryRegistration
	}
	return value, err
}

// PrepareDeliveryRegistration uses the same name row lock as broker mint and handover.
// An edge reserves the delivery name with a principal that cannot prove a historical mint.
func (s *Store) PrepareDeliveryRegistration(ctx context.Context, id, owner, credentialID string, credential oauthwire.DeliveryCredential) (oauthwire.DeliveryRegistration, error) {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return oauthwire.DeliveryRegistration{}, err
	}
	defer s.Rollback(ctx)
	db := s.db(ctx)
	edge := credential.EdgeTokenID != ""
	if edge {
		if _, reserved := s.Reserved[credential.Session]; reserved {
			return oauthwire.DeliveryRegistration{}, ErrDeliveryRegistration
		}
		if _, err := db.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at, bound_at)
			values ($1, $2, $3, clock_timestamp()) on conflict (session) do nothing`,
			credential.Session, edgeDeliveryPrincipal+credential.EdgeTokenID, credential.ExpiresAt); err != nil {
			return oauthwire.DeliveryRegistration{}, err
		}
	}
	var generation, principal string
	var proved, live bool
	err = db.QueryRow(ctx, `select binding_id::text, principal, binding_proved and bound_at is not null,
		expires_at > clock_timestamp() from oauth_session_bindings where session = $1 for update`, credential.Session).
		Scan(&generation, &principal, &proved, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return oauthwire.DeliveryRegistration{}, ErrDeliveryRegistration
	}
	if err != nil {
		return oauthwire.DeliveryRegistration{}, err
	}
	if edge {
		if principal != edgeDeliveryPrincipal+credential.EdgeTokenID || proved {
			return oauthwire.DeliveryRegistration{}, ErrDeliveryRegistration
		}
		if err := db.QueryRow(ctx, `update oauth_session_bindings
			set expires_at = greatest(expires_at, $2), bound_at = case when $3 then bound_at else clock_timestamp() end
			where session = $1 returning binding_id::text`, credential.Session, credential.ExpiresAt, live).Scan(&generation); err != nil {
			return oauthwire.DeliveryRegistration{}, err
		}
	} else if !proved || !live || generation != credential.BindingID {
		return oauthwire.DeliveryRegistration{}, ErrDeliveryRegistration
	}
	projects := credential.Projects
	if projects == nil {
		projects = []string{}
	}
	value, err := scanDeliveryRegistration(db.QueryRow(ctx, `insert into oauth_delivery_registrations as r
		(id, session, binding_id, owner_listener, credential_id, person, project_scope, projects, edge, expires_at)
		select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10
		where $10 > clock_timestamp() and ($9 or exists (
			select 1 from oauth_access_tokens where signature = $5 and active and expires_at > clock_timestamp()))
		returning `+deliveryColumns,
		id, credential.Session, generation, owner, credentialID, credential.Person,
		credential.ProjectScope, projects, edge, credential.ExpiresAt))
	if err != nil {
		return oauthwire.DeliveryRegistration{}, err
	}
	return value, s.Commit(ctx)
}

// DeliveryRelayOwner checks the process serving the exact durable. It
// never grants a registration or transfers its cursor to another registration.
func (s *Store) DeliveryRelayOwner(ctx context.Context, id, session, owner, publisher string) (oauthwire.DeliveryRegistration, error) {
	const eligible = `r.id = $1::text::uuid and r.session = $2 and r.owner_listener = $3
		and r.active and r.closed_at is null and r.expires_at > clock_timestamp() and ` + liveDeliveryCredential
	query := `select ` + deliveryColumns + ` from oauth_delivery_registrations r where ` + eligible + `
		and r.publisher = $4::text::uuid and exists (select 1 from oauth_delivery_publishers p
			where p.id = r.publisher and ` + activeDeliveryPublisher + `)`
	return scanDeliveryRegistration(s.db(ctx).QueryRow(ctx, query, id, session, owner, publisher))
}

// RetiredDeliveryRegistration proves a registration cannot reopen. Absence is
// not retirement; the caller must still apply the existing session-gone check.
func (s *Store) RetiredDeliveryRegistration(ctx context.Context, id, owner string) (oauthwire.DeliveryRegistration, error) {
	return scanDeliveryRegistration(s.db(ctx).QueryRow(ctx, `select `+deliveryColumns+`
		from oauth_delivery_registrations r where r.id = $1::text::uuid and r.owner_listener = $2
		and (r.closed_at is not null or r.expires_at <= clock_timestamp())`, id, owner))
}

// CloseDeliveryRegistration ends only the authenticated registration. Keep its row
// and immutable addressed history; closing never settles a publisher's promises.
func (s *Store) CloseDeliveryRegistration(ctx context.Context, id, owner, credentialID string, credential oauthwire.DeliveryCredential) (oauthwire.DeliveryRegistration, error) {
	if owner == "" {
		return oauthwire.DeliveryRegistration{}, ErrDeliveryRegistration
	}
	return scanDeliveryRegistration(s.db(ctx).QueryRow(ctx, `update oauth_delivery_registrations r
		set closed_at = coalesce(closed_at, clock_timestamp()), active = false
		where r.id = $1::text::uuid and r.owner_listener = $2 and r.credential_id = $3 and r.session = $4
		and r.edge = $5 and (r.edge or r.binding_id = nullif($6, '')::uuid)
		returning `+deliveryColumns,
		id, owner, credentialID, credential.Session, credential.EdgeTokenID != "", credential.BindingID))
}

// CheckDeliveryRegistration matches exact credential and scope. An empty owner is used
// only by the in-process NATS callout; it cannot change the registration. An already
// active registration is not moved when its session gets another generation.
func (s *Store) CheckDeliveryRegistration(ctx context.Context, id, owner, credentialID string, credential oauthwire.DeliveryCredential, activate bool, publishers ...string) (oauthwire.DeliveryRegistration, error) {
	if activate && owner == "" {
		return oauthwire.DeliveryRegistration{}, ErrDeliveryRegistration
	}
	projects := credential.Projects
	if projects == nil {
		projects = []string{}
	}
	const exact = `r.id = $1::text::uuid and ($2 = '' or r.owner_listener = $2)
		and r.credential_id = $3 and r.session = $4 and r.edge = $5
		and (r.edge or r.binding_id = nullif($6, '')::uuid)
		and r.person = $7 and r.project_scope = $8 and r.projects = $9
		and r.closed_at is null and r.expires_at > clock_timestamp()
		and ` + liveDeliveryCredential + `
		and (r.active or exists (select 1 from oauth_session_bindings b
			where b.session = r.session and b.binding_id = r.binding_id
			and b.expires_at > clock_timestamp()))`
	query := `select ` + deliveryColumns + ` from oauth_delivery_registrations r where ` + exact
	args := []any{id, owner, credentialID, credential.Session,
		credential.EdgeTokenID != "", credential.BindingID, credential.Person, credential.ProjectScope, projects}
	if !activate {
		return scanDeliveryRegistration(s.pool.QueryRow(ctx, query, args...))
	}
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return oauthwire.DeliveryRegistration{}, err
	}
	defer s.Rollback(ctx)
	db := s.db(ctx)
	// Read the binding only after acquiring the same lock as a replacement. A
	// prepared registration must not become active against a pre-handover snapshot.
	var locked bool
	err = db.QueryRow(ctx, `select true from oauth_session_bindings where session = $1 for update`, credential.Session).Scan(&locked)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oauthwire.DeliveryRegistration{}, err
	}
	var publisher string
	if len(publishers) != 0 {
		publisher = publishers[0]
	}
	query = `update oauth_delivery_registrations r set active = true,
		expires_at = case when r.edge then greatest(r.expires_at, $10) else r.expires_at end,
		publisher = coalesce(nullif($11, '')::uuid, r.publisher)
		where ` + exact + ` and ($11 = '' or exists (select 1 from oauth_delivery_publishers p
			where p.id = nullif($11, '')::uuid and p.owner_listener = $2
			and ` + activeDeliveryPublisher + ` for share)) returning ` + deliveryColumns
	value, err := scanDeliveryRegistration(db.QueryRow(ctx, query, append(args, credential.ExpiresAt, publisher)...))
	if err != nil {
		return oauthwire.DeliveryRegistration{}, err
	}
	if credential.EdgeTokenID != "" && locked {
		if _, err := db.Exec(ctx, `update oauth_session_bindings set expires_at = greatest(expires_at, $4)
			where session = $1 and binding_id = $2 and principal = $3 and expires_at > clock_timestamp()`,
			credential.Session, value.BindingID, edgeDeliveryPrincipal+credential.EdgeTokenID, value.ExpiresAt); err != nil {
			return oauthwire.DeliveryRegistration{}, err
		}
	}
	return value, s.Commit(ctx)
}

// ReadDeliveryBinding reads a binding and all its eligible registrations in one database
// snapshot. Only the registered listener may ask to discover the current ID by name.
func (s *Store) ReadDeliveryBinding(ctx context.Context, session, bindingID, edgeOwner string) (id, principal string, registrations []oauthwire.DeliveryRegistration, err error) {
	rows, err := s.pool.Query(ctx, `select b.binding_id::text, b.principal,
		coalesce(r.id::text, ''), coalesce(r.person, ''), coalesce(r.project_scope, ''),
		coalesce(r.projects, '{}'::text[]), r.expires_at
		from oauth_session_bindings b left join oauth_delivery_registrations r
		on r.session = b.session and r.binding_id = b.binding_id and r.active
		and r.closed_at is null and r.expires_at > clock_timestamp() and `+liveDeliveryCredential+`
		where b.session = $1 and ($2 = '' or b.binding_id = nullif($2, '')::uuid)
		and b.expires_at > clock_timestamp()
		and (($4 = '' and b.binding_proved and b.bound_at is not null)
			or (r.edge and starts_with(b.principal, $3) and ($4 = '' or r.owner_listener = $4)))
		order by r.id`, session, bindingID, edgeDeliveryPrincipal, edgeOwner)
	if err != nil {
		return "", "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r oauthwire.DeliveryRegistration
		var expires *time.Time
		if err := rows.Scan(&id, &principal, &r.ID, &r.Person, &r.ProjectScope, &r.Projects, &expires); err != nil {
			return "", "", nil, err
		}
		if expires != nil {
			r.Session, r.BindingID, r.Active, r.ExpiresAt = session, id, true, *expires
			registrations = append(registrations, r)
		}
	}
	return id, principal, registrations, rows.Err()
}

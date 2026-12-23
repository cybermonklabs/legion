package oauthstore

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var ErrPublicDeliveryClosed = errors.New("oauthstore: public delivery admission is closed or not held by this publisher")

// OpenDeliveryPublisher issues a fresh admission and bars new work under earlier admissions of
// this Pod. Supersession is not retirement and does not settle any old promise.
func (s *Store) OpenDeliveryPublisher(ctx context.Context, id, owner string, pod identity.PodIdentity, container string) error {
	if !pod.Bound() || container == "" {
		return ErrPublicDeliveryClosed
	}
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer s.Rollback(ctx)
	db := s.db(ctx)
	if err := s.lockDeliveryPod(ctx, pod); err != nil {
		return err
	}
	var retired bool
	if err := db.QueryRow(ctx, `select exists (select 1 from oauth_delivery_pod_retirements
		where pod_issuer = $1 and pod_uid = $2)`, pod.IssuerURL, pod.UID).Scan(&retired); err != nil {
		return err
	}
	if retired {
		return ErrPublicDeliveryClosed
	}
	if _, err := db.Exec(ctx, `update oauth_delivery_publishers set superseded_at = clock_timestamp()
		where pod_issuer = $1 and pod_uid = $2 and superseded_at is null`, pod.IssuerURL, pod.UID); err != nil {
		return err
	}
	if _, err := db.Exec(ctx, `insert into oauth_delivery_publishers
		(id, owner_listener, pod_issuer, pod_account, pod_namespace, pod_name, pod_uid, pod_container) values ($1,$2,$3,$4,$5,$6,$7,$8)`,
		id, owner, pod.IssuerURL, pod.Account, pod.Namespace, pod.Name, pod.UID, container); err != nil {
		return err
	}
	return s.Commit(ctx)
}

func (s *Store) lockDeliveryPod(ctx context.Context, pod identity.PodIdentity) error {
	_, err := s.db(ctx).Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1 || '/' || $2, 734))`, pod.IssuerURL, pod.UID)
	return err
}

func (s *Store) lockActiveDeliveryPublisher(ctx context.Context, id, owner string, pod identity.PodIdentity) error {
	if !pod.Bound() {
		return ErrPublicDeliveryClosed
	}
	if err := s.lockDeliveryPod(ctx, pod); err != nil {
		return err
	}
	return s.CheckDeliveryPublisher(ctx, id, owner, pod)
}

// Use the same active predicate for a verified Pod, a registration, and the NATS grant.
const activeDeliveryPublisher = `p.pod_uid is not null and p.superseded_at is null
	and not exists (select 1 from oauth_delivery_pod_retirements retired
		where retired.pod_issuer = p.pod_issuer and retired.pod_uid = p.pod_uid)`

func (s *Store) CheckDeliveryPublisher(ctx context.Context, id, owner string, pod identity.PodIdentity) error {
	var found bool
	err := s.db(ctx).QueryRow(ctx, `select true from oauth_delivery_publishers p
		where id = $1 and owner_listener = $2 and `+activeDeliveryPublisher+`
		and (pod_issuer, pod_account, pod_namespace, pod_name, pod_uid) = ($3,$4,$5,$6,$7)`,
		id, owner, pod.IssuerURL, pod.Account, pod.Namespace, pod.Name, pod.UID).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPublicDeliveryClosed
	}
	return err
}

// DeliveryPublisherPodCurrent checks NATS's verified Pod against a broker admission; the
// caller cannot supply an owner label or choose an admission to match.
func (s *Store) DeliveryPublisherPodCurrent(ctx context.Context, pod identity.PodIdentity) (bool, error) {
	if !pod.Bound() {
		return false, nil
	}
	var found bool
	err := s.pool.QueryRow(ctx, `select exists (select 1 from oauth_delivery_publishers p
		where pod_issuer = $1 and pod_uid = $2 and pod_account = $3 and pod_namespace = $4 and pod_name = $5
		and `+activeDeliveryPublisher+`)`, pod.IssuerURL, pod.UID, pod.Account, pod.Namespace, pod.Name).Scan(&found)
	return found, err
}

// BeginPublicDelivery locks the active Pod and the public projects before it
// acquires a write attempt. A new attempt UUID cannot bypass a live or terminal
// record for this exact recipient, stored source and transport.
func (s *Store) BeginPublicDelivery(ctx context.Context, publisher, owner string, pod identity.PodIdentity, attempt string, key oauthwire.DeliveryWriteKey, publicRevisions map[string]int64) (oauthwire.DeliveryDisposition, error) {
	if !key.Valid() {
		return "", ErrPublicDeliveryClosed
	}
	projects := slices.Sorted(maps.Keys(publicRevisions))
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return "", err
	}
	defer s.Rollback(ctx)
	if err := s.lockActiveDeliveryPublisher(ctx, publisher, owner, pod); err != nil {
		return "", err
	}
	for _, project := range projects {
		if project == "" || publicRevisions[project] < 0 {
			return "", ErrPublicDeliveryClosed
		}
		closed, err := s.lockDeliveryPrivacyGate(ctx, project)
		if err != nil {
			return "", err
		}
		if publicRevisions[project] <= closed {
			return "", ErrPublicDeliveryClosed
		}
	}
	db := s.db(ctx)
	var state oauthwire.DeliveryDisposition
	err = db.QueryRow(ctx, `insert into oauth_delivery_promises as p
		(id, publisher, projects, registration, stream_lifetime, stream_sequence, transport, write_variant)
		values ($1, $2, coalesce($3, '{}'::text[]), $4, $5, $6, $7, $8)
		on conflict (registration, stream_lifetime, stream_sequence, transport)
		do update set id = excluded.id, publisher = excluded.publisher, projects = excluded.projects,
			write_variant = excluded.write_variant, disposition = 'pending', settled_at = null
		where p.disposition = 'unsent'
		returning disposition`, attempt, publisher, projects, key.Registration, key.Stream, int64(key.Sequence), key.Transport, key.Variant).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		err = db.QueryRow(ctx, `select disposition from oauth_delivery_promises
			where registration = $1 and stream_lifetime = $2 and stream_sequence = $3 and transport = $4`,
			key.Registration, key.Stream, int64(key.Sequence), key.Transport).Scan(&state)
	} else if err == nil {
		state = oauthwire.DeliveryAdmitted
	}
	if err != nil {
		return "", err
	}
	return state, s.Commit(ctx)
}

func (s *Store) lockDeliveryPrivacyGate(ctx context.Context, project string) (int64, error) {
	db := s.db(ctx)
	if _, err := db.Exec(ctx, `insert into oauth_delivery_privacy_gate (project) values ($1)
		on conflict (project) do nothing`, project); err != nil {
		return 0, err
	}
	var revision int64
	err := db.QueryRow(ctx, `select closed_revision from oauth_delivery_privacy_gate
		where project = $1 for update`, project).Scan(&revision)
	return revision, err
}

// ClosePublicDelivery closes admission through the exact preparing revision. The gate
// stays closed even while this answer reports a pending promise. Dispatch still must
// accept the acknowledgement for this exact project and revision; this is not a switch.
func (s *Store) ClosePublicDelivery(ctx context.Context, project string, revision int64) (bool, error) {
	if project == "" || revision <= 0 {
		return false, ErrPublicDeliveryClosed
	}
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return false, err
	}
	defer s.Rollback(ctx)
	closed, err := s.lockDeliveryPrivacyGate(ctx, project)
	if err != nil || revision < closed {
		return false, err
	}
	db := s.db(ctx)
	if _, err := db.Exec(ctx, `update oauth_delivery_privacy_gate set closed_revision = $2 where project = $1`, project, revision); err != nil {
		return false, err
	}
	var waiting bool
	if err := db.QueryRow(ctx, `select exists (select 1 from oauth_delivery_promises
		where settled_at is null and projects @> array[$1]::text[])`, project).Scan(&waiting); err != nil {
		return false, err
	}
	return !waiting, s.Commit(ctx)
}

// SettlePublicDelivery accepts a report only from the original verified
// publisher. It cannot reclassify a prior terminal record.
func (s *Store) SettlePublicDelivery(ctx context.Context, publisher, owner string, pod identity.PodIdentity, attempt string, state oauthwire.DeliveryDisposition) error {
	if !pod.Bound() || (state != oauthwire.DeliveryAccepted && state != oauthwire.DeliveryUnsent) {
		return ErrPublicDeliveryClosed
	}
	written, err := s.pool.Exec(ctx, `update oauth_delivery_promises p
		set disposition = $9, settled_at = coalesce(p.settled_at, clock_timestamp())
		from oauth_delivery_publishers pub where p.id = $1 and p.publisher = $2
		and pub.id = p.publisher and pub.owner_listener = $3
		and (pub.pod_issuer, pub.pod_account, pub.pod_namespace, pub.pod_name, pub.pod_uid) = ($4,$5,$6,$7,$8)
		and p.disposition in ('pending', $9)`,
		attempt, publisher, owner, pod.IssuerURL, pod.Account, pod.Namespace, pod.Name, pod.UID, state)
	if err != nil {
		return err
	}
	if written.RowsAffected() != 1 {
		return ErrPublicDeliveryClosed
	}
	return nil
}

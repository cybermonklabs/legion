package oauthstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// DeliveryAddress reads a saved decision, or compares the original generation with a
// fresh authoritative read when called after the content's commit. Both a successful
// decision and a positive replacement are immutable. Lack of proof keeps it pending.
func (s *Store) DeliveryAddress(ctx context.Context, req oauthwire.DeliveryAddressRequest) (oauthwire.DeliveryAddress, error) {
	read := func() (oauthwire.DeliveryAddress, error) {
		answer := oauthwire.DeliveryAddress{DeliveryProposal: req.DeliveryProposal, State: "pending"}
		err := s.pool.QueryRow(ctx, `select a.state, array(
			select r.id::text from oauth_delivery_registrations r
			where r.id::text = any(a.registrations) and r.session = a.session and r.binding_id = a.binding_id
			and r.active and r.closed_at is null and r.expires_at > clock_timestamp() and `+liveDeliveryCredential+`
			order by r.id)
			from oauth_delivery_addresses a
			where a.id = $1 and a.session = $2 and a.binding_id = $3 and a.stream_id = $4 and a.stream_seq = $5`,
			req.ID, req.Session, req.BindingID, req.StreamID, req.Sequence).
			Scan(&answer.State, &answer.Registrations)
		if errors.Is(err, pgx.ErrNoRows) {
			return answer, nil
		}
		// The committed set remains immutable. Return only its still-authorized members.
		if err == nil && answer.State == "confirmed" && len(answer.Registrations) == 0 {
			answer.State = "withheld"
		}
		return answer, err
	}
	answer, err := read()
	if err != nil || !req.Confirm || answer.State != "pending" {
		return answer, err
	}
	current, _, active, err := s.ReadDeliveryBinding(ctx, req.Session, "", "")
	if err != nil || current == "" {
		return answer, err
	}
	ids := []string{}
	state := "withheld"
	if current == req.BindingID {
		if len(active) == 0 {
			return answer, nil
		}
		state = "confirmed"
		ids = make([]string, 0, len(active))
		for _, registration := range active {
			ids = append(ids, registration.ID)
		}
	}
	_, err = s.pool.Exec(ctx, `insert into oauth_delivery_addresses
		(id, session, binding_id, stream_id, stream_seq, state, registrations)
		values ($1, $2, $3, $4, $5, $6, $7) on conflict (id) do nothing`,
		req.ID, req.Session, req.BindingID, req.StreamID, req.Sequence, state, ids)
	if err != nil {
		return answer, err
	}
	return read()
}

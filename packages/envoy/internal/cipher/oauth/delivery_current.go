package oauth

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// CurrentDeliveryBinding reads the proved current binding, independently of any access token
// that was minted for the name. An account binding stays non-person even when some of its
// credentials name acting people. An empty kind conveys no proof.
func (p *Provider) CurrentDeliveryBinding(ctx context.Context, session, id string) (kind, person string, err error) {
	principal, err := p.store.CurrentBindingPrincipal(ctx, session, id)
	if err != nil || principal == "" {
		return "", "", err
	}
	return deliveryPrincipal(principal)
}

func deliveryPrincipal(principal string) (kind, person string, err error) {
	_, subject, _ := strings.Cut(principal, ":")
	if subject == "" || strings.TrimSpace(subject) != subject {
		return "", "", nil
	}
	switch holder, person := principalKind(principal); holder {
	case kindPerson:
		return "person", person, nil
	case kindSignIn:
		signIn := subject[len(person)+1:]
		if id, err := uuid.Parse(signIn); err == nil && id != uuid.Nil && id.String() == signIn {
			return "person", person, nil
		}
	case kindPod, kindMachine, kindWorkflow:
		return "non_person", "", nil
	}
	return "", "", nil
}

// ReadDeliveryCurrent uses the authoritative name row, never an introspection
// cache, for both the binding and its active registrations.
func (p *Provider) ReadDeliveryCurrent(ctx context.Context, session, bindingID, edgeOwner string) (oauthwire.DeliveryCurrent, error) {
	id, principal, registrations, err := p.store.ReadDeliveryBinding(ctx, session, bindingID, edgeOwner)
	if err != nil || id == "" {
		return oauthwire.DeliveryCurrent{}, err
	}
	kind, person, err := deliveryPrincipal(principal)
	if strings.HasPrefix(principal, "edge-delivery:") && len(registrations) != 0 {
		kind, person = "person", registrations[0].Person
	}
	return oauthwire.DeliveryCurrent{Session: session, BindingID: id, Kind: kind, Person: person, Registrations: registrations}, err
}

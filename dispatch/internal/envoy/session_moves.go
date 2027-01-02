package envoy

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/listenerclient"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// LiveMoveRegistration reads the leader's evidence for a move. A 404 gives no live evidence;
// an unanswered read is not a 404 and cannot trigger a stopped-owner lookup.
func (c *Client) LiveMoveRegistration(ctx context.Context, sessionID string) (listenerwire.LiveMoveRegistration, error) {
	var registration listenerwire.LiveMoveRegistration
	refusal, err := c.readMove(ctx, sessionID, listenerwire.LiveMoveRegistrationView, "live move registration", &registration)
	switch {
	case err != nil:
		return listenerwire.LiveMoveRegistration{}, err
	case refusal != nil && refusal.Status == http.StatusNotFound:
		return listenerwire.LiveMoveRegistration{}, ErrNotFound
	case refusal != nil:
		return listenerwire.LiveMoveRegistration{}, unavailableGetStatus(refusal)
	}
	return registration, checkLiveMove(registration, sessionID)
}

func checkLiveMove(registration listenerwire.LiveMoveRegistration, sessionID string) error {
	if registration.SessionID == sessionID && registration.RegistrationPrincipal != "" {
		return nil
	}
	return fmt.Errorf("%w: invalid live move registration", ErrUnavailable)
}

// StoppedMoveOwner reads the owner only for a first assignment after the live record is gone.
// Never use it to prove a live registration for a reservation. A session with no stopped record is
// ErrNotFound, and one that still has a registry entry ErrStillRegistered (stoppedMoveRefusal).
func (c *Client) StoppedMoveOwner(ctx context.Context, sessionID string) (listenerwire.StoppedMoveOwner, error) {
	var owner listenerwire.StoppedMoveOwner
	refusal, err := c.readMove(ctx, sessionID, listenerwire.StoppedMoveOwnerView, "stopped move owner", &owner)
	switch {
	case err != nil:
		return listenerwire.StoppedMoveOwner{}, err
	case refusal != nil:
		return listenerwire.StoppedMoveOwner{}, stoppedMoveRefusal(refusal)
	}
	return owner, checkStoppedMoveOwner(owner, sessionID)
}

func checkStoppedMoveOwner(owner listenerwire.StoppedMoveOwner, sessionID string) error {
	if owner.SessionID != sessionID || (owner.NonPerson && owner.Unsupported) ||
		(owner.Person != "") == (owner.NonPerson || owner.Unsupported) {
		return fmt.Errorf("%w: ambiguous stopped move owner", ErrUnavailable)
	}
	return nil
}

// StoppedMoveRegistration reads the stopped registration a legacy move takes over: its principal
// and key thumbprint. A session with no stopped record is ErrNotFound, and one that still has a
// registry entry ErrStillRegistered (stoppedMoveRefusal).
func (c *Client) StoppedMoveRegistration(ctx context.Context, sessionID string) (listenerwire.StoppedMoveRegistration, error) {
	var registration listenerwire.StoppedMoveRegistration
	refusal, err := c.readMove(ctx, sessionID, listenerwire.StoppedMoveRegistrationView, "stopped move registration", &registration)
	switch {
	case err != nil:
		return listenerwire.StoppedMoveRegistration{}, err
	case refusal != nil:
		return listenerwire.StoppedMoveRegistration{}, stoppedMoveRefusal(refusal)
	}
	return registration, checkStoppedMove(registration, sessionID)
}

func checkStoppedMove(registration listenerwire.StoppedMoveRegistration, sessionID string) error {
	if registration.SessionID != sessionID || strings.IndexFunc(registration.KeyThumbprint, unicode.IsSpace) >= 0 {
		return fmt.Errorf("%w: invalid stopped move registration", ErrUnavailable)
	}
	return nil
}

func (c *Client) readMove(ctx context.Context, sessionID, view, named string, answer any) (*listenerclient.Refusal, error) {
	call := c.newCall(http.MethodGet, "/v1/registry/"+url.PathEscape(sessionID))
	call.answers = named
	_, refusal, err := call.ask(ctx, "?view="+view, nil, answer)
	return refusal, err
}

func stoppedMoveRefusal(refusal *listenerclient.Refusal) error {
	switch refusal.Status {
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusConflict:
		var failure listenerwire.APIError
		if decodeRefusal(refusal, &failure) == nil && failure.Code == listenerwire.CodeStillRegistered {
			return ErrStillRegistered
		}
	}
	return unavailableGetStatus(refusal)
}

package secrets

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
)

// tailscaleTokenURL is Tailscale's token exchange:
// https://tailscale.com/docs/features/workload-identity-federation#token-exchange-api
const tailscaleTokenURL = "https://api.tailscale.com/api/v2/oauth/token-exchange"

// TailscaleBinding is the one stored secret that may name a client ID, and that ID.
type TailscaleBinding struct{ Secret, ClientID string }

type TailscaleFederation struct {
	Binding   TailscaleBinding
	TokenFile string
	TokenURL  string
	HTTP      *http.Client
	Retry     *Retry
	Now       func() time.Time
}

func (m TailscaleFederation) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	const what = "exchange a Tailscale federation token"
	identity, err := m.identity(req)
	if err != nil {
		return Minted{}, err
	}
	token, err := projectedToken(m.TokenFile, "Tailscale")
	if err != nil {
		return Minted{}, err
	}
	form := url.Values{"client_id": {identity.ClientID}, "jwt": {token}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, cmp.Or(m.TokenURL, tailscaleTokenURL), strings.NewReader(form.Encode()))
	if err != nil {
		return Minted{}, fmt.Errorf("%w: create the Tailscale token exchange request: %w", ErrMintUpstream, err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	asked := now()
	// Tailscale does not document whether it takes one projected token twice.
	payload, err := mintCall(m.Retry.startOnce(req.Type), redirects.Refused(cmp.Or(m.HTTP, ownClient)), request, what, "Tailscale", http.StatusOK, mintResponseLimit, false, nil)
	if err != nil {
		return Minted{}, err
	}
	var answer struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if json.Unmarshal(payload, &answer) != nil {
		return Minted{}, fmt.Errorf("%w: decode the Tailscale token exchange's answer: not a JSON object of its fields", ErrMintUpstream)
	}
	if answer.AccessToken == "" {
		return Minted{}, fmt.Errorf("%w: Tailscale answered no access token", ErrMintUpstream)
	}
	if strings.TrimSpace(answer.AccessToken) != answer.AccessToken {
		return Minted{}, fmt.Errorf("%w: Tailscale answered an access token with white space around it", ErrMintUpstream)
	}
	if strings.Contains(answer.AccessToken, token) {
		return Minted{}, fmt.Errorf("%w: Tailscale answered the broker's own projected token as the access token", ErrMintUpstream)
	}
	if answer.ExpiresIn <= 0 {
		return Minted{}, fmt.Errorf("%w: Tailscale answered a token with no lifetime", ErrMintUpstream)
	}
	if answer.ExpiresIn > int64(math.MaxInt64/time.Second) {
		return Minted{}, fmt.Errorf("%w: Tailscale answered a token with a lifetime past what the broker can count", ErrMintUpstream)
	}
	return Minted{Value: answer.AccessToken, Expires: asked.Add(time.Duration(answer.ExpiresIn) * time.Second)}, nil
}

func (m TailscaleFederation) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	_, err := m.identity(req)
	return Metadata{}, err
}

func (m TailscaleFederation) identity(req MintRequest) (TailscaleFederationValue, error) {
	if m.TokenFile == "" {
		return TailscaleFederationValue{}, fmt.Errorf("%w: secret %s: the broker mints a Tailscale token only while BROKER_TAILSCALE_TOKEN_FILE and BROKER_TAILSCALE_FEDERATION_SECRET are set", ErrMintRefused, req.named())
	}
	parsed, err := ParseValue(typeTailscaleFederation, req.Value)
	if err != nil {
		return TailscaleFederationValue{}, err
	}
	if req.Source != m.Binding.Secret {
		return TailscaleFederationValue{}, fmt.Errorf("%w: secret %s: the deployment binds no Tailscale client id to %s", ErrMintNotBound, req.named(), req.Source)
	}
	if parsed.TailscaleFederation.ClientID != m.Binding.ClientID {
		return TailscaleFederationValue{}, fmt.Errorf("%w: secret %s: the deployment binds %s to the Tailscale client id %s, which its stored value does not name", ErrMintNotBound, req.named(), req.Source, m.Binding.ClientID)
	}
	return parsed.TailscaleFederation, nil
}

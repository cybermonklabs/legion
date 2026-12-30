package secrets

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/redirects"
)

// tailscaleTokenURL is Tailscale's token exchange:
// https://tailscale.com/docs/features/workload-identity-federation#token-exchange-api
const tailscaleTokenURL = "https://api.tailscale.com/api/v2/oauth/token-exchange"

type TailscaleFederation struct {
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
	// Each mint until the file is rotated presents this same token, so a second attempt may too.
	payload, err := mintCall(m.Retry.start(req.Type), redirects.Refused(cmp.Or(m.HTTP, ownClient)), request, what, "Tailscale", http.StatusOK, mintResponseLimit, true, nil)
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
	if answer.ExpiresIn <= 0 {
		return Minted{}, fmt.Errorf("%w: Tailscale answered a token with no lifetime", ErrMintUpstream)
	}
	return Minted{Value: answer.AccessToken, Expires: asked.Add(time.Duration(answer.ExpiresIn) * time.Second)}, nil
}

func (m TailscaleFederation) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	_, err := m.identity(req)
	return Metadata{}, err
}

func (m TailscaleFederation) identity(req MintRequest) (TailscaleFederationValue, error) {
	if m.TokenFile == "" {
		return TailscaleFederationValue{}, fmt.Errorf("%w: secret %s: the broker mints a Tailscale token only while BROKER_TAILSCALE_TOKEN_FILE names its projected token", ErrMintRefused, req.named())
	}
	parsed, err := ParseValue(typeTailscaleFederation, req.Value)
	return parsed.TailscaleFederation, err
}

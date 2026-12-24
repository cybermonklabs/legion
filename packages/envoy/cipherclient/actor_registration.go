package cipherclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	internal "github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const actorBindingPath = "/v1/oauth/exchange/actor-bindings"

type LauncherIdentity = ciphertoken.LauncherIdentity
type LauncherVerifierOptions = ciphertoken.Options

// LauncherVerifier exposes only the launcher-only proof path to the worker daemon.
type LauncherVerifier struct{ verifier *ciphertoken.Verifier }

func NewLauncherVerifier(opts LauncherVerifierOptions) (*LauncherVerifier, error) {
	verifier, err := ciphertoken.New(opts)
	if err != nil {
		return nil, err
	}
	return &LauncherVerifier{verifier: verifier}, nil
}

func (v *LauncherVerifier) Verify(ctx context.Context, r *http.Request) (LauncherIdentity, error) {
	return v.verifier.VerifyLauncher(ctx, r)
}

type ActorRegistration struct {
	Kind               string `json:"binding_kind"`
	ActorUID           string `json:"actor_uid"`
	Generation         int64  `json:"binding_generation"`
	Thumbprint         string `json:"thumbprint,omitempty"`
	Role               string `json:"role,omitempty"`
	Session            string `json:"session,omitempty"`
	LauncherGeneration int64  `json:"launcher_generation,omitempty"`
}

type ActorRegistrationResult struct {
	ID         string `json:"binding_id"`
	Owner      string `json:"owner"`
	Registrar  string `json:"registrar"`
	Kind       string `json:"binding_kind"`
	ActorUID   string `json:"actor_uid"`
	Session    string `json:"session"`
	Generation int64  `json:"binding_generation"`
	Thumbprint string `json:"thumbprint"`
}

type ActorRegistrar struct {
	base    string
	account interface{ Read() (string, error) }
	http    *http.Client
}

// NewActorRegistrar uses the daemon's own projected service-account token.
func NewActorRegistrar(origin string, account interface{ Read() (string, error) }, client *http.Client) (*ActorRegistrar, error) {
	origin = strings.TrimRight(origin, "/")
	u, err := url.Parse(origin)
	if err != nil || !internal.TrustedBrokerURL(origin) || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || account == nil {
		return nil, errors.New("cipherclient: actor registration requires a broker origin and registrar identity")
	}
	if client == nil {
		client = HTTPClient()
	}
	bounded := *client
	bounded.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if bounded.Timeout == 0 {
		bounded.Timeout = 15 * time.Second
	}
	return &ActorRegistrar{base: origin, account: account, http: &bounded}, nil
}

func (c *ActorRegistrar) Register(ctx context.Context, binding ActorRegistration) (ActorRegistrationResult, error) {
	var result ActorRegistrationResult
	if err := c.post(ctx, actorBindingPath, binding, &result); err != nil {
		return ActorRegistrationResult{}, err
	}
	if result.ID == "" || result.Owner == "" || result.Registrar == "" || result.Kind != binding.Kind ||
		result.ActorUID != binding.ActorUID || result.Generation != binding.Generation || result.Thumbprint != binding.Thumbprint ||
		(binding.Kind == "role" && result.Session != binding.Session) {
		return ActorRegistrationResult{}, errors.New("cipherclient: actor registration response changed the binding")
	}
	return result, nil
}

func (c *ActorRegistrar) End(ctx context.Context, binding ActorRegistration) error {
	binding.Thumbprint = ""
	return c.post(ctx, actorBindingPath+"/end", binding, nil)
}

func (c *ActorRegistrar) post(ctx context.Context, path string, binding ActorRegistration, result *ActorRegistrationResult) error {
	body, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	token, err := c.account.Read()
	if err != nil || token == "" {
		return errors.New("cipherclient: actor registrar identity is unavailable")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("cipherclient: could not construct actor registration request")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := c.http.Do(request)
	if err != nil {
		return errors.New("cipherclient: actor registration service unavailable")
	}
	defer response.Body.Close()
	if result == nil && response.StatusCode == http.StatusNoContent {
		return nil
	}
	if result == nil || response.StatusCode != http.StatusOK {
		return fmt.Errorf("cipherclient: actor registration refused (HTTP %d)", response.StatusCode)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, 8*1024))
	if err := decoder.Decode(result); err != nil {
		return errors.New("cipherclient: invalid actor registration response")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("cipherclient: unexpected data after actor registration response")
	}
	return nil
}

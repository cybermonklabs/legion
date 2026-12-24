package actors

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"golang.org/x/oauth2"
	"google.golang.org/api/impersonate"
)

type claimRequest struct {
	ActorUID  string `json:"actor_uid"`
	Atespace  string `json:"atespace"`
	ActorName string `json:"actor_name"`
	Purpose   string `json:"purpose"`
}

type claimAnswer struct {
	ActorUID          string `json:"actor_uid"`
	ExternalVolumeUID string `json:"external_volume_uid"`
	Namespace         string `json:"namespace"`
	ClaimName         string `json:"claim_name"`
	ClaimUID          string `json:"claim_uid"`
	VolumeName        string `json:"volume_name"`
	ReadOnly          *bool  `json:"read_only"`
}

type VolumeClaimClient struct {
	endpoint string
	tokens   oauth2.TokenSource
	client   *http.Client
	control  ateapi.ControlClient
}

func NewVolumeClaimClient(ctx context.Context, origin, audience, account, caFile string, control ateapi.ControlClient) (VolumeClaimClient, error) {
	if err := checkVolumeIssuerOrigin(origin, audience); err != nil {
		return VolumeClaimClient{}, err
	}
	if !strings.HasSuffix(account, ".iam.gserviceaccount.com") || strings.Count(account, "@") != 1 {
		return VolumeClaimClient{}, errors.New("the actor volume issuer needs the daemon's exact Google service account")
	}
	tokens, err := impersonate.IDTokenSource(ctx, impersonate.IDTokenConfig{
		Audience: audience, TargetPrincipal: account, IncludeEmail: true,
	})
	if err != nil {
		return VolumeClaimClient{}, fmt.Errorf("initialize actor volume issuer identity: %w", err)
	}
	return volumeClaimClient(origin, caFile, control, tokens)
}

func checkVolumeIssuerOrigin(origin, audience string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		origin != "https://"+u.Host || origin != audience {
		return errors.New("the actor volume issuer address and audience must be the same exact HTTPS origin")
	}
	return nil
}

func volumeClaimClient(origin, caFile string, control ateapi.ControlClient, tokens oauth2.TokenSource) (VolumeClaimClient, error) {
	if err := checkVolumeIssuerOrigin(origin, origin); err != nil {
		return VolumeClaimClient{}, err
	}
	if !filepath.IsAbs(caFile) || control == nil || tokens == nil {
		return VolumeClaimClient{}, errors.New("the actor volume issuer needs a serving CA, control API and identity")
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return VolumeClaimClient{}, fmt.Errorf("read actor volume issuer serving CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return VolumeClaimClient{}, errors.New("actor volume issuer serving CA contains no certificates")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return VolumeClaimClient{endpoint: origin + "/v1/actor-claims", tokens: tokens, client: client, control: control}, nil
}

func (c VolumeClaimClient) StartTokenClaim(ctx context.Context, actor *ateapi.Actor) (BoundActorVolume, error) {
	var none BoundActorVolume
	m := actor.GetMetadata()
	if m.GetUid() == "" || m.GetAtespace() == "" || m.GetName() == "" {
		return none, errors.New("the actor must have a recorded UID to request a claim")
	}
	volumes := actor.GetStatus().GetExternalVolumes()
	if len(volumes) != 1 || volumes[0].GetExternalVolume() == nil || volumes[0].GetExternalVolume().GetAtespace() != m.GetAtespace() {
		return none, errors.New("the actor must report one provisioned external volume")
	}
	ref := volumes[0].GetExternalVolume()
	volume, err := c.control.GetExternalVolume(ctx, &ateapi.GetExternalVolumeRequest{ExternalVolume: ref})
	if err != nil {
		return none, fmt.Errorf("read actor external volume: %w", err)
	}
	vm := volume.GetMetadata()
	if vm.GetUid() == "" || vm.GetAtespace() != ref.Atespace || vm.GetName() != ref.Name || volume.GetStatus().GetCsi() == nil {
		return none, errors.New("Substrate did not confirm the actor's external volume")
	}
	data, err := json.Marshal(claimRequest{ActorUID: m.GetUid(), Atespace: m.GetAtespace(), ActorName: m.GetName(), Purpose: "start-token"})
	if err != nil {
		return none, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(data))
	if err != nil {
		return none, err
	}
	req.Header.Set("Content-Type", "application/json")
	token, err := c.tokens.Token()
	if err != nil {
		return none, fmt.Errorf("mint actor volume issuer identity: %w", err)
	}
	if !token.Valid() {
		return none, errors.New("the actor volume issuer identity is empty or expired")
	}
	token.SetAuthHeader(req)
	resp, err := c.client.Do(req)
	if err != nil {
		return none, fmt.Errorf("request actor's start-token claim: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return none, fmt.Errorf("the actor volume issuer returned HTTP %d", resp.StatusCode)
	}
	var got claimAnswer
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		return none, errors.New("the actor volume issuer returned an invalid claim")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return none, errors.New("the actor volume issuer returned extra claim data")
	}
	if got.ActorUID != m.GetUid() || got.ExternalVolumeUID != vm.GetUid() || got.Namespace != startTokenNamespace ||
		got.ClaimName == "" || got.ClaimUID == "" || got.VolumeName == "" || got.ReadOnly == nil || *got.ReadOnly {
		return none, errors.New("the issued claim does not match the actor UID, backing volume and start-token purpose")
	}
	return BoundActorVolume{ActorUID: got.ActorUID, ClaimNamespace: got.Namespace, ClaimName: got.ClaimName}, nil
}

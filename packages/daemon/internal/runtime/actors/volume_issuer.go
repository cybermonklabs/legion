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
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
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
	endpoint  string
	tokenFile string
	client    *http.Client
	control   ateapi.ControlClient
}

func NewVolumeClaimClient(endpoint, tokenFile, caFile string, control ateapi.ControlClient) (VolumeClaimClient, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" ||
		u.Fragment != "" || u.EscapedPath() != "/v1/actor-claims" || !filepath.IsAbs(tokenFile) || !filepath.IsAbs(caFile) || control == nil {
		return VolumeClaimClient{}, errors.New("the actor volume issuer requires its exact HTTPS claim endpoint, projected token file and serving CA")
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
	return VolumeClaimClient{endpoint: endpoint, tokenFile: tokenFile, client: client, control: control}, nil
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
	token, err := config.ReadSecretPointer("actor volume issuer token", c.tokenFile)
	if err != nil {
		return none, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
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

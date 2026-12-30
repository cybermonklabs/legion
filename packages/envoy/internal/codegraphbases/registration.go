package codegraphbases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"time"
)

const (
	registrationTimeout = 4 * time.Second
	maxRegistrationBody = 16 << 10
)

type engineRegistration struct {
	Buckets        BucketPair `json:"buckets"`
	Hash           string     `json:"hash"`
	Release        string     `json:"release"`
	SettingsDigest string     `json:"settings_digest"`
	State          string     `json:"state"`
	Test           *bool      `json:"test"`
}

func readEngineRegistration(ctx context.Context, buckets BucketPair, hash string) (engineRegistration, error) {
	testSetting := os.Getenv("CODEGRAPH_BASES_REGISTRATION_TEST")
	if testSetting != "" && testSetting != "true" && testSetting != "false" {
		return engineRegistration{}, errors.New("CODEGRAPH_BASES_REGISTRATION_TEST must be true or false")
	}
	test := testSetting == "true"
	token := os.Getenv("CODEGRAPH_BASES_REGISTRATION_TOKEN")
	endpoint, err := registrationEndpoint(os.Getenv("CODEGRAPH_BASES_REGISTRATION_URL"), token)
	if err != nil {
		return engineRegistration{}, err
	}
	endpoint.RawQuery = url.Values{"hash": {hash}, "test": {strconv.FormatBool(test)}}.Encode()

	ctx, cancel := context.WithTimeout(ctx, registrationTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return engineRegistration{}, fmt.Errorf("build registration request: %w", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return engineRegistration{}, fmt.Errorf("registration endpoint unavailable: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return engineRegistration{}, fmt.Errorf("no registration for engine %s (test=%t)", hash, test)
	}
	if response.StatusCode != http.StatusOK {
		return engineRegistration{}, fmt.Errorf("registration endpoint returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxRegistrationBody+1))
	if err != nil {
		return engineRegistration{}, fmt.Errorf("read registration response: %w", err)
	}
	if len(body) > maxRegistrationBody {
		return engineRegistration{}, fmt.Errorf("registration response exceeds %d bytes", maxRegistrationBody)
	}
	var registration engineRegistration
	if err := decodeStoreRecord(body, &registration); err != nil {
		return engineRegistration{}, fmt.Errorf("decode registration response: %w", err)
	}
	switch {
	case registration.Hash != hash:
		return engineRegistration{}, fmt.Errorf("registration engine hash %q does not match %s", registration.Hash, hash)
	case !maps.Equal(registration.Buckets, buckets):
		return engineRegistration{}, errors.New("registration does not match the requested bucket pair")
	case registration.Test == nil:
		return engineRegistration{}, errors.New("registration is missing the test row-set flag")
	case *registration.Test != test:
		return engineRegistration{}, fmt.Errorf("registration row set has test=%t, want test=%t", *registration.Test, test)
	case registration.State != "preparing" && registration.State != "active":
		return engineRegistration{}, fmt.Errorf("registration state %q must be preparing or active", registration.State)
	case registration.Release == "":
		return engineRegistration{}, errors.New("registration is missing the engine release")
	case !ValidEngineHash(registration.SettingsDigest):
		return engineRegistration{}, errors.New("registration requires a lowercase SHA-256 settings digest")
	}
	return registration, nil
}

func registrationEndpoint(rawURL, token string) (*url.URL, error) {
	if rawURL == "" {
		return nil, errors.New("CODEGRAPH_BASES_REGISTRATION_URL is required")
	}
	endpoint, err := url.Parse(rawURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.Path == "" || endpoint.User != nil || endpoint.Fragment != "" || (endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return nil, errors.New("CODEGRAPH_BASES_REGISTRATION_URL must be a full HTTP or HTTPS endpoint without credentials or a fragment")
	}
	if token != "" && endpoint.Scheme == "http" {
		address, err := netip.ParseAddr(endpoint.Hostname())
		if err != nil || !address.Unmap().IsLoopback() {
			return nil, errors.New("registration bearer token requires HTTPS or a literal loopback address")
		}
	}
	return endpoint, nil
}

func (r engineRegistration) checkEngine(source, release string, settings map[string]string) error {
	if release != r.Release {
		return fmt.Errorf("%s engine release %q does not match registration release %q", source, release, r.Release)
	}
	if settings == nil {
		return fmt.Errorf("%s engine is missing settings", source)
	}
	encoded, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("encode %s engine settings: %w", source, err)
	}
	if fmt.Sprintf("%x", sha256.Sum256(encoded)) != r.SettingsDigest {
		return fmt.Errorf("%s engine settings digest does not match registration", source)
	}
	return nil
}

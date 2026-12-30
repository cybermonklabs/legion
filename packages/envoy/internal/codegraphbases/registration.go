package codegraphbases

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	registrationTimeout = 4 * time.Second
	maxRegistrationBody = 16 << 10
)

type engineRegistration struct {
	Buckets  BucketPair `json:"buckets"`
	Hash     string     `json:"hash"`
	Release  string     `json:"release"`
	Settings []string   `json:"settings"`
	State    string     `json:"state"`
	Test     *bool      `json:"test"`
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
	}
	if err := checkRegisteredSettings(registration.Settings); err != nil {
		return engineRegistration{}, err
	}
	return registration, nil
}

func checkRegisteredSettings(settings []string) error {
	if settings == nil {
		return errors.New("registration is missing the engine settings")
	}
	previous := ""
	for i, setting := range settings {
		name, value, found := strings.Cut(setting, "=")
		switch {
		case !found || name == "":
			return fmt.Errorf("registration setting %d is not NAME=VALUE", i)
		case !strings.HasPrefix(name, "CODEGRAPH_"):
			return fmt.Errorf("registration setting %q is not a CODEGRAPH_ variable", name)
		case strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
			return fmt.Errorf("registration setting %d has a name that an environment file cannot hold", i)
		case strings.ContainsAny(value, "\n\r\x00"):
			return fmt.Errorf("registration setting %q has a value that an environment file cannot hold", name)
		case i > 0 && name == previous:
			return fmt.Errorf("registration repeats setting %q", name)
		case i > 0 && name < previous:
			return fmt.Errorf("registration settings are not sorted by name: %q follows %q", name, previous)
		}
		previous = name
	}
	return nil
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

func (r engineRegistration) checkIndex(engine Engine) error {
	if engine.Release != r.Release {
		return fmt.Errorf("index engine release %q does not match registration release %q", engine.Release, r.Release)
	}
	settings := make([]string, 0, len(engine.Settings))
	for _, name := range slices.Sorted(maps.Keys(engine.Settings)) {
		settings = append(settings, name+"="+engine.Settings[name])
	}
	if !slices.Equal(settings, r.Settings) {
		return errors.New("index engine settings do not match registration")
	}
	return nil
}

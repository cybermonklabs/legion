package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/util/validation"
)

type Actors struct {
	APIAddress            string      `yaml:"api_address"`
	APIAudience           string      `yaml:"api_audience"`
	Atespace              string      `yaml:"atespace"`
	IssueTemplate         string      `yaml:"issue_template"`
	ControllerTemplate    string      `yaml:"controller_template"`
	Egress                ActorEgress `yaml:"egress"`
	QuietMinutes          int         `yaml:"quiet_minutes"`
	StartTokenNamespace   string      `yaml:"start_token_namespace"`
	StartTokenImage       string      `yaml:"start_token_image"`
	StreamCAFile          string      `yaml:"stream_ca_file"`
	VolumeIssuerURL       string      `yaml:"volume_issuer_url"`
	VolumeIssuerAudience  string      `yaml:"volume_issuer_audience"`
	VolumeIssuerAccount   string      `yaml:"volume_issuer_account"`
	VolumeIssuerCAFile    string      `yaml:"volume_issuer_ca_file"`
	StartTokenWorkerClass string      `yaml:"start_token_worker_class"`
}

type ActorEgress struct {
	DaemonStream     string   `yaml:"daemon_stream"`
	EnvoyWSS         string   `yaml:"envoy_wss"`
	EnvoyListener    string   `yaml:"envoy_listener"`
	Dispatch         string   `yaml:"dispatch"`
	SessionFrontDoor string   `yaml:"session_front_door"`
	ModelGateway     string   `yaml:"model_gateway"`
	SpendRelay       string   `yaml:"spend_relay"`
	CipherAPI        string   `yaml:"cipher_api"`
	CipherAirlock    string   `yaml:"cipher_airlock"`
	GitHub           string   `yaml:"github"`
	CipherBootstrap  string   `yaml:"cipher_bootstrap"`
	CipherAudience   string   `yaml:"cipher_audience"`
	GoogleAPIs       []string `yaml:"google_apis"`
	BuildEndpoints   []string `yaml:"build_endpoints"`
	GradeEndpoints   []string `yaml:"grade_endpoints"`
	GoogleAudience   string   `yaml:"google_audience"`
}

func (e ActorEgress) PassthroughHosts() []string {
	return []string{e.DaemonStream, e.EnvoyWSS, e.EnvoyListener, e.Dispatch, e.SessionFrontDoor,
		e.ModelGateway, e.SpendRelay, e.CipherAPI, e.CipherAirlock, e.GitHub}
}

func (e ActorEgress) GoogleHosts() []string {
	out := make([]string, 0, len(e.GoogleAPIs)+len(e.BuildEndpoints)+len(e.GradeEndpoints))
	out = append(out, e.GoogleAPIs...)
	out = append(out, e.BuildEndpoints...)
	return append(out, e.GradeEndpoints...)
}

func ActorEndpoint(value string) (string, int32, error) {
	host, portText := value, "443"
	if strings.ContainsRune(value, ':') {
		var err error
		host, portText, err = net.SplitHostPort(value)
		if err != nil {
			return "", 0, errors.New("egress rule must name a DNS host, optionally with a port")
		}
	}
	port, err := strconv.ParseInt(portText, 10, 32)
	if err != nil || port < 1 || port > 65535 || net.ParseIP(host) != nil || len(validation.IsDNS1123Subdomain(host)) != 0 || !strings.ContainsRune(host, '.') {
		return "", 0, fmt.Errorf("egress rule %q must name an exact DNS host and a valid TLS port", value)
	}
	return host, int32(port), nil
}

func readActors(n *yaml.Node) (*Actors, error) {
	if n.Kind != yaml.MappingNode {
		return nil, errors.New("runtime.actors must be a mapping")
	}
	raw, err := yaml.Marshal(n)
	if err != nil {
		return nil, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	a := Actors{QuietMinutes: 10, StartTokenNamespace: "actor-start-token"}
	if err := decoder.Decode(&a); err != nil {
		return nil, fmt.Errorf("runtime.actors: %w", err)
	}
	if err := a.Validate(); err != nil {
		return nil, err
	}
	return &a, nil
}

func (a Actors) Validate() error {
	u, err := url.Parse(a.APIAddress)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("runtime.actors.api_address must be an HTTPS origin")
	}
	for _, part := range []struct{ name, value string }{{"atespace", a.Atespace}, {"issue_template", a.IssueTemplate}, {"controller_template", a.ControllerTemplate}} {
		if len(validation.IsDNS1123Label(part.value)) != 0 {
			return fmt.Errorf("runtime.actors.%s must be a DNS label", part.name)
		}
	}
	if a.StartTokenNamespace != "actor-start-token" {
		return errors.New("runtime.actors.start_token_namespace must be actor-start-token")
	}
	if a.QuietMinutes < 1 {
		return errors.New("runtime.actors.quiet_minutes must be positive")
	}
	if a.Egress.CipherAudience == "" {
		return errors.New("runtime.actors.egress requires the Cipher bootstrap audience")
	}
	if len(a.Egress.GoogleHosts()) != 0 && a.Egress.GoogleAudience == "" {
		return errors.New("runtime.actors.egress requires the Google token exchange audience")
	}
	seen := make(map[string]bool)
	add := func(address string, inspected bool) error {
		host, port, err := ActorEndpoint(address)
		if err != nil {
			return err
		}
		if port == 5432 || port == 6432 {
			return errors.New("actor session storage must use the session front door, not a database or pooler")
		}
		if prior, ok := seen[host]; ok && prior != inspected {
			return fmt.Errorf("actor egress cannot both inspect and pass through %s", host)
		}
		seen[host] = inspected
		return nil
	}
	for _, host := range a.Egress.PassthroughHosts() {
		if err := add(host, false); err != nil {
			return err
		}
	}
	if err := add(a.Egress.CipherBootstrap, true); err != nil {
		return err
	}
	for _, host := range a.Egress.GoogleAPIs {
		name, _, err := ActorEndpoint(host)
		if err != nil || !strings.HasSuffix(name, ".googleapis.com") {
			return fmt.Errorf("%q is not an exact Google API host", host)
		}
	}
	for _, host := range a.Egress.GoogleHosts() {
		if err := add(host, true); err != nil {
			return err
		}
	}
	return nil
}

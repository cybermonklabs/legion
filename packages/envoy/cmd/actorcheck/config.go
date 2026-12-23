package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type listenerConfig struct {
	Listen      string `json:"listen"`
	TLSCertFile string `json:"tls_cert_file"`
	TLSKeyFile  string `json:"tls_key_file"`
}

type config struct {
	listenerConfig
	CipherURL              string                    `json:"cipher_url"`
	CipherAccountTokenFile string                    `json:"cipher_account_token_file"`
	MappingIssuer          string                    `json:"mapping_issuer"`
	LocalOrigins           []string                  `json:"local_origins"`
	Delegates              map[string]delegateConfig `json:"delegates"`
	Remote                 *remoteConfig             `json:"remote"`
	Replay                 *replayConfig             `json:"replay"`
}

type delegateConfig struct {
	URL           string `json:"url"`
	Audience      string `json:"audience"`
	MappingIssuer string `json:"mapping_issuer"`
}

type remoteConfig struct {
	listenerConfig
	Audience    string   `json:"audience"`
	CallerEmail string   `json:"caller_email"`
	Origins     []string `json:"origins"`
}

type replayConfig struct {
	NATSURL       string `json:"nats_url"`
	NATSTokenFile string `json:"nats_token_file"`
}

func readConfig(path string) (config, error) {
	const limit = 64 << 10
	f, err := os.Open(path)
	if err != nil {
		return config{}, errors.New("cannot open config file")
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return config{}, errors.New("cannot read config within the size limit")
	}
	return decodeConfig(data)
}

func decodeConfig(data []byte) (config, error) {
	var c config
	if !uniqueConfigKeys(json.NewDecoder(bytes.NewReader(data)), 0) || decodeJSON(bytes.NewReader(data), &c) != nil {
		return c, errors.New("invalid config JSON")
	}
	return c, c.validate()
}

func decodeJSON(r io.Reader, into any) error {
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("extra data after JSON value")
	}
	return nil
}

// Case-folded duplicates are ambiguous because encoding/json matches struct keys without case.
func uniqueConfigKeys(d *json.Decoder, depth int) bool {
	if depth > 8 {
		return false
	}
	value, err := d.Token()
	if err != nil {
		return false
	}
	switch value {
	case json.Delim('{'):
		seen := map[string]struct{}{}
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return false
			}
			name = strings.ToLower(name)
			if _, exists := seen[name]; exists || !uniqueConfigKeys(d, depth+1) {
				return false
			}
			seen[name] = struct{}{}
		}
	case json.Delim('['):
		for d.More() {
			if !uniqueConfigKeys(d, depth+1) {
				return false
			}
		}
	default:
		return true
	}
	_, err = d.Token()
	return err == nil
}

func (c config) validate() error {
	if err := c.listenerConfig.validate(false); err != nil {
		return err
	}
	cipher, ok := absoluteURL(c.CipherURL)
	if !ok || !bareOrigin(cipher, true) || strings.Contains(c.CipherURL, "#") ||
		(cipher.Scheme != "https" && !(cipher.Scheme == "http" && isLoopback(cipher.Hostname()))) {
		return errors.New("cipher_url must be an HTTPS origin or loopback HTTP origin")
	}
	if c.CipherAccountTokenFile == "" || !configLabel(c.MappingIssuer) {
		return errors.New("cipher_account_token_file and mapping_issuer are required")
	}
	local, ok := originSet(c.LocalOrigins)
	if !ok || c.LocalOrigins == nil {
		return errors.New("local_origins must be an array of distinct HTTPS origins")
	}
	for origin, d := range c.Delegates {
		if !httpsOrigin(origin) {
			return errors.New("delegates keys must be exact HTTPS origins")
		}
		if _, exists := local[origin]; exists {
			return errors.New("a delegated origin also has a local route")
		}
		endpoint, ok := absoluteURL(d.URL)
		if !ok || endpoint.Scheme != "https" || endpoint.EscapedPath() != "/v1/check" || endpoint.ForceQuery || endpoint.RawQuery != "" || endpoint.Fragment != "" || strings.Contains(d.URL, "#") ||
			!httpsOrigin(d.Audience) || !configLabel(d.MappingIssuer) || d.MappingIssuer == c.MappingIssuer {
			return errors.New("delegates require an HTTPS /v1/check endpoint, an exact HTTPS audience and a separate mapping_issuer")
		}
	}
	if r := c.Remote; r != nil {
		if err := r.listenerConfig.validate(true); err != nil {
			return err
		}
		origins, ok := originSet(r.Origins)
		if !ok || len(origins) == 0 || !httpsOrigin(r.Audience) || !googleServiceAccount(r.CallerEmail) {
			return errors.New("remote requires exact origins, an HTTPS audience and a Google service account caller_email")
		}
		if len(c.Delegates) != 0 {
			return errors.New("a verifier receiving delegation cannot delegate")
		}
	}
	if len(local) == 0 && len(c.Delegates) == 0 && c.Remote == nil {
		return errors.New("at least one origin route is required")
	}
	if c.Replay == nil {
		return errors.New("replay is required for every listener")
	}
	return c.Replay.validate()
}

func (l listenerConfig) validate(remote bool) error {
	host, port, err := net.SplitHostPort(l.Listen)
	if l.Listen == "" || err != nil || strings.TrimSpace(host) != host || port == "" {
		return errors.New("listen must be a host and port")
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return errors.New("listen must have a numeric port")
	}
	if (l.TLSCertFile == "") != (l.TLSKeyFile == "") || (remote || !loopbackListener(l.Listen)) && l.TLSCertFile == "" {
		return errors.New("both TLS files are required for the delegation listener and any nonloopback listener")
	}
	return nil
}

const clusterReplayNATSURL = "nats://envoy-hub.envoy.svc.cluster.local:4222"

func (c replayConfig) validate() error {
	u, ok := absoluteURL(c.NATSURL)
	if !ok || !bareOrigin(u, false) || u.Port() == "" {
		return errors.New("replay.nats_url must be a NATS origin with explicit port")
	}
	// The existing hub protects its native NATS port with the cluster network policy.
	plain := u.Scheme == "nats" && (isLoopback(u.Hostname()) || c.NATSURL == clusterReplayNATSURL)
	if u.Scheme != "tls" && !plain {
		return errors.New("replay.nats_url requires TLS outside the in-cluster hub or an isolated loopback test")
	}
	if c.NATSTokenFile == "" && !isLoopback(u.Hostname()) {
		return errors.New("replay requires nats_token_file for nonloopback NATS")
	}
	return nil
}

func loopbackListener(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	return err == nil && isLoopback(host)
}

func isLoopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func absoluteURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return nil, false
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, false
		}
	}
	if _, err := netip.ParseAddr(u.Hostname()); err != nil && !asciiToken(u.Hostname(), ".-") {
		return nil, false
	}
	return u, true
}

func bareOrigin(u *url.URL, slash bool) bool {
	return (u.Path == "" || slash && u.EscapedPath() == "/") && !u.ForceQuery && u.RawQuery == "" && u.Fragment == ""
}

func httpsOrigin(raw string) bool {
	u, ok := absoluteURL(raw)
	return ok && u.Scheme == "https" && raw == "https://"+u.Host && u.Host == strings.ToLower(u.Host) && u.Port() != "443"
}

func originSet(origins []string) (map[string]struct{}, bool) {
	set := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		if _, exists := set[origin]; exists || !httpsOrigin(origin) {
			return nil, false
		}
		set[origin] = struct{}{}
	}
	return set, true
}

func configLabel(s string) bool { return asciiToken(s, "_.:-") }

func googleServiceAccount(s string) bool {
	name, domain, ok := strings.Cut(s, "@")
	return ok && s == strings.ToLower(s) && asciiToken(name, "-") &&
		strings.HasSuffix(domain, ".iam.gserviceaccount.com") && asciiToken(strings.TrimSuffix(domain, ".iam.gserviceaccount.com"), "-")
}

func asciiToken(s, extra string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte(extra, b) >= 0) {
			return false
		}
	}
	return true
}

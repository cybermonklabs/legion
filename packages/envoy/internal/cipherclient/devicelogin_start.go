package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/redirects"
)

// BrokerDeviceLoginClock drives the lifetime and polling of a device grant.
type BrokerDeviceLoginClock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

// BrokerDeviceLoginOptions names the approver, the login file and the broker.
type BrokerDeviceLoginOptions struct {
	Broker    cipheraddr.Address
	Path      string
	Person    string
	Host      string
	Reason    string
	Scopes    []string
	UserAgent string
	HTTP      *http.Client
	Clock     BrokerDeviceLoginClock
}

// BrokerDeviceAuthorization is a pending device grant and its public verification instructions.
type BrokerDeviceAuthorization struct {
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresAt               time.Time
	deviceCode              string
	interval                time.Duration
	key                     *ecdsa.PrivateKey
	opts                    BrokerDeviceLoginOptions
}

// BrokerDeviceLoginResult identifies an approved login without its key or tokens.
type BrokerDeviceLoginResult struct {
	CredentialID string
	ExpiresAt    time.Time
	Scopes       []string
	Replaced     string
	LockWarning  string
}

// StartBrokerDeviceLogin requests the code a person uses to approve the login.
func StartBrokerDeviceLogin(ctx context.Context, opts BrokerDeviceLoginOptions) (*BrokerDeviceAuthorization, error) {
	if err := validateBrokerDeviceLogin(&opts); err != nil {
		return nil, err
	}
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	details := []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: brokerDeviceHost(opts.Host), Actions: opts.Scopes}}
	request, err := record.Sign(key, opts.Broker.Raw(), details, opts.Reason, opts.Person, nil, opts.Clock.Now())
	if err != nil {
		return nil, err
	}
	scope := oauthwire.Scope
	if opts.Scopes != nil {
		scope = oauthwire.ScopeDispatch
	}
	form := url.Values{
		"scope": {scope}, "client_id": {oauthwire.ClientID}, "request": {request}, "dpop_jkt": {thumbprint},
	}
	attempt, cancel := context.WithTimeout(ctx, deviceLoginAttemptLimit/2)
	defer cancel()
	reply, err := brokerDeviceForm(attempt, redirects.Refused(opts.HTTP), opts.Broker.Raw()+"/v1/oauth/device_authorization", opts.UserAgent, form)
	if err != nil {
		return nil, err
	}
	if reply.status != http.StatusOK {
		if scope == oauthwire.ScopeDispatch && deviceLoginString(reply.fields["error"]) == "invalid_scope" {
			return nil, errors.New("this broker does not offer a scoped Dispatch sign-in")
		}
		return nil, reply.failure("request a login code")
	}
	return decodeBrokerDeviceAuthorization(opts, key, reply.fields)
}

// DeviceLoginUsageError reports an input that prevented device authorization.
type DeviceLoginUsageError struct{ Message string }

func (e *DeviceLoginUsageError) Error() string { return e.Message }

func validateBrokerDeviceLogin(opts *BrokerDeviceLoginOptions) error {
	opts.Person = strings.TrimSpace(opts.Person)
	if !strings.Contains(opts.Person, "@") || strings.ContainsFunc(opts.Person, unicode.IsControl) {
		return &DeviceLoginUsageError{Message: "Name the approver with --person or AGENT_SECRETS_PERSON."}
	}
	if utf8.RuneCountInString(opts.Reason) > record.MaxReasonRunes || strings.ContainsFunc(opts.Reason, record.ReasonRefuses) {
		return &DeviceLoginUsageError{Message: fmt.Sprintf("--reason needs at most %d printable characters.", record.MaxReasonRunes)}
	}
	for _, scope := range opts.Scopes {
		if !oauthwire.Consentable(scope) {
			return &DeviceLoginUsageError{Message: "--scope accepts none or a comma-separated list of " + strings.Join(oauthwire.ConsentableScopes, ", ") + "."}
		}
	}
	opts.Scopes = slices.Clone(opts.Scopes)
	slices.Sort(opts.Scopes)
	opts.Scopes = slices.Compact(opts.Scopes)
	broker, err := deviceLoginBroker(opts.Broker)
	if err != nil {
		return &DeviceLoginUsageError{Message: err.Error()}
	}
	opts.Broker = broker
	if err := deviceLoginPlace(opts.Path); err != nil {
		return &DeviceLoginUsageError{Message: err.Error()}
	}
	if opts.HTTP == nil {
		opts.HTTP = HTTPClient()
	}
	if opts.Clock == nil {
		opts.Clock = clock.Real()
	}
	return nil
}

func decodeBrokerDeviceAuthorization(opts BrokerDeviceLoginOptions, key *ecdsa.PrivateKey, fields map[string]json.RawMessage) (*BrokerDeviceAuthorization, error) {
	var lifetime, poll float64
	lifetimeErr := json.Unmarshal(fields["expires_in"], &lifetime)
	if raw := fields["interval"]; raw != nil {
		if err := json.Unmarshal(raw, &poll); err != nil {
			return nil, errors.New("the broker returned an invalid device poll interval")
		}
	}
	if poll == 0 {
		poll = defaultDeviceInterval
	}
	lifetime, poll = min(lifetime, float64(MostDeviceInterval)), min(max(poll, LeastDeviceInterval), float64(MostDeviceInterval))
	if lifetimeErr != nil || lifetime <= poll {
		return nil, errors.New("the broker's device code cannot last until its first poll")
	}
	deviceCode := deviceLoginString(fields["device_code"])
	userCode := deviceLoginString(fields["user_code"])
	page := deviceLoginString(fields["verification_uri"])
	complete := deviceLoginString(fields["verification_uri_complete"])
	if deviceCode == "" || userCode == "" || strings.ContainsFunc(userCode, record.ReasonRefuses) ||
		!deviceVerificationURL(page) || complete != "" && !deviceVerificationURL(complete) {
		return nil, errors.New("the broker returned an invalid device code or verification address")
	}
	return &BrokerDeviceAuthorization{
		UserCode: userCode, VerificationURI: page, VerificationURIComplete: complete,
		ExpiresAt: opts.Clock.Now().Add(time.Duration(lifetime * float64(time.Second))), opts: opts,
		deviceCode: deviceCode, interval: time.Duration(poll * float64(time.Second)), key: key,
	}, nil
}

func deviceVerificationURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		!strings.ContainsFunc(raw, record.ReasonRefuses)
}

func brokerDeviceHost(raw string) string {
	host := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, strings.ToLower(strings.TrimSpace(raw)))
	var labels []string
	for label := range strings.SplitSeq(host, ".") {
		label = strings.TrimLeft(label, "-")
		label = strings.TrimRight(label[:min(len(label), 63)], "-")
		if label != "" {
			labels = append(labels, label)
		}
	}
	host = strings.Join(labels, ".")
	host = strings.TrimRight(host[:min(len(host), 253)], ".-")
	if host == "" {
		return "device"
	}
	return host
}

// Finish waits for approval and saves the login under the device-login lock.
func (d *BrokerDeviceAuthorization) Finish(ctx context.Context) (BrokerDeviceLoginResult, error) {
	login, err := d.poll(ctx)
	if err != nil {
		return BrokerDeviceLoginResult{}, err
	}
	return d.keep(ctx, login)
}

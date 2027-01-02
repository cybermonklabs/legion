package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	// IdentityDeviceLogin names the identity from a machine's device-login file.
	IdentityDeviceLogin = "device-login"
	// DeviceLoginFileVar overrides the device-login file path.
	DeviceLoginFileVar = "AGENT_SECRETS_DEVICE_LOGIN_FILE"
)

// ErrDeviceLoginEnded means the broker no longer honours the device login, so no later trade of it succeeds.
var ErrDeviceLoginEnded = errors.New("the device login has ended")

// ErrDeviceLoginReplaced means the device-login file holds another login than the one this process traded.
var ErrDeviceLoginReplaced = errors.New("the device-login file holds another login")

var deviceLoginUnsupported error

type deviceLoginOver struct {
	text string
	kind error
}

func (e *deviceLoginOver) Error() string { return e.text }

func (e *deviceLoginOver) Unwrap() error { return e.kind }

// DeviceLoginIdentity is this machine's device login, kept in the file DeviceLoginFile names.
type DeviceLoginIdentity struct {
	path    string
	broker  cipheraddr.Address
	http    *http.Client
	attempt time.Duration

	mu      ctxlock.Mutex
	binding deviceLoginBinding

	refreshBeforeTrade bool
}

type deviceLoginBinding struct {
	key                              *ecdsa.PrivateKey
	thumbprint, broker, credentialID string
	scopes                           []string
}

// NewDeviceLoginIdentity checks brokerURL and reads nothing. Its trades take the default
// attempt budget, 30 s; the device login of MachineIdentity(getenv) takes
// AGENT_SECRETS_TRADE_ATTEMPT_MS from getenv.
func NewDeviceLoginIdentity(path string, brokerURL cipheraddr.Address, client *http.Client) (*DeviceLoginIdentity, error) {
	broker, err := deviceLoginBroker(brokerURL)
	if err != nil {
		return nil, err
	}
	if client == nil {
		client = HTTPClient()
	}
	return &DeviceLoginIdentity{path: path, broker: broker, http: client, attempt: deviceLoginAttemptLimit}, nil
}

type brokerAddressError string

func (e brokerAddressError) Error() string { return string(e) }

func deviceLoginBroker(address cipheraddr.Address) (cipheraddr.Address, error) {
	raw := strings.TrimRight(strings.TrimSpace(address.Raw()), "/")
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		return cipheraddr.Address{}, brokerAddressError(BrokerURLVar + " is not an http or https URL")
	}
	if parsed.Scheme == "http" && !loopbackHost(strings.ToLower(parsed.Hostname())) {
		return cipheraddr.Address{}, brokerAddressError(BrokerURLVar + " is an http URL of a host off this machine's loopback: a device login sends its refresh token and access tokens to the broker, so it takes https, or http to 127.0.0.1, ::1 or localhost")
	}
	return cipheraddr.New(raw), nil
}

// DeviceLoginSessionName is the session a device login's trade names when its caller names none.
func DeviceLoginSessionName(thumbprint string) string {
	return "device-login-" + thumbprint[:min(len(thumbprint), 12)]
}

// Describe names the identity without quoting the login file's contents or location.
func (d *DeviceLoginIdentity) Describe() string {
	return "this machine's device login (" + deviceLoginFileNamed + ")"
}

// Token returns the device login's live subject token and its exchange type.
func (d *DeviceLoginIdentity) Token(ctx context.Context) (string, string, error) {
	var token, kind string
	err := d.Spend(ctx, 0, func(subject, subjectType string) error {
		token, kind = subject, subjectType
		return nil
	})
	if err != nil {
		return "", "", err
	}
	return token, kind, nil
}

// Key is the login's DPoP key, kept after the first successful read.
func (d *DeviceLoginIdentity) Key() (*ecdsa.PrivateKey, error) {
	binding, err := d.loaded(context.Background())
	return binding.key, err
}

// Thumbprint is the JWK thumbprint of Key.
func (d *DeviceLoginIdentity) Thumbprint() (string, error) {
	binding, err := d.loaded(context.Background())
	return binding.thumbprint, err
}

func (d *DeviceLoginIdentity) loaded(ctx context.Context) (deviceLoginBinding, error) {
	if deviceLoginUnsupported != nil {
		return deviceLoginBinding{}, deviceLoginUnsupported
	}
	if err := d.mu.LockContext(ctx); err != nil {
		return deviceLoginBinding{}, err
	}
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return deviceLoginBinding{}, err
	}
	if d.binding.key == nil {
		login, err := readDeviceLogin(d.path)
		if err != nil {
			return deviceLoginBinding{}, err
		}
		thumbprint, err := proof.Thumbprint(&login.key.PublicKey)
		if err != nil {
			return deviceLoginBinding{}, errors.New("could not compute the device login key's thumbprint")
		}
		d.binding = deviceLoginBinding{
			key: login.key, thumbprint: thumbprint, broker: strings.TrimRight(login.broker, "/"),
			credentialID: login.credentialID, scopes: login.dispatchScopes,
		}
	}
	if err := ctx.Err(); err != nil {
		return deviceLoginBinding{}, err
	}
	return d.binding, nil
}

func checkDeviceLoginBroker(fileBroker, broker string, scopes []string) error {
	if strings.TrimRight(fileBroker, "/") == broker {
		return nil
	}
	return fmt.Errorf("%s was made at another secrets broker than %s names; log in at this one again with: %s",
		deviceLoginFileNamed, BrokerURLVar, deviceLoginCommandFor(scopes))
}

func leastAccessLifeMs(attempt, leastLife time.Duration, lifeSeconds float64) time.Duration {
	margin := 2 * attempt
	if leastLife == 0 || lifeSeconds == 0 {
		return margin
	}
	half := lifeSeconds * float64(time.Second) / 2
	if half < float64(leastLife) {
		leastLife = time.Duration(half)
	}
	return max(margin, leastLife)
}

// Spend trades the device login's access token while it holds the file's lock.
func (d *DeviceLoginIdentity) Spend(ctx context.Context, leastLife time.Duration, trade func(subject, subjectType string) error) error {
	binding, err := d.loaded(ctx)
	if err != nil {
		return err
	}
	stale := deviceLoginLockStale
	waits, stop := lockWaitContext(ctx)
	defer stop()
	return withDeviceLoginLock(waits, d.path, stale, func(held func() (bool, error)) error {
		login, err := readDeviceLogin(d.path)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := checkDeviceLoginBroker(login.broker, d.broker.Raw(), login.dispatchScopes); err != nil {
			return err
		}
		current, err := proof.Thumbprint(&login.key.PublicKey)
		if err != nil {
			return errors.New("could not compute the device login key's thumbprint")
		}
		if current != binding.thumbprint || login.credentialID != binding.credentialID {
			return &deviceLoginOver{kind: ErrDeviceLoginReplaced, text: fmt.Sprintf("%s holds another login than the one this process started with, since %s ran again; start a new session to trade the new one: the secrets broker keeps a session's name for the principal that wrote under it, and each Dispatch sign-in is a principal of its own, as is each person's machine login, so this session started again is refused, except where a machine login replaced the same person's machine login, which this process cannot tell, since the login file names no person", deviceLoginFileNamed, deviceLoginCommand)}
		}
		original := login
		least := leastAccessLifeMs(d.attempt, leastLife, login.accessLifeSeconds)
		refreshed := d.refreshBeforeTrade || login.accessToken == "" || login.accessExpiresAt.Sub(time.Now().Truncate(time.Millisecond)) < least
		if refreshed {
			login, err = d.refreshDeviceLogin(ctx, login, held)
			if err != nil {
				return err
			}
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			err := trade(login.accessToken, oauthwire.SubjectTokenTypeAccessToken)
			if !subjectNotHonoured(err) {
				return deviceLoginTradeError(err, original, login)
			}
			if owned, err := held(); err != nil {
				return err
			} else if !owned {
				return deviceLoginLockLost(stale)
			}
			if refreshed {
				return deviceLoginTradeError(err, original, login)
			}
			login, err = d.refreshDeviceLogin(ctx, login, held)
			if err != nil {
				return err
			}
			refreshed = true
		}
	})
}

func subjectNotHonoured(err error) bool {
	var refused *RefusedError
	return errors.As(err, &refused) && refused.subjectNotHonoured
}

func deviceLoginTradeError(err error, original, current deviceLoginRecord) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	var refusal *RefusedError
	if errors.As(err, &refusal) {
		text += "\n" + refusal.Description
	}
	key, _ := x509.MarshalPKCS8PrivateKey(current.key)
	for _, value := range []string{original.refreshToken, original.accessToken, current.refreshToken, current.accessToken, base64.StdEncoding.EncodeToString(key)} {
		if value != "" && strings.Contains(text, value) {
			if refusal != nil {
				return newRefusedError("this machine's device login", refusal.Status, refusal.Code, refusalDescriptionWithheld)
			}
			return errors.New("the device login trade failed: " + refusalDescriptionWithheld)
		}
	}
	return err
}

func deviceLoginCommandFor(scopes []string) string {
	if scopes == nil {
		return deviceLoginCommand
	}
	words := strings.Join(scopes, ",")
	if words == "" {
		words = "none"
	}
	return deviceLoginCommand + " --scope " + words
}

func (d *DeviceLoginIdentity) refreshDeviceLogin(ctx context.Context, login deviceLoginRecord, held func() (bool, error)) (deviceLoginRecord, error) {
	base := d.http.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client := redirects.Refused(&http.Client{Transport: NewDPoPTransport(login.key, base), Timeout: d.http.Timeout})
	endpoint := d.broker.Raw() + TokenPath
	shown := d.broker.Call(endpoint)
	form := url.Values{"grant_type": {"refresh_token"}, "client_id": {oauthwire.ClientID}, "refresh_token": {login.refreshToken}}
	for sent := 0; ; sent++ {
		if err := ctx.Err(); err != nil {
			return deviceLoginRecord{}, err
		}
		if ok, err := held(); err != nil {
			return deviceLoginRecord{}, err
		} else if !ok {
			return deviceLoginRecord{}, deviceLoginLockLost(deviceLoginLockStale)
		}
		attempt, cancel := context.WithTimeout(ctx, d.attempt/2)
		request, err := http.NewRequestWithContext(attempt, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
		if err != nil {
			cancel()
			return deviceLoginRecord{}, errors.New("refresh " + d.Describe() + " at " + shown + ": could not make the token request")
		}
		if request.URL.Scheme == "http" {
			request.URL.Host = strings.ToLower(request.URL.Host)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response, err := client.Do(request)
		if err != nil {
			cancel()
			if failure := ctx.Err(); failure != nil {
				return deviceLoginRecord{}, failure
			}
			if sent == 0 {
				continue
			}
			return deviceLoginRecord{}, fmt.Errorf("refresh %s at %s: %s", d.Describe(), shown, redact.Class(err))
		}
		answer, err := d.readDeviceLoginRefresh(response, login, shown)
		cancel()
		if err != nil {
			return deviceLoginRecord{}, err
		}
		if err := saveDeviceLogin(d.path, answer, held); err != nil {
			return deviceLoginRecord{}, err
		}
		return answer, nil
	}
}

func (d *DeviceLoginIdentity) readDeviceLoginRefresh(response *http.Response, login deviceLoginRecord, shown string) (deviceLoginRecord, error) {
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, redact.AnswerLimit+1))
	failed := fmt.Sprintf("refresh %s at %s: HTTP %d", d.Describe(), shown, response.StatusCode)
	if err != nil || len(body) > redact.AnswerLimit {
		return deviceLoginRecord{}, errors.New(failed + ": could not read the token answer")
	}
	var fields map[string]json.RawMessage
	decoded := json.Unmarshal(body, &fields)
	if response.StatusCode != http.StatusOK {
		code := deviceLoginString(fields["error"])
		if code == "invalid_grant" && (response.StatusCode == http.StatusBadRequest || response.StatusCode == http.StatusUnauthorized) {
			return deviceLoginRecord{}, &deviceLoginOver{kind: ErrDeviceLoginEnded, text: fmt.Sprintf("the secrets broker no longer honours %s: it was revoked or ran out; run: %s", d.Describe(), deviceLoginCommandFor(login.dispatchScopes))}
		}
		if response.StatusCode/100 == 4 && code != "" {
			return deviceLoginRecord{}, deviceLoginTradeError(
				newRefusedError(d.Describe(), response.StatusCode, code, deviceLoginString(fields["error_description"])), login, login)
		}
		return deviceLoginRecord{}, errors.New(failed)
	}
	if decoded != nil || fields == nil {
		return deviceLoginRecord{}, errors.New(failed + ": the answer is not a JSON token")
	}
	next, err := decodeDeviceLoginToken(fields, login, shown, time.Now())
	if err != nil {
		return deviceLoginRecord{}, err
	}
	var scopes []string
	scope := deviceLoginString(fields["scope"])
	if login.dispatchScopes != nil {
		var ok bool
		scopes, ok = deviceLoginScopes(fields["dispatch_scopes"], login.dispatchScopes)
		if scope != oauthwire.ScopeDispatch || !ok || len(scopes) != len(login.dispatchScopes) {
			words := strings.Join(login.dispatchScopes, ", ")
			if words == "" {
				words = "none"
			}
			return deviceLoginRecord{}, fmt.Errorf("the secrets broker at %s answered the refresh of a Dispatch sign-in without the scope dispatch and the scopes its person approved (%s). The sign-in stays live; revoke it in Dispatch's Machine logins page, then log in again with: %s", shown, words, deviceLoginCommandFor(login.dispatchScopes))
		}
	} else if scope == oauthwire.ScopeDispatch {
		var ok bool
		scopes, ok = deviceLoginScopes(fields["dispatch_scopes"], oauthwire.ConsentableScopes)
		if !ok {
			return deviceLoginRecord{}, fmt.Errorf("the secrets broker at %s answered the refresh under the scope dispatch, so this is a Dispatch sign-in, with dispatch_scopes that are not distinct scopes a sign-in may hold, and %s names none its person approved. The sign-in stays live; revoke it in Dispatch's Machine logins page, then log in again with: %s --scope <the scopes to approve>", shown, deviceLoginFileNamed, deviceLoginCommand)
		}
	}
	next.dispatchScopes = scopes
	return next, nil
}

func decodeDeviceLoginToken(fields map[string]json.RawMessage, previous deviceLoginRecord, shown string, now time.Time) (deviceLoginRecord, error) {
	credential := deviceLoginString(fields[oauthwire.ExtraCredentialID])
	expires, dateErr := parseDeviceLoginDate(deviceLoginString(fields[oauthwire.ExtraCredentialExpiresAt]))
	refresh := deviceLoginString(fields["refresh_token"])
	access := deviceLoginString(fields["access_token"])
	var expiry json.Number
	_ = json.Unmarshal(fields["expires_in"], &expiry)
	seconds, expiryErr := expiry.Float64()
	seconds = min(seconds, 3600)
	if credential == "" || dateErr != nil || refresh == "" || access == "" || expiryErr != nil || !(seconds > 0) || !strings.EqualFold(deviceLoginString(fields["token_type"]), "DPoP") {
		return deviceLoginRecord{}, fmt.Errorf("the secrets broker at %s answered the device login without a credential_id, an RFC 3339 credential_expires_at, a refresh_token, a positive expires_in or a DPoP-bound token", shown)
	}
	if strings.ContainsFunc(credential, func(r rune) bool { return unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) }) {
		return deviceLoginRecord{}, fmt.Errorf("the secrets broker at %s answered a credential_id holding a control or format character, which this machine does not print", shown)
	}
	return deviceLoginRecord{
		key:               previous.key,
		credentialID:      credential,
		refreshToken:      refresh,
		expiresAt:         expires,
		broker:            previous.broker,
		accessToken:       access,
		accessExpiresAt:   now.Truncate(time.Millisecond).Add(time.Duration(seconds*1000) * time.Millisecond),
		accessLifeSeconds: seconds,
	}, nil
}

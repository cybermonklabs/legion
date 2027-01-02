package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/serverwait"
)

func (d *BrokerDeviceAuthorization) poll(ctx context.Context) (deviceLoginRecord, error) {
	client := redirects.Refused(d.opts.HTTP)
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = NewDPoPTransport(d.key, base)
	form := url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"client_id":   {oauthwire.ClientID},
		"device_code": {d.deviceCode},
	}
	interval := d.interval
	wait := interval
	for {
		left := d.ExpiresAt.Sub(d.opts.Clock.Now())
		if left <= wait {
			return deviceLoginRecord{}, errors.New("the device code expires before the broker can be polled again")
		}
		select {
		case <-ctx.Done():
			return deviceLoginRecord{}, ctx.Err()
		case <-d.opts.Clock.After(wait):
		}
		now := d.opts.Clock.Now()
		if !now.Before(d.ExpiresAt) {
			return deviceLoginRecord{}, errors.New("the device code expired before it was approved")
		}
		attempt, cancel := context.WithTimeout(ctx, min(deviceLoginAttemptLimit/2, d.ExpiresAt.Sub(now)))
		answer, err := brokerDeviceForm(attempt, client, d.opts.Broker.Raw()+TokenPath, d.opts.UserAgent, form)
		cancel()
		if ctx.Err() != nil {
			return deviceLoginRecord{}, ctx.Err()
		}
		if err == nil && answer.status == http.StatusOK {
			return d.approved(answer.fields)
		}
		switch code := deviceLoginString(answer.fields["error"]); {
		case code == "access_denied":
			return deviceLoginRecord{}, errors.New("the device login was denied")
		case code == "expired_token" || code == "invalid_grant":
			return deviceLoginRecord{}, errors.New("the device code expired before it was approved")
		case answer.status == 0 || answer.status == http.StatusTooManyRequests ||
			answer.status == http.StatusRequestTimeout || answer.status/100 == 5:
			interval += 5 * time.Second
			asked, _ := serverwait.Read(answer.header, d.opts.Clock.Now())
			wait = max(interval, asked)
		case code == "slow_down":
			interval += 5 * time.Second
			wait = interval
		case code == "authorization_pending":
			wait = interval
		case err != nil:
			return deviceLoginRecord{}, err
		default:
			return deviceLoginRecord{}, answer.failure("poll the device code")
		}
	}
}

func (d *BrokerDeviceAuthorization) approved(fields map[string]json.RawMessage) (deviceLoginRecord, error) {
	shown := d.opts.Broker.Call(d.opts.Broker.Raw() + TokenPath)
	login, err := decodeDeviceLoginToken(fields, deviceLoginRecord{key: d.key, broker: d.opts.Broker.Raw()}, shown, d.opts.Clock.Now())
	if err != nil {
		return deviceLoginRecord{}, err
	}
	scope := deviceLoginString(fields["scope"])
	if d.opts.Scopes != nil {
		approved, ok := deviceLoginScopes(fields[oauthwire.ExtraDispatchScopes], d.opts.Scopes)
		if scope != oauthwire.ScopeDispatch || !ok {
			return deviceLoginRecord{}, fmt.Errorf("the broker approved a device credential %s but did not answer with a valid subset of the requested Dispatch scopes; revoke it in Machine logins", login.credentialID)
		}
		login.dispatchScopes = approved
	} else if scope != oauthwire.Scope && scope != "" {
		return deviceLoginRecord{}, fmt.Errorf("the broker approved a device credential %s under a different scope from the machine login; revoke it in Machine logins", login.credentialID)
	}
	return login, nil
}

func (d *BrokerDeviceAuthorization) keep(ctx context.Context, login deviceLoginRecord) (BrokerDeviceLoginResult, error) {
	result := BrokerDeviceLoginResult{CredentialID: login.credentialID, ExpiresAt: login.expiresAt, Scopes: login.dispatchScopes}
	var saved bool
	keepCtx, cancel := context.WithTimeout(ctx, deviceLoginAttemptLimit)
	defer cancel()
	err := withDeviceLoginLock(keepCtx, d.opts.Path, deviceLoginLockStale, func(held func() (bool, error)) error {
		if old, err := readDeviceLogin(d.opts.Path); err == nil {
			result.Replaced = old.credentialID
		}
		err := saveDeviceLogin(d.opts.Path, login, held)
		saved = err == nil
		return err
	})
	if err != nil {
		if !saved {
			return BrokerDeviceLoginResult{}, fmt.Errorf("the broker approved credential %s, but it could not be saved: %w. Revoke it in Machine logins", login.credentialID, err)
		}
		result.LockWarning = fmt.Sprintf("The login was saved, but the device-login lock could not be released: %v", err)
	}
	return result, nil
}

type brokerDeviceReply struct {
	status int
	header http.Header
	fields map[string]json.RawMessage
}

func (r brokerDeviceReply) failure(action string) error {
	code := deviceLoginString(r.fields["error"])
	if redact.RegisteredCode(code) {
		return fmt.Errorf("could not %s: broker HTTP %d %s", action, r.status, code)
	}
	return fmt.Errorf("could not %s: broker HTTP %d", action, r.status)
}

func brokerDeviceForm(ctx context.Context, client *http.Client, endpoint, userAgent string, form url.Values) (brokerDeviceReply, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return brokerDeviceReply{}, errors.New("could not build the broker device login request")
	}
	if request.URL.Scheme == "http" {
		request.URL.Host = strings.ToLower(request.URL.Host)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if userAgent != "" {
		request.Header.Set("User-Agent", userAgent)
	}
	response, err := client.Do(request)
	if err != nil {
		return brokerDeviceReply{}, fmt.Errorf("the broker device login request failed: %s", redact.Class(err))
	}
	defer response.Body.Close()
	answer := brokerDeviceReply{status: response.StatusCode, header: response.Header}
	body, err := io.ReadAll(io.LimitReader(response.Body, redact.AnswerLimit+1))
	if err != nil || len(body) > redact.AnswerLimit {
		return answer, errors.New("could not read the broker's device login answer within its size limit")
	}
	if err := json.Unmarshal(body, &answer.fields); (err != nil || answer.fields == nil) && response.StatusCode == http.StatusOK {
		return answer, errors.New("the broker's device login answer is not a JSON object")
	}
	return answer, nil
}

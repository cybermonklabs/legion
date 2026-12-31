package dispatchread

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

var ErrBrokerRefused = errors.New("dispatchread: the broker's own account token was refused or could not be read")

var ErrNoAnswer = errors.New("dispatchread: dispatch gave no whole answer")

type Reader struct {
	program string
	base    string
	account ciphertoken.Account
	http    *http.Client
	clock   clock.Timeouts
	timeout time.Duration
	limit   int
}

func New(program, baseURL string, account ciphertoken.Account, httpClient *http.Client, timeout time.Duration, limit int) Reader {
	return NewOn(nil, program, baseURL, account, httpClient, timeout, limit)
}

func NewOn(clk clock.Timeouts, program, baseURL string, account ciphertoken.Account, httpClient *http.Client, timeout time.Duration, limit int) Reader {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return Reader{program: program, base: strings.TrimRight(baseURL, "/"), account: account, http: httpClient, clock: clk, timeout: timeout, limit: limit}
}

func (r Reader) timeouts() clock.Timeouts {
	if r.clock == nil {
		return clock.Real()
	}
	return r.clock
}

type Answer struct {
	Status int
	Body   []byte
}

func (r Reader) Get(ctx context.Context, commit, path string, query url.Values) (Answer, error) {
	target := r.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return r.request(ctx, commit, http.MethodGet, target, path, nil)
}

// Post sends JSON with the same configured account and bounded answer rules as Get. It follows no
// redirect, which would send the body and the account's token to another address: a redirect is the answer.
func (r Reader) Post(ctx context.Context, commit, path string, body []byte) (Answer, error) {
	direct := *r.http
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	r.http = &direct
	return r.request(ctx, commit, http.MethodPost, r.base+path, path, body)
}

func (r Reader) request(ctx context.Context, commit, method, target, path string, payload []byte) (Answer, error) {
	bearer, err := r.account.Read()
	if err != nil {
		return Answer{}, fmt.Errorf("%w: %w", ErrBrokerRefused, err)
	}
	ctx, cancel := r.timeouts().WithTimeout(ctx, r.timeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
	if err != nil {
		return Answer{}, fmt.Errorf("dispatchread: build the request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/json")
	}
	if commit == "" {
		commit = "(devel)"
	}
	request.Header.Set("User-Agent", r.program+"/"+commit)
	response, err := r.http.Do(request)
	if err != nil {
		var sent *url.Error
		if errors.As(err, &sent) {
			err = sent.Err
		}
		if transportAnswers(err) {
			return Answer{}, fmt.Errorf("dispatchread: ask dispatch %s: %w", path, err)
		}
		return Answer{}, fmt.Errorf("%w to %s: %w", ErrNoAnswer, path, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		code, _ := io.ReadAll(io.LimitReader(response.Body, int64(r.limit)))
		return Answer{}, fmt.Errorf("%w: dispatch answered %s %d with the code %q", ErrBrokerRefused, path, response.StatusCode, RefusalCode(code))
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, int64(r.limit)+1))
	if err != nil {
		return Answer{}, fmt.Errorf("%w to %s: read its body: %w", ErrNoAnswer, path, err)
	}
	if len(body) > r.limit {
		return Answer{}, fmt.Errorf("dispatchread: dispatch's answer to %s is over %d bytes", path, r.limit)
	}
	return Answer{Status: response.StatusCode, Body: body}, nil
}

func transportAnswers(err error) bool {
	var verify *tls.CertificateVerificationError
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &verify) || errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &invalid) {
		return true
	}
	var name *net.DNSError
	return errors.As(err, &name) && (name.IsNotFound || !name.IsTimeout && !name.IsTemporary)
}

func RefusalCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	return Clip(refusal.Code)
}

const MaxQuoted = 64

func Clip(text string) string {
	if len(text) > MaxQuoted {
		return text[:MaxQuoted]
	}
	return text
}

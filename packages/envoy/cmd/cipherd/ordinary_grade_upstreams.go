package main

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"time"

	"github.com/aws/smithy-go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

const ordinaryGradeProviderTimeout = 8 * time.Second

// errOrdinaryGradeRepositoryUnreadable is unknown evidence to a forward or a roster, and a refusal
// to an admission: GitHub reports that the installation cannot read the repository ID.
var errOrdinaryGradeRepositoryUnreadable = fmt.Errorf("%w: %w", ordinarygrade.ErrForwardUnknown, secrets.ErrRepositoryUnreadable)

// repositoryToken mints a read token for one numeric repository and returns the repository's
// full name as GitHub reports it for that ID. Each failure is unknown evidence that names its step
// and cause (ordinarygrade.UnknownEvidence): the class of the secret store's failure
// (ordinaryGradeSecretStoreFailure), the App secret's fault, or the mint's own error, which carries
// GitHub's status, so that the lines of an admission's 503 and of a roster tell a refusing secret
// store, a refused App key and an unreachable GitHub apart.
func (s ordinaryGradeSources) repositoryToken(ctx context.Context, installation, repository int64) (string, string, error) {
	if installation != s.settings.GitHubInstallationID || repository <= 0 {
		return "", "", ordinarygrade.ErrForwardDenied
	}
	ctx, cancel := context.WithTimeout(ctx, ordinaryGradeProviderTimeout)
	defer cancel()
	name := s.settings.GitHubAppSecret
	slug, err := policy.NameToSlug(name)
	if err != nil {
		return "", "", ordinarygrade.UnknownEvidence("name the App secret", err)
	}
	// The store keys an agent secret by its slug, as the policy and the unservable-secrets gauge do.
	// The secret must have the one shape the gauge leaves out (policy.BrokerCredentialFault): no
	// owner or tier tag, a GitHub App type, a source and a current value.
	secret, err := s.secretStore.Describe(ctx, s.secretPrefix+slug, secretstore.ReadOptions{})
	if err != nil {
		return "", "", ordinarygrade.UnknownEvidence("describe the App secret", ordinaryGradeSecretStoreFailure(ctx, err))
	}
	if fault := policy.BrokerCredentialFault(secret); fault != "" {
		return "", "", ordinarygrade.UnknownEvidence("the App secret cannot be used: "+fault, nil)
	}
	if secret.OnKey == nil {
		return "", "", ordinarygrade.UnknownEvidence("the App secret cannot be used: its store cannot tell its key", nil)
	}
	kind := secret.Tags[policy.TagType]
	onKey, err := secret.OnKey(ctx)
	if err != nil {
		return "", "", ordinarygrade.UnknownEvidence("read the App secret's key", ordinaryGradeSecretStoreFailure(ctx, err))
	}
	if !onKey {
		return "", "", ordinarygrade.UnknownEvidence("the App secret cannot be used: it is off the agent-secrets key", nil)
	}
	value, err := s.secretStore.Read(ctx, secret.Source, secretstore.ReadOptions{})
	if err != nil {
		return "", "", ordinarygrade.UnknownEvidence("read the App secret", ordinaryGradeSecretStoreFailure(ctx, err))
	}
	value, _ = policy.TrimLineEnding(value)
	token, fullName, err := s.app.MintRepositoryRead(ctx, name, kind, value, s.settings.GitHubOwner, installation, repository)
	if errors.Is(err, secrets.ErrRepositoryUnreadable) {
		return "", "", errOrdinaryGradeRepositoryUnreadable
	}
	if err != nil {
		return "", "", ordinarygrade.UnknownEvidence(fmt.Sprintf("mint a read token for repository %d", repository), ordinarygrade.WithoutURL(err))
	}
	return token, fullName, nil
}

// ordinaryGradeStoreCode is the shape of an error code the secret store's service names, such as
// AWS's AccessDeniedException.
var ordinaryGradeStoreCode = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)

// ordinaryGradeSecretStoreFailure is the class of a secret store's failure, never its text: the
// AWS store passes AWS's answer on as AWS sends it, and that message can quote a request, a signed
// query or a token, which the line of an admission's 503 or of a roster must not carry. The class
// still tells the outages apart: a secret the store does not hold, the service's refusal with its
// error code and HTTP status, the Google store's answer by its gRPC code (its StoreCode), the class
// of a transport failure (secrets.TransportFailure), or another failure, whose message is not
// printed.
func ordinaryGradeSecretStoreFailure(ctx context.Context, err error) error {
	var refusal smithy.APIError
	var answered interface{ HTTPStatusCode() int }
	var coded interface{ StoreCode() string }
	var network net.Error
	switch {
	case errors.Is(err, secretstore.ErrNotFound):
		return errors.New("the store holds no such secret")
	case errors.As(err, &refusal):
		class := "the store refused it"
		if code := refusal.ErrorCode(); ordinaryGradeStoreCode.MatchString(code) {
			class += ": " + code
		}
		if errors.As(err, &answered) {
			class += fmt.Sprintf(" (HTTP %d)", answered.HTTPStatusCode())
		}
		return errors.New(class)
	case ctx.Err() != nil, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.As(err, &network):
		return errors.New("the store " + secrets.TransportFailure(ctx, err))
	case errors.As(err, &coded):
		return errors.New("the store answered " + coded.StoreCode())
	}
	return errors.New("the store failed; its message is not printed")
}

func (s ordinaryGradeSources) readRate(ctx context.Context, installation, repository int64) (store.OrdinaryGradeRateReading, error) {
	token, _, err := s.repositoryToken(ctx, installation, repository)
	if err != nil {
		return store.OrdinaryGradeRateReading{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, ordinaryGradeProviderTimeout)
	defer cancel()
	started := time.Now()
	answer, err := ordinaryGradeGET(ctx, s.http, "https://api.github.com/rate_limit", token, 64<<10)
	if err != nil {
		return store.OrdinaryGradeRateReading{}, ordinarygrade.UnknownEvidence("read GitHub's rate limit", err)
	}
	var data struct {
		Resources struct {
			Core struct {
				Limit     int   `json:"limit"`
				Remaining *int  `json:"remaining"`
				Reset     int64 `json:"reset"`
			} `json:"core"`
		} `json:"resources"`
	}
	if jsonv2.Unmarshal(answer.body, &data) != nil {
		return store.OrdinaryGradeRateReading{}, ordinarygrade.UnknownEvidence("decode GitHub's rate limit", nil)
	}
	core := data.Resources.Core
	dates := answer.header.Values("Date")
	if len(dates) != 1 || core.Limit <= 0 || core.Limit > 15000 || core.Remaining == nil || *core.Remaining < 0 || *core.Remaining > core.Limit {
		return store.OrdinaryGradeRateReading{}, ordinarygrade.UnknownEvidence("GitHub's rate limit is out of its bounds or has no single Date", nil)
	}
	observed, err := time.Parse(http.TimeFormat, dates[0])
	if err != nil || observed.Format(http.TimeFormat) != dates[0] || observed.Before(started.Truncate(time.Second).Add(-5*time.Second)) ||
		observed.After(time.Now()) || core.Reset <= observed.Unix() || core.Reset > observed.Add(time.Hour).Unix() {
		return store.OrdinaryGradeRateReading{}, ordinarygrade.UnknownEvidence("GitHub's rate limit has a Date or reset out of its bounds", nil)
	}
	return store.OrdinaryGradeRateReading{
		InstallationID: installation, Remaining: *core.Remaining, ObservedAt: observed, ResetAt: time.Unix(core.Reset, 0).UTC(),
	}, nil
}

type ordinaryGradeProviderAnswer struct {
	body   []byte
	header http.Header
}

// ordinaryGradeGET reads one GitHub answer of target with bearer. A 404 is errOrdinaryGradeNotFound.
// Any other failure is unknown evidence that names the path it read and its cause: GitHub's
// status, the class of a transport failure (secrets.TransportFailure), never the error itself,
// which can carry a URL, or an answer over maxBytes or empty.
func ordinaryGradeGET(ctx context.Context, client *http.Client, target, bearer string, maxBytes int64) (ordinaryGradeProviderAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return ordinaryGradeProviderAnswer{}, ordinarygrade.UnknownEvidence("make a GitHub read", nil)
	}
	step := "read GitHub's " + req.URL.Path
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	answer, err := client.Do(req)
	if err != nil {
		return ordinaryGradeProviderAnswer{}, ordinarygrade.UnknownEvidence(step, errors.New(secrets.TransportFailure(ctx, err)))
	}
	defer answer.Body.Close()
	if answer.StatusCode == http.StatusNotFound {
		return ordinaryGradeProviderAnswer{}, errOrdinaryGradeNotFound
	}
	if answer.StatusCode != http.StatusOK {
		return ordinaryGradeProviderAnswer{}, ordinarygrade.UnknownEvidence(fmt.Sprintf("%s: GitHub answered %d", step, answer.StatusCode), nil)
	}
	if answer.ContentLength > maxBytes {
		return ordinaryGradeProviderAnswer{}, ordinarygrade.UnknownEvidence(fmt.Sprintf("%s: the answer is over %d bytes", step, maxBytes), nil)
	}
	body, err := io.ReadAll(io.LimitReader(answer.Body, maxBytes+1))
	switch {
	case err != nil:
		return ordinaryGradeProviderAnswer{}, ordinarygrade.UnknownEvidence(step+": read the answer", errors.New(secrets.TransportFailure(ctx, err)))
	case len(body) == 0:
		return ordinaryGradeProviderAnswer{}, ordinarygrade.UnknownEvidence(step+": the answer is empty", nil)
	case int64(len(body)) > maxBytes:
		return ordinaryGradeProviderAnswer{}, ordinarygrade.UnknownEvidence(fmt.Sprintf("%s: the answer is over %d bytes", step, maxBytes), nil)
	}
	return ordinaryGradeProviderAnswer{body: body, header: answer.Header}, nil
}

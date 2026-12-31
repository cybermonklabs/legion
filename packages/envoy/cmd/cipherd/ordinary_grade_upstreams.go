package main

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const ordinaryGradeProviderTimeout = 8 * time.Second

func (s ordinaryGradeSources) installationToken(ctx context.Context, installation, repository int64) (string, error) {
	token, _, err := s.repositoryToken(ctx, installation, repository)
	return token, err
}

// errOrdinaryGradeRepositoryUnreadable is unknown evidence to a forward or a roster, and a refusal
// to an admission: GitHub reports that the installation cannot read the repository ID.
var errOrdinaryGradeRepositoryUnreadable = fmt.Errorf("%w: %w", ordinarygrade.ErrForwardUnknown, secrets.ErrRepositoryUnreadable)

// repositoryToken mints a read token for one numeric repository and returns the repository's
// full name as GitHub reports it for that ID.
func (s ordinaryGradeSources) repositoryToken(ctx context.Context, installation, repository int64) (string, string, error) {
	if installation != s.settings.GitHubInstallationID || repository <= 0 {
		return "", "", ordinarygrade.ErrForwardDenied
	}
	ctx, cancel := context.WithTimeout(ctx, ordinaryGradeProviderTimeout)
	defer cancel()
	name := s.settings.GitHubAppSecret
	slug, err := policy.NameToSlug(name)
	if err != nil {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	// The store keys an agent secret by its slug, as the policy and the unservable-secrets gauge do.
	secret, err := s.secretStore.Describe(ctx, s.secretPrefix+slug, secretstore.ReadOptions{})
	if err != nil || secret.Source == "" || !secret.HasCurrentValue || secret.Tags[policy.TagOwner] != "" || secret.Tags[policy.TagTier] != "" {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	kind := secret.Tags[policy.TagType]
	if !policy.ActsAsGitHubApp(kind) || secret.OnKey == nil {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	onKey, err := secret.OnKey(ctx)
	if err != nil || !onKey {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	value, err := s.secretStore.Read(ctx, secret.Source, secretstore.ReadOptions{})
	if err != nil {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	value, _ = policy.TrimLineEnding(value)
	token, fullName, err := s.app.MintRepositoryRead(ctx, name, kind, value, s.settings.GitHubOwner, installation, repository)
	if errors.Is(err, secrets.ErrRepositoryUnreadable) {
		return "", "", errOrdinaryGradeRepositoryUnreadable
	}
	if err != nil {
		return "", "", ordinarygrade.ErrForwardUnknown
	}
	return token, fullName, nil
}

func (s ordinaryGradeSources) readRate(ctx context.Context, installation, repository int64) (store.OrdinaryGradeRateReading, error) {
	token, err := s.installationToken(ctx, installation, repository)
	if err != nil {
		return store.OrdinaryGradeRateReading{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, ordinaryGradeProviderTimeout)
	defer cancel()
	started := time.Now()
	answer, err := ordinaryGradeGET(ctx, s.http, "https://api.github.com/rate_limit", token, 64<<10)
	if err != nil {
		return store.OrdinaryGradeRateReading{}, ordinarygrade.ErrForwardUnknown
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
		return store.OrdinaryGradeRateReading{}, ordinarygrade.ErrForwardUnknown
	}
	core := data.Resources.Core
	dates := answer.header.Values("Date")
	if len(dates) != 1 || core.Limit <= 0 || core.Limit > 15000 || core.Remaining == nil || *core.Remaining < 0 || *core.Remaining > core.Limit {
		return store.OrdinaryGradeRateReading{}, ordinarygrade.ErrForwardUnknown
	}
	observed, err := time.Parse(http.TimeFormat, dates[0])
	if err != nil || observed.Format(http.TimeFormat) != dates[0] || observed.Before(started.Truncate(time.Second).Add(-5*time.Second)) ||
		observed.After(time.Now()) || core.Reset <= observed.Unix() || core.Reset > observed.Add(time.Hour).Unix() {
		return store.OrdinaryGradeRateReading{}, ordinarygrade.ErrForwardUnknown
	}
	return store.OrdinaryGradeRateReading{
		InstallationID: installation, Remaining: *core.Remaining, ObservedAt: observed, ResetAt: time.Unix(core.Reset, 0).UTC(),
	}, nil
}

type ordinaryGradeProviderAnswer struct {
	body   []byte
	header http.Header
}

func ordinaryGradeGET(ctx context.Context, client *http.Client, target, bearer string, maxBytes int64) (ordinaryGradeProviderAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return ordinaryGradeProviderAnswer{}, ordinarygrade.ErrForwardUnknown
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	answer, err := client.Do(req)
	if err != nil {
		return ordinaryGradeProviderAnswer{}, ordinarygrade.ErrForwardUnknown
	}
	defer answer.Body.Close()
	if answer.StatusCode == http.StatusNotFound {
		return ordinaryGradeProviderAnswer{}, errOrdinaryGradeNotFound
	}
	if answer.StatusCode != http.StatusOK || answer.ContentLength > maxBytes {
		return ordinaryGradeProviderAnswer{}, ordinarygrade.ErrForwardUnknown
	}
	body, err := io.ReadAll(io.LimitReader(answer.Body, maxBytes+1))
	if err != nil || len(body) == 0 || int64(len(body)) > maxBytes {
		return ordinaryGradeProviderAnswer{}, ordinarygrade.ErrForwardUnknown
	}
	return ordinaryGradeProviderAnswer{body: body, header: answer.Header}, nil
}

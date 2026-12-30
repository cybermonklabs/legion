package main

import (
	"context"
	jsonv2 "encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/ordinarygrade"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

const ordinaryGradeProviderTimeout = 8 * time.Second

var ordinaryGradeObjectKey = regexp.MustCompile(`^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)+\.json$`)

type ordinaryGradeStorage struct {
	adc  oauth2.TokenSource
	http *http.Client
}

func (s ordinaryGradeStorage) read(ctx context.Context, bucket, key string, clearance bool) (ordinaryGradeObject, error) {
	if len(key) > 2048 || !ordinaryGradeObjectKey.MatchString(key) {
		return ordinaryGradeObject{}, ordinarygrade.ErrForwardDenied
	}
	ctx, cancel := context.WithTimeout(ctx, ordinaryGradeProviderTimeout)
	defer cancel()
	token, err := s.adc.Token()
	if err != nil || !token.Valid() {
		return ordinaryGradeObject{}, ordinarygrade.ErrForwardUnknown
	}
	const origin = "https://storage.googleapis.com/storage/v1/b/"
	endpoint := origin + url.PathEscape(bucket) + "/o/" + url.PathEscape(key)
	query := url.Values{"alt": {"media"}}
	var object ordinaryGradeObject
	if clearance {
		metadata, err := ordinaryGradeGET(ctx, s.http, endpoint+"?fields=bucket,name,generation,metageneration,metadata", token.AccessToken, 16<<10)
		if err != nil {
			return ordinaryGradeObject{}, err
		}
		var attrs struct {
			Bucket         string            `json:"bucket"`
			Name           string            `json:"name"`
			Generation     string            `json:"generation"`
			Metageneration string            `json:"metageneration"`
			Metadata       map[string]string `json:"metadata"`
		}
		if jsonv2.Unmarshal(metadata.body, &attrs) != nil || attrs.Bucket != bucket || attrs.Name != key {
			return ordinaryGradeObject{}, ordinarygrade.ErrForwardUnknown
		}
		generation, err := strconv.ParseInt(attrs.Generation, 10, 64)
		metageneration, metaErr := strconv.ParseInt(attrs.Metageneration, 10, 64)
		if err != nil || generation <= 0 || metaErr != nil || metageneration <= 0 || attrs.Metadata["issuer"] == "" {
			return ordinaryGradeObject{}, ordinarygrade.ErrForwardUnknown
		}
		object.generation, object.issuer = generation, attrs.Metadata["issuer"]
		query.Set("ifGenerationMatch", strconv.FormatInt(generation, 10))
		query.Set("ifMetagenerationMatch", strconv.FormatInt(metageneration, 10))
	}
	answer, err := ordinaryGradeGET(ctx, s.http, endpoint+"?"+query.Encode(), token.AccessToken, ordinaryGradeObjectLimit)
	if err != nil {
		return ordinaryGradeObject{}, err
	}
	object.data = answer.body
	return object, nil
}

func (s ordinaryGradeSources) installationToken(ctx context.Context, installation, repository int64) (string, error) {
	if installation != s.settings.GitHubInstallationID || repository <= 0 {
		return "", ordinarygrade.ErrForwardDenied
	}
	ctx, cancel := context.WithTimeout(ctx, ordinaryGradeProviderTimeout)
	defer cancel()
	name := s.settings.GitHubAppSecret
	secret, err := s.secretStore.Describe(ctx, s.secretPrefix+name, secretstore.ReadOptions{})
	if err != nil || secret.Source == "" || !secret.HasCurrentValue || secret.Tags[policy.TagOwner] != "" || secret.Tags[policy.TagTier] != "" {
		return "", ordinarygrade.ErrForwardUnknown
	}
	kind := secret.Tags[policy.TagType]
	if !policy.ActsAsGitHubApp(kind) || secret.OnKey == nil {
		return "", ordinarygrade.ErrForwardUnknown
	}
	onKey, err := secret.OnKey(ctx)
	if err != nil || !onKey {
		return "", ordinarygrade.ErrForwardUnknown
	}
	value, err := s.secretStore.Read(ctx, secret.Source, secretstore.ReadOptions{})
	if err != nil {
		return "", ordinarygrade.ErrForwardUnknown
	}
	value, _ = policy.TrimLineEnding(value)
	token, err := s.app.MintRepositoryRead(ctx, name, kind, value, s.settings.GitHubOwner, installation, repository)
	if err != nil {
		return "", ordinarygrade.ErrForwardUnknown
	}
	return token, nil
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
		return ordinaryGradeProviderAnswer{}, errOrdinaryGradeObjectMissing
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

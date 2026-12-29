package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const journalReadLimit = 4 << 20

type stagingBaseReader func(context.Context, string, string, int64) (string, error)

type stagingJournal struct {
	Stagings []struct {
		ID      string     `json:"id"`
		BaseSHA string     `json:"base_sha"`
		SHA     string     `json:"sha"`
		EndedAt *time.Time `json:"ended_at"`
		Members []struct {
			Head string `json:"head"`
		} `json:"members"`
		Pushes []struct {
			Ref    string     `json:"ref"`
			Run    int64      `json:"run"`
			SentAt *time.Time `json:"sent_at"`
		} `json:"pushes"`
	} `json:"stagings"`
}

func openStagingJournal(origin, tokenFile string) (stagingBaseReader, error) {
	base, err := url.Parse(origin)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil ||
		(base.Path != "" && base.Path != "/") || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("staging journal needs a protected HTTPS origin")
	}
	data, err := os.ReadFile(tokenFile)
	if err != nil || len(data) > 8192 || strings.TrimSpace(string(data)) == "" {
		return nil, errors.New("read the configured staging journal reader credential")
	}
	credential := strings.TrimSpace(string(data))
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return func(ctx context.Context, tested, ref string, run int64) (string, error) {
		stage, day, err := stagingSourceDay(ref)
		if err != nil {
			return "", err
		}
		for _, when := range []time.Time{day, day.AddDate(0, 0, 1)} {
			requestURL := *base
			requestURL.Path = "/api/v2/merge-bot/staging"
			requestURL.RawQuery = url.Values{"repo": {owner + "/" + repo}, "day": {when.Format(time.DateOnly)}}.Encode()
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
			if err != nil {
				return "", err
			}
			request.Header.Set("Accept", "application/json")
			request.Header.Set("Authorization", "Bearer "+credential)
			response, err := client.Do(request)
			if err != nil {
				return "", err
			}
			body, readErr := io.ReadAll(io.LimitReader(response.Body, journalReadLimit+1))
			closeErr := response.Body.Close()
			if response.StatusCode != http.StatusOK {
				return "", fmt.Errorf("read the authorized staging journal: HTTP %d", response.StatusCode)
			}
			if readErr != nil || closeErr != nil || len(body) > journalReadLimit {
				return "", errors.New("staging journal reply was incomplete or exceeded its bound")
			}
			var journal stagingJournal
			if err := json.Unmarshal(body, &journal); err != nil || journal.Stagings == nil {
				return "", errors.New("staging journal returned no staging list")
			}
			if baseSHA, found, err := journal.comparisonBase(stage, tested, ref, run); found || err != nil {
				return baseSHA, err
			}
		}
		return "", errors.New("the merge-bot journal has not bound this exact staging push and run")
	}, nil
}

func stagingSourceDay(ref string) (string, time.Time, error) {
	const prefix = "refs/heads/automation/merge-bot/"
	stage, number, found := strings.Cut(strings.TrimPrefix(ref, prefix), "/")
	if !strings.HasPrefix(ref, prefix) || !found || number == "" || len(stage) != 36 || stage[14] != '7' ||
		stage[8] != '-' || stage[13] != '-' || stage[18] != '-' || stage[23] != '-' {
		return "", time.Time{}, errors.New("staging ref does not name a merge-bot push with a version-7 ID")
	}
	millis, err := strconv.ParseInt(stage[:8]+stage[9:13], 16, 64)
	if err != nil || millis <= 0 {
		return "", time.Time{}, errors.New("staging ID has no creation date")
	}
	return stage, time.UnixMilli(millis).UTC(), nil
}

func (journal stagingJournal) comparisonBase(stage, tested, ref string, run int64) (string, bool, error) {
	var base string
	for _, row := range journal.Stagings {
		if row.ID != stage {
			continue
		}
		if row.EndedAt != nil {
			return "", true, delivery.ErrServiceCIAttemptStale
		}
		if row.SHA != tested || len(row.Members) == 0 || row.BaseSHA == "" || row.BaseSHA == tested {
			return "", true, errors.New("staging record does not name the exact tested group and comparison base")
		}
		for i, push := range row.Pushes {
			if "refs/heads/"+push.Ref != ref || push.Run != run || push.SentAt == nil {
				continue
			}
			if i != len(row.Pushes)-1 {
				return "", true, delivery.ErrServiceCIAttemptStale
			}
			if base != "" {
				return "", true, errors.New("staging journal returned duplicate pushed-run identities")
			}
			base = row.BaseSHA
		}
	}
	return base, base != "", nil
}

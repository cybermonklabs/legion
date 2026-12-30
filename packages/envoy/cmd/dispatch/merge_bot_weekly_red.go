package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/weeklyred/cloudrecords"
)

const mergeBotWeeklyRedSetting = "DISPATCH_MERGE_BOT_WEEKLY_REDS"

type weeklyRedConfig struct {
	receipts, fixes cloudrecords.Location
	credentialsFile string
	maxAge          time.Duration
	enforce         bool
}

func parseWeeklyRedSettings(raw string, repos []string) (map[string]weeklyRedConfig, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var values map[string]struct {
		Receipts        string `json:"receipts"`
		Fixes           string `json:"fixes"`
		CredentialsFile string `json:"credentials_file"`
		MaxAge          string `json:"max_age"`
		Enforce         bool   `json:"enforce"`
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&values) != nil || values == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, errors.New("expected one JSON object of repositories and weekly red settings")
	}
	out := make(map[string]weeklyRedConfig, len(values))
	for repo, settings := range values {
		if !slices.Contains(repos, repo) {
			return nil, fmt.Errorf("weekly red repository %q is absent from DISPATCH_MERGE_WINDOW_REPOS", repo)
		}
		receipts, err := cloudrecords.ParseLocation(settings.Receipts)
		if err != nil {
			return nil, fmt.Errorf("weekly red %s receipts: %w", repo, err)
		}
		var fixes cloudrecords.Location
		if settings.Fixes != "" || settings.Enforce {
			fixes, err = cloudrecords.ParseLocation(settings.Fixes)
			if err != nil {
				return nil, fmt.Errorf("weekly red %s fixes: %w", repo, err)
			}
		}
		maxAge, err := time.ParseDuration(settings.MaxAge)
		if err != nil || maxAge <= 0 || !filepath.IsAbs(settings.CredentialsFile) {
			return nil, fmt.Errorf("weekly red %s needs a positive max_age and an absolute credentials_file", repo)
		}
		out[repo] = weeklyRedConfig{receipts: receipts, fixes: fixes, credentialsFile: settings.CredentialsFile, maxAge: maxAge, enforce: settings.Enforce}
	}
	return out, nil
}

type weeklyCheckWriter interface {
	mergebot.LandWrites
	CheckWritesFit(context.Context, int) (bool, error)
}

func mergeBotWeeklyRedGates(config map[string]weeklyRedConfig, store mergebot.WeeklyRedStore, writes weeklyCheckWriter) map[string]*mergebot.WeeklyRedGate {
	gates := make(map[string]*mergebot.WeeklyRedGate, len(config))
	for repo, value := range config {
		reader := &cloudrecords.Reader{Receipts: value.receipts, Fixes: value.fixes, CredentialsFile: value.credentialsFile}
		gates[repo] = &mergebot.WeeklyRedGate{Store: store, ReadRecords: reader.ReadRecords, ReadFix: reader.ReadFix, Enforce: value.enforce, MaxAge: value.maxAge}
		if writes != nil {
			gates[repo].Publish = writes.PostCheck
			gates[repo].CheckBudget = writes.CheckWritesFit
		}
	}
	return gates
}

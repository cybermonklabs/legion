package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// cacheInvocation projects only cache options from Bazel's canonical command
// line. Cache URLs retain only scheme and host. Credential options are not recorded.
type cacheInvocation struct {
	ID      string            `json:"id"`
	Command string            `json:"command"`
	Options map[string]string `json:"options"`
}

func recordedCacheEndpoint(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Scheme == "" || endpoint.Host == "" {
		return "", errors.New("cache endpoint is unreadable")
	}
	return (&url.URL{Scheme: endpoint.Scheme, Host: endpoint.Host}).String(), nil
}

func (invocation *cacheInvocation) UnmarshalJSON(data []byte) error {
	type record cacheInvocation
	var decoded record
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if raw, present := decoded.Options["remote_cache"]; present {
		endpoint, err := recordedCacheEndpoint(raw)
		if err != nil {
			return err
		}
		decoded.Options["remote_cache"] = endpoint
	}
	*invocation = cacheInvocation(decoded)
	return nil
}

func decodeCacheInvocation(reader io.Reader) (cacheInvocation, error) {
	var result cacheInvocation
	decoder := json.NewDecoder(reader)
	canonical := false
	for {
		var event struct {
			Started *struct {
				UUID    string `json:"uuid"`
				Command string `json:"command"`
			} `json:"started"`
			CommandLine *struct {
				Label    string `json:"commandLineLabel"`
				Sections []struct {
					Label   string `json:"sectionLabel"`
					Options struct {
						Options []struct {
							Name  string `json:"optionName"`
							Value string `json:"optionValue"`
						} `json:"option"`
					} `json:"optionList"`
				} `json:"sections"`
			} `json:"structuredCommandLine"`
		}
		err := decoder.Decode(&event)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return result, errors.New("invocation build events are unreadable")
		}
		if event.Started != nil {
			if result.ID != "" {
				return result, errors.New("invocation build events have multiple starts")
			}
			result.ID, result.Command = event.Started.UUID, event.Started.Command
		}
		if event.CommandLine == nil || event.CommandLine.Label != "canonical" {
			continue
		}
		if canonical {
			return result, errors.New("invocation has multiple canonical command lines")
		}
		canonical = true
		result.Options = map[string]string{}
		for _, section := range event.CommandLine.Sections {
			if section.Label != "command options" {
				continue
			}
			for _, option := range section.Options.Options {
				switch option.Name {
				case "remote_cache", "remote_upload_local_results", "remote_accept_cached", "cache_test_results":
					if _, exists := result.Options[option.Name]; exists {
						return result, fmt.Errorf("canonical invocation repeats %s", option.Name)
					}
					value := option.Value
					if option.Name == "remote_cache" {
						value, err = recordedCacheEndpoint(value)
						if err != nil {
							return result, err
						}
					}
					result.Options[option.Name] = value
				}
			}
		}
	}
	if result.ID == "" || result.Command == "" || !canonical {
		return result, errors.New("invocation lacks its identity or canonical command line")
	}
	return result, nil
}

func (c *apiClient) legCacheEvidence(ctx context.Context, repo, leg string, artifacts []artifact) (legAttempt, []cacheInvocation, error) {
	var attempt legAttempt
	name := "bazel-bep-" + leg
	var selected *artifact
	for i := range artifacts {
		if artifacts[i].Name == name {
			if selected != nil {
				return attempt, nil, fmt.Errorf("leg %s has ambiguous %s artifacts", leg, name)
			}
			selected = &artifacts[i]
		}
	}
	if selected == nil {
		return attempt, nil, fmt.Errorf("leg %s has no %s artifact", leg, name)
	}
	if selected.Expired {
		return attempt, nil, fmt.Errorf("leg %s artifact %s expired", leg, name)
	}
	b, _, err := c.request(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", repo, selected.ID), nil)
	if err != nil {
		return attempt, nil, err
	}
	archive, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return attempt, nil, fmt.Errorf("leg %s artifact is unreadable", leg)
	}
	var attemptData, bepData []byte
	for _, file := range archive.File {
		var dest *[]byte
		switch file.Name {
		case "attempt.json":
			dest = &attemptData
		case "ordinary/bep.json":
			dest = &bepData
		default:
			continue
		}
		if *dest != nil {
			return attempt, nil, fmt.Errorf("leg %s has duplicate %s", leg, file.Name)
		}
		reader, err := file.Open()
		if err != nil {
			return attempt, nil, fmt.Errorf("leg %s %s is unreadable", leg, file.Name)
		}
		data, readErr := io.ReadAll(io.LimitReader(reader, inputLimit+1))
		closeErr := reader.Close()
		if readErr != nil || closeErr != nil || len(data) > inputLimit {
			return attempt, nil, fmt.Errorf("leg %s %s is unreadable or too large", leg, file.Name)
		}
		*dest = data
	}
	if attemptData == nil || json.Unmarshal(attemptData, &attempt) != nil {
		return attempt, nil, fmt.Errorf("leg %s attempt.json is missing or unreadable", leg)
	}
	if bepData == nil {
		return attempt, nil, fmt.Errorf("leg %s ordinary/bep.json is missing", leg)
	}
	invocation, err := decodeCacheInvocation(bytes.NewReader(bepData))
	if err != nil {
		return attempt, nil, fmt.Errorf("leg %s: %w", leg, err)
	}
	return attempt, []cacheInvocation{invocation}, nil
}

func checkNativeCache(j job, invocations []cacheInvocation, out *result) {
	work := 0
	for _, invocation := range invocations {
		if invocation.ID == "" || invocation.Command == "" || invocation.Options == nil {
			out.unread("job %s (%d) invocation facts are unreadable", j.Name, j.ID)
			continue
		}
		switch invocation.Command {
		case "build", "test", "run":
		default:
			continue
		}
		work++
		if invocation.Options["remote_cache"] == "" {
			out.fail("job %s invocation %s has no remote cache", j.Name, invocation.ID)
		}
		writes, err := strconv.ParseBool(invocation.Options["remote_upload_local_results"])
		if err != nil || !writes {
			out.fail("job %s invocation %s has no native writes (--remote_upload_local_results)", j.Name, invocation.ID)
		}
		if value, present := invocation.Options["remote_accept_cached"]; present {
			reads, err := strconv.ParseBool(value)
			if err != nil || !reads {
				out.fail("job %s invocation %s disables the cache read", j.Name, invocation.ID)
			}
		}
		if value, present := invocation.Options["cache_test_results"]; present && value != "auto" && value != "yes" && value != "true" && value != "1" {
			out.fail("job %s invocation %s disables cached test results", j.Name, invocation.ID)
		}
	}
	if work == 0 {
		out.unread("job %s (%d) enumerated no build, test or run invocation evidence", j.Name, j.ID)
	}
}

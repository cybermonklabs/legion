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
	"path"
	"strconv"
	"strings"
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

func invocationArtifactName(name string, lint []planEntry) (string, error) {
	if name == "lint" {
		if len(lint) != 1 || lint[0].Entry == "" {
			return "", errors.New("lint invocation artifact requires exactly one plan entry")
		}
		return "bazel-results-lint-" + lint[0].Entry + "-1", nil
	}
	for _, kind := range []string{"shard", "browser"} {
		if entry, ok := strings.CutPrefix(name, kind+" ("); ok {
			return "bazel-results-" + kind + "-" + strings.TrimSuffix(entry, ")") + "-1", nil
		}
	}
	return "bazel-results-" + name + "-1", nil
}

func (c *apiClient) jobCacheInvocations(ctx context.Context, repo string, j job, artifacts []artifact, lint []planEntry) ([]cacheInvocation, error) {
	name, err := invocationArtifactName(j.Name, lint)
	if err != nil {
		return nil, err
	}
	var selected *artifact
	for i := range artifacts {
		if artifacts[i].Name == name {
			if selected != nil {
				return nil, fmt.Errorf("job %s has ambiguous attempt-1 invocation artifacts", j.Name)
			}
			selected = &artifacts[i]
		}
	}
	if selected == nil {
		return nil, fmt.Errorf("job %s has no attempt-1 invocation artifact %s", j.Name, name)
	}
	if selected.Expired {
		return nil, fmt.Errorf("job %s invocation artifact expired", j.Name)
	}
	b, _, err := c.request(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/artifacts/%d/zip", repo, selected.ID), nil)
	if err != nil {
		return nil, err
	}
	archive, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, fmt.Errorf("job %s invocation archive is unreadable", j.Name)
	}
	var invocations []cacheInvocation
	seen := map[string]bool{}
	size := 0
	for _, file := range archive.File {
		if file.FileInfo().IsDir() || path.Base(file.Name) != "bep.json" {
			continue
		}
		if seen[file.Name] {
			return nil, fmt.Errorf("job %s has duplicate invocation events", j.Name)
		}
		seen[file.Name] = true
		reader, err := file.Open()
		if err != nil {
			return nil, fmt.Errorf("job %s invocation events are unreadable", j.Name)
		}
		data, readErr := io.ReadAll(io.LimitReader(reader, int64(inputLimit-size)+1))
		closeErr := reader.Close()
		size += len(data)
		if readErr != nil || closeErr != nil || size > inputLimit {
			return nil, fmt.Errorf("job %s invocation events are unreadable or too large", j.Name)
		}
		invocation, err := decodeCacheInvocation(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", j.Name, err)
		}
		invocations = append(invocations, invocation)
	}
	if len(invocations) == 0 {
		return nil, fmt.Errorf("job %s invocation archive enumerated no build events", j.Name)
	}
	return invocations, nil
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

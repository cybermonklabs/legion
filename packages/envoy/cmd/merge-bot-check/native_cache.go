package main

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// cacheInvocation projects only cache options from Bazel's canonical command
// line. Cache URLs retain only scheme and host. Credential options are not recorded.
type cacheInvocation struct {
	ID          string            `json:"id"`
	Command     string            `json:"command"`
	Options     map[string]string `json:"options"`
	BEPComplete bool              `json:"bep_complete,omitempty"`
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
	finished, lastMessages := 0, 0
	last := false
	for {
		var event struct {
			Started *struct {
				UUID    string `json:"uuid"`
				Command string `json:"command"`
			} `json:"started"`
			Finished *struct {
				ExitCode struct {
					Name string `json:"name"`
				} `json:"exitCode"`
			} `json:"finished"`
			LastMessage bool `json:"lastMessage"`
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
		if event.Finished != nil && event.Finished.ExitCode.Name != "" {
			finished++
		}
		last = event.LastMessage
		if last {
			lastMessages++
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
	result.BEPComplete = finished == 1 && lastMessages == 1 && last
	return result, nil
}

type cacheIdentity struct {
	RunID   int64  `json:"run_id"`
	HeadSHA string `json:"head_sha"`
}

type stagingCache struct {
	Identity    cacheIdentity     `json:"identity"`
	EmptyPart   bool              `json:"empty_part,omitempty"`
	Invocations []cacheInvocation `json:"invocations"`
}

func openBEPEntry(a artifact, file *zip.File, limit uint64) (io.ReadCloser, error) {
	if !file.Mode().IsRegular() || file.UncompressedSize64 > limit {
		return nil, fmt.Errorf("artifact %s %s is not a regular file within %d bytes", a.Name, file.Name, limit)
	}
	reader, err := file.Open()
	if err != nil {
		return nil, fmt.Errorf("artifact %s %s is unreadable", a.Name, file.Name)
	}
	return reader, nil
}

func (c *apiClient) bazelBEP(ctx context.Context, repo string, a artifact) (io.ReadCloser, error) {
	archive, err := c.artifactArchive(ctx, repo, a)
	if err != nil {
		return nil, err
	}
	var bep *zip.File
	for _, file := range archive.File {
		if file.Name != mergebot.BazelBEPFile {
			continue
		}
		if bep != nil {
			return nil, fmt.Errorf("artifact %s has duplicate %s", a.Name, file.Name)
		}
		bep = file
	}
	if bep == nil {
		return nil, fmt.Errorf("artifact %s lacks %s", a.Name, mergebot.BazelBEPFile)
	}
	return openBEPEntry(a, bep, mergebot.BazelBEPMaxBytes)
}

func (c *apiClient) cacheEvidence(ctx context.Context, repo string, a artifact) (stagingCache, error) {
	evidence := stagingCache{Identity: cacheIdentity{RunID: a.WorkflowRun.ID, HeadSHA: a.WorkflowRun.HeadSHA}}
	var reader io.ReadCloser
	var err error
	if a.Name == mergebot.BazelBEPArtifact {
		reader, err = c.bazelBEP(ctx, repo, a)
	} else {
		reader, evidence.EmptyPart, err = c.legBEP(ctx, repo, a)
	}
	if err != nil || reader == nil {
		return evidence, err
	}
	defer func() { _ = reader.Close() }()
	invocation, err := decodeCacheInvocation(reader)
	if err != nil {
		return evidence, fmt.Errorf("artifact %s: %w", a.Name, err)
	}
	evidence.Invocations = []cacheInvocation{invocation}
	return evidence, nil
}

func (c *apiClient) legBEP(ctx context.Context, repo string, a artifact) (io.ReadCloser, bool, error) {
	archive, err := c.artifactArchive(ctx, repo, a)
	if err != nil {
		return nil, false, err
	}
	var bep *zip.File
	empty := false
	for _, file := range archive.File {
		switch file.Name {
		case "empty-part":
			empty = true
		case "ordinary/bep.json":
			if bep != nil {
				return nil, false, fmt.Errorf("artifact %s has duplicate %s", a.Name, file.Name)
			}
			bep = file
		}
	}
	switch {
	case empty && bep == nil:
		return nil, true, nil
	case bep == nil:
		return nil, false, fmt.Errorf("artifact %s holds neither ordinary/bep.json nor empty-part", a.Name)
	case empty:
		return nil, false, fmt.Errorf("artifact %s holds both ordinary/bep.json and empty-part", a.Name)
	}
	reader, err := openBEPEntry(a, bep, inputLimit)
	return reader, false, err
}

func checkNativeCache(name string, invocations []cacheInvocation, out *result) {
	work := 0
	for _, invocation := range invocations {
		if invocation.ID == "" || invocation.Command == "" || invocation.Options == nil {
			out.unread("artifact %s invocation facts are unreadable", name)
			continue
		}
		switch invocation.Command {
		case "build", "test", "run":
		default:
			continue
		}
		work++
		if invocation.Options["remote_cache"] == "" {
			out.fail("artifact %s invocation %s has no remote cache", name, invocation.ID)
		}
		writes, err := strconv.ParseBool(invocation.Options["remote_upload_local_results"])
		if err != nil || !writes {
			out.fail("artifact %s invocation %s has no native writes (--remote_upload_local_results)", name, invocation.ID)
		}
		if value, present := invocation.Options["remote_accept_cached"]; present {
			reads, err := strconv.ParseBool(value)
			if err != nil || !reads {
				out.fail("artifact %s invocation %s disables the cache read", name, invocation.ID)
			}
		}
		if value, present := invocation.Options["cache_test_results"]; present && value != "auto" && value != "yes" && value != "true" && value != "1" {
			out.fail("artifact %s invocation %s disables cached test results", name, invocation.ID)
		}
	}
	if work == 0 {
		out.unread("artifact %s enumerated no build, test or run invocation evidence", name)
	}
}

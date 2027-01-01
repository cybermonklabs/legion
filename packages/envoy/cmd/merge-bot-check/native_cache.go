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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/runner"
)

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
	invocation, err := runner.ReadBazelBEPCommandLines(reader, func(line *runner.BazelCommandLine) error {
		if line.Label != "canonical" {
			return nil
		}
		if result.Options != nil {
			return errors.New("invocation has multiple canonical command lines")
		}
		result.Options = map[string]string{}
		for _, section := range line.Sections {
			if section.Label != "command options" {
				continue
			}
			for _, option := range section.Options.Options {
				switch option.Name {
				case "remote_cache", "remote_upload_local_results", "remote_accept_cached", "cache_test_results":
					if _, exists := result.Options[option.Name]; exists {
						return fmt.Errorf("canonical invocation repeats %s", option.Name)
					}
					value := option.Value
					if option.Name == "remote_cache" {
						endpoint, err := recordedCacheEndpoint(value)
						if err != nil {
							return err
						}
						value = endpoint
					}
					result.Options[option.Name] = value
				}
			}
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	if invocation.ID == "" || invocation.Command == "" || result.Options == nil {
		return result, errors.New("invocation lacks its identity or canonical command line")
	}
	result.ID, result.Command, result.BEPComplete = invocation.ID, invocation.Command, invocation.Complete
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

func readBEPEntry(a artifact, file *zip.File, limit uint64, read func(io.Reader) error) error {
	reader, err := openBEPEntry(a, file, limit)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	return read(reader)
}

func (c *apiClient) visitBazelBEP(ctx context.Context, repo string, a artifact, read func(io.Reader) error) error {
	return c.artifactArchive(ctx, repo, a, func(archive *zip.Reader) error {
		var bep *zip.File
		for _, file := range archive.File {
			if file.Name != runner.BazelBEPFile {
				continue
			}
			if bep != nil {
				return fmt.Errorf("artifact %s has duplicate %s", a.Name, file.Name)
			}
			bep = file
		}
		if bep == nil {
			return fmt.Errorf("artifact %s lacks %s", a.Name, runner.BazelBEPFile)
		}
		return readBEPEntry(a, bep, runner.BazelBEPMaxBytes, read)
	})
}

func (c *apiClient) cacheEvidence(ctx context.Context, repo string, a artifact) (stagingCache, error) {
	evidence := stagingCache{Identity: cacheIdentity{RunID: a.WorkflowRun.ID, HeadSHA: a.WorkflowRun.HeadSHA}}
	read := func(r io.Reader) error {
		invocation, err := decodeCacheInvocation(r)
		if err != nil {
			return fmt.Errorf("artifact %s: %w", a.Name, err)
		}
		evidence.Invocations = []cacheInvocation{invocation}
		return nil
	}
	var err error
	if a.Name == runner.BazelBEPArtifact {
		err = c.visitBazelBEP(ctx, repo, a, read)
	} else {
		err = c.artifactArchive(ctx, repo, a, func(archive *zip.Reader) error {
			bep, empty, err := legBEP(archive, a)
			evidence.EmptyPart = empty
			if err != nil || empty {
				return err
			}
			return readBEPEntry(a, bep, inputLimit, read)
		})
	}
	if err != nil {
		return evidence, err
	}
	return evidence, nil
}

func legBEP(archive *zip.Reader, a artifact) (*zip.File, bool, error) {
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
	return bep, false, nil
}

const (
	sharedCacheRequired = "required"
	sharedCacheNone     = "none"
)

func checkSharedCacheFlag(value string) error {
	if value != sharedCacheRequired && value != sharedCacheNone {
		return errors.New("--shared-cache must be required or none: whether the deployment's CI runs Bazel with a shared remote cache")
	}
	return nil
}

func recordedSharedCache(out *result, setting string) (required, known bool) {
	switch setting {
	case "", sharedCacheRequired:
		return true, true
	case sharedCacheNone:
		return false, true
	}
	out.unread("the record's shared_cache %q is neither required nor none, so its cache use is unread", setting)
	return false, false
}

func checkNativeCache(name string, invocations []cacheInvocation, required bool, out *result) {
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
		if remote := invocation.Options["remote_cache"]; !required && remote != "" {
			out.fail("artifact %s invocation %s names the remote cache %s, and no shared cache is configured", name, invocation.ID, remote)
		} else if required && remote == "" {
			out.fail("artifact %s invocation %s has no remote cache", name, invocation.ID)
		}
		if writes, err := strconv.ParseBool(invocation.Options["remote_upload_local_results"]); required && (err != nil || !writes) {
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

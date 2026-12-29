package main

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

type exactArchiveRequest struct {
	WorkflowSHA string   `json:"workflow_sha"`
	TestedSHA   string   `json:"tested_sha"`
	BaseSHA     string   `json:"base_sha"`
	RequestID   string   `json:"request_id"`
	Evidence    string   `json:"evidence"`
	Labels      []string `json:"labels"`
}

func (r exactArchiveRequest) matches(entry *attempt) bool {
	request := entry.Request
	return r.WorkflowSHA == request.SourceSHA && r.TestedSHA == request.TestedSHA &&
		r.BaseSHA == request.BaseSHA && r.RequestID == request.RequestID && r.Evidence == request.TargetEvidence &&
		len(r.Labels) != 0 && slices.Equal(r.Labels, entry.Labels)
}

type exactArchiveProof struct {
	exactArchiveRequest
	Certification string                        `json:"certification_status"`
	Execution     string                        `json:"execution_status"`
	StepOutcome   string                        `json:"bazel_step_outcome"`
	ExitCode      *int                          `json:"exit_code"`
	Replay        *bool                         `json:"replay"`
	Reports       map[string][]exactArchiveCase `json:"report_evidence"`
}

type exactArchiveCase struct {
	Run          int    `json:"run"`
	Shard        int    `json:"shard"`
	Attempt      int    `json:"attempt"`
	Provenance   string `json:"provenance"`
	Completeness string `json:"nested_case_completeness"`
	Cases        int    `json:"cases"`
	Events       string `json:"events"`
}

func readExactArchiveJSON[T any](archive *zip.Reader, name string, output *T) error {
	return delivery.VisitArtifactEntry(archive, name, mergebotgithub.ServiceCIEvidenceLimit, func(input io.Reader) error {
		data, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, output)
	})
}

func verifyExactTargetArchive(archive *zip.Reader, entry *attempt) error {
	if entry.Request.TargetEvidence != "target-exit" && entry.Request.TargetEvidence != "go-cases" {
		return errors.New("exact-target archive has an unknown evidence mode")
	}
	var request exactArchiveRequest
	if err := readExactArchiveJSON(archive, "request.json", &request); err != nil {
		return err
	}
	var proof exactArchiveProof
	if err := readExactArchiveJSON(archive, "proof.json", &proof); err != nil {
		return err
	}
	if !request.matches(entry) || !proof.matches(entry) || proof.ExitCode == nil || *proof.ExitCode != 0 ||
		proof.Replay == nil || *proof.Replay || proof.Certification != "accepted" ||
		proof.Execution != "passed" || proof.StepOutcome != "success" {
		return errors.New("exact-target archive does not contain the accepted original proof for this request")
	}
	var command []string
	if err := readExactArchiveJSON(archive, "command.json", &command); err != nil {
		return err
	}
	labelStart := len(command) - len(entry.Labels)
	if labelStart < 2 || command[0] != "bazel" || command[1] != "test" ||
		!slices.Equal(command[labelStart:], entry.Labels) ||
		!slices.Contains(command[2:labelStart], "--build_metadata=COMMIT_SHA="+request.TestedSHA) ||
		!slices.Contains(command[2:labelStart], "--build_metadata=WORKFLOW_COMMIT_SHA="+request.WorkflowSHA) ||
		!slices.Contains(command[2:labelStart], "--nocache_test_results") ||
		!slices.Contains(command[2:labelStart], "--flaky_test_attempts=1") ||
		!slices.Contains(command[2:labelStart], "--runs_per_test=1") {
		return errors.New("exact-target archive does not name the bound Bazel invocation")
	}
	if len(proof.Reports) != len(entry.Labels) {
		return errors.New("exact-target archive does not cover every requested label")
	}
	required := []string{"bazel.log", "bazel-log-size", "bazel-exit-code", "bazel-result.json", "bazel-run-id", "bep.json"}
	for _, label := range entry.Labels {
		pkg, target, found := strings.Cut(strings.TrimPrefix(label, "//"), ":")
		reports := proof.Reports[label]
		if !found || len(reports) == 0 {
			return errors.New("exact-target archive is missing a requested label's reports")
		}
		shards := make(map[int]bool, len(reports))
		for _, report := range reports {
			if report.Run != 1 || report.Attempt != 1 || report.Shard <= 0 || shards[report.Shard] {
				return errors.New("exact-target archive has unexpected retry or shard evidence")
			}
			shards[report.Shard] = true
			directory := path.Join("test-reports", pkg, target, fmt.Sprintf("run-1-shard-%d-attempt-1", report.Shard))
			if !strings.HasPrefix(directory, "test-reports/") {
				return errors.New("exact-target archive contains an invalid report directory")
			}
			required = append(required, path.Join(directory, "test.log"), path.Join(directory, "test.xml"))
			if request.Evidence == "go-cases" {
				events := path.Join(directory, "go-events.jsonl")
				if report.Provenance != "go_test2json_and_xml" || report.Completeness != "verified" ||
					report.Cases <= 0 || report.Events != events {
					return errors.New("exact-target archive is missing the original Go case evidence")
				}
				required = append(required, events)
			} else if report.Provenance != "test_xml" && report.Provenance != "bazel_generated_wrapper" {
				return errors.New("exact-target archive has unknown XML report provenance")
			}
		}
	}
	members := make(map[string]*zip.File, len(archive.File))
	for _, file := range archive.File {
		name := strings.TrimSuffix(file.Name, "/")
		if !fs.ValidPath(name) || name == "." || strings.Contains(name, "\\") || members[name] != nil {
			return errors.New("exact-target archive contains an unsafe or duplicate member")
		}
		members[name] = file
	}
	for _, name := range required {
		member := members[name]
		if member == nil || !member.Mode().IsRegular() {
			return fmt.Errorf("exact-target archive is missing original evidence file %s", name)
		}
	}
	return nil
}

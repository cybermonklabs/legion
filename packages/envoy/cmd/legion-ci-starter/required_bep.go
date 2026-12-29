package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

type configuredRequiredTest struct {
	label, configuration string
}

type requiredTestAction struct {
	test                configuredRequiredTest
	run, shard, attempt int
}

type requiredBEPTestID struct {
	Label, Aspect       string
	Configuration       struct{ ID string }
	Run, Shard, Attempt int
}

func (id requiredBEPTestID) configured() configuredRequiredTest {
	label := id.Label
	if strings.HasPrefix(label, "@@//") || strings.HasPrefix(label, "@//") {
		label = strings.TrimLeft(label, "@")
	}
	return configuredRequiredTest{label, id.Configuration.ID}
}

func (id requiredBEPTestID) action() requiredTestAction {
	return requiredTestAction{id.configured(), id.Run, id.Shard, id.Attempt}
}

type requiredTestActionResult struct {
	id     *requiredBEPTestID
	status string
	closed bool
}

type requiredBEPEventID struct {
	Configured *requiredBEPTestID `json:"targetConfigured"`
	Completed  *requiredBEPTestID `json:"targetCompleted"`
	Summary    *requiredBEPTestID `json:"testSummary"`
	Result     *requiredBEPTestID `json:"testResult"`
}

type requiredBEPCompletion struct {
	Success bool
	Tags    []string `json:"tag"`
}

type requiredBEPSummary struct {
	OverallStatus                                     string
	RunCount, ShardCount, AttemptCount, TotalRunCount int
}

type requiredBEPEvent struct {
	ID         requiredBEPEventID
	Children   []requiredBEPEventID
	Configured *struct {
		Size string   `json:"testSize"`
		Tags []string `json:"tag"`
	}
	Completed   *requiredBEPCompletion
	Aborted     *struct{ Reason string }
	TestSummary *requiredBEPSummary
	TestResult  *struct{ Status string }
	Finished    *struct{ ExitCode *struct{ Code int } }
	LastMessage bool
}

type requiredSummaryDigest struct {
	test   configuredRequiredTest
	digest string
}

type requiredBEP struct {
	configured     map[configuredRequiredTest]bool
	completed      map[configuredRequiredTest]requiredBEPCompletion
	noBuild        map[configuredRequiredTest]bool
	summaries      map[configuredRequiredTest]requiredBEPSummary
	summaryDigests []requiredSummaryDigest
	advertised     map[requiredTestAction]bool
	actions        map[requiredTestAction]requiredTestActionResult
	failFast       bool
	exit           *int
	ended          bool
}

func (b *requiredBEP) add(event requiredBEPEvent) error {
	if b.ended {
		return errors.New("required Bazel stream continued after its terminal event")
	}
	b.ended = event.LastMessage
	if event.Finished != nil {
		if b.exit != nil || event.Finished.ExitCode == nil {
			return errors.New("required Bazel stream has ambiguous exit evidence")
		}
		b.exit = &event.Finished.ExitCode.Code
	}
	if id := event.ID.Configured; id != nil && id.Aspect == "" && event.Configured != nil && event.Configured.Size == "SMALL" {
		for _, child := range event.Children {
			if child.Completed == nil || child.Completed.Aspect != "" {
				continue
			}
			test := child.Completed.configured()
			if _, exists := b.configured[test]; exists || test.configuration == "" || test.label != id.configured().label {
				return errors.New("required Bazel stream has ambiguous configured tests")
			}
			b.configured[test] = slices.Contains(event.Configured.Tags, "requires-docker")
		}
	}
	if id := event.ID.Completed; id != nil && id.Aspect == "" {
		test := id.configured()
		if _, exists := b.completed[test]; exists || b.noBuild[test] {
			return errors.New("required Bazel stream repeated a configured completion")
		}
		if event.Completed != nil {
			b.completed[test] = *event.Completed
			for _, child := range event.Children {
				if child.Result == nil {
					continue
				}
				action := child.Result.action()
				if action.test != test || b.advertised[action] {
					return errors.New("required Bazel completion advertised a different or repeated action")
				}
				b.advertised[action] = true
			}
		} else if event.Aborted != nil && event.Aborted.Reason == "NO_BUILD" {
			b.noBuild[test] = true
		}
	}
	if id := event.ID.Summary; id != nil && event.TestSummary != nil {
		test := id.configured()
		if _, exists := b.summaries[test]; exists {
			return errors.New("required Bazel stream has ambiguous test summaries")
		}
		b.summaries[test] = *event.TestSummary
	}
	if id := event.ID.Result; id != nil && event.TestResult != nil {
		action := id.action()
		if previous, exists := b.actions[action]; exists {
			// Bazel fail-fast can close an already summarized failed action with FAILED_TO_BUILD.
			if !b.failFast || previous.closed || *previous.id != *id || !b.advertised[action] ||
				previous.status != "FAILED" || b.summaries[action.test].OverallStatus != "FAILED" ||
				event.TestResult.Status != "FAILED_TO_BUILD" || len(event.Children) != 0 {
				return errors.New("required Bazel stream has ambiguous test actions")
			}
			previous.closed = true
			b.actions[action] = previous
		} else {
			b.actions[action] = requiredTestActionResult{id: id, status: event.TestResult.Status}
		}
	}
	return nil
}

func readRequiredBEP(archive *zip.Reader, name string, cutoff *int64, frozenDigest string, failFast bool) (requiredBEP, error) {
	rows := requiredBEP{
		configured: make(map[configuredRequiredTest]bool), completed: make(map[configuredRequiredTest]requiredBEPCompletion),
		noBuild: make(map[configuredRequiredTest]bool), summaries: make(map[configuredRequiredTest]requiredBEPSummary),
		advertised: make(map[requiredTestAction]bool), actions: make(map[requiredTestAction]requiredTestActionResult),
		failFast: failFast,
	}
	err := delivery.VisitArtifactEntry(archive, name, mergebotgithub.ServiceCIEvidenceLimit, func(input io.Reader) error {
		streamInput := input
		var stopped *io.LimitedReader
		if cutoff != nil {
			if *cutoff < 0 {
				return errors.New("required Bazel stream has an invalid deadline cutoff")
			}
			stopped = &io.LimitedReader{R: input, N: *cutoff}
			streamInput = stopped
		}
		hash := sha256.New()
		if frozenDigest != "" {
			streamInput = io.TeeReader(streamInput, hash)
		}
		stream := bufio.NewScanner(streamInput)
		stream.Buffer(make([]byte, 64<<10), 4<<20)
		if cutoff != nil {
			stream.Split(func(data []byte, _ bool) (int, []byte, error) {
				if n := bytes.IndexByte(data, '\n'); n >= 0 {
					return n + 1, data[:n+1], nil
				}
				return 0, nil, nil
			})
		}
		for stream.Scan() {
			var event requiredBEPEvent
			if err := json.Unmarshal(stream.Bytes(), &event); err != nil {
				return err
			}
			if err := rows.add(event); err != nil {
				return err
			}
			if frozenDigest != "" && event.ID.Summary != nil && event.ID.Summary.Aspect == "" && event.TestSummary != nil &&
				requiredFailureStatus(event.TestSummary.OverallStatus) {
				rows.summaryDigests = append(rows.summaryDigests, requiredSummaryDigest{
					test: event.ID.Summary.configured(), digest: files.SHA256(stream.Bytes()),
				})
			}
		}
		if err := stream.Err(); err != nil {
			return err
		}
		if stopped != nil {
			if stopped.N != 0 {
				return errors.New("required Bazel stream ended before its recorded cutoff")
			}
			remaining, err := io.Copy(io.Discard, input)
			if err == nil && frozenDigest != "" && (remaining != 0 || fmt.Sprintf("%x", hash.Sum(nil)) != frozenDigest) {
				return errors.New("required frozen Bazel stream differs from the original stopped digest")
			}
			return err
		}
		return nil
	})
	return rows, err
}

func (plan requiredBEP) covers(labels []string) bool {
	if !plan.ended || plan.exit == nil || *plan.exit != 1 || len(plan.configured) != len(plan.noBuild) ||
		len(plan.completed) != 0 || len(plan.summaries) != 0 || len(plan.actions) != 0 {
		return false
	}
	found := make(map[string]bool)
	for test := range plan.configured {
		if _, selected := slices.BinarySearch(labels, test.label); !selected || !plan.noBuild[test] {
			return false
		}
		found[test.label] = true
	}
	return len(found) == len(labels)
}

func (observed requiredBEP) passingRequiredDockerCount(plan requiredBEP) (int, error) {
	want := len(plan.configured)
	if !observed.ended || observed.exit == nil || *observed.exit != 0 ||
		len(observed.configured) != want || len(observed.completed) != want || len(observed.summaries) != want ||
		len(observed.advertised) != len(observed.actions) || len(observed.noBuild) != 0 {
		return 0, errors.New("original Bazel execution coverage differs from required analysis")
	}
	actionCounts := make(map[configuredRequiredTest]int)
	for action, result := range observed.actions {
		if _, expected := plan.configured[action.test]; !expected || !observed.advertised[action] ||
			action.run != 1 || action.attempt != 1 || action.shard < 1 ||
			action.shard > observed.summaries[action.test].TotalRunCount || result.status != "PASSED" {
			return 0, errors.New("required test action did not pass on its only run and attempt")
		}
		actionCounts[action.test]++
	}
	docker := 0
	for test, needsDocker := range plan.configured {
		completed := observed.completed[test]
		observedDocker, configured := observed.configured[test]
		if !configured || observedDocker != needsDocker || slices.Contains(completed.Tags, "requires-docker") != needsDocker ||
			!completed.Success {
			return 0, errors.New("required Bazel test, status or Docker tag differs from original analysis")
		}
		summary := observed.summaries[test]
		if summary.OverallStatus != "PASSED" || summary.RunCount != 1 || summary.AttemptCount != 1 ||
			summary.ShardCount < 0 || summary.TotalRunCount != max(1, summary.ShardCount) ||
			summary.TotalRunCount != actionCounts[test] {
			return 0, errors.New("required test summary does not match its run, attempt and shard results")
		}
		if needsDocker {
			docker++
		}
	}
	return docker, nil
}

func requiredFailureStatus(status string) bool {
	return status == "FAILED" || status == "TIMEOUT" || status == "FAILED_TO_BUILD"
}

func verifyRequiredFrozenPrefix(archive *zip.Reader, cutoff int64, digest string) error {
	return delivery.VisitArtifactEntry(archive, "bep.json", mergebotgithub.ServiceCIEvidenceLimit, func(input io.Reader) error {
		hash := sha256.New()
		if _, err := io.CopyN(hash, input, cutoff); err != nil {
			return err
		}
		if fmt.Sprintf("%x", hash.Sum(nil)) != digest {
			return errors.New("required full Bazel stream differs from its frozen prefix")
		}
		_, err := io.Copy(io.Discard, input)
		return err
	})
}

func verifyRequiredTestEvents(archive *zip.Reader, result *delivery.ServiceCIResult, labels []string) error {
	phase := result.Test
	if phase == nil {
		if len(labels) == 0 && (result.Selection.DockerTests == nil || *result.Selection.DockerTests != 0) {
			return errors.New("empty required selection must have zero Docker tests")
		}
		return nil
	}
	if phase.ExitCode == nil {
		return errors.New("required test lacks its phase exit")
	}
	var reportedDigest string
	if result.ReportedFailure != nil {
		reportedDigest = result.ReportedFailure.StoppedTestFailureSHA256
	}
	frozen := phase.StoppedBEPSHA256 != ""
	stopped := *phase.ExitCode == 8 || *phase.ExitCode >= 124 || *phase.ExitCode < 0
	if (frozen || reportedDigest != "") && (!frozen || phase.StoppedBEPBytes == nil || *phase.StoppedBEPBytes < 0 || !stopped) {
		return errors.New("required stopped test lacks an authenticated event prefix")
	}
	if phase.StoppedTestFailureSHA256 != reportedDigest {
		return errors.New("required phase and native receipt disagree on the stopped test failure")
	}
	if prior := result.ReportedFailure; prior != nil && slices.ContainsFunc(prior.FailedTargets, func(label string) bool {
		return !slices.Contains(phase.FailedTargets, label)
	}) {
		return errors.New("required worker reported a label outside the original failed tests")
	}
	if phase.StoppedBEPBytes == nil && (*phase.ExitCode == 8 || *phase.ExitCode >= 124) && len(phase.FailedTargets) == 0 {
		return nil
	}
	stream := "bep.json"
	if frozen {
		stream = "bep.stopped.json"
	}
	failFast := phase.StoppedBEPBytes == nil && *phase.ExitCode == 3 &&
		slices.Contains(phase.Command, "--nokeep_going") && slices.Contains(phase.Command, "--notest_keep_going")
	observed, err := readRequiredBEP(archive, stream, phase.StoppedBEPBytes, phase.StoppedBEPSHA256, failFast)
	if err != nil {
		return err
	}
	if frozen {
		if err := verifyRequiredFrozenPrefix(archive, *phase.StoppedBEPBytes, phase.StoppedBEPSHA256); err != nil {
			return err
		}
	}
	if phase.StoppedBEPBytes == nil && (!observed.ended || observed.exit == nil || *observed.exit != *phase.ExitCode) {
		return errors.New("required test differs from the original Bazel exit")
	}
	if *phase.ExitCode != 0 {
		failed := make(map[string]bool)
		if frozen {
			plan, err := readRequiredBEP(archive, "test-configuration.json", nil, "", false)
			if err != nil {
				return err
			}
			if !plan.covers(labels) {
				return errors.New("required analysis differs from original selector labels")
			}
			first := ""
			for _, summary := range observed.summaryDigests {
				if _, selected := plan.configured[summary.test]; selected {
					failed[summary.test.label] = true
					first = summary.digest
					break
				}
			}
			if first != reportedDigest {
				return errors.New("required first failure differs from the frozen selected Bazel summary")
			}
		} else {
			for test, summary := range observed.summaries {
				if _, selected := slices.BinarySearch(labels, test.label); selected && requiredFailureStatus(summary.OverallStatus) {
					failed[test.label] = true
				}
			}
		}
		if len(failed) != len(phase.FailedTargets) {
			return errors.New("required test failure labels differ from original Bazel summaries")
		}
		for _, label := range phase.FailedTargets {
			if !failed[label] {
				return errors.New("required test named a different failed Bazel label")
			}
			delete(failed, label)
		}
		return nil
	}
	if len(phase.FailedTargets) != 0 {
		return errors.New("a passing required execution reported failed targets")
	}
	plan, err := readRequiredBEP(archive, "test-configuration.json", nil, "", false)
	if err != nil {
		return err
	}
	if !plan.covers(labels) {
		return errors.New("required analysis differs from original selector labels")
	}
	docker, err := observed.passingRequiredDockerCount(plan)
	if err != nil {
		return err
	}
	if result.Selection.DockerTests == nil || *result.Selection.DockerTests != docker {
		return errors.New("required Docker count differs from the original configured tests")
	}
	return nil
}

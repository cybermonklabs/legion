package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

// bazelEvent reads attribution, output references, completed summaries and each
// result's execution kind from BEP. test-results.jsonl, which the shared capture
// writes, gives each result's identity and status, which must match BEP's; the
// execution hint it copies is never read, so a stale copy cannot change a kind.
// Aborted marks an announced result or summary that Bazel never posted (a test it did
// not run, as after a build failure), and LastMessage the one event that ends a stream
// Bazel finished writing.
type bazelEvent struct {
	ID struct {
		Result     *citarget.ResultID `json:"testResult"`
		Configured *struct {
			Label string `json:"label"`
		} `json:"targetConfigured"`
		Summary *struct {
			Label         string                   `json:"label"`
			Configuration citarget.ConfigurationID `json:"configuration"`
		} `json:"testSummary"`
	} `json:"id"`
	Configured struct {
		Kind string   `json:"targetKind"`
		Tags []string `json:"tag"`
	} `json:"configured"`
	Result struct {
		Status    string `json:"status"`
		Local     bool   `json:"cachedLocally"`
		Execution struct {
			Remote bool `json:"cachedRemotely"`
		} `json:"executionInfo"`
		Outputs []struct {
			Name string `json:"name"`
			URI  string `json:"uri"`
		} `json:"testActionOutput"`
	} `json:"testResult"`
	Summary struct {
		Status string `json:"overallStatus"`
		Runs   int    `json:"runCount"`
		Shards int    `json:"shardCount"`
		Total  int    `json:"totalRunCount"`
	} `json:"testSummary"`
	Aborted     *struct{} `json:"aborted"`
	LastMessage bool      `json:"lastMessage"`
}

type configuredTarget struct {
	kind string
	tags []string
}

var errNoBuildEvents = errors.New("holds no build events")

type targetProblem struct {
	label        string
	err          error
	reportDetail string
}

const reportWithoutCases = "so this target's report omits its cases"

type bazelInvocation struct {
	batches  []citarget.TargetReportInput
	aborted  []string
	problems []targetProblem
}

func readBazelResults(directory, unit, commit string) (bazelInvocation, error) {
	bep, err := os.Open(filepath.Join(directory, "bep.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return bazelInvocation{}, errNoBuildEvents
	}
	if err != nil {
		return bazelInvocation{}, fmt.Errorf("read Bazel build events: %w", err)
	}
	defer bep.Close()
	configurationData, err := os.ReadFile(filepath.Join(directory, "configs.json"))
	if err != nil {
		return bazelInvocation{}, fmt.Errorf("read invocation's declared --config set: %w", err)
	}
	var configurations []string
	if err := json.Unmarshal(configurationData, &configurations); err != nil || configurations == nil {
		return bazelInvocation{}, fmt.Errorf("invocation's declared --config set is not a complete JSON array")
	}
	configured := map[string]configuredTarget{}
	results := map[citarget.ResultID]bazelEvent{}
	aborted := map[citarget.ResultID]bool{}
	var summaries []citarget.Summary
	finished := false
	decode := json.NewDecoder(bep)
	for {
		var event bazelEvent
		err := decode.Decode(&event)
		if err == io.EOF {
			break
		}
		if err != nil {
			return bazelInvocation{}, fmt.Errorf("malformed or partial Bazel build events: %w", err)
		}
		if finished {
			return bazelInvocation{}, fmt.Errorf("malformed Bazel build events: an event follows the stream's last message")
		}
		finished = event.LastMessage
		if event.ID.Configured != nil {
			configured[citarget.NormalizeLabel(event.ID.Configured.Label)] = configuredTarget{event.Configured.Kind, event.Configured.Tags}
		}
		if event.ID.Result != nil {
			id := *event.ID.Result
			id.Label = citarget.NormalizeLabel(id.Label)
			if _, repeated := results[id]; repeated || aborted[id] {
				return bazelInvocation{}, fmt.Errorf("BEP repeats result identity %+v", id)
			}
			if event.Aborted != nil {
				aborted[id] = true
			} else {
				results[id] = event
			}
		}
		if event.ID.Summary != nil && event.Aborted == nil {
			// Bazel omits its default single run/shard, as the captured BEP
			// fixtures do; these are protocol defaults, not missing results.
			runs, shards := max(1, event.Summary.Runs), max(1, event.Summary.Shards)
			summaries = append(summaries, citarget.Summary{Label: citarget.NormalizeLabel(event.ID.Summary.Label), Configuration: event.ID.Summary.Configuration.ID, Status: event.Summary.Status, Runs: runs, Shards: shards, Total: event.Summary.Total})
		}
	}
	if !finished {
		return bazelInvocation{}, fmt.Errorf("partial Bazel build events: the stream ends before its last message, so Bazel did not finish writing it")
	}
	recordFile, err := os.Open(filepath.Join(directory, "test-results.jsonl"))
	if err != nil {
		return bazelInvocation{}, fmt.Errorf("read Bazel's captured per-result records: %w", err)
	}
	defer recordFile.Close()
	var records []citarget.Record
	resultCount := len(results)
	recordsDecoder := json.NewDecoder(recordFile)
	goEvents, err := readGoAssociations(filepath.Join(directory, "go-cases.jsonl"))
	if err != nil {
		return bazelInvocation{}, err
	}
	cases := bazelCases{directory: directory, goEvents: goEvents}
	var invocation bazelInvocation
	var caseFailures map[string]int
	for {
		// Only identity and status are read: BEP alone gives the execution kind.
		var captured struct {
			ID     citarget.ResultID `json:"id"`
			Status string            `json:"status"`
		}
		err := recordsDecoder.Decode(&captured)
		if err == io.EOF {
			break
		}
		if err != nil {
			return bazelInvocation{}, fmt.Errorf("malformed per-result record: %w", err)
		}
		record := citarget.Record{ID: captured.ID, Status: captured.Status}
		record.ID.Label = citarget.NormalizeLabel(record.ID.Label)
		if aborted[record.ID] {
			// The capture copies an aborted result with no status, as BEP holds none.
			if record.Status != "" {
				return bazelInvocation{}, fmt.Errorf("per-result record gives status %q to %s, which Bazel aborted", record.Status, record.ID.Label)
			}
			continue
		}
		event, present := results[record.ID]
		if !present {
			return bazelInvocation{}, fmt.Errorf("per-result identity %+v is absent from BEP or repeated", record.ID)
		}
		delete(results, record.ID)
		record.Execution = "executed"
		if event.Result.Local {
			record.Execution = "reused-local"
		} else if event.Result.Execution.Remote {
			record.Execution = "reused-remote"
		}
		if record.Status != event.Result.Status {
			return bazelInvocation{}, fmt.Errorf("per-result record disagrees with Bazel for %s", record.ID.Label)
		}
		graph, present := configured[record.ID.Label]
		if !present || graph.kind == "" {
			return bazelInvocation{}, fmt.Errorf("no tested-graph configuration/tags for %s", record.ID.Label)
		}
		record.Tags = slices.Clone(graph.tags)
		slices.Sort(record.Tags)
		if _, unreadable := caseFailures[record.ID.Label]; !unreadable {
			record.Cases, err = cases.read(graph.kind, event)
			if err != nil {
				if caseFailures == nil {
					caseFailures = make(map[string]int)
				}
				caseFailures[record.ID.Label] = len(invocation.problems)
				failure := fmt.Errorf("%s run %d shard %d attempt %d: %w", record.ID.Label, record.ID.Run, record.ID.Shard, record.ID.Attempt, err)
				invocation.problems = append(invocation.problems, targetProblem{label: record.ID.Label, err: failure})
			}
		}
		records = append(records, record.Canonical())
	}
	if len(results) != 0 {
		return bazelInvocation{}, fmt.Errorf("per-result capture holds %d identities, but BEP holds %d; incomplete capture", len(records), resultCount)
	}
	recorded := map[[2]string]int{}
	for _, record := range records {
		recorded[[2]string{record.ID.Label, record.ID.Configuration.ID}] = 0
	}
	for i, summary := range summaries {
		key := [2]string{summary.Label, summary.Configuration}
		previous, present := recorded[key]
		if !present {
			return bazelInvocation{}, fmt.Errorf("Bazel summarizes %s with no test result of it", summary.Label)
		}
		if previous > 0 && summaries[previous-1] != summary {
			return bazelInvocation{}, fmt.Errorf("target %s has conflicting completed summaries", summary.Label)
		}
		recorded[key] = i + 1
	}
	invocation.aborted = make([]string, 0, len(aborted))
	for id := range aborted {
		invocation.aborted = append(invocation.aborted, id.Label)
	}
	slices.Sort(invocation.aborted)
	if len(records) == 0 && len(summaries) == 0 {
		return invocation, nil
	}
	input := citarget.TargetReportInput{Commit: commit, Unit: unit, Configuration: citarget.ConfigurationKey(strings.Join(configurations, " ")), Invocation: filepath.Base(filepath.Clean(directory)), Records: records, Summaries: summaries}
	if len(caseFailures) > 0 {
		// Missing cases must not hide a known non-pass at the same commit.
		for i := range records {
			record := &records[i]
			if problem, bad := caseFailures[record.ID.Label]; bad {
				record.Cases = []citarget.Case{}
				if record.Status != "PASSED" {
					invocation.problems[problem].reportDetail = reportWithoutCases
				}
			}
		}
		for _, summary := range summaries {
			if problem, bad := caseFailures[summary.Label]; bad && summary.Status != "PASSED" {
				invocation.problems[problem].reportDetail = reportWithoutCases
			}
		}
	}
	batches, oversized, err := targetBatches(input)
	if err != nil {
		return bazelInvocation{}, err
	}
	for _, failure := range oversized {
		if problem, bad := caseFailures[failure.label]; bad {
			issue := &invocation.problems[problem]
			issue.err = fmt.Errorf("%v; %w", issue.err, failure.err)
			issue.reportDetail = failure.reportDetail
		} else {
			invocation.problems = append(invocation.problems, failure)
		}
	}
	withhold := func(label string) bool {
		problem, bad := caseFailures[label]
		return bad && invocation.problems[problem].reportDetail == ""
	}
	// Validate publishable batches before withholding targets with unreadable
	// cases. They cannot make contradictory Bazel evidence pass validation.
	invocation.batches = batches[:0]
	for _, batch := range batches {
		if err := citarget.ValidateReport(batch.Records, batch.Summaries); err != nil {
			return bazelInvocation{}, err
		}
		if len(caseFailures) > 0 {
			batch.Records = slices.DeleteFunc(batch.Records, func(record citarget.Record) bool { return withhold(record.ID.Label) })
			batch.Summaries = slices.DeleteFunc(batch.Summaries, func(summary citarget.Summary) bool { return withhold(summary.Label) })
		}
		if len(batch.Records) != 0 || len(batch.Summaries) != 0 {
			invocation.batches = append(invocation.batches, batch)
		}
	}
	return invocation, nil
}

type targetGroup struct {
	records      []citarget.Record
	summaries    []citarget.Summary
	bytes        int
	summaryBytes int
}

func fitsTargetBatch(available, elementBytes, records, summaries int) bool {
	return records <= citarget.MaxRecords && summaries <= citarget.MaxRecords &&
		elementBytes+max(records-1, 0)+max(summaries-1, 0) <= available
}

// A bounded projection must not turn a superseded failed attempt into a failure.
func (g *targetGroup) reduce(available int) (string, error) {
	if len(g.records) <= citarget.MaxRecords && len(g.summaries) <= citarget.MaxRecords &&
		slices.ContainsFunc(g.records, func(record citarget.Record) bool { return len(record.Cases) > 0 }) {
		g.bytes = g.summaryBytes
		for i := range g.records {
			g.records[i].Cases = []citarget.Case{}
			encoded, err := json.Marshal(g.records[i])
			if err != nil {
				return "", err
			}
			g.bytes += len(encoded)
		}
		if fitsTargetBatch(available, g.bytes, len(g.records), len(g.summaries)) {
			return reportWithoutCases, nil
		}
	}
	for i, summary := range g.summaries {
		if !bazelFailed(summary.Status) {
			continue
		}
		encoded, err := json.Marshal(summary)
		if err != nil {
			return "", err
		}
		if len(encoded) <= available {
			g.records, g.summaries, g.bytes = nil, g.summaries[i:i+1], len(encoded)
			return "so only the failing summary is reported; its records and cases were omitted", nil
		}
	}
	if !slices.ContainsFunc(g.records, func(record citarget.Record) bool { return bazelFailed(record.Status) }) {
		return "", nil
	}
	type runShard struct {
		configuration string
		run, shard    int
	}
	keyOf := func(record citarget.Record) runShard {
		return runShard{record.ID.Configuration.ID, record.ID.Run, record.ID.Shard}
	}
	latest := make(map[runShard]int)
	for _, record := range g.records {
		key := keyOf(record)
		latest[key] = max(latest[key], record.ID.Attempt)
	}
	for i, record := range g.records {
		if !bazelFailed(record.Status) || latest[keyOf(record)] != record.ID.Attempt {
			continue
		}
		record.Cases = []citarget.Case{}
		encoded, err := json.Marshal(record)
		if err != nil {
			return "", err
		}
		if len(encoded) <= available {
			g.records[i] = record
			g.records, g.summaries, g.bytes = g.records[i:i+1], nil, len(encoded)
			return "so only the final failed record is reported; other records, summaries, and cases were omitted", nil
		}
	}
	return "", nil
}

// Match the statuses Dispatch treats as failures in citarget's invocationOutcome.
func bazelFailed(status string) bool {
	switch status {
	case "FAILED", "TIMEOUT", "REMOTE_FAILURE", "INCOMPLETE", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING":
		return true
	default:
		return false
	}
}

// The receiver requires one row per (invocation, target), so do not split a target across batches.
func targetBatches(input citarget.TargetReportInput) ([]citarget.TargetReportInput, []targetProblem, error) {
	groups := map[string]*targetGroup{}
	var labels []string
	groupOf := func(label string) *targetGroup {
		if groups[label] == nil {
			groups[label] = &targetGroup{}
			labels = append(labels, label)
		}
		return groups[label]
	}
	for _, record := range input.Records {
		encoded, err := json.Marshal(record)
		if err != nil {
			return nil, nil, err
		}
		group := groupOf(record.ID.Label)
		group.records = append(group.records, record)
		group.bytes += len(encoded)
	}
	for _, summary := range input.Summaries {
		encoded, err := json.Marshal(summary)
		if err != nil {
			return nil, nil, err
		}
		group := groupOf(summary.Label)
		group.summaries = append(group.summaries, summary)
		group.bytes += len(encoded)
		group.summaryBytes += len(encoded)
	}
	slices.Sort(labels)
	frame := input
	frame.Records, frame.Summaries = []citarget.Record{}, []citarget.Summary{}
	encoded, err := json.Marshal(frame)
	if err != nil {
		return nil, nil, err
	}
	available := contracts.JSONRequestMaxBytes - len(encoded)
	var batches []citarget.TargetReportInput
	var oversized []targetProblem
	batch, elementBytes := frame, 0
	for _, label := range labels {
		group := groups[label]
		if !fitsTargetBatch(available, group.bytes, len(group.records), len(group.summaries)) {
			detail, err := group.reduce(available)
			if err != nil {
				return nil, nil, err
			}
			oversized = append(oversized, targetProblem{
				label:        label,
				err:          fmt.Errorf("target %s exceeds the %d-byte or %d-record atomic batch bound", label, contracts.JSONRequestMaxBytes, citarget.MaxRecords),
				reportDetail: detail,
			})
			if detail == "" {
				continue
			}
		}
		if !fitsTargetBatch(available, elementBytes+group.bytes, len(batch.Records)+len(group.records), len(batch.Summaries)+len(group.summaries)) {
			batches = append(batches, batch)
			batch, elementBytes = frame, 0
		}
		batch.Records = append(batch.Records, group.records...)
		batch.Summaries = append(batch.Summaries, group.summaries...)
		elementBytes += group.bytes
	}
	if len(batch.Records) > 0 || len(batch.Summaries) > 0 {
		batches = append(batches, batch)
	}
	return batches, oversized, nil
}

func capturedOutput(directory, uri string) ([]byte, error) {
	path, file := strings.CutPrefix(uri, "file://")
	if !file {
		return nil, fmt.Errorf("test output is not a captured file reference")
	}
	_, relative, present := strings.Cut(path, "/testlogs/")
	if !present || relative == "" || filepath.IsAbs(relative) || relative != filepath.Clean(relative) || strings.HasPrefix(relative, "../") {
		return nil, fmt.Errorf("test output has no safe captured testlogs path")
	}
	return os.ReadFile(filepath.Join(directory, "testlogs", relative))
}

func (c *bazelCases) read(kind string, event bazelEvent) ([]citarget.Case, error) {
	directory := c.directory
	var xmlData, logData, playwright []byte
	var harnessGo [][]byte
	for _, output := range event.Result.Outputs {
		var into *[]byte
		switch {
		case output.Name == "test.xml":
			into = &xmlData
		case output.Name == "test.log":
			into = &logData
		case output.Name == "test.outputs/playwright-report.json":
			into = &playwright
		case goCaseStream(output.Name):
			// A harness can save multiple streams in its own test attempt.
		default:
			continue
		}
		data, err := capturedOutput(directory, output.URI)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", output.Name, err)
		}
		if into == nil {
			harnessGo = append(harnessGo, data)
		} else {
			*into = data
		}
	}
	if playwright != nil {
		return playwrightCases(playwright)
	}
	id := *event.ID.Result
	id.Label = citarget.NormalizeLabel(id.Label)
	if caseFile, associated := c.goEvents[id]; associated {
		if caseFile != filepath.Base(caseFile) {
			return nil, fmt.Errorf("Go case association names no local file")
		}
		data, err := os.ReadFile(filepath.Join(directory, "cases", caseFile))
		if err != nil {
			return nil, err
		}
		return goCases(data, false)
	}
	if kind == "go_test rule" {
		return nil, fmt.Errorf("no case stream for this Go TestResult identity")
	}
	if len(harnessGo) > 0 {
		var cases []citarget.Case
		for _, stream := range harnessGo {
			read, err := goCases(stream, true)
			if err != nil {
				return nil, err
			}
			cases = append(cases, read...)
		}
		slices.SortStableFunc(cases, func(a, b citarget.Case) int { return strings.Compare(a.Name, b.Name) })
		return cases, nil
	}
	if xmlData != nil {
		cases, wrapper, err := junitCases(xmlData)
		if err != nil {
			return nil, err
		}
		if !wrapper {
			return cases, nil
		}
	}
	// A plain shell/build log legitimately has no cases. A recognizable
	// case-bearing runner without its structured output is a reporting error.
	if bytes.Contains(logData, []byte("(pass)")) || bytes.Contains(logData, []byte("(fail)")) || bytes.Contains(logData, []byte("=== RUN")) || playwrightRun.Match(logData) {
		return nil, fmt.Errorf("case-bearing runner output has no recognized structured case report")
	}
	return []citarget.Case{}, nil
}

var playwrightRun = regexp.MustCompile(`Running [0-9]+ tests?`)

func goCaseStream(name string) bool {
	switch name {
	case "test.outputs/go-test.jsonl", "test.outputs/formal-models.jsonl":
		return true
	default:
		file, ok := strings.CutPrefix(name, "test.outputs/forced-order-")
		return ok && strings.HasSuffix(file, ".jsonl") && !strings.ContainsRune(file, '/')
	}
}

type bazelCases struct {
	directory string
	goEvents  map[citarget.ResultID]string
}

// The first association of a result wins if a capture repeats it.
func readGoAssociations(path string) (map[citarget.ResultID]string, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Go result/case associations: %w", err)
	}
	defer file.Close()
	events := make(map[citarget.ResultID]string)
	decoder := json.NewDecoder(file)
	for {
		var association struct {
			ID     citarget.ResultID `json:"id"`
			Events string            `json:"events"`
		}
		err := decoder.Decode(&association)
		if err == io.EOF {
			return events, nil
		}
		if err != nil {
			return nil, fmt.Errorf("malformed Go result/case association: %w", err)
		}
		id := association.ID
		id.Label = citarget.NormalizeLabel(id.Label)
		if !citarget.ValidLabel(id.Label) || id.Configuration.ID == "" || id.Run < 1 || id.Shard < 1 || id.Attempt < 1 || strings.TrimSpace(association.Events) == "" {
			return nil, fmt.Errorf("malformed Go result/case association: want a complete test result identity and events filename")
		}
		if _, found := events[id]; !found {
			events[id] = association.Events
		}
	}
}

func goCases(data []byte, qualify bool) ([]citarget.Case, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("empty Go test event stream")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	states := map[string]string{}
	for {
		var event struct {
			Action  string
			Test    string
			Package string
		}
		err := decoder.Decode(&event)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("malformed Go test events: %w", err)
		}
		if event.Action == "" {
			return nil, fmt.Errorf("Go event has no Action")
		}
		if qualify && event.Test != "" && event.Package == "" {
			return nil, fmt.Errorf("Go harness event for %s has no package", event.Test)
		}
		status := event.Action
		switch status {
		case "run":
			status = "unfinished"
		case "pass", "fail", "skip":
		case "output", "pause", "cont", "bench", "attr", "artifacts":
			continue
		case "start", "build-output", "build-fail":
			if event.Test != "" {
				return nil, fmt.Errorf("Go package action %q names a test", status)
			}
			continue
		default:
			return nil, fmt.Errorf("unknown Go test action %q", event.Action)
		}
		if event.Test == "" {
			continue
		}
		name := event.Test
		if qualify {
			name = event.Package + " / " + name
		}
		states[name] = status
	}
	cases := make([]citarget.Case, 0, len(states))
	for name, status := range states {
		cases = append(cases, citarget.Case{Name: name, Status: status})
	}
	slices.SortFunc(cases, func(a, b citarget.Case) int { return strings.Compare(a.Name, b.Name) })
	return cases, nil
}

type junitSuite struct {
	Name   string       `xml:"name,attr"`
	Suites []junitSuite `xml:"testsuite"`
	Cases  []struct {
		Name    string    `xml:"name,attr"`
		Class   string    `xml:"classname,attr"`
		Status  string    `xml:"status,attr"`
		Failure *struct{} `xml:"failure"`
		Error   *struct{} `xml:"error"`
		Skipped *struct{} `xml:"skipped"`
	} `xml:"testcase"`
	Output string `xml:"system-out"`
}

func junitCases(data []byte) ([]citarget.Case, bool, error) {
	var root struct {
		Suites []junitSuite `xml:"testsuite"`
	}
	// Root testsuite and testsuites are both real JUnit formats. Decode the
	// element once, then its concrete root so anonymous fields do not collide.
	var element struct{ XMLName xml.Name }
	if err := xml.Unmarshal(data, &element); err != nil {
		return nil, false, fmt.Errorf("malformed JUnit XML: %w", err)
	}
	var suites []junitSuite
	switch element.XMLName.Local {
	case "testsuite":
		var suite junitSuite
		if err := xml.Unmarshal(data, &suite); err != nil {
			return nil, false, err
		}
		suites = []junitSuite{suite}
	case "testsuites":
		if err := xml.Unmarshal(data, &root); err != nil {
			return nil, false, err
		}
		suites = root.Suites
	default:
		return nil, false, fmt.Errorf("unrecognized test XML root %q", element.XMLName.Local)
	}
	var cases []citarget.Case
	wrapper := false
	var walk func(junitSuite, []string) error
	walk = func(suite junitSuite, path []string) error {
		if strings.Contains(suite.Output, "Generated test.log") {
			wrapper = true
			return nil
		}
		if suite.Name != "" {
			path = append(slices.Clone(path), suite.Name)
		}
		for _, test := range suite.Cases {
			if test.Name == "" {
				return fmt.Errorf("JUnit case has no exact identity")
			}
			identity := slices.Clone(path)
			if test.Class != "" && (len(identity) == 0 || identity[len(identity)-1] != test.Class) {
				identity = append(identity, test.Class)
			}
			identity = append(identity, test.Name)
			status := "pass"
			switch {
			case test.Failure != nil || test.Error != nil:
				status = "fail"
			case test.Skipped != nil || test.Status == "notrun" || test.Status == "disabled":
				status = "skip"
			}
			cases = append(cases, citarget.Case{Name: strings.Join(identity, " / "), Status: status})
		}
		for _, child := range suite.Suites {
			if err := walk(child, path); err != nil {
				return err
			}
		}
		return nil
	}
	for _, suite := range suites {
		if err := walk(suite, nil); err != nil {
			return nil, false, err
		}
	}
	return cases, wrapper && len(cases) == 0, nil
}

func playwrightCases(data []byte) ([]citarget.Case, error) {
	type result struct {
		Status string `json:"status"`
		Retry  int    `json:"retry"`
	}
	type test struct {
		Project  string   `json:"projectName"`
		Expected string   `json:"expectedStatus"`
		Results  []result `json:"results"`
	}
	type spec struct {
		Title string `json:"title"`
		Tests []test `json:"tests"`
	}
	type suite struct {
		Title  string            `json:"title"`
		Suites []json.RawMessage `json:"suites"`
		Specs  []spec            `json:"specs"`
	}
	var report struct {
		Suites []json.RawMessage `json:"suites"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, fmt.Errorf("malformed Playwright JSON: %w", err)
	}
	if report.Suites == nil {
		return nil, fmt.Errorf("Playwright report has no suites")
	}
	var cases []citarget.Case
	var walk func(json.RawMessage, []string) error
	walk = func(raw json.RawMessage, path []string) error {
		var current suite
		if err := json.Unmarshal(raw, &current); err != nil {
			return err
		}
		if current.Title != "" {
			path = append(slices.Clone(path), current.Title)
		}
		for _, row := range current.Specs {
			for _, test := range row.Tests {
				if row.Title == "" || test.Project == "" {
					return fmt.Errorf("Playwright case lacks its qualified project/title identity")
				}
				status := "unfinished"
				if len(test.Results) == 0 && test.Expected == "skipped" {
					status = "skip"
				}
				last := -1
				for _, attempt := range test.Results {
					if attempt.Retry >= last {
						last = attempt.Retry
						switch attempt.Status {
						case "passed":
							status = "pass"
						case "failed", "timedOut":
							status = "fail"
						case "skipped":
							status = "skip"
						case "interrupted":
							status = "unfinished"
						default:
							return fmt.Errorf("unknown Playwright case status %q", attempt.Status)
						}
					}
				}
				identity := append([]string{test.Project}, path...)
				identity = append(identity, row.Title)
				cases = append(cases, citarget.Case{Name: strings.Join(identity, " / "), Status: status})
			}
		}
		for _, child := range current.Suites {
			if err := walk(child, path); err != nil {
				return err
			}
		}
		return nil
	}
	for _, raw := range report.Suites {
		if err := walk(raw, nil); err != nil {
			return nil, err
		}
	}
	return cases, nil
}

// readSelectionFile binds each complete snapshot to the check run's head. Its
// explicit partition and producer identify selections, not test outcomes.
func readSelectionFile(path, commit string) ([]citarget.SelectionReportInput, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var snapshots []struct {
		citarget.SelectionReportInput
		// Presence matters: an explicit empty string means the plain set.
		Configuration *string `json:"configuration"`
	}
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&snapshots); err != nil {
		return nil, fmt.Errorf("read selection snapshot array: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("selection file has trailing or malformed JSON")
	}
	if len(snapshots) == 0 {
		return nil, fmt.Errorf("selection file must hold at least one complete snapshot")
	}
	inputs := make([]citarget.SelectionReportInput, 0, len(snapshots))
	seen := map[string]bool{}
	for index, snapshot := range snapshots {
		input := snapshot.SelectionReportInput
		if snapshot.Configuration == nil {
			return nil, fmt.Errorf("selection snapshot %d needs a configuration member (empty for plain)", index+1)
		}
		input.Configuration = citarget.ConfigurationKey(*snapshot.Configuration)
		if seen[input.Configuration] {
			return nil, fmt.Errorf("selection file repeats configuration %q", input.Configuration)
		}
		seen[input.Configuration] = true
		if input.Commit != "" && input.Commit != commit {
			return nil, fmt.Errorf("selection snapshot %d names another head than the verified check-run head", index+1)
		}
		input.Commit = commit
		if !commitid.Valid(input.TestedTree) || !commitid.Valid(input.Base) {
			return nil, fmt.Errorf("selection snapshot %d needs tested_tree and exact base", index+1)
		}
		if input.Universe == nil || input.Reached == nil || input.NotSelected == nil {
			return nil, fmt.Errorf("selection snapshot %d needs explicit universe, reached and not_selected arrays", index+1)
		}
		if input.Producer == nil || input.Producer.CheckRunID <= 0 {
			return nil, fmt.Errorf("selection snapshot %d names no producer check run: the targets job writes its own as producer.check_run_id", index+1)
		}
		if err := citarget.ValidateSelection(input.Universe, input.Reached, input.NotSelected); err != nil {
			return nil, fmt.Errorf("selection snapshot %d: %w", index+1, err)
		}
		inputs = append(inputs, input)
	}
	return inputs, nil
}

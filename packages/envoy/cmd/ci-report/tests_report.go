package main

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const testsUsage = `usage: ci-report tests prepare --input-dir <dir> --output-dir <fresh dir> [--commit <tested SHA>] [--mode <full|labels>]
       ci-report tests send --output-dir <dir> --project <key>`

func runTests(ctx context.Context, args []string, stderr io.Writer, client *http.Client) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stderr, testsUsage)
		return 0
	}
	if len(args) == 0 || (args[0] != "prepare" && args[0] != "send") {
		fmt.Fprintln(stderr, testsUsage)
		return 2
	}
	flags := flag.NewFlagSet("ci-report tests "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	output := flags.String("output-dir", "", "directory of the prepared test report")
	var input, commit, mode, project *string
	if args[0] == "prepare" {
		input = flags.String("input-dir", "", "directory of this run attempt's Bazel inputs")
		commit = flags.String("commit", "", "expected tested commit (default: checkout HEAD)")
		mode = flags.String("mode", "", "manual run mode")
	} else {
		project = flags.String("project", "", "Dispatch project key")
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stderr, testsUsage)
			return 0
		}
		say(stderr, "%s", err)
		return 2
	}
	if flags.NArg() != 0 || *output == "" || (input != nil && *input == "") || (project != nil && !runner.ValidProjectToken(*project)) {
		fmt.Fprintln(stderr, testsUsage)
		return 2
	}
	if input != nil {
		expected := *commit
		explicit := false
		flags.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "commit" })
		if !explicit {
			var err error
			expected, err = headCommit()
			if err != nil {
				say(stderr, "%s", err)
				return 2
			}
		}
		if err := prepareTestReport(*input, *output, expected, *mode, stderr); err != nil {
			say(stderr, "%s", err)
			return 2
		}
		return 0
	}
	if err := sendTestReport(ctx, client, *output, *project, stderr); err != nil {
		say(stderr, "%s", err)
		return 1
	}
	return 0
}

type testReportMeta struct {
	RunID      int64  `json:"run_id"`
	RunAttempt int    `json:"run_attempt"`
	Commit     string `json:"commit"`
}

type preparedTestReport struct {
	testReportMeta
	Repository string           `json:"repository"`
	RunKind    string           `json:"run_kind"`
	Tests      []reportTestCase `json:"tests"`
}

type reportTestCase struct {
	TestID  string            `json:"test_id"`
	Checks  []reportTestCheck `json:"checks"`
	Outcome string            `json:"outcome"`
}

type reportTestCheck struct {
	Issue    string `json:"issue"`
	Block    string `json:"block"`
	Revision int    `json:"revision"`
}

type reportEventFields struct {
	testReportMeta
	Event string `json:"event"`
	Ref   string `json:"ref"`
	SHA   string `json:"sha"`
	Mode  string `json:"mode"`
}

func prepareTestReport(input, output, expected, mode string, stderr io.Writer) error {
	if !commitid.Valid(expected) {
		return errors.New("--commit must name the expected tested commit: " + commitid.Words)
	}
	metaPath := filepath.Join(input, "meta.json")
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return err
	}
	var meta testReportMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return fmt.Errorf("%s: %w", metaPath, err)
	}
	runID, err := strconv.ParseInt(os.Getenv("GITHUB_RUN_ID"), 10, 64)
	if err != nil || runID <= 0 {
		return errors.New("GITHUB_RUN_ID must name a positive run")
	}
	attempt, err := strconv.ParseInt(os.Getenv("GITHUB_RUN_ATTEMPT"), 10, 32)
	if err != nil || attempt <= 0 {
		return errors.New("GITHUB_RUN_ATTEMPT must name a positive attempt")
	}
	if meta.RunID != runID {
		return fmt.Errorf("meta.json run_id %d does not match run %d", meta.RunID, runID)
	}
	if meta.RunAttempt != int(attempt) {
		return fmt.Errorf("meta.json run_attempt %d does not match attempt %d", meta.RunAttempt, attempt)
	}
	if !commitid.Valid(meta.Commit) {
		return errors.New("meta.json commit must name the tested commit: " + commitid.Words)
	}
	if meta.Commit != expected {
		return fmt.Errorf("meta.json commit does not match the expected tested commit: checkout %s, requested %s", meta.Commit, expected)
	}
	repo, event, ref, sha := os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_EVENT_NAME"), os.Getenv("GITHUB_REF"), os.Getenv("GITHUB_SHA")
	if !runner.ValidRepository(repo) {
		return errors.New("GITHUB_REPOSITORY must name owner/repository")
	}
	var kind string
	var manual *reportEventFields
	switch {
	case event == "pull_request":
		kind = "pull_request"
	case event == "push" && ref == "refs/heads/main":
		kind = "main"
	case event == "push" && strings.HasPrefix(ref, "refs/heads/automation/merge-bot/"):
		kind = "group"
	case event == "workflow_dispatch" && ref == "refs/heads/main":
		kind = "main"
		if mode != "full" && mode != "labels" {
			return errors.New("a manual run requires --mode full or --mode labels")
		}
		if !commitid.Valid(sha) {
			return errors.New("a manual run needs the GitHub event SHA in GITHUB_SHA")
		}
		manual = &reportEventFields{
			testReportMeta: testReportMeta{RunID: runID, RunAttempt: int(attempt), Commit: expected},
			Event:          event, Ref: ref, SHA: sha, Mode: mode,
		}
	default:
		return errors.New("only pull requests, staging pushes, and main pushes or manual runs report tests")
	}
	if event == "push" && sha != expected {
		return errors.New("GITHUB_SHA does not match the expected tested commit of this push")
	}

	tests, err := readTestInventory(filepath.Join(input, "inventory.xml"))
	if err != nil {
		return err
	}
	bepPath := filepath.Join(input, "bep.json")
	bep, err := os.Open(bepPath)
	if err != nil {
		return err
	}
	defer bep.Close()
	outcomes, complete, err := runner.ReadTestOutcomes(bep)
	if err != nil {
		return fmt.Errorf("%s: %w", bepPath, err)
	}
	if !complete {
		say(stderr, "Bazel event stream is incomplete; no test will be reported as passed")
	}
	for i := range tests {
		if outcome, ok := outcomes[tests[i].TestID]; ok {
			tests[i].Outcome = outcome
		}
	}
	if err := os.Mkdir(output, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	entries, err := os.ReadDir(output)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("%s is not a fresh output directory", output)
	}
	if manual != nil {
		dir := filepath.Join(output, "event-fields")
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
		if err := writePreparedJSON(filepath.Join(dir, "event-fields.json"), manual); err != nil {
			return err
		}
	}
	return writePreparedJSON(filepath.Join(output, "report.json"), preparedTestReport{meta, repo, kind, tests})
}

func writePreparedJSON(path string, value any) (resultErr error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = errors.Join(resultErr, f.Close())
		if resultErr != nil {
			resultErr = errors.Join(resultErr, os.Remove(path))
		}
	}()
	return json.NewEncoder(f).Encode(value)
}

const dispatchCheckTag = "dispatch-check:"

func parseReportCheck(value string) (reportTestCheck, error) {
	issue, tail, _ := strings.Cut(value, "#")
	block, version, _ := strings.Cut(tail, "@v")
	revision, err := strconv.ParseUint(version, 10, 31)
	if !text.IsIssueKey(issue) || block == "" || strings.ContainsAny(block, "#@") ||
		strings.ContainsFunc(block, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) || err != nil || revision == 0 {
		return reportTestCheck{}, fmt.Errorf("malformed tag %q; use dispatch-check:ISSUE-123#block@v17", dispatchCheckTag+value)
	}
	return reportTestCheck{Issue: issue, Block: block, Revision: int(revision)}, nil
}

type inventoryRule struct {
	Name  string `xml:"name,attr"`
	Lists []struct {
		Name   string `xml:"name,attr"`
		Values []struct {
			Value string `xml:"value,attr"`
		} `xml:"string"`
	} `xml:"list"`
}

func readTestInventory(path string) ([]reportTestCase, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	in := bufio.NewReader(f)
	var stream io.Reader = in
	// Bazel writes an XML 1.1 declaration; Go accepts only 1.0. The inventory's rule and tag
	// fields use XML 1.0 characters, which the decoder still checks.
	const declaration = `<?xml version="1.1"`
	if first, _ := in.Peek(len(declaration)); string(first) == declaration {
		_, _ = in.Discard(len(declaration))
		stream = io.MultiReader(strings.NewReader(`<?xml version="1.0"`), in)
	}
	tests, err := parseTestInventory(xml.NewDecoder(stream))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return tests, nil
}

func parseTestInventory(dec *xml.Decoder) ([]reportTestCase, error) {
	tests := make([]reportTestCase, 0)
	seen := make(map[string]struct{})
	inQuery, done := false, false
	for {
		token, err := dec.Token()
		if err == io.EOF && done {
			slices.SortFunc(tests, func(a, b reportTestCase) int { return strings.Compare(a.TestID, b.TestID) })
			return tests, nil
		}
		if err != nil {
			return nil, err
		}
		switch token := token.(type) {
		case xml.StartElement:
			if !inQuery && !done && token.Name.Local == "query" {
				inQuery = true
				continue
			}
			if !inQuery || token.Name.Local != "rule" {
				return nil, fmt.Errorf("unexpected <%s> in Bazel query XML", token.Name.Local)
			}
			var rule inventoryRule
			if err := dec.DecodeElement(&rule, &token); err != nil {
				return nil, err
			}
			test, err := inventoryTest(rule)
			if err != nil {
				return nil, err
			}
			if len(test.Checks) != 0 {
				if _, duplicate := seen[test.TestID]; duplicate {
					return nil, fmt.Errorf("inventory repeats test %q", test.TestID)
				}
				seen[test.TestID] = struct{}{}
				tests = append(tests, test)
			}
		case xml.EndElement:
			inQuery, done = false, true
		case xml.CharData:
			if strings.TrimSpace(string(token)) != "" {
				return nil, errors.New("unexpected text in Bazel query XML")
			}
		}
	}
}

func inventoryTest(rule inventoryRule) (reportTestCase, error) {
	test := reportTestCase{TestID: runner.NormalizeTestLabel(rule.Name), Outcome: "not_run"}
	manual := false
	for _, list := range rule.Lists {
		if list.Name != "tags" {
			continue
		}
		for _, tag := range list.Values {
			manual = manual || tag.Value == "manual"
			if value, tagged := strings.CutPrefix(tag.Value, dispatchCheckTag); tagged {
				check, err := parseReportCheck(value)
				if err != nil {
					return reportTestCase{}, fmt.Errorf("%s: %w", rule.Name, err)
				}
				if !slices.Contains(test.Checks, check) {
					test.Checks = append(test.Checks, check)
				}
			}
		}
	}
	if len(test.Checks) == 0 {
		return test, nil
	}
	if manual {
		return reportTestCase{}, fmt.Errorf("%s: a manual test must not carry dispatch-check tags", rule.Name)
	}
	if !strings.HasPrefix(test.TestID, "//") || len(test.TestID) == 2 || strings.ContainsFunc(test.TestID, unicode.IsSpace) {
		return reportTestCase{}, fmt.Errorf("inventory test %q must name a main-repository Bazel label", rule.Name)
	}
	return test, nil
}

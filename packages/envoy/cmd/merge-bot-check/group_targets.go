package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

type targetReport struct {
	Target        string       `json:"target"`
	Result        string       `json:"result"`
	Cached        bool         `json:"cached"`
	External      bool         `json:"external"`
	Cases         []testCase   `json:"cases"`
	Failure       string       `json:"failure,omitempty"`
	MissingOutput bool         `json:"missing_output,omitempty"`
	Members       []goalMember `json:"members"`
}

type selectionReport struct {
	Commit      string       `json:"commit"`
	Base        string       `json:"base"`
	Reached     []string     `json:"reached"`
	Universe    []string     `json:"universe"`
	NotSelected []string     `json:"not_selected"`
	Members     []goalMember `json:"members"`
}

type targetReportBatch struct {
	Run       string           `json:"run"`
	Commit    string           `json:"commit"`
	Reports   []targetReport   `json:"reports"`
	Selection *selectionReport `json:"selection"`
}

type groupTargetsRecord struct {
	Repo     string              `json:"repo"`
	Run      string              `json:"run"`
	Staging  *buildStaging       `json:"staging"`
	Push     *buildPush          `json:"push"`
	Group    *buildEvidence      `json:"group"`
	Query    []queryTarget       `json:"query"`
	QueryRun *queryRun           `json:"query_run"`
	Batches  []targetReportBatch `json:"batches"`
}

var testLogRun = regexp.MustCompile(`^(shard_[0-9]+_of_[0-9]+|run_[0-9]+_of_[0-9]+|shard_[0-9]+_of_[0-9]+_run_[0-9]+_of_[0-9]+)$`)

func testLogDir(label string) string {
	pkg, name, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	if pkg == "" {
		return "testlogs/" + name + "/"
	}
	return "testlogs/" + pkg + "/" + name + "/"
}

func testXMLLabel(object string, labels []string) (string, bool) {
	for _, label := range labels {
		middle, ok := strings.CutPrefix(object, testLogDir(label))
		if !ok {
			continue
		}
		if middle == "test.xml" {
			return label, true
		}
		if run, ok := strings.CutSuffix(middle, "/test.xml"); ok && testLogRun.MatchString(run) {
			return label, true
		}
	}
	return "", false
}

func junitCases(b []byte) ([]testCase, error) {
	decoder := xml.NewDecoder(bytes.NewReader(b))
	cases := []testCase{}
	element := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			if !element {
				return nil, errors.New("test.xml is empty or holds no XML element")
			}
			return cases, nil
		}
		if err != nil {
			return nil, errors.New("test.xml is not XML")
		}
		start, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		element = true
		if start.Name.Local != "testcase" {
			continue
		}
		var c struct {
			Name    string    `xml:"name,attr"`
			Class   string    `xml:"classname,attr"`
			Failure *struct{} `xml:"failure"`
			Error   *struct{} `xml:"error"`
			Skipped *struct{} `xml:"skipped"`
		}
		if err := decoder.DecodeElement(&c, &start); err != nil {
			return nil, errors.New("test.xml holds an unreadable testcase")
		}
		name := c.Name
		if c.Class != "" {
			name = c.Class + "." + c.Name
		}
		status := "PASSED"
		switch {
		case c.Failure != nil || c.Error != nil:
			status = "FAILED"
		case c.Skipped != nil:
			status = "SKIPPED"
		}
		cases = append(cases, testCase{Name: name, Status: status})
	}
}

func collectGroupTargets(ctx context.Context, c *apiClient, o options, r *groupTargetsRecord) error {
	r.Repo, r.Run = o.repo, o.buildRun
	id, err := parseBuildRun(o.buildRun)
	if err != nil {
		return err
	}
	if o.queryFile != "" {
		if r.Query, err = readQueryFile(o.queryFile); err != nil {
			return err
		}
	}
	if o.queryRun != "" {
		if r.QueryRun, err = readQueryRun(o.queryRun); err != nil {
			return err
		}
	}
	if r.Staging, r.Push, err = c.readBuildRun(ctx, o.repo, id); err != nil {
		return err
	}
	r.Staging.MainRuns = nil
	if r.Push.Build == nil {
		return fmt.Errorf("push %d of staging %s carries no build-service run", id.N, id.Staging)
	}
	r.Group = &buildEvidence{}
	if err := readBuildEvidence(ctx, o.runner(), o, r.Staging.StartedAt, r.Push.Build, evidenceReads{testXML: true}, r.Group); err != nil {
		return err
	}
	r.Batches, err = dispatchList[targetReportBatch](ctx, c, "merge-bot/target-reports", url.Values{"repo": {o.repo}, "commit": {r.Staging.SHA}}, "batches")
	return err
}

type targetEvidence struct {
	test    bepTest
	failure string
	cases   []testCase
	xml     bool
}

func groupTargetEvidence(parts []buildPartRead) map[string]targetEvidence {
	evidence := map[string]targetEvidence{}
	for _, part := range parts {
		for label, test := range part.BEP.Tests {
			e := evidence[label]
			if e.test.Status == "" || e.test.Status == "PASSED" {
				e.test.Status = test.Status
			}
			e.test.Ran, e.test.Cached = e.test.Ran || test.Ran, e.test.Cached || test.Cached
			evidence[label] = e
		}
		for label, failure := range part.BEP.Failed {
			e := evidence[label]
			e.failure = failure
			evidence[label] = e
		}
		for label, cases := range part.TestXML {
			e := evidence[label]
			e.cases, e.xml = append(e.cases, cases...), true
			evidence[label] = e
		}
	}
	return evidence
}

func sortedCases(cases []testCase) []testCase {
	return slices.SortedFunc(slices.Values(cases), func(a, b testCase) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Status, b.Status))
	})
}

func checkGroupTargets(r *groupTargetsRecord, _ options) result {
	var out result
	if r.Staging == nil || r.Push == nil || r.Push.Build == nil || r.Group == nil {
		out.unread("the build-service run %s was not read", r.Run)
		return out
	}
	if result := r.Push.Build.Result; result == nil || (result.Outcome != "passed" && result.Outcome != "failed") {
		out.unread("Dispatch accepted no result of the run %s", r.Run)
		return out
	}
	if !checkQueryList(&out, r.QueryRun, r.Query, r.Staging.SHA, "no list of the test targets of //... at the staging commit was given (--query-file)") {
		return out
	}
	var tests []queryTarget
	for _, target := range r.Query {
		if target.test() && !target.manual() {
			tests = append(tests, target)
		}
	}
	if len(tests) == 0 {
		out.unread("no list of the test targets of //... at the staging commit was given (--query-file)")
		return out
	}
	if len(r.Group.Parts) == 0 {
		out.unread("the run holds no part result")
		return out
	}
	for _, part := range r.Group.Parts {
		if part.BEP == nil || !part.BEP.Complete || part.TestXML == nil {
			out.unread("part %s's BEP and test.xml files were not read whole", part.Job)
			return out
		}
	}
	if r.Batches == nil {
		out.unread("the target reports at the staging commit %s were not read", r.Staging.SHA)
		return out
	}
	for _, batch := range r.Batches {
		if batch.Run != r.Run {
			out.fail("target reports at the staging commit %s belong to run %s, not the run %s that Dispatch accepted", r.Staging.SHA, batch.Run, r.Run)
		}
	}
	i := slices.IndexFunc(r.Batches, func(b targetReportBatch) bool { return b.Run == r.Run })
	if i < 0 {
		if len(r.Batches) == 0 {
			out.unread("Dispatch holds no target reports at the staging commit %s", r.Staging.SHA)
		}
		return out
	}
	batch := r.Batches[i]
	if batch.Commit != r.Staging.SHA {
		out.fail("the batch of run %s names commit %q, not the staging commit %s", r.Run, batch.Commit, r.Staging.SHA)
	}
	out.summary = append(out.summary, fmt.Sprintf("run %s: %d test targets of //..., %d reports at %s", r.Run, len(tests), len(batch.Reports), r.Staging.SHA))
	listed := make([]string, len(tests))
	for i, target := range tests {
		listed[i] = target.Label
	}
	slices.Sort(listed)
	if batch.Selection == nil {
		out.unread("the run's selection report was not read")
	} else if reached := slices.Compact(slices.Sorted(slices.Values(batch.Selection.Reached))); !slices.Equal(reached, listed) {
		out.fail("the selection report's reached set (%d targets) differs from the check's list of the test targets of //... (%d targets)", len(reached), len(listed))
	}
	evidence := groupTargetEvidence(r.Group.Parts)
	for _, target := range tests {
		reports := slices.DeleteFunc(slices.Clone(batch.Reports), func(t targetReport) bool { return t.Target != target.Label })
		if len(reports) == 0 {
			out.fail("%s, a test target of //..., has no report at the staging commit %s", target.Label, r.Staging.SHA)
			continue
		}
		checkReportMembers(&out, target.Label, r.Staging.Members, reports)
		external := slices.Contains(target.Tags, "external")
		for _, report := range reports {
			if report.External != external {
				out.fail("%s: the report's external field is %t, but the target's tags give %t", target.Label, report.External, external)
			}
			checkTargetReport(&out, target.Label, report, evidence[target.Label])
		}
	}
	return out
}

func checkReportMembers(out *result, label string, members []goalMember, reports []targetReport) {
	for _, report := range reports {
		if len(report.Members) == 0 {
			out.fail("a report of %s names no member", label)
		}
		for _, m := range report.Members {
			i := slices.IndexFunc(members, func(s goalMember) bool { return s.Number == m.Number })
			switch {
			case i < 0:
				out.fail("a report of %s names #%d, which is not a member of the staging", label, m.Number)
			case members[i].Head != m.Head:
				out.fail("a report of %s names #%d at %s, but the staging holds it at %s", label, m.Number, m.Head, members[i].Head)
			}
		}
	}
	for _, m := range members {
		named := func(t targetReport) bool {
			return slices.ContainsFunc(t.Members, func(n goalMember) bool { return n.Number == m.Number && n.Head == m.Head })
		}
		if !slices.ContainsFunc(reports, named) {
			out.fail("%s has no report for member #%d at %s", label, m.Number, m.Head)
		}
	}
}

func checkTargetReport(out *result, label string, report targetReport, e targetEvidence) {
	ranOrCached := e.test.Ran || e.test.Cached
	switch {
	case !ranOrCached && e.failure != "":
		switch {
		case report.Result != "" || len(report.Cases) > 0:
			out.fail("%s: a target that %q kept from running is reported as %q with %d cases", label, e.failure, strings.ToLower(report.Result), len(report.Cases))
		case report.Failure != e.failure:
			out.fail("%s: the report names the failure %q, not the BEP's %q", label, report.Failure, e.failure)
		}
	case !ranOrCached || !e.xml:
		if report.Result != "" {
			out.fail("%s: its output is missing, but its report holds the result %s, which proves a check", label, strings.ToLower(report.Result))
		}
		if !report.MissingOutput {
			out.fail("%s: its output is missing, but its report's missing_output is false", label)
		}
	default:
		cached := e.test.Cached && !e.test.Ran
		switch {
		case report.Result == "PASSED" && e.test.Status != "PASSED":
			out.fail("%s: the report says it passed, but its BEP shows %s", label, strings.ToLower(e.test.Status))
		case report.Result != e.test.Status:
			out.fail("%s: the report's result %q differs from the BEP's %q", label, strings.ToLower(report.Result), strings.ToLower(e.test.Status))
		}
		if report.Cached != cached {
			out.fail("%s: the report's cache flag %t differs from the BEP's %t", label, report.Cached, cached)
		}
		if !slices.Equal(sortedCases(report.Cases), sortedCases(e.cases)) {
			source := "test.xml"
			if cached {
				source = "cached test.xml"
			}
			out.fail("%s: the report's test cases differ from its %s", label, source)
		}
	}
}

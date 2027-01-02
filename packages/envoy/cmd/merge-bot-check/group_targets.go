package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

func groupTargetsCommand() subcommand {
	command := newSubcommand("group-targets", "Checks the target reports of an accepted build-service run against its Bazel events, test.xml files, independent query and staged pull request heads.", collectGroupTargets, checkGroupTargets)
	command.flags = func(fs *flag.FlagSet, o *options) { buildEvidenceFlags(fs, o, "build-run") }
	command.liveOnlyFlags = []string{"query-file", "query-run"}
	command.liveArgs = func(o *options, _ *flag.FlagSet) error { return buildRunArguments(*o) }
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		return validateBuildEvidenceReplay(o, fs, "build-run")
	}
	command.decodeReplay = decodeBuildReplay[groupTargetsRecord]
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		r := data.(*groupTargetsRecord)
		return prepareBuildReplay(o, fs, map[string]*string{"repo": &r.Repo, "build-run": &r.Run, "objects": &r.Objects})
	}
	return command
}

type targetReport = dispatchTargetReport
type targetReportBatch = dispatchTargetBatch

type groupTargetsRecord struct {
	Repo     string              `json:"repo"`
	Run      string              `json:"run"`
	Objects  string              `json:"objects,omitempty"`
	Staging  *buildStaging       `json:"staging"`
	Push     *buildPush          `json:"push"`
	Group    *buildEvidence      `json:"group"`
	Query    []queryTarget       `json:"query"`
	QueryRun *queryRun           `json:"query_run"`
	Batches  []targetReportBatch `json:"batches"`
}

var testLogRun = regexp.MustCompile(`^(?:shard_([1-9][0-9]*)_of_([1-9][0-9]*)(?:_|$))?(?:run_([1-9][0-9]*)_of_([1-9][0-9]*))?$`)

func testLogDir(label string) string {
	pkg, name, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	if pkg == "" {
		return "testlogs/" + name + "/"
	}
	return "testlogs/" + pkg + "/" + name + "/"
}

type xmlPosition struct{ run, shard int }

func testXMLPosition(dir string) (xmlPosition, bool) {
	position := xmlPosition{run: 1, shard: 1}
	match := testLogRun.FindStringSubmatch(dir)
	if match == nil || strings.HasSuffix(dir, "_") {
		return position, false
	}
	for i, index := range []*int{&position.shard, &position.run} {
		raw := match[1+i*2]
		if raw == "" {
			continue
		}
		value, err := strconv.Atoi(raw)
		total, totalErr := strconv.Atoi(match[2+i*2])
		if err != nil || totalErr != nil || value > total {
			return position, false
		}
		*index = value
	}
	return position, true
}

func readBuildTestXML(positions map[string][]testPosition, objects map[string]buildObject, fetch func(buildObject) ([]byte, error)) (map[string][]testCase, error) {
	roots := make(map[string]string, len(positions))
	for target := range positions {
		dir := strings.TrimSuffix(testLogDir(target), "/")
		if !strings.HasPrefix(dir, "testlogs/") || dir != path.Clean(dir) || strings.ContainsAny(dir, "#*?[]\\\r\n") {
			return nil, fmt.Errorf("BEP target %q has no safe testlogs path", target)
		}
		roots[dir] = target
	}
	files := make(map[string]map[xmlPosition]buildObject)
	for _, name := range slices.Sorted(maps.Keys(objects)) {
		if !strings.HasPrefix(name, "testlogs/") || path.Base(name) != "test.xml" {
			continue
		}
		dir := path.Dir(name)
		target := roots[dir]
		position := xmlPosition{run: 1, shard: 1}
		if parsed, ok := testXMLPosition(path.Base(dir)); ok && roots[path.Dir(dir)] != "" {
			if target != "" {
				return nil, fmt.Errorf("test.xml %s belongs to two targets", name)
			}
			target, position = roots[path.Dir(dir)], parsed
		}
		if !slices.ContainsFunc(positions[target], func(p testPosition) bool {
			return p.Run == position.run && p.Shard == position.shard
		}) {
			return nil, fmt.Errorf("test.xml %s names no test position in the BEP", name)
		}
		if files[target] == nil {
			files[target] = map[xmlPosition]buildObject{}
		}
		if _, repeated := files[target][position]; repeated || name != path.Clean(name) {
			return nil, fmt.Errorf("test.xml %s has a repeated or invalid path", name)
		}
		files[target][position] = objects[name]
	}
	read := map[string][]testCase{}
	for _, target := range slices.Sorted(maps.Keys(positions)) {
		xml, g := readJUnitPositions("test.xml", target, positions[target], func(p testPosition) bool {
			_, exists := files[target][xmlPosition{p.Run, p.Shard}]
			return exists
		}, func(p testPosition) ([]byte, error) { return fetch(files[target][xmlPosition{p.Run, p.Shard}]) })
		if len(g) != 0 {
			return nil, buildReadError(g)
		}
		if len(xml.Missing) != 0 {
			continue
		}
		cases := make([]testCase, 0, len(xml.Cases))
		for _, c := range xml.Cases {
			name := c.Name
			if c.Class != "" {
				name = c.Class + "." + c.Name
			}
			cases = append(cases, testCase{Name: name, Status: c.Status})
		}
		read[target] = cases
	}
	return read, nil
}

func collectGroupTargets(ctx context.Context, c *apiClient, o options, r *groupTargetsRecord) error {
	r.Repo, r.Run, r.Objects = o.repo, o.buildRun, o.objects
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
		if r.QueryRun, err = readBuildQueryRun(o.queryRun); err != nil {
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
	raw, err := c.dispatchTargetReportsRaw(ctx, o.repo, r.Staging.SHA)
	if err != nil {
		return err
	}
	var g gaps
	r.Batches, g = readTargetReports("Dispatch target reports", raw)
	if len(g) != 0 {
		return buildReadError(g)
	}
	return nil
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
	if !checkBuildRunIdentity(&out, r.Repo, r.Run, r.Staging, r.Push) {
		return out
	}
	if r.Staging.Tester != "build" {
		out.unread("staging %s was tested by %q", r.Staging.ID, r.Staging.Tester)
		return out
	}
	if result := r.Push.Build.Result; result == nil || (result.Outcome != "passed" && result.Outcome != "failed") {
		out.unread("Dispatch accepted no result of the run %s", r.Run)
		return out
	}
	if !checkQueryList(&out, r.QueryRun, r.Query, r.Staging.SHA, "no list of //... at the staging commit was given (--query-file)") {
		return out
	}
	checkSuiteLabels(&out, r.Query)
	tests := queryTests(r.Query)
	if len(tests) == 0 {
		out.unread("no list of //... at the staging commit was given (--query-file)")
		return out
	}
	if len(r.Group.Parts) == 0 {
		out.unread("the run holds no part result")
		return out
	}
	for _, part := range r.Group.Parts {
		if !testedNothing(part) && (part.BEP == nil || !part.BEP.Complete || part.TestXML == nil) {
			out.unread("part %s's BEP and test.xml files were not read whole", part.Job)
			return out
		}
	}
	checkPartJobs(&out, "the run", r.Push.Build, r.Group.Parts)
	for _, part := range r.Group.Parts {
		if !testedNothing(part) && (part.BEP.Commit != r.Staging.SHA || part.BEP.Base != r.Staging.BaseSHA) {
			out.fail("part %s's BEP names commit %s and base %s, expected %s and %s", part.Job, part.BEP.Commit, part.BEP.Base, r.Staging.SHA, r.Staging.BaseSHA)
		}
	}
	checkTargetBatches(&out, r.Run, r.Staging, tests, r.Group.Parts, r.Batches)
	return out
}

// checkTargetBatches checks the target reports Dispatch holds at the staging commit for the run:
// one batch of the run, a selection whose reached set is the list of test targets, and a report of
// each test target for each member that agrees with the parts' Bazel events and test.xml files.
func checkTargetBatches(out *result, run string, staging *buildStaging, tests []queryTarget, parts []buildPartRead, batches []targetReportBatch) {
	if batches == nil {
		out.unread("the target reports at the staging commit %s were not read", staging.SHA)
		return
	}
	for _, batch := range batches {
		if batch.Run != run {
			out.fail("target reports at the staging commit %s belong to run %s, not the run %s that Dispatch accepted", staging.SHA, batch.Run, run)
		}
	}
	i := slices.IndexFunc(batches, func(b targetReportBatch) bool { return b.Run == run })
	if i < 0 {
		if len(batches) == 0 {
			out.unread("Dispatch holds no target reports at the staging commit %s", staging.SHA)
		}
		return
	}
	if _, g := uniqueBy("batches", batches, func(batch targetReportBatch) string { return batch.Run }); len(g) != 0 {
		g.from("the target reports").report(out)
		return
	}
	batch := batches[i]
	if batch.Commit != staging.SHA {
		out.fail("the batch of run %s names commit %q, not the staging commit %s", run, batch.Commit, staging.SHA)
	}
	out.summary = append(out.summary, fmt.Sprintf("run %s: %d test targets of //..., %d reports at %s", run, len(tests), len(batch.Reports), staging.SHA))
	listed := make([]string, len(tests))
	for i, target := range tests {
		listed[i] = target.Label
	}
	slices.Sort(listed)
	if batch.Selection == nil {
		out.unread("the run's selection report was not read")
	} else {
		selection := batch.Selection
		if reached := slices.Sorted(slices.Values(selection.Reached)); !slices.Equal(reached, listed) {
			out.fail("the selection report's reached set (%d targets) differs from the check's list of the test targets of //... (%d targets)", len(reached), len(listed))
		}
		if selection.Commit != staging.SHA || selection.Base != staging.BaseSHA {
			out.fail("the selection report names a different staging commit or base")
		}
		checkReportMembers(out, "the selection", staging.Members, []targetReport{{Members: selection.Members}})
	}
	evidence := groupTargetEvidence(parts)
	for _, target := range tests {
		reports := slices.DeleteFunc(slices.Clone(batch.Reports), func(t targetReport) bool { return t.Target != target.Label })
		if len(reports) == 0 {
			out.fail("%s, a test target of //..., has no report at the staging commit %s", target.Label, staging.SHA)
			continue
		}
		checkReportMembers(out, target.Label, staging.Members, reports)
		external := slices.Contains(target.Tags, "external")
		for _, report := range reports {
			if report.External != external {
				out.fail("%s: the report's external field is %t, but the target's tags give %t", target.Label, report.External, external)
			}
			checkTargetReport(out, target.Label, report, evidence[target.Label])
		}
	}
}

// queryTests returns the test targets the planner asks for (mergebot/build_command/common.sh):
// those of //... not tagged manual and those a test_suite names, manual ones included.
// buildTargetBatch (mergebot/build_target_reports.go) reaches and reports each planned test.
func queryTests(query []queryTarget) []queryTarget {
	named, _ := suiteTests(query)
	var tests []queryTarget
	for _, target := range query {
		if _, byName := named[target.Label]; target.test() && (!target.manual() || byName) {
			tests = append(tests, target)
		}
	}
	return tests
}

func checkReportMembers(out *result, label string, members []goalMember, reports []targetReport) {
	for _, report := range reports {
		if len(report.Members) == 0 {
			out.fail("a report of %s names no member", label)
		}
		times := map[int]int{}
		for _, m := range report.Members {
			times[m.Number]++
			i := slices.IndexFunc(members, func(s goalMember) bool { return s.Number == m.Number })
			switch {
			case i < 0:
				out.fail("a report of %s names #%d, which is not a member of the staging", label, m.Number)
			case members[i].Head != m.Head:
				out.fail("a report of %s names #%d at %s, but the staging holds it at %s", label, m.Number, m.Head, members[i].Head)
			}
		}
		for _, number := range slices.Sorted(maps.Keys(times)) {
			if times[number] > 1 {
				out.fail("a report of %s names #%d %d times", label, number, times[number])
			}
		}
	}
	for _, m := range members {
		named := func(t targetReport) bool {
			return slices.ContainsFunc(t.Members, func(n dispatchReportMember) bool { return n.Number == m.Number && n.Head == m.Head })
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
		case report.Result != "" || len(report.Cases) > 0 || report.Cached || report.MissingOutput:
			out.fail("%s: a target that %q kept from running is reported as %q with %d cases", label, e.failure, strings.ToLower(report.Result), len(report.Cases))
		case report.Failure != e.failure:
			out.fail("%s: the report names the failure %q, not the BEP's %q", label, report.Failure, e.failure)
		}
	case !ranOrCached || !e.xml:
		if report.Result != "" {
			out.fail("%s: its output is missing, but its report holds the result %s, which proves a check", label, strings.ToLower(report.Result))
		}
		if report.Result == "" && (len(report.Cases) > 0 || report.Cached || report.Failure != "") {
			out.fail("%s: missing output reports cases, a cache hit or a failure", label)
		}
		if !report.MissingOutput {
			out.fail("%s: its output is missing, but its report's missing_output is false", label)
		}
	default:
		cached := e.test.Cached && !e.test.Ran
		if report.MissingOutput || report.Failure != "" {
			out.fail("%s: a test with readable output reports missing output or a blocking failure", label)
		}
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

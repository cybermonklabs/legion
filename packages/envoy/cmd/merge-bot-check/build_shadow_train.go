package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

func trainFailedLabels(part shadowTrainPart) []string {
	if part.BEP == nil || part.Exit == nil || *part.Exit != 1 && *part.Exit != 3 {
		return bepFailedLabels(part.BEP)
	}
	return notPassedLabels(part.BEP)
}

func checkShadowTrain(out *result, r *buildShadowRecord, a *shadowAnalysis, base shadowBase, queries shadowQueryJudge) {
	stop := false
	for _, part := range r.Train {
		if part.ReadError != "" {
			out.unread("train run %s was not read: %s", part.URL, part.ReadError)
			tested := []string{part.Commit}
			if part.BEP != nil && part.BEP.Commit != part.Commit {
				tested = append(tested, part.BEP.Commit)
			}
			for _, commit := range tested {
				if commit != "" && commit != a.s.SHA {
					out.fail("train run %s tested %s, not the staging commit %s", part.URL, commit, a.s.SHA)
				}
			}
			stop = true
			continue
		}
		switch {
		case part.Commit == "":
			out.unread("train part %s names no commit", part.URL)
			stop = true
		case part.Commit != a.s.SHA:
			out.fail("train run %s tested %s, not the staging commit %s", part.URL, part.Commit, a.s.SHA)
			stop = true
		}
		switch {
		case part.BEP == nil || part.BEP.Commit == part.Commit && part.Commit != "":
		case part.BEP.Commit == "":
			out.unread("train part %s: its BEP names no commit", part.URL)
			stop = true
		case part.BEP.Commit != a.s.SHA:
			out.fail("train run %s tested %s, not the staging commit %s", part.URL, part.BEP.Commit, a.s.SHA)
			stop = true
		}
	}
	if stop || !queries.usable(out, a.s.SHA, r.GroupQuery, r.GroupQueryRun, r.GroupQueryError) {
		return
	}
	tests := queryTests(r.GroupQuery)
	isTest := map[string]bool{}
	for _, t := range tests {
		isTest[t.Label] = true
	}
	for _, part := range r.Train {
		for _, label := range part.Labels {
			if !isTest[label] {
				out.fail("train part %s names %s, which is not a test of //... at the staging commit", part.URL, label)
			}
		}
	}
	undeclared := false
	for _, part := range r.Train {
		if part.BEP == nil || !part.BEP.Complete {
			continue
		}
		results := bepStatuses(part.BEP)
		for _, label := range slices.Sorted(maps.Keys(results)) {
			if !slices.Contains(part.Labels, label) {
				out.fail("train part %s has a result for %s, which it does not declare", part.URL, label)
				undeclared = true
			}
		}
		for _, label := range part.Labels {
			if _, result := results[label]; isTest[label] && !result {
				out.fail("train part %s has no result for its %s", part.URL, label)
				undeclared = true
			}
		}
	}
	if undeclared {
		return
	}
	noResult := false
	for _, part := range r.Train {
		failed := trainFailedLabels(part)
		switch {
		case part.Exit == nil:
			out.unread("train part %s records no exit, so it has no result", part.URL)
		case part.BEP == nil || !part.BEP.Complete || *part.Exit != 0 && *part.Exit != 1 && *part.Exit != 3:
			out.unread("train part %s ended with exit %d and no result", part.URL, *part.Exit)
		case part.BEP.Exit == nil:
			out.unread("train part %s: its BEP records no exit, so it has no result", part.URL)
		case *part.BEP.Exit != *part.Exit:
			out.unread("train part %s: its run record gives exit %d, but its BEP ends with exit %d, so it has no result", part.URL, *part.Exit, *part.BEP.Exit)
		case *part.Exit == 0 && len(failed) > 0:
			out.unread("train part %s exited 0, but its BEP gives %s status %s", part.URL, failed[0], bepStatus(part.BEP, failed[0]))
		case *part.Exit != 0 && len(failed) == 0:
			out.unread("train part %s exited %d, but its BEP gives no failed target", part.URL, *part.Exit)
		default:
			continue
		}
		noResult = true
	}
	if noResult {
		return
	}
	where := map[string][]string{}
	status := map[string]string{}
	for _, part := range r.Train {
		for label, s := range bepStatuses(part.BEP) {
			where[label] = append(where[label], part.URL)
			status[label] = s
		}
	}
	duplicate := false
	for _, label := range slices.Sorted(maps.Keys(where)) {
		if len(where[label]) > 1 {
			out.fail("the train's full run has results of %s in %d parts", label, len(where[label]))
			duplicate = true
		}
	}
	if duplicate {
		return
	}
	for _, part := range r.Train {
		for _, filter := range part.BEP.SizeFilters {
			out.fail("the train's full run: part %s's Bazel command holds the size filter --test_size_filters=%s", part.URL, filter)
		}
	}
	for _, t := range tests {
		if len(where[t.Label]) == 0 {
			out.unread("the train's full run: no read part tested %s, a test of //...; a --train-run may be missing", t.Label)
			return
		}
	}
	var trainFailed []string
	records := map[string][]string{}
	missing := false
	for _, part := range r.Train {
		for _, label := range trainFailedLabels(part) {
			trainFailed = append(trainFailed, label)
			if status[label] != "FAILED" {
				continue
			}
			if len(part.BEP.Tests[label].Attempts) == 0 {
				out.unread("train part %s: its recorded BEP holds no attempts of %s, so the check cannot tell whether %s has failure records", part.URL, label, label)
				missing = true
				continue
			}
			if why := recordless(label, part.BEP.Tests[label]); why != "" {
				out.summary = append(out.summary, fmt.Sprintf("train part %s: its BEP %s, so, like the bot's writer, the check reads no failure records of %s", part.URL, why, label))
				continue
			}
			read, ok := part.Records[label]
			if !ok {
				out.unread("train part %s has no test.log of failed test %s", part.URL, label)
				missing = true
				continue
			}
			records[label] = read
		}
	}
	if missing || !base.known && len(trainFailed) > 0 {
		return
	}
	slices.Sort(trainFailed)
	var newFailures []string
	trainMatch := map[string]bool{}
	for _, label := range trainFailed {
		if base.trainMatches(label, status[label], records[label]) {
			trainMatch[label] = true
		} else {
			newFailures = append(newFailures, label)
		}
	}
	trainVerdict := "passed"
	if len(newFailures) > 0 {
		trainVerdict = "failed"
	}
	counted := base.trainWhy == "" || len(trainFailed) == 0
	if counted {
		out.summary = append(out.summary, fmt.Sprintf("the train's full run gives %s: new failures %s", trainVerdict, joinedOrNone(newFailures)))
	} else {
		out.unread("%s", base.trainWhy)
	}
	rows := map[string]bool{}
	for _, labels := range [][]string{a.firstFailed, slices.Collect(maps.Keys(a.secondStatus)), trainFailed} {
		for _, label := range labels {
			rows[label] = true
		}
	}
	or := func(s string) string { return cmp.Or(strings.ToLower(s), "not run") }
	for _, label := range slices.Sorted(maps.Keys(rows)) {
		match := "no"
		if a.firstMatch[label] || trainMatch[label] {
			match = "yes"
		}
		out.summary = append(out.summary, fmt.Sprintf("%s: first run %s, second run %s, train %s, base match %s", label, or(a.firstStatus[label]), or(a.secondStatus[label]), or(status[label]), match))
	}
	if !counted || a.verdict == "" {
		return
	}
	if a.verdict != trainVerdict {
		out.fail("the bot gave group %s %s, but the train's full run gives %s: new failures %s", a.s.ID, a.verdict, trainVerdict, joinedOrNone(newFailures))
		return
	}
	if !a.leftKnown {
		return
	}
	var differ []string
	if only := shadowLabelsLess(a.left, newFailures); len(only) > 0 {
		differ = append(differ, strings.Join(only, ", ")+" only after the second run")
	}
	if only := shadowLabelsLess(newFailures, a.left); len(only) > 0 {
		differ = append(differ, strings.Join(only, ", ")+" only in the train's full run")
	}
	if len(differ) > 0 {
		out.fail("the failed tests left after the second run of staging %s differ from the train's new failures: %s", a.s.ID, strings.Join(differ, "; "))
	}
}

func shadowLabelsLess(a, b []string) []string {
	return slices.DeleteFunc(slices.Clone(a), func(label string) bool { return slices.Contains(b, label) })
}

type trainRunRecord struct {
	TestRun *struct {
		Commit   string   `json:"commit"`
		Labels   []string `json:"labels"`
		Exit     *int     `json:"exit"`
		Evidence *struct {
			Object string `json:"object"`
			SHA256 string `json:"sha256"`
		} `json:"evidence"`
	} `json:"test_run"`
}

func readTrainPart(ctx context.Context, cmd commandRunner, at string, query []queryTarget) shadowTrainPart {
	part := shadowTrainPart{URL: at}
	unread := func(err error) shadowTrainPart {
		part.ReadError = err.Error()
		return part
	}
	raw, err := cmd(ctx, "gcloud", "storage", "cat", at)
	if err != nil {
		return unread(err)
	}
	record, g := decodeStrict[trainRunRecord]("its run record", raw, false)
	switch {
	case len(g) != 0:
		return unread(buildReadError(g))
	case record.TestRun == nil:
		return unread(errors.New("its run record holds no test_run"))
	}
	run := record.TestRun
	part.Commit, part.Exit = run.Commit, run.Exit
	for _, label := range run.Labels {
		part.Labels = append(part.Labels, strings.TrimPrefix(label, "@@"))
	}
	if run.Evidence == nil || !validBuildObjects(run.Evidence.Object) || len(run.Evidence.SHA256) != sha256.Size*2 {
		return unread(errors.New("its run record names no gs:// evidence object with a SHA-256"))
	}
	part.Object, part.SHA256 = run.Evidence.Object, run.Evidence.SHA256
	archive, err := cmd(ctx, "gcloud", "storage", "cat", part.Object)
	if err != nil {
		return unread(fmt.Errorf("its archive %s was not read: %w", part.Object, err))
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != part.SHA256 {
		return unread(fmt.Errorf("its archive %s has SHA-256 %s, not %s as its run record gives", part.Object, hex.EncodeToString(sum[:]), part.SHA256))
	}
	const bepMember = "ordinary/bep.json"
	members, err := trainArchiveMembers(archive, func(name string) bool { return name == bepMember })
	if err != nil {
		return unread(fmt.Errorf("its archive %s was not read: %w", part.Object, err))
	}
	events, ok := members[bepMember]
	if !ok {
		return unread(fmt.Errorf("its archive %s holds no %s", part.Object, bepMember))
	}
	bep, err := readBEP(bytes.NewReader(events))
	if err != nil {
		return unread(fmt.Errorf("its archive's %s: %w", bepMember, err))
	}
	part.BEP, part.Workspace = &bep, bepWorkspace(events)
	results, err := trainFailedLogs(events)
	if err != nil {
		return unread(fmt.Errorf("its archive's %s: %w", bepMember, err))
	}
	read := map[string][]trainFailedLog{}
	wanted := map[string]bool{}
	for _, label := range bepFailedLabels(&bep) {
		logs := results[label]
		if bep.Tests[label].Status != "FAILED" || recordless(label, bep.Tests[label]) != "" || len(logs) == 0 || slices.ContainsFunc(logs, func(l trainFailedLog) bool { return l.Member == "" }) {
			continue
		}
		read[label] = logs
		for _, l := range logs {
			wanted[l.Member] = true
		}
	}
	if members, err = trainArchiveMembers(archive, func(name string) bool { return wanted[name] }); err != nil {
		return unread(fmt.Errorf("its archive %s was not read: %w", part.Object, err))
	}
	rules := map[string]queryTarget{}
	for _, target := range query {
		rules[target.Label] = target
	}
	dir, err := os.MkdirTemp("", "build-shadow-train-")
	if err != nil {
		return unread(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	part.Logs, part.Records = map[string][]string{}, map[string][]string{}
	for i, label := range slices.Sorted(maps.Keys(read)) {
		records, size, whole := []string{}, 0, true
		for j, l := range read[label] {
			data, ok := members[l.Member]
			if !ok {
				return unread(fmt.Errorf("its archive %s lacks %s, the test.log of the FAILED result %s of %s", part.Object, l.Member, l.Place(), label))
			}
			part.Logs[label] = append(part.Logs[label], l.Member)
			size += len(data)
			stem := filepath.Join(dir, strconv.Itoa(i)+"-"+strconv.Itoa(j))
			if err := os.WriteFile(stem+".log", data, 0o600); err != nil {
				return unread(err)
			}
			fromLog, _ := readFailureRecords(stem, part.Workspace, label, failedRule{class: rules[label].Class, tags: rules[label].Tags})
			if len(fromLog) == 0 || size > failedTargetLogLimit {
				whole = false
			}
			records = append(records, fromLog...)
		}
		if !whole {
			records = []string{}
		}
		part.Records[label] = records
	}
	return part
}

func bepWorkspace(events []byte) string {
	for line := range bytes.Lines(events) {
		var e struct {
			Started *struct {
				WorkspaceDirectory string `json:"workspaceDirectory"`
			} `json:"started"`
		}
		if json.Unmarshal(line, &e) == nil && e.Started != nil {
			return e.Started.WorkspaceDirectory
		}
	}
	return ""
}

type trainFailedLog struct {
	Config              string
	Run, Shard, Attempt int
	Member              string
}

// Place names the result as its run, shard and attempt.
func (l trainFailedLog) Place() string {
	return fmt.Sprintf("run %d shard %d attempt %d", l.Run, l.Shard, l.Attempt)
}

func trainFailedLogs(events []byte) (map[string][]trainFailedLog, error) {
	type output struct {
		Name string `json:"name"`
		URI  string `json:"uri"`
	}
	type event struct {
		ID struct {
			TestResult *struct {
				Label         string `json:"label"`
				Run           int    `json:"run"`
				Shard         int    `json:"shard"`
				Attempt       int    `json:"attempt"`
				Configuration struct {
					ID string `json:"id"`
				} `json:"configuration"`
			} `json:"testResult"`
		} `json:"id"`
		TestResult *struct {
			Status           string   `json:"status"`
			TestActionOutput []output `json:"testActionOutput"`
		} `json:"testResult"`
	}
	logs := map[string][]trainFailedLog{}
	for line := range bytes.Lines(events) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, err
		}
		id := e.ID.TestResult
		if id == nil || e.TestResult == nil || e.TestResult.Status != "FAILED" {
			continue
		}
		l := trainFailedLog{Config: id.Configuration.ID, Run: id.Run, Shard: id.Shard, Attempt: id.Attempt}
		var named []string
		for _, o := range e.TestResult.TestActionOutput {
			if o.Name == "test.log" {
				named = append(named, o.URI)
			}
		}
		if len(named) == 1 {
			l.Member = trainLogMember(named[0])
		}
		label := strings.TrimPrefix(id.Label, "@@")
		logs[label] = append(logs[label], l)
	}
	for _, list := range logs {
		slices.SortFunc(list, func(a, b trainFailedLog) int {
			return cmp.Or(strings.Compare(a.Config, b.Config), cmp.Compare(a.Run, b.Run), cmp.Compare(a.Shard, b.Shard), cmp.Compare(a.Attempt, b.Attempt))
		})
	}
	return logs, nil
}

func trainLogMember(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Host != "" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	_, below, found := strings.Cut(u.Path, "/testlogs/")
	if !found || below == "" || path.Clean(below) != below || strings.HasPrefix(below, "../") {
		return ""
	}
	return "ordinary/testlogs/" + below
}

func trainArchiveMembers(archive []byte, want func(string) bool) (map[string][]byte, error) {
	zipped, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	members := map[string][]byte{}
	files := tar.NewReader(zipped)
	for {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return members, nil
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(path.Clean(header.Name), "./")
		if header.Typeflag != tar.TypeReg || !want(name) {
			continue
		}
		if _, twice := members[name]; twice {
			return nil, fmt.Errorf("it holds %s twice", name)
		}
		b, err := io.ReadAll(io.LimitReader(files, inputLimit+1))
		if err != nil {
			return nil, err
		}
		if len(b) > inputLimit {
			return nil, fmt.Errorf("its %s is larger than %d bytes", name, inputLimit)
		}
		members[name] = b
	}
}

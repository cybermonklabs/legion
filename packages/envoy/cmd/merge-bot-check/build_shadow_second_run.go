package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func sameNamedOf(a, b *int) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func namedOfText(n *int) string {
	if n == nil {
		return "none"
	}
	return strconv.Itoa(*n)
}

func bepStatus(bep *bepRead, label string) string {
	if bep == nil {
		return ""
	}
	if status := bep.Tests[label].Status; status != "" {
		return status
	}
	if _, failed := bep.Failed[label]; failed {
		return "FAILED_TO_BUILD"
	}
	return ""
}

func bepStatuses(bep *bepRead) map[string]string {
	statuses := map[string]string{}
	if bep == nil {
		return statuses
	}
	for label := range bep.Tests {
		if status := bepStatus(bep, label); status != "" {
			statuses[label] = status
		}
	}
	for label := range bep.Failed {
		statuses[label] = bepStatus(bep, label)
	}
	return statuses
}

func runStatuses(parts []buildPartRead) map[string]string {
	statuses := map[string]string{}
	for _, part := range parts {
		maps.Copy(statuses, bepStatuses(part.BEP))
	}
	return statuses
}

func botFailedLabels(parts []buildPartRead) (labels []string, contradiction string, known bool) {
	failed := map[string]bool{}
	for _, part := range parts {
		if testedNothing(part) {
			continue
		}
		if part.Exit == nil || part.BEP == nil || !part.BEP.Complete {
			return nil, "", false
		}
		if part.BEP.Exit == nil {
			return nil, fmt.Sprintf("part %s's BEP records no exit", part.Job), false
		}
		if *part.BEP.Exit != *part.Exit {
			return nil, fmt.Sprintf("part %s's group.exit gives %d, but its BEP ends with exit %d", part.Job, *part.Exit, *part.BEP.Exit), false
		}
		notPassed := notPassedLabels(part.BEP)
		switch *part.Exit {
		case 1, 3:
			for _, label := range notPassed {
				failed[label] = true
			}
		case 0:
			if len(notPassed) > 0 {
				return nil, fmt.Sprintf("part %s exited 0, but its BEP gives %s status %s", part.Job, notPassed[0], bepStatus(part.BEP, notPassed[0])), false
			}
		default:
			for _, label := range bepFailedLabels(part.BEP) {
				failed[label] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(failed)), "", true
}

func notPassedLabels(bep *bepRead) []string {
	var labels []string
	for label, status := range bepStatuses(bep) {
		if _, unbuilt := bep.Failed[label]; unbuilt || status != "PASSED" {
			labels = append(labels, label)
		}
	}
	slices.Sort(labels)
	return labels
}

func recordless(label string, test bepTest) string {
	if test.Aborted {
		return "reports an attempt of " + label + " twice, or at a run, shard or attempt below 1"
	}
	for _, config := range slices.Sorted(maps.Keys(test.Attempts)) {
		switch a := test.Attempts[config]; {
		case len(a.Repeated) > 0:
			return fmt.Sprintf("repeats the %s of %s in configuration %s", strings.Join(a.Repeated, " and the "), label, config)
		case a.Runs == nil && a.Positions == 0:
			return fmt.Sprintf("builds %s in configuration %s, but holds no summary of it there", label, config)
		case a.Runs == nil:
			return fmt.Sprintf("holds %s of %s in configuration %s, but no summary of it there", countOf(a.Positions, "distinct attempt"), label, config)
		case a.Positions != *a.Runs || *a.Runs == 0:
			return fmt.Sprintf("holds %s of %s in configuration %s, but its summary counts %s", countOf(a.Positions, "distinct attempt"), label, config, countOf(*a.Runs, "run"))
		}
	}
	return ""
}

type shadowAnalysis struct {
	s            shadowStaging
	verdict      string
	firstFailed  []string
	firstStatus  map[string]string
	firstMatch   map[string]bool
	secondStatus map[string]string
	left         []string
	leftKnown    bool
}

func analyzeShadowStaging(out *result, r *buildShadowRecord, s shadowStaging, base shadowBase, queries shadowQueryJudge) *shadowAnalysis {
	a := &shadowAnalysis{s: s, firstStatus: map[string]string{}, firstMatch: map[string]bool{}}
	reads := map[int]shadowPushRead{}
	for _, read := range r.Pushes {
		if read.Staging == s.ID {
			reads[read.Push] = read
		}
	}
	// secondPushes are the pushes of the second run (isSecondRun), with or without a result.
	var pushes, accepted, secondPushes, seconds, firsts []buildPush
	for _, p := range s.Pushes {
		if p.Build != nil {
			pushes = append(pushes, p)
		}
	}
	slices.SortFunc(pushes, func(x, y buildPush) int { return cmp.Compare(x.N, y.N) })
	for _, p := range pushes {
		second := isSecondRun(p)
		if second {
			secondPushes = append(secondPushes, p)
		}
		if !acceptedBuild(p.Build) {
			continue
		}
		accepted = append(accepted, p)
		if second {
			seconds = append(seconds, p)
		} else {
			firsts = append(firsts, p)
		}
	}
	switch {
	case s.Tester != "build":
		a.verdict = shadowVerdict(out, s)
		return a
	case len(accepted) == 0 && s.EndedAt != nil:
		out.fail("staging %s ended with no result", s.ID)
		return a
	}
	a.verdict = shadowVerdict(out, s)
	if len(accepted) == 0 {
		return a
	}
	if a.verdict != "" {
		last := accepted[len(accepted)-1]
		out.summary = append(out.summary, fmt.Sprintf("staging %s: the bot gave %s (outcome %s, verdict %s)", s.ID, a.verdict, last.Build.Result.Outcome, s.Verdict))
	}
	failed, known := map[int][]string{}, map[int]bool{}
	for _, p := range accepted {
		read, ok := reads[p.N]
		if !ok || read.Evidence == nil || read.ReadError != "" {
			continue
		}
		labels, contradiction, whole := botFailedLabels(read.Evidence.Parts)
		switch {
		case contradiction != "":
			out.unread("run %s/%d: %s, so the run has no result", s.ID, p.N, contradiction)
		case whole:
			failed[p.N], known[p.N] = labels, true
		}
	}
	if len(firsts) == 0 {
		if s.EndedAt != nil && len(seconds) > 0 {
			out.fail("staging %s has an accepted second run, push %d, but no push that names no target has an accepted result", s.ID, seconds[0].N)
			return a
		}
		out.unread("staging %s: no push that names no target has an accepted result, so its first run is unread", s.ID)
		return a
	}
	if len(firsts) > 1 {
		ns := make([]string, len(firsts))
		for i, p := range firsts {
			ns[i] = strconv.Itoa(p.N)
		}
		out.fail("staging %s has %d accepted runs that name no target, pushes %s and %s; the bot runs //... once", s.ID, len(firsts),
			strings.Join(ns[:len(ns)-1], ", "), ns[len(ns)-1])
	}
	first := firsts[0]
	twice := map[string]bool{}
	for _, p := range secondPushes {
		counts := map[string]int{}
		for _, label := range p.Named {
			counts[label]++
		}
		for _, label := range slices.Sorted(maps.Keys(counts)) {
			switch n := counts[label]; {
			case n < 2 || twice[label]:
			case n == 2:
				out.fail("staging %s: the second run names %s twice", s.ID, label)
			default:
				out.fail("staging %s: the second run names %s %d times", s.ID, label, n)
			}
			twice[label] = twice[label] || counts[label] > 1
		}
	}
	sortedNamed := func(p buildPush) []string { return slices.Compact(slices.Sorted(slices.Values(p.Named))) }
	namesText := func(names []string) string {
		if len(names) == 0 {
			return "no target"
		}
		return strings.Join(names, ", ")
	}
	if len(secondPushes) > 1 {
		want := sortedNamed(secondPushes[0])
		for _, p := range secondPushes[1:] {
			if got := sortedNamed(p); !slices.Equal(got, want) || !sameNamedOf(p.NamedOf, secondPushes[0].NamedOf) {
				out.fail("staging %s: push %d names %s of push %s, but push %d names %s of push %s", s.ID, p.N, namesText(got), namedOfText(p.NamedOf),
					secondPushes[0].N, namesText(want), namedOfText(secondPushes[0].NamedOf))
			}
		}
	}
	for _, p := range seconds {
		if p.N < first.N {
			out.fail("staging %s: the second run, push %d, comes before its first run, push %d", s.ID, p.N, first.N)
		}
	}
	if len(seconds) > 1 {
		ns := make([]string, len(seconds))
		for i, p := range seconds {
			ns[i] = strconv.Itoa(p.N)
		}
		out.fail("staging %s has %d second runs with results, pushes %s and %s; the bot runs the failed tests once more", s.ID, len(seconds),
			strings.Join(ns[:len(ns)-1], ", "), ns[len(ns)-1])
	}
	var counted *buildPush
	if len(seconds) > 0 {
		counted = &seconds[len(seconds)-1]
	}
	ref := counted
	if ref == nil && len(secondPushes) > 0 {
		ref = &secondPushes[0]
	}
	switch {
	case ref == nil:
	case ref.NamedOf == nil:
		out.unread("staging %s: push %d is a second run, but names no first run (named_of)", s.ID, ref.N)
	case *ref.NamedOf != first.N:
		out.fail("staging %s: the second run names push %d as its first run, not push %d", s.ID, *ref.NamedOf, first.N)
	}
	setKnown := base.known && known[first.N]
	var set []string
	uncompared := map[string]shadowUncompared{}
	if known[first.N] {
		firstRead := reads[first.N]
		a.firstFailed = failed[first.N]
		a.firstStatus = runStatuses(firstRead.Evidence.Parts)
		for _, part := range firstRead.Evidence.Parts {
			if _, listed := firstRead.FailedTargets[part.Job]; partFailed(part) && !listed {
				out.unread("run %s/%d: part %s failed, and its %s was not read, so the second run's target set is unread", s.ID, first.N, part.Job, mergebot.FailedTargetsName)
				setKnown = false
			}
		}
		checkFailedTargetStatuses(out, "run "+pushRun(s.ID, first.N), firstRead.Evidence.Parts, firstRead.FailedTargets)
		var entries map[string][]shadowEntry
		var unsure string
		entries, uncompared, unsure = runEntries(firstRead.Evidence.Parts, firstRead.FailedTargets)
		if unsure != "" {
			out.unread("run %s/%d: %s, so the second run's target set is unknown", s.ID, first.N, unsure)
			setKnown = false
		}
		for _, part := range firstRead.Evidence.Parts {
			for _, label := range slices.Sorted(maps.Keys(part.BEP.Tests)) {
				if test := part.BEP.Tests[label]; test.Status == "FAILED" && len(test.Attempts) == 0 {
					out.unread("run %s/%d: part %s's recorded BEP holds no attempts of %s, so the target set is unknown", s.ID, first.N, part.Job, label)
					setKnown = false
					continue
				}
				why := recordless(label, part.BEP.Tests[label])
				if _, said := uncompared[label]; part.BEP.Tests[label].Status == "FAILED" && why != "" && !said {
					uncompared[label] = shadowUncompared{part.Job, "its BEP " + why + ", so the bot's writer gives it no failure records"}
				}
			}
		}
		for _, label := range a.firstFailed {
			_, skip := uncompared[label]
			a.firstMatch[label] = !skip && base.firstMatches(label, a.firstStatus[label], entries[label])
			if !a.firstMatch[label] {
				set = append(set, label)
			}
		}
	}
	if setKnown {
		switch {
		case len(secondPushes) == 0 && len(set) > 0:
			out.fail("the first run of staging %s failed with target set %s and has no second run", s.ID, strings.Join(set, ", "))
		case len(secondPushes) == 0:
		case len(set) == 0:
			out.fail("staging %s: push %d is a second run, but the first run left an empty target set", s.ID, secondPushes[0].N)
		case len(ref.Named) == 0:
			checkWholeSecondRun(out, s.ID, ref.N, set, reads[first.N].Batches, pushRun(s.ID, first.N))
		default:
			names := sortedNamed(*ref)
			for _, label := range set {
				if slices.Contains(names, label) {
					continue
				}
				switch u, skip := uncompared[label]; {
				case a.firstStatus[label] != "FAILED" || base.runs > 1:
					out.fail("staging %s: the second run omits %s of its set", s.ID, label)
				case skip:
					out.fail("staging %s: the set omits %s, whose failure in part %s the bot does not compare with the base (%s)", s.ID, label, u.part, u.why)
				case len(base.baseEntries(label, everyFile)) > 0:
					out.fail("staging %s: the set omits %s, a new failure in a target that already failed at the base %s", s.ID, label, base.commit)
				default:
					out.fail("staging %s: the set omits %s, which has no matching failure record at the base %s", s.ID, label, base.commit)
				}
			}
			for _, label := range names {
				if !slices.Contains(set, label) {
					out.fail("staging %s: the second run runs %s outside its set", s.ID, label)
				}
			}
			if slices.Equal(names, set) {
				out.summary = append(out.summary, fmt.Sprintf("staging %s: the second run runs exactly its target set %s", s.ID, strings.Join(set, ", ")))
			}
		}
	}
	switch {
	case len(secondPushes) == 0:
		a.left, a.leftKnown = set, setKnown
	case counted == nil:
		out.unread("staging %s: no push of the second run has an accepted result, so its tests are unread", s.ID)
	case !known[counted.N]:
	default:
		read := reads[counted.N]
		parts := read.Evidence.Parts
		a.secondStatus = runStatuses(parts)
		testsRead := queries.usable(out, s.SHA, read.Query, read.QueryRun, read.QueryError)
		isTest := map[string]bool{}
		for _, t := range queryTests(read.Query) {
			isTest[t.Label] = true
		}
		builtOnly := map[string]bool{}
		for _, part := range parts {
			for _, label := range part.BEP.Built {
				switch {
				case a.secondStatus[label] != "":
				case testsRead && !isTest[label]:
					a.secondStatus[label] = "BUILT"
				default:
					builtOnly[label] = true
				}
			}
		}
		// A second run that names no test repeats the whole run: the run rules check that it
		// tested each test of //... (checkShadowPush).
		for _, label := range slices.Sorted(maps.Keys(a.secondStatus)) {
			if len(counted.Named) > 0 && !slices.Contains(counted.Named, label) {
				out.fail("staging %s: the second run tested %s outside its set", s.ID, label)
			}
		}
		for _, label := range sortedNamed(*counted) {
			if a.secondStatus[label] == "" && (testsRead || !builtOnly[label]) {
				out.fail("staging %s: the second run has no result of %s of its set", s.ID, label)
			}
		}
		// The bot compares the second run's failures with the pinned base again and leaves out
		// those that match it (runCause, internal/dispatch/mergebot/build_cause.go:169 and 238-242
		// at 524814f048df), through the second run's own failed-targets.json files.
		a.left, a.leftKnown = failed[counted.N], true
		if base.known {
			entries, uncompared, unsure := runEntries(parts, read.FailedTargets)
			if unsure != "" {
				out.unread("run %s/%d: %s, so the failed tests left after the second run are unknown", s.ID, counted.N, unsure)
				a.leftKnown = false
			}
			a.left = slices.DeleteFunc(slices.Clone(a.left), func(label string) bool {
				_, skip := uncompared[label]
				return !skip && base.firstMatches(label, a.secondStatus[label], entries[label])
			})
		}
	}
	return a
}

func isSecondRun(p buildPush) bool {
	return len(p.Named) > 0 || p.NamedOf != nil || p.Reason == "second_run"
}

const (
	botCommandLimit = 128 << 10
	botCommandRoom  = 64 << 10
)

func checkWholeSecondRun(out *result, staging string, n int, set []string, batches []targetReportBatch, firstRun string) {
	var missing []string
	if i := slices.IndexFunc(batches, func(b targetReportBatch) bool { return b.Run == firstRun }); i >= 0 {
		for _, report := range batches[i].Reports {
			if report.MissingOutput && !slices.Contains(set, report.Target) && !slices.Contains(missing, report.Target) {
				missing = append(missing, report.Target)
			}
		}
	}
	slices.Sort(missing)
	tests, known := countOf(len(set), "test"), botCommandBytes(set)
	switch {
	case len(missing) == 1:
		out.summary = append(out.summary, fmt.Sprintf("staging %s: the second run, push %d, repeats the whole run and names no test, as the bot does when a test of "+
			"its first run, %s, has no output", staging, n, missing[0]))
	case len(missing) > 1:
		out.summary = append(out.summary, fmt.Sprintf("staging %s: the second run, push %d, repeats the whole run and names no test, as the bot does when tests of "+
			"its first run, %s, have no output", staging, n, strings.Join(missing, ", ")))
	case known >= botCommandLimit:
		out.summary = append(out.summary, fmt.Sprintf("staging %s: the second run, push %d, repeats the whole run and names no test, as the bot does when the names of "+
			"its set of %s do not fit in its command, which the bot keeps below %d bytes", staging, n, tests, botCommandLimit))
	case botCommandLimit-known > botCommandRoom:
		out.fail("staging %s: the second run, push %d, repeats the whole run, although the names of its set of %s fit in its command: with them, the lines of "+
			"the command that the check knows take %d bytes, which leaves %d of the bot's %d for its scripts and settings, more than the %d the check allows them",
			staging, n, tests, known, botCommandLimit-known, botCommandLimit, botCommandRoom)
	default:
		out.unread("staging %s: the second run, push %d, repeats the whole run: with the names of its set of %s, the lines of the command that the check knows "+
			"take %d bytes, which leaves %d of the bot's %d for its scripts and settings; the check does not read them, so whether the names fit is unknown",
			staging, n, tests, known, botCommandLimit-known, botCommandLimit)
	}
}

func botCommandBytes(names []string) int {
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	for _, label := range slices.Sorted(slices.Values(names)) {
		_, _ = fmt.Fprintln(w, label)
	}
	_ = w.Close()
	job, commit := strings.Repeat("j", 40), strings.Repeat("f", 64)
	lines := [][2]string{
		{"MB_ROLE", "part"}, {"MB_JOB", job}, {"MB_COMMIT", commit}, {"MB_BASE", commit}, {"MB_PART", "999"}, {"MB_PARTS", "999"},
		{"MB_ARCH", "amd64"}, {"MB_PLAN_JOB", job}, {"MB_BUCKET", ""}, {"MB_PREFIX", ""}, {"MB_BAZEL_OPTIONS", ""},
		{"MB_NATIVE_PLATFORM", ""}, {"MB_ARM_PLATFORM", ""}, {"MB_MAX_OBJECT_BYTES", ""}, {"MB_MAX_RUN_BYTES", ""},
		{"MB_TARGETS", base64.StdEncoding.EncodeToString(packed.Bytes())}, {"MB_SECOND_RUN", "1"},
	}
	n := len("RT_CMD=") + len("\n")
	for _, line := range lines {
		n += len(line[0]) + len("=''\n") + len(line[1])
	}
	return n
}

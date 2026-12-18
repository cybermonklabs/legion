package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/causepaths"
	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// The production check of the transaction log's cause paths runs these three commands, with the
// reader, `envoy-dispatch long-transactions`, which the judge runs itself:
//
//   - production-hour chooses the hour it judges: the access log's request rate in the sampled
//     interval, then each hour after the roll in turn until one is as busy and every process that
//     served in it writes the transaction log;
//   - serving-processes enumerates the processes that served or stopped in a span, from rollout
//     events and from the lines each wrote;
//   - cause-paths, the judge, runs the reader over the span's export naming each of those
//     processes, classifies each long transaction by the path table internal/dispatch/causepaths
//     holds, reads Query Insights' census, and prints the verdict and every record the check asks
//     for.
//
// None reads a database or a setting. packages/envoy/scripts/cause-paths-production.sh runs them
// against production's logs, and scripts/e2e/dispatch-cause-paths-production.sh against a local
// stack.

// fileList is a repeatable flag of files.
type fileList []string

func (f *fileList) String() string { return strings.Join(*f, ",") }

func (f *fileList) Set(value string) error {
	if value == "" {
		return fmt.Errorf("a file is a path, not empty")
	}
	*f = append(*f, value)
	return nil
}

// spanFlags reads RFC 3339 --from and --to flags, requiring --from to be strictly before --to.
func spanFlags(fromArg, toArg string) (time.Time, time.Time, error) {
	from, fromErr := time.Parse(time.RFC3339Nano, fromArg)
	to, toErr := time.Parse(time.RFC3339Nano, toArg)
	if fromErr != nil || toErr != nil || !to.After(from) {
		return time.Time{}, time.Time{}, fmt.Errorf("--from and --to must be RFC 3339 times, with --from before --to")
	}
	return from, to, nil
}

// openLogs opens every file of names before any is read, so a missing one is refused at once, and
// answers them as the reader's logs, each named source or, where source is empty, its own name.
// The caller closes them.
func openLogs(names []string, source string) ([]longtx.Log, func(), error) {
	var files []*os.File
	closeAll := func() {
		for _, file := range files {
			file.Close()
		}
	}
	var logs []longtx.Log
	for _, name := range names {
		file, err := os.Open(name)
		if err != nil {
			closeAll()
			return nil, nil, err
		}
		files = append(files, file)
		logs = append(logs, longtx.Log{Source: cmp.Or(source, name), Reader: file})
	}
	return logs, closeAll, nil
}

// readEventFiles reads the rollout events of every file of names, keeping the serving container's
// (causepaths.ReadEvents, causepaths.ContainerEvents).
func readEventFiles(names []string, container string) ([]causepaths.Event, error) {
	var events []causepaths.Event
	for _, name := range names {
		file, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		read, err := causepaths.ReadEvents(file)
		file.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		events = append(events, read...)
	}
	return causepaths.ContainerEvents(events, container), nil
}

func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// reportWriter carries a text report to its output through a bufio.Writer, which keeps the first
// error a write met and answers it again from Flush: writeText checks it once there, so no line's
// own error is read.
type reportWriter struct{ *bufio.Writer }

func (w reportWriter) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(w.Writer, format, args...)
}

func (w reportWriter) println(args ...any) {
	_, _ = fmt.Fprintln(w.Writer, args...)
}

// writeText writes a text report through write to out, and answers the first error a write or the
// flush met, so a program answers no verdict over a report its output cut.
func writeText(out io.Writer, write func(reportWriter)) error {
	w := reportWriter{bufio.NewWriter(out)}
	write(w)
	_ = w.Flush()
	return nil
}

// servingProcesses runs `envoy-dispatch serving-processes`: it lists every process that served or
// stopped in the span (causepaths.Enumerate), from the rollout events of each --events file and the
// lines of each log file, and prints each with its evidence, in text or as JSON, which cause-paths
// reads with --processes. It exits 0 when it lists a process and every one writes the transaction
// log, 1 otherwise, and 2 for arguments or a file it cannot read.
func servingProcesses(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("serving-processes", flag.ContinueOnError)
	flags.SetOutput(stderr)
	fromArg := flags.String("from", "", "start of the inclusive span, as RFC 3339")
	toArg := flags.String("to", "", "end of the inclusive span, as RFC 3339")
	prefix := flags.String("pod-prefix", "", "list only the pods whose name starts with this; every pod when empty")
	container := flags.String("container", "", "the serving container's name; ignore another container's lifecycle events")
	source := flags.String("source", "", "the source a local log's lines name; each file's own name when empty")
	format := flags.String("format", "text", "text or json")
	var events fileList
	flags.Var(&events, "events", "a Cloud Logging export of the pods' Kubernetes events; repeatable")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-dispatch serving-processes --from <RFC 3339> --to <RFC 3339> [--events <file>]... [--pod-prefix <prefix>] [--container <name>] [--source <name>] [--format text|json] <log file>...")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	from, to, err := spanFlags(*fromArg, *toArg)
	if err != nil || (*format != "text" && *format != "json") || flags.NArg() == 0 {
		fmt.Fprintln(stderr, "serving-processes: --from and --to must be RFC 3339 times, with --from before --to, --format text or json, and at least one log file")
		flags.Usage()
		return 2
	}
	read, err := readEventFiles(events, *container)
	if err != nil {
		fmt.Fprintf(stderr, "serving-processes: %v\n", err)
		return 2
	}
	logs, closeLogs, err := openLogs(flags.Args(), *source)
	if err != nil {
		fmt.Fprintf(stderr, "serving-processes: %v\n", err)
		return 2
	}
	defer closeLogs()
	enumeration, err := causepaths.Enumerate(from, to, *prefix, read, logs)
	if err != nil {
		fmt.Fprintf(stderr, "serving-processes: %v\n", err)
		return 2
	}
	if *format == "json" {
		err = writeJSON(stdout, enumeration)
	} else {
		err = writeText(stdout, func(w reportWriter) { writeEnumeration(w, enumeration) })
	}
	if err != nil {
		fmt.Fprintf(stderr, "serving-processes: write the report: %v\n", err)
		return 2
	}
	if !enumeration.Logger {
		return 1
	}
	return 0
}

func writeEnumeration(w reportWriter, enumeration causepaths.Enumeration) {
	for _, process := range enumeration.Processes {
		w.printf("process %s logger=%t lifecycle=%d lines=%d running=%t: %s\n", process.Source, process.Logger, process.Lifecycle, process.Lines, process.Running, strings.Join(process.Evidence, "; "))
	}
	w.printf("serving-processes: %d processes from %s to %s, every one writing the transaction log: %t\n",
		len(enumeration.Processes), stampOf(enumeration.From), stampOf(enumeration.To), enumeration.Logger)
}

// hourList is the repeatable --hour flag: an hour's start and the export of its logs.
type hourList []struct {
	from time.Time
	file string
}

func (h *hourList) String() string { return fmt.Sprint(len(*h), " hours") }

func (h *hourList) Set(value string) error {
	start, file, ok := strings.Cut(value, "=")
	from, err := time.Parse(time.RFC3339Nano, start)
	if !ok || err != nil || file == "" {
		return fmt.Errorf("an hour is <RFC 3339 start>=<file>")
	}
	*h = append(*h, struct {
		from time.Time
		file string
	}{from, file})
	return nil
}

// productionHour runs `envoy-dispatch production-hour`: it counts the access log's requests per
// second over the baseline span in the --baseline exports, then judges each --hour in turn from the
// first whole hour after --roll (causepaths.ChooseHour), and prints the baseline's rate, each hour's
// rate and processes, and the first qualifying hour, in text or as JSON, which cause-paths reads
// with --load. It exits 0 with a qualifying hour, 3 with none among the hours given before 7 days
// after the roll (read the next hour and run it again), 1 when the hours reach 7 days after the
// roll with none (the production-load proof is pending), and 2 for arguments or a file it cannot
// read.
func productionHour(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("production-hour", flag.ContinueOnError)
	flags.SetOutput(stderr)
	baselineFromArg := flags.String("baseline-from", "", "start of the sampled interval, as RFC 3339")
	baselineToArg := flags.String("baseline-to", "", "end of the sampled interval, as RFC 3339")
	rollArg := flags.String("roll", "", "when the roll put the release in production, as RFC 3339")
	prefix := flags.String("pod-prefix", "", "list only the pods whose name starts with this; every pod when empty")
	container := flags.String("container", "", "the serving container's name; ignore another container's lifecycle events")
	format := flags.String("format", "text", "text or json")
	var baseline, events fileList
	var hours hourList
	flags.Var(&baseline, "baseline", "a Cloud Logging export of the sampled interval's access log; repeatable")
	flags.Var(&events, "events", "a Cloud Logging export of the pods' Kubernetes events from the roll; repeatable")
	flags.Var(&hours, "hour", "<RFC 3339 start>=<file>: an hour's export of the access log and the observer's lifecycle; repeatable, one hour after another")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-dispatch production-hour --baseline-from <RFC 3339> --baseline-to <RFC 3339> --baseline <file>... --roll <RFC 3339> [--hour <RFC 3339>=<file>]... [--events <file>]... [--pod-prefix <prefix>] [--container <name>] [--format text|json]")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	baselineFrom, baselineTo, spanErr := spanFlags(*baselineFromArg, *baselineToArg)
	roll, rollErr := time.Parse(time.RFC3339Nano, *rollArg)
	if spanErr != nil || rollErr != nil || len(baseline) == 0 || flags.NArg() != 0 || (*format != "text" && *format != "json") {
		fmt.Fprintln(stderr, "production-hour: --baseline-from and --baseline-to must be RFC 3339 times, with --baseline-from first, --roll an RFC 3339 time, at least one --baseline, --format text or json, and no other argument")
		flags.Usage()
		return 2
	}
	read, err := readEventFiles(events, *container)
	if err != nil {
		fmt.Fprintf(stderr, "production-hour: %v\n", err)
		return 2
	}
	baselineLogs, closeBaseline, err := openLogs(baseline, "")
	if err != nil {
		fmt.Fprintf(stderr, "production-hour: %v\n", err)
		return 2
	}
	defer closeBaseline()
	var evidence []causepaths.HourEvidence
	for _, hour := range hours {
		logs, closeHour, err := openLogs([]string{hour.file}, "")
		if err != nil {
			fmt.Fprintf(stderr, "production-hour: %v\n", err)
			return 2
		}
		defer closeHour()
		evidence = append(evidence, causepaths.HourEvidence{From: hour.from, Logs: logs})
	}
	rate, err := causepaths.CountRequests(baselineLogs, baselineFrom, baselineTo)
	if err != nil {
		fmt.Fprintf(stderr, "production-hour: %v\n", err)
		return 2
	}
	load, err := causepaths.ChooseHour(rate, roll, evidence, read, *prefix)
	if err != nil {
		fmt.Fprintf(stderr, "production-hour: %v\n", err)
		return 2
	}
	if *format == "json" {
		err = writeJSON(stdout, load)
	} else {
		err = writeText(stdout, func(w reportWriter) { writeLoad(w, load) })
	}
	if err != nil {
		fmt.Fprintf(stderr, "production-hour: write the report: %v\n", err)
		return 2
	}
	switch load.Status {
	case causepaths.LoadQualified:
		return 0
	case causepaths.LoadMore:
		return 3
	default:
		return 1
	}
}

func writeLoad(w reportWriter, load causepaths.Load) {
	w.printf("baseline %s to %s: %d requests, %.3f per second\n", stampOf(load.Baseline.From), stampOf(load.Baseline.To), load.Baseline.Requests, load.Baseline.PerSecond)
	for _, hour := range load.Hours {
		w.printf("hour %s: %d requests, %.3f per second, %d processes, qualifies=%t", stampOf(hour.Rate.From), hour.Rate.Requests, hour.Rate.PerSecond, len(hour.Processes.Processes), hour.Qualifies)
		if len(hour.Why) > 0 {
			w.printf(": %s", strings.Join(hour.Why, "; "))
		}
		w.println()
	}
	w.printf("production-hour: %s after the roll at %s", strings.ToUpper(load.Status), stampOf(load.Roll))
	if !load.Chosen.IsZero() {
		w.printf(": the first qualifying hour is %s", stampOf(load.Chosen))
	}
	w.println()
}

func stampOf(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// causePaths runs `envoy-dispatch cause-paths`, the production check's judge. It runs the reader,
// `envoy-dispatch long-transactions --format json`, over the span of the log files, naming with
// --process each process the --processes file (serving-processes' JSON) lists; classifies each long
// transaction and coverage record it holds by the path table (causepaths.Classify); reads the
// census of Query Insights' families from each --insights file (Cloud Monitoring's
// projects.timeSeries.list answers); reads the serving commit from the --healthz body and asks git
// whether it holds --merge; reads the hour's choice from --load (production-hour's JSON); and prints
// the verdict and every record, in text or as JSON (causepaths.Build). --local judges a local
// stack's logs, which have no release, load or Query Insights, and takes none of those flags. It
// exits 0 for a pass, 1 for any other verdict, and 2 for arguments, a file it cannot read, or a
// reader that could not read the logs.
func causePaths(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("cause-paths", flag.ContinueOnError)
	flags.SetOutput(stderr)
	fromArg := flags.String("from", "", "start of the inclusive span, as RFC 3339")
	toArg := flags.String("to", "", "end of the inclusive span, as RFC 3339")
	processesArg := flags.String("processes", "", "serving-processes' JSON of the span")
	local := flags.Bool("local", false, "judge a local stack's logs: no release, load or Query Insights")
	healthz := flags.String("healthz", "", "the body the serving release's /healthz answered")
	merge := flags.String("merge", "", "the merge commit the serving release must hold")
	repo := flags.String("repo", ".", "a checkout that holds both commits, which git reads")
	loadArg := flags.String("load", "", "production-hour's JSON")
	source := flags.String("source", "", "the source a local log's lines name; each file's own name when empty")
	format := flags.String("format", "text", "text or json")
	text := flags.String("text", "", "also write the text report to this file")
	var insights fileList
	flags.Var(&insights, "insights", "an answer of Cloud Monitoring's projects.timeSeries.list for Query Insights' per-query latencies; repeatable, one page each")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-dispatch cause-paths --from <RFC 3339> --to <RFC 3339> --processes <file> (--local | --healthz <file> --merge <commit> [--repo <dir>] --load <file> --insights <file>...) [--source <name>] [--format text|json] [--text <file>] <log file>...")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	from, to, err := spanFlags(*fromArg, *toArg)
	production := *healthz != "" || *merge != "" || *loadArg != "" || len(insights) > 0
	refusal := ""
	switch {
	case err != nil || *processesArg == "" || flags.NArg() == 0 || (*format != "text" && *format != "json"):
		refusal = "--from and --to must be RFC 3339 times, with --from before --to, --processes a file, --format text or json, and at least one log file"
	case *local && production:
		refusal = "--local takes no --healthz, --merge, --load or --insights"
	case !*local && (*healthz == "" || *merge == "" || *loadArg == "" || len(insights) == 0):
		refusal = "a production reading needs --healthz, --merge, --load and at least one --insights; a local stack's needs --local"
	}
	if refusal != "" {
		fmt.Fprintln(stderr, "cause-paths: "+refusal)
		flags.Usage()
		return 2
	}
	in := causepaths.Input{From: from, To: to, Local: *local}
	if err := readJSONFile(*processesArg, &in.Processes); err != nil {
		fmt.Fprintf(stderr, "cause-paths: %v\n", err)
		return 2
	}
	if !in.Processes.From.Equal(from) || !in.Processes.To.Equal(to) {
		fmt.Fprintf(stderr, "cause-paths: %s enumerates %s to %s, not the span judged\n", *processesArg, stampOf(in.Processes.From), stampOf(in.Processes.To))
		return 2
	}
	if !*local {
		if in.Release, err = readRelease(*healthz, *merge, *repo); err != nil {
			fmt.Fprintf(stderr, "cause-paths: %v\n", err)
			return 2
		}
		if err := readJSONFile(*loadArg, &in.Load); err != nil {
			fmt.Fprintf(stderr, "cause-paths: %v\n", err)
			return 2
		}
		if in.Insights, err = readInsightFiles(insights, from, to); err != nil {
			fmt.Fprintf(stderr, "cause-paths: %v\n", err)
			return 2
		}
	}
	readerArgs := []string{"--from", stampOf(from), "--to", stampOf(to), "--format", "json"}
	if *source != "" {
		readerArgs = append(readerArgs, "--source", *source)
	}
	for _, process := range in.Processes.Sources() {
		readerArgs = append(readerArgs, "--process", process)
	}
	readerArgs = append(readerArgs, flags.Args()...)
	var readerOut, readerErr bytes.Buffer
	in.Reader.Command = append([]string{"envoy-dispatch", "long-transactions"}, readerArgs...)
	in.Reader.Exit = readLongTransactions(readerArgs, strings.NewReader(""), &readerOut, &readerErr)
	if in.Reader.Exit != 0 && in.Reader.Exit != 1 {
		fmt.Fprintf(stderr, "cause-paths: the reader exited %d: %s", in.Reader.Exit, readerErr.String())
		return 2
	}
	if err := json.Unmarshal(readerOut.Bytes(), &in.Reader.Verdict); err != nil {
		fmt.Fprintf(stderr, "cause-paths: the reader's answer is no verdict: %v\n", err)
		return 2
	}
	logs, closeLogs, err := openLogs(flags.Args(), *source)
	if err != nil {
		fmt.Fprintf(stderr, "cause-paths: %v\n", err)
		return 2
	}
	defer closeLogs()
	if in.HourRate, err = causepaths.CountRequests(logs, from, to); err != nil {
		fmt.Fprintf(stderr, "cause-paths: %v\n", err)
		return 2
	}
	report := causepaths.Build(in)
	if *text != "" {
		var reportText bytes.Buffer
		err := writeText(&reportText, func(w reportWriter) { writeReport(w, report) })
		if err == nil {
			err = os.WriteFile(*text, reportText.Bytes(), 0o644)
		}
		if err != nil {
			fmt.Fprintf(stderr, "cause-paths: %v\n", err)
			return 2
		}
	}
	if *format == "json" {
		err = writeJSON(stdout, report)
	} else {
		err = writeText(stdout, func(w reportWriter) { writeReport(w, report) })
	}
	if err != nil {
		fmt.Fprintf(stderr, "cause-paths: write the report: %v\n", err)
		return 2
	}
	if report.Verdict != causepaths.Pass {
		return 1
	}
	return 0
}

func readJSONFile(name string, into any) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func readInsightFiles(names []string, from, to time.Time) (causepaths.Insights, error) {
	var pages []io.Reader
	for _, name := range names {
		file, err := os.Open(name)
		if err != nil {
			return causepaths.Insights{}, err
		}
		defer file.Close()
		pages = append(pages, file)
	}
	return causepaths.ReadInsights(pages, from, to)
}

// readRelease reads the serving commit from a /healthz body and asks git, in repo, whether it holds
// merge: `git merge-base --is-ancestor <merge> <commit>`. A body that names no commit, and a git
// that cannot tell, are the release's Error, which leaves the report incomplete; a file that cannot
// be read is an error.
func readRelease(healthz, merge, repo string) (causepaths.Release, error) {
	body, err := os.ReadFile(healthz)
	if err != nil {
		return causepaths.Release{}, err
	}
	commit, err := causepaths.ReadHealthz(body)
	if err != nil {
		return causepaths.Release{}, fmt.Errorf("%s: %w", healthz, err)
	}
	release := causepaths.Release{Commit: commit, Merge: merge}
	if commit == "" {
		release.Error = "the /healthz body names no commit"
		return release, nil
	}
	var stderr bytes.Buffer
	git := exec.Command("git", "-C", repo, "merge-base", "--is-ancestor", merge, commit)
	git.Stderr = &stderr
	err = git.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		release.HoldsMerge = true
	case errors.As(err, &exit) && exit.ExitCode() == 1:
	default:
		release.Error = fmt.Sprintf("git merge-base --is-ancestor %s %s: %v %s", merge, commit, err, strings.TrimSpace(stderr.String()))
	}
	return release, nil
}

// writeReport prints a report as text: the release and the load, each process, the long
// transactions by path, the coverage failures and gaps, the census, the reader's command and its
// verdict, then the reasons and the verdict.
func writeReport(w reportWriter, report causepaths.Report) {
	if report.Local {
		w.println("local: a local stack's logs, with no release, load or Query Insights to judge")
	}
	if release := report.Release; release != nil {
		w.printf("release commit=%s merge=%s holds_merge=%t", release.Commit, release.Merge, release.HoldsMerge)
		if release.Error != "" {
			w.printf(" error=%q", release.Error)
		}
		w.println()
	}
	if load := report.Load; load != nil {
		w.printf("load %s: baseline %s to %s %.3f requests per second; first qualifying hour %s; %d hours read\n",
			load.Status, stampOf(load.Baseline.From), stampOf(load.Baseline.To), load.Baseline.PerSecond, longtx.Stamp(load.Chosen), len(load.Hours))
	}
	w.printf("hour rate %s to %s: %d requests, %.3f per second\n", stampOf(report.HourRate.From), stampOf(report.HourRate.To), report.HourRate.Requests, report.HourRate.PerSecond)
	for _, process := range report.Processes {
		w.printf("process %s enumerated=%t: %s", process.Source, process.Enumerated, strings.Join(process.Evidence, "; "))
		for _, coverage := range process.Coverage {
			w.printf("; observer %s started=%s stopped=%s covered=%d", coverage.Process, longtx.Stamp(coverage.Started), longtx.Stamp(coverage.Stopped), coverage.Covered)
		}
		for _, gap := range process.Gaps {
			w.printf("; gap %s to %s: %s", longtx.Stamp(gap.From), longtx.Stamp(gap.To), gap.Reason)
		}
		w.println()
	}
	for _, path := range report.ByPath {
		w.printf("path %s %s: %d long transactions, the longest at least %d ms\n", path.Role, path.ID, path.Count, path.LongestAgeMs)
		for _, tx := range path.Transactions {
			w.printf("  long transaction %s %s tx=%s opened=%s age_ms=%d %s frame=%q path=%q\n", tx.Source, tx.Process, tx.Tx, longtx.Stamp(tx.Opened), tx.AgeMs, endText(tx.Transaction), tx.Class.Frame, tx.Path)
		}
	}
	for _, record := range report.CoverageFailures {
		w.printf("coverage failure %s %s %s reason=%q from=%s tx=%s %s %s\n", record.Source, record.Process, longtx.Stamp(record.Time), record.Reason, longtx.Stamp(record.From), record.Tx, record.Class.Role, record.Class.ID)
	}
	w.printf("acknowledgements %d, coverage failure records %d\n", report.Acknowledgements, len(report.CoverageFailures))
	for _, path := range report.Census.Paths {
		w.printf("census path %s: %d long transactions, the longest at least %d ms: %q\n", path.Class, path.Count, path.LongestAgeMs, path.Path)
	}
	if report.Census.InsightsRead {
		for _, family := range report.Census.Families {
			w.printf("census family %s %s: %d calls, %d over 4 s, %d in a bucket that spans 4 s: %q\n", family.QueryHash, family.Status, family.Calls, family.Over, family.Spanning, family.Query)
		}
		w.printf("census: %d Query Insights families with calls over 4 s or unresolved\n", len(report.Census.Families))
	}
	w.printf("reader: %s (exit %d, pass %t)\n", strings.Join(report.Reader.Command, " "), report.Reader.Exit, report.Reader.Verdict.Pass)
	writeVerdict(w, report.Reader.Verdict)
	for _, reason := range report.Reasons {
		w.printf("reason: %s\n", reason)
	}
	long := 0
	for _, path := range report.ByPath {
		long += path.Count
	}
	w.printf("cause-paths: %s from %s to %s: %d long transactions, %d coverage failures, %d gaps, %d census paths, %d processes\n",
		strings.ToUpper(report.Verdict), stampOf(report.From), stampOf(report.To), long, len(report.CoverageFailures), len(report.Gaps), len(report.Census.Paths), len(report.Processes))
}

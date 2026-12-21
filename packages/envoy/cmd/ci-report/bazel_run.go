package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/redirects"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// bazelReport is one Bazel-mode run: the invocation directories of --bazel-results, each
// reported for its unit, or the selection snapshot file of --bazel-selection, for project at commit,
// sent to the Dispatch that DISPATCH_URL names with the bearer DISPATCH_RESULTS_TOKEN holds, both
// read through getenv, over client. deadline is the reporter's total deadline (--deadline), which
// the action sets below the whole report step's timeout-minutes: no request starts at or after
// it, a request still out then is ended, and each report it did not finish has a failed line
// that names it. A zero deadline is none: each request keeps reportBound.
type bazelReport struct {
	results                          []string
	resultUnits                      map[string]string
	selection, unit, commit, project string
	deadline                         time.Time
	getenv                           func(string) string
	client                           *http.Client
}

// dispatchURL names the variable that holds the base URL of Dispatch, as the dispatch command
// reads it (packages/envoy-client/src/dispatch-config.ts).
const dispatchURL = "DISPATCH_URL"

// reportBound is the total time for one report, including retries and any token refresh. It is
// the same bound as the dispatch command's own CI result write.
const reportBound = contracts.SpecCheckResultBound
const reportAttempts = 3

var reportBackoff = retry.Backoff{
	Base:   100 * time.Millisecond,
	Cap:    200 * time.Millisecond,
	Jitter: retry.AddUpToCeilingOver(2, rand.Int64N),
}

// reportAnswerLimit is the most of an answer to a report the reporter reads: an id, or a code and
// its words.
const reportAnswerLimit = 64 << 10

const (
	noRoute     = "no route for "
	noRouteCode = "NO_ROUTE"
)

// The headers with which Cipher's airlock proxy marks an answer of its own
// (packages/envoy-client/src/dispatch-http.ts): its code of the refusal, and whether the request
// reached the service behind it. Dispatch's own answer through the airlock carries no code and
// says forwarded true; without the airlock it carries neither.
const (
	proxyCodeHeader      = "Cipher-Proxy-Code"
	proxyForwardedHeader = "Cipher-Proxy-Forwarded"
)

// bazelPayload is one report the run sends: its line's check and test, the route it goes to
// (ci-targets or ci-selections), and the body, json.Marshal of its citarget input.
type bazelPayload struct {
	check, test, route string
	body               []byte
}

// A missing payload is an UNKNOWN line for the invocation, or just one target.
type bazelEntry struct {
	payload       *bazelPayload
	line          checkLine
	unknownTarget bool
}

// runBazelReports runs report and answers its exit status: 0 when each report was stored or its
// route is not served yet, 1 when a report failed or was not sent, a target or
// invocation was unknown, or a line could not be written, and 2, with no request and no line, for a
// DISPATCH_URL or DISPATCH_RESULTS_TOKEN it cannot use or a selection file it refuses.
func runBazelReports(report bazelReport, stdout, stderr io.Writer) int {
	endpoint, problem := dispatchEndpoint(report.getenv(dispatchURL))
	if problem != "" {
		say(stderr, "%s, so no report can be sent", problem)
		return 2
	}
	if report.getenv(resultsToken) == "" {
		say(stderr, "%s is empty or not set, so no report can be sent", resultsToken)
		return 2
	}
	entries, aborted, ok := bazelEntries(report, stderr)
	if !ok {
		return 2
	}
	token := newJobToken(report.getenv, report.client)
	send := newReportSender(endpoint, report.project, report.client, report.deadline)
	stored, skipped, failed, unsent, unknownInvocations, unknownTargets := 0, 0, 0, 0, 0, 0
	for _, entry := range entries {
		l := entry.line
		if p := entry.payload; p == nil {
			if entry.unknownTarget {
				unknownTargets++
			} else {
				unknownInvocations++
			}
			l.Why = token.redact(l.Why)
		} else {
			l = checkLine{Check: p.check, Test: p.test, Outcome: "failed"}
			if !report.deadline.IsZero() && !time.Now().Before(report.deadline) {
				unsent++
				l.Why = fmt.Sprintf("not sent: the reporter's total deadline, %s (--deadline), passed before this report's request, so nothing of it was written", report.deadline.UTC().Format(time.RFC3339))
			} else {
				l.Outcome, l.ResultID, l.Why = SendBazelReport(send, *p, token, stderr)
				switch l.Outcome {
				case "reported":
					stored++
				case "not_reported":
					skipped++
					say(stderr, "notice: %s", l.Why)
				default:
					failed++
				}
			}
		}
		if err := writeLine(stdout, l); err != nil {
			say(stderr, "%s: the line cannot be written: %s; no later report is sent", l.Check, err)
			return 1
		}
	}
	if unsent > 0 {
		say(stderr, "the reporter's total deadline, %s (--deadline), passed: %d Bazel reports were not sent", report.deadline.UTC().Format(time.RFC3339), unsent)
	}
	// An aborted test holds no row at the head, so it has no result there and is not green; the
	// line counts them so the run says it reported no result of them (bazelEntries names each).
	say(stderr, "%d Bazel reports stored, %d not reported as Dispatch does not serve their route yet, %d failed, %d not sent, %d targets unknown, %d invocations unknown, %d aborted tests not reported", stored, skipped, failed, unsent, unknownTargets, unknownInvocations, aborted)
	if failed > 0 || unsent > 0 || unknownTargets > 0 || unknownInvocations > 0 {
		return 1
	}
	return 0
}

// bazelEntries is each line the run prints, in order, and how many test results Bazel aborted
// across the run's invocations, which no report holds: for --bazel-selection, one report of each
// snapshot of the file (readSelectionFile), and false, after the line that says why, for a file
// it refuses; for --bazel-results, each directory in the order given, as its report batches
// (readBazelResults), or as one unknown line if the invocation itself cannot be read whole.
func bazelEntries(report bazelReport, stderr io.Writer) ([]bazelEntry, int, bool) {
	members, err := stagingMembers(report)
	if err != nil {
		say(stderr, "%v; no Bazel report was sent", err)
		return nil, 0, false
	}
	var entries []bazelEntry
	if report.selection != "" {
		inputs, err := readSelectionFile(report.selection, report.commit)
		if err != nil {
			say(stderr, "%s: %v; no selection report was sent", report.selection, err)
			return nil, 0, false
		}
		for _, input := range inputs {
			input.Members = members
			body, err := json.Marshal(input)
			if err != nil {
				say(stderr, "%s: %v; no selection report was sent", report.selection, err)
				return nil, 0, false
			}
			entries = append(entries, bazelEntry{payload: &bazelPayload{check: fmt.Sprintf("Bazel selection configuration %q", input.Configuration), route: "ci-selections", body: body}})
		}
		return entries, 0, true
	}
	abortedTests := 0
	for _, directory := range report.results {
		invocation := filepath.Base(filepath.Clean(directory))
		unit := report.resultUnits[directory]
		if unit == "" {
			unit = report.unit
		}
		result, err := readBazelResults(directory, unit, report.commit, members)
		var why string
		switch {
		case errors.Is(err, errNoBuildEvents):
			why = fmt.Sprintf("UNKNOWN: %s holds no build events, so no target of this invocation is reported", directory)
		case err != nil:
			why = fmt.Sprintf("UNKNOWN: %s: %v, so no target of this invocation is reported", directory, err)
		case len(result.batches) == 0 && len(result.problems) == 0:
			why = fmt.Sprintf("UNKNOWN: %s: the invocation reported no test result, so no target of this invocation is reported", directory)
		}
		if len(result.aborted) > 0 {
			abortedTests += len(result.aborted)
			say(stderr, "%s: Bazel posted no result of each test it aborted, so none of them is reported: %s", directory, strings.Join(result.aborted, ", "))
		}
		if why != "" {
			entries = append(entries, bazelEntry{line: checkLine{Check: "Bazel report of " + invocation, Test: unit, Outcome: "unknown", Why: why}})
			continue
		}
		for _, problem := range result.problems {
			consequence := "so this target is not reported"
			if problem.reportWithoutCases {
				consequence = "so this target's report omits its cases"
			}
			entries = append(entries, bazelEntry{
				line: checkLine{Check: "Bazel target " + problem.label + " of " + invocation, Test: unit, Outcome: "unknown",
					Why: fmt.Sprintf("UNKNOWN: %s: %v, %s", directory, problem.err, consequence)},
				unknownTarget: true,
			})
		}
		for index, batch := range result.batches {
			body, err := json.Marshal(batch)
			if err != nil {
				entries = append(entries, bazelEntry{line: checkLine{Check: "Bazel report of " + invocation, Test: unit, Outcome: "unknown", Why: fmt.Sprintf("UNKNOWN: %s: %v, so no target of this invocation is reported", directory, err)}})
				break
			}
			entries = append(entries, bazelEntry{payload: &bazelPayload{check: fmt.Sprintf("Bazel report %d of %s", index+1, invocation), test: unit, route: "ci-targets", body: body}})
		}
	}
	return entries, abortedTests, true
}

// stagingMembers reads the tested commit, not the working tree or a caller's snapshot.
func stagingMembers(report bazelReport) ([]citarget.GroupMember, error) {
	if report.getenv("DISPATCH_STAGING_MEMBERS") != "true" || report.getenv("GITHUB_EVENT_NAME") != "push" ||
		!strings.HasPrefix(report.getenv("GITHUB_REF"), "refs/heads/automation/merge-bot/") {
		return nil, nil
	}
	message, err := runGit(nil, "show", "--no-patch", "--format=%B", "--end-of-options", report.commit, "--")
	if err != nil {
		return nil, fmt.Errorf("read staging commit %s: %w", report.commit, err)
	}
	var members []citarget.GroupMember
	for line := range bytes.Lines(message) {
		value, marker := bytes.CutPrefix(line, []byte("Merge-bot-member:"))
		if !marker {
			continue
		}
		value, prefix := bytes.CutPrefix(value, []byte(" #"))
		number, head, field := bytes.Cut(value, []byte(" "))
		n, err := strconv.Atoi(string(number))
		if !prefix || !field || err != nil {
			return nil, fmt.Errorf("staging commit %s has an invalid Merge-bot-member line", report.commit)
		}
		members = append(members, citarget.GroupMember{Number: n, Head: string(bytes.TrimSuffix(head, []byte("\n")))})
	}
	if err := citarget.ValidateGroupMembers(members); err != nil {
		return nil, fmt.Errorf("staging commit %s: %w", report.commit, err)
	}
	return members, nil
}

// dispatchEndpoint is the base URL raw names, a value of DISPATCH_URL, or the problem that keeps
// it from being one: an http or https URL with a host and no user, query or fragment, whose own
// path the report routes are joined to. The problem never quotes raw, which may hold a secret.
func dispatchEndpoint(raw string) (*url.URL, string) {
	if raw == "" {
		return nil, dispatchURL + " is empty or not set"
	}
	endpoint, err := url.Parse(raw)
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" || endpoint.Opaque != "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return nil, dispatchURL + " is no http or https URL with a host and no user, query or fragment"
	}
	// A URL with a host and no path has the path "", which url.URL.JoinPath joins into a relative
	// path; the route a line names starts at the root.
	if endpoint.Path == "" {
		endpoint.Path = "/"
	}
	return endpoint, ""
}

// reportSender sends reports for project to endpoint without following redirects. The run's
// deadline (zero if unset) can end a report sooner than reportBound.
type reportSender struct {
	endpoint *url.URL
	project  string
	client   *http.Client
	deadline time.Time
}

func newReportSender(endpoint *url.URL, project string, client *http.Client, deadline time.Time) reportSender {
	return reportSender{endpoint: endpoint, project: project, client: redirects.Refused(client), deadline: deadline}
}

// SendBazelReport sends p to Dispatch and returns the line's outcome, stored id, and redacted
// reason. Only a failed dial or a refusal that proves no write took place permits another POST.
func SendBazelReport(s reportSender, p bazelPayload, token *jobToken, stderr io.Writer) (outcome, id, why string) {
	target := s.endpoint.JoinPath("api", "v2", "projects", url.PathEscape(s.project), p.route)
	route := http.MethodPost + " " + target.EscapedPath()
	end, total := time.Now().Add(reportBound), false
	if !s.deadline.IsZero() && s.deadline.Before(end) {
		end, total = s.deadline, true
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	defer func() { why = token.redact(why) }()
	targetURL := target.String()
	for attempt := 1; ; attempt++ {
		if !time.Now().Before(end) {
			if attempt > 1 {
				return
			}
			return "failed", "", fmt.Sprintf("the report deadline passed before %s could start, so nothing was sent", route)
		}
		bearer, err := token.forRequest(ctx, time.Now(), stderr)
		if err != nil {
			return "failed", "", err.Error()
		}
		if !time.Now().Before(end) {
			return "failed", "", fmt.Sprintf("the report deadline passed while preparing %s, so no further request was sent", route)
		}
		var retryable bool
		var retryAfter time.Duration
		outcome, id, why, retryable, retryAfter = s.sendOnce(ctx, targetURL, route, p.body, bearer, total)
		if !retryable || attempt == reportAttempts {
			return
		}
		wait := max(reportBackoff.Wait(attempt), retryAfter)
		if wait >= time.Until(end) {
			return
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s reportSender) sendOnce(ctx context.Context, target, route string, payload []byte, bearer string, total bool) (outcome, id, why string, retryable bool, retryAfter time.Duration) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return "failed", "", fmt.Sprintf("the request of %s could not be made (%s), so nothing was sent", route, s.hostless(err)), false, 0
	}
	// Only this loop may replay the body. In particular, do not let the HTTP/2 transport replay
	// a partially written request after losing its connection.
	request.GetBody = nil
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	answer, err := s.client.Do(request)
	if err == nil {
		var body []byte
		body, err = io.ReadAll(io.LimitReader(answer.Body, reportAnswerLimit))
		answer.Body.Close()
		if err == nil {
			outcome, id, why = classifyAnswer(route, answer.StatusCode, answer.Header, body)
			if len(body) < reportAnswerLimit && retryableReportRefusal(answer, body) {
				retryable = true
				retryAfter, _ = serverwait.Read(answer.Header, time.Now())
			}
			return
		}
	} else if op, ok := errors.AsType[*net.OpError](err); answer == nil && ok && op.Op == "dial" {
		retryable = true
	}
	switch {
	case ctx.Err() != nil && total:
		why = fmt.Sprintf("the reporter's total deadline, %s (--deadline), passed while %s was out, so the reporter ended it: the outcome is unknown, and the report may have been stored", s.deadline.UTC().Format(time.RFC3339), route)
	case ctx.Err() != nil:
		why = fmt.Sprintf("%s got no whole answer within %s, so the reporter ended it: the outcome is unknown, and the report may have been stored", route, reportBound)
	default:
		why = fmt.Sprintf("%s got no whole answer (%s): the outcome is unknown, and the report may have been stored", route, s.hostless(err))
	}
	return "failed", "", why, retryable, 0
}

// Status alone is not proof: an intermediary can answer 503 after a write reached Dispatch.
// Dispatch answers these codes before either report route appends a result.
func retryableReportRefusal(answer *http.Response, body []byte) bool {
	if answer.StatusCode != http.StatusTooManyRequests && answer.StatusCode != http.StatusServiceUnavailable {
		return false
	}
	if forwarded := answer.Header.Get(proxyForwardedHeader); answer.Header.Get(proxyCodeHeader) != "" || (forwarded != "" && forwarded != "true") {
		return false
	}
	var refusal struct {
		Code string `json:"code"`
		ID   string `json:"id"`
	}
	if json.Unmarshal(body, &refusal) != nil || refusal.ID != "" {
		return false
	}
	if answer.StatusCode == http.StatusTooManyRequests {
		return refusal.Code == "BROKER_TOKEN_RATE_LIMITED"
	}
	switch refusal.Code {
	case "BROKER_UNAVAILABLE", "ACTIONS_ISSUER_UNAVAILABLE", "CHECK_RUN_UNREADABLE",
		"WORKFLOW_UNREADABLE", "REPOSITORY_IDS_UNREADABLE", "DEFAULT_BRANCH_UNREADABLE":
		return true
	default:
		return false
	}
}

// hostless is err's cause in words that never name Dispatch's host or the address dialed: the
// line goes to the run's public log, and DISPATCH_URL is a secret the action masks whole, not
// host by host. A url.Error quotes the whole URL, a DNS error the name and the resolver, and a
// dial error the address, so each gives what failed alone; any other text has the endpoint's
// host, with and without its port, replaced.
func (s reportSender) hostless(err error) string {
	var text string
	if dnsError, ok := errors.AsType[*net.DNSError](err); ok {
		text = "the DNS lookup of DISPATCH_URL's host failed: " + dnsError.Err
	} else if opError, ok := errors.AsType[*net.OpError](err); ok {
		text = opError.Op + ": " + opError.Err.Error()
	} else {
		if urlError, ok := errors.AsType[*url.Error](err); ok {
			err = urlError.Err
		}
		text = err.Error()
	}
	for _, host := range []string{s.endpoint.Host, s.endpoint.Hostname()} {
		if host != "" {
			text = strings.ReplaceAll(text, host, "DISPATCH_URL's host")
		}
	}
	return text
}

func classifyAnswer(route string, status int, header http.Header, body []byte) (outcome, id, why string) {
	var answer struct {
		ID    string `json:"id"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	decoded := json.Unmarshal(body, &answer) == nil
	proxyCode, forwarded := header.Get(proxyCodeHeader), header.Get(proxyForwardedHeader)
	fromDispatch := proxyCode == "" && (forwarded == "" || forwarded == "true")
	switch {
	case status == http.StatusCreated && decoded && answer.ID != "":
		return "reported", answer.ID, ""
	case status == http.StatusNotFound && fromDispatch && decoded && answer.Code == noRouteCode:
		// The router uses req.URL.Path, not its escaped form.
		if decodedRoute, err := url.PathUnescape(route); err == nil && answer.Error == noRoute+decodedRoute {
			return "not_reported", "", fmt.Sprintf("Dispatch does not serve %s yet (404 %s), so no report was written", route, noRouteCode)
		}
	case status >= 200 && status < 300:
		return "failed", "", fmt.Sprintf("Dispatch answered %d to %s with no report id: the outcome is unknown, and the report may have been stored", status, route)
	}
	who := "Dispatch"
	if !fromDispatch {
		who = fmt.Sprintf("the airlock proxy in front of Dispatch (%s %q, %s %q)", proxyCodeHeader, proxyCode, proxyForwardedHeader, forwarded)
	}
	words := answer.Error
	if !decoded {
		words = strings.TrimSpace(string(body))
	}
	if len(words) > 512 {
		words = strings.ToValidUTF8(words[:512], "") + "…"
	}
	answered := fmt.Sprint(status)
	if answer.Code != "" {
		answered += " " + answer.Code
	}
	return "failed", "", fmt.Sprintf("%s answered %s to %s: %s", who, answered, route, words)
}

var bazelRequiredFlags = map[string][]string{
	"bazel-results":   {"bazel-results", "unit", "commit", "project"},
	"bazel-selection": {"bazel-selection", "commit", "project"},
}

type bazelFlagValues []string

func (v *bazelFlagValues) String() string { return strings.Join(*v, " ") }

func (v *bazelFlagValues) Set(value string) error {
	*v = append(*v, value)
	return nil
}

func bazelArgs(flags *flag.FlagSet, given map[string]bool, stderr io.Writer) (bazelReport, bool) {
	refuse := func(format string, args ...any) (bazelReport, bool) {
		say(stderr, format, args...)
		fmt.Fprintln(stderr, usage)
		return bazelReport{}, false
	}
	if given["bazel-results"] && given["bazel-selection"] {
		return refuse("takes --bazel-results or --bazel-selection, and not both")
	}
	mode := "bazel-selection"
	if given["bazel-results"] {
		mode = "bazel-results"
	}
	required := bazelRequiredFlags[mode]
	var foreign string
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "deadline" || (mode == "bazel-results" && f.Name == "bazel-results-unit") {
			return
		}
		if foreign == "" && !slices.Contains(required, f.Name) {
			foreign = f.Name
		}
	})
	if foreign != "" {
		return refuse("--%s does not go with --%s", foreign, mode)
	}
	if !requireFlags(flags, stderr, required...) {
		return bazelReport{}, false
	}
	value := func(name string) string { return flags.Lookup(name).Value.String() }
	report := bazelReport{selection: value("bazel-selection"), unit: value("unit"), commit: value("commit"), project: value("project")}
	if mode == "bazel-results" {
		report.results = *flags.Lookup("bazel-results").Value.(*bazelFlagValues)
		invocations := map[string]string{}
		for _, directory := range report.results {
			if directory == "" {
				return refuse("--bazel-results names no directory")
			}
			invocation := filepath.Base(filepath.Clean(directory))
			if earlier, repeated := invocations[invocation]; repeated {
				return refuse("--bazel-results gives two directories of the invocation %q, %s and %s", invocation, earlier, directory)
			}
			invocations[invocation] = directory
		}
		if overrides := *flags.Lookup("bazel-results-unit").Value.(*bazelFlagValues); len(overrides) > 0 {
			report.resultUnits = make(map[string]string, len(overrides))
			for _, pair := range overrides {
				directory, unit, ok := strings.Cut(pair, "=")
				if !ok || directory == "" || strings.TrimSpace(unit) == "" {
					return refuse("--bazel-results-unit requires <dir>=<unit>")
				}
				if invocations[filepath.Base(filepath.Clean(directory))] != directory {
					return refuse("--bazel-results-unit names %q, which was not given to --bazel-results", directory)
				}
				if _, repeated := report.resultUnits[directory]; repeated {
					return refuse("--bazel-results-unit repeats the directory %q", directory)
				}
				report.resultUnits[directory] = unit
			}
		}
	}
	if !commitid.Valid(report.commit) {
		return refuse("--commit is a full commit id (%s), not %q", commitid.Words, report.commit)
	}
	if deadline := value("deadline"); deadline != "" {
		var err error
		if report.deadline, err = time.Parse(time.RFC3339, deadline); err != nil {
			return refuse("--deadline is an RFC 3339 time, such as 2026-12-10T15:04:05Z, not %q", deadline)
		}
	}
	return report, true
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

// bazelReport is one Bazel-mode run: the invocation directories of --bazel-results, each
// reported for unit, or the selection snapshot file of --bazel-selection, for project at commit,
// sent to the Dispatch that DISPATCH_URL names with the bearer DISPATCH_RESULTS_TOKEN holds, both
// read through getenv, over client. deadline is the reporter's total deadline (--deadline), which
// the action sets below the whole report step's timeout-minutes: no request starts at or after
// it, a request still out then is ended, and each report it did not finish has a failed line
// that names it. A zero deadline is none: each request keeps reportBound.
type bazelReport struct {
	results                          []string
	selection, unit, commit, project string
	deadline                         time.Time
	getenv                           func(string) string
	client                           *http.Client
}

// dispatchURL names the variable that holds the base URL of Dispatch, as the dispatch command
// reads it (packages/envoy-client/src/dispatch-config.ts).
const dispatchURL = "DISPATCH_URL"

// reportBound is how long one report request may take: the one bound of a CI job's result write
// (contracts.SpecCheckResultBound, the dispatch command's own), after which a request still out
// is ended and its outcome is unknown. It is under callBound, so a token jobToken.forRequest kept
// or renewed outlasts the request.
const reportBound = contracts.SpecCheckResultBound

// reportAnswerLimit is the most of an answer to a report the reporter reads: an id, or a code and
// its words.
const reportAnswerLimit = 64 << 10

// noRoute starts the error words of Dispatch's router for a method and /api/v2 path it serves no
// route for: "no route for <method> <path>" with 404 noRouteCode (routes/router.go, writeNoRoute),
// the answer of a Dispatch older than the report routes. A 404 with another code is a resource not
// found, and fails.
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

// bazelEntry is one line of the run, in order: a report to send, or a line already decided, the
// unknown line of an invocation whose capture gives no report.
type bazelEntry struct {
	payload *bazelPayload
	line    checkLine
}

// runBazelReports runs report and answers its exit status: 0 when each report was stored or its
// route is not served yet, 1 when a report failed or was not sent, an invocation gave no report
// (unknown) or a line could not be written, and 2, with no request and no line, for a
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
	stored, skipped, failed, unsent, unknown := 0, 0, 0, 0, 0
	for _, entry := range entries {
		l := entry.line
		if p := entry.payload; p == nil {
			unknown++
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
		l.Why = token.redact(l.Why)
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
	say(stderr, "%d Bazel reports stored, %d not reported as Dispatch does not serve their route yet, %d failed, %d not sent, %d invocations unknown, %d aborted tests not reported", stored, skipped, failed, unsent, unknown, aborted)
	if failed > 0 || unsent > 0 || unknown > 0 {
		return 1
	}
	return 0
}

// bazelEntries is each line the run prints, in order, and how many test results Bazel aborted
// across the run's invocations, which no report holds: for --bazel-selection, one report of each
// snapshot of the file (readSelectionFile), and false, after the line that says why, for a file
// it refuses; for --bazel-results, each directory in the order given, as its report batches
// (readBazelResults), or as one unknown line, which no request follows, where it holds no build
// events, its capture cannot be read whole or agree with itself, or it holds no test result.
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
		batches, aborted, err := readBazelResults(directory, report.unit, report.commit, members)
		var why string
		switch {
		case errors.Is(err, errNoBuildEvents):
			why = fmt.Sprintf("UNKNOWN: %s holds no build events, so no target of this invocation is reported", directory)
		case err != nil:
			why = fmt.Sprintf("UNKNOWN: %s: %v, so no target of this invocation is reported", directory, err)
		case len(batches) == 0:
			why = fmt.Sprintf("UNKNOWN: %s: the invocation reported no test result, so no target of this invocation is reported", directory)
		}
		if err == nil && len(aborted) > 0 {
			abortedTests += len(aborted)
			say(stderr, "%s: Bazel posted no result of each test it aborted, so none of them is reported: %s", directory, strings.Join(aborted, ", "))
		}
		if why != "" {
			entries = append(entries, bazelEntry{line: checkLine{Check: "Bazel report of " + invocation, Test: report.unit, Outcome: "unknown", Why: why}})
			continue
		}
		for index, batch := range batches {
			body, err := json.Marshal(batch)
			if err != nil {
				entries = append(entries, bazelEntry{line: checkLine{Check: "Bazel report of " + invocation, Test: report.unit, Outcome: "unknown", Why: fmt.Sprintf("UNKNOWN: %s: %v, so no target of this invocation is reported", directory, err)}})
				break
			}
			entries = append(entries, bazelEntry{payload: &bazelPayload{check: fmt.Sprintf("Bazel report %d of %s", index+1, invocation), test: report.unit, route: "ci-targets", body: body}})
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
	if err := citarget.ValidateGroupMembers(members, commitSHA.MatchString); err != nil {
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

// reportSender sends each report of one run to Dispatch at endpoint for project over client,
// which follows no redirect, ending each request at reportBound or at deadline, where that comes
// first (zero is none).
type reportSender struct {
	endpoint *url.URL
	project  string
	client   *http.Client
	deadline time.Time
}

// newReportSender is the sender of one run's reports. Its client is client following no
// redirect: http.Client sends a POST a 301, 302 or 303 answers on as a GET with no body, so a
// redirect is an answer of its own, which fails.
func newReportSender(endpoint *url.URL, project string, client *http.Client, deadline time.Time) reportSender {
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return reportSender{endpoint: endpoint, project: project, client: &noRedirect, deadline: deadline}
}

// SendBazelReport is the test-only stand-in for the shared sender supplied by the report writer.
// This commit must not be included in a pull request.
func SendBazelReport(s reportSender, p bazelPayload, token *jobToken, stderr io.Writer) (outcome, id, why string) {
	for attempt := range 3 {
		now := time.Now()
		if !s.deadline.IsZero() && !now.Before(s.deadline) {
			if outcome != "" {
				return outcome, id, why
			}
			return "failed", "", "not sent: the reporter's total deadline passed before the request"
		}
		bearer, err := token.forRequest(now, stderr)
		if err != nil {
			return "failed", "", err.Error()
		}
		var wait time.Duration
		outcome, id, why, wait = s.send(p, bearer)
		if wait <= 0 || wait > reportBound || attempt == 2 ||
			!s.deadline.IsZero() && !time.Now().Add(wait).Before(s.deadline) {
			return outcome, id, why
		}
		time.Sleep(wait)
	}
	return outcome, id, why
}

// send POSTs p's body to ${DISPATCH_URL%/}/api/v2/projects/<project>/<route>, with bearer as its
// bearer, and answers its line's outcome, the stored report's id and why (classifyAnswer). A
// request that got no answer, or whose answer was cut, failed, and its outcome is unknown: it may
// have reached Dispatch and been stored.
func (s reportSender) send(p bazelPayload, bearer string) (outcome, id, why string, wait time.Duration) {
	target := s.endpoint.JoinPath("api", "v2", "projects", url.PathEscape(s.project), p.route)
	route := http.MethodPost + " " + target.EscapedPath()
	end, total := time.Now().Add(reportBound), false
	if !s.deadline.IsZero() && s.deadline.Before(end) {
		end, total = s.deadline, true
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(p.body))
	if err != nil {
		return "failed", "", fmt.Sprintf("the request of %s could not be made (%s), so nothing was sent", route, s.hostless(err)), 0
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	answer, err := s.client.Do(request)
	var body []byte
	if err == nil {
		body, err = io.ReadAll(io.LimitReader(answer.Body, reportAnswerLimit))
		answer.Body.Close()
	}
	if err != nil {
		switch {
		case ctx.Err() != nil && total:
			why = fmt.Sprintf("the reporter's total deadline, %s (--deadline), passed while %s was out, so the reporter ended it: the outcome is unknown, and the report may have been stored", s.deadline.UTC().Format(time.RFC3339), route)
		case ctx.Err() != nil:
			why = fmt.Sprintf("%s got no whole answer within %s, so the reporter ended it: the outcome is unknown, and the report may have been stored", route, reportBound)
		default:
			why = fmt.Sprintf("%s got no whole answer (%s): the outcome is unknown, and the report may have been stored", route, s.hostless(err))
		}
		if op, ok := errors.AsType[*net.OpError](err); answer == nil && ctx.Err() == nil && ok && op.Op == "dial" {
			return "failed", "", why, time.Second
		}
		return "failed", "", why, 0
	}
	outcome, id, why = classifyAnswer(route, answer.StatusCode, answer.Header, body)
	if answer.StatusCode == http.StatusTooManyRequests || answer.StatusCode == http.StatusServiceUnavailable {
		wait = time.Second
		if raw := answer.Header.Get("Retry-After"); raw != "" {
			if delay, err := time.ParseDuration(raw + "s"); err == nil && delay > 0 {
				wait = delay
			} else if until, err := http.ParseTime(raw); err == nil && time.Until(until) > 0 {
				wait = time.Until(until)
			}
		}
	}
	return outcome, id, why, wait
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

// classifyAnswer reads Dispatch's answer to a report sent to route: 201 with a nonempty id is
// stored (reported); Dispatch's own router's 404 NO_ROUTE "no route for POST …", with no mark
// of the airlock proxy's own answer, is a route Dispatch does not serve yet (not_reported), which
// stored nothing; every other answer failed, a 2xx with no id among them, whose outcome is
// unknown. A failed answer's why names its status, code and words.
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
	case status == http.StatusNotFound && fromDispatch && decoded && answer.Code == noRouteCode && strings.HasPrefix(answer.Error, noRoute+http.MethodPost+" "):
		return "not_reported", "", fmt.Sprintf("Dispatch does not serve %s yet (404 %s), so no report was written", route, noRouteCode)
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

// bazelModes are the flags each Bazel mode takes, by the flag that names the mode, and the ones
// of them it requires, in the order the action gives them.
var bazelModes = map[string]struct{ takes, required []string }{
	"bazel-results":   {takes: []string{"bazel-results", "unit", "commit", "project", "deadline"}, required: []string{"bazel-results", "unit", "commit", "project"}},
	"bazel-selection": {takes: []string{"bazel-selection", "commit", "project", "deadline"}, required: []string{"bazel-selection", "commit", "project"}},
}

// bazelDirs is the value of --bazel-results: the invocation directories, in the order the flags
// give them, each value as given; bazelArgs refuses an empty one, which names no directory.
type bazelDirs []string

func (d *bazelDirs) String() string { return strings.Join(*d, " ") }

func (d *bazelDirs) Set(path string) error {
	*d = append(*d, path)
	return nil
}

// bazelArgs is the Bazel-mode run the parsed flags give, given naming each flag the arguments
// gave, or false after one line that says why and the usage: both modes at once, a flag the mode
// does not take, a required flag left out or empty, an empty --bazel-results, two directories of
// one invocation (one base name), a --commit that is no 40 lowercase hex, or a --deadline that is
// no RFC 3339 time. --commit is only format-checked: the reports read no file through git.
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
	var foreign string
	flags.Visit(func(f *flag.Flag) {
		if foreign == "" && !slices.Contains(bazelModes[mode].takes, f.Name) {
			foreign = f.Name
		}
	})
	if foreign != "" {
		return refuse("--%s does not go with --%s", foreign, mode)
	}
	if !requireFlags(flags, stderr, bazelModes[mode].required...) {
		return bazelReport{}, false
	}
	value := func(name string) string { return flags.Lookup(name).Value.String() }
	report := bazelReport{selection: value("bazel-selection"), unit: value("unit"), commit: value("commit"), project: value("project")}
	if mode == "bazel-results" {
		report.results = *flags.Lookup("bazel-results").Value.(*bazelDirs)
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
	}
	if !commitSHA.MatchString(report.commit) {
		return refuse("--commit is a commit of 40 lowercase hex characters, not %q", report.commit)
	}
	if deadline := value("deadline"); deadline != "" {
		var err error
		if report.deadline, err = time.Parse(time.RFC3339, deadline); err != nil {
			return refuse("--deadline is an RFC 3339 time, such as 2026-12-10T15:04:05Z, not %q", deadline)
		}
	}
	return report, true
}

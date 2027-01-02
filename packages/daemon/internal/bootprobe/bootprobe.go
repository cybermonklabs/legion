package bootprobe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/backoff"
)

type Retry struct {
	Initial, Max time.Duration
	Attempts     int
}

func (r Retry) Delay(transients int) time.Duration {
	delay := r.Initial
	for n := 0; n < transients && delay < r.Max; n++ {
		delay *= 2
	}
	return min(delay, r.Max)
}

var Daemon = Retry{Initial: 10 * time.Second, Max: 5 * time.Minute}

var Image = Retry{Initial: 10 * time.Second, Max: 5 * time.Minute, Attempts: 6}

type Outcome struct {
	Passed    bool
	Report    ImageReport
	Refusal   error
	Waiting   string
	Pending   string
	RateLimit string
	Until     time.Time
	Waited    time.Duration
	Detail    string
}

func Run(ctx context.Context, name string, retry Retry, log *slog.Logger, attempt func(context.Context) Outcome) error {
	return RunOn(ctx, WallClock{}, name, retry, log, attempt)
}

type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

type WallClock struct{}

func (WallClock) Now() time.Time { return time.Now() }

func (WallClock) Sleep(ctx context.Context, d time.Duration) error {
	return backoff.Sleep(ctx, d)
}

func RunOn(ctx context.Context, clock Clock, name string, retry Retry, log *slog.Logger, attempt func(context.Context) Outcome) error {
	transients := 0
	for {
		if err := ctx.Err(); err != nil {
			return abandoned(name, err)
		}
		outcome := attempt(ctx)
		if err := ctx.Err(); err != nil {
			return abandoned(name, err)
		}
		var delay time.Duration
		switch {
		case outcome.RateLimit != "":
			delay = outcome.Until.Sub(clock.Now())
			log.Warn("boot probe waits out GitHub's rate limit; it runs again at the time GitHub names",
				"probe", name, "until", outcome.Until.UTC().Format(time.RFC3339), "wait", ShownWait(delay),
				"waited", ShownWait(outcome.Waited), "limit", outcome.RateLimit, "detail", outcome.Detail)
		case outcome.Passed:
			return nil
		case outcome.Refusal != nil:
			return outcome.Refusal
		case outcome.Waiting != "":
			delay = retry.Max
			log.Warn("boot probe is waiting on capacity; running it again",
				"probe", name, "detail", outcome.Waiting, "retryIn", delay.String())
		case outcome.Pending != "":
			delay = retry.Initial
			log.Warn("boot probe's work is still running; waiting for it",
				"probe", name, "detail", outcome.Pending, "retryIn", delay.String())
		case retry.Attempts > 0 && transients+1 >= retry.Attempts:
			message := fmt.Sprintf("the %s probe never completed within its retry budget (%d attempts)", name, retry.Attempts)
			if outcome.Detail != "" {
				message += ": " + outcome.Detail
			}
			return errors.New(message)
		default:
			delay = retry.Delay(transients)
			transients++
			label := strconv.Itoa(transients)
			if retry.Attempts > 0 {
				label += "/" + strconv.Itoa(retry.Attempts)
			}
			log.Warn("boot probe failed transiently; waiting to run it again",
				"probe", name, "attempt", label, "retryIn", delay.String(), "detail", outcome.Detail)
		}
		if err := clock.Sleep(ctx, delay); err != nil {
			return abandoned(name, err)
		}
	}
}

func ShownWait(d time.Duration) string { return d.Round(100 * time.Millisecond).String() }

func abandoned(name string, err error) error {
	return fmt.Errorf("the %s probe was abandoned: it was stopped while it ran or waited to run again: %w", name, err)
}

const (
	SessionStorageProbed  = "probed"
	SessionStorageSkipped = "skipped"
)

const sessionStorageMark = "session-storage="

const OKPrefix = "probe-image: OK"

const (
	AgentModelsResolved = "resolved"
	AgentModelsSkipped  = "skipped"
)

const agentModelsMark = "agent-models="

const extensionsMark = "extensions=discovered"

// VwsdRunnableMark appears on the OK line after the virtual workspace executable check passes.
// A virtual workspace image must report `vwsd=runnable` between `omp-resume-in-cwd=<state>` and the
// final `daemon-api-version=<N>` in that record. An older daemon can read a record with the extra
// virtual workspace mark because the existing fields keep their order and the numeric contract
// stays last.
const VwsdRunnableMark = "vwsd=runnable"

const (
	CapabilitiesAll            = "checked"
	CapabilitiesBrowserSkipped = "browser-skipped"
)

const capabilitiesMark = "capabilities="

const modelFallbackMark = "model-fallback="

const (
	ModelFallbackOn     = "on"
	ModelFallbackOff    = "off"
	ModelFallbackUnread = "unread"
)

const ompVersionMark = "omp-version="

const OmpVersionUnread = "unread"

const sessionIDFlagMark = "omp-session-id="

const resumeInCWDFlagMark = "omp-resume-in-cwd="

type OmpFlagState = string

const (
	OmpFlagTaken  OmpFlagState = "taken"
	OmpFlagAbsent OmpFlagState = "absent"
	OmpFlagUnread OmpFlagState = "unread"
)

// OKLine: the worker escapes control characters in the Oh My Pi path so the path stays on that one
// line. ompVersion is the version that ReadOmpVersion read; OKLine writes each run of whitespace in
// it as _, and writes unread when it is empty because no version was read.
func OKLine(omp string, contract int, sessionStorage, agentModels, capabilities, modelFallback, ompVersion, sessionIDFlag, resumeInCWDFlag string, marks ...string) string {
	if ompVersion = strings.Join(strings.Fields(ompVersion), "_"); ompVersion == "" {
		ompVersion = OmpVersionUnread
	}
	extra := ""
	if len(marks) > 0 {
		extra = " " + strings.Join(marks, " ")
	}
	if strings.HasPrefix(omp, `"`) || !utf8.ValidString(omp) || strings.ContainsFunc(omp, func(r rune) bool { return !unicode.IsPrint(r) }) {
		omp = strconv.Quote(omp)
	}
	return fmt.Sprintf("%s (%s) %s%s %s %s%s %s%s %s%s %s%s %s%s %s%s%s daemon-api-version=%d", OKPrefix, omp, sessionStorageMark, sessionStorage, extensionsMark, agentModelsMark, agentModels,
		capabilitiesMark, capabilities, modelFallbackMark, modelFallback, ompVersionMark, ompVersion, sessionIDFlagMark, sessionIDFlag, resumeInCWDFlagMark, resumeInCWDFlag, extra, contract)
}

type ImageReport struct {
	ModelFallback  string
	CapacityWaits  int
	CapacityReason string
}

// Result is the sole success record and its optional preceding NATS user record.
type Result struct {
	OmpPath              string
	Contract             int
	SessionStorage       string
	ExtensionsDiscovered bool
	AgentModels          string
	Capabilities         string
	ModelFallback        string
	OmpVersion           string
	SessionID            OmpFlagState
	ResumeInCWD          OmpFlagState
	VwsdRunnable         bool
	NATSUser             string
}

var (
	ErrMissingResult       = errors.New("missing probe-image: OK record")
	ErrUnconfirmedContract = errors.New("missing or invalid daemon-api-version")
)

const resultPathEnd = ") " + sessionStorageMark
const flagState = `(taken|absent|unread)`

var resultFields = regexp.MustCompile(`^(probed|skipped)` +
	`(?: extensions=(discovered))?(?: agent-models=(resolved|skipped))?(?: capabilities=(checked|browser-skipped))?` +
	`(?: model-fallback=(on|off|unread))?(?: omp-version=([^[:space:][:cntrl:]]+) omp-session-id=` + flagState +
	`(?: omp-resume-in-cwd=` + flagState + `)?)?( vwsd=runnable)? daemon-api-version=([0-9]+)$`)

var finalContract = regexp.MustCompile(` daemon-api-version=[0-9]+$`)

var ansiEscape = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")

var ompVersionField = regexp.MustCompile(` ` + ompVersionMark + `([^ ]+) ` + sessionIDFlagMark)

// StripANSI removes each complete CSI sequence (ESC [ ... final byte), such as a colour, from s.
// ParseResult removes them from the record's omp-version value alone before it checks the record,
// so a record with a coloured omp-version passes, and it refuses a record that holds any other
// control character, or an escape in any other field.
func StripANSI(s string) string { return ansiEscape.ReplaceAllString(s, "") }

const natsUserLabel = "probe-image: nats-nkey-user"
const natsUserPrefix = natsUserLabel + "="

func NATSUserLine(public string) string { return natsUserPrefix + public }

var natsUserRecord = regexp.MustCompile(`^` + natsUserPrefix + `(U[A-Z2-7]+)$`)

// ParseResult validates the records in the complete log response before decoding the result.
func ParseResult(output string) (Result, error) {
	var record, nats string
	for line := range strings.SplitSeq(output, "\n") {
		candidate := strings.TrimLeft(line, " \t\r")
		switch {
		case strings.HasPrefix(candidate, OKPrefix):
			if record != "" {
				return Result{}, errors.New("multiple probe-image: OK records")
			}
			record = line
		case strings.HasPrefix(candidate, natsUserLabel):
			if nats != "" {
				return Result{}, errors.New("multiple nats-nkey-user records")
			}
			if record != "" {
				return Result{}, errors.New("nats-nkey-user record follows the probe-image: OK record")
			}
			nats = line
		default:
			fields, bare := strings.CutPrefix(candidate, sessionStorageMark)
			if !bare {
				end := strings.LastIndex(line, resultPathEnd)
				if end < 0 {
					continue
				}
				fields = line[end+len(resultPathEnd):]
			}
			if resultFields.MatchString(fields) {
				return Result{}, errors.New("probe result fields outside the probe-image: OK record")
			}
		}
	}
	if record == "" {
		return Result{}, ErrMissingResult
	}
	result, err := parseResultLine(record)
	if err != nil {
		return Result{}, err
	}
	if nats != "" {
		match := natsUserRecord.FindStringSubmatch(nats)
		if match == nil {
			return Result{}, errors.New("malformed nats-nkey-user record")
		}
		result.NATSUser = match[1]
	}
	return result, nil
}

func parseResultLine(record string) (Result, error) {
	body, starts := strings.CutPrefix(record, OKPrefix+" (")
	end := strings.LastIndex(body, resultPathEnd)
	if starts && end > 0 {
		marks := body[end+len(resultPathEnd):]
		if at := ompVersionField.FindStringSubmatchIndex(marks); at != nil {
			marks = marks[:at[2]] + StripANSI(marks[at[2]:at[3]]) + marks[at[3]:]
		}
		body = body[:end+len(resultPathEnd)] + marks
		record = OKPrefix + " (" + body
	}
	if !finalContract.MatchString(record) {
		return Result{}, ErrUnconfirmedContract
	}
	malformed := errors.New("malformed probe-image: OK record")
	if !starts || end <= 0 || strings.ContainsFunc(record, unicode.IsControl) {
		return Result{}, malformed
	}
	fields := resultFields.FindStringSubmatch(body[end+len(resultPathEnd):])
	if fields == nil {
		return Result{}, malformed
	}
	contract, err := strconv.Atoi(fields[10])
	if err != nil || contract < 1 {
		return Result{}, ErrUnconfirmedContract
	}
	result := Result{
		OmpPath: body[:end], Contract: contract, SessionStorage: fields[1],
		ExtensionsDiscovered: fields[2] != "", AgentModels: fields[3], Capabilities: fields[4],
		ModelFallback: fields[5], OmpVersion: fields[6], SessionID: fields[7], ResumeInCWD: fields[8], VwsdRunnable: fields[9] != "",
	}
	if result.VwsdRunnable && (fields[2] == "" || fields[3] == "" || fields[4] == "" || fields[5] == "" || fields[8] == "") {
		return Result{}, errors.New("incomplete marked probe-image: OK record")
	}
	if strings.HasPrefix(result.OmpPath, `"`) {
		if path, err := strconv.Unquote(result.OmpPath); err == nil {
			result.OmpPath = path
		}
	}
	return result, nil
}

const (
	ImageProbeRunVariable = "LEGION_IMAGE_PROBE_RUN"
	ImageProbeRunBoot     = "boot"
)

const RoleConfigFilesFlag = "--role-config-files"

func RoleConfigFilesValue(role string, files []string) string {
	return role + "=" + strings.Join(files, ":")
}

func ParseRoleConfigFiles(value string) (string, []string, error) {
	role, joined, ok := strings.Cut(value, "=")
	if !ok || role == "" || joined == "" {
		return "", nil, fmt.Errorf("%s %q is not <role>=<file>[:<file>…]", RoleConfigFilesFlag, value)
	}
	files := strings.Split(joined, ":")
	for _, file := range files {
		if file == "" {
			return "", nil, fmt.Errorf("%s %q names an empty file", RoleConfigFilesFlag, value)
		}
	}
	return role, files, nil
}

const roleOverlaysRefusedPrefix = "probe-image: role-overlays-refused role="

func RoleOverlaysRefusedLine(role, why string) string {
	return roleOverlaysRefusedPrefix + role + ": " + strings.Join(strings.Fields(why), " ")
}

var roleOverlaysRefused = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(roleOverlaysRefusedPrefix) + `(\S+): (.*)$`)

func RoleOverlaysRefused(output string) (role, why string, ok bool) {
	match := roleOverlaysRefused.FindStringSubmatch(output)
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}

const NoVerdictExit = 75

const NoVerdictPrefix = "legion probe-image: worker probe has no verdict: "

func NoVerdictLine(entries []string) string {
	return NoVerdictPrefix + strings.Join(strings.Fields(strings.Join(entries, "; ")), " ")
}

var noVerdict = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(NoVerdictPrefix) + `(.*)$`)

func NoVerdict(output string) (string, bool) {
	match := noVerdict.FindStringSubmatch(output)
	if match == nil {
		return "", false
	}
	return match[1], true
}

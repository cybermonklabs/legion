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

func OKLine(omp string, contract int, sessionStorage, agentModels, capabilities, modelFallback, ompVersion, sessionIDFlag, resumeInCWDFlag string, marks ...string) string {
	if ompVersion = strings.Join(strings.Fields(ompVersion), "_"); ompVersion == "" {
		ompVersion = OmpVersionUnread
	}
	extra := ""
	if len(marks) > 0 {
		extra = " " + strings.Join(marks, " ")
	}
	return fmt.Sprintf("%s (%s) %s%s %s %s%s %s%s %s%s %s%s %s%s %s%s%s daemon-api-version=%d", OKPrefix, omp, sessionStorageMark, sessionStorage, extensionsMark, agentModelsMark, agentModels,
		capabilitiesMark, capabilities, modelFallbackMark, modelFallback, ompVersionMark, ompVersion, sessionIDFlagMark, sessionIDFlag, resumeInCWDFlagMark, resumeInCWDFlag, extra, contract)
}

type ImageReport struct {
	ModelFallback  string
	CapacityWaits  int
	CapacityReason string
}

const markThenContract = `(?: .*)? daemon-api-version=[0-9]+$`

func markPattern(mark string) *regexp.Regexp {
	pattern := `(?m)^` + regexp.QuoteMeta(OKPrefix) + ` .* ` + mark
	if strings.HasSuffix(mark, "=") {
		pattern += `(\S+)`
	}
	return regexp.MustCompile(pattern + markThenContract)
}

func markValue(re *regexp.Regexp, output string) string {
	match := re.FindStringSubmatch(output)
	if match == nil {
		return ""
	}
	return match[1]
}

var agentModelsState = markPattern(agentModelsMark)

func AgentModels(output string) string { return markValue(agentModelsState, output) }

var capabilitiesState = markPattern(capabilitiesMark)

func Capabilities(output string) string { return markValue(capabilitiesState, output) }

var extensionsDiscovered = markPattern(extensionsMark)

func ExtensionsDiscovered(output string) bool { return extensionsDiscovered.MatchString(output) }

var modelFallbackState = markPattern(modelFallbackMark)

func ModelFallback(output string) string { return markValue(modelFallbackState, output) }

var ompVersionState = markPattern(ompVersionMark)

func OmpVersion(output string) string { return markValue(ompVersionState, output) }

var sessionIDFlagState = markPattern(sessionIDFlagMark)

func SessionIDFlag(output string) string { return markValue(sessionIDFlagState, output) }

var resumeInCWDFlagState = markPattern(resumeInCWDFlagMark)

func ResumeInCWDFlag(output string) string { return markValue(resumeInCWDFlagState, output) }

const contractField = " daemon-api-version="

var confirmation = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(OKPrefix) + ` (.*)` + contractField + `([0-9]+)$`)

func ConfirmedContract(output string) (int, bool) {
	contract, _, ok := ConfirmedResult(output)
	return contract, ok
}

// ConfirmedResult reads the contract and vwsd evidence from the first result line that confirms a contract.
func ConfirmedResult(output string) (contract int, vwsdRunnable, ok bool) {
	match := confirmation.FindStringSubmatch(output)
	if match == nil {
		return 0, false, false
	}
	contract, err := strconv.Atoi(match[2])
	if err != nil {
		return 0, false, false
	}
	return contract, hasVwsdEvidence(match[1]), true
}

func hasVwsdEvidence(result string) bool {
	beforeMarker, ok := strings.CutSuffix(result, " "+VwsdRunnableMark)
	if !ok || !strings.HasPrefix(beforeMarker, "(") {
		return false
	}
	pathEnd := strings.LastIndex(beforeMarker, ") "+sessionStorageMark)
	resumeField := strings.LastIndexByte(beforeMarker, ' ')
	if pathEnd < 0 || pathEnd >= resumeField {
		return false
	}
	switch beforeMarker[resumeField+1:] {
	case resumeInCWDFlagMark + OmpFlagTaken, resumeInCWDFlagMark + OmpFlagAbsent, resumeInCWDFlagMark + OmpFlagUnread:
		return true
	default:
		return false
	}
}

const natsUserPrefix = "probe-image: nats-nkey-user="

func NATSUserLine(public string) string { return natsUserPrefix + public }

var natsUser = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(natsUserPrefix) + `(\S+)$`)

func NATSUser(output string) string {
	match := natsUser.FindStringSubmatch(output)
	if match == nil {
		return ""
	}
	return match[1]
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

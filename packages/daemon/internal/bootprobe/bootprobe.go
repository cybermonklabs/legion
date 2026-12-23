// Package bootprobe is what Legion's boot probes share: the retry that waits out a probe's
// transient failures, and the OK line `legion probe-image` prints inside the worker image, which
// the daemon's probe Sandbox reads back from the pod's log (internal/runtime/sandbox/probe.go). The
// daemon's plugin gate, the image's own probe, and the probe Sandbox all run through Run, so a
// probe's verdict means the same thing wherever it ran.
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

// Retry is the wait between attempts whose failure is transient: after the i-th such failure the
// probe waits min(Initial·2^i, Max). Attempts bounds the number of attempts; zero leaves it
// unbounded, so the probe runs until it passes or is refused.
type Retry struct {
	Initial, Max time.Duration
	Attempts     int
}

// Delay is the wait after a transient failure that transients others came before: Initial,
// doubled once for each of them while it is below Max, and at most Max.
func (r Retry) Delay(transients int) time.Duration {
	delay := r.Initial
	for n := 0; n < transients && delay < r.Max; n++ {
		delay *= 2
	}
	return min(delay, r.Max)
}

// Daemon is a daemon's policy (DAEMON_PROBE_RETRY, boot-probes.ts:38-51): 10 s doubling to 5
// min, unbounded. A transient failure is Oh My Pi dying under host load, or an attempt cut off
// before it answered; neither says anything about what is probed, so the daemon waits the load
// out inside its process rather than exiting into a supervisor that relaunches it into the same
// load.
var Daemon = Retry{Initial: 10 * time.Second, Max: 5 * time.Minute}

// Image is `legion probe-image`'s (IMAGE_PROBE_RETRY, boot-probes.ts:53-55): the daemon's backoff
// bounded to six attempts, about five minutes of waiting at worst, because an image build has no
// supervisor and must finish.
var Image = Retry{Initial: 10 * time.Second, Max: 5 * time.Minute, Attempts: 6}

// Outcome is one attempt: passed, with what its OK line said of the image in Report; refused, an
// answer no retry changes; waiting, on a condition outside the probed thing that waiting
// resolves; rate-limited, by GitHub until a time; or neither — transient, with the detail its
// retry is logged with.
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

// Run runs attempt until it passes, is refused, or has failed transiently retry.Attempts times,
// logging each transient failure with the wait before the next attempt. A refusal is returned as
// it is. A waiting outcome is logged with what it waits on and retried after retry.Max, and a
// rate-limited one is logged with the limit and retried at its Until, each counted against neither
// the attempt budget nor the backoff: transient failures before and after it are counted together
// as if it had not happened. A ctx that ends — during an attempt, whatever the attempt then
// returned, or during a wait — ends Run with an error wrapping ctx's, and starts no other attempt.
// It reads and waits on the wall clock; RunOn takes another.
func Run(ctx context.Context, name string, retry Retry, log *slog.Logger, attempt func(context.Context) Outcome) error {
	return RunOn(ctx, WallClock{}, name, retry, log, attempt)
}

// Clock is the time RunOn reads a rate-limited attempt's wait from, and waits each wait out on.
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// WallClock is the clock Run waits on: the time of day, and a timer.
type WallClock struct{}

// Now is the time of day.
func (WallClock) Now() time.Time { return time.Now() }

// Sleep waits d on a timer, or returns ctx's error once ctx ends first (backoff.Sleep).
func (WallClock) Sleep(ctx context.Context, d time.Duration) error {
	return backoff.Sleep(ctx, d)
}

// RunOn is Run on clock: a rate-limited attempt's wait is its Until less clock's Now, and every
// wait between two attempts is clock's Sleep. A caller whose Until comes from the same clock
// (internal/daemon's startWaits) waits on one time throughout, so a test's clock that moves on by
// each wait at once makes a wait for GitHub's reset cost it nothing.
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

// ShownWait is d, a wait for GitHub's rate limit or the start's total of them, as a line or an
// error gives it: to a tenth of a second, so a wait decided as a minute an instant before the line
// reads 1m0s.
func ShownWait(d time.Duration) string { return d.Round(100 * time.Millisecond).String() }

func abandoned(name string, err error) error {
	return fmt.Errorf("the %s probe was abandoned: it was stopped while it ran or waited to run again: %w", name, err)
}

// The session-storage mark's states: SessionStorageProbed once the session-storage probe passed,
// as it does in the image build's run, and SessionStorageSkipped in the daemon's boot run
// (ImageProbeRunBoot), which does not make that probe.
const (
	SessionStorageProbed  = "probed"
	SessionStorageSkipped = "skipped"
)

const sessionStorageMark = "session-storage="

// OKPrefix begins the line `legion probe-image` prints when every probe passed.
const OKPrefix = "probe-image: OK"

// The agent-models mark's states: every task agent Legion's prompts dispatch ran on its own model
// in the probe, or the probe skipped the check, as the image build's does.
const (
	AgentModelsResolved = "resolved"
	AgentModelsSkipped  = "skipped"
)

const agentModelsMark = "agent-models="

const extensionsMark = "extensions=discovered"

// The capabilities mark's states: the probe checked the capability list (internal/capabilities,
// CheckImage) and found every image-site capability present, or found every one present but the
// browser, whose row it left unchecked (`probe-image --skip-browser`: the build of an image for a
// deployment that turns Oh My Pi's browser off, which carries no Chromium). A CLI that predates the
// check prints no mark, having checked none of them.
const (
	CapabilitiesAll            = "checked"
	CapabilitiesBrowserSkipped = "browser-skipped"
)

const capabilitiesMark = "capabilities="

const modelFallbackMark = "model-fallback="

// The model-fallback mark's states. The probe writes one onto the OK line from what Oh My Pi
// answered, and the daemon's capability report (capabilities.Deployment) switches on the one it
// read back, so both ends spell the state here rather than each in its own words. Unread is the
// probe unable to read retry.modelFallback at all, which it reports rather than guessing one of
// the other two: the deployment's own capability report shows that row open.
const (
	ModelFallbackOn     = "on"
	ModelFallbackOff    = "off"
	ModelFallbackUnread = "unread"
)

const ompVersionMark = "omp-version="

// OmpVersionUnread is the omp-version mark of a probe that could not read Oh My Pi's version.
const OmpVersionUnread = "unread"

const sessionIDFlagMark = "omp-session-id="

const resumeInCWDFlagMark = "omp-resume-in-cwd="

// OmpFlagState is the state each Oh My Pi flag mark carries on an OK line (sessionIDFlagMark,
// resumeInCWDFlagMark).
type OmpFlagState = string

// The states of an Oh My Pi flag mark: Oh My Pi's `--help` lists the flag; its help was read and
// lists no such flag; or the probe could not read its help. The probe writes one onto the OK line
// and the daemon's probe Sandbox switches on the one it reads back, so both ends spell the state
// here. Unread is the probe's own failure to tell, and passes no more than absent does. A CLI that
// predates a mark prints no state for it.
const (
	OmpFlagTaken  OmpFlagState = "taken"
	OmpFlagAbsent OmpFlagState = "absent"
	OmpFlagUnread OmpFlagState = "unread"
)

// OKLine is the line OKPrefix begins: the OMP invocation probed, the session-storage mark
// (SessionStorageProbed once the session-storage probe passed, or SessionStorageSkipped in the
// daemon's boot run, which does not make it), the extensions mark, the agent-models mark
// (AgentModelsResolved or AgentModelsSkipped), the capabilities mark (CapabilitiesAll or
// CapabilitiesBrowserSkipped), the model-fallback mark (ModelFallbackOn, ModelFallbackOff, or
// ModelFallbackUnread), the omp-version mark (Oh My Pi's own version, or OmpVersionUnread), the
// omp-session-id and omp-resume-in-cwd marks (each OmpFlagTaken, OmpFlagAbsent, or
// OmpFlagUnread), and the daemon API contract the image's plugin declared, last. The version is
// Oh My Pi's own words, so each whitespace run in it is written as one underscore and the mark
// stays one token; an empty one is written OmpVersionUnread. The daemon's probe Sandbox passes the
// image only on a line that confirms the daemon's own contract (ConfirmedContract) with the
// extensions mark (ExtensionsDiscovered), the agents' models resolved (AgentModels), the whole
// capability list checked (Capabilities: CapabilitiesAll), under an exchange audience --session-id
// taken (SessionIDFlag: OmpFlagTaken), and, for a deployment with an Oh My Pi role,
// --resume-in-cwd taken (ResumeInCWDFlag: OmpFlagTaken), whichever state its session-storage mark
// carries. It keeps the model-fallback mark (ModelFallback) in its ImageReport, and logs the
// omp-version, omp-session-id and omp-resume-in-cwd marks with the pass. A daemon built before a
// mark reads the line as it did: every reader anchors its mark to the line's end alone
// (markThenContract), so a mark added before the contract token moves no other mark.
func OKLine(omp string, contract int, sessionStorage, agentModels, capabilities, modelFallback, ompVersion, sessionIDFlag, resumeInCWDFlag string) string {
	if ompVersion = strings.Join(strings.Fields(ompVersion), "_"); ompVersion == "" {
		ompVersion = OmpVersionUnread
	}
	return fmt.Sprintf("%s (%s) %s%s %s %s%s %s%s %s%s %s%s %s%s %s%s daemon-api-version=%d", OKPrefix, omp, sessionStorageMark, sessionStorage, extensionsMark, agentModelsMark, agentModels,
		capabilitiesMark, capabilities, modelFallbackMark, modelFallback, ompVersionMark, ompVersion, sessionIDFlagMark, sessionIDFlag, resumeInCWDFlagMark, resumeInCWDFlag, contract)
}

// ImageReport is what the daemon keeps of a passed probe: its OK line's model-fallback mark, and
// what the run itself saw of the pool on the way to that line.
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

// AgentModels is the agent-models state an OK line in output carries, and "" when output holds
// none: no OK line, or one from a CLI that predates the agent-model check.
func AgentModels(output string) string { return markValue(agentModelsState, output) }

var capabilitiesState = markPattern(capabilitiesMark)

// Capabilities is the capabilities state an OK line in output carries (CapabilitiesAll, or
// CapabilitiesBrowserSkipped from a probe run with --skip-browser), and "" when output holds none:
// no OK line, or one from a CLI that predates the capability check.
func Capabilities(output string) string { return markValue(capabilitiesState, output) }

var extensionsDiscovered = markPattern(extensionsMark)

// ExtensionsDiscovered is whether an OK line in output carries the extensions mark; false when
// output holds none: no OK line, or one from a CLI that predates the discovery-on pod lane.
func ExtensionsDiscovered(output string) bool { return extensionsDiscovered.MatchString(output) }

var modelFallbackState = markPattern(modelFallbackMark)

// ModelFallback is the model-fallback mark an OK line in output carries, and "" when the line
// carries none: no OK line, or one from a CLI that predates the mark.
func ModelFallback(output string) string { return markValue(modelFallbackState, output) }

var ompVersionState = markPattern(ompVersionMark)

// OmpVersion is the omp-version mark an OK line in output carries, and "" when the line carries
// none: no OK line, or one from a CLI that predates the mark.
func OmpVersion(output string) string { return markValue(ompVersionState, output) }

var sessionIDFlagState = markPattern(sessionIDFlagMark)

// SessionIDFlag is the omp-session-id mark an OK line in output carries, and "" when the line
// carries none: no OK line, or one from a CLI that predates the mark.
func SessionIDFlag(output string) string { return markValue(sessionIDFlagState, output) }

var resumeInCWDFlagState = markPattern(resumeInCWDFlagMark)

// ResumeInCWDFlag is the omp-resume-in-cwd mark an OK line in output carries, and "" when the
// line carries none: no OK line, or one from a CLI that predates the mark.
func ResumeInCWDFlag(output string) string { return markValue(resumeInCWDFlagState, output) }

var confirmation = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(OKPrefix) + ` .* daemon-api-version=([0-9]+)$`)

// ConfirmedContract is the contract an OK line in output confirmed, and false when output holds
// none: no OK line, or one from a CLI that predates the contract check.
func ConfirmedContract(output string) (int, bool) {
	match := confirmation.FindStringSubmatch(output)
	if match == nil {
		return 0, false
	}
	contract, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	return contract, true
}

const natsUserPrefix = "probe-image: nats-nkey-user="

// NATSUserLine is that line for the nkey user whose public key is public.
func NATSUserLine(public string) string { return natsUserPrefix + public }

var natsUser = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(natsUserPrefix) + `(\S+)$`)

// NATSUser is the nkey user's public key a NATSUserLine in output names, and "" when output holds
// none: the probe's environment named no seed, or its CLI predates the line.
func NATSUser(output string) string {
	match := natsUser.FindStringSubmatch(output)
	if match == nil {
		return ""
	}
	return match[1]
}

// ImageProbeRunVariable is the variable that tells `legion probe-image` which run it is, and
// ImageProbeRunBoot its one value: the daemon's probe Sandbox sets the variable to that value in
// its container's env for its boot run. A `legion probe-image` built before the variable ignores
// it and makes every check of the image build's run. No value is the image build's run.
const (
	ImageProbeRunVariable = "LEGION_IMAGE_PROBE_RUN"
	ImageProbeRunBoot     = "boot"
)

// RoleConfigFilesFlag is the `legion probe-image` flag the daemon's probe Sandbox passes once per
// role per whole PI_CONFIG_FILES tail that role starts on — its own `role_config_files`, and
// those files with the overlays of one arm of one declared experiment after them — its value
// RoleConfigFilesValue: the probe reads each value as that role's Oh My Pi will start with it,
// the probe pod's own overlays then the value's, and refuses with a RoleOverlaysRefusedLine when
// one is missing or Oh My Pi refuses them. A role may be named by more than one occurrence, and
// each is read on its own, since the union of two arms is a configuration no launch produces.
// Passed only for a value that names a file, so a deployment that names none probes with the
// command it always had.
const RoleConfigFilesFlag = "--role-config-files"

// RoleConfigFilesValue is one RoleConfigFilesFlag's value: `<role>=<file>:<file>…`, the role's
// overlays in the order its PI_CONFIG_FILES names them.
func RoleConfigFilesValue(role string, files []string) string {
	return role + "=" + strings.Join(files, ":")
}

// ParseRoleConfigFiles reads a RoleConfigFilesValue back into the role and its overlays, refusing
// a value with no role, no file, or an empty entry.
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

// RoleOverlaysRefusedLine is that line for role, why naming the overlay or Oh My Pi's answer, its
// line breaks turned to spaces so the line carries the whole of it.
func RoleOverlaysRefusedLine(role, why string) string {
	return roleOverlaysRefusedPrefix + role + ": " + strings.Join(strings.Fields(why), " ")
}

var roleOverlaysRefused = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(roleOverlaysRefusedPrefix) + `(\S+): (.*)$`)

// RoleOverlaysRefused is the role and the reason of the first RoleOverlaysRefusedLine in output,
// and false when output holds none.
func RoleOverlaysRefused(output string) (role, why string, ok bool) {
	match := roleOverlaysRefused.FindStringSubmatch(output)
	if match == nil {
		return "", "", false
	}
	return match[1], match[2], true
}

// NoVerdictExit is the status `legion probe-image` exits with when a check has no verdict and
// nothing failed: a check the probe's deadline cut. It is EX_TEMPFAIL of sysexits.h, a failure a
// later try can clear, and the probe writes a line that starts with NoVerdictPrefix to stderr
// before it, naming each such check. The daemon's probe Sandbox reads both
// (internal/runtime/sandbox's judge); a daemon of an earlier release reads the exit as a
// refusal, as it reads exit 1.
const NoVerdictExit = 75

// NoVerdictPrefix begins the line `legion probe-image` prints before it exits NoVerdictExit; the
// rest of the line names each check with no verdict, joined by "; ".
const NoVerdictPrefix = "legion probe-image: worker probe has no verdict: "

// NoVerdictLine is that line naming entries, each check with no verdict, joined by "; " with every
// run of white space in them turned to one space, so the line carries the whole of each.
func NoVerdictLine(entries []string) string {
	return NoVerdictPrefix + strings.Join(strings.Fields(strings.Join(entries, "; ")), " ")
}

var noVerdict = regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(NoVerdictPrefix) + `(.*)$`)

// NoVerdict is the text after NoVerdictPrefix of the first line in output that starts with it, and
// false when output holds none.
func NoVerdict(output string) (string, bool) {
	match := noVerdict.FindStringSubmatch(output)
	if match == nil {
		return "", false
	}
	return match[1], true
}

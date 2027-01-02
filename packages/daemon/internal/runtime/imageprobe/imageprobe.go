// Package imageprobe judges the output of a worker image's own `legion probe-image`: the verdict
// that the Agent Sandbox runtime takes from its probe pod's log, and the actor runtime from the
// output an actor's launcher answers launcher_probe_image with. Each runtime says how its run ended
// and names the run and the image in the verdict's words; the judge holds the output to the same
// checks for both.
package imageprobe

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// QuotedBytes is how much of the end of the output a verdict quotes.
const QuotedBytes = 64 << 10

// Transcript is what the judge reads of one run's output: Evidence, the whole output once it was
// read whole; Tail, its end, redacted, which each verdict quotes; and Incomplete, why the output
// was not read whole, which leaves the run with no verdict.
type Transcript struct {
	Evidence, Tail string
	Incomplete     string
}

// Transcribe is the transcript of raw, the output read up to limit bytes: cut says that more was
// left, and readErr why the read ended early. what names the output in Incomplete, as "probe log".
func Transcribe(raw []byte, cut bool, readErr error, limit int, what string) Transcript {
	tail, _ := LastBytes(bytes.NewReader(raw), QuotedBytes)
	tail, _ = redact.Bytes(strings.TrimSpace(redact.Read(tail, cut)), QuotedBytes)
	switch {
	case readErr != nil:
		detail, _ := redact.Bytes(readErr.Error(), 512)
		return Transcript{Tail: tail, Incomplete: what + " read interrupted: " + detail}
	case cut:
		return Transcript{Tail: tail, Incomplete: fmt.Sprintf("%s exceeds %d bytes", what, limit)}
	}
	return Transcript{Evidence: string(raw), Tail: tail}
}

// LastBytes reads r to its end and keeps its last keep bytes, from the first whole line among
// them, after a "…" line when it dropped any.
func LastBytes(r io.Reader, keep int) (string, error) {
	buf, dropped, err := TailBytes(r, keep)
	if err != nil || !dropped {
		return string(buf), err
	}
	rest, _ := DropCutHead(buf)
	return "…\n" + string(rest), nil
}

// DropCutHead drops the part of kept before its first whole line, or before the first byte that
// ends a URL when it holds no line break, so that no cut line or URL is quoted in part.
func DropCutHead(kept []byte) (rest []byte, atLine bool) {
	if newline := bytes.IndexByte(kept, '\n'); newline >= 0 {
		return kept[newline+1:], true
	}
	if end := slices.IndexFunc(kept, redact.EndsURLByte); end >= 0 {
		return kept[end+1:], false
	}
	return nil, false
}

// TailBytes reads r to its end and keeps its last keep bytes, in a buffer of at most twice keep,
// and says whether it dropped any.
func TailBytes(r io.Reader, keep int) ([]byte, bool, error) {
	buf := make([]byte, 0, 2*keep)
	chunk := make([]byte, keep)
	dropped := false
	for {
		n, err := io.ReadFull(r, chunk)
		buf = append(buf, chunk[:n]...)
		if len(buf) > keep {
			dropped = true
			buf = append(buf[:0], buf[len(buf)-keep:]...)
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return buf, dropped, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}

// Probe is what the judge holds one run's output to, and the words its verdicts name the run, the
// image and the runtime's settings with.
//
//   - Subject names the run where a verdict's words start with it: "pod <name>" for a probe pod.
//   - Named names the run where the words say what it did: "the probe pod <name>".
//   - Image names the image a refusal refuses: "worker image <Image> failed its probe".
//   - Contract is the daemon API contract the image must confirm.
//   - VirtualWorkspace requires the vwsd mark, and VWSD names the executable it proves.
//   - NATSUser is the user of the pane seed the daemon hands every pod, which the run must read;
//     empty checks none. NATSSeed says where the run read its seed.
//   - SessionIDWhy says why each new Oh My Pi role starts with --session-id, which the image's Oh My
//     Pi must then take; empty requires nothing. SessionIDFix is the other way out, after a comma.
//   - RequireResumeInCWD requires that the image's Oh My Pi takes --resume-in-cwd.
//   - OverlaysSeen says where the run read a role's overlays from, and OverlaysFix how to mend one
//     that it refused.
type Probe struct {
	Subject, Named, Image string
	Contract              int
	VirtualWorkspace      bool
	VWSD                  string
	NATSUser, NATSSeed    string
	SessionIDWhy          string
	SessionIDFix          string
	RequireResumeInCWD    bool
	OverlaysSeen          string
	OverlaysFix           string
}

// Exit is how the run ended: Failed when it did not end with exit code 0, Code its exit code, and
// Ended the words of a failed run's refusal that say so, as " (exit code 1)".
type Exit struct {
	Failed bool
	Code   int32
	Ended  string
}

var undefinedFlag = regexp.MustCompile(`(?:unknown flag|flag provided but not defined): (-\S+)`)

// Judge is the verdict of a run of p that ended as exit with transcript, and the result the run
// printed when the judge read one. unreadable, when it is set, is asked first for the refusal of a
// failed run whose failure is not the image's.
func Judge(p Probe, exit Exit, transcript Transcript, unreadable func() *bootprobe.Outcome) (bootprobe.Outcome, bootprobe.Result) {
	logTail := transcript.Tail
	refuse := func(format string, args ...any) bootprobe.Outcome {
		return bootprobe.Outcome{Refusal: fmt.Errorf("worker image %s failed its probe: %s", p.Image, fmt.Sprintf(format, args...))}
	}
	if transcript.Incomplete != "" {
		return bootprobe.Outcome{Detail: fmt.Sprintf("%s has no verdict: %s — log tail: %s", p.Subject, transcript.Incomplete, logTail)}, bootprobe.Result{}
	}
	if exit.Failed {
		if exit.Code == bootprobe.NoVerdictExit {
			noVerdict, _ := bootprobe.NoVerdict(logTail)
			return bootprobe.Outcome{Detail: fmt.Sprintf("%s exited %d with no verdict: %s — log tail: %s", p.Subject, exit.Code, noVerdict, logTail)}, bootprobe.Result{}
		}
		if flag := undefinedFlag.FindStringSubmatch(logTail); flag != nil {
			return refuse("%s Failed%s: its legion CLI has no %s, a flag this daemon's probe passes: build the image from this daemon's commit — log tail: %s",
				p.Subject, exit.Ended, flag[1], logTail), bootprobe.Result{}
		}
		if role, why, ok := bootprobe.RoleOverlaysRefused(logTail); ok {
			return bootprobe.Outcome{Refusal: fmt.Errorf("%s refused role %s's Oh My Pi overlays: %s; %s, so the %s's Oh My Pi would not start: %s, or correct role_config_files.%s — log tail: %s",
				p.Named, role, why, p.OverlaysSeen, role, p.OverlaysFix, role, logTail)}, bootprobe.Result{}
		}
		if unreadable != nil {
			if refused := unreadable(); refused != nil {
				return *refused, bootprobe.Result{}
			}
		}
		return refuse("%s Failed%s — log tail: %s", p.Subject, exit.Ended, logTail), bootprobe.Result{}
	}
	result, err := bootprobe.ParseResult(transcript.Evidence)
	switch {
	case errors.Is(err, bootprobe.ErrMissingResult):
		return refuse("%s Succeeded without printing %s — log tail: %s", p.Subject, bootprobe.OKPrefix, logTail), bootprobe.Result{}
	case errors.Is(err, bootprobe.ErrUnconfirmedContract):
		return refuse("%s Succeeded without confirming daemon API contract %d (its legion CLI predates the check) — log tail: %s", p.Subject, p.Contract, logTail), bootprobe.Result{}
	case err != nil:
		return refuse("%s Succeeded with invalid probe evidence: %v — log tail: %s", p.Subject, err, logTail), bootprobe.Result{}
	}
	if result.Contract != p.Contract {
		return refuse("%s Succeeded but confirmed daemon API contract %d, this daemon requires %d — log tail: %s", p.Subject, result.Contract, p.Contract, logTail), result
	}
	if mark := result.AgentModels; mark != bootprobe.AgentModelsResolved {
		if mark == "" {
			mark = "none"
		}
		return refuse("%s Succeeded without resolving the prompt-named agents' models (its OK line's agent-models mark: %s, where the daemon's probe requires %s) — log tail: %s",
			p.Subject, mark, bootprobe.AgentModelsResolved, logTail), result
	}
	if !result.ExtensionsDiscovered {
		return refuse("%s Succeeded without the extensions=discovered mark: its legion CLI predates the discovery-on pod lane and its profile links the plugins a pod names explicitly, which a pod of this daemon would load twice — build the image from this daemon's commit — log tail: %s",
			p.Subject, logTail), result
	}
	if p.VirtualWorkspace && !result.VwsdRunnable {
		return refuse("%s Succeeded without the %s mark: its legion CLI did not confirm it can run %s, which a virtual workspace pod needs — build the image from this daemon's commit — log tail: %s",
			p.Subject, bootprobe.VwsdRunnableMark, p.VWSD, logTail), result
	}
	switch mark := result.Capabilities; mark {
	case bootprobe.CapabilitiesAll:
	case "":
		return refuse("%s Succeeded without checking the capability list (its legion CLI predates the check): build the image from this daemon's commit — log tail: %s", p.Subject, logTail), result
	default:
		return refuse("%s Succeeded without checking the whole capability list (its OK line's capabilities mark: %s, where the daemon's probe requires %s) — log tail: %s",
			p.Subject, mark, bootprobe.CapabilitiesAll, logTail), result
	}
	if result.ModelFallback == "" {
		return refuse("%s Succeeded without reporting model-fallback — log tail: %s", p.Subject, logTail), result
	}
	if p.NATSUser != "" {
		switch got := result.NATSUser; got {
		case p.NATSUser:
		case "":
			return refuse("%s named no nkey user, where the pane seed the daemon hands every pod is user %s: its legion CLI predates the probe's nats-nkey-user line: build the image from this daemon's commit — log tail: %s",
				p.Subject, p.NATSUser, logTail), result
		default:
			got, _ = redact.Bytes(got, 512)
			return bootprobe.Outcome{Refusal: fmt.Errorf("%s read nkey user %s through %s, where the pane seed the daemon hands every pod is user %s: put that seed in that key — log tail: %s",
				p.Named, got, p.NATSSeed, p.NATSUser, logTail)}, result
		}
	}
	version := OmpVersion(result)
	if p.SessionIDWhy != "" && result.SessionID != bootprobe.OmpFlagTaken {
		return refuse("%s — log tail: %s", sessionIDRefusal(p, version, result.SessionID), logTail), result
	}
	if p.RequireResumeInCWD && result.ResumeInCWD != bootprobe.OmpFlagTaken {
		return refuse("%s — log tail: %s", resumeInCWDRefusal(p.Subject, version, result.ResumeInCWD), logTail), result
	}
	return bootprobe.Outcome{Passed: true, Report: bootprobe.ImageReport{ModelFallback: result.ModelFallback}}, result
}

// OmpVersion is the Oh My Pi version the result reports, as a verdict or a log quotes it.
func OmpVersion(result bootprobe.Result) string {
	version, _ := redact.Bytes(result.OmpVersion, 512)
	return version
}

// Passed are the attributes of the log line of a run that passed: what its OK line reported, and
// the end of its output.
func Passed(result bootprobe.Result, tail string) []any {
	return []any{"daemon-api-version", result.Contract, "session-storage", result.SessionStorage, "extensions-discovered", result.ExtensionsDiscovered,
		"agent-models", result.AgentModels, "capabilities", result.Capabilities, "vwsd-runnable", result.VwsdRunnable, "model-fallback", result.ModelFallback,
		"omp-version", OmpVersion(result), "omp-session-id", result.SessionID, "omp-resume-in-cwd", result.ResumeInCWD, "log", tail}
}

func ompFlagEvidence(version, mark, state, flag string) string {
	knownVersion := version != "" && version != bootprobe.OmpVersionUnread
	omp := "its Oh My Pi, whose version the probe could not read,"
	if knownVersion {
		omp = "its Oh My Pi, " + version + ","
	}
	switch state {
	case bootprobe.OmpFlagAbsent:
		return omp + " does not take " + flag + " (" + mark + "=absent: its help lists no such flag)"
	case bootprobe.OmpFlagUnread:
		return "the probe could not read whether " + omp + " takes " + flag + " (" + mark + "=unread: the log tail says why)"
	case "":
		if knownVersion {
			return fmt.Sprintf("its legion CLI predates the %s mark: its OK line reports Oh My Pi %s and nothing that shows it takes %s", mark, version, flag)
		}
		return fmt.Sprintf("its legion CLI predates the %s mark and reports no Oh My Pi version, so nothing shows that its Oh My Pi takes %s", mark, flag)
	default:
		return fmt.Sprintf("its OK line for %s says %s=%s, where the daemon's probe requires %s", omp, mark, state, bootprobe.OmpFlagTaken)
	}
}

func sessionIDRefusal(p Probe, version, flag string) string {
	return fmt.Sprintf("%s Succeeded, but %s; %s "+
		"with --session-id <id> and resumes one by its recorded file with --resume <id>, "+
		"and an Oh My Pi without the flag stops at it (unknown flag: --session-id), so no such role would start: "+
		"use a worker image built with an Oh My Pi that takes --session-id (the cybermonklabs/oh-my-pi releases from v18.18.6-sami.20261117-074351) and a legion that reports it%s",
		p.Subject, ompFlagEvidence(version, "omp-session-id", flag, "--session-id"), p.SessionIDWhy, p.SessionIDFix)
}

func resumeInCWDRefusal(subject, version, flag string) string {
	return fmt.Sprintf("%s Succeeded, but %s; this deployment runs Oh My Pi roles, and the daemon resumes each with --resume-in-cwd, "+
		"so that the session runs in its launch directory rather than in the directory it was saved in, and an Oh My Pi without the flag stops at it (unknown flag: --resume-in-cwd), so no resumed role would start: "+
		"use a worker image built with an Oh My Pi that takes --resume-in-cwd (the cybermonklabs/oh-my-pi releases from v18.18.6-sami.20261203-024609) and a legion that reports it",
		subject, ompFlagEvidence(version, "omp-resume-in-cwd", flag, "--resume-in-cwd"))
}

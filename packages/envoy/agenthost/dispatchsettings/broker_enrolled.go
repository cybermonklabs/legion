package dispatchsettings

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	enrollWaitVar       = "AGENT_SECRETS_ENROLL_WAIT"
	pendingMarker       = "enrollment.pending"
	enrollmentFile      = "enrollment"
	enrollmentErrorFile = "enrollment.error"
	keyWaitFile         = "enrollment.wait"
	pendingMarkerLife   = 160 * time.Second
	defaultEnrollWaitMs = 20_000
	enrollPollInterval  = 100 * time.Millisecond
)

var goDurationPart = regexp.MustCompile(`^(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)`)

var goDurationUnitMs = map[string]float64{
	"ns": 1e-6,
	"us": 1e-3,
	"µs": 1e-3,
	"μs": 1e-3,
	"ms": 1,
	"s":  1_000,
	"m":  60_000,
	"h":  3_600_000,
}

func goDurationMs(text string) (float64, bool) {
	sign := 1.0
	if strings.HasPrefix(text, "-") {
		sign = -1
	}
	rest := text
	if strings.HasPrefix(rest, "-") || strings.HasPrefix(rest, "+") {
		rest = rest[1:]
	}
	if rest == "0" {
		return 0, true
	}
	if rest == "" {
		return 0, false
	}
	total := 0.0
	for rest != "" {
		match := goDurationPart.FindStringSubmatch(rest)
		if match == nil {
			return 0, false
		}
		amount, _ := strconv.ParseFloat(match[1], 64)
		total += amount * goDurationUnitMs[match[2]]
		rest = rest[len(match[0]):]
	}
	if math.IsInf(total, 0) || math.IsNaN(total) {
		return 0, false
	}
	return sign * total, true
}

func enrollWait(env Env) (time.Duration, error) {
	raw := env.trimmed(enrollWaitVar)
	if raw == "" {
		return defaultEnrollWaitMs * time.Millisecond, nil
	}
	ms, ok := goDurationMs(raw)
	if !ok || ms < 0 {
		return 0, newSettingError(enrollWaitVar + " is not a Go duration of zero or more, such as 20s")
	}
	return time.Duration(ms * float64(time.Millisecond)), nil
}

func enrolledBoxKey(ctx context.Context, env Env) (*dpopKey, error) {
	dir := env.trimmed(keyDirVar)
	if dir == "" || env.trimmed(identityVar) != identityMetadata {
		return nil, nil
	}
	wait, err := enrollWait(env)
	if err != nil {
		return nil, err
	}
	pem, found, sawMarker, err := launcherKey(ctx, dir, wait)
	if err != nil {
		return nil, err
	}
	var key *dpopKey
	if found {
		if key, err = importDPoPKey(pem, roleKeyNamed, true); err != nil {
			return nil, err
		}
	}
	unfinished, err := unfinishedEnrollment(dir, found, sawMarker)
	if err != nil {
		return nil, err
	}
	if unfinished != "" {
		return nil, newSettingError(roleKeyNamed + " is not enrolled: the directory holds " + unfinished + ", so this box proves no key of its own in its place and trades nothing until its launcher enrolls it")
	}
	return key, nil
}

func launcherKey(ctx context.Context, dir string, wait time.Duration) (string, bool, bool, error) {
	deadline := time.Now().Add(wait)
	sawMarker := false
	for {
		fresh := freshMarker(dir)
		sawMarker = sawMarker || fresh
		missing := ""
		if fresh {
			missing = missingSessionFiles(dir)
		}
		if missing == "" {
			pem, found, err := readKeyFile(dir)
			return pem, found, sawMarker, err
		}
		if !time.Now().Before(deadline) {
			return "", false, false, newSettingError("wait for " + roleKeyNamed + ": its launcher's " + pendingMarker + " is still there and no " + missing + " within " + enrollWaitVar + "; try again once the launcher has enrolled this box")
		}
		timer := time.NewTimer(enrollPollInterval)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return "", false, false, ctxAbort(ctx)
		}
	}
}

func missingSessionFiles(dir string) string {
	var missing []string
	for _, name := range []string{roleKeyFile, enrollmentFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			missing = append(missing, name)
		}
	}
	return strings.Join(missing, " and ")
}

func freshMarker(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, pendingMarker))
	return err == nil && time.Since(info.ModTime()) < pendingMarkerLife
}

func holds(dir, name string) bool {
	_, err := os.Lstat(filepath.Join(dir, name))
	return err == nil || readErrorCode(err) != "ENOENT"
}

func readEnrollmentFile(dir string) (string, bool, error) {
	raw, err := os.ReadFile(filepath.Join(dir, enrollmentFile))
	if err != nil {
		code := readErrorCode(err)
		if code == "ENOENT" {
			return "", false, nil
		}
		return "", false, newSettingError("read the " + enrollmentFile + " in the directory " + keyDirVar + " names: " + code)
	}
	return decodeUTF8(raw), true, nil
}

func unfinishedEnrollment(dir string, key, sawMarker bool) (string, error) {
	marker := sawMarker || holds(dir, pendingMarker)
	failed := holds(dir, enrollmentErrorFile)
	enrollment, enrolled, err := readEnrollmentFile(dir)
	if err != nil {
		return "", err
	}
	if key && enrolled && hookkit.TrimJS(enrollment) != "" {
		return "", nil
	}
	here := marker || failed || key || enrolled || holds(dir, roleKeyFile) || holds(dir, enrollmentFile) || holds(dir, keyWaitFile)
	if !here {
		return "", nil
	}
	var lacks []string
	if !key {
		lacks = append(lacks, "no "+roleKeyFile)
	}
	switch {
	case !enrolled:
		lacks = append(lacks, "no "+enrollmentFile)
	case hookkit.TrimJS(enrollment) == "":
		lacks = append(lacks, "an empty "+enrollmentFile)
	}
	return strings.Join(lacks, " and "), nil
}

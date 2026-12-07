package githubrate

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Reading is one installation's reading: the line Write logs for the daemon and for Dispatch, and
// the part of cipherd's line (CipherdReading) the three programs share.
type Reading struct {
	Program, Process, Project string // "daemon", "dispatch" or "cipherd"; os.Hostname(); the daemon's project key, "" for Dispatch and cipherd
	AppID, AppSlug            string
	Owner, InstallationID     string
	Installations             int               // how many installations GET /app/installations listed for the App
	Permissions               map[string]string // the installation's permissions as GET /app/installations answered them to the App's JWT
	BeforeReset               bool              // the reading in the last minute before a reset
	Core, GraphQL             Bucket
	Error                     string // set on a failed reading, which then carries no quota of GitHub's
}

// Write logs r, a daemon's or Dispatch's reading, as one record at info, Msg its message: the
// program, the process, the project, the App's id and slug, the installation's owner and id, how
// many installations the App's list held, the installation's permissions as the list named them,
// whether it is the reading before a reset, and each counter's used count, limit, reset (RFC
// 3339), own counts and own content writes by caller kind. A failed reading carries its error
// instead of the counters, held to ErrorLimit bytes (errorText), so a pass still writes one line
// for each installation listed; it names the installation's permissions all the same, since the
// list named them whatever the reading did after it. A line that names no installation, a failed
// or empty list's, names no permissions; one that does names them as an object, {} where the list
// named none. It names neither a counter's own reset nor its ended windows, which cipherd's line
// alone holds (WriteCipherd), whatever r's buckets hold of them.
func Write(log *slog.Logger, r Reading) {
	attrs := make([]slog.Attr, 0, 20)
	attrs = append(attrs, slog.String("program", r.Program), slog.String("process", r.Process))
	attrs = appendInstallation(attrs, r)
	if r.InstallationID != "" {
		attrs = append(attrs, slog.Any("permissions", orEmpty(r.Permissions)))
	}
	attrs = append(attrs, slog.Bool("before_reset", r.BeforeReset))
	if r.Error != "" {
		attrs = append(attrs, slog.String("error", errorText(r.Error)))
	} else {
		attrs = appendOwn(appendQuota(attrs, Core, r.Core), Core, r.Core)
		attrs = appendOwn(appendQuota(attrs, GraphQL, r.GraphQL), GraphQL, r.GraphQL)
	}
	log.LogAttrs(context.Background(), slog.LevelInfo, Msg, attrs...)
}

// WriteConflict logs the reading's conflicting answer and identity, without marking the normal
// reading as failed. The raw counter values remain evidence even when the held window is lower.
func WriteConflict(log *slog.Logger, reading *Reading, resource string, answer *Bucket, conflict error) {
	if conflict == nil {
		return
	}
	log.LogAttrs(context.Background(), slog.LevelWarn, ConflictMsg,
		slog.String("program", reading.Program),
		slog.String("process", reading.Process),
		slog.String("app_id", reading.AppID),
		slog.String("owner", reading.Owner),
		slog.String("installation_id", reading.InstallationID),
		slog.String("counter", resource),
		slog.Int(resource+"_used", answer.Used),
		slog.Int(resource+"_limit", answer.Limit),
		slog.String(resource+"_reset", answer.Reset.UTC().Format(time.RFC3339)),
		slog.String("conflict", conflict.Error()))
}

// ErrorLimit is the most bytes a line's error holds, as a recorded GitHub read's cause does
// (Dispatch's github_read_attempts). A refusal's error carries GitHub's whole body, up to a
// megabyte, and a log store cuts a line that long short or drops it (Cloud Logging at 256 KiB).
const ErrorLimit = 1024

// errorText is value as valid UTF-8, each invalid byte U+FFFD, and where that is longer than
// ErrorLimit bytes, its head cut at a whole character and ended with " … (cut from <n> bytes)", n
// being the valid text's length, the whole inside the limit, so a reader sees that it was cut and
// by how much.
func errorText(value string) string {
	value = strings.ToValidUTF8(value, "\uFFFD")
	if len(value) <= ErrorLimit {
		return value
	}
	marker := " … (cut from " + strconv.Itoa(len(value)) + " bytes)"
	cut := ErrorLimit - len(marker)
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + marker
}

// orEmpty is m, or an empty map where m is nil, so a line writes {} rather than null.
func orEmpty[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return m
}

// appendInstallation is attrs and what both lines name the reading's App and installation by,
// after their program and process and in this order: the project, the App's id and slug, the
// installation's owner and id, and how many installations the App's list held.
func appendInstallation(attrs []slog.Attr, r Reading) []slog.Attr {
	return append(attrs,
		slog.String("project", r.Project),
		slog.String("app_id", r.AppID),
		slog.String("app_slug", r.AppSlug),
		slog.String("owner", r.Owner),
		slog.String("installation_id", r.InstallationID),
		slog.Int("installations", r.Installations),
	)
}

// appendQuota is attrs and GitHub's quota of counter, b: its used count, limit and reset.
func appendQuota(attrs []slog.Attr, counter string, b Bucket) []slog.Attr {
	return append(attrs,
		slog.Int(counter+"_used", b.Used),
		slog.Int(counter+"_limit", b.Limit),
		slog.String(counter+"_reset", b.Reset.UTC().Format(time.RFC3339)),
	)
}

// appendOwn is attrs and the own calls and content writes of counter, b, each {} where none.
func appendOwn(attrs []slog.Attr, counter string, b Bucket) []slog.Attr {
	return append(attrs, slog.Any(counter+"_own", orEmpty(b.Own)), slog.Any(counter+"_own_writes", orEmpty(b.OwnWrites)))
}

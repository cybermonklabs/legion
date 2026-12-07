package githubrate

import (
	"context"
	"log/slog"
	"time"
)

// CipherdReading is one installation's reading as cipherd logs it (WriteCipherd): the Reading,
// whose buckets Counter.Fill fills, and what only cipherd's line holds beside it. Incarnation is
// the 32 hex digits of the random id the process made when it started, Seq the line's place among
// that incarnation's lines for the installation, from 1, Final whether it is the process's stop
// line, and Mints the access-token requests the process sent for the installation since its last
// line, which no window holds.
type CipherdReading struct {
	Reading
	Incarnation string
	Seq         int
	Final       bool
	Mints       int
}

// WriteCipherd logs r as one record at info, Msg its message, with these fields and no others, in
// this order: program, process, incarnation, seq, final, project, app_id, app_slug, owner,
// installation_id, installations, permissions ({} where none) and before_reset; GitHub's quota,
// core_used, core_limit, core_reset, graphql_used, graphql_limit and graphql_reset, or where the
// reading failed, error in their place, held to ErrorLimit bytes (errorText), and none of them,
// never a zero; the own counts, core_own, core_own_writes, graphql_own and graphql_own_writes,
// every one of them on every line, a failed reading's too; core_own_reset and graphql_own_reset
// (RFC 3339), each where that counter's own counts are not empty; mints; and core_ended and
// graphql_ended, each where it holds a window, as a list of objects of reset (RFC 3339), own and
// own_writes, oldest first. Counter.Fill fills what the Counter holds of these.
func WriteCipherd(log *slog.Logger, r CipherdReading) {
	attrs := make([]slog.Attr, 0, 32)
	attrs = append(attrs, slog.String("program", r.Program), slog.String("process", r.Process),
		slog.String("incarnation", r.Incarnation), slog.Int("seq", r.Seq), slog.Bool("final", r.Final))
	attrs = appendInstallation(attrs, r.Reading)
	attrs = append(attrs, slog.Any("permissions", orEmpty(r.Permissions)), slog.Bool("before_reset", r.BeforeReset))
	if r.Error != "" {
		attrs = append(attrs, slog.String("error", errorText(r.Error)))
	} else {
		attrs = appendQuota(appendQuota(attrs, Core, r.Core), GraphQL, r.GraphQL)
	}
	attrs = appendOwn(appendOwn(attrs, Core, r.Core), GraphQL, r.GraphQL)
	attrs = appendOwnReset(appendOwnReset(attrs, Core, r.Core), GraphQL, r.GraphQL)
	attrs = append(attrs, slog.Int("mints", r.Mints))
	attrs = appendEnded(appendEnded(attrs, Core, r.Core), GraphQL, r.GraphQL)
	log.LogAttrs(context.Background(), slog.LevelInfo, Msg, attrs...)
}

// appendOwnReset is attrs and the reset of the window counter's own counts, b's, count in, where
// they are not empty.
func appendOwnReset(attrs []slog.Attr, counter string, b Bucket) []slog.Attr {
	if len(b.Own) == 0 {
		return attrs
	}
	return append(attrs, slog.String(counter+"_own_reset", b.OwnReset.UTC().Format(time.RFC3339)))
}

// endedLine is one ended window as cipherd's line writes it.
type endedLine struct {
	Reset     string         `json:"reset"`
	Own       map[string]int `json:"own"`
	OwnWrites map[string]int `json:"own_writes"`
}

// appendEnded is attrs and the ended windows of counter, b's, where it holds any, oldest first.
func appendEnded(attrs []slog.Attr, counter string, b Bucket) []slog.Attr {
	if len(b.Ended) == 0 {
		return attrs
	}
	windows := make([]endedLine, 0, len(b.Ended))
	for _, ended := range b.Ended {
		windows = append(windows, endedLine{Reset: ended.Reset.UTC().Format(time.RFC3339), Own: orEmpty(ended.Own), OwnWrites: orEmpty(ended.OwnWrites)})
	}
	return append(attrs, slog.Any(counter+"_ended", windows))
}

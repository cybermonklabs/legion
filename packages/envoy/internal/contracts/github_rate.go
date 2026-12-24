package contracts

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/id"
)

// GithubRateKind is the kind of a program's GitHub API use message: one a minute for each scope
// the program counts its calls under, or parts of it where one would take more than 65,536 bytes
// in the stream (githubrateevents.MaxStoredBytes).
const GithubRateKind = "github_rate"

// GithubRateTopicPrefix begins the subject of every github_rate message (GithubRateSubject), on
// Envoy's notification stream, which carries notifications.envoy.github_rate.> for ClickHouse's
// durable.
const GithubRateTopicPrefix = "notifications.envoy." + GithubRateKind + "."

// The scope kinds of a github_rate message, each with a subject form of its own
// (GithubRateSubject).
const (
	GithubRateScopeInstallation = "installation"
	GithubRateScopeApp          = "app"
	GithubRateScopeNone         = "none"
)

// GithubRateSubject is the subject of a github_rate message of scopeKind, its last two tokens the
// scope and its id: an installation's on its account, notifications.envoy.github_rate.<account>._;
// an App's on its id, notifications.envoy.github_rate._app.<app id>; and the none scope's on the
// program that sends it, scopeID, notifications.envoy.github_rate._none.<program>. Each name is
// made one subject token (SanitizeSubjectSegment). No GitHub login begins with "_", so _app and
// _none name no account.
func GithubRateSubject(scopeKind, scopeID, account string) string {
	switch scopeKind {
	case GithubRateScopeInstallation:
		return GithubRateTopicPrefix + SanitizeSubjectSegment(account) + "._"
	case GithubRateScopeApp:
		return GithubRateTopicPrefix + "_app." + SanitizeSubjectSegment(scopeID)
	}
	return GithubRateTopicPrefix + "_none." + SanitizeSubjectSegment(scopeID)
}

// FilterCovers is whether filter, a NATS subject filter, matches every subject subject matches:
// each of its tokens the same as subject's, a * where subject has one token there, or a > that
// takes the rest. A reader whose filter covers notifications.envoy.github_rate.> reads every
// github_rate message.
func FilterCovers(filter, subject string) bool {
	f, s := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, token := range f {
		switch {
		case token == ">":
			return true
		case i >= len(s) || s[i] == ">":
			return false
		case token != "*" && token != s[i]:
			return false
		}
	}
	return len(f) == len(s)
}

// ReadsGithubRateLane is whether a consumer of filter (its single filter, empty where it has none)
// and filters reads every github_rate subject: one of them covers notifications.envoy.github_rate.>
// (FilterCovers).
func ReadsGithubRateLane(filter string, filters []string) bool {
	lane := GithubRateTopicPrefix + ">"
	if filter != "" && FilterCovers(filter, lane) {
		return true
	}
	for _, f := range filters {
		if FilterCovers(f, lane) {
			return true
		}
	}
	return false
}

// GithubRateEnvelope is the envelope of one github_rate message: source the program that sends it
// (dispatch or legion-daemon), the message id as source_event_id and dedupe key, so the stream
// keeps one copy of a message sent again within its duplicate window and a store keeps one row of
// it whatever its copies, a fresh event id and trace id, and payload the message.
func GithubRateEnvelope(program, messageID, subject, summary string, payload []byte) Envelope {
	return Envelope{
		EventID:        id.New(),
		Source:         program,
		SourceEventID:  messageID,
		Topic:          subject,
		DedupeKey:      messageID,
		IssuedAt:       NowMillis(),
		PayloadSummary: OneLineSummary(summary),
		Payload:        string(payload),
		TraceID:        id.New(),
	}
}

// GithubRateSummary is a github_rate envelope's summary: the program, the scope, the seq, and how
// many calls and holds the message counts.
func GithubRateSummary(program, scopeKind, scopeID string, seq int64, calls, holds int) string {
	return "github rate " + program + " " + scopeKind + " " + scopeID + " seq " + strconv.FormatInt(seq, 10) + ": " +
		plural(calls, "call") + ", " + plural(holds, "hold")
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

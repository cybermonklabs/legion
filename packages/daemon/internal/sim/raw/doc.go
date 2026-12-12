// Package raw reads the raw output of each system a recorded window is collected from into the
// facts the reader of a window takes: the daemon's log lines (ParseLogLine), Dispatch's issues and
// events (ParseDispatchEvent, ParseIssue, ParseIssuePage, ParseEventLogPage, ParseSettingsEvent),
// GitHub's REST and GraphQL answers (ParseRepositoryName, ParseMerges, ParsePulls,
// ParsePullRequest, ParsePullFacts, ParseTimeline, ParseRuns, ParseCheckRuns,
// ParseStatuses, ParseRules, ParseGrants, ParseBranchRules, ParseRuleset,
// ParseRulesetHistory, ParseRulesetVersion, ParseRefusal), the launcher's lines (ParseLauncherEntry,
// ParseMemoryGuard), the provider's record (ParseProviderMinute) and the collector's own git
// lines (ParseGitLine). Routes is the one table of the routes the collector reads and of the log
// line kinds the reader keeps.
//
// It also holds the raw directory layout (RawManifest, layout.go), the reader that turns a raw
// directory into a compressed window file of the format window.Format names (Build, MatchKills),
// and two readings of the raw facts that the spec asks of the record: the cause of each removal
// from a merge queue (ClassifyRemoval), and the queue's settings over time with their source
// (ReadQueueSettings, MostGroupsAtOnce).
// Each of those outputs is another system's, so this package holds its own copy of each log
// line's text and of each word another system writes, and takes of the daemon's own packages
// only the window's format (internal/sim/window), the pure history reconstructions
// (internal/sim/recon) and shared signal definitions (internal/signals).
// The files under testdata/captured hold neutralized captures and synthetic
// recorded-fact shapes; CAPTURED.md distinguishes their sources.
// A reader refuses an answer that lacks what it reads or carries it with another JSON type, so
// a renamed member fails the read rather than reading as a zero value.
package raw

package raw

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RawFormat is the version of the raw window directory layout (raw.json's "format").
const RawFormat = 1

// Raw directory layout (native files written by the collector and read by Build):
//
//	<raw>/
//	  raw.json                                 manifest and config (RawManifest), including sha256 of every raw file below
//	  log.jsonl                                daemon structured log lines, one JSON object per line (ParseLogLine)
//	  carried/gates.jsonl                      (optional) pre-reach gate lines and their gathered source digests (SourcedLine)
//	  carried/slots.jsonl                      (optional) outstanding pre-reach grants, selected per issue (CarriedSlotLine)
//	  launcher/log.jsonl                       (optional) issue pod launcher lines, one per line (ParseLauncherEntry)
//	  events/<KEY>.jsonl                       each issue's Dispatch events, oldest first, one per line (ParseDispatchEvent)
//	  settings/events.jsonl                    (optional) project settings events from Dispatch (ParseSettingsEvent)
//	  pulls/<owner>__<repo>/<number>.json      (optional) GitHub REST pull request object (ParsePullRequest)
//	  timelines/<owner>__<repo>/<number>.jsonl (optional) GitHub REST timeline pages, one JSON array page per line (ParseTimeline)
//	  runs/<owner>__<repo>/merge_group.jsonl   (optional) GitHub Actions merge_group run pages, one page per line (ParseRuns)
//	  runs/<owner>__<repo>/pull_request.jsonl  (optional) GitHub Actions pull_request run pages, one page per line (ParseRuns)
//	  rulesets/<owner>__<repo>/<base>.json     (optional) branch rules, ruleset and history/refusal reads (RawRuleset)
//	  merges/<owner>__<repo>.jsonl             (optional) base branch first-parent commits with merge times (RawMerge)
//	  git/<owner>__<repo>.jsonl                (optional) git head-against-base verdicts in ParseGitLine format
//	  git-pairs/<owner>__<repo>.jsonl          (optional) git head-against-head pair verdicts (ParsePairLine)
//	  signals/provider.jsonl                   (optional) model provider minutes, one per line (ParseProviderMinute)
//
// The remaining paths are legacy capacity inputs read locally from committed or previously
// collected directories. Native collection no longer writes them; capacity facts come from the
// ci-reading.py bundle.
//
//	capacity/discovery.json                 (optional) the census repository's discovery scope (CensusRepository alone)
//	capacity/<owner>__<repo>/inventory.jsonl (optional) the census repository's every unfiltered PR page with request and pagination evidence
//	capacity/<owner>__<repo>/census/*.jsonl   (optional) the census repository's base-filtered PR listing pages
//	capacity/<owner>__<repo>/runs.jsonl      (optional) all-event workflow run pages
//	capacity/<owner>__<repo>/jobs/*.jsonl    (optional) each run's filter=all jobs, including steps and attempts
//	capacity/<owner>__<repo>/checks-all/*.jsonl (optional) each head's filter=all check runs, every report with App identity and own times
//	capacity/<owner>__<repo>/checks/*.jsonl  (optional) an earlier collector's filter=latest check runs: verified and kept, never an input
//	capacity/<owner>__<repo>/commits/*.jsonl (optional) PR commits, linked/null authors and verification
//	capacity/<owner>__<repo>/activity/*.jsonl (optional) complete ref activity, source repository in the filename
//	capacity/<owner>__<repo>/permissions/*.json (optional) reviewer permission and read time
//	capacity/<owner>__<repo>/sources/*.json  (optional) immutable workflow/CODEOWNERS blobs or explicit unreadability
//	capacity/<owner>__<repo>/checkout/*.json (optional) checkout lines, original log digest and read time only
//	capacity/<owner>__<repo>/cancel-logs/<job>.json (optional) an actor job's allowlisted cancellation lines, its act, original log digest and read time only
//	capacity/<owner>__<repo>/cancel-diagnostics/<run>.json (optional) a cancelled run's one check run's concurrency and forced-cancel annotations and response digest only
//	capacity/<owner>__<repo>/traced-runs/<run>.json (optional) a run a trace manifest names, as GitHub's single-run read served it
//	capacity/<owner>__<repo>/traced-jobs/<run>.jsonl (optional) that run's filter=all jobs of every attempt, including steps
//	capacity/<owner>__<repo>/workflows.jsonl (optional) workflow ID/path listing pages
//	capacity/<owner>__<repo>/coverage.json   (optional) reach, read time, candidate revision and occupancy-only role
const (
	RawManifestFile = "raw.json"
	RawLogFile      = "log.jsonl"
	RawLauncherFile = "launcher/log.jsonl"
	RawEventsDir    = "events"
	RawSettingsFile = "settings/events.jsonl"
	RawPullsDir     = "pulls"
	RawTimelinesDir = "timelines"
	RawRunsDir      = "runs"
	RawRulesetsDir  = "rulesets"
	RawMergesDir    = "merges"
	RawGitDir       = "git"
	RawGitPairsDir  = "git-pairs"
	RawProviderFile = "signals/provider.jsonl"
)

// RawManifest is the top-level configuration and file integrity manifest stored in <raw>/raw.json.
type RawManifest struct {
	Format          int              `json:"format"`
	Project         string           `json:"project"`
	From            time.Time        `json:"from"`
	To              time.Time        `json:"to"`
	Before          window.Duration  `json:"before,omitempty"`
	After           window.Duration  `json:"after,omitempty"`
	Parts           []RawPart        `json:"parts"`
	Caps            []window.CapAt   `json:"caps,omitempty"`
	P0Bounds        []window.BoundAt `json:"p0Bounds,omitempty"`
	TickInterval    window.Duration  `json:"tickInterval"`
	GateSteps       []string         `json:"gateSteps,omitempty"`
	DefaultAssignee string           `json:"defaultAssignee,omitempty"`
	// Collector is the commit the collection that finished the directory ran from, and Collectors
	// every commit that wrote part of it, in order, where a resume by another collector carried
	// it on; a directory one collector wrote whole names that one in Collector alone.
	Collector        string   `json:"collector,omitempty"`
	Collectors       []string `json:"collectors,omitempty"`
	Lines            []string `json:"lines,omitempty"`
	MissingAncestors []string `json:"missingAncestors,omitempty"`
	// Skipped is each repository the collector read nothing of (`--skip-repository`), with the
	// issues that name it; Unread is each other input it could not read, with why. The window lists
	// both among the inputs it lacks.
	Skipped []RawSkipped             `json:"skipped,omitempty"`
	Unread  []window.UnreadableInput `json:"unread,omitempty"`
	// Renamed is each repository GitHub renamed whose rename the collector followed: the name an
	// input of the window gives it and the canonical name it was read under. The window names the
	// canonical one everywhere and lists each rename among its inputs.
	Renamed []RawRenamed `json:"renamed,omitempty"`
	// OccupancyRepositories records legacy runs-and-jobs-only coverage over each stated reach.
	OccupancyRepositories []OccupancyRepository `json:"occupancy_repositories,omitempty"`
	// CensusRepository is the canonical name of the one repository whose pull requests a legacy
	// collection discovered. Native collection leaves it empty and records no pull request
	// population, however many repositories it reads. Local readers keep this field.
	CensusRepository string `json:"census_repository,omitempty"`
	// Files maps every raw input file's slash-separated path relative to the raw directory to its
	// lower-case hex sha256 digest.
	Files map[string]string `json:"files"`
}

// RawPart names one release part configured by the caller or collector.
// Start is the earliest time for the part. Build takes the first completed boot in the window's
// reach whose `legion daemon started` readiness is at or after Start, and starts the part's From
// at that boot's process start (Boot.At), before readiness; a boot with no process-start marker
// starts it at readiness (resolveParts).
type RawPart struct {
	Start   time.Time `json:"start"`
	Release string    `json:"release"`
	Commit  string    `json:"commit"`
	Rule    string    `json:"rule"`
}

// RawSkipped is a repository the collector was told to read nothing of, of GitHub or of git, and
// the issues whose events name it, sorted.
type RawSkipped struct {
	Repo   string   `json:"repo"`
	Issues []string `json:"issues,omitempty"`
}

// RawRenamed is a repository GitHub renamed: the name an input of the window gives it (From) and
// the canonical name GitHub answers a read of that name with, the full_name of
// GET /repos/<owner>/<name> once its redirect is followed (To).
type RawRenamed struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// RawMerge is one line of merges/<owner>__<repo>.jsonl: a first-parent commit of a base branch
// with GitHub's merge time (when Event is true) or committer time (when Event is false).
type RawMerge struct {
	SHA       string    `json:"sha"`
	At        time.Time `json:"at"`
	Committed time.Time `json:"committed,omitzero"`
	Branch    string    `json:"branch"`
	PR        int       `json:"pr,omitempty"`
	Event     bool      `json:"event,omitempty"`
}

// RawRuleset is the JSON object stored in rulesets/<owner>__<repo>/<base>.json holding the raw
// GitHub REST responses read for one base branch's merge queue settings.
type RawRuleset struct {
	ReadAt          time.Time         `json:"readAt"`
	BranchRules     json.RawMessage   `json:"branchRules"`
	Ruleset         json.RawMessage   `json:"ruleset,omitempty"`
	HistoryVersions []json.RawMessage `json:"historyVersions,omitempty"`
	HistoryRefusal  string            `json:"historyRefusal,omitempty"`
}

// PairLineKind values for git-pairs/<owner>__<repo>.jsonl.
const (
	GitPairKind        = "pair"
	GitPairMissingKind = "missing"
	GitPairBoundReason = "pair-bound"
)

// PairVerdictLine is one parsed line of git-pairs/<owner>__<repo>.jsonl.
type PairVerdictLine struct {
	Kind      string `json:"kind"`
	PR1       int    `json:"pr1"`
	Head1     string `json:"head1"`
	PR2       int    `json:"pr2"`
	Head2     string `json:"head2"`
	Conflict  bool   `json:"conflict,omitempty"`
	PathCount int    `json:"pathCount,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// RemovalReasonEntry is one entry of the JSON file passed to --removal-reasons (read once outside
// collection with GitHub GraphQL).
type RemovalReasonEntry struct {
	Repo    string    `json:"repo"`
	PR      int       `json:"pr"`
	EventID int64     `json:"eventId,omitempty"`
	At      time.Time `json:"at,omitzero"`
	Reason  string    `json:"reason"`
}

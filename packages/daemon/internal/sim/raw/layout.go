package raw

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RawFormat is the version of the raw window directory layout (raw.json's "format").
const RawFormat = 1

// Raw directory layout (written by the collector and read by Build):
//
//	<raw>/
//	  raw.json                                 manifest and config (RawManifest), including sha256 of every raw file below
//	  log.jsonl                                daemon structured log lines, one JSON object per line (ParseLogLine)
//	  carried/gates.jsonl                      (optional) pre-reach gate lines and their gathered source digests (SourcedLine)
//	  carried/slots.jsonl                      (optional) outstanding pre-reach grants, selected per issue (CarriedSlotLine)
//	  launcher/log.jsonl                       (optional) issue pod launcher lines, one per line (ParseLauncherEntry)
//	  issues/<KEY>.json                        (optional) first issue detail response; only immutable created_at is a window fact (ParseIssue)
//	  events/<KEY>.jsonl                       each issue's Dispatch events, oldest first, one per line (ParseDispatchEvent)
//	  settings/events.jsonl                    (optional) project settings events from Dispatch (ParseSettingsEvent)
//	  pulls/<owner>__<repo>/<number>.json      (optional) GitHub REST pull request object (ParsePullRequest)
//	  timelines/<owner>__<repo>/<number>.jsonl (optional) GitHub REST timeline pages, one JSON array page per line (ParseTimeline)
//	  prfacts/<owner>__<repo>/<number>.json   (optional) GraphQL pull fields and all selected timeline pages (RawPullFacts)
//	  checks/<owner>__<repo>/<sha>.jsonl      (optional) REST check-run pages, one {total_count,check_runs:[...]} per line
//	  statuses/<owner>__<repo>/<sha>.jsonl    (optional) REST commit-status pages, one array per line; [] is a read
//	  rules/<owner>__<repo>.json              (optional) full applicable rulesets and classic branch protection (RawRules)
//	  grants/<owner>__<repo>.json             (optional) repository and organization grant reads (RawGrants)
//	  audit/<owner>.jsonl                     (optional) retained audit entries, oldest first, one object per line
//	  runs/<owner>__<repo>/merge_group.jsonl   (optional) GitHub Actions merge_group run pages, one page per line (ParseRuns)
//	  runs/<owner>__<repo>/pull_request.jsonl  (optional) GitHub Actions pull_request run pages, one page per line (ParseRuns)
//	  rulesets/<owner>__<repo>/<base>.json     (optional) branch rules, ruleset and history/refusal reads (RawRuleset)
//	  merges/<owner>__<repo>.jsonl             (optional) base branch first-parent commits with merge times (RawMerge)
//	  git/<owner>__<repo>.jsonl                (optional) git head-against-base verdicts in ParseGitLine format
//	  git-pairs/<owner>__<repo>.jsonl          (optional) git head-against-head pair verdicts (ParsePairLine)
//	  signals/provider.jsonl                   (optional) model provider minutes, one per line (ParseProviderMinute)
//
// Recorded-fact file JSON (timestamps below stand for RFC 3339 strings).
// prfacts/ holds the selected pullRequest object, not a batch envelope:
//
//	{"isDraft":false,"headRefName":"legion/ACME-1","baseRefName":"main",
//	 "createdAt":"timestamp","stack":null,
//	 "timelineItems":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":"cursor"},"totalCount":125},
//	 "complete":true,"stacks":[{"number":7,"baseRefName":"main"},{"number":8,"refusal":"text"}]}
//
// stack is null or {number,baseRefName}. nodes are oldest first:
// {__typename,createdAt} for ConvertToDraftEvent and ReadyForReviewEvent;
// {__typename,createdAt,beforeCommit:{oid},afterCommit:{oid}} for HeadRefForcePushedEvent;
// {__typename,createdAt,previousRefName,currentRefName} for BaseRefChangedEvent;
// {__typename,createdAt,stackId,stackNumber} for AddedToStackEvent and RemovedFromStackEvent.
// The collector joins every selected page's nodes and keeps its final pageInfo.
// complete states whether every page was read; totalCount is NOT a filtered count.
// A failed whole pull read can instead be {"refusal":"text"}.
//
// checks/ has one REST page per line:
//
//	{"total_count":1,"check_runs":[{"id":1,"name":"ci/test",
//	 "app":{"id":7,"slug":"legion-reviewer"},"head_sha":"<sha>",
//	 "status":"completed","conclusion":"success","started_at":"timestamp","completed_at":"timestamp"}]}
//
// conclusion, started_at and completed_at may be null; a completed run must
// name completed_at. A skipped run can start after it completes.
// statuses/ has one REST array page per line:
//
//	[{"context":"ci/status","state":"success","created_at":"timestamp"}]
//
// [] is a successful status read. The head of both result files is their file name.
// REST answers may retain extra members; the parser takes only the listed fields.
//
// rules/ is:
//
//	{"readAt":"timestamp","repositoryId":1,"defaultBranch":"main","rulesets":[<full REST ruleset>],
//	 "rulesetsRefusal":"optional text","organizationRulesetsRefusal":"optional text",
//	 "classic":{"main":{"protection":<full REST protection>},"release":{"none":true},"topic":{"refusal":"text"}}}
//
// A full ruleset has id, name, target, source_type, enforcement,
// conditions:{ref_name:{include,exclude},repository_name:{include,exclude},
// repository_id:{repository_ids}} and rules:[{type,parameters}], without REST rule ids.
// required_status_checks parameters hold required_status_checks:[{context,integration_id}].
// Classic protection holds required_status_checks:{contexts:[],checks:[{context,app_id}]}
// or required_status_checks:null. A 404 whose body states "Branch not protected" writes
// none:true; any other 404 or non-2xx refusal writes refusal, which is unread.
//
// grants/ is:
//
//	{"readAt":"timestamp","collaborators":[{"login":"alice","role_name":"write","permissions":{<boolean flags>}}],
//	 "teams":[{"slug":"reviewers","permission":"push","parent":null,"members":[{"login":"alice"}]}],
//	 "organization":{"default_repository_permission":"read"},
//	 "members":{"admin":[],"member":[{"login":"alice"}]},
//	 "installations":{"total_count":1,"installations":[{"id":70,"app_id":7,"app_slug":"legion-reviewer",
//	   "repository_selection":"all","permissions":{"contents":"write"},"suspended_at":null}]},
//	 "refusals":{"collaborators":"text","team:reviewers:members":"text"}}
//
// Collaborator flags are admin, maintain, push, triage and pull. Team parent
// is null or {slug}; include parent-chain teams with permission:"" for no direct
// repository grant. Members are the two role-filtered REST lists. Each grants
// piece may be omitted only as unread, with its refusal where available:
// collaborators, teams, organization, members:admin, members:member,
// installations, team:<slug>:members or team:<slug>:parent.
//
// audit/ has one retained GitHub object per line, oldest first:
//
//	{"@timestamp":983790000000,"action":"repo.update_member","repo":"acme/repo-1",
//	 "user":"alice","old_repo_permission":"read","new_repo_permission":"write",
//	 "old_permissions":"{\"push\":false,\"pull\":true}"}
//
// Keep @timestamp (epoch milliseconds), action, repo, branch, user, invitee,
// permission, old_repo_permission, new_repo_permission, old_permissions, team,
// name_was, integration, repository_selection, permissions, repositories_added_names,
// repositories_removed_names, permissions_added, permissions_upgraded,
// permissions_downgraded, permissions_removed, permissions_unchanged,
// old_default_repository_permission, new_default_repository_permission,
// ruleset_id, ruleset_name, ruleset_source_type, ruleset_enforcement,
// ruleset_old_enforcement, ruleset_conditions, ruleset_rules, ruleset_bypass_actors,
// ruleset_conditions_added/deleted/updated, ruleset_rules_added/deleted/updated,
// ruleset_bypass_actors_added/deleted and old_required_status_checks where present.
// JSON-valued audit fields can be JSON text inside a string. No actor, request
// or token metadata is needed. Recorded states the interval and families read.
const (
	RawManifestFile = "raw.json"
	RawLogFile      = "log.jsonl"
	RawLauncherFile = "launcher/log.jsonl"
	RawEventsDir    = "events"
	RawIssuesDir    = "issues"
	RawSettingsFile = "settings/events.jsonl"
	RawPullsDir     = "pulls"
	RawTimelinesDir = "timelines"
	RawRunsDir      = "runs"
	RawPullFactsDir = "prfacts"
	RawChecksDir    = "checks"
	RawStatusesDir  = "statuses"
	RawRulesDir     = "rules"
	RawGrantsDir    = "grants"
	RawAuditDir     = "audit"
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
	// issues that name it; Unread is each other input it could not read, with why.
	// Fact kinds become scoped Repository.UnreadSpans; other kinds remain Unreadable.
	Skipped []RawSkipped             `json:"skipped,omitempty"`
	Unread  []window.UnreadableInput `json:"unread,omitempty"`
	// Renamed is each repository GitHub renamed whose rename the collector followed: the name an
	// input of the window gives it and the canonical name it was read under. The window names the
	// canonical one everywhere and lists each rename among its inputs.
	Renamed []RawRenamed `json:"renamed,omitempty"`
	// Recorded names the repository or owner, kind and interval actually read.
	// Audit records additionally name every family read, even for an empty file.
	Recorded []RawRecorded `json:"recorded,omitempty"`
	// Files maps every raw input file's slash-separated path relative to the raw directory to its
	// lower-case hex sha256 digest.
	Files map[string]string `json:"files"`
}

// RawRecorded is one completed collection interval.
// Kind audit uses Owner and Families (repo, team, org, integration_installation,
// repository_ruleset, protected_branch); fact kinds use Repo or Owner.
// A failed piece is an Unread entry, with Repo or Owner, Kind, Subject, From, To
// and Reason. Subjects are #number, a head SHA, a branch or a reviewer login.
// Older unread entries can instead prefix Subject with owner/repo# or owner/repo:.
type RawRecorded struct {
	Repo     string    `json:"repo,omitempty"`
	Owner    string    `json:"owner,omitempty"`
	Kind     string    `json:"kind"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Families []string  `json:"families,omitempty"`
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

# ci-ok's classes, derived from the caller's own selection formula by ci-job-graph.jq.
# selected_by maps a job to {key, hold, schedule}; ci-ok reconstructs that formula from the
# aggregate payload. pull_request_only and always_run retain their existing accounting roles.
# A negative test, multiple selectors, or an unread aggregate/per-job read is unclassified.
#
# $markers is {job: the line comment of its key}, which ci-ok-classes.sh reads before the
# conversion to JSON drops every comment. Two markers are read; a comment that opens like one and
# is neither stops the program, naming the job, as does a rank two jobs carry:
#   `ci-ok: outside its accounting`  the job is outside ci-ok's accounting: exempt, in no class.
#   `ci-release-comparison: <rank>`  the job may start on the release comparison (rule 29 of
#                                    check-ci-filters.sh); release_comparison lists those jobs in
#                                    the order of their ranks, positive integers. The marker leaves
#                                    the job in its class.
include "ci-job-graph" {search: "./"};

def _exemption: "ci-ok: outside its accounting";
def _release: "ci-release-comparison: ";
def _marked:
  [$markers | to_entries[] | .key as $job | .value as $comment
   | if $comment == _exemption then {job: $job, exempt: true}
     elif ($comment | startswith(_release)) then
       ($comment | ltrimstr(_release)) as $rank
       | if $rank | test("^[1-9][0-9]*$") then {job: $job, rank: ($rank | tonumber)}
         else error("job \($job)'s key line carries `# \($comment)`, and a release-comparison rank is a positive integer: `# \(_release)<rank>`") end
     elif ($comment | startswith("ci-ok:") or startswith("ci-release-comparison")) then
       error("job \($job)'s key line carries `# \($comment)`, which is no marker: `# \(_exemption)` holds a job outside ci-ok's accounting, and `# \(_release)<rank>` admits it to the release comparison")
     else empty end];
def selection_mentions:
  [match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)"; "g") | .captures[0].string]
  | map(select(IN("matched_filters", "requested_jobs", "refusal") | not)) | unique;

_marked as $marked
| [$marked[] | select(.exempt) | .job] as $exempt
| ([$marked[] | select(.rank)] | group_by(.rank)) as $ranks
| (if any($ranks[]; length > 1) then
     first($ranks[] | select(length > 1))
     | error("jobs \(map(.job) | join(", ")) carry release-comparison rank \(.[0].rank): each rank orders one job")
   else [$ranks[][0].job] end) as $release
| [(.jobs // {}) | to_entries[] | select(.key as $job | $exempt | index($job) | not)
   | (.value.if // "" | tostring | selection_condition) as $read
   | {job: .key, selectors: $read.selectors,
      unread: ($read.remainder | selection_mentions), negative: $read.negative,
      pull_request: ((.value.if // "") | tostring | test("github\\.event_name\\s*==\\s*'pull_request'"))}
   | .classed = ((.selectors | length) <= 1 and (.unread | length) == 0 and (.negative | length) == 0)]
| {selected_by: (map(select(.classed and (.selectors | length) == 1)
       | {key: .job, value: (.selectors[0] | {key, hold, schedule})}) | from_entries),
   pull_request_only: [.[] | select(.classed and (.selectors | length) == 1 and .pull_request) | .job],
   always_run: [.[] | select(.classed and (.selectors | length) == 0) | .job],
   unclassified: (map(select(.classed | not)
       | {key: .job, value: ([.selectors[].key, .negative[].key, .unread[]] | unique)}) | from_entries),
   exempt: $exempt,
   release_comparison: $release}

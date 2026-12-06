# ci-ok's classes, derived from the caller's own selection formula by ci-job-graph.jq.
# selected_by maps a job to {key, hold, schedule}; ci-ok reconstructs that formula from the
# aggregate payload. pull_request_only and always_run retain their existing accounting roles.
# A negative test, multiple selectors, or an unread aggregate/per-job read is unclassified.
# Exemptions remain CI_OK_EXEMPT until the separate marker cutover.
include "ci-job-graph" {search: "./"};

def exempt: (.env.CI_OK_EXEMPT // "[]") | fromjson;
def selection_mentions:
  [match("needs\\.changes\\.outputs\\.([A-Za-z0-9_-]+)"; "g") | .captures[0].string]
  | map(select(IN("matched_filters", "requested_jobs", "refusal") | not)) | unique;

exempt as $exempt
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
       | {key: .job, value: ([.selectors[].key, .negative[].key, .unread[]] | unique)}) | from_entries)}

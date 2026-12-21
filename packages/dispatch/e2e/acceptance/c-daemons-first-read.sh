#!/usr/bin/env bash
# Keeps what the check c-daemons-first judges of production, in the deployment's evidence storage,
# for c-daemons-first-judge.ts: production Dispatch's own lines about the Legion daemons and the
# creation hold, each daemon's running state and deploys, and the hold's read route. The repository
# names no private infrastructure, so every deployment value is a required input.
#
# Inputs, each required: DISPATCH_URL (production Dispatch) and DISPATCH_TOKEN or
# DISPATCH_TOKEN_FILE (a Dispatch bearer, read here and never printed); DAEMONS, a
# `PROJECT=program` pair for each daemon legion_settings names, its program as
# `dispatch deploys --repo cybermonklabs/legion` names it; VISIBLE_PROJECTS, the project keys the
# issue's readers see, or `none`; PLACEHOLDER_KEY, at least 32 characters, the key of each other
# project's placeholder, which the secrets broker puts in this script's environment
# (`agent-secrets <name>=PLACEHOLDER_KEY -- bash c-daemons-first-read.sh`) and which no kept file and
# no argument of a command holds; EVIDENCE_PATH, the gs:// folder the kept files go to, ending in
# `/`; BROKER_NAMESPACE and BROKER_DEPLOYMENT, the secrets broker's Kubernetes Deployment, whose
# BROKER_EXCHANGE_ACCOUNTS holds each daemon's exchange entry. A look (READ=look, the default) also
# takes LOGGING_PROJECT, LOGGING_CLUSTER, LOGGING_NAMESPACE, LOGGING_CONTAINER and LOGGING_LOG, the
# logging project and production Dispatch's cluster, namespace, container and log; FROM, the time
# its read starts (YYYY-MM-DDTHH:MM:SSZ): for the first look, the start of the first production
# process whose commit holds the merge, and for each later one the FROM the look before it printed;
# MERGE_SHA, the merge commit that brought the creation hold; and CONTRACT_MERGE_SHA, the merge
# commit of the daemon's contract entry gate-blocks-from-dispatch.
#
# A look. Dispatch's clock first: the Date of its answer to GET /api/v2/server-processes, the
# process registry, whose live processes' commits the look keeps. The look reads from FROM to ten
# minutes before that clock, since Logging can take an entry in after a read of its time has run,
# and only within 25 days of FROM, the bound under which the project's 30-day log read still holds
# every line. Then `gcloud logging read` of production Dispatch's own lines in that span, by
# timestamp: the stack's cluster, namespace, container and log, since staging and test stacks write
# the same lines into the same project, and among those the declaration, landing and storage guard
# lines (dispatch-daemon-declaration/v1, dispatch-first-widened-content/v1,
# dispatch-storage-guard-refused/v1), each process's opening github-native-cost-receipt/v1 receipt,
# which names the commit its pod runs, and the access lines that carry the daemon note. Then each
# daemon's exchange entry from the broker's Deployment, its pods from `kubectl get pods` in the
# namespace of the ServiceAccount the entry names, its deploy record from GET
# /api/v1/deploys?repo=cybermonklabs/legion, the start of the run attempt that record names from
# `gh run view`, and GitHub's compare of each commit a Dispatch process ran with MERGE_SHA and of
# each commit a daemon's record names with CONTRACT_MERGE_SHA. c-daemons-first-keep.ts keeps of
# each line only what the check judges and the entry's pod (resource.labels.pod_name), each time as
# Dispatch wrote it, and puts every project VISIBLE_PROJECTS does not name under its placeholder.
# The kept file goes to EVIDENCE_PATH as c-daemons-first-look-<FROM>-<to>.jsonl.
#
# READ=route: six reads of the hold's read route, GET /api/v2/block-schema/creation, one every five
# minutes (the daemons' declaration period, creationhold.DeclarationPeriod), each beside a read of
# every daemon's exchange entry and pods at that time, which the judge needs where an answer names a
# daemon whose pods do not run. The kept file goes to EVIDENCE_PATH as
# c-daemons-first-route-<first read>.jsonl.
#
# Output: what the look kept and left out, a line for each daemon (its pods, its exchange entry and
# its deploy), `kept in <EVIDENCE_PATH><file>`, and for a look `next look: FROM=<to>, by <to + 25
# days>`; a read of the route prints each answer before its daemons' lines. A look whose span is
# still to settle prints `nothing to read yet: ... read again at or after <time> with FROM=<FROM>`.
#
# Exit codes: 0 kept; 2 cannot read (an input unset or malformed, a FROM more than 25 days before
# Dispatch's clock, a read that failed or answered what this script cannot read); 3 nothing to read
# yet.

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=<production Dispatch> DISPATCH_TOKEN=<bearer> DAEMONS='<PROJECT>=<program> ...' \
         VISIBLE_PROJECTS='<PROJECT> ...|none' EVIDENCE_PATH=gs://<bucket>/<folder>/ \
         BROKER_NAMESPACE=<namespace> BROKER_DEPLOYMENT=<deployment> \
         LOGGING_PROJECT=<project> LOGGING_CLUSTER=<cluster> LOGGING_NAMESPACE=<namespace> \
         LOGGING_CONTAINER=<container> LOGGING_LOG=<log> FROM=<time> MERGE_SHA=<commit> \
         CONTRACT_MERGE_SHA=<commit> \
         agent-secrets <placeholder key>=PLACEHOLDER_KEY -- bash c-daemons-first-read.sh
       READ=route with the first eight values reads the hold's read route six times instead
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; each time
       YYYY-MM-DDTHH:MM:SSZ)
USAGE
}

here="$(dirname "${BASH_SOURCE[0]}")"
readonly here
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$here/lib.sh"
readonly mode="${READ:-look}"
require_env DISPATCH_URL DAEMONS VISIBLE_PROJECTS PLACEHOLDER_KEY EVIDENCE_PATH BROKER_NAMESPACE \
  BROKER_DEPLOYMENT
[[ "$mode" != look ]] || require_env LOGGING_PROJECT LOGGING_CLUSTER LOGGING_NAMESPACE \
  LOGGING_CONTAINER LOGGING_LOG FROM MERGE_SHA CONTRACT_MERGE_SHA
read_bearer
require_commands bun curl gcloud gh jq kubectl
readonly keep=(bun "$here/c-daemons-first-keep.ts")
"${keep[@]}" inputs || exit 2

# shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
readonly max_time_s=60 settle_s=600 bound_s=$((25 * 86400)) reads=6 period_s=300
readonly schema_lines='jsonPayload.schema="dispatch-daemon-declaration/v1" OR jsonPayload.schema="dispatch-first-widened-content/v1" OR jsonPayload.schema="dispatch-storage-guard-refused/v1"'
readonly receipt_line='jsonPayload.schema="github-native-cost-receipt/v1" AND jsonPayload.kind="open"'
readonly noted_line='textPayload:"msg=\"dispatch: request\"" AND textPayload:" daemon_session=legion-daemon:"'

work_dir
trap 'rm -rf "$work"' EXIT
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

# dispatch_get PATH OUT: one GET of PATH from Dispatch with the bearer, its body in OUT; sets
# `now_s`, Dispatch's clock, from the answer's Date header. An answer other than 200 ends the run,
# which cannot read.
dispatch_get() {
  fetch "$2" "$base$1" -H "@$work/auth" -D "$work/headers"
  [[ "$code" == 200 ]] ||
    cannot_measure "GET $base$1 answered $code: $(head -c 300 "$work/curl" "$2" 2>/dev/null | tr '\n' ' ')"
  now_s="$("${keep[@]}" clock "$work/headers")" || exit 2
}

# read_daemons: the broker's Deployment, and the pods of each namespace whose ServiceAccount a
# daemon's exchange entry names, into $work, where c-daemons-first-keep.ts reads them.
read_daemons() {
  local accounts namespace account
  kubectl get deployment -n "$BROKER_NAMESPACE" "$BROKER_DEPLOYMENT" -o json \
    >"$work/broker.json" 2>"$work/kubectl" </dev/null ||
    cannot_measure "kubectl get deployment failed: $(head -c 300 "$work/kubectl" | tr '\n' ' ')"
  accounts="$("${keep[@]}" accounts "$work")" || exit 2
  rm -f "$work"/pods-*.json
  while read -r namespace account; do
    [[ -n "$account" && ! -e "$work/pods-$namespace.json" ]] || continue
    kubectl get pods -n "$namespace" -o json >"$work/pods-$namespace.json" 2>"$work/kubectl" </dev/null ||
      cannot_measure "kubectl get pods of a daemon's namespace failed: $(head -c 300 "$work/kubectl" | tr '\n' ' ')"
  done <<<"$accounts"
}

# upload NAME: the kept file to EVIDENCE_PATH as NAME.
upload() {
  gcloud storage cp "$work/kept.jsonl" "$EVIDENCE_PATH$1" >"$work/gcloud" 2>&1 </dev/null ||
    cannot_measure "gcloud storage cp to $EVIDENCE_PATH$1 failed: $(head -c 600 "$work/gcloud" | tr '\n' ' ')"
  printf 'kept in %s%s\n' "$EVIDENCE_PATH" "$1"
}

if [[ "$mode" == route ]]; then
  first=''
  for ((answer = 1; answer <= reads; answer++)); do
    ((answer == 1)) || sleep "$period_s"
    dispatch_get /api/v2/block-schema/creation "$work/route.json"
    read_at="$(stamp "$now_s")"
    first="${first:-$read_at}"
    read_daemons
    READ_AT="$read_at" "${keep[@]}" route "$work" "$work/kept.jsonl" || exit 2
  done
  upload "c-daemons-first-route-$first.jsonl"
  exit 0
fi

epoch FROM
readonly from_s="$epoch_s"
dispatch_get /api/v2/server-processes "$work/processes.json"
read_at="$(stamp "$now_s")"
readonly read_at
((now_s - from_s <= bound_s)) ||
  cannot_measure "FROM is $FROM, more than 25 days before Dispatch's clock ($read_at): the log no longer holds every line from it, so no look covers that span"
readonly to_s=$((now_s - settle_s))
if ((to_s <= from_s)); then
  printf 'nothing to read yet: the lines from %s settle ten minutes after their time; read again at or after %s with FROM=%s\n' \
    "$FROM" "$(stamp $((from_s + settle_s)))" "$FROM"
  exit 3
fi
to="$(stamp "$to_s")"
readonly to

printf -v filter '%s AND ' 'resource.type="k8s_container"' \
  "resource.labels.cluster_name=\"$LOGGING_CLUSTER\"" \
  "resource.labels.namespace_name=\"$LOGGING_NAMESPACE\"" \
  "resource.labels.container_name=\"$LOGGING_CONTAINER\"" \
  "logName=\"projects/$LOGGING_PROJECT/logs/$(q "$LOGGING_LOG")\"" \
  "timestamp>=\"$FROM\"" "timestamp<\"$to\"" \
  "($schema_lines OR ($receipt_line) OR ($noted_line))"
gcloud logging read "${filter% AND }" --project "$LOGGING_PROJECT" --order=asc --format=json \
  >"$work/entries.json" 2>"$work/gcloud" </dev/null ||
  cannot_measure "gcloud logging read failed: $(head -c 600 "$work/gcloud" | tr '\n' ' ')"

read_daemons
dispatch_get "/api/v1/deploys?repo=cybermonklabs/legion" "$work/deploys.json"
runs="$("${keep[@]}" runs "$work")" || exit 2
while read -r repository run attempt; do
  [[ -n "$attempt" ]] || continue
  gh run view "$run" --repo "$repository" --attempt "$attempt" \
    --json attempt,conclusion,databaseId,startedAt,status >"$work/run-$run-$attempt.json" 2>"$work/gh" </dev/null ||
    cannot_measure "gh run view $run --attempt $attempt failed: $(head -c 300 "$work/gh" | tr '\n' ' ')"
done <<<"$runs"

commits="$("${keep[@]}" commits "$work")" || exit 2
: >"$work/compares"
while read -r against commit; do
  [[ -n "$commit" ]] || continue
  base_sha="$MERGE_SHA"
  [[ "$against" == merge ]] || base_sha="$CONTRACT_MERGE_SHA"
  compared="$(gh api "repos/cybermonklabs/legion/compare/$base_sha...$commit" --jq .status 2>"$work/gh" </dev/null)" ||
    cannot_measure "GitHub did not answer whether $commit carries $base_sha: $(head -c 300 "$work/gh" | tr '\n' ' ')"
  printf '%s %s %s\n' "$against" "$commit" "$compared" >>"$work/compares"
done <<<"$commits"

FROM="$FROM" TO="$to" READ_AT="$read_at" "${keep[@]}" look "$work" "$work/kept.jsonl" || exit 2
upload "c-daemons-first-look-$FROM-$to.jsonl"
printf 'next look: FROM=%s, by %s\n' "$to" "$(stamp $((to_s + bound_s)))"

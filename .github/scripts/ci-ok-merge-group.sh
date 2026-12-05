#!/usr/bin/env bash
# Helper for the ci-ok-merge-group verdict job of ci.yaml: reads the declared set of jobs the
# merge-group verdict judges, decides by one rule whether every judged job has ended, and builds
# the `NEEDS` JSON input that `ci-ok.sh` reads.
#
# Subcommands implemented here:
#   judged <workflows dir>
#     Reads `<dir>/ci.yaml` and every local workflow file `./.github/workflows/<f>` called by a
#     judged job, runs `ci-ok-judged.jq`, and writes the declared set (one JSON array) to stdout.
#
#   ended <declared file> <jobs file> [<replace lines file>]
#     Runs `ci-ok-ended.jq` over one full read: `<declared file>` (JSON array from `judged`),
#     `<jobs file>` (JSON array of job objects, or a `{jobs: [...]}` jobs-route page), and
#     optional `<replace lines file>` (tab-separated stdout from `ci-ok-replace.sh`, which is
#     owned by the merge-group replacement work and not yet on main; omitted means no lines).
#     Writes one JSON object `{state, upload_dir, failed, jobs}` to stdout.
#
#   needs <ended file> [<changes outputs json file>]
#     Builds the one-line `toJSON(needs)` JSON object for `ci-ok.sh` from `<ended file>` (stdout
#     of `ended`) and optional `<changes outputs json file>` (`changes-outputs.json`, a JSON
#     object of string values). Each top-level judged job carries `result` and `outputs` (`{}`
#     for every job other than a succeeded `changes`). Until the real replacement script lands on
#     main, `replaced <conclusion> <run id>` and `no-replacement <cause>` results already applied
#     by `ended` are written directly into `NEEDS`.
#
# Later subcommands (`refuse`, `wait`, `verdict`, `hold`, `reconcile`) will live beside these.
#
# Reads: <dir>/ci.yaml, called workflow files, ci-ok-judged.jq, ci-ok-ended.jq, and the
# files passed on the command line. Needs jq (1.7) and mikefarah's yq v4.
# Tested by `.github/scripts/ci-ok-merge-group.test.sh`.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

usage() {
  cat >&2 <<'EOF'
usage:
  ci-ok-merge-group.sh judged <workflows dir>
  ci-ok-merge-group.sh ended <declared file> <jobs file> [<replace lines file>]
  ci-ok-merge-group.sh needs <ended file> [<changes outputs json file>]
EOF
}

cmd_judged() {
  if [ $# -ne 1 ]; then
    usage
    exit 2
  fi
  local dir=$1 tmp f
  if [ ! -f "$dir/ci.yaml" ]; then
    echo "ci-ok-merge-group.sh judged: missing $dir/ci.yaml" >&2
    exit 1
  fi
  tmp=$(mktemp -d)
  # shellcheck disable=SC2064
  trap "rm -rf -- $(printf '%q' "$tmp")" RETURN

  yq -o=json '.' "$dir/ci.yaml" > "$tmp/ci.json"
  : > "$tmp/files.ndjson"
  while IFS= read -r f; do
    if [ -f "$dir/$f" ]; then
      yq -o=json '.' "$dir/$f" | jq -c --arg f "$f" '{($f): .}' >> "$tmp/files.ndjson"
    fi
  done < <(jq -r '
    ((.env.CI_OK_EXEMPT // "[]") | if type == "string" then fromjson else . end) as $x
    | [(.jobs // {}) | to_entries[]
       | select(.key as $id | $x | any(. == $id) | not)
       | .value.uses // empty
       | select(type == "string" and startswith("./.github/workflows/"))
       | ltrimstr("./.github/workflows/")]
    | unique[]' "$tmp/ci.json")

  jq -n --slurpfile ci "$tmp/ci.json" --slurpfile files "$tmp/files.ndjson" \
    '{ci: $ci[0], files: ($files | add // {})}' \
    | jq -f "$script_dir/ci-ok-judged.jq"
}

cmd_ended() {
  if [ $# -lt 2 ] || [ $# -gt 3 ]; then
    usage
    exit 2
  fi
  local declared_file=$1 jobs_file=$2 lines_file=${3:-/dev/null}
  if [ ! -f "$declared_file" ]; then
    echo "ci-ok-merge-group.sh ended: missing declared file: $declared_file" >&2
    exit 1
  fi
  if [ ! -f "$jobs_file" ]; then
    echo "ci-ok-merge-group.sh ended: missing jobs file: $jobs_file" >&2
    exit 1
  fi
  if [ "$lines_file" != /dev/null ] && [ ! -f "$lines_file" ]; then
    echo "ci-ok-merge-group.sh ended: missing replace lines file: $lines_file" >&2
    exit 1
  fi
  jq -n -f "$script_dir/ci-ok-ended.jq" \
    --slurpfile declared "$declared_file" \
    --slurpfile jobs "$jobs_file" \
    --rawfile lines "$lines_file"
}

cmd_needs() {
  if [ $# -lt 1 ] || [ $# -gt 2 ]; then
    usage
    exit 2
  fi
  local ended_file=$1 outputs_file=${2:-} outputs_json='{}'
  if [ ! -f "$ended_file" ]; then
    echo "ci-ok-merge-group.sh needs: missing ended file: $ended_file" >&2
    exit 1
  fi
  if [ -n "$outputs_file" ]; then
    if [ ! -f "$outputs_file" ]; then
      echo "ci-ok-merge-group.sh needs: missing changes outputs file: $outputs_file" >&2
      exit 1
    fi
    if ! outputs_json=$(jq -c 'if type == "object" and all(.[]; type == "string") then . else error("changes outputs must be a JSON object of strings") end' "$outputs_file"); then
      echo "ci-ok-merge-group.sh needs: invalid changes outputs file: $outputs_file" >&2
      exit 1
    fi
  fi
  jq -c --argjson outputs "$outputs_json" '
    if type != "object" or (.jobs | type) != "array" then
      error("ended input must be a JSON object with a jobs array")
    else
      [.jobs[]
       | (if .state == "ended" then .result
          elif .state == "failed" then "failure"
          else (.live // "unlisted") end) as $result
       | {key: .id,
          value: {
            outputs: (if .id == "changes" and $result == "success" then $outputs else {} end),
            result: $result
          }}]
      | from_entries
    end' "$ended_file"
}

if [ $# -lt 1 ]; then
  usage
  exit 2
fi
subcmd=$1
shift
case $subcmd in
  judged) cmd_judged "$@" ;;
  ended) cmd_ended "$@" ;;
  needs) cmd_needs "$@" ;;
  *)
    echo "ci-ok-merge-group.sh: unknown subcommand: $subcmd" >&2
    usage
    exit 2
    ;;
esac

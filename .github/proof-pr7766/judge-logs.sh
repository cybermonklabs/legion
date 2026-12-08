#!/usr/bin/env bash
# The `logs` job: after every other job of this run ended, it keeps each job's log as an artifact
# and reads the words that only a job's log holds. A composite action writes its steps' output to
# the job's log alone, so the words of install-mise's steps in each c-mise case (jdx/mise-action's
# refusal, ci_tools_fetch's lines, install-mise's own lines and mise's own Checksum mismatch) are
# read here, from the log GitHub kept, with GH_TOKEN the job's own `actions: read` token.
#
# Each case reads the output of install-mise's own steps alone (install-log.py): not the stage
# step's ci_tools_fetch lines before it, and not the scripts the log echoes before each step runs.
# The whole job log is kept beside it.
#
#   judge-logs.sh                         every job's log of this run, and each case's words
#   judge-logs.sh words <case> <job log>  one case's words in a job log on disk (a log fixture)
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"

mise_digest=afd33f0ecd6682a1760541af388d3b3edb005b7b225193af87221cba0bc45128
golangci_digest=9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea

# in_step <step>: the assertions after it read the output of that step of install-mise alone
# (row, action, fallback or tools), or all.log, the output of all four.
in_step() {
  CASE_LOG=$CASE_DIR/install-mise/$1.log
  [ -f "$CASE_LOG" ] || assertion false "install-mise's $1 step is in this job's log"
}

# installed <row> <spec>: the tools step's line for a tool mise installed, H's exact words, which
# name the primary or mise's download cache of a tarball it verified before, and no single
# source. Which source served the bytes is read from the origin's record of requests
# (mise-faults.sh), each case starting with an empty download cache.
installed() {
  expect_line "install-mise: $1: mise installed $2, held to mise.lock's checksum, from github-release or from mise's download cache of a tarball it verified before"
}

judge_words() { # judge_words <case> <job log>
  local case_name=$1 job_log=$2
  case_begin "words-$case_name" c-mise "the words of install-mise's own steps, and of no other step, in the job log of case $case_name"
  if [ ! -s "$job_log" ]; then
    assertion false "the job log of mise-faults $case_name was kept"
    case_end
    return 0
  fi
  observe -- python3 "$here/install-log.py" "$job_log" "$CASE_DIR/install-mise"
  expect_exit 0
  case $case_name in
    refuse)
      in_step action
      expect_regex 'Could not download github\.com/…/mise-v2026\.12\.4-linux-x64\.tar\.(zst|gz) \(no HTTP response from github\.com\): curl exit 7 \(could not connect\)'
      in_step fallback
      expect_line 'ci-tools: mise: github-release did not serve the bytes (curl exit 7); trying the second source'
      expect_line "ci-tools: mise: ghcr-mirror served the bytes, sha256 $mise_digest"
      expect_regex '^2026\.12\.4 linux-x64'
      ;;
    malformed)
      in_step action
      expect_regex "The process '[^']*tar' failed with exit code 2"
      in_step fallback
      expect_line_all 'ci-tools: mise: the bytes from github-release are not the pinned ones' "pinned sha256 $mise_digest"
      in_step all
      expect_absent 'ghcr-mirror|trying the second source'
      ;;
    unwritable)
      in_step action
      expect_regex "The process '[^']*mv' failed with exit code 1"
      in_step fallback
      expect_line_all 'ci-tools: mise: github-release served the pinned bytes, and this run could not put them at' '.local/share/mise/bin/mise'
      in_step all
      expect_absent 'ghcr-mirror|trying the second source'
      ;;
    unpack)
      in_step action
      expect_regex 'tar: the pr7766 stand-in refuses to unpack mise-v2026\.12\.4-linux-x64\.tar\.(zst|gz)'
      expect_regex "The process '[^']*tar' failed with exit code 2"
      in_step fallback
      expect_line "ci-tools: mise: github-release served the bytes, sha256 $mise_digest"
      in_step tools
      installed golangci-lint aqua:golangci/golangci-lint@2.15.0
      installed shellcheck aqua:koalaman/shellcheck@0.11.0
      installed actionlint aqua:rhysd/actionlint@1.7.12
      installed conftest aqua:open-policy-agent/conftest@0.71.1
      in_step all
      expect_absent 'ghcr-mirror|trying the second source'
      ;;
    tool-refused)
      in_step tools
      expect_line 'install-mise: golangci-lint: mise did not install aqua:golangci/golangci-lint@2.15.0 (exit'
      expect_line 'ci-tools: golangci-lint: github-release did not serve the bytes (curl exit'
      expect_line "ci-tools: golangci-lint: ghcr-mirror served the bytes, sha256 $golangci_digest"
      expect_line 'install-mise: golangci-lint: aqua:golangci/golangci-lint@2.15.0 is now the verified tarball unpacked at'
      installed shellcheck aqua:koalaman/shellcheck@0.11.0
      installed actionlint aqua:rhysd/actionlint@1.7.12
      installed conftest aqua:open-policy-agent/conftest@0.71.1
      ;;
    shellcheck-first-get)
      in_step tools
      expect_regex 'Checksum mismatch for file [^ ]*shellcheck-v0\.11\.0\.linux\.x86_64\.tar\.xz:'
      expect_line 'install-mise: shellcheck: mise refused the bytes github-release served for aqua:koalaman/shellcheck@0.11.0'
      expect_absent 'install-mise: shellcheck: mise did not install|ci-tools: shellcheck:'
      record "ShellCheck archive requests in mise's HTTP log" "$(grep -E '(HEAD|GET) [^ ]*shellcheck-v0\.11\.0\.linux\.x86_64\.tar\.xz' "$CASE_LOG" | tr '\n' ';' || true)"
      record "metadata requests in mise's HTTP log" "$(grep -E '(GET|HEAD) https?://(mise-versions\.jdx\.dev|127\.0\.0\.1:9)/' "$CASE_LOG" | tr '\n' ';' || true)"
      ;;
    *)
      assertion false "judge-logs.sh knows case $case_name"
      ;;
  esac
  case_end
}

fault_cases="refuse malformed unwritable unpack tool-refused shellcheck-first-get"

if [ "${1:-}" = words ]; then
  proof_init "logs-fixture-${2:?a case}"
  judge_words "$2" "${3:?a job log}"
  proof_finish
  exit
fi

proof_init logs
logs=$PROOF_OUT/job-logs
mkdir -p "$logs"
gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/attempts/$GITHUB_RUN_ATTEMPT/jobs?per_page=100" \
  --jq '.jobs[] | [.id, .name, .conclusion // "none"] | @tsv' >"$PROOF_OUT/jobs.tsv"
cat "$PROOF_OUT/jobs.tsv"
while IFS=$'\t' read -r id name conclusion; do
  [ "$name" != logs ] || continue
  file=$logs/$(printf '%s' "$name" | tr -c 'A-Za-z0-9._-' '_').log
  # A job log holds the colour codes of its tools; gh refuses to print them without this flag.
  # install-log.py strips them where a case reads the words.
  gh api --allow-escape-sequences "repos/$GITHUB_REPOSITORY/actions/jobs/$id/logs" >"$file"
  record "job $name" "$conclusion, $(wc -l <"$file" | tr -d ' ') log lines"
done <"$PROOF_OUT/jobs.tsv"

for case_name in $fault_cases; do
  judge_words "$case_name" "$logs/mise-faults_$case_name.log"
done

# A job that was skipped (worker-image, when worker-image-build failed) proved nothing, as a
# cancelled one did not.
case_begin every-job-ended c-mise "every proof job of this run ran to its end, and the logs of each were kept"
CASE_LOG=$PROOF_OUT/jobs.tsv
expect_true "no job is still running, was cancelled or was skipped" bash -c '! awk -F "\t" "\$2 != \"logs\" && (\$3 == \"none\" || \$3 == \"cancelled\" || \$3 == \"skipped\")" "$1" | grep -q .' sh "$PROOF_OUT/jobs.tsv"
case_end

proof_finish

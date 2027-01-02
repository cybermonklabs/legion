#!/usr/bin/env bash
# Compare notice workspaces without removing files from the build checkout.
set -euo pipefail

same_workspace() {
  git diff --quiet --no-ext-diff --ignore-submodules=none "$1" "$2" --
}

notice_baseline() {
  local base status comparison=same
  test "$GITHUB_REF" = refs/heads/main
  test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
  base=$("$(dirname -- "$0")/release-plan.sh" legion-v packages/daemon /dev/null --worker-inputs --notice-baseline)
  base=${base#baseline=}
  case "$base" in
    initial|superseded) ;;
    *)
      [[ $base =~ ^[0-9a-f]{40}$ ]]
      status=0
      same_workspace "$base" "$GITHUB_SHA" || status=$?
      case $status in
        0) ;;
        1) comparison=measure ;;
        *) return "$status" ;;
      esac ;;
  esac
  printf 'baseline=%s\nsource=%s\ncomparison=%s\n' "$base" "$GITHUB_SHA" "$comparison"
}

within_budget() {
  local seconds=$1 now started remaining
  shift
  if [[ -n ${WORKER_RELEASE_SECONDS+x} ]]; then
    IFS=. read -r now _ < /proc/uptime
    [[ -n ${RUNNER_TEMP:-} && -r $RUNNER_TEMP/worker-release-start ]] || return 124
    IFS= read -r started < "$RUNNER_TEMP/worker-release-start" || return 124
    [[ $now =~ ^(0|[1-9][0-9]{0,9})$ && $started =~ ^(0|[1-9][0-9]{0,9})$ &&
       $WORKER_RELEASE_SECONDS =~ ^[1-9][0-9]{0,3}$ ]] || return 124
    (( now >= started )) || return 124
    remaining=$((WORKER_RELEASE_SECONDS - (now - started) - 5))
    (( remaining > 0 )) || return 124
    if (( remaining < seconds )); then seconds=$remaining; fi
  fi
  timeout --kill-after=5s "${seconds}s" "$@"
}

validate_shared() {
  local source=$1 tip=${2-} profiles rows row raw tools
  tools="$(dirname -- "$0")/../../tools/worker-release"
  local -a paths history=()
  if [[ $# == 1 ]]; then
    if [[ $(git --no-replace-objects rev-parse --is-shallow-repository) == true ]]; then history+=(--unshallow); fi
    git --no-replace-objects fetch --quiet --filter=tree:0 --no-tags "${history[@]}" origin refs/heads/main
    tip=$(git --no-replace-objects rev-parse --verify 'FETCH_HEAD^{commit}')
  fi
  [[ $tip =~ ^[0-9a-f]{40}$ ]] || return 1
  git --no-replace-objects merge-base --is-ancestor "$source" "$tip"
  git --no-replace-objects cat-file blob "$tip:.github/workflows/release.yaml" |
    yq eval-all -e -o=json --from-file "$tools/release-workflow.yq" - |
    jq -sec -f "$tools/release-workflow.jq" >/dev/null
  profiles=$(git --no-replace-objects cat-file blob "$tip:.github/release-version-args.json" |
    jq -sec -f "$tools/release-args.jq")
  rows=$(jq -cer '.[] | .paths' <<< "$profiles")
  while IFS= read -r row; do
    raw=$(jq -er '.[]' <<< "$row")
    mapfile -t paths <<< "$raw"
    git --no-replace-objects diff-tree --no-commit-id -r "$tip" "$tip" -- "${paths[@]}" >/dev/null
  done <<< "$rows"
}

unavailable_worker() {
  timeout --kill-after=5s 25s "$0" validate-shared "$1"
  echo '::warning::The worker proof is unavailable.' >&2
  echo tip=unavailable
}

stage_context() {
  local work=$1
  shift
  local prefix="$work/worker-notice-bazel-"
  "$@" build --symlink_prefix="$prefix" --repository_cache="$work/worker-notice-repository-cache" \
    //bazel/images:worker_notice_sources >&2
  mkdir "$work/worker-notice-sources"
  tar -xf "${prefix}bin/bazel/images/worker-notice-sources.tar" -C "$work/worker-notice-sources"
}

context_digest() {
  local dir=$1 digest
  [[ -d $dir ]]
  if [[ -z $(find "$dir" -mindepth 1 -type f -print -quit) ]]; then
    echo 'The staged worker notice context contains no files.' >&2
    exit 1
  fi
  digest=$(LC_ALL=C tar --format=gnu --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -cf - -C "$dir" . | sha256sum)
  printf 'sha256:%s\n' "${digest%% *}"
}

history_changes() (
  local source=$1 tip=$2 measure=$3 previous=$1 commits commit parent status raw
  local discontinuous=false
  local format=$'^[0-9a-f]{40}(\n[0-9a-f]{40})*$'
  raw=$(mktemp) || return 2
  trap 'rm -f -- "$raw"' EXIT
  git rev-list --first-parent --reverse "$source..$tip" > "$raw" || return 2
  if [[ ! -s $raw ]]; then
    [[ $source == "$tip" ]] || return 2
    return 0
  fi
  read_record "$raw" commits && [[ $commits =~ $format && ${commits##*$'\n'} == "$tip" ]] || return 2
  while IFS= read -r commit; do
    [[ $commit != "$source" && $commit != "$previous" ]] || return 2
    git rev-parse --verify "$commit^" > "$raw" || return 2
    read_record "$raw" parent && [[ $parent =~ ^[0-9a-f]{40}$ ]] || return 2
    if [[ $parent != "$previous" ]]; then
      [[ $previous == "$source" ]] || return 2
      git merge-base --is-ancestor "$parent" "$source" || return 2
      discontinuous=true
    fi
    previous=$commit
  done <<< "$commits"
  if $discontinuous; then return 1; fi

  previous=$source
  while IFS= read -r commit; do
    status=0
    same_workspace "$previous" "$commit" || status=$?
    case $status in
      0) ;;
      1)
        [[ $measure == true ]] || return 1
        printf '%s\n' "$commit"
        ;;
      *) return 2 ;;
    esac
    previous=$commit
  done <<< "$commits"
)

compare_history() {
  local root=$1 work=$2 revision=$3
  shift 3
  git clone --quiet --shared --no-checkout "$root" "$work/checkout"
  git -C "$work/checkout" checkout --quiet --detach "$revision"
  cd -- "$work/checkout"
  if ! grep -Fq 'worker-notice-sources' packages/daemon/docker/worker.Dockerfile; then
    echo 'The selected worker recipe has no configured notice context.' >&2
    exit 2
  fi
  CI_TOOLS_MANIFEST="$PWD/.github/ci-tools.yaml"
  . .github/scripts/ci-tools.sh
  local row bazel
  case "$(uname -m)" in
    x86_64) row=bazel ;;
    aarch64 | arm64) row=bazel-aarch64 ;;
    *) exit 2 ;;
  esac
  [[ $(ci_tools_field "$row" version) == "$(<.bazelversion)" ]]
  if ! bazel=$(command -v bazel) || ! ci_tools_verify "$row" "$bazel" existing-install >&2; then
    bazel="$work/bazel"
    ci_tools_fetch "$row" "$bazel" >&2
    chmod +x "$bazel"
  fi
  RUNNER_TEMP="$work" bash .github/actions/setup-bazel/home-rc.sh >&2
  bash .github/actions/setup-bazel/sandbox-rc.sh >> "$HOME/.bazelrc"
  printf 'common --repo_contents_cache=%s/contents\n' "$work" >> "$HOME/.bazelrc"
  stage_context "$work" "$bazel" --batch --output_user_root="$work/bazel-root"
  local expected actual commit
  expected=$(context_digest "$work/worker-notice-sources")
  for commit in "$@"; do
    git checkout --quiet --detach "$commit"
    mv -- "$work/worker-notice-sources" "$work/staged-$commit"
    stage_context "$work" "$bazel" --batch --output_user_root="$work/bazel-root"
    actual=$(context_digest "$work/worker-notice-sources")
    if [[ $expected != "$actual" ]]; then
      printf 'Worker notices changed at %s.\n' "$commit" >&2
      echo different
      return
    fi
  done
  echo same
}

measure_history() (
  local source=$1 changes=$2 work root script
  local -a commits
  root=$(git rev-parse --show-toplevel) || return 2
  script=$(realpath -- "$0") || return 2
  work=$(mktemp -d) || return 2
  trap 'rm -rf -- "$work"' EXIT
  mkdir "$work/home" || return 2
  mapfile -t commits <<< "$changes" || return 2
  within_budget 180 env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work" \
    GOPROXY='https://proxy.golang.org|direct' \
    GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_NO_REPLACE_OBJECTS=1 \
    "$script" compare-history "$root" "$work" "$source" "${commits[@]}"
)

read_record() {
  local -n record=$2
  IFS= read -r -d '' record < "$1" || :
  record=${record%$'\n'}
  printf '%s\n' "$record" | cmp -s -- "$1" -
}

case ${1:?notice operation} in
  baseline)
    [[ $# == 1 ]]
    notice_baseline
    ;;
  same-workspace)
    [[ $# == 3 ]]
    same_workspace "$2" "$3"
    ;;
  same-history)
    [[ $# == 3 ]]
    history_changes "$2" "$3" false
    ;;
  history-changes)
    [[ $# == 4 && $4 =~ ^(true|false)$ ]]
    history_changes "$2" "$3" "$4"
    ;;
  within-budget)
    shift
    within_budget "$@"
    ;;
  validate-shared)
    [[ $# == 2 || $# == 3 ]]
    validate_shared "${@:2}"
    ;;
  proof)
    shift
    if [[ $# != 1 && ( $# != 2 || ${2:-} != --release-key ) ]]; then
      echo 'Usage: release-worker-notices.sh proof REV [--release-key]' >&2
      exit 1
    fi
    if [[ ! $1 =~ ^[0-9a-f]{40}$ ]]; then
      revision=$(git --no-replace-objects rev-parse --verify --end-of-options "$1^{commit}")
      [[ $revision =~ ^[0-9a-f]{40}$ ]]
      set -- "$revision" "${@:2}"
    fi
    case ${WORKER_SETUP-success} in
      success) ;;
      failure) unavailable_worker "$1"; exit ;;
      *) echo 'Unknown worker setup outcome.' >&2; exit 1 ;;
    esac
    proof_output=$(mktemp)
    trap 'rm -f -- "$proof_output"' EXIT
    status=0
    within_budget 180 worker-release proof "$@" > "$proof_output" || status=$?
    case $status in
      0) ;;
      124|137) unavailable_worker "$1"; exit ;;
      *) exit "$status" ;;
    esac
    format='^tip=[0-9a-f]{40}$'
    if [[ $# == 2 ]]; then
      format=$'^tip=[0-9a-f]{40}\nworker_release_key=[0-9a-f]{40}$'
    fi
    if ! read_record "$proof_output" result ||
      [[ $result != tip=superseded && $result != tip=unavailable && ! $result =~ $format ]]; then
      echo '::error::The worker input proof returned invalid data.' >&2
      result=tip=unavailable
    fi
    tip=${result%%$'\n'*}
    tip=${tip#tip=}
    if [[ $tip =~ ^[0-9a-f]{40}$ && $tip != "$1" ]]; then
      measure=false
      if [[ ${2:-} == --release-key ]]; then measure=true; fi
      status=0
      within_budget 45 "$0" history-changes "$1" "$tip" "$measure" > "$proof_output" || status=$?
      case $status in
        0)
          if [[ -s $proof_output ]]; then
            history_format=$'^[0-9a-f]{40}(\n[0-9a-f]{40})*$'
            if ! read_record "$proof_output" changes || [[ ! $changes =~ $history_format ]] ||
              ! measure_history "$1" "$changes" > "$proof_output" ||
              ! read_record "$proof_output" comparison; then
              comparison=unavailable
            fi
            case "$comparison" in
              same) ;;
              different) result=tip=superseded ;;
              *) result=tip=unavailable ;;
            esac
          fi
          ;;
        1)
          if [[ -s $proof_output ]]; then result=tip=unavailable; else result=tip=superseded; fi
          ;;
        2|124|137) result=tip=unavailable ;;
        *) exit "$status" ;;
      esac
    fi
    if [[ $result == tip=unavailable ]]; then
      unavailable_worker "$1"
    else
      printf '%s\n' "$result"
    fi
    ;;
  stage)
    [[ $# == 3 ]]
    stage_context "$2" "$3"
    printf 'build-contexts=worker-notice-sources=%s\n' "$2/worker-notice-sources" >> "$GITHUB_OUTPUT"
    ;;
  compare-history)
    [[ $# -ge 5 ]]
    compare_history "${@:2}"
    ;;
  digest)
    [[ $# == 2 ]]
    context_digest "$2"
    ;;
  *) printf 'Unknown worker notice operation: %s\n' "$1" >&2; exit 2 ;;
esac

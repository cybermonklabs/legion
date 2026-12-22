#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'could not finish: %s\n' "$*" >&2; exit 2; }

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
resolve() {
  if [[ $1 == /* ]]; then printf '%s\n' "$1"
  elif [[ -n $runfiles ]]; then printf '%s/%s\n' "$runfiles" "$1"
  else realpath -m -- "$1"
  fi
}

root=${LEGION_TEST_CHECKOUT:-}
tool= flags= class= config= module= program= mode= cli= baseline= update_path= forbid= tracked= results=
per_file=false stage=false
packages=() excludes=()
while (($#)); do
  case $1 in
    --per-file) per_file=true; shift; continue ;;
    --stage) stage=true; shift; continue ;;
    --root|--tool|--flags|--files-class|--config|--module|--package|--exclude|--program|--mode|--cli|--baseline|--update-path|--forbid-level|--tracked|--results)
      (($# > 1)) || fail "missing value for $1" ;;
    *) fail "unknown runner attribute $1" ;;
  esac
  case $1 in
    --root) root=$2 ;;
    --tool) tool=$2 ;;
    --flags) flags=$2 ;;
    --files-class) class=$2 ;;
    --config) config=$2 ;;
    --module) module=$2 ;;
    --package) packages+=("$2") ;;
    --exclude) excludes+=("$2") ;;
    --program) program=$2 ;;
    --mode) mode=$2 ;;
    --cli) cli=$2 ;;
    --baseline) baseline=$2 ;;
    --update-path) update_path=$2 ;;
    --forbid-level) forbid=$2 ;;
    --tracked) tracked=$2 ;;
    --results) results=$2 ;;
  esac
  shift 2
done
case $mode in ''|check|update) ;; *) fail "unknown mode $mode" ;; esac
if [[ -z $root ]]; then
  if [[ -n $runfiles ]]; then root=$runfiles/_main; else root=$PWD; fi
fi
root=$(realpath -e -- "$root") || fail 'source tree is unavailable'
[[ -n $flags ]] || fail 'missing flags file'
flags=$(resolve "$flags")
[[ -f $flags ]] || fail "missing flags file $flags"
mapfile -t options < "$flags" || fail "reading flags file $flags"
if [[ -n $cli ]]; then cli=$(resolve "$cli"); fi
cd "$root" || fail "entering source tree $root"

case $tool in
  golangci-lint|shellcheck|sqruff|ryl) command=("$tool") ;;
  dependency-cruiser) command=(bun "$root/node_modules/dependency-cruiser/bin/dependency-cruiser.mjs") ;;
  knip) command=(bun "$root/node_modules/knip/bin/knip.js") ;;
  fixture)
    command=(bash "$(resolve _main/bazel/lint/fixture.sh)" "$(resolve _main/tools/lintbaseline/testdata/shellcheck.stdout)")
    tool=shellcheck
    ;;
  markdownlint) command=(bun "$root/node_modules/markdownlint-cli2/markdownlint-cli2-bin.mjs") ;;
  tsc) command=(bun "$root/node_modules/typescript/lib/tsc.js") ;;
  biome) command=(bun "$root/node_modules/@biomejs/biome/bin/biome") ;;
  *) fail "unknown tool $tool" ;;
esac
command+=("${options[@]}")

selectors=0
for value in "$class" "$module" "$program"; do
  if [[ -n $value ]]; then selectors=$((selectors + 1)); fi
done
((selectors <= 1)) || fail 'files_class, module and program are mutually exclusive'
if $stage; then
  [[ -n $class && -n $config ]] || fail 'stage requires files_class and config'
elif [[ -n $config ]]; then fail 'config requires stage'; fi
if $per_file; then
  [[ $tool == shellcheck && -n $class && -n $results ]] && ! $stage || fail 'per_file requires ShellCheck, files_class and cached results'
elif [[ -n $results ]]; then fail 'cached results require per_file'; fi
if ((${#packages[@]} + ${#excludes[@]} > 0)) && [[ -z $module ]]; then fail 'packages and exclude require module'; fi

[[ -n ${TEST_TMPDIR:-} ]] || fail 'TEST_TMPDIR is not set'
scratch=$(mktemp -d "$TEST_TMPDIR/lint.XXXXXXXX") || fail 'creating tool scratch directory'
export XDG_CACHE_HOME=$scratch/cache GOLANGCI_LINT_CACHE=$scratch/golangci \
  BUN_INSTALL_CACHE_DIR=$scratch/bun BUN_RUNTIME_TRANSPILER_CACHE_PATH=$scratch/bun-transpiler
mkdir -p "$XDG_CACHE_HOME" "$GOLANGCI_LINT_CACHE" "$BUN_INSTALL_CACHE_DIR"
work=$root
selection=()
manifest=
if [[ -n $class ]]; then
  [[ $class =~ ^[a-z][a-z0-9-]*$ ]] || fail "invalid quality class $class"
  manifest=$scratch/selected
  git ls-files -z -- ":(attr:quality-class=$class)" > "$manifest" || fail 'reading declared tracked files'
  mapfile -d '' -t selection < "$manifest"
  if [[ -n $tracked ]]; then
    # Git classifies the full path inventory to detect omissions; the sandbox has
    # contents only for the declared subset. Keep the inventory independent of bytes.
    jq -j '.[] | ., "\u0000"' "$(resolve "$tracked")" > "$scratch/paths" || fail 'reading tracked path inventory'
    [[ -s $scratch/paths ]] || fail 'empty tracked path inventory'
    git check-attr -z --stdin quality-class < "$scratch/paths" > "$scratch/classes" || fail 'classifying tracked paths'
    declare -A present=()
    for file in "${selection[@]}"; do present[$file]=1; done
    selection=()
    while IFS= read -r -d '' file; do
      IFS= read -r -d '' attr && IFS= read -r -d '' value || fail 'incomplete Git attribute record'
      [[ $attr == quality-class ]] || fail 'unexpected Git attribute'
      if [[ $value == "$class" ]]; then
        [[ ${present[$file]:-} ]] || fail "missing declared $class file: $file"
        selection+=("$file")
      fi
    done < "$scratch/classes"
    printf '%s\0' "${selection[@]}" > "$manifest"
  fi
  ((${#selection[@]} > 0)) || fail "empty quality class $class"
  if $stage; then
    config=$(resolve "$config")
    work=$scratch/stage
    mkdir -p "$work"
    cp --parents -- "${selection[@]}" "$work" || fail 'staging class files'
    cp -- "$config" "$work/${config##*/}" || fail 'staging configuration'
  fi
  if [[ $tool == markdownlint ]]; then
    # ':' makes markdownlint-cli2 treat a filename literally, not as a glob.
    for i in "${!selection[@]}"; do selection[i]=:${selection[i]}; done
  elif ! $per_file; then
    for i in "${!selection[@]}"; do
      if [[ ${selection[i]} == -* ]]; then selection[i]=./${selection[i]}; fi
    done
  fi
elif [[ -n $module ]]; then
  work=$(realpath -e -- "$root/$module") || fail "missing Go module $module"
  [[ $work == "$root" || $work == "$root/"* ]] && [[ -f $work/go.mod ]] || fail "not a Go module in the source tree: $module"
  if [[ $work == "$root" ]]; then module=.; else module=${work#"$root/"}; fi
  export GOWORK=off
  if [[ -f $root/go.work ]]; then
    # `go work edit -json` reads only go.work. It does not resolve any module.
    uses=$(GOWORK="$root/go.work" GOTOOLCHAIN=local go work edit -json "$root/go.work") || fail 'reading go.work'
    work_uses=$(jq -r '.Use[]?.DiskPath' <<< "$uses") || fail 'reading go.work use paths'
    while IFS= read -r use; do
      [[ -n $use ]] || continue
      if [[ $use != /* ]]; then use=$root/$use; fi
      if [[ $(realpath -m -- "$use") == "$work" ]]; then GOWORK=$root/go.work; break; fi
    done <<< "$work_uses"
  fi
  [[ -x $cli ]] || fail 'module selection requires lint-baseline'
  inventory=(--flags "$flags")
  for p in "${packages[@]}"; do inventory+=(--package "$p"); done
  for p in "${excludes[@]}"; do inventory+=(--exclude "$p"); done
  (cd "$work" && "$cli" go-packages "${inventory[@]}") > "$scratch/go-packages" || exit 2
  mapfile -d '' -t selection < "$scratch/go-packages"
  ((${#selection[@]} > 0)) || fail "empty Go package selection in $module"
  if ((${#packages[@]} == 0)); then selection=(./...); fi
elif [[ -n $program ]]; then
  [[ $tool == tsc && -f $program ]] || fail "missing TypeScript program $program"
  "${command[@]}" --showConfig -p "$program" > "$scratch/tsconfig" || {
    cat "$scratch/tsconfig" >&2
    fail "reading TypeScript program $program"
  }
  jq -e '.files | type == "array" and length > 0' "$scratch/tsconfig" > /dev/null || fail "zero input files in $program"
  incremental=$(jq -er '(.compilerOptions.composite == true or .compilerOptions.incremental == true) | tostring' "$scratch/tsconfig") || fail "reading compiler options in $program"
  if [[ $incremental == true ]]; then command+=(--tsBuildInfoFile "$scratch/program.tsbuildinfo"); fi
  selection=(-p "$program")
fi

status=0
report=$scratch/report
if $per_file; then
  results=$(resolve "$results")
  for file in "${selection[@]}"; do
    result=$results/$file
    [[ -s $result ]] || fail "missing ShellCheck report for $file"
    mapfile -t lines < "$result" || fail "reading ShellCheck report for $file"
    ((${#lines[@]} > 1)) || fail "missing ShellCheck output or status for $file"
    case ${lines[-1]} in
      'exit 0'|'exit 1') printf '%s\n' "${lines[@]:0:${#lines[@]}-1}" ;;
      *) printf '%s\n' "${lines[@]}" >&2; fail "invalid ShellCheck result for $file" ;;
    esac
  done > "$report"
else
  (cd "$work" && "${command[@]}" "${selection[@]}") > "$report" 2> "$scratch/stderr" || status=$?
  cat "$scratch/stderr" >&2
fi
if [[ -z $mode ]]; then cat "$report"; exit "$status"; fi
if [[ $status != 0 && $status != 1 && ! ( $tool == tsc && $status == 2 ) ]]; then fail "$tool exited $status"; fi
if [[ $tool == ryl && -f $scratch/stderr ]]; then
  while IFS= read -r line; do
    if [[ $line == error:* ]]; then fail "ryl: $line"; fi
  done < "$scratch/stderr"
fi
if [[ $tool == markdownlint ]]; then
  banner=$(< "$report")
  [[ $banner == *'markdownlint-cli2 v'* ]] || fail 'markdownlint output has no version banner'
  [[ $banner =~ Linting:\ ([1-9][0-9]*)\ file ]] || fail 'markdownlint read zero files'
  report=$work/markdownlint-cli2-results.json
  [[ -f $report ]] || fail 'markdownlint JSON formatter wrote no report'
fi
args=()
if [[ $mode == update ]]; then
  baseline=${BUILD_WORKSPACE_DIRECTORY:?bazel run must name the workspace}/$update_path
else
  baseline=$(resolve "$baseline")
  if [[ -n $forbid ]]; then args+=(--forbid-level "$forbid"); fi
fi
LINT_BASELINE_SELECTED=$manifest LINT_BASELINE_MODULE=$module LINT_BASELINE_TOOL_EXIT=$status \
  LINT_BASELINE_PER_FILE=$per_file LINT_BASELINE_UPDATE=${LINT_BASELINE_UPDATE_COMMAND:-} \
  "$cli" "$mode" --tool "$tool" --baseline "$baseline" "${args[@]}" < "$report"

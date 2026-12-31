#!/usr/bin/env bash
#                                      `kept for one release: <id>`, an id root-deletes.txt lists
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: bash e2e/acceptance/decisions-gone.sh
       (run from packages/dispatch; it reads the checkout this file is part of and builds that
       checkout's packages/daemon/cmd/legion under TMPDIR, linked with the checkout's HEAD)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require_commands bun git go grep sed
require_env TMPDIR
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
root="$(git -C "$script_dir" rev-parse --show-toplevel)" ||
  fail setup "find the checkout" "git rev-parse --show-toplevel failed in $script_dir"
readonly root
readonly root_deletes="$script_dir/root-deletes.txt"
[[ -r "$root_deletes" ]] ||
  fail setup "read the root's list" "$root_deletes cannot be read"

# shellcheck disable=SC2031 # this shell's own TMPDIR
work="$(mktemp -d -p "$TMPDIR")"
readonly work
cleanup() {
  local code=$?
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

readonly dq='"'
readonly quoted_word="${dq}decisions${dq}"

sweep_root="$root"

sweep_grep() {
  local pattern="$1"
  shift
  local code=0
  git -C "$sweep_root" grep --untracked -n -I -E -e "$pattern" -- "$@" >"$work/hits" 2>"$work/grep" || code=$?
  [[ "$code" -le 1 ]] || fail sweep "git grep $pattern" "exited $code: $(<"$work/grep")"
}

readonly literal='decisions\.md|decisions-md|ArtifactRoleDecisions|GatedStepDecisions|DesignStepDecisions|DecisionStep|HoldDecisionsStep|[Dd]ecisionsStepInterval|HOLD_DECISIONS_STEP|DECISIONS_STEP_INTERVAL|decisionsReleasePass|PassDecisionsPhase1|decisions-phase-1|decisions_step_owed'
readonly catalog_migration=packages/envoy/internal/dispatch/store/migrations/20261117093337_decisions_documents.up.sql
readonly baseline_migration=packages/envoy/internal/dispatch/store/migrations/20261222175100_baseline.up.sql
# Each baseline migration restates the schema, decisions_documents() included. The loader takes
# a migration as a baseline by its first line alone (pgmigrate.IsBaselineText).
readonly baseline_path='^packages/envoy/internal/dispatch/store/migrations/[0-9]{14}_baseline\.up\.sql$'
readonly baseline_marker='-- pgmigrate:baseline'
readonly baseline_decisions_predicate="and (a.role = 'decisions' or (a.role is null and a.slug = 'decisions-md'))"
# pg_dump's text of decisions_documents() in each baseline, from its comment header to its closing quote.
# The predicate is admitted only where the lines around it are this text exactly; any other shape is a hit.
readonly -a baseline_function_lines=(
  '--'
  '-- Name: decisions_documents(); Type: FUNCTION; Schema: public; Owner: -'
  '--'
  ''
  'CREATE FUNCTION public.decisions_documents() RETURNS TABLE(id uuid, issue_key text, ref_key text)'
  '    LANGUAGE sql STABLE'
  '    AS $$'
  '    select a.id, a.issue_key, a.ref_key'
  '    from artifacts a'
  "    where a.issue_key is not null and a.kind = 'doc'"
  "      $baseline_decisions_predicate"
  '      and not exists ('
  '        select 1 from artifact_retirements r where r.artifact_id = a.id'
  '          and ('
  '            (select v.number from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) > r.versions_through'
  '            or exists (select 1 from doc_updates u where u.artifact_id = r.artifact_id and u.version > r.updates_through and u.content_changed)'
  '            or exists (select 1 from doc_checkpoints c where c.artifact_id = r.artifact_id and c.ceiling > r.updates_through)'
  '          ) is not true'
  '      )'
  '  $$;'
)
readonly baseline_predicate_index=10
readonly applied_migration=packages/envoy/internal/dispatch/store/migrations/20261101162254_decision_records.up.sql
readonly retired_citation='dispatch://[A-Z][A-Z0-9]*-[0-9]+/artifact/([a-z0-9]+-)*decisions-md'

citing_path() {
  case "$1" in
    packages/envoy/cmd/listener/api.go | packages/envoy/internal/dispatch/api/authorities_v2.go | \
      packages/daemon/internal/pause/pause.go | packages/pi-shared/src/phase-reminder.ts | \
      packages/pi-shared/src/session-activity.ts | packages/dispatch/README.md | \
      packages/dispatch/e2e/issue-page-n-header.e2e.ts) return 0 ;;
  esac
  return 1
}

readonly research_dir=docs/research/

declare -A kept_items=()
while IFS=$'\t' read -r id thing _; do
  [[ -n "$id" && "$id" != \#* ]] || continue
  kept_items["$id"]="$thing"
done <"$root_deletes"
[[ "${#kept_items[@]}" -gt 0 ]] || fail literal "read the root's list" "$root_deletes lists no id"

grep -Eqi 'create (or replace )?function decisions_documents' "$root/$catalog_migration" ||
  fail literal "the kept catalog migration creates decisions_documents()" "$catalog_migration does not"
grep -Eqi 'create table decision_keeps' "$root/$applied_migration" ||
  fail literal "the kept applied migration created decision_keeps" "$applied_migration does not"

kept_class() {
  case "$1" in
    "$catalog_migration") printf 'catalog-only-migration' ;;
    */CHANGELOG.md | CHANGELOG.md | */.changes/*) printf 'changelog' ;;
    *_test.go | *.test.ts | *.test.tsx | */testdata/* | packages/envoy/internal/dispatch/api/apitest/* | packages/dispatch/e2e/acceptance/* | packages/dispatch/e2e/fixtures/*) printf 'test-material' ;;
  esac
}

header_comment() {
  local number=0 text
  while IFS= read -r text; do
    number=$((number + 1))
    [[ "$text" == --* ]] || return 1
    [[ "$number" -lt "$2" ]] || return 0
  done <"$sweep_root/$1"
  return 1
}

kept_comment_id() {
  local from=$(($2 - 1))
  [[ "$from" -ge 1 ]] || from=1
  sed -n "${from},${2}p" "$sweep_root/$1" |
    sed -nE 's/.*kept for one release: ([a-z0-9-]+).*/\1/p' | tail -n 1
}

baseline_decisions_line() {
  local first line from index=0
  [[ "$1" =~ $baseline_path && "${3%$'\r'}" =~ ^[[:space:]]*"$baseline_decisions_predicate"$ ]] || return 1
  IFS= read -r first <"$sweep_root/$1" || return 1
  [[ "${first%$'\r'}" == "$baseline_marker" ]] || return 1
  from=$(($2 - baseline_predicate_index))
  [[ "$from" -gt 1 ]] || return 1
  while IFS= read -r line; do
    [[ "${line%$'\r'}" == "${baseline_function_lines[$index]}" ]] || return 1
    index=$((index + 1))
  done < <(sed -n "${from},$((from + ${#baseline_function_lines[@]} - 1))p" "$sweep_root/$1")
  [[ "$index" -eq "${#baseline_function_lines[@]}" ]]
}

literal_sweep() {
  local hit path rest number text stripped class id
  declare -gA kept_paths=()
  declare -gA research_hits=()
  hits=()
  admitted=0
  literal_seen=0
  sweep_grep "$literal" .
  while IFS= read -r hit; do
    path="${hit%%:*}"
    rest="${hit#*:}"
    number="${rest%%:*}"
    text="${rest#*:}"
    stripped="${text//parked-decisions.md/}"
    stripped="${stripped//past-decisions.md/}"
    [[ "$stripped" =~ $literal ]] || continue
    if [[ "$path" == "$research_dir"* ]]; then
      research_hits["$path"]=$((${research_hits[$path]:-0} + 1))
      continue
    fi
    literal_seen=$((literal_seen + 1))
    class="$(kept_class "$path")"
    if [[ -z "$class" && "$path" == "$applied_migration" ]] && header_comment "$path" "$number"; then
      class=applied-migration-header
    fi
    if [[ -n "$class" ]]; then
      kept_paths["$path"]="$class"
      continue
    fi
    if baseline_decisions_line "$path" "$number" "$text"; then
      printf 'admitted %s:%s preserves decisions_documents() in the applied baseline\n' "$path" "$number"
      admitted=$((admitted + 1))
      continue
    fi
    if [[ "$path" == packages/envoy/internal/dispatch/refs/decisions_document.go &&
      "$text" =~ RetiredDecisionsSlug\ =\ \"decisions-md\" ]]; then
      printf 'admitted %s:%s serves the reading of a retired document'"'"'s slug (refs.RetiredDecisionsSlug)\n' "$path" "$number"
      admitted=$((admitted + 1))
      continue
    fi
    if citing_path "$path" && [[ "$text" =~ $retired_citation ]]; then
      printf 'admitted %s:%s serves a citation dispatch://KEY/artifact/decisions-md, a valid citation of a retired document\n' "$path" "$number"
      admitted=$((admitted + 1))
      continue
    fi
    id="$(kept_comment_id "$path" "$number")"
    if [[ -n "$id" && -n "${kept_items[$id]:-}" ]]; then
      printf 'admitted %s:%s serves %s: %s\n' "$path" "$number" "$id" "${kept_items[$id]}"
      admitted=$((admitted + 1))
      continue
    fi
    hits+=("$path:$number: $text")
  done <"$work/hits"
}

git -C "$root" ls-files -z --cached --others --exclude-standard -- docs ':(glob)packages/**/README.md' \
  deploy/kubernetes/daemon/legion.yaml.example 2>"$work/ls" | sort -zu >"$work/control-files" ||
  fail literal "list the documentation and configuration files" "git ls-files or sort failed: $(<"$work/ls")"
planted_path=""
while IFS= read -r -d '' path; do
  [[ -f "$root/$path" && -z "$(kept_class "$path")" && "$path" != "$research_dir"* ]] || continue
  planted_path="$path"
  break
done <"$work/control-files"
[[ -n "$planted_path" ]] ||
  fail literal "find a production file to plant the spelling in" "the checkout lists no eligible documentation or configuration file"
mkdir -p "$work/planted/$(dirname -- "$planted_path")"
cp -- "$root/$planted_path" "$work/planted/$planted_path"
printf '\nThe planted line moves the answered asks into %s.\n' "decisions.md" >>"$work/planted/$planted_path"
planted_line="$(wc -l <"$work/planted/$planted_path")"
readonly slug_path=packages/pi-legion/scripts/skill-scenarios/dispatch-model.ts
[[ -f "$root/$slug_path" ]] || fail literal "read $slug_path to plant the retired slug in" "the checkout holds no such file"
mkdir -p "$work/planted/$(dirname -- "$slug_path")"
cp -- "$root/$slug_path" "$work/planted/$slug_path"
printf '\n  "%s": %s,\n' "decisions-md" "${dq}decisions${dq}" >>"$work/planted/$slug_path"
slug_line="$(wc -l <"$work/planted/$slug_path")"
mkdir -p "$work/planted/$(dirname -- "$baseline_migration")"
cp -- "$root/$baseline_migration" "$work/planted/$baseline_migration"
printf '\n      %s\n' "$baseline_decisions_predicate" >>"$work/planted/$baseline_migration"
baseline_planted_line="$(wc -l <"$work/planted/$baseline_migration")"
readonly function_copy_path=packages/envoy/internal/dispatch/store/migrations/20990101000000_planted.up.sql
printf '%s\n' "$baseline_marker" "${baseline_function_lines[@]}" >"$work/planted/$function_copy_path"
readonly function_copy_line=$((baseline_predicate_index + 2))
readonly headerless_path=packages/envoy/internal/dispatch/store/migrations/20990101000001_baseline.up.sql
printf '%s\n' '' "${baseline_function_lines[@]}" >"$work/planted/$headerless_path"
readonly headerless_line=$((baseline_predicate_index + 2))
readonly view_after_path=packages/envoy/internal/dispatch/store/migrations/20990101000002_baseline.up.sql
printf '%s\n' "$baseline_marker" "${baseline_function_lines[@]}" \
  'CREATE VIEW public.planted_decisions AS SELECT a.id FROM public.artifacts a WHERE true' \
  "      $baseline_decisions_predicate" ';' >"$work/planted/$view_after_path"
# Enough lines follow the view that the text compared around its predicate is whole.
for _ in "${baseline_function_lines[@]}"; do printf -- '--\n'; done >>"$work/planted/$view_after_path"
readonly view_after_function_line=$((baseline_predicate_index + 2))
readonly view_after_line=$((${#baseline_function_lines[@]} + 3))
readonly go_step_path=packages/envoy/internal/dispatch/docs/decision_step.go
mkdir -p "$work/planted/$(dirname -- "$go_step_path")"
printf 'package docs\n\ntype DecisionStep struct{}\n' >"$work/planted/$go_step_path"
readonly go_settings_path=packages/envoy/cmd/dispatch/planted_step_settings.go
readonly -a go_settings=(
  'var HoldDecisionsStep = false'
  'var decisionsStepInterval = 0'
  'var DecisionsStepInterval = 0'
  'const holdSetting = "DISPATCH_TEST_HOLD_DECISIONS_STEP"'
  'const intervalSetting = "DISPATCH_TEST_DECISIONS_STEP_INTERVAL"'
  'const decisionsReleasePass = 0'
  'const PassDecisionsPhase1 = 0'
  'const decisionsPhase = "decisions-phase-1"'
  'const owedMember = "decisions_step_owed"'
)
mkdir -p "$work/planted/$(dirname -- "$go_settings_path")"
{
  printf 'package main\n\n'
  printf '%s\n' "${go_settings[@]}"
} >"$work/planted/$go_settings_path"
git -C "$work/planted" init -q ||
  fail literal "make the planted instance's scratch repository" "git init failed in $work/planted"
sweep_root="$work/planted"
literal_sweep
sweep_root="$root"
planted_found=0
slug_found=0
baseline_planted_found=0
function_copy_found=0
headerless_found=0
view_after_function_found=0
view_after_found=0
go_step_found=0
declare -A go_settings_found=()
for hit in "${hits[@]}"; do
  printf 'planted hit %s\n' "$hit"
  [[ "$hit" != "$planted_path:$planted_line: "* ]] || planted_found=1
  [[ "$hit" != "$slug_path:$slug_line: "* ]] || slug_found=1
  [[ "$hit" != "$baseline_migration:$baseline_planted_line: "* ]] || baseline_planted_found=1
  [[ "$hit" != "$function_copy_path:$function_copy_line: "* ]] || function_copy_found=1
  [[ "$hit" != "$headerless_path:$headerless_line: "* ]] || headerless_found=1
  [[ "$hit" != "$view_after_path:$view_after_function_line: "* ]] || view_after_function_found=1
  [[ "$hit" != "$view_after_path:$view_after_line: "* ]] || view_after_found=1
  [[ "$hit" != "$go_step_path:3: "* ]] || go_step_found=1
  [[ "$hit" != "$go_settings_path:"* ]] || go_settings_found["$(cut -d: -f2 <<<"$hit")"]=1
done
[[ "$planted_found" == 1 ]] ||
  fail literal "the sweep reports the planted line $planted_path:$planted_line as a hit" \
    "it reported ${#hits[@]} hits there, ${#kept_paths[@]} kept paths, ${#research_hits[@]} research records and $admitted admitted lines: the search is broken"
pass literal "the sweep reports the planted line $planted_path:$planted_line under $work/planted as a hit"
[[ "$slug_found" == 1 ]] ||
  fail literal "the sweep reports the retired slug put back at $slug_path:$slug_line as a hit" \
    "it reported ${#hits[@]} hits there: the rig's role mirror is kept or admitted"
pass literal "the sweep reports the retired slug put back at $slug_path:$slug_line, under $work/planted, as a hit"
[[ "$baseline_planted_found" == 1 ]] ||
  fail literal "the sweep reports a copy of the catalog predicate outside its function" \
    "the planted predicate at $baseline_migration:$baseline_planted_line was admitted"
pass literal "the sweep reports a copy of the catalog predicate outside its function"
[[ "$function_copy_found" == 1 ]] ||
  fail literal "the sweep reports the catalog function restated in a migration that is no baseline" \
    "the planted predicate at $function_copy_path:$function_copy_line was admitted"
pass literal "the sweep reports the catalog function restated in a migration that is no baseline"
[[ "$headerless_found" == 1 ]] ||
  fail literal "the sweep reports the catalog function in a baseline-named migration without the baseline marker" \
    "the planted predicate at $headerless_path:$headerless_line was admitted"
pass literal "the sweep reports the catalog function in a baseline-named migration without the baseline marker"
[[ "$view_after_function_found" == 0 ]] ||
  fail literal "the sweep admits the catalog function, in pg_dump's text, in a planted baseline" \
    "it reported $view_after_path:$view_after_function_line"
[[ "$view_after_found" == 1 ]] ||
  fail literal "the sweep reports the catalog predicate in a view after the function's text ends" \
    "the planted predicate at $view_after_path:$view_after_line was admitted"
pass literal "the sweep admits the catalog function in a planted baseline and reports the same predicate in the view after it"
[[ "$go_step_found" == 1 ]] ||
  fail literal "the sweep reports the restored Go step" "it admitted $go_step_path:3"
pass literal "the sweep reports the restored Go step"
for index in "${!go_settings[@]}"; do
  [[ -n "${go_settings_found[$((index + 3))]:-}" ]] ||
    fail literal "the sweep reports a setting of the removed step" \
      "it admitted $go_settings_path:$((index + 3)): ${go_settings[$index]}"
done
pass literal "the sweep reports each of the ${#go_settings[@]} planted settings of the removed step"

literal_sweep
for path in "${!kept_paths[@]}"; do
  printf 'kept %s %s\n' "${kept_paths[$path]}" "$path"
done | sort
for path in "${!research_hits[@]}"; do
  printf 'research %s: hit count %s, research evidence the production sweep leaves out\n' "$path" "${research_hits[$path]}"
done | sort
for hit in "${hits[@]}"; do
  printf 'hit %s\n' "$hit"
done
[[ "${#kept_paths[@]}" -gt 0 ]] ||
  fail literal "the sweep reads the checkout" "it found no hit at all, not even in the kept test material: the search is broken"
pass literal "the sweep found $literal_seen lines in the checkout outside $research_dir, ${#kept_paths[@]} kept paths and $admitted admitted lines among them, and left out ${#research_hits[@]} research records, each printed above as research"
[[ "${#hits[@]}" -eq 0 ]] ||
  fail literal "no production file spells the decisions document or step" "${#hits[@]} lines still do, each printed above as hit"
pass literal "no production file spells decisions.md, decisions-md, ArtifactRoleDecisions, GatedStepDecisions, DesignStepDecisions, DecisionStep or a setting of the removed step"

# statement_end: a line that ends a statement, with a semicolon alone or before comment text. One
# rule for open_declaration and for the controls that find where a statement ends.
readonly statement_end=';[[:space:]]*(//.*|/[*].*)?$'

# open_declaration PATH NUMBER: the name of the declaration whose statement is still open at line
# NUMBER of PATH: the last one that starts above it, when no line from its start to the line above
# NUMBER ends a statement (statement_end); empty when that statement has ended.
open_declaration() {
  sed -n "1,$(($2 - 1))p" "$sweep_root/$1" | awk -v end="$statement_end" '
    /^(export )?(declare )?(const|let|type|interface|function|enum) [A-Za-z_$][A-Za-z0-9_$]*/ {
      rest = $0
      sub(/^(export )?(declare )?(const|let|type|interface|function|enum) /, "", rest)
      match(rest, /^[A-Za-z_$][A-Za-z0-9_$]*/)
      name = substr(rest, 1, RLENGTH)
      open = 1
    }
    $0 ~ end { open = 0 }
    END { if (open) print name }'
}

# statement_end_line PATH NAME: the line of PATH where the statement that declares NAME ends.
statement_end_line() {
  sed -E -n "\\#^(export )?(const|let|type) $2 #,\\#${statement_end}#=" "$root/$1" | tail -n 1
}

query_key_line() {
  local rest="$1" key="(queryKey: |QueryData(<[A-Za-z]+>)?\\()\\[${quoted_word}, "
  [[ "$rest" =~ $key ]] || return 1
  while [[ "$rest" =~ $key ]]; do
    rest="${rest/"${BASH_REMATCH[0]}"/}"
  done
  [[ "$rest" != *"$quoted_word"* ]]
}

word_only_in() {
  local rest="$1" fragment
  shift
  for fragment in "$@"; do rest="${rest//"$fragment"/}"; done
  [[ "$rest" != *"$quoted_word"* ]]
}

# tree_mode_entry PATH NUMBER: whether line NUMBER of PATH is the decisions entry of TREE_MODE_KINDS as
# page-routes.ts writes it. The statement from its const line through its end must be exactly the view
# list, one bare entry a line, and NUMBER its fourth entry. A role argument of a call nested in the list
# lies inside the same open statement, but it is no entry of the list, so it stays a hit.
tree_mode_entry() {
  local start expected
  start="$(sed -n "1,$2p" "$sweep_root/$1" | awk '/^(export )?const TREE_MODE_KINDS[: ]/ { line = NR } END { print line }')"
  [[ "$start" =~ ^[1-9][0-9]*$ && "$2" -eq $((start + 4)) ]] || return 1
  expected="$(printf '%s\n' "const TREE_MODE_KINDS: ReadonlySet<string> = new Set([" "${dq}conversation${dq}," \
    "${dq}spec${dq}," "${dq}verification${dq}," "${quoted_word}," "]);")"
  [[ "$(sed -n "${start},$((start + 5))p" "$sweep_root/$1" | sed -E 's/^[[:space:]]+//; s/[[:space:]]+$//')" == "$expected" ]]
}

step_admission() {
  local path="$1" number="$2" text="$3" bare declaration="" roles
  case "$path" in
    packages/dispatch/web/src/features/issue/gated-steps.ts | */gated-step-approvals.e2e.ts) return 0 ;;
  esac
  if query_key_line "$text"; then
    printf 'the query key of the Decisions view'
    return 0
  fi
  bare="${text#"${text%%[![:space:]]*}"}"
  bare="${bare%"${bare##*[![:space:]]}"}"
  if [[ "$bare" == "${quoted_word}," || "$bare" == "| ${quoted_word}" ]]; then
    declaration="$(open_declaration "$path" "$number")"
  fi
  case "$path" in
    packages/dispatch/web/src/features/issue/issue-tab-list.ts)
      [[ "$text" != *"{ id: ${quoted_word}, label: ${dq}Decisions${dq} }"* ]] || printf 'the Decisions tab' ;;
    packages/dispatch/web/src/components/Tabs.test.tsx)
      [[ "$text" != *"{ id: ${quoted_word}, label: ${dq}Decisions${dq} }"* ]] || printf 'test material: the Decisions tab' ;;
    packages/dispatch/web/src/features/issue/IssuePage.tsx)
      if [[ "$bare" == "treeViewPanel(${quoted_word})" ]]; then
        printf 'the Decisions view of the conversation tree'
      elif [[ "$text" == *"activeTab === ${quoted_word}"* || "$text" == *"activeTab !== ${quoted_word}"* ||
        "$text" == *"label: ${dq}Decisions tab${dq}, tab: ${quoted_word} }"* ]]; then
        printf 'the Decisions tab'
      fi
      ;;
    packages/dispatch/web/src/features/conversation-tree/views/TreeView.tsx)
      [[ "$bare" != "export type TreeViewName = ${dq}spec${dq} | ${dq}verification${dq} | ${quoted_word};" ]] ||
        printf 'the Decisions view of the conversation tree (TreeViewName)' ;;
    packages/dispatch/web/src/features/conversation-tree/TreeViewTab.test.tsx)
      [[ "$bare" != "const VIEWS: readonly TreeViewName[] = [${dq}spec${dq}, ${dq}verification${dq}, ${quoted_word}];" ]] ||
        printf 'test material: the Decisions view of the conversation tree' ;;
    packages/dispatch/web/src/features/conversation-tree/tree-margin.test.tsx)
      [[ "$bare" != "for (const tab of [${dq}spec${dq}, ${dq}verification${dq}, ${quoted_word}]) {" ]] ||
        printf 'test material: the Decisions view of the conversation tree' ;;
    packages/dispatch/e2e/conversation-tree-acts.e2e.ts)
      [[ "$bare" != "for (const view of [${dq}spec${dq}, ${dq}verification${dq}, ${quoted_word}]) {" ]] ||
        printf 'test material: the Decisions view of the conversation tree' ;;
    packages/dispatch/web/src/features/conversation-tree/views/DecisionsView.test.tsx)
      [[ "$bare" != "const view = drawView(${quoted_word});" && "$bare" != "const view = drawView(${quoted_word}, {" ]] ||
        printf 'test material: the Decisions view of the conversation tree' ;;
    packages/dispatch/web/src/features/issue-page/page-words.ts)
      if [[ "$bare" == "${quoted_word}," && "$declaration" == PRESET_ORDER ]]; then
        printf 'the Decisions tab of the filter row (PRESET_ORDER)'
      fi
      ;;
    packages/dispatch/web/src/features/issue-page/issue-address.ts)
      [[ "$text" != *"decisions: ${quoted_word},"* ]] || printf 'the Decisions filter of the issue page'"'"'s address' ;;
    packages/dispatch/web/src/features/issue-page/presets.ts)
      [[ "$text" != *"view(${quoted_word})"* ]] || printf 'the Decisions filter of the issue page' ;;
    packages/dispatch/web/src/features/issue-page/useIssueTree.ts)
      [[ "$text" != *"[${quoted_word}, key]"* ]] || printf 'the query key of the Decisions read' ;;
    packages/dispatch/web/src/features/issue-page/DecisionActions.tsx)
      [[ "$text" != *"[${quoted_word}, <key>]"* ]] || printf 'the query key of the Decisions read' ;;
    packages/dispatch/web/src/features/issue-page/IssuePropertiesRow.tsx)
      [[ "$text" != *"presetPath(issue.key, ${quoted_word})"* ]] ||
        printf 'the Decisions filter of the issue page'"'"'s address' ;;
    packages/dispatch/web/src/features/issue-page/useIssueKeymap.ts)
      [[ "$text" != *"toggled(key, ${quoted_word}"* && "$text" != *"tab: ${quoted_word},"* ]] ||
        printf 'the Decisions tab of the issue page'"'"'s keymap' ;;
    packages/dispatch/e2e/issue-page-d.e2e.ts)
      [[ "$text" != *"presetToggle(page, ${quoted_word})"* &&
        "$text" != *"addressOf(key, ${quoted_word})"* &&
        "$text" != *"[${dq}d${dq}, ${quoted_word}]"* &&
        "$text" != *"[${dq}spec${dq}, ${dq}verification${dq}, ${dq}plan${dq}, ${quoted_word}]"* ]] ||
        printf 'test material: the Decisions tab of the issue page' ;;
    packages/dispatch/web/src/features/issue-page/slots/view-decisions.tsx)
      [[ "$text" != *"presetView(root, ${quoted_word}, "* ]] || printf 'the Decisions filter of the issue page' ;;
    packages/dispatch/web/src/features/issue-page/slots/stage-fixtures.tsx)
      [[ "$bare" != "preset = ${quoted_word}," ]] || printf 'test material: the Decisions filter of the issue page' ;;
    packages/dispatch/web/src/features/issue-page/slots/stage.test.tsx | packages/dispatch/web/src/features/issue-page/decisions-filter/view-decisions-slot.test.tsx)
      [[ "$text" != *"presetPath(KEY, ${quoted_word})"* ]] ||
        printf 'test material: the Decisions filter of the issue page'"'"'s address' ;;
    packages/dispatch/web/src/features/issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx)
      if [[ "$text" =~ presetView\(.*,\ ${dq}decisions${dq}, ]]; then
        printf 'test material: the Decisions filter of the issue page'
      elif [[ "$bare" == "[${quoted_word}, KEY]," ]]; then
        printf 'test material: the query key of the Decisions view'
      elif [[ "$bare" == "const queryKey = read === ${dq}issue-decisions${dq} ? [${quoted_word}, KEY] : [${dq}asks${dq}, KEY];" ]]; then
        printf 'test material: the query key of the Decisions view'
      fi
      ;;
    packages/dispatch/e2e/issue-page-q.e2e.ts)
      ! word_only_in "$text" "openPreset(page, seeded.key, ${quoted_word})" \
        "presetPath(seeded.key, ${quoted_word})" "presetPath(issue.key, ${quoted_word})" \
        "presetPath(key, ${quoted_word})" ||
        printf 'test material: the Decisions filter of the issue page' ;;
    packages/dispatch/web/src/__tests__/drawn-again-focus.test.tsx)
      ! word_only_in "$text" "presetPath(issue.key, ${quoted_word})" ||
        printf 'test material: the Decisions filter of the issue page'"'"'s address' ;;
    packages/dispatch/e2e/decision-change-key.e2e.ts)
      [[ "$bare" != "await openPreset(page, seeded.key, ${quoted_word});" ]] ||
        printf 'test material: the Decisions filter of the issue page' ;;
    packages/dispatch/e2e/held-focus.e2e.ts)
      [[ "$bare" != "await openPreset(page, issue.key, ${quoted_word});" ]] ||
        printf 'test material: the Decisions filter of the issue page' ;;
    packages/dispatch/web/src/features/doc/spec-marks.ts)
      case "$bare" in
        "? ([${quoted_word}, issueKey] as const)" | ": ([${quoted_word}, issueKey, view] as const),")
          printf 'the query key of the Decisions read' ;;
      esac ;;
    packages/dispatch/web/src/features/margin/DecisionCard.test.tsx)
      [[ "$bare" != "expect(client.getQueryState([${quoted_word}, ${dq}CORE-1${dq}])?.fetchStatus).toBe(${dq}paused${dq});" ]] ||
        printf 'test material: the query key of the Decisions read' ;;
    packages/contracts/src/legion-api.test.ts)
      [[ "$bare" != "{ field: ${dq}designGate${dq}, step: ${quoted_word}, old: ${dq}closed${dq}, new: ${dq}open${dq} }," ]] ||
        printf 'test material: a retired step the state event decoder must reject' ;;
    packages/contracts/src/dispatch-api-history.ts)
      ! word_only_in "$text" "HISTORICAL_TREE_VIEWS = [${dq}spec${dq}, ${dq}verification${dq}, ${dq}plan${dq}, ${quoted_word}]" ||
        printf 'the Decisions view a stored version is read in (HISTORICAL_TREE_VIEWS)' ;;
    packages/dispatch/web/src/features/refs/page-routes.ts)
      if [[ "$text" == *"| { key: string; kind: ${quoted_word} }"* ]]; then
        printf 'the dispatch://KEY/decisions route (IssueRoute)'
      elif [[ "$bare" == "| ${quoted_word}" && "$declaration" == IssueTab ]]; then
        printf 'the Decisions tab the dispatch://KEY/decisions route opens (IssueTab)'
      elif [[ "$bare" == "${quoted_word}," && ("$declaration" == PLAIN_ISSUE_TABS || "$declaration" == ISSUE_TABS) ]]; then
        printf 'the dispatch://KEY/decisions route (%s)' "$declaration"
      elif [[ "$bare" == "const ISSUE_TAB_ROUTES = [...PLAIN_ISSUE_TABS, ${quoted_word}] as const;" ]]; then
        printf 'the dispatch://KEY/decisions route (ISSUE_TAB_ROUTES)'
      elif [[ "$bare" == "${quoted_word}," && "$declaration" == TREE_MODE_KINDS ]] && tree_mode_entry "$path" "$number"; then
        printf 'the Decisions view of the conversation tree (TREE_MODE_KINDS)'
      fi
      ;;
    packages/dispatch/web/src/features/refs/routes.test.ts)
      if [[ "$text" == *"kind: ${quoted_word} as const"* || "$text" == *"issueTabForRoute(route, undefined)).toBe(${quoted_word})"* ]]; then
        printf 'test material: the dispatch://KEY/decisions route'
      elif [[ "$bare" == "for (const view of [${dq}conversation${dq}, ${dq}spec${dq}, ${dq}verification${dq}, ${quoted_word}]) {" ]]; then
        printf 'test material: the Decisions view of the conversation tree'
      fi
      ;;
    packages/dispatch/web/src/features/issue/DecisionsPanel.test.tsx)
      if [[ "$text" == *"DecisionsRead[${quoted_word}]"* ]]; then
        printf 'test material: the old decisions member of the Decisions view'"'"'s read, kept for one release (compat-objects)'
      elif [[ "$bare" == "expect(queryClient.getQueryState([${quoted_word}, ${dq}CORE-1${dq}])?.fetchStatus).toBe(${dq}idle${dq})" ]]; then
        printf 'test material: the query key of the Decisions view'
      fi
      ;;
    packages/dispatch/web/src/features/issue/DecisionsPanel.tsx)
      [[ "$bare" != "replaceQueryData<IssueDecisions>(queryClient, [${quoted_word}, issueKey], (view) =>" ]] ||
        printf 'the query key of the Decisions view' ;;
    packages/dispatch/web/src/__tests__/event-feed.test.ts)
      if [[ "$text" == *"decisions: { key: [${quoted_word}, "* || "$text" == *"spares: [${quoted_word}],"* ]]; then
        printf 'test material: the query key of the Decisions view'
      elif [[ "$bare" == "role: ${quoted_word}," ]]; then
        printf 'test material: the role a document.retired event reports of the decisions document it retired'
      fi
      ;;
    packages/dispatch/web/src/__tests__/event-feed-socket.test.tsx)
      if [[ "$bare" == "[${quoted_word}, ${dq}CORE-1${dq}]," ||
        "$bare" == "expect(isStale([${quoted_word}, ${dq}CORE-1${dq}])).toBe(true);" ]]; then
        printf 'test material: the query key of the Decisions view'
      elif [[ "$bare" == "role: ${quoted_word}," ]]; then
        printf 'test material: the role a document.retired event reports of the decisions document it retired'
      fi
      ;;
    packages/dispatch/web/src/features/issue-page/IssuePresets.test.tsx)
      [[ ! "$bare" =~ ^\[${dq}\{[A-Za-z]+\}${dq},\ ${dq}decisions${dq}\],$ ]] ||
        printf 'test material: the Decisions tab of the filter row' ;;
    packages/dispatch/web/src/features/issue-page/presets.test.ts | packages/dispatch/web/src/features/issue-page/decisions-filter/decisions-parts.test.ts | packages/dispatch/web/src/features/issue-page/decisions-filter/decisions-entries.test.tsx)
      [[ ! "$text" =~ presetView\(.*,\ ${dq}decisions${dq}, && "$text" != *"drawn(root, ${quoted_word})"* &&
        "$text" != *"[${dq}spec${dq}, ${dq}verification${dq}, ${dq}plan${dq}, ${quoted_word}]"* ]] ||
        printf 'test material: the Decisions filter of the issue page' ;;
    packages/dispatch/web/src/features/issue-page/issue-address.test.ts)
      [[ "$text" != *"presetPath(${dq}CORE-1${dq}, ${quoted_word})"* &&
        "$text" != *"[${dq}spec${dq}, ${dq}verification${dq}, ${dq}plan${dq}, ${quoted_word}]"* &&
        "$text" != *"[${dq}dashboard${dq}, ${dq}spec${dq}, ${dq}verification${dq}, ${dq}plan${dq}, ${quoted_word}]"* ]] ||
        printf 'test material: the Decisions filter of the issue page'"'"'s address' ;;
    packages/dispatch/web/src/features/issue-page/IssueHeader.test.tsx)
      if [[ "$bare" == "${quoted_word}," && "$declaration" == TWENTY_LABELS ]]; then
        printf 'test material: an issue label in TWENTY_LABELS'
      fi
      ;;
    packages/dispatch/web/src/features/issue-page/spec-filter/SpecFilterBody.drawn.test.tsx)
      [[ "$text" != *"getQueryState([${quoted_word}, KEY])"* &&
        "$text" != *"setQueryDefaults([${quoted_word}, KEY],"* ]] ||
        printf 'test material: the query key of the Decisions view' ;;
    packages/dispatch/web/src/features/dashboard/waiting-timing.test.tsx)
      [[ "$bare" != "await refresh(client, [${quoted_word}, KEY]);" ]] ||
        printf 'test material: the query key of the Decisions view' ;;
    packages/dispatch/web/src/features/issue-page/waiting-walk.test.tsx)
      if [[ "$text" == *"presetPath(KEY, ${quoted_word})"* ]]; then
        printf 'test material: the Decisions filter of the issue page'"'"'s address'
      elif [[ "$text" == *"refresh(client, [${quoted_word}, KEY])"* ]]; then
        printf 'test material: the query key of the Decisions view'
      fi
      ;;
    packages/dispatch/web/src/features/margin/DecisionCard.tsx)
      [[ "$text" != *"[${quoted_word}, <key>]"* ]] ||
        printf 'the query key of the Decisions read' ;;
    packages/dispatch/web/src/features/dashboard/fixtures/decisions.json)
      [[ "$bare" != "${quoted_word}: []," ]] ||
        printf 'test material: the old decisions member of the Decisions view'"'"'s read, kept for one release (compat-objects)' ;;
    packages/dispatch/web/src/api/event-compatibility.test.ts)
      [[ "$bare" != "[${quoted_word}, key]," ]] ||
        printf 'test material: the query key of the Decisions view' ;;
    packages/dispatch/web/src/features/refs/dashboard-pages-file.test.ts)
      [[ "$bare" != "{ page: ${quoted_word}, reference: ${quoted_word} }," ]] ||
        printf 'test material: the Decisions tab of the dashboard'"'"'s pages file' ;;
    packages/dispatch/web/src/features/refs/threads-route.test.ts)
      [[ "$bare" != "[${dq}/issues/ACME-1/decisions${dq}, ${quoted_word}]," ]] ||
        printf 'test material: the dispatch://KEY/decisions route' ;;
    packages/dispatch/e2e/ask-body-today.e2e.ts)
      [[ "$text" != *"[${quoted_word}, ${dq}spec${dq}]"* &&
        "$text" != *"surface === ${quoted_word}"* ]] ||
        printf 'test material: the Decisions tab of today'"'"'s issue page' ;;
    packages/dispatch/e2e/issue-page-dashboard.e2e.ts)
      [[ "$text" != *"presetPath(key, ${quoted_word})"* &&
        "$text" != *"[${dq}conversation${dq}, ${dq}spec${dq}, ${dq}verification${dq}, ${dq}plan${dq}, ${quoted_word}]"* ]] ||
        printf 'test material: the Decisions filter of the issue page' ;;
    packages/dispatch/e2e/issue-page-j.e2e.ts)
      if [[ "$text" == *"presetToggle(page, ${quoted_word})"* || "$text" == *"presetPath(seeded.key, ${quoted_word})"* ]]; then
        printf 'test material: the Decisions filter of the issue page'
      elif [[ "$text" == *"[${dq}coverage${dq}, ${quoted_word}, ${dq}results${dq}]"* ]]; then
        printf 'test material: the Decisions read route'
      fi
      ;;
    packages/dispatch/web/src/features/issue-page/useIssueTree.test.tsx)
      if [[ ("$bare" == "| ${quoted_word}" && "$declaration" == TreeRead) ||
        ("$bare" == "${quoted_word}," && "$declaration" == TREE_READS) || "$text" == *"answered(${quoted_word});"* ]]; then
        printf 'test material: the Decisions read the issue tree waits on'
      elif [[ "$text" == *"{ role: ${quoted_word} }"* ]]; then
        printf 'test material: a decisions document an earlier release stored, whose role DocumentRoleSchema still reads (contract-read-side)'
      fi
      ;;
    packages/dispatch/web/src/features/issue-page/outline-reads.test.tsx)
      [[ "$bare" != "answer(${quoted_word}, decisionsRead([]))" && "$bare" != "source: ${quoted_word}," ]] ||
        printf 'test material: the Decisions read an issue outline observes' ;;
    packages/dispatch/web/src/features/issue-page/issue-tree.test.ts)
      [[ "$bare" != "role: ${quoted_word}," ]] ||
        printf 'test material: a decisions document an earlier release stored, whose role DocumentRoleSchema still reads (contract-read-side)' ;;
    packages/dispatch/web/src/features/issue/gated-steps.test.ts)
      [[ "$text" != *"gatedStepEntries(gating(${quoted_word}, "* ]] ||
        printf 'test material: a stored step list holding the retired step, which GATED_STEPS still reads (contract-read-side)' ;;
    packages/contracts/src/dashboard-pages.json)
      [[ "$bare" != "${dq}page${dq}: ${quoted_word}," && "$bare" != "${dq}reference${dq}: ${quoted_word}" ]] ||
        printf 'the Decisions tab of the dashboard'"'"'s pages file' ;;
    packages/contracts/src/legion-roles.ts)
      [[ "$text" != *"GATED_STEPS ="* ]] || printf 'GATED_STEPS, kept for one release (contract-read-side)' ;;
    packages/contracts/src/dispatch-api-documents.ts)
      # The schema's list counts only while its statement is open: open above the line, and no
      # semicolon on the line before the list's last copy, since text after one is a new statement.
      roles="[${dq}verification${dq}, ${dq}plan${dq}, ${quoted_word}]"
      [[ "$(open_declaration "$path" "$number")" != DocumentRoleSchema || "${text%"$roles"*}" == *";"* ]] ||
        ! word_only_in "$text" "$roles" ||
        printf 'DocumentRoleSchema, kept for one release (contract-read-side)' ;;
    packages/contracts/src/dispatch-api.generated.ts)
      [[ ! "$text" =~ steps?:\ (null\ \|\ \()?${dq}decisions${dq} ]] ||
        printf 'the generated step types, since the gated-steps write still admits the step (steps-write-admits)' ;;
    packages/dispatch/e2e/acceptance/seed-decisions.sh)
      [[ "$text" != *steps* ]] || printf 'test material: the base release'"'"'s gated steps, which must still hold the old step' ;;
  esac
}

step_sweep() {
  local hit path rest number text serves
  step_hits=()
  step_admitted=0
  sweep_grep "$quoted_word" packages/contracts/src packages/dispatch/web/src packages/dispatch/e2e
  while IFS= read -r hit; do
    path="${hit%%:*}"
    rest="${hit#*:}"
    number="${rest%%:*}"
    text="${rest#*:}"
    serves="$(step_admission "$path" "$number" "$text")"
    if [[ -n "$serves" ]]; then
      printf 'admitted %s:%s serves %s\n' "$path" "$number" "$serves"
      step_admitted=$((step_admitted + 1))
      continue
    fi
    step_hits+=("$path:$number: $text")
  done <"$work/hits"
}

readonly -a planted_step_paths=(
  packages/dispatch/web/src/features/issue/gated-steps.ts
  packages/dispatch/web/src/features/issue/DecisionsPanel.tsx
  packages/dispatch/web/src/features/issue/issue-tab-list.ts
  packages/dispatch/web/src/features/issue/IssuePage.tsx
  packages/dispatch/web/src/features/conversation-tree/views/TreeView.tsx
  packages/dispatch/web/src/features/issue-page/page-words.ts
  packages/dispatch/web/src/features/refs/page-routes.ts
  packages/dispatch/web/src/features/issue/gated-steps.test.ts
  packages/contracts/src/dispatch-api-history.ts
  packages/contracts/src/dispatch-api-documents.ts
  packages/dispatch/e2e/issue-page-q.e2e.ts
)
readonly planted_word="${dq}decisions${dq}"
planted_step_lines=()
plant_step() {
  local path="$1" planted="$work/planted-step/$1"
  if [[ ! -e "$planted" ]]; then
    mkdir -p "$(dirname -- "$planted")"
    if [[ -f "$root/$path" ]]; then
      cp -- "$root/$path" "$planted"
      printf '\n' >>"$planted"
    else
      : >"$planted"
    fi
  fi
  printf '%s\n' "$2" >>"$planted"
  planted_step_lines+=("$path:$(wc -l <"$planted")")
}
# A bare statement put straight after a statement ends is no part of it, so the sweep reports it,
# though the declaration's own line holds the same word. The copy of the schema's file holds four
# such ends: the checkout's own, two more schemas whose closing lines carry comment text, and one
# whose closing line starts a second statement. The copy of page-words.ts holds one after
# PRESET_ORDER, whose bare lines that name the step are admitted.
readonly schema_file=packages/contracts/src/dispatch-api-documents.ts
schema_end="$(statement_end_line "$schema_file" DocumentRoleSchema)"
[[ "$schema_end" =~ ^[1-9][0-9]*$ ]] ||
  fail step "find where DocumentRoleSchema's statement ends in $schema_file" "sed found '$schema_end'"
mkdir -p "$(dirname -- "$work/planted-step/$schema_file")"
sed "${schema_end}a\\
  ([${dq}verification${dq}, ${dq}plan${dq}, $planted_word]);" "$root/$schema_file" >"$work/planted-step/$schema_file"
planted_step_lines+=("$schema_file:$((schema_end + 1))")
for closing_comment in '// read side' '/* read side */ // kept'; do
  printf '\nexport const DocumentRoleSchema = /* @__PURE__ */ lazySchema(%s, () =>\n  z.enum([%s, %s, %s])\n); %s\n  ([%s, %s, %s]);\n' \
    "${dq}DocumentRoleSchema${dq}" "${dq}verification${dq}" "${dq}plan${dq}" "$planted_word" "$closing_comment" \
    "${dq}verification${dq}" "${dq}plan${dq}" "$planted_word" >>"$work/planted-step/$schema_file"
  planted_step_lines+=("$schema_file:$(wc -l <"$work/planted-step/$schema_file")")
done
printf '\nexport const DocumentRoleSchema = /* @__PURE__ */ lazySchema(%s, () =>\n  z.enum([%s, %s, %s])\n); void z.enum([%s, %s, %s]);\n' \
  "${dq}DocumentRoleSchema${dq}" "${dq}verification${dq}" "${dq}plan${dq}" "$planted_word" \
  "${dq}verification${dq}" "${dq}plan${dq}" "$planted_word" >>"$work/planted-step/$schema_file"
planted_step_lines+=("$schema_file:$(wc -l <"$work/planted-step/$schema_file")")
readonly preset_file=packages/dispatch/web/src/features/issue-page/page-words.ts
preset_end="$(statement_end_line "$preset_file" PRESET_ORDER)"
[[ "$preset_end" =~ ^[1-9][0-9]*$ ]] ||
  fail step "find where PRESET_ORDER's statement ends in $preset_file" "sed found '$preset_end'"
mkdir -p "$(dirname -- "$work/planted-step/$preset_file")"
sed "${preset_end}a\\
  $planted_word," "$root/$preset_file" >"$work/planted-step/$preset_file"
planted_step_lines+=("$preset_file:$((preset_end + 1))")
for planted_step_path in "${planted_step_paths[@]}"; do
  [[ -f "$root/$planted_step_path" ]] ||
    fail step "read $planted_step_path to plant the step in" "the checkout holds no such file"
  plant_step "$planted_step_path" "export const plantedStep = $planted_word;"
done
readonly query_key_file=packages/dispatch/web/src/api/event-refresh.ts
[[ -f "$root/$query_key_file" ]] ||
  fail step "read $query_key_file to plant a step list beside the word query in" "the checkout holds no such file"
plant_step "$query_key_file" "export const plantedQuery = { query: true, steps: [$planted_word, ${dq}spec${dq}] };"
plant_step "$query_key_file" "export const plantedKeyAndSteps = { queryKey: [$planted_word, key], steps: [$planted_word, ${dq}spec${dq}] };"
readonly -a admitted_texts=(
  "[$planted_word, ${dq}CORE-1${dq}],"
  "expect(isStale([$planted_word, ${dq}CORE-1${dq}])).toBe(true);"
  "role: $planted_word,"
  "const ISSUE_TAB_ROUTES = [...PLAIN_ISSUE_TABS, $planted_word] as const;"
  "replaceQueryData<IssueDecisions>(queryClient, [$planted_word, issueKey], (view) =>"
  "expect(queryClient.getQueryState([$planted_word, ${dq}CORE-1${dq}])?.fetchStatus).toBe(${dq}idle${dq})"
  "const queryKey = read === ${dq}issue-decisions${dq} ? [$planted_word, KEY] : [${dq}asks${dq}, KEY];"
  "answer($planted_word, decisionsRead([]))"
  "source: $planted_word,"
  "export const HISTORICAL_TREE_VIEWS = [${dq}spec${dq}, ${dq}verification${dq}, ${dq}plan${dq}, $planted_word] as const;"
  "await gotoIssue(page, presetPath(issue.key, $planted_word));"
  "await openPreset(page, issue.key, $planted_word);"
  "? ([$planted_word, issueKey] as const)"
  ": ([$planted_word, issueKey, view] as const),"
  "expect(client.getQueryState([$planted_word, ${dq}CORE-1${dq}])?.fetchStatus).toBe(${dq}paused${dq});"
  "{ field: ${dq}designGate${dq}, step: $planted_word, old: ${dq}closed${dq}, new: ${dq}open${dq} },"
  "export type TreeViewName = ${dq}spec${dq} | ${dq}verification${dq} | $planted_word;"
  "treeViewPanel($planted_word)"
  "for (const view of [${dq}spec${dq}, ${dq}verification${dq}, $planted_word]) {"
  "const view = drawView($planted_word);"
)
for admitted_text in "${admitted_texts[@]}"; do
  plant_step packages/dispatch/web/src/__tests__/planted-admitted-texts.test.ts "  $admitted_text"
done
plant_step packages/dispatch/e2e/decision-change-key.e2e.ts \
  "await openPreset(page, seeded.key, $planted_word); await registerGate(page, { steps: [$planted_word] });"
plant_step packages/dispatch/e2e/issue-page-q.e2e.ts \
  "await registerGate(page, { steps: [$planted_word] }, presetPath(issue.key, $planted_word));"
plant_step packages/dispatch/web/src/__tests__/drawn-again-focus.test.tsx \
  "shellAt(\`\${presetPath(issue.key, $planted_word)}?issue_page=new\`, { steps: [$planted_word] });"
plant_step packages/contracts/src/dispatch-api-documents.ts \
  "export const PlantedRoles = z.enum([${dq}verification${dq}, ${dq}plan${dq}, $planted_word]);"
plant_step packages/contracts/src/dispatch-api-history.ts \
  "export const HISTORICAL_TREE_VIEWS = [${dq}spec${dq}, ${dq}verification${dq}, ${dq}plan${dq}, $planted_word] as const; export const SENT_STEPS = [$planted_word];"
# A role argument of a call nested in the view list, and a decisions line at the list's fourth entry
# among other text, lie inside the open TREE_MODE_KINDS statement but are no entry of the list.
plant_step packages/dispatch/web/src/features/refs/page-routes.ts \
  "$(printf '%s\n' "const TREE_MODE_KINDS: ReadonlySet<string> = new Set([" "  ${dq}conversation${dq}," "  ${dq}spec${dq}," \
    "  ${dq}verification${dq}," "  requestDocument({" "    role:" "      $planted_word,")"
plant_step packages/dispatch/web/src/features/refs/page-routes.ts \
  "$(printf '%s\n' "const TREE_MODE_KINDS: ReadonlySet<string> = new Set([" "  ${dq}conversation${dq}," "  ${dq}spec${dq}," \
    "  send({ step:" "  $planted_word,")"
git -C "$work/planted-step" init -q ||
  fail step "make the planted instance's scratch repository" "git init failed in $work/planted-step"
sweep_root="$work/planted-step"
step_sweep
sweep_root="$root"
for hit in "${step_hits[@]}"; do
  printf 'planted hit %s\n' "$hit"
done
for planted in "${planted_step_lines[@]}"; do
  planted_found=0
  for hit in "${step_hits[@]}"; do
    [[ "$hit" != "$planted: "* ]] || planted_found=1
  done
  [[ "$planted_found" == 1 ]] ||
    fail step "the sweep reports the planted line $planted as a hit" \
      "it reported ${#step_hits[@]} hits there and $step_admitted admitted lines: that line is admitted by its file, or by a word beside it"
  pass step "the sweep reports the planted line $planted, under $work/planted-step, as a hit"
done
for hit in "${step_hits[@]}"; do
  [[ "$hit" != "$query_key_file:"* ]] || [[ " ${planted_step_lines[*]} " == *" ${hit%%: *} "* ]] ||
    fail step "the sweep admits the query keys of the copy of $query_key_file" "it reports $hit"
done
pass step "the sweep admits the query keys of the copy of $query_key_file, and reports the two lines planted beside them"

step_sweep
for hit in "${step_hits[@]}"; do
  printf 'hit %s\n' "$hit"
done
[[ "$step_admitted" -gt 0 ]] ||
  fail step "the sweep reads the three trees" "it found no hit at all, not even the Decisions view R11 keeps: the search is broken"
[[ "${#step_hits[@]}" -eq 0 ]] ||
  fail step "no caller of this build sends the step or asks for the document by that role" \
    "${#step_hits[@]} lines do, each printed above as hit"
pass step "the word decisions in quotes stands only where R11 keeps it ($step_admitted lines, each printed above)"

contracts="$root/packages/contracts/src"
# shellcheck disable=SC2016 # the single-quoted script is JavaScript, whose ${…} bun expands
bun -e '
  const [, apiPath, rolesPath, ...words] = process.argv;
  const [api, roles] = await Promise.all([import(apiPath), import(rolesPath)]);
  const register = api.LegionGateRegisterRequest.shape.step;
  const secret = (steps) => api.LegionControllerSecretResponse.safeParse({ secret: "s", designGateSteps: steps }).success;
  console.log(`DESIGN_GATE_STEPS=${roles.DESIGN_GATE_STEPS.join(",")}`);
  for (const word of words) {
    console.log(`register_${word}=${register.safeParse(word).success}`);
    console.log(`secret_${word}=${secret([word])}`);
  }
' "$contracts/legion-api.ts" "$contracts/legion-roles.ts" decisions spec >"$work/contract" 2>&1 ||
  fail contract "read the daemon's contract" "bun: $(<"$work/contract")"
cat "$work/contract"
grep -qx 'register_spec=true' "$work/contract" ||
  fail contract "legionDesignStep takes spec, the planted step, in LegionGateRegisterRequest" "$(<"$work/contract")"
grep -qx 'secret_spec=true' "$work/contract" ||
  fail contract "legionDesignStep takes spec, the planted step, in LegionControllerSecretResponse" "$(<"$work/contract")"
grep -qx 'register_decisions=false' "$work/contract" ||
  fail contract "legionDesignStep refuses decisions in LegionGateRegisterRequest" "$(<"$work/contract")"
grep -qx 'secret_decisions=false' "$work/contract" ||
  fail contract "legionDesignStep refuses decisions in LegionControllerSecretResponse" "$(<"$work/contract")"
grep -qx 'DESIGN_GATE_STEPS=criteria,spec' "$work/contract" ||
  fail contract "DESIGN_GATE_STEPS is criteria and spec" "$(<"$work/contract")"
pass contract "legionDesignStep in packages/contracts/src/legion-api.ts refuses decisions and takes spec"
# shellcheck disable=SC2016 # the single-quoted script is JavaScript, whose ${…} bun expands
bun -e '
  const [, path, forbidden, ...allowed] = process.argv;
  const { createLegionTool } = await import(path);
  const { z } = await import("zod");
  const never = () => { throw new Error("schema inspection must not call a dependency"); };
  const tool = createLegionTool({
    pi: { zod: z }, daemon: never, session: never, controllerGrant: never,
    onUpdateAnswered: never, handoffReport: never, branchHead: never, dispatch: never,
  });
  const call = (step) => tool.parameters.safeParse({
    op: "register_gate", issue: "GONE-1", artifactId: "spec", version: 1, step,
  }).success;
  const observed = Object.fromEntries([forbidden, ...allowed].map(step => [step, call(step)]));
  if (observed[forbidden] || !allowed.every(step => observed[step])) {
    throw new Error(`register_gate schema: ${JSON.stringify(observed)}`);
  }
' "$root/packages/pi-legion/src/tools.ts" decisions spec criteria >"$work/tool-contract" 2>&1 ||
  fail contract "the registered tool accepts spec and criteria, and refuses decisions" "$(<"$work/tool-contract")"
pass contract "the registered tool accepts spec and criteria, and refuses decisions"

reads_the_document() {
  local sentence="${1,,}"
  [[ "$sentence" =~ decisions\.md|decisions-md ]] && return 0
  [[ "$sentence" =~ (view|reading|read|rendering|parse|parsing|list|listing|sections?)\ (of|from)\ (the\ |an\ |its\ |each\ )?(issue\'s\ )?decisions\ document ]] && return 0
  [[ "$sentence" =~ (reads|parses|lists|renders|shows)\ (the\ |an\ |its\ )?(issue\'s\ )?decisions\ document ]] && return 0
  return 1
}

sentences() {
  tr '\n' ' ' <"$1" | sed -E 's/([.!?])[[:space:]]+/\1\n/g'
}

planted=(
  "Each decision is one \`##\` section of decisions.md in document order - a \`###\` section under \`## Replaced\` for a replaced one - with its heading block and markdown."
  "The block must be the heading block of a decision of an issue's decisions.md outside \`## Replaced\`: any other block is 404 TARGET_NOT_FOUND."
  "**Decisions** is a view of the issue's \`decisions.md\`, in order: the open questions its spec asks."
  "**Decisions** is a view of the issue's decisions document, in order."
)
for sentence in "${planted[@]}"; do
  reads_the_document "$sentence" ||
    fail words "the matcher flags a planted sentence of the release before" "it does not flag: $sentence"
  printf 'control: the matcher flags the planted sentence: %s\n' "$sentence"
done
pass words "the matcher flags each of the ${#planted[@]} planted sentences"

readonly api_dir="$root/packages/envoy/internal/dispatch/api"
readonly page_path=docs/site/src/content/docs/dispatch/issues-and-projects.md
for named in \
  '"/api/v1/issues/{key}/decisions" issues/route_api_v1_issues_{key}_decisions+get.go' \
  '"/api/v1/artifacts/{id}/blocks/{block_id}/keep" documents/route_api_v1_artifacts_{id}_blocks_{block_id}_keep+post.go'; do
  route="${named% *}"
  route_file="$api_dir/${named##* }"
  [[ -r "$route_file" ]] || fail words "read the route description of $route" "$route_file cannot be read"
  description="$(sed -nE 's/^[[:space:]]*Description:[[:space:]]*"(.*)",$/\1/p' "$route_file")"
  [[ -n "$description" ]] ||
    fail words "read the route description of $route" "no description read from $route_file"
  printf '%s\n' "$description" >"$work/description"
  while IFS= read -r sentence; do
    ! reads_the_document "$sentence" ||
      fail words "the description of $route calls the view no reading of the decisions document" "$sentence"
  done < <(sentences "$work/description")
  pass words "the description of $route calls the view no reading of the decisions document"
done
[[ -r "$root/$page_path" ]] || fail words "read $page_path" "it cannot be read"
grep -q '\*\*Decisions\*\*' "$root/$page_path" || fail words "read $page_path" "it describes no Decisions tab"
while IFS= read -r sentence; do
  ! reads_the_document "$sentence" ||
    fail words "$page_path calls the view no reading of the decisions document" "$sentence"
done < <(sentences "$root/$page_path")
pass words "$page_path calls the view no reading of the decisions document"

head_sha="$(git -C "$root" rev-parse --verify --quiet HEAD)" ||
  fail config "read the commit this checkout stands on" "git rev-parse HEAD failed in $root"
readonly head_sha
readonly installed_legion=/opt/legion/bin/legion
legion="$work/legion"
go -C "$root/packages/daemon" build -ldflags "-X main.revision=$head_sha" -o "$legion" ./cmd/legion >"$work/build" 2>&1 ||
  fail config "build legion from packages/daemon/cmd/legion" "$(tail -n 20 "$work/build")"
go -C "$root/packages/daemon" build -ldflags "-X github.com/sjawhar/legion/daemon/internal/app.revision=$head_sha" -o "$work/legiond" ./cmd/legiond >"$work/build-daemon" 2>&1 ||
  fail config "build legiond from packages/daemon/cmd/legiond" "$(tail -n 20 "$work/build-daemon")"
printf 'legion build: %s, from %s/packages/daemon/cmd/legion\n' "$legion" "$root"
readonly legion
on_path="$(command -v legion || true)"
for installed in "$installed_legion" "$on_path"; do
  if [[ -n "$installed" && "$legion" -ef "$installed" ]]; then
    fail config "the legion this run executes is not the installed one" "$legion is the same file as $installed"
  fi
done
"$legion" version >"$work/legion-version" 2>&1 ||
  fail config "read the commit $legion reports" "legion version exited non-zero: $(<"$work/legion-version")"
printf 'legion version: %s\n' "$(head -n 1 "$work/legion-version")"
reported="$(sed -nE '1s/^legion [^ ]+ commit ([0-9a-f]{40})$/\1/p' "$work/legion-version")"
[[ "$reported" == "$head_sha" ]] ||
  fail config "the legion this run executes reports the commit this checkout stands on" \
    "it reports '${reported:-no commit}' ($(head -n 1 "$work/legion-version")), and the checkout stands on $head_sha"
pass config "the legion this run executes, $legion, reports commit $reported, the commit this checkout stands on, and is not the installed $installed_legion${on_path:+ nor the $on_path PATH finds}"

mkdir "$work/config" "$work/state"
printf 'operator\n' >"$work/config/operator-token"
chmod 600 "$work/config/operator-token"
printf '#!/bin/sh\nexit 0\n' >"$work/config/omp"
chmod 700 "$work/config/omp"

check_config() {
  cat >"$work/config/$1.yaml" <<YAML
project: GONE
port: 1
postgres_dsn: postgres://legion@127.0.0.1:1/legion
state_dir: $work/state
operator_token_file: ./operator-token
gates:
  design: [$2]
YAML
  config_code=0
  # shellcheck disable=SC2031 # this shell's own PATH: only lib.sh's cli subshell sets another
  (cd "$work/config" && env -i PATH="$work/state/bin:$PATH" HOME="$work" XDG_STATE_HOME="$work/state" \
    LEGION_OMP_PATH="$work/config/omp" "$legion" config check --config "$work/config/$1.yaml") \
    >"$work/$1.out" 2>&1 || config_code=$?
  printf -- '--- legion config check, gates.design: [%s], exited %s:\n%s\n' "$2" "$config_code" "$(<"$work/$1.out")"
}

check_config accepted spec
[[ "$config_code" == 0 ]] ||
  fail config "a legion.yaml gating spec is accepted as written" "exit $config_code: $(<"$work/accepted.out")"
grep -q '^Config OK: ' "$work/accepted.out" ||
  fail config "a legion.yaml gating spec is accepted as written" "no 'Config OK:' line: $(<"$work/accepted.out")"
pass config "accepted as written: $(grep '^Config OK: ' "$work/accepted.out")"

check_config decisions "decisions, criteria, spec"
if [[ "$config_code" == 0 ]]; then
  fail config "a legion.yaml whose gates.design holds decisions is refused" \
    "it was accepted: $(grep '^Config OK: ' "$work/decisions.out" || cat "$work/decisions.out")"
fi
lists_remaining_steps() {
  grep -Eq "^legion config check: (.*; )?gates\\.design\\[0\\] must be 'criteria' or 'spec'\$" "$1"
}
readonly -a planted_refusals=(
  "legion config check: gates.design[0] names the 'decisions' step, which is gone: decisions are nodes of the spec, so gate 'spec' to have a person approve them; gates.design[0] must be 'decisions', 'criteria' or 'spec'"
  "legion config check: gates.design[0] names the 'decisions' step, which is gone: decisions are nodes of the spec, so gate 'spec' to have a person approve them; gates.design[0] must be 'criteria'"
)
for refusal in "${planted_refusals[@]}"; do
  printf '%s\n' "$refusal" >"$work/planted-refusal"
  ! lists_remaining_steps "$work/planted-refusal" ||
    fail config "the refusal's matcher takes no planted refusal whose clause lists decisions or leaves spec out" "it takes: $refusal"
  printf 'control: the refusal'"'"'s matcher takes no planted refusal: %s\n' "$refusal"
done
pass config "the refusal's matcher takes neither of the ${#planted_refusals[@]} planted refusals"
lists_remaining_steps "$work/decisions.out" ||
  fail config "the refusal of gates.design[0] ends in the clause naming the steps it may be, criteria and spec and no other" \
    "$(<"$work/decisions.out")"
pass config "refused, the line ending in the clause that names criteria and spec and no other step: $(<"$work/decisions.out")"

check_config remaining "criteria, spec"
[[ "$config_code" == 0 ]] ||
  fail config "a legion.yaml gating the remaining steps is accepted" "exit $config_code: $(<"$work/remaining.out")"
grep -q '^Config OK: .*design-gate-steps=criteria,spec' "$work/remaining.out" ||
  fail config "a legion.yaml gating the remaining steps is accepted with both" "$(<"$work/remaining.out")"
pass config "the remaining steps are accepted: $(grep '^Config OK: ' "$work/remaining.out")"

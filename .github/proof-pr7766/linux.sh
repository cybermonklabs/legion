#!/usr/bin/env bash
# The `prove` job's cases, one group per matrix entry, each in the job's own checkout of H after
# the lint job's preparation (prepare-lint.sh and the workflow's `uses:` steps):
#
#   linux.sh <group>
#
# Every plant is a scratch commit on H in this checkout, never pushed; each case starts from H
# again. A plant's task runs with MISE_AFFECTED_BASE set to H, the commit under the plant, and the
# step's environment is the lint job's (MISE_TASK_CACHE=off, MISE_TASK_RUN_AUTO_INSTALL=false,
# GIT_NO_LAZY_FETCH=1, DISPATCH_MODULES_MODE from the mode step). Each plant has a second case: the
# same plant under `mise run --continue-on-error` with that one task taken out of its own group
# (ci:lint or ci:lint-go), which must pass, so the refusal is that task's and CI runs the list.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"

group=${1:?the group to run}
H=${PROOF_H:?} M=${PROOF_M:?}
proof_init "linux-$group"
[ "$(git rev-parse HEAD)" = "$H" ] || { echo "::error::the checkout is not H"; exit 1; }
export MISE_TASK_CACHE=off MISE_TASK_RUN_AUTO_INSTALL=false GIT_NO_LAZY_FETCH=1
: "${DISPATCH_MODULES_MODE:?the output of the mode step}"
record H "$H"
record M "$M"
record "mise --version" "$(mise --version)"
record DISPATCH_MODULES_MODE "$DISPATCH_MODULES_MODE"

back_to_h() {
  git reset -q --hard "$H"
  git clean -fdq
}

commit_all() {
  git add -A
  gcommit -m "pr7766 proof: $1"
}

shell_class_count() {
  git ls-files -z -- ':(attr:quality-class=shell)' | tr -cd '\0' | wc -c | tr -d ' '
}

# The tool's own words in a group's log, including the boundary's pinned release when selected.
expect_tools_spoke() {
  local ci_group=${1:-check:fast} p='^(\[check:golangci-boundaries\] )?'
  if [ "$ci_group" != ci:lint-go ]; then
    expect_regex '^\[check:census\] [0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
    expect_regex '^\[check:tool-pins\] [0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
    expect_regex '^\[check:shellcheck\] check-shellcheck: ShellCheck read [0-9]+ file\(s\), and the highest status it exited with is 0$'
    expect_regex '^\[check:biome\] Checked [0-9]+ files? in '
    expect_line '[check:biome] check-biome-tree: Biome skipped no file for its size'
    expect_task_ran check:gofmt
    expect_task_ran check:actionlint
    expect_regex '^\[check:guide-line-breaks\] +0 fail$'
  fi
  if [ "$ci_group" != ci:lint ]; then
    expect_regex "${p}golangci-lint: .*, version v?2\.15\.0$"
    expect_regex "${p}0 issues\.$"
  fi
}

expect_all_passed() { # expect_all_passed <report> [<task left out>] [<group>]
  local task members
  members=$(tasks_for_group "${3:-check:fast}")
  for task in $CHECK_TASKS; do
    case " $members " in
      *" $task "*)
        if [ "$task" = "${2:-}" ]; then
          expect_report_absent "$1" "$task"
        else
          expect_report "$1" "$task" passed 0
        fi ;;
      *) expect_report_absent "$1" "$task" ;;
    esac
  done
}

# Read each graph separately: their union alone would miss a task in the wrong CI group.
observe_graphs() {
  local ci_group members saved t
  observe -- bash -c '
    for g in check:fast ci:lint ci:lint-go; do
      mise tasks deps "$g" >"$1/${g//:/_}.deps" || exit
      echo "== $g"
      cat "$1/${g//:/_}.deps"
    done' sh "$CASE_DIR"
  expect_exit 0
  saved=$CASE_LOG
  for ci_group in check:fast ci:lint ci:lint-go; do
    members=$(tasks_for_group "$ci_group")
    CASE_LOG=$CASE_DIR/${ci_group//:/_}.deps
    for t in $members; do expect_regex "── $t\$"; done
    expect_true "$ci_group holds exactly $(wc -w <<<"$members") check tasks and no install task" \
      test "$(grep -c '── ' "$CASE_LOG")" = "$(wc -w <<<"$members" | tr -d ' ')"
  done
  CASE_LOG=$saved
}

# nolist <case id> <check> <task>: the same plant passes its group with the task removed.
nolist() {
  local id=$1 check=$2 task=$3 ci_group
  ci_group=$(ci_group_for_task "$task")
  take_task_from_ci_group "$task"
  case_begin "$id" "$check" "the same plant passes $ci_group with $task taken out of its depends"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error --report-file "$CASE_DIR/nolist.json" "$ci_group"
  expect_exit 0
  expect_all_passed "$CASE_DIR/nolist.json" "$task" "$ci_group"
  expect_absent "^\[$task\] "
  case_end
  git checkout -q -- mise.toml
}

# ---------------------------------------------------------------------------------------------
group_list_a() {
  local want info t a b

  case_begin tasks-ls c-list "mise tasks ls lists the eight check tasks, check:fast, ci:lint and ci:lint-go"
  observe -- bash -c 'mise tasks ls --json >"$1"; status=$?; cat "$1"; exit "$status"' sh "$CASE_DIR/tasks.json"
  expect_exit 0
  want=$(printf '%s\n' $CHECK_TASKS check:fast ci:lint ci:lint-go | jq -R . | jq -cs 'sort')
  expect_true "the check and ci tasks are exactly $want" \
    jq -e --argjson want "$want" '[.[].name | select(startswith("check:") or startswith("ci:"))] | sort == $want' "$CASE_DIR/tasks.json"
  case_end

  case_begin tasks-info c-list "each task's depends, sources, outputs and skip_if"
  info=$CASE_DIR/info
  mkdir "$info"
  # The task name stays in the JSON and printed mapping; ':' is not an artifact-safe filename.
  observe -- bash -c '
    dir=$1; shift
    for t in "$@"; do
      file=$dir/${t//:/_}.json
      mise tasks info "$t" --json >"$file" || exit 1
      echo "$t -> ${file##*/}: $(jq -c "{depends, sources, outputs, skip_if}" "$file")"
    done' sh "$info" $CHECK_TASKS check:fast ci:lint ci:lint-go
  expect_exit 0
  for t in check:fast ci:lint ci:lint-go; do
    want=$(tasks_for_group "$t" | tr ' ' '\n' | jq -R . | jq -cs 'sort')
    expect_true "$t depends on exactly $want" jq -e --argjson want "$want" '(.depends | sort) == $want' "$info/${t//:/_}.json"
  done
  for t in $CHECK_TASKS; do
    case $t in
      check:gofmt | check:golangci-boundaries | check:actionlint)
        expect_true "$t has sources and outputs = []" jq -e '(.sources | length) > 0 and .outputs == []' "$info/${t//:/_}.json" ;;
      *)
        expect_true "$t has no sources" jq -e '(.sources | length) == 0' "$info/${t//:/_}.json" ;;
    esac
    expect_true "$t has no skip_if" jq -e '.skip_if == null' "$info/${t//:/_}.json"
  done
  # The JSON form prints `outputs: []` for a task that declares none too, so the file is read for it.
  expect_true "mise.toml declares outputs = [] on exactly the three tasks with sources, and no settings" \
    python3 -c '
import sys, tomllib
doc = tomllib.load(open("mise.toml", "rb"))
assert set(doc) == {"tools", "tasks"}, sorted(doc)
tasks = doc["tasks"]
with_sources = sorted(n for n, t in tasks.items() if "sources" in t)
with_outputs = sorted(n for n, t in tasks.items() if t.get("outputs") == [] and "outputs" in t)
assert with_sources == with_outputs == ["check:actionlint", "check:gofmt", "check:golangci-boundaries"], (with_sources, with_outputs)
assert not any("skip_if" in t or "skip" in t for t in tasks.values())
'
  case_end

  case_begin tasks-deps c-list "check:fast has eight tasks, ci:lint seven, and ci:lint-go only the boundary"
  observe_graphs
  case_end

  case_begin workflow-grep c-list "no workflow or action runs a task's tool command outside mise run"
  observe -- git grep -n -E 'shellcheck --norc|golangci-lint run|check-biome-tree\.sh|semantic-line-breaks\.guides\.test\.ts|attr:!quality-class|rhysd/actionlint|b1934ee5' -- .github/workflows .github/actions
  expect_exit 1
  case_end
  case_begin gofmt-grep c-list "gofmt -l stands only in the two envoy steps the spec keeps"
  observe -- git grep -n 'gofmt -l' -- .github/workflows
  expect_exit 0
  expect_true "every line is in ci-job-envoy-go-build.yaml or ci-job-envoy-infra-go.yaml" \
    bash -c '! grep -v -E "^\.github/workflows/ci-job-envoy-(go-build|infra-go)\.yaml:" "$1"' sh "$CASE_LOG"
  case_end
  case_begin actionlint-word c-list "every workflow line that names actionlint is a comment or mise's task, not the tool run by hand"
  observe -- git grep -n -w actionlint -- .github/workflows .github/actions
  expect_exit 0
  # A run of the tool is `actionlint` followed by an argument or the line's end; install-mise's
  # `actionlint | conftest)` is a case label of the binary's name, which runs nothing.
  expect_absent '^[^:]+:[0-9]+:[[:space:]]*(-[[:space:]]+)?(run:[[:space:]]*\|?[[:space:]]*)?(sudo[[:space:]]+)?(\./)?actionlint([[:space:]]+[^|[:space:]]|[[:space:]]*$)'
  expect_absent 'docker run.*actionlint'
  expect_absent '^[^:]+:[0-9]+:[[:space:]]*[A-Z_]+=[^[:space:]]*[[:space:]]+actionlint([[:space:]]+[^|[:space:]]|[[:space:]]*$)'
  case_end

  # run1, run2 and run3 of c-list: A plants SC1087 in a.sh, B edits b.sh with no fault.
  back_to_h
  printf '#!/usr/bin/env bash\necho $planted[1]\n' >a.sh
  printf '#!/usr/bin/env bash\necho b\n' >b.sh
  [ "$(git check-attr quality-class a.sh | sed 's/.*: //')" = shell ]
  commit_all "A: a.sh with echo \$planted[1]"
  a=$(git rev-parse HEAD)
  printf 'echo b2\n' >>b.sh
  commit_all "B: b.sh edited, no fault"
  b=$(git rev-parse HEAD)
  record "c-list A" "$a"
  record "c-list B" "$b"
  for run in run1 run2; do
    case_begin "c-list-$run" c-list "check:fast with MISE_AFFECTED_BASE=A runs every task and reads b.sh alone ($run)"
    observe -- env MISE_AFFECTED_BASE="$a" mise run --continue-on-error --report-file "$CASE_DIR/$run.json" check:fast
    expect_exit 0
    expect_all_passed "$CASE_DIR/$run.json"
    expect_tools_spoke
    expect_line "[check:shellcheck] check-shellcheck: ShellCheck reads 1 file(s): the shell-class files that the change from $a adds or edits"
    expect_absent 'sources up-to-date, skipping'
    case_end
  done
  case_begin c-list-run3 c-list "check:fast with MISE_AFFECTED_BASE=A's parent reads a.sh and fails ShellCheck, the tree unchanged"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error --report-file "$CASE_DIR/run3.json" check:fast
  expect_exit 1
  expect_report "$CASE_DIR/run3.json" check:shellcheck failed 1
  expect_regex '^\[check:shellcheck\] a\.sh:2:[0-9]+: error: .*\[SC1087\]$'
  expect_line "[check:shellcheck] check-shellcheck: ShellCheck reads 2 file(s): the shell-class files that the change from $H adds or edits"
  expect_line 'ERROR 1 task(s) failed:'
  expect_line '[check:shellcheck] exited with status 1'
  for t in $CHECK_TASKS; do [ "$t" = check:shellcheck ] || expect_report "$CASE_DIR/run3.json" "$t" passed 0; done
  case_end

  # --affected on a change of one workflow file.
  back_to_h
  printf '# pr7766 proof: a comment, the one change\n' >>.github/workflows/workflow-files.yaml
  commit_all "one workflow file"
  case_begin c-list-affected c-list "--affected selects check:actionlint and the tasks with no sources, not gofmt or the boundary"
  # mise's ci_head (src/task/workspace/git.rs) uses GITHUB_SHA under GITHUB_ACTIONS. This is
  # contributor selection on the scratch commit, not selection on the Actions merge commit.
  observe -- env -u GITHUB_ACTIONS mise run --affected --affected-base HEAD~1 --affected-explain --dry-run \
    check:census ::: check:tool-pins ::: check:shellcheck ::: check:biome ::: check:gofmt ::: check:golangci-boundaries ::: check:actionlint ::: check:guide-line-breaks
  expect_exit 0
  awk '/^Affected tasks/ {s = "a"; next} /^Unaffected tasks:/ {s = "u"; next} s && /^  [a-z]/ {sub(/^  /, ""); print s, $1}' "$CASE_LOG" | sort >"$CASE_DIR/selection"
  printf '%s\n' 'a check:actionlint' 'a check:biome' 'a check:census' 'a check:guide-line-breaks' 'a check:shellcheck' 'a check:tool-pins' \
    'u check:gofmt' 'u check:golangci-boundaries' | sort >"$CASE_DIR/selection.want"
  expect_true "affected: actionlint and the five tasks with no sources; unaffected: gofmt and golangci-boundaries" \
    diff "$CASE_DIR/selection.want" "$CASE_DIR/selection"
  expect_line 'changed source: .github/workflows/workflow-files.yaml'
  case_end

  # The reused-verdict control: with mise's task cache on (its default), check:gofmt runs twice
  # as written, and a copy without its `outputs = []` is skipped on the second run.
  back_to_h
  case_begin outputs-as-written c-list "check:gofmt as mise.toml writes it runs on both of two runs with the task cache on"
  observe --log first -- env -u MISE_TASK_CACHE mise run --report-file "$CASE_DIR/first.json" check:gofmt
  observe --log second -- env -u MISE_TASK_CACHE mise run --report-file "$CASE_DIR/second.json" check:gofmt
  expect_exit 0
  expect_report "$CASE_DIR/first.json" check:gofmt passed 0
  expect_report "$CASE_DIR/second.json" check:gofmt passed 0
  case_end
  awk '/^\[tasks\."check:gofmt"\]/ {g = 1} /^\[/ && !/check:gofmt/ {g = 0} g && $0 == "outputs = []" {n++; next} {print} END {if (n != 1) exit 3}' \
    mise.toml >mise.toml.pr7766
  mv mise.toml.pr7766 mise.toml
  # A source changes first, so the copy's first run cannot read a state the runs above left.
  printf '// pr7766 proof: a source of check:gofmt changed\n' >>go.work
  case_begin outputs-taken-off c-list "a mise.toml whose check:gofmt keeps sources and loses outputs = [] skips it on the second run"
  observe --log first -- env -u MISE_TASK_CACHE mise run --report-file "$CASE_DIR/first.json" check:gofmt
  observe --log second -- env -u MISE_TASK_CACHE mise run --report-file "$CASE_DIR/second.json" check:gofmt
  expect_exit 0
  expect_report "$CASE_DIR/first.json" check:gofmt passed 0
  expect_report "$CASE_DIR/second.json" check:gofmt skipped
  expect_line 'sources up-to-date, skipping'
  case_end
  # MISE_TASK_CACHE controls cached task output, not the sources check. A source-bearing task
  # without outputs is still skipped with the cache off; outputs = [] is what forces each run.
  case_begin outputs-taken-off-cache-off c-list "without outputs = [], sources still skip check:gofmt with MISE_TASK_CACHE=off"
  observe -- env MISE_TASK_CACHE=off mise run --report-file "$CASE_DIR/third.json" check:gofmt
  expect_exit 0
  expect_report "$CASE_DIR/third.json" check:gofmt skipped
  expect_line 'sources up-to-date, skipping'
  case_end
  back_to_h
}

group_list_b() {
  local n t
  n=$(shell_class_count)
  case_begin fast-base-unset t-tasks "check:fast passes at H with MISE_AFFECTED_BASE unset, reading the whole shell class"
  observe -- env -u MISE_AFFECTED_BASE mise run --report-file "$CASE_DIR/fast.json" check:fast
  expect_exit 0
  expect_all_passed "$CASE_DIR/fast.json"
  expect_tools_spoke
  expect_line "[check:shellcheck] check-shellcheck: ShellCheck reads $n file(s): the whole shell class, since MISE_AFFECTED_BASE names no base"
  case_end
  case_begin fast-base-empty t-tasks "check:fast passes at H with MISE_AFFECTED_BASE empty, as the lint job sets it on a dispatch"
  observe -- env MISE_AFFECTED_BASE= mise run --report-file "$CASE_DIR/fast.json" check:fast
  expect_exit 0
  expect_all_passed "$CASE_DIR/fast.json"
  expect_tools_spoke
  expect_line "[check:shellcheck] check-shellcheck: ShellCheck reads $n file(s): the whole shell class, since MISE_AFFECTED_BASE names no base"
  case_end

  plant_gofmt
  plant_guides
  case_begin continue-on-error t-tasks "two plants of two tasks: ci:lint runs its seven tasks and names both failed tasks"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error --report-file "$CASE_DIR/coe.json" ci:lint
  expect_exit 1
  expect_line 'ERROR 2 task(s) failed:'
  expect_line '[check:gofmt] exited with status 1'
  expect_line '[check:guide-line-breaks] exited with status 1'
  expect_report "$CASE_DIR/coe.json" check:gofmt failed 1
  expect_report "$CASE_DIR/coe.json" check:guide-line-breaks failed 1
  expect_report_absent "$CASE_DIR/coe.json" check:golangci-boundaries
  for t in check:census check:tool-pins check:shellcheck check:biome check:actionlint; do
    expect_report "$CASE_DIR/coe.json" "$t" passed 0
  done
  case_end
  back_to_h
}

# ---------------------------------------------------------------------------------------------
# The plants of the single-file tasks, each a commit on H; each prints what a case expects.
GOFMT_FILE=""
plant_gofmt() {
  local line
  GOFMT_FILE=$(git ls-files 'tools/bazelci/*.go' | grep -v '_test\.go$' | head -n 1)
  line=$(grep -n -m 1 "$(printf '^\t[a-zA-Z]')" "$GOFMT_FILE" | cut -d: -f1)
  [ -n "$line" ]
  awk -v n="$line" 'NR == n {sub(/^\t/, "    ")} {print}' "$GOFMT_FILE" >"$GOFMT_FILE.pr7766"
  mv "$GOFMT_FILE.pr7766" "$GOFMT_FILE"
  commit_all "gofmt: one statement of $GOFMT_FILE indented with spaces"
  record "gofmt plant" "$GOFMT_FILE:$line"
}

GUIDE_LINE=""
plant_guides() { # plant_guides [<guide>]
  local guide=${1:-docs/testing.md}
  GUIDE_LINE=$(awk '/^```/ {f = !f; next} !f && /^[A-Z][^|]*[a-z)]\.$/ && !/^[-*#>]/ {print NR; exit}' "$guide")
  [ -n "$GUIDE_LINE" ]
  awk -v n="$GUIDE_LINE" 'NR == n {$0 = $0 " The proof plants this second sentence."} {print}' "$guide" >"$guide.pr7766"
  mv "$guide.pr7766" "$guide"
  commit_all "guides: two sentences on line $GUIDE_LINE of $guide"
  record "guides plant" "$guide:$GUIDE_LINE"
}

group_gal() {
  local n
  back_to_h
  plant_gofmt
  case_begin gofmt-plant c-gofmt "a statement indented with spaces fails check:gofmt, naming the file"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_line 'gofmt -l lists files that are not gofmt-formatted; run gofmt -w on them:'
  expect_regex "^(\[check:gofmt\] )?$GOFMT_FILE\$"
  expect_line '[check:gofmt] exited with status 1'
  case_end
  nolist gofmt-nolist c-gofmt check:gofmt
  back_to_h

  mkdir -p .github/workflows
  cat >.github/workflows/planted-actionlint.yaml <<'YAML'
name: planted actionlint
on:
  workflow_dispatch:
jobs:
  planted:
    runs-on: ubuntu-24.04
    needs: planted-missing-job
    steps:
      - run: planted_unused=1
YAML
  commit_all "actionlint: a standalone workflow with a missing needs and SC2034"
  case_begin actionlint-plant c-actionlint "the standalone workflow fails check:actionlint on its needs and, through ShellCheck, on SC2034"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_regex '^(\[check:actionlint\] )?\.github/workflows/planted-actionlint\.yaml:[0-9]+:[0-9]+: .*"planted-missing-job".*\[job-needs\]$'
  expect_regex '^(\[check:actionlint\] )?\.github/workflows/planted-actionlint\.yaml:[0-9]+:[0-9]+: shellcheck reported issue in this script: SC2034:warning:.*\[shellcheck\]$'
  expect_line '[check:actionlint] exited with status 1'
  case_end
  nolist actionlint-nolist c-actionlint check:actionlint
  back_to_h

  # No Docker: a stand-in docker first on PATH records any call, DOCKER_HOST names no socket, and
  # the runner's own containers are counted before and after.
  mkdir -p "$RUNNER_TEMP/no-docker"
  printf '#!/bin/sh\necho "docker $*" >> %s/no-docker/calls\nexit 1\n' "$RUNNER_TEMP" >"$RUNNER_TEMP/no-docker/docker"
  chmod +x "$RUNNER_TEMP/no-docker/docker"
  : >"$RUNNER_TEMP/no-docker/calls"
  n=$(/usr/bin/docker ps -aq | wc -l | tr -d ' ')
  case_begin actionlint-no-docker c-actionlint "check:actionlint passes at H with no Docker and starts no container"
  observe -- env PATH="$RUNNER_TEMP/no-docker:$PATH" DOCKER_HOST=unix:///nonexistent/docker.sock mise run check:actionlint
  expect_exit 0
  expect_task_ran check:actionlint
  expect_true "no docker call was made" test ! -s "$RUNNER_TEMP/no-docker/calls"
  expect_true "the runner holds as many containers as before ($n)" test "$(/usr/bin/docker ps -aq | wc -l | tr -d ' ')" = "$n"
  case_end

  plant_guides
  case_begin guides-plant c-guides "two sentences on one line of docs/testing.md fail check:guide-line-breaks, naming the file and line"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_regex "docs/testing\.md:$GUIDE_LINE: R[0-9]+: "
  expect_line '(fail) the repository guides keep the layout'
  expect_line '[check:guide-line-breaks] exited with status 1'
  case_end
  nolist guides-nolist c-guides check:guide-line-breaks
  back_to_h
}

group_biome() {
  local fixture=packages/contracts/package.json
  back_to_h
  [ "$(sed -n 2p "$fixture" | cut -c1-3)" = '  "' ]
  awk 'NR == 2 {sub(/^  /, "   ")} {print}' "$fixture" >"$fixture.pr7766"
  mv "$fixture.pr7766" "$fixture"
  commit_all "biome: a tracked JSON file with one line indented by three spaces"
  case_begin biome-format c-biome "a JSON line indented by three spaces fails check:biome with Biome's format error"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_regex "^(\[check:biome\] )?${fixture//./\\.} format "
  expect_line '[check:biome] exited with status 1'
  expect_line 'Formatter would have printed the following content'
  case_end
  nolist biome-format-nolist c-biome check:biome
  back_to_h

  python3 -c '
import json, sys
body = json.dumps({"planted": "x" * 2199980})
body = body[:-2] + "x" * (2200000 - len(body)) + body[-2:]
assert len(body) == 2200000
open("packages/dispatch/planted-large.json", "w").write(body)
'
  [ "$(wc -c <packages/dispatch/planted-large.json | tr -d ' ')" = 2200000 ]
  commit_all "biome: packages/dispatch/planted-large.json of 2,200,000 bytes"
  case_begin biome-large c-biome "a file over files.maxSize fails check:biome as a file Biome skipped for its size, named"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_regex '^(\[check:biome\] )?::error file=packages/dispatch/planted-large\.json::packages/dispatch/planted-large\.json: Biome reads none of this file and still exits 0\. The size of the file is .*exceeds the configured maximum'
  expect_line '[check:biome] exited with status 1'
  expect_line 'check-biome-tree: Biome skipped 1 file(s) for their size'
  case_end
  nolist biome-large-nolist c-biome check:biome
  back_to_h
}

# ---------------------------------------------------------------------------------------------
group_sweep() {
  local n real wrap file line start end
  back_to_h
  printf '# pr7766 proof: an edit of .gitattributes\n' >>.gitattributes
  commit_all ".gitattributes edited"
  n=$(shell_class_count)
  case_begin sweep-gitattributes t-tasks "a change to .gitattributes makes check:shellcheck read every shell-class file"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 0
  expect_line "check-shellcheck: ShellCheck reads $n file(s): the whole shell class, since the change from $H edits .gitattributes"
  expect_line "check-shellcheck: ShellCheck read $n file(s), and the highest status it exited with is 0"
  case_end
  back_to_h

  n=$(shell_class_count)
  case_begin whole-class-task c-shellcheck "check:shellcheck over the whole class with no base passes at H, timed"
  start=$(date +%s)
  observe -- env -u MISE_AFFECTED_BASE mise run check:shellcheck
  end=$(date +%s)
  record "check:shellcheck whole class seconds ($(getconf _NPROCESSORS_ONLN) CPUs)" "$((end - start))"
  expect_exit 0
  expect_line "check-shellcheck: ShellCheck reads $n file(s): the whole shell class, since MISE_AFFECTED_BASE names no base"
  expect_line "check-shellcheck: ShellCheck read $n file(s), and the highest status it exited with is 0"
  case_end

  # The peak memory of each ShellCheck process: the task's script, run with a stand-in first on
  # PATH that runs the pinned ShellCheck as its one child and records that child's peak RSS.
  real=$(mise which shellcheck)
  wrap=$RUNNER_TEMP/shellcheck-measure
  mkdir -p "$wrap"
  : >"$wrap/peaks.tsv"
  cat >"$wrap/shellcheck" <<SH
#!/bin/sh
exec python3 "$here/measure-child.py" "$wrap/peaks.tsv" "$real" "\$@"
SH
  chmod +x "$wrap/shellcheck"
  case_begin whole-class-memory c-shellcheck "every ShellCheck process of the whole class ends with no kill; each one's peak memory is kept"
  start=$(date +%s)
  observe -- env -u MISE_AFFECTED_BASE PATH="$wrap:$(dirname "$real"):$PATH" bash .github/scripts/check-shellcheck.sh
  end=$(date +%s)
  cp "$wrap/peaks.tsv" "$CASE_DIR/peaks.tsv"
  record "whole class wall seconds with the measuring stand-in" "$((end - start))"
  record "largest peaks (KiB, seconds, status, file)" "$(sort -t "$(printf '\t')" -k1,1nr "$wrap/peaks.tsv" | head -n 5 | tr '\t\n' ' ;')"
  expect_exit 0
  expect_true "one measured process for each of the $n files" test "$(wc -l <"$wrap/peaks.tsv" | tr -d ' ')" = "$n"
  expect_true "every process exited 0, none by a signal" bash -c '! awk -F "\t" "\$3 != 0" "$1" | grep -q .' sh "$wrap/peaks.tsv"
  case_end

  printf '* quality-class=text\n' >>.gitattributes
  commit_all "every path text"
  case_begin empty-class t-tasks "a .gitattributes whose last line makes every path text fails as an empty shell class"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 2
  expect_line 'check-shellcheck: UNKNOWN: the shell class lists no tracked file, so ShellCheck would read nothing'
  expect_line '[check:shellcheck] exited with status 2'
  case_end
  back_to_h

  case_begin missing-base t-tasks "a base the clone lacks fails check:shellcheck naming it"
  observe -- env MISE_AFFECTED_BASE=0123456789abcdef0123456789abcdef01234567 mise run check:shellcheck
  expect_exit 2
  expect_line 'check-shellcheck: the base 0123456789abcdef0123456789abcdef01234567 (MISE_AFFECTED_BASE) is not a commit in this clone, and this task fetches nothing'
  case_end

  file=.github/scripts/fetch-depth-if-shallow.sh
  [ "$(git check-attr quality-class "$file" | sed 's/.*: //')" = shell ]
  printf 'echo $planted[1]\n' >>"$file"
  line=$(wc -l <"$file" | tr -d ' ')
  printf 'echo $planted[1]\n' >planted-shell.txt
  [ "$(git check-attr quality-class planted-shell.txt | sed 's/.*: //')" = text ]
  commit_all "SC1087 in a tracked shell file and in a text file"
  case_begin sc1087-plant c-shellcheck "SC1087 in a tracked shell file fails check:shellcheck naming the file and line; the text file is not read"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_regex "^(\[check:shellcheck\] )?${file//./\\.}:$line:[0-9]+: error: .*\\[SC1087\\]\$"
  expect_line "check-shellcheck: ShellCheck reads 1 file(s): the shell-class files that the change from $H adds or edits"
  expect_line '[check:shellcheck] exited with status 1'
  expect_absent 'planted-shell\.txt'
  case_end
  nolist sc1087-nolist c-shellcheck check:shellcheck
  back_to_h

  case_begin harness-at-h c-shellcheck "check-shellcheck.test.sh passes at H"
  observe -- bash .github/scripts/check-shellcheck.test.sh
  expect_exit 0
  expect_line 'PASS: check-shellcheck.sh'
  case_end
  copy=$RUNNER_TEMP/shellcheck-copy
  mkdir -p "$copy/.github/scripts"
  cp .github/scripts/check-shellcheck.test.sh .github/scripts/test-lib.sh "$copy/.github/scripts/"
  python3 - .github/scripts/check-shellcheck.sh "$copy/.github/scripts/check-shellcheck.sh" <<'PY'
import sys
text = open(sys.argv[1]).read()
old = 'echo "$?" > "$STATUS_DIR/$1"'
new = 's=$?; if [ "$s" -eq 1 ]; then s=0; fi; echo "$s" > "$STATUS_DIR/$1"'
assert text.count(old) == 1, text.count(old)
open(sys.argv[2], "w").write(text.replace(old, new))
PY
  chmod +x "$copy/.github/scripts/"*.sh
  case_begin harness-copy-ignores-1 c-shellcheck "a copy of check-shellcheck.sh that ignores ShellCheck's status 1 fails its harness"
  observe -- bash "$copy/.github/scripts/check-shellcheck.test.sh"
  expect_exit 1
  expect_line '  FAIL: exits 1'
  expect_line '  FAIL: prints the count and the status'
  expect_regex '^Results: [0-9]+ passed, 2 failed$'
  case_end
}

# ---------------------------------------------------------------------------------------------
# The census plants of c-census, each alone on H; `census_case` runs check:census with the base at H.
census_case() { # census_case <id> <what>
  case_begin "$1" c-census "$2"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_line '[check:census] exited with status 1'
}

add_attr_line() { # add_attr_line <line>; prints its line number
  printf '%s\n' "$1" >>.gitattributes
  wc -l <.gitattributes | tr -d ' '
}

group_census_a() {
  local n
  back_to_h
  printf 'planted\n' >planted.qrk
  commit_all "census 1: planted.qrk, whose extension no line names"
  census_case census-1 "planted.qrk fails check:census as a path with no class"
  expect_line '"planted.qrk": effective quality-class is "unspecified"; set a class value in the root .gitattributes'
  case_end
  nolist census-1-nolist c-census check:census
  back_to_h

  n=$(add_attr_line 'planted-unset.txt -quality-class')
  printf 'planted\n' >planted-unset.txt
  commit_all "census 2: planted-unset.txt -quality-class"
  census_case census-2 "a -quality-class line fails check:census by its line and its path"
  expect_line ".gitattributes line $n: \"-quality-class\" leaves quality-class with no value"
  expect_line '"planted-unset.txt": effective quality-class is "unset"; set a class value in the root .gitattributes'
  case_end
  nolist census-2-nolist c-census check:census
  back_to_h

  printf '# pr7766 proof: a nested attributes file\n' >docs/.gitattributes
  commit_all "census 3: a tracked docs/.gitattributes"
  census_case census-3 "a tracked docs/.gitattributes fails check:census"
  expect_line '"docs/.gitattributes": tracked .gitattributes outside the root; move its rules into the root .gitattributes'
  case_end
  nolist census-3-nolist c-census check:census
  back_to_h
}

group_census_b() {
  local n jq_line
  back_to_h
  n=$(add_attr_line 'planted-bare.txt quality-class')
  add_attr_line 'planted-bare.txt quality-class=text' >/dev/null
  printf 'planted\n' >planted-bare.txt
  commit_all "census 4: a bare quality-class before a valued one"
  census_case census-4 "a bare quality-class token fails check:census by its line although a later line gives the value"
  expect_line ".gitattributes line $n: \"quality-class\" leaves quality-class with no value"
  expect_absent '"planted-bare\.txt": effective'
  case_end
  nolist census-4-nolist c-census check:census
  back_to_h

  n=$(add_attr_line 'planted.unknown quality-class=planted-unknown')
  add_attr_line 'planted.unknown quality-class=text' >/dev/null
  printf 'planted\n' >planted.unknown
  commit_all "census 5: planted-unknown declared, overridden by text"
  census_case census-5 "a declared value the base's list lacks fails check:census, though no path keeps it"
  expect_line ".gitattributes line $n: declared quality-class=planted-unknown is absent from .gitattributes at \"$H\""
  expect_absent '"planted\.unknown": effective'
  case_end
  nolist census-5-nolist c-census check:census
  back_to_h

  jq_line=$(grep -c 'quality-class=jq' .gitattributes || true)
  [ "$jq_line" -ge 1 ]
  grep -v 'quality-class=jq' .gitattributes >.gitattributes.pr7766
  mv .gitattributes.pr7766 .gitattributes
  commit_all "census 6: every quality-class=jq line removed"
  census_case census-6 "with every jq line removed, check:census names jq as a listed value no line declares"
  expect_line ".gitattributes at \"$H\" declares quality-class=jq, which no line of the root .gitattributes declares"
  case_end
  nolist census-6-nolist c-census check:census
  back_to_h
}

group_census_c() {
  local x y jq_line part blob copy
  back_to_h
  case_begin census-base-h c-census "with no plant check:census passes at H against H"
  observe -- env MISE_AFFECTED_BASE="$H" mise run check:census
  expect_exit 0
  expect_regex '^[0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
  case_end
  case_begin census-base-unset c-census "with MISE_AFFECTED_BASE unset check:census reads HEAD and passes"
  observe -- env -u MISE_AFFECTED_BASE mise run check:census
  expect_exit 0
  case_end
  case_begin census-base-empty c-census "with MISE_AFFECTED_BASE empty check:census reads HEAD and passes"
  observe -- env MISE_AFFECTED_BASE= mise run check:census
  expect_exit 0
  case_end

  add_attr_line 'planted-extra.zzz quality-class=planted-extra' >/dev/null
  commit_all "a base that declares one value more"
  x=$(git rev-parse HEAD)
  back_to_h
  case_begin census-base-more c-census "a base that declares one value more fails, naming that listed value"
  observe -- env MISE_AFFECTED_BASE="$x" mise run check:census
  expect_exit 1
  expect_line ".gitattributes at \"$x\" declares quality-class=planted-extra, which no line of the root .gitattributes declares"
  case_end

  jq_line=$(grep -n -m 1 'quality-class=jq' .gitattributes | cut -d: -f1)
  grep -v 'quality-class=jq' .gitattributes >.gitattributes.pr7766
  mv .gitattributes.pr7766 .gitattributes
  commit_all "a base that declares one value fewer"
  y=$(git rev-parse HEAD)
  back_to_h
  case_begin census-base-fewer c-census "a base that declares one value fewer fails, naming the declared value and its line"
  observe -- env MISE_AFFECTED_BASE="$y" mise run check:census
  expect_exit 1
  expect_line ".gitattributes line $jq_line: declared quality-class=jq is absent from .gitattributes at \"$y\""
  case_end

  case_begin census-bad-base c-census "a base name that does not exist stops check:census, naming git show"
  observe -- env MISE_AFFECTED_BASE=no-such-base-pr7766 mise run check:census
  expect_exit 2
  expect_line 'check:census: preparation error: git show no-such-base-pr7766:.gitattributes failed'
  case_end

  mkdir -p "$RUNNER_TEMP/failing-check-attr"
  printf '#!/bin/sh\nif [ "$1" = check-attr ]; then echo "fatal: the pr7766 stand-in fails git check-attr" >&2; exit 128; fi\nexec %s "$@"\n' \
    "$(command -v git)" >"$RUNNER_TEMP/failing-check-attr/git"
  chmod +x "$RUNNER_TEMP/failing-check-attr/git"
  case_begin census-failing-check-attr c-census "a git whose check-attr fails stops check:census, naming the command"
  observe -- env PATH="$RUNNER_TEMP/failing-check-attr:$PATH" MISE_AFFECTED_BASE="$H" mise run check:census
  expect_exit 2
  expect_line 'fatal: the pr7766 stand-in fails git check-attr'
  expect_line 'check:census: preparation error: git check-attr -z --stdin quality-class failed for the tracked path list'
  case_end

  # A partial clone of H in the lint job's shape whose base blob was never read in.
  part=$RUNNER_TEMP/census-partial
  partial_clone "$part"
  blob=$(git -C "$part" rev-parse "$M:.gitattributes")
  case_begin census-missing-blob c-census "a partial clone whose base blob is missing fails check:census as a missing preparation and fetches nothing"
  observe --cwd "$part" -- env GIT_TRACE=1 MISE_AFFECTED_BASE="$M" mise run check:census
  expect_exit 2
  expect_line "check:census: preparation error: git show $M:.gitattributes failed"
  expect_regex "fatal: .*($M:\\.gitattributes|$blob)"
  expect_absent 'trace: (run_command|exec|built-in): .*(fetch|remote-https|upload-pack|index-pack)'
  expect_true "the blob is still not in the clone" bash -c '! GIT_NO_LAZY_FETCH=1 git -C "$1" cat-file -e "$2"' sh "$part" "$blob"
  case_end

  case_begin census-harness-at-h c-census "census-input.test.sh passes at H on real Git"
  observe -- bash .github/scripts/census-input.test.sh
  expect_exit 0
  expect_line 'PASS: census-input.sh'
  case_end
  census_copy narrowed 'if ! git ls-files -z > "$work/paths"; then' 'if ! git ls-files -z | tail -z -n +2 > "$work/paths"; then'
  case_begin census-harness-narrowed c-census "a collector that leaves one path out of paths and attrs fails its harness"
  observe -- bash "$RUNNER_TEMP/census-narrowed/.github/scripts/census-input.test.sh"
  expect_exit 1
  expect_line '  FAIL: lists every tracked path, a space, a newline and glob characters among them'
  expect_line "  FAIL: gives each tracked path once, with quality-class and Git's value, the nested file's among them"
  expect_line '  FAIL: still lists every tracked path'
  expect_regex '^Results: [0-9]+ passed, 3 failed$'
  case_end
  census_copy head-as-base 'git show "$base:.gitattributes"' 'git show "HEAD:.gitattributes"'
  case_begin census-harness-head-as-base c-census "a collector that reads HEAD's .gitattributes as the base's fails its harness"
  observe -- bash "$RUNNER_TEMP/census-head-as-base/.github/scripts/census-input.test.sh"
  expect_exit 1
  expect_line "  FAIL: holds the base's .gitattributes, which differs from HEAD's"
  expect_regex '^Results: [0-9]+ passed, 5 failed$'
  case_end

  case_begin census-policy-verify c-census "conftest verify of the census policy passes at H"
  observe -- mise x -- conftest verify --policy rules/conftest/census --data rules/conftest/census/fixtures.json
  expect_exit 0
  expect_regex '^[0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
  grep -o '^test_[A-Za-z0-9_]*' rules/conftest/census/census_test.rego >"$CASE_DIR/test-cases.txt"
  record "census policy test cases" "$(tr '\n' ' ' <"$CASE_DIR/test-cases.txt")"
  case_end
  copy=$RUNNER_TEMP/census-policy-copy
  rm -rf "$copy"
  cp -R rules/conftest/census "$copy"
  python3 - "$copy/census.rego" <<'PY'
import re, sys
path = sys.argv[1]
text = open(path).read()
start = text.index('deny contains sprintf(".gitattributes line %d: declared quality-class=%s is absent')
end = text.index("\n}\n", start) + 3
assert text.count('declared quality-class=%s is absent') == 1
open(path, "w").write(text[:start] + text[end:])
PY
  case_begin census-policy-deleted-refusal c-census "a copy of the policy without the refusal of a value the list lacks fails conftest verify"
  observe -- mise x -- conftest verify --policy "$copy" --data "$copy/fixtures.json"
  expect_exit 1
  expect_regex '^FAIL - .*[.]test_unknown_overridden_declaration( |$)'
  expect_regex '^[0-9]+ tests?, [0-9]+ passed, 0 warnings, [1-9][0-9]* failures?, 0 exceptions'
  expect_absent 'rego_parse_error|rego_type_error|eval_cancel_error|context deadline exceeded|panic:'
  case_end

  case_begin check-census-gone c-census "the old check-census.sh and its test are not tracked"
  observe -- git ls-files .github/scripts/check-census.sh .github/scripts/check-census.test.sh
  expect_exit 0
  expect_true "git ls-files prints nothing" test ! -s "$CASE_LOG"
  case_end
}

# census_copy <name> <old text> <new text>: the census harness beside a collector with one edit.
census_copy() {
  local dir=$RUNNER_TEMP/census-$1/.github/scripts
  mkdir -p "$dir"
  cp .github/scripts/census-input.test.sh .github/scripts/test-lib.sh "$dir/"
  python3 - .github/scripts/census-input.sh "$dir/census-input.sh" "$2" "$3" <<'PY'
import sys
text = open(sys.argv[1]).read()
assert text.count(sys.argv[3]) == 1, (sys.argv[3], text.count(sys.argv[3]))
open(sys.argv[2], "w").write(text.replace(sys.argv[3], sys.argv[4]))
PY
  chmod +x "$dir"/*.sh
}

# partial_clone <dir>: H checked out one commit deep, then M fetched by the lint job's command, with
# no blob step, so M's .gitattributes blob is not in the clone.
partial_clone() {
  local dir=$1
  rm -rf "$dir"
  git init -q "$dir"
  git -C "$dir" remote add origin "https://github.com/$GITHUB_REPOSITORY"
  env -u GIT_NO_LAZY_FETCH git -C "$dir" fetch -q --no-tags --depth=1 origin "$H"
  git -C "$dir" checkout -q --detach FETCH_HEAD
  env -u GIT_NO_LAZY_FETCH git -C "$dir" fetch -q --no-tags --depth=1 --filter=blob:none origin "$M"
  [ "$(git -C "$dir" config --get remote.origin.promisor)" = true ]
  if GIT_NO_LAZY_FETCH=1 git -C "$dir" cat-file -e "$M:.gitattributes" 2>/dev/null; then
    echo "::error::the partial clone $dir holds M's .gitattributes blob, which this control needs missing"
    return 1
  fi
}

# ---------------------------------------------------------------------------------------------
group_pins() {
  local plant
  back_to_h
  case_begin lock-read c-pins "mise.toml pins the four tools once under aqua:, and mise.lock holds each on four platforms with a checksum and its URL"
  cat >"$CASE_DIR/lock-read.py" <<'PY'
import tomllib
tools = tomllib.load(open("mise.toml", "rb"))["tools"]
want = {
    "aqua:golangci/golangci-lint": "2.15.0",
    "aqua:koalaman/shellcheck": "0.11.0",
    "aqua:rhysd/actionlint": "1.7.12",
    "aqua:open-policy-agent/conftest": "0.71.1",
}
assert tools == want, tools
assert not any(name.startswith("go:") for name in tools), tools
lock = tomllib.load(open("mise.lock", "rb"))
assert lock["lockfile_version"] == 5, lock["lockfile_version"]
locked = lock["tools"]
assert set(locked) == set(want), sorted(locked)
for tool, version in want.items():
    entries = locked[tool]
    assert isinstance(entries, list) and len(entries) == 1, (tool, entries)
    entry = entries[0]
    assert entry["version"] == version, (tool, entry["version"])
    platforms = sorted(k for k in entry if k.startswith("platforms."))
    assert platforms == ["platforms.linux-arm64", "platforms.linux-x64", "platforms.macos-arm64", "platforms.macos-x64"], (tool, platforms)
    for p in platforms:
        checksum, url = entry[p].get("checksum", ""), entry[p].get("url", "")
        assert checksum.startswith("sha256:") and len(checksum) == 71, (tool, p, checksum)
        assert url.startswith("https://github.com/"), (tool, p, url)
        print(tool, version, p, checksum, url)
print("lock read: four pins under aqua:, each with a sha256 checksum and a release url on four platforms")
PY
  observe -- python3 "$CASE_DIR/lock-read.py"
  expect_exit 0
  expect_line 'lock read: four pins under aqua:, each with a sha256 checksum and a release url on four platforms'
  case_end

  curl -fsSL --retry 5 --retry-all-errors -o "$RUNNER_TEMP/actionlint_1.7.12_checksums.txt" \
    https://github.com/rhysd/actionlint/releases/download/v1.7.12/actionlint_1.7.12_checksums.txt
  case_begin actionlint-checksums c-pins "each actionlint checksum of mise.lock equals its platform's line of the release's actionlint_1.7.12_checksums.txt"
  cp "$RUNNER_TEMP/actionlint_1.7.12_checksums.txt" "$CASE_DIR/"
  cat >"$CASE_DIR/actionlint-checksums.py" <<'PY'
import sys, tomllib
entry = tomllib.load(open("mise.lock", "rb"))["tools"]["aqua:rhysd/actionlint"][0]
official = {}
for line in open(sys.argv[1]):
    digest, name = line.split()
    official[name.lstrip("*")] = digest
assets = {"linux-x64": "linux_amd64", "linux-arm64": "linux_arm64", "macos-x64": "darwin_amd64", "macos-arm64": "darwin_arm64"}
for platform, asset in assets.items():
    name = f"actionlint_1.7.12_{asset}.tar.gz"
    locked = entry[f"platforms.{platform}"]
    print(platform, name, "lock", locked["checksum"], "release", official.get(name))
    assert locked["checksum"] == "sha256:" + official[name], (platform, locked["checksum"], official.get(name))
    assert locked["url"].endswith("/" + name), (platform, locked["url"])
print("each actionlint checksum is the release's own")
PY
  observe -- python3 "$CASE_DIR/actionlint-checksums.py" "$RUNNER_TEMP/actionlint_1.7.12_checksums.txt"
  expect_exit 0
  expect_line "each actionlint checksum is the release's own"
  case_end

  case_begin versions-linux-arm64 c-pins "the four tools of mise install --locked print their pinned versions on linux-arm64, and mise.lock is unchanged"
  observe -- bash -c '
    mise x aqua:golangci/golangci-lint@2.15.0 -- golangci-lint version &&
    mise x aqua:koalaman/shellcheck@0.11.0 -- shellcheck --version &&
    mise x aqua:rhysd/actionlint@1.7.12 -- actionlint -version &&
    mise x aqua:open-policy-agent/conftest@0.71.1 -- conftest --version &&
    git status --porcelain -- mise.lock'
  expect_exit 0
  expect_regex 'golangci-lint has version 2\.15\.0 '
  expect_line 'version: 0.11.0'
  expect_regex '^v?1\.7\.12'
  expect_line 'installed by downloading from release page'
  expect_regex '^Conftest: 0\.71\.1'
  expect_absent 'mise\.lock$'
  case_end

  case_begin second-pin-grep c-pins "the second-pin grep lists no line outside the pins, the actionlint rows' release URLs, the tool-pins policy's one actionlint binding, prove_golangci_test.go's one historical capture command, the history and actionlint.yaml's issue links"
  observe -- git grep -n -E 'b1934ee5|rhysd/actionlint|quarylabs/sqruff|golangci-lint@|actionlint@|shellcheck-py'
  expect_exit 0
  cat >"$CASE_DIR/grep-allowed.py" <<'PY'
import re, sys
rows = open(".github/ci-tools.yaml").read().split("\n")
POLICY = "rules/conftest/tool-pins/tool_pins.rego"
policy = open(POLICY).read().split("\n")
def row_of(number):
    for line in reversed(rows[:number]):
        if line.startswith("  - name: "):
            return line[len("  - name: "):]
    return None
def in_required(number):
    """Whether the policy's line <number> stands in its `required contains` rule, the map of
    the row-backed tools' Aqua identities, which holds no version, digest or URL."""
    for line in reversed(policy[:number - 1]):
        if line.startswith("required contains "):
            return True
        if line == "}" or (line and not line[0].isspace()):
            return False
    return False
CAPTURE = "packages/envoy/cmd/dispatch-modules/prove_golangci_test.go"
CAPTURE_LINE = "//\tGOBIN=/work/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0"
outside, bindings, captures = [], [], []
for hit in open(sys.argv[1]).read().splitlines():
    path, number, text = hit.split(":", 2)
    if path in ("mise.toml", "mise.lock") or path.startswith(("docs/plans/", "docs/solutions/")):
        continue
    # actionlint.yaml's comments link upstream issues as rhysd/actionlint#<n>.
    if path == ".github/actionlint.yaml" and re.match(r"\s*#.*(rhysd/actionlint#[0-9]+|github\.com/rhysd/actionlint/issues/[0-9]+)", text):
        continue
    if (path == ".github/ci-tools.yaml" and re.fullmatch(r"    (primary|mirror_from): https://github\.com/rhysd/actionlint/releases/download/\S+", text)
            and row_of(int(number)) in ("actionlint", "actionlint-aarch64")):
        continue
    # Two exceptions, each one line: the policy's required binding of the actionlint row to its
    # Aqua identity, with no version, digest or URL (no test line may hold the name); and line 8
    # of prove_golangci_test.go, the command its testdata was captured with, exactly as it
    # stands. Any other line of either file is outside.
    if path == POLICY and re.fullmatch(r'\s*"actionlint":\s*"aqua:rhysd/actionlint",?\s*', text) and in_required(int(number)):
        bindings.append(hit)
        continue
    if path == CAPTURE and number == "8" and text == CAPTURE_LINE:
        captures.append(hit)
        continue
    outside.append(hit)
print("allowed policy binding:", bindings)
print("allowed historical capture command:", captures)
print("\n".join(outside) or "every other line is allowed")
sys.exit(1 if outside or len(bindings) > 1 or len(captures) > 1 else 0)
PY
  expect_true "every line is in mise.toml, mise.lock, an actionlint row's primary or mirror_from, the policy's one required actionlint binding, prove_golangci_test.go:8 as it stands, the history or actionlint.yaml's issue links" \
    python3 "$CASE_DIR/grep-allowed.py" "$CASE_LOG"
  expect_absent '^rules/conftest/tool-pins/[^:]*_test\.rego:'
  case_end

  # The four second pins of c-pins, each alone, read by the three pin checks.
  for plant in actionlint-image shellcheck-curl bun-pin golangci-go-install; do
    back_to_h
    case $plant in
      actionlint-image) second_pin_workflow 'docker run --rm docker.io/rhysd/actionlint:1.7.12 -version' ;;
      shellcheck-curl) second_pin_workflow 'curl -fsSLO https://github.com/koalaman/shellcheck/releases/download/v0.11.0/shellcheck-v0.11.0.linux.x86_64.tar.xz' ;;
      bun-pin)
        awk '{print} $0 == "[tools]" {print "bun = '\''1.3.14'\''"; n++} END {if (n != 1) exit 3}' mise.toml >mise.toml.pr7766
        mv mise.toml.pr7766 mise.toml
        ;;
      golangci-go-install) second_pin_workflow 'go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0' ;;
    esac
    commit_all "second pin: $plant"
    pin_checks "$plant"
  done
  back_to_h
  pin_checks at-h

  # check:tool-pins (t-pins, c-r4).
  case_begin tool-pins-at-h c-r4 "check:tool-pins passes at H"
  observe -- mise run check:tool-pins
  expect_exit 0
  expect_regex '^[0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
  case_end
  tool_pins_plant conftest-version "the conftest row's version one patch above mise.toml's pin" conftest version 0.71.1 0.71.2 \
    'row conftest /' '0.71.2' '0.71.1'
  tool_pins_plant shellcheck-aarch64-digest "the shellcheck-aarch64 row's digest with one character changed" shellcheck-aarch64 digest \
    12b331c1d2db6b9eb13cfca64306b1b157a86eb69db83023e261eaa7e7c14588 12b331c1d2db6b9eb13cfca64306b1b157a86eb69db83023e261eaa7e7c14589 \
    'row shellcheck-aarch64 /' '12b331c1d2db6b9eb13cfca64306b1b157a86eb69db83023e261eaa7e7c14589' '12b331c1d2db6b9eb13cfca64306b1b157a86eb69db83023e261eaa7e7c14588'
  tool_pins_plant golangci-mirror-from "the golangci-lint row's mirror_from changed from mise.lock's url" golangci-lint mirror_from \
    https://github.com/golangci/golangci-lint/releases/download/v2.15.0/golangci-lint-2.15.0-linux-amd64.tar.gz \
    https://github.com/golangci/golangci-lint/releases/download/v2.15.0/golangci-lint-2.15.0-linux-amd64-planted.tar.gz \
    'row golangci-lint /' 'mirror_from' 'golangci-lint-2.15.0-linux-amd64-planted.tar.gz'
  back_to_h
  sed 's/^"aqua:golangci\/golangci-lint" = "2\.15\.0"$/"aqua:golangci\/golangci-lint" = "2.15.1"/' mise.toml >mise.toml.pr7766
  mv mise.toml.pr7766 mise.toml
  grep -q '^"aqua:golangci/golangci-lint" = "2.15.1"$' mise.toml
  commit_all "check:tool-pins: mise.toml's golangci-lint pin moves while the rows stay"
  case_begin tool-pins-pin-moves c-r4 "a mise.toml whose golangci-lint pin moves while its rows stay fails check:tool-pins"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_line_all 'row golangci-lint /' 'mise.toml tools pin' '2.15.1' '2.15.0'
  expect_line '[check:tool-pins] exited with status 1'
  case_end
  nolist tool-pins-pin-moves-nolist c-r4 check:tool-pins
  back_to_h
  copy=$RUNNER_TEMP/tool-pins-policy-copy
  rm -rf "$copy"
  cp -R rules/conftest/tool-pins "$copy"
  python3 - "$copy/tool_pins.rego" <<'PY'
import sys
path = sys.argv[1]
text = open(path).read()
marker = 'deny contains sprintf("row %s / %s / %s: %s = %v; %s = %v; both must be the same nonempty string"'
assert text.count(marker) == 1, text.count(marker)
start = text.index(marker)
end = text.index("\n}\n", start) + 3
open(path, "w").write(text[:start] + text[end:])
PY
  case_begin tool-pins-policy-verify c-r4 "conftest verify of the tool-pins policy passes at H"
  observe -- mise x -- conftest verify --policy rules/conftest/tool-pins --data .github/ci-tools.yaml
  expect_exit 0
  case_end
  case_begin tool-pins-policy-deleted-rule t-pins "a copy of the tool-pins policy with its comparison rule deleted fails conftest verify on exactly the 57 tests that rule decides"
  observe -- mise x -- conftest verify --policy "$copy" --data .github/ci-tools.yaml
  expect_exit 1
  # Every test whose verdict the deleted rule decides fails by name, and no other test does: a
  # run that timed out, was killed, could not parse the copy or failed other tests is no refusal
  # of the copy. The expected names include both platform partitions and the shared
  # missing-field and pin checks.
  expect_failed_tests "$here/tool-pins-comparison-failures.txt"
  expect_regex '^104 tests, 47 passed, 0 warnings, 57 failures, 0 exceptions(, 0 skipped)?$'
  expect_absent 'rego_parse_error|rego_type_error|eval_cancel_error|context deadline exceeded|panic:'
  case_end

  case_begin r4-diff c-r4 "git diff M H of the three shared scripts: no function of ci-tools.sh changes, no code is added to mirror-ci-tools.sh"
  observe -- env -u GIT_NO_LAZY_FETCH git diff "$M" "$H" -- .github/scripts/ci-tools.sh .github/scripts/mirror-ci-tools.sh .github/scripts/check-ci-tools.sh
  expect_exit 0
  env -u GIT_NO_LAZY_FETCH git diff "$M" "$H" -- .github/scripts/ci-tools.sh >"$CASE_DIR/ci-tools.diff"
  env -u GIT_NO_LAZY_FETCH git diff "$M" "$H" -- .github/scripts/mirror-ci-tools.sh >"$CASE_DIR/mirror.diff"
  expect_true "every changed line of ci-tools.sh is a comment or blank" bash -c '! grep -E "^[-+][^-+]" "$1" | grep -v -E "^[-+][[:space:]]*(#|$)"' sh "$CASE_DIR/ci-tools.diff"
  expect_true "mirror-ci-tools.sh gains no line that is not a comment or blank" bash -c '! grep -E "^\+[^+]" "$1" | grep -v -E "^\+[[:space:]]*(#|$)"' sh "$CASE_DIR/mirror.diff"
  case_end

  # c-gone.
  case_begin gone-ls-files c-gone "git ls-files tools/quality prints nothing"
  observe -- git ls-files tools/quality
  expect_exit 0
  expect_true "the listing is empty" test ! -s "$CASE_LOG"
  case_end
  case_begin gone-grep c-gone "the callers' grep lists the five records R1 keeps and no other file"
  observe -- git grep -l -E 'tools/quality|legion/tools/quality|quality report|quality-report|quality runs|quality plant|quality census|QUALITY_REPORT|QUALITY_REQUIRE_TOOLS|harness-pool/quality|GolangciVersion|ShellCheckImage|SqruffImage'
  expect_exit 0
  printf '%s\n' docs/research/internet-of-cognition/claims.jsonl docs/research/internet-of-cognition/evidence/concord-input.json \
    docs/research/internet-of-cognition/evidence/concord-run.txt docs/research/internet-of-cognition/tests/concord.md \
    tools/bazelci/testdata/github/run-pull-request-artifacts.json >"$CASE_DIR/want"
  expect_true "the files are exactly the five records" diff "$CASE_DIR/want" "$CASE_LOG"
  case_end
  env -u GIT_NO_LAZY_FETCH git show "$M:README.md" | grep -m 1 -E 'go -C tools run \./quality/cmd/quality report' >>README.md
  commit_all "c-gone: the report command of README.md put back"
  case_begin gone-grep-negative c-gone "a scratch commit that puts the report command back in README.md makes the grep list README.md"
  observe -- git grep -l -E 'tools/quality|legion/tools/quality|quality report|quality-report|quality runs|quality plant|quality census|QUALITY_REPORT|QUALITY_REQUIRE_TOOLS|harness-pool/quality|GolangciVersion|ShellCheckImage|SqruffImage'
  expect_exit 0
  expect_regex '^README\.md$'
  case_end
  back_to_h
  for cmd in build vet; do
    case_begin "gone-go-$cmd" c-gone "go -C tools $cmd ./... exits 0 at H"
    observe -- env -u GIT_NO_LAZY_FETCH go -C tools "$cmd" ./...
    expect_exit 0
    case_end
  done
  case_begin gone-go-tidy c-gone "go -C tools mod tidy -diff exits 0 at H and prints no diff"
  observe -- env -u GIT_NO_LAZY_FETCH go -C tools mod tidy -diff
  expect_exit 0
  expect_true "tidy printed no diff, only optional module-download progress" \
    bash -c '! grep -v -E "^go: downloading [^[:space:]]+ [^[:space:]]+$" "$1"' sh "$CASE_LOG"
  record "tidy module-download progress" "$(cat "$CASE_LOG")"
  case_end

  # c-docs.
  case_begin docs-grep c-docs "the report's anchors and names stand only in the one record R1 keeps"
  observe -- git grep -l -E 'the-quality-report-in-the-lint-job|why-the-quality-report-reads-a-worktree-of-head|why-the-boundary-step-ends-before-the-quality-report-starts|quality-report|QUALITY_REPORT'
  expect_exit 0
  expect_true "the one file is the record" test "$(cat "$CASE_LOG")" = tools/bazelci/testdata/github/run-pull-request-artifacts.json
  case_end
  printf '# why: .github/ci-notes/ci.md#the-quality-report-in-the-lint-job\n' >>.github/workflows/workflow-files.yaml
  commit_all "c-docs: a scratch why line naming the report's anchor"
  case_begin docs-grep-negative c-docs "a scratch why line in a workflow file makes the grep list it"
  observe -- git grep -l -E 'the-quality-report-in-the-lint-job|why-the-quality-report-reads-a-worktree-of-head|why-the-boundary-step-ends-before-the-quality-report-starts|quality-report|QUALITY_REPORT'
  expect_exit 0
  expect_regex '^\.github/workflows/workflow-files\.yaml$'
  case_end
  back_to_h
  case_begin docs-guides-at-h c-docs "check:guide-line-breaks passes at H with the changed guides"
  observe -- mise run check:guide-line-breaks
  expect_exit 0
  expect_regex '^ +0 fail$'
  case_end
  docs_contributing_plant
  case_begin docs-contributing-plant c-docs "a second sentence on one line H changed in CONTRIBUTING.md fails check:guide-line-breaks"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_regex "CONTRIBUTING\\.md:$GUIDE_LINE: R[0-9]+: "
  expect_line '[check:guide-line-breaks] exited with status 1'
  case_end
  nolist docs-contributing-nolist c-docs check:guide-line-breaks
  back_to_h
  case_begin docs-release-engineering c-docs "release-engineering.md's paths hold mise.toml and mise.lock"
  observe -- sed -n '1,/^---$/p' .dispatch/architecture/release-engineering.md
  expect_exit 0
  expect_line_all 'paths: [' 'mise.toml' 'mise.lock'
  case_end
}

# docs_contributing_plant: a second sentence on the first line of CONTRIBUTING.md that H changed.
docs_contributing_plant() {
  GUIDE_LINE=$(env -u GIT_NO_LAZY_FETCH git diff -U0 "$M" "$H" -- CONTRIBUTING.md | awk '/^@@/ {split($3, a, ","); n = substr(a[1], 2); next} /^\+[^+]/ && /\.$/ {print n; exit} /^\+/ {n++}')
  [ -n "$GUIDE_LINE" ]
  awk -v n="$GUIDE_LINE" 'NR == n {$0 = $0 " The proof plants this second sentence."} {print}' CONTRIBUTING.md >CONTRIBUTING.md.pr7766
  mv CONTRIBUTING.md.pr7766 CONTRIBUTING.md
  commit_all "c-docs: two sentences on changed line $GUIDE_LINE of CONTRIBUTING.md"
  record "CONTRIBUTING.md plant" "line $GUIDE_LINE"
}

second_pin_workflow() { # second_pin_workflow <run line>
  cat >.github/workflows/planted-second-pin.yaml <<YAML
name: planted second pin
on:
  workflow_dispatch:
jobs:
  planted:
    runs-on: ubuntu-24.04
    steps:
      - run: $1
YAML
}

# pin_checks <plant>: the three pin checks of c-pins on the tree as it stands. The image plant
# must fail check-ci-images.sh tree and the Bun plant check-bun-version.sh; every other reading
# is recorded, and a plant no check refuses is recorded as a named gap.
pin_checks() {
  local plant=$1 check refused=""
  for check in "check-ci-images.sh tree" check-ci-tools.sh check-bun-version.sh; do
    case_begin "pins-$plant-${check%% *}" c-pins "$check on the $plant plant"
    # shellcheck disable=SC2086 # the check and its mode
    observe -- bash .github/scripts/$check
    case "$plant/${check%% *}" in
      at-h/*)
        expect_exit 0 ;;
      actionlint-image/check-ci-images.sh)
        expect_exit 1
        expect_line_all '.github/workflows/planted-second-pin.yaml:' 'rhysd/actionlint' 'every image a CI job fetches is' ;;
      bun-pin/check-bun-version.sh)
        expect_exit 1
        expect_line_all 'mise.toml:' "bun = '1.3.14'" 'a tool manager installing Bun does not read'
        expect_line '::error::1 place(s) do not install the Bun' ;;
      *)
        # A reading the verification asks for (which check, if any, refuses this plant): the
        # check must reach a verdict, 0 for none or 1 for a refusal, and its exit is recorded.
        if [ "$OBSERVED_EXIT" = 0 ] || [ "$OBSERVED_EXIT" = 1 ]; then
          assertion true "$check reached a verdict on the $plant plant: exit $OBSERVED_EXIT"
        else
          assertion false "$check reached a verdict on the $plant plant (observed exit $OBSERVED_EXIT, which is neither 0 nor 1)"
        fi
        ;;
    esac
    [ "$OBSERVED_EXIT" = 0 ] || refused="$refused ${check%% *}"
    case_end
  done
  [ "$plant" = at-h ] || record "second pin $plant refused by" "${refused:- none: a named gap}"
}

# tool_pins_plant <id> <what> <row> <field> <old> <new> <text...>: one row field changed in
# .github/ci-tools.yaml, then check:tool-pins, whose refusal holds every text on one line.
tool_pins_plant() {
  local id=$1 what=$2 row=$3 field=$4 old=$5 new=$6
  shift 6
  back_to_h
  python3 - "$row" "$field" "$old" "$new" <<'PY'
import sys
row, field, old, new = sys.argv[1:]
lines = open(".github/ci-tools.yaml").read().split("\n")
start = lines.index(f"  - name: {row}")
for i in range(start + 1, len(lines)):
    if lines[i].startswith("  - name: "):
        raise SystemExit(f"row {row} has no {field}: {old}")
    if lines[i] == f"    {field}: {old}":
        lines[i] = f"    {field}: {new}"
        break
open(".github/ci-tools.yaml", "w").write("\n".join(lines))
PY
  commit_all "check:tool-pins: $what"
  case_begin "tool-pins-$id" c-r4 "$what fails check:tool-pins, naming the row and the value it differs from"
  observe -- env MISE_AFFECTED_BASE="$H" mise run --continue-on-error ci:lint
  expect_exit 1
  expect_line_all "$@"
  expect_line '[check:tool-pins] exited with status 1'
  case_end
  nolist "tool-pins-$id-nolist" c-r4 check:tool-pins
}

# ---------------------------------------------------------------------------------------------
# The boundary's mode is read by the real mode script for each plant, on the merge commit GitHub
# makes for a pull request from the plant (lib.sh's with_pr_merge): the plant's tree, M and the
# plant its parents, so the script reads the pull request's whole change from M, as the lint job
# does. GIT_NO_LAZY_FETCH stays set for the merge commit's local origin, which a blob:none fetch
# fills, and is unset for the script alone, as in the lint job's mode step. A mode script or a
# preparation that fails is a preparation failure of the job (`mode=$(boundary_mode)`), never a
# plant's refusal.
boundary_mode() {
  with_pr_merge HEAD env -u GIT_NO_LAZY_FETCH .github/scripts/dispatch-modules-mode.sh 2>"$RUNNER_TEMP/boundary-mode.err"
}

boundary_case() { # boundary_case <id> <what> <mode>
  case_begin "$1" c-boundary "$2"
  record "$1 mode" "$3"
  observe -- env MISE_AFFECTED_BASE="$H" DISPATCH_MODULES_MODE="$3" mise run --continue-on-error ci:lint-go
}

# expect_boundary_statuses <check> <prove> <golangci-lint> <aggregate>: the status lines the real
# check:golangci-boundaries printed for `go run ./cmd/dispatch-modules check`, for its prove, for
# golangci-lint and for itself, each after mise's task prefix where mise prints one.
expect_boundary_statuses() {
  local p='^(\[check:golangci-boundaries\] )?'
  expect_regex "${p}go run \\./cmd/dispatch-modules check status: $1\$"
  expect_regex "${p}go run \\./cmd/dispatch-modules prove status: $2\$"
  expect_regex "${p}golangci-lint status: $3\$"
  expect_regex "${p}check:golangci-boundaries aggregate status: $4\$"
}

group_boundary() {
  local mode dir pkg rule
  back_to_h
  case_begin golangci-version c-mise "golangci-lint's pinned release binary answers its version, as check:golangci-boundaries runs it"
  observe -- bash -c 'mise which golangci-lint && mise x aqua:golangci/golangci-lint@2.15.0 -- golangci-lint version'
  expect_exit 0
  expect_regex 'golangci-lint has version 2\.15\.0 '
  case_end
  boundary_case boundary-clean "check:golangci-boundaries passes at H: check, prove with the pinned golangci-lint, and the lint" "$DISPATCH_MODULES_MODE"
  expect_exit 0
  expect_regex '^(\[check:golangci-boundaries\] )?golangci-lint: .*, version v?2\.15\.0$'
  expect_regex '^(\[check:golangci-boundaries\] )?0 issues\.$'
  expect_absent 'used to build golangci-lint is lower than the targeted Go version|requires go >= '
  expect_boundary_statuses 0 0 0 0
  case_end

  dir=packages/envoy/internal/dispatch/asks
  pkg=$(sed -n 's/^package \([a-z0-9_]*\)$/\1/p' "$(git ls-files "$dir/*.go" | grep -v '_test\.go$' | head -n 1)" | head -n 1)
  [ -n "$pkg" ]
  printf 'package %s\n\nimport "github.com/sjawhar/envoy/internal/shellword"\n\nvar plantedBoundary = shellword.Word("planted")\n' "$pkg" >"$dir/planted_boundary.go"
  commit_all "boundary: Dispatch imports internal/shellword, which the allow list does not name"
  mode=$(boundary_mode)
  boundary_case boundary-import "an import of an internal package off the allow list fails check:golangci-boundaries with depguard's finding" "$mode"
  expect_exit 1
  expect_line '[check:golangci-boundaries] exited with status 1'
  expect_regex "planted_boundary\\.go:[0-9]+:[0-9]+: import 'github\\.com/sjawhar/envoy/internal/shellword' is not allowed from list 'dispatch-reaches-envoy-through-public-packages'"
  expect_regex '^(\[check:golangci-boundaries\] )?golangci-lint: .*, version v?2\.15\.0$'
  case_end
  nolist boundary-import-nolist c-boundary check:golangci-boundaries
  back_to_h

  rule=$(awk '/# Module rules begin:/ {f = 1; next} f && /^        [a-z0-9-]+:$/ {sub(/^ +/, ""); sub(/:$/, ""); print; exit}' packages/envoy/.golangci-boundaries.yml)
  [ -n "$rule" ]
  awk -v rule="$rule" '
    $0 == "        " rule ":" {skip = 1; n++; next}
    skip && /^        [a-z0-9-]+:$/ {skip = 0}
    skip && /^        # Module rules end:/ {skip = 0}
    !skip {print}
    END {if (n != 1) exit 3}' packages/envoy/.golangci-boundaries.yml >"$RUNNER_TEMP/boundaries.yml"
  mv "$RUNNER_TEMP/boundaries.yml" packages/envoy/.golangci-boundaries.yml
  commit_all "boundary: the generated rule $rule deleted"
  mode=$(boundary_mode)
  boundary_case boundary-deleted-rule "a deleted generated rule fails at dispatch-modules check, and prove and the lint still run" "$mode"
  expect_exit 1
  expect_line '[check:golangci-boundaries] exited with status 1'
  expect_line "write makes the rule $rule, which the committed section lacks"
  expect_regex '^(\[check:golangci-boundaries\] )?golangci-lint: .*, version v?2\.15\.0$'
  expect_regex '^(\[check:golangci-boundaries\] )?[0-9]+ issues?[.:]$'
  expect_boundary_statuses 1 0 0 1
  case_end
  nolist boundary-deleted-rule-nolist c-boundary check:golangci-boundaries
  back_to_h

  awk 'NR == 1 {first = $0; next} NR == 2 {print; print first; next} {print}' packages/envoy/internal/dispatch/tables/lint-packages.txt >"$RUNNER_TEMP/lint-packages.txt"
  mv "$RUNNER_TEMP/lint-packages.txt" packages/envoy/internal/dispatch/tables/lint-packages.txt
  commit_all "boundary: two lines of lint-packages.txt swapped"
  mode=$(boundary_mode)
  case_begin boundary-swap-mode c-boundary "on the merge commit of a pull request from the swap, the mode script names the list among the changed outputs and chooses check --exact"
  observe -- cat "$RUNNER_TEMP/boundary-mode.err"
  expect_exit 0
  expect_true "the mode is check --exact" test "$mode" = "check --exact"
  expect_line 'dispatch-modules mode: check --exact:'
  expect_line 'packages/envoy/internal/dispatch/tables/lint-packages.txt'
  case_end
  boundary_case boundary-swap-check "plain check passes the swap, which changes no decision" check
  expect_exit 0
  case_end
  boundary_case boundary-swap-exact "check --exact, the mode the script chose, refuses the swap" "$mode"
  expect_exit 1
  expect_line '[check:golangci-boundaries] exited with status 1'
  expect_regex 'lint-packages\.txt differs from the list that write writes'
  case_end
  nolist boundary-swap-nolist c-boundary check:golangci-boundaries
  back_to_h

  case_begin boundary-mode-unset c-boundary "in CI, check:golangci-boundaries with DISPATCH_MODULES_MODE removed fails naming the missing mode"
  observe -- env -u DISPATCH_MODULES_MODE GITHUB_ACTIONS=true mise run --continue-on-error ci:lint-go
  expect_exit 1
  expect_line 'DISPATCH_MODULES_MODE is unset or empty; in CI the lint job sets it to the output of .github/scripts/dispatch-modules-mode.sh, check or check --exact, so nothing runs'
  expect_line '[check:golangci-boundaries] exited with status 1'
  expect_absent '^(\[check:golangci-boundaries\] )?golangci-lint: '
  case_end
  case_begin boundary-mode-empty c-boundary "in CI, an empty DISPATCH_MODULES_MODE fails the same way"
  observe -- env DISPATCH_MODULES_MODE= GITHUB_ACTIONS=true mise run --continue-on-error ci:lint-go
  expect_exit 1
  expect_line 'DISPATCH_MODULES_MODE is unset or empty'
  expect_line '[check:golangci-boundaries] exited with status 1'
  case_end
  case_begin boundary-mode-other c-boundary "a mode other than check or check --exact is refused before anything runs"
  observe -- env DISPATCH_MODULES_MODE='check --loose' mise run --continue-on-error ci:lint-go
  expect_exit 1
  expect_line 'DISPATCH_MODULES_MODE is "check --loose", which is neither check nor check --exact, so nothing runs'
  expect_line '[check:golangci-boundaries] exited with status 1'
  case_end

  case_begin boundary-go-notices-selection c-boundary "H's computed go_notices selects the boundary's runtime inputs, not Markdown or web-only changes"
  observe -- env -u CI_FILTERS_BASE -u CI_FILTERS_BASE_COMPUTED \
    .github/scripts/ci-filters-generate.sh "$CASE_DIR/filters.yaml"
  expect_exit 0
  expect_true "the generator computed filters rather than failing open" \
    bash -c '! grep -q "^# FAIL-OPEN:" "$1"' sh "$CASE_DIR/filters.computed.yaml"
  observe --log selection -- env PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts \
    python3 "$here/select-go-notices.py" "$CASE_DIR/filters.yaml"
  expect_exit 0
  expect_line 'go_notices mise.toml: True'
  expect_line 'go_notices mise.lock: True'
  expect_line 'go_notices .dispatch/architecture/dispatch-graph.md: True'
  expect_line 'go_notices packages/envoy/cmd/dispatch-modules/baseline.txt: True'
  expect_line 'go_notices packages/envoy/internal/dispatch/asks/followers.go: True'
  expect_line 'go_notices docs/testing.md: False'
  expect_line 'go_notices packages/dispatch/web/src/main.tsx: False'
  case_end
}

# ---------------------------------------------------------------------------------------------
# c-no-fetch: every outbound connection cut with `sudo unshare --net`, the command run as this
# runner's own user with the job's environment, after the whole lint preparation.
offline() { # offline <command...>
  sudo -E unshare --net -- setpriv --reuid "$(id -u)" --regid "$(id -g)" --init-groups -- \
    env "PATH=$PATH" "HOME=$HOME" "$@"
}

# offline_fast <dir>: check:fast as c-no-fetch runs it, in <dir>, with no network.
offline_fast() {
  observe --cwd "$1" -- offline env MISE_TASK_CACHE=off MISE_TASK_RUN_AUTO_INSTALL=false GIT_NO_LAZY_FETCH=1 GIT_TRACE=1 MISE_LOG_HTTP=1 \
    MISE_AFFECTED_BASE="$M" mise run --continue-on-error --report-file "$CASE_DIR/report.json" "${2:-check:fast}"
}

expect_no_fetch() {
  expect_absent 'trace: (run_command|exec|built-in): .*(git[- ]fetch|remote-https|upload-pack|index-pack)'
  expect_absent '^(GET|HEAD|POST) https?://'
}

group_nofetch() {
  local held actionlint second gomod t
  back_to_h
  case_begin offline-cut c-no-fetch "the cut leaves no network: curl to github.com cannot connect"
  observe -- offline curl -sS -m 10 -o /dev/null https://github.com
  expect_true "curl failed to resolve or connect (exit 6 or 7)" bash -c '[ "$1" = 6 ] || [ "$1" = 7 ]' sh "$OBSERVED_EXIT"
  case_end
  case_begin offline-graphs c-no-fetch "check:fast has eight checks, ci:lint seven and ci:lint-go one, with no install task"
  observe_graphs
  case_end

  case_begin offline-whole c-no-fetch "with the preparation whole, check:fast passes with no network, the boundary's three parts among it"
  offline_fast .
  expect_exit 0
  expect_all_passed "$CASE_DIR/report.json"
  expect_tools_spoke
  expect_no_fetch
  case_end
  case_begin offline-whole-ci-lint c-no-fetch "with the preparation whole, ci:lint passes with no network"
  offline_fast . ci:lint
  expect_exit 0
  expect_all_passed "$CASE_DIR/report.json" "" ci:lint
  expect_tools_spoke ci:lint
  expect_no_fetch
  case_end
  case_begin offline-whole-ci-lint-go c-no-fetch "with the preparation whole, ci:lint-go passes with no network, including check, prove and golangci-lint"
  offline_fast . ci:lint-go
  expect_exit 0
  expect_all_passed "$CASE_DIR/report.json" "" ci:lint-go
  expect_tools_spoke ci:lint-go
  expect_boundary_statuses 0 0 0 0
  expect_no_fetch
  case_end

  held=$RUNNER_TEMP/held
  mkdir -p "$held"
  actionlint=$(mise where aqua:rhysd/actionlint@1.7.12)
  mv "$actionlint" "$held/actionlint"
  case_begin offline-no-actionlint c-no-fetch "actionlint uninstalled: check:actionlint fails naming the missing tool, mise installs nothing"
  offline_fast .
  expect_exit 127
  expect_line '[check:actionlint] exited with status 127'
  expect_regex 'actionlint: (command )?not found'
  expect_line 'ERROR 1 task(s) failed:'
  expect_no_fetch
  expect_report "$CASE_DIR/report.json" check:actionlint failed 127
  for t in $CHECK_TASKS; do
    [ "$t" = check:actionlint ] || expect_report "$CASE_DIR/report.json" "$t" passed 0
  done
  expect_true "mise installed nothing in its place" test ! -e "$actionlint"
  case_end
  mv "$held/actionlint" "$actionlint"

  mv node_modules "$held/node_modules"
  case_begin offline-no-node-modules c-no-fetch "node_modules removed: check:biome and check:guide-line-breaks fail, Bun fetches nothing"
  offline_fast .
  expect_line 'ERROR 2 task(s) failed:'
  expect_line '[check:biome] exited with status 2'
  expect_line '[check:guide-line-breaks] exited with status 1'
  expect_line 'check-biome-tree: node_modules/.bin/biome is missing, so this check cannot run the Biome bun.lock pins; run bun install first'
  expect_line 'Cannot find package'
  expect_no_fetch
  expect_report "$CASE_DIR/report.json" check:biome failed 2
  expect_report "$CASE_DIR/report.json" check:guide-line-breaks failed 1
  for t in check:census check:tool-pins check:shellcheck check:gofmt check:golangci-boundaries check:actionlint; do
    expect_report "$CASE_DIR/report.json" "$t" passed 0
  done
  expect_true "Bun made no node_modules" test ! -e node_modules
  expect_true "the run's exit is the first failed task's status, 1 or 2" bash -c '[ "$1" = 1 ] || [ "$1" = 2 ]' sh "$OBSERVED_EXIT"
  case_end
  mv "$held/node_modules" node_modules

  gomod=$(go env GOMODCACHE)
  mv "$gomod" "$held/gomod"
  mkdir -p "$gomod"
  case_begin offline-empty-module-cache c-no-fetch "the module cache emptied: check:golangci-boundaries fails with GOPROXY=off's error, its check and prove fail and golangci-lint does not run"
  offline_fast .
  expect_exit 1
  expect_line '[check:golangci-boundaries] exited with status 1'
  expect_line 'module lookup disabled by GOPROXY=off'
  expect_line 'go run ./cmd/dispatch-modules patterns failed, so golangci-lint has no packages to lint'
  expect_boundary_statuses 1 1 'not run' 1
  expect_line 'ERROR 1 task(s) failed:'
  expect_no_fetch
  expect_report "$CASE_DIR/report.json" check:golangci-boundaries failed 1
  for t in $CHECK_TASKS; do
    [ "$t" = check:golangci-boundaries ] || expect_report "$CASE_DIR/report.json" "$t" passed 0
  done
  expect_true "no module file was written to the emptied cache" bash -c '! find "$1" -type f \( -name "*.zip" -o -name "*.mod" -o -name "*.info" \) | grep -q .' sh "$gomod"
  case_end
  chmod -R u+w "$gomod"
  rm -rf "$gomod"
  mv "$held/gomod" "$gomod"

  second=$RUNNER_TEMP/lint-shape-no-blob
  partial_clone "$second"
  (cd "$second" && bun install --frozen-lockfile)
  case_begin offline-missing-blob c-no-fetch "a fresh partial fetch of M with no blob step: check:census fails as a missing preparation, no promisor fetch"
  offline_fast "$second"
  expect_exit 2
  expect_line '[check:census] exited with status 2'
  expect_line "check:census: preparation error: git show $M:.gitattributes failed"
  expect_line 'ERROR 1 task(s) failed:'
  expect_no_fetch
  for t in check:tool-pins check:shellcheck check:biome check:gofmt check:golangci-boundaries check:actionlint check:guide-line-breaks; do
    expect_report "$CASE_DIR/report.json" "$t" passed 0
  done
  expect_true "the blob is still not in that clone" bash -c '! GIT_NO_LAZY_FETCH=1 git -C "$1" cat-file -e "$2:.gitattributes"' sh "$second" "$M"
  case_end
}

case $group in
  list-a) group_list_a ;;
  list-b) group_list_b ;;
  sweep) group_sweep ;;
  census-a) group_census_a ;;
  census-b) group_census_b ;;
  census-c) group_census_c ;;
  pins) group_pins ;;
  biome) group_biome ;;
  gal) group_gal ;;
  boundary) group_boundary ;;
  nofetch) group_nofetch ;;
  *) echo "::error::unknown group $group"; exit 1 ;;
esac
back_to_h
proof_finish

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
# same plant under `mise run --continue-on-error ci:lint` with that one task taken out of ci:lint's
# depends in the work tree, which must pass, so the refusal is that task's and CI runs the list.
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

# The tool's own words that each of the eight tasks prints when it passes, in a log of a run that
# prefixes each line with its task (more than one task ran).
expect_eight_tools_spoke() {
  expect_regex '^\[check:census\] [0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
  expect_regex '^\[check:tool-pins\] [0-9]+ tests?, [0-9]+ passed, 0 warnings, 0 failures, 0 exceptions'
  expect_regex '^\[check:shellcheck\] check-shellcheck: ShellCheck read [0-9]+ file\(s\), and the highest status it exited with is 0$'
  expect_regex '^\[check:biome\] Checked [0-9]+ files? in '
  expect_line '[check:biome] check-biome-tree: Biome skipped no file for its size'
  expect_task_ran check:gofmt
  expect_regex '^\[check:golangci-boundaries\] golangci-lint: .*, version v?2\.15\.0$'
  expect_regex '^\[check:golangci-boundaries\] 0 issues\.$'
  expect_task_ran check:actionlint
  expect_regex '^\[check:guide-line-breaks\] +0 fail$'
}

expect_all_passed() { # expect_all_passed <report> [<task left out>]
  local task
  for task in $CHECK_TASKS; do
    if [ "$task" = "${2:-}" ]; then
      expect_report_absent "$1" "$task"
    else
      expect_report "$1" "$task" passed 0
    fi
  done
}

group_list_a() {
  local want info t a b

  case_begin tasks-ls c-list "mise tasks ls lists the eight check tasks, check:fast and ci:lint"
  observe -- bash -c 'mise tasks ls --json >"$1"; status=$?; cat "$1"; exit "$status"' sh "$CASE_DIR/tasks.json"
  expect_exit 0
  want=$(printf '%s\n' $CHECK_TASKS check:fast ci:lint | jq -R . | jq -cs 'sort')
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
    done' sh "$info" $CHECK_TASKS check:fast ci:lint
  expect_exit 0
  want=$(printf '%s\n' $CHECK_TASKS | jq -R . | jq -cs 'sort')
  for t in check:fast ci:lint; do
    expect_true "$t depends on exactly the eight check tasks" jq -e --argjson want "$want" '(.depends | sort) == $want' "$info/${t//:/_}.json"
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

  case_begin tasks-deps c-list "the graphs of check:fast and ci:lint are the eight check tasks and nothing else"
  observe -- bash -c 'mise tasks deps check:fast && mise tasks deps ci:lint'
  expect_exit 0
  for t in $CHECK_TASKS; do expect_regex "── $t\$"; done
  expect_true "no other task stands in either graph" bash -c '! grep -E "── " "$1" | grep -v -E "── check:(census|tool-pins|shellcheck|biome|gofmt|golangci-boundaries|actionlint|guide-line-breaks)$"' sh "$CASE_LOG"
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
  case_begin install-at-b c-list "mise install --locked runs at B and leaves HEAD and mise.lock unchanged"
  lock_before=$(sha256sum mise.lock)
  observe -- mise install --locked
  expect_exit 0
  expect_true "HEAD is still B" test "$(git rev-parse HEAD)" = "$b"
  expect_true "mise.lock is byte-identical" test "$(sha256sum mise.lock)" = "$lock_before"
  case_end
  for run in run1 run2; do
    case_begin "c-list-$run" c-list "check:fast with MISE_AFFECTED_BASE=A runs every task and reads b.sh alone ($run)"
    observe -- env MISE_AFFECTED_BASE="$a" mise run --continue-on-error --report-file "$CASE_DIR/$run.json" check:fast
    expect_exit 0
    expect_all_passed "$CASE_DIR/$run.json"
    expect_eight_tools_spoke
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
  case_begin outputs-restored c-list "restoring outputs = [] makes the unchanged gofmt sources run again"
  observe -- mise run --report-file "$CASE_DIR/restored.json" check:gofmt
  expect_exit 0
  expect_report "$CASE_DIR/restored.json" check:gofmt passed 0
  expect_absent 'sources up-to-date, skipping'
  case_end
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
  local held actionlint second gomod
  back_to_h
  case_begin boundary-mode-unset c-boundary "in CI a missing prepared mode is refused before boundary commands run"
  observe -- env -u DISPATCH_MODULES_MODE GITHUB_ACTIONS=true mise run check:golangci-boundaries
  expect_exit 1
  expect_line 'DISPATCH_MODULES_MODE is unset or empty'
  expect_absent 'go run ./cmd/dispatch-modules check status:'
  case_end
  case_begin offline-cut c-no-fetch "the cut leaves no network: curl to github.com cannot connect"
  observe -- offline curl -sS -m 10 -o /dev/null https://github.com
  expect_true "curl failed to resolve or connect (exit 6 or 7)" bash -c '[ "$1" = 6 ] || [ "$1" = 7 ]' sh "$OBSERVED_EXIT"
  case_end
  case_begin offline-graphs c-no-fetch "the graphs of check:fast and ci:lint hold the eight check tasks, none of which installs"
  observe -- bash -c 'mise tasks deps check:fast && mise tasks deps ci:lint'
  expect_exit 0
  expect_true "no other task stands in either graph" bash -c '! grep -E "── " "$1" | grep -v -E "── check:(census|tool-pins|shellcheck|biome|gofmt|golangci-boundaries|actionlint|guide-line-breaks)$"' sh "$CASE_LOG"
  case_end

  case_begin offline-whole c-no-fetch "with the preparation whole, check:fast passes with no network, the boundary's three parts among it"
  offline_fast .
  expect_exit 0
  expect_all_passed "$CASE_DIR/report.json"
  expect_eight_tools_spoke
  expect_boundary_statuses 0 0 0 0
  expect_no_fetch
  case_end
  case_begin offline-whole-ci-lint c-no-fetch "with the preparation whole, ci:lint passes with no network"
  offline_fast . ci:lint
  expect_exit 0
  expect_all_passed "$CASE_DIR/report.json"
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
  expect_true "mise installed nothing in its place" test ! -e "$actionlint"
  expect_report "$CASE_DIR/report.json" check:actionlint failed 127
  for t in $CHECK_TASKS; do [ "$t" = check:actionlint ] || expect_report "$CASE_DIR/report.json" "$t" passed 0; done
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
  expect_true "Bun made no node_modules" test ! -e node_modules
  expect_report "$CASE_DIR/report.json" check:biome failed 2
  expect_report "$CASE_DIR/report.json" check:guide-line-breaks failed 1
  for t in $CHECK_TASKS; do case "$t" in check:biome|check:guide-line-breaks) ;; *) expect_report "$CASE_DIR/report.json" "$t" passed 0 ;; esac; done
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
  expect_report "$CASE_DIR/report.json" check:golangci-boundaries failed 1
  for t in $CHECK_TASKS; do [ "$t" = check:golangci-boundaries ] || expect_report "$CASE_DIR/report.json" "$t" passed 0; done
  expect_line 'ERROR 1 task(s) failed:'
  expect_no_fetch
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
  nofetch) group_nofetch ;;
  *) echo "::error::unknown runtime proof group $group"; exit 1 ;;
esac
back_to_h
proof_finish

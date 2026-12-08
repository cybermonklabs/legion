#!/usr/bin/env bash
# Tests for check-log-guard.sh: a network client a step runs outside ci-log-guard.sh, itself or in a
# script it runs, fails by name unless .github/log-guard-allow.tsv names it with a reason; a routed
# one passes; a row naming no command, or giving no reason, fails; and a tree with no workflow fails
# rather than passes.
#
# The first cases run over a copy of this repository's own .github and of the scripts its steps
# run: unplanted it passes, with one unguarded step planted it fails naming that step, and with
# the browser shard's legs step put back unguarded it fails naming the bazel test of the script it
# runs. The rest run over fixture trees; the reader's forms that run no command are each run under
# bash too.
#
# Run from anywhere: .github/scripts/check-log-guard.test.sh
# CI runs it as //.github/scripts:check_log_guard_test, in a shard job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# run_check <root>: runs the check in <root>, leaving its output in $out and its exit in $status.
run_check() {
  status=0
  out=$("$1/.github/scripts/check-log-guard.sh" 2>&1) || status=$?
}

# fixture <name> <workflow run: body> [<allow rows>]: a tree holding the check (whose Python reads
# its modules from beside the file the link leads to), the guard library a step sources (a script
# the check reads, so a step that sources it names a file), one workflow whose one step runs the
# body, and an allow list of the rows given.
fixture() {
  local root="$work/$1"
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/actions"
  ln -s "$script_dir/check-log-guard.sh" "$root/.github/scripts/check-log-guard.sh"
  ln -s "$script_dir/ci-log-guard.sh" "$root/.github/scripts/ci-log-guard.sh"
  {
    printf 'on: push\njobs:\n  app:\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Fetch\n        run: |\n'
    # shellcheck disable=SC2001 # every line of a multi-line body
    sed 's/^/          /' <<<"$2"
  } >"$root/.github/workflows/app.yaml"
  printf '# rows\n%s' "${3:-}" >"$root/.github/log-guard-allow.tsv"
  echo "$root"
}

echo "case: this repository's own tree passes, and an unguarded step planted in it fails by name"
repo=$(cd "$script_dir/../.." && pwd)
# copy_repo <dir>: this repository's .github and every other script the check reads, as the
# check's own `scripts` mode lists them, into <dir>: a copy of one template, made once.
template="$work/repo-template"
mkdir -p "$template"
cp -r "$repo/.github" "$template/"
listed=$(cd "$repo" && .github/scripts/check-log-guard.sh scripts)
while IFS= read -r script; do
  (cd "$repo" && cp --parents -- "$script" "$template")
done <<<"$listed"
copy_repo() {
  mkdir -p "$1"
  cp -a "$template/." "$1/"
}
copy_repo "$work/repo"
run_check "$work/repo"
check "the tree as it is passes" "$(is "$status" 0)"
# The one case that holds this repository's own tree: when it fails, the reason is the check's.
[ "$status" = 0 ] || printf '%s\n' "$out"
check "and says how many commands it read" "$(contains "$out" 'unguarded network commands, every one on')"
check "and that it read the scripts the steps run" "$(contains "$out" ' files and [1-9][0-9]* scripts, ')"
check "and that every script name no file answers is on the reviewed list" \
  "$(contains "$out" ' and [0-9][0-9]* script names no file of this repository answers not read, every one on .github/log-guard-unread.tsv$')"
cat >>"$work/repo/.github/workflows/workflow-files.yaml" <<'YAML'
  planted:
    runs-on: ubuntu-24.04
    steps:
      - name: Planted test step
        run: go test ./...
YAML
run_check "$work/repo"
check "a planted go test outside the guard fails" "$(is "$status" 1)"
check "naming the file, the job, the step and the command" \
  "$(contains "$out" '::error file=.github/workflows/workflow-files.yaml::job planted step "Planted test step" runs .go test ./....')"

# The command this check sees only through the scripts a step runs: dispatch-browser.yaml's shard
# job runs dispatch-browser-run-legs.sh, whose `bazel test` prints each failed target's test log.
# Guarded, the step reads no script; put back unguarded, the script's Bazel command fails.
echo "case: the browser shard's legs step put back unguarded fails naming its script's bazel test"
copy_repo "$work/repo-legs"
legs_file="$work/repo-legs/.github/workflows/dispatch-browser.yaml"
guarded='          ci_log_guard .github/scripts/dispatch-browser-run-legs.sh x86-64-browser-full "$RUNNER_TEMP/kept"'
check "the copy holds the guarded legs step once" "$(is "$(grep -c -x -F -- "$guarded" "$legs_file")" 1)"
python3 - "$legs_file" "$guarded" <<'PY'
import sys
path, guarded = sys.argv[1:]
text = open(path).read()
open(path, "w").write(text.replace(guarded + "\n", guarded.replace("ci_log_guard ", "", 1) + "\n", 1))
PY
run_check "$work/repo-legs"
check "fails" "$(is "$status" 1)"
check "naming the script, the step that runs it and the bazel test" \
  "$(contains "$out" '^::error file=.github/scripts/dispatch-browser-run-legs.sh::the script .github/scripts/dispatch-browser-run-legs.sh (job shard step "Browser-test dispatch dashboard (shard [^"]*" of .github/workflows/dispatch-browser.yaml runs it) runs .bazel test [^`]*., a bazel command')"
check "and counts that one command" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"

# Two scripts CI runs that the check read only once it read the paths this repository's scripts
# name each other by (`"$(dirname "${BASH_SOURCE[0]}")/…"`, `"$script_dir/…"`): runner-shutdown.sh,
# which ci-ok.sh sources, and post-check-run.sh, which ci-ok-report.sh runs.
for planted in runner-shutdown.sh post-check-run.sh; do
  echo "case: a git fetch planted in $planted fails by name"
  copy_repo "$work/repo-$planted"
  printf '\ngit fetch origin main\n' >>"$work/repo-$planted/.github/scripts/$planted"
  run_check "$work/repo-$planted"
  check "fails" "$(is "$status" 1)"
  check "naming the script and the fetch" \
    "$(contains "$out" "^::error file=.github/scripts/$planted::the script .github/scripts/$planted (job [^ ]* step \"[^\"]*\" of [^ ]* runs it) runs .git fetch origin main., a git command")"
  check "and counts that one problem" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"
done

# A script is the first word of a command the step does not route, read through an interpreter,
# a runner or `.`, from the repository root ($GITHUB_WORKSPACE, ${{ github.workspace }}), the step's
# working directory, or a composite action's own ($GITHUB_ACTION_PATH); a script it runs is read
# too, and a script run under the guard is not.
echo "case: each script a step runs, and each script such a script runs, is read as a step is"
root=$(fixture scripts "$(cat <<'SH'
.github/scripts/fetch.sh
bash scripts/by-interpreter.sh
"$GITHUB_WORKSPACE/scripts/by-workspace.sh" x
timeout 60 ./scripts/behind-runner.sh
. scripts/sourced.sh
${{ github.workspace }}/scripts/by-expression.sh
ci_log_guard scripts/guarded-whole.sh
SH
)")
mkdir -p "$root/scripts" "$root/sub" "$root/.github/actions/act"
printf '#!/usr/bin/env bash\ngit fetch origin main\nscripts/nested.sh\n' >"$root/.github/scripts/fetch.sh"
printf 'curl -sS https://example.com/a\n' >"$root/scripts/by-interpreter.sh"
printf 'gh api repos/o/r\n' >"$root/scripts/by-workspace.sh"
printf 'go build ./x\n' >"$root/scripts/behind-runner.sh"
printf 'docker pull ghcr.io/o/i\n' >"$root/scripts/sourced.sh"
printf 'crane copy a b\n' >"$root/scripts/by-expression.sh"
printf 'go vet ./...\n' >"$root/scripts/guarded-whole.sh"
printf '#!/bin/sh\ngo test ./...\n' >"$root/scripts/nested.sh"
printf 'sudo apt-get install -y x\n' >"$root/sub/tool.sh"
printf 'npm install\n' >"$root/.github/scripts/action-script.sh"
printf 'on: push\njobs:\n  wd:\n    runs-on: ubuntu-24.04\n    steps:\n      - name: Tool\n        working-directory: sub\n        run: ./tool.sh\n' \
  >"$root/.github/workflows/wd.yaml"
printf 'runs:\n  using: composite\n  steps:\n    - name: Run\n      shell: bash\n      run: "\\"$GITHUB_ACTION_PATH/../../scripts/action-script.sh\\""\n' \
  >"$root/.github/actions/act/action.yml"
run_check "$root"
check "fails" "$(is "$status" 1)"
by_fetch='(job app step "Fetch" of .github/workflows/app.yaml runs it)'
for found in ".github/scripts/fetch.sh $by_fetch runs .git fetch origin main." \
  "scripts/nested.sh $by_fetch runs .go test ./..." \
  "scripts/by-interpreter.sh $by_fetch runs .curl -sS https://example.com/a." \
  "scripts/by-workspace.sh $by_fetch runs .gh api repos/o/r." \
  "scripts/behind-runner.sh $by_fetch runs .go build ./x." \
  "scripts/sourced.sh $by_fetch runs .docker pull ghcr.io/o/i." \
  "scripts/by-expression.sh $by_fetch runs .crane copy a b." \
  'sub/tool.sh (job wd step "Tool" of .github/workflows/wd.yaml runs it) runs .sudo apt-get install -y x.' \
  '.github/scripts/action-script.sh (job - step "Run" of .github/actions/act/action.yml runs it) runs .npm install.'; do
  check "names \`${found%% *}\`" "$(contains "$out" "::the script $found")"
done
check "reads no script the step runs under the guard" "$(is "$(contains "$out" 'guarded-whole')" false)"
check "and counts nine problems" "$(contains "$out" '^::error::check-log-guard: 9 problem(s)$')"

# A path after a variable or a substitution is read from the script's own directory, else from
# each directory above it; a variable set to a directory under another is read through it; a
# relative path after a literal `cd` is read from where the cd went. A script a harness writes at
# run time is no file of the tree, and is counted as not read, not refused.
echo "case: the paths this repository's scripts name each other by are read"
root=$(fixture siblings '.github/scripts/top.sh')
mkdir -p "$root/.github/scripts/sub" "$root/scripts" "$root/sub2"
cat >"$root/.github/scripts/top.sh" <<'SH'
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
"$script_dir/by-variable.sh"
bash "$(dirname "$0")/by-dirname.sh"
. "$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/scripts/by-root.sh"
readonly drivers="${script_dir}/sub"
"${drivers}/by-subdir.sh"
cd sub2 && ./after-cd.sh
SH
printf 'git fetch origin main\n' >"$root/.github/scripts/by-variable.sh"
printf 'curl -sS https://example.com/a\n' >"$root/.github/scripts/by-dirname.sh"
printf 'gh api repos/o/r\n' >"$root/scripts/by-root.sh"
printf 'go build ./x\n' >"$root/.github/scripts/sub/by-subdir.sh"
printf 'docker pull ghcr.io/o/i\n' >"$root/sub2/after-cd.sh"
run_check "$root"
check "fails" "$(is "$status" 1)"
for found in ".github/scripts/by-variable.sh $by_fetch runs .git fetch origin main." \
  ".github/scripts/by-dirname.sh $by_fetch runs .curl -sS https://example.com/a." \
  "scripts/by-root.sh $by_fetch runs .gh api repos/o/r." \
  ".github/scripts/sub/by-subdir.sh $by_fetch runs .go build ./x." \
  "sub2/after-cd.sh $by_fetch runs .docker pull ghcr.io/o/i."; do
  check "names \`${found%% *}\`" "$(contains "$out" "::the script $found")"
done
check "and counts five problems" "$(contains "$out" '^::error::check-log-guard: 5 problem(s)$')"
# A script a step writes at run time is no file of the tree. Unlisted, it fails by name, so a
# script the walk stops finding cannot pass unread; listed with its reason, it passes and is
# counted; and a listed name the check now reads, or one no step holds, fails as a stale row.
echo "case: a script name no file answers fails unless the unread list names it, and a stale row fails"
root=$(fixture made-at-run-time "$(printf '%s\n' 'work=$(mktemp -d)' '"$work/made.sh"')")
run_check "$root"
check "unlisted, it fails" "$(is "$status" 1)"
check "naming the file and the word" \
  "$(contains "$out" '^::error file=.github/workflows/app.yaml::.github/workflows/app.yaml runs .\$work/made.sh., a script no file of this repository answers')"
check "and counts that one problem" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"
check "which \`unresolved\` lists" \
  "$(contains "$("$root/.github/scripts/check-log-guard.sh" unresolved 2>&1)" $'^.github/workflows/app.yaml\t\\$work/made.sh$')"
printf '# rows\n.github/workflows/app.yaml\t$work/made.sh\tthe step writes it at run time\n' >"$root/.github/log-guard-unread.tsv"
run_check "$root"
check "listed with its reason, it passes" "$(is "$status" 0)"
check "counted as one name on the list" \
  "$(contains "$out" ' and 1 script names no file of this repository answers not read, every one on')"
printf '# rows\n.github/workflows/app.yaml\t$work/made.sh\t\n' >"$root/.github/log-guard-unread.tsv"
run_check "$root"
check "a row with no reason fails" "$(contains "$out" '^::error file=.github/log-guard-unread.tsv,line=2::row 2 is not file, script name and a reason')"
mkdir -p "$root/scripts"
printf 'echo made\n' >"$root/scripts/made.sh"
printf '# rows\n.github/workflows/app.yaml\tscripts/made.sh\tit used to be written at run time\n' >"$root/.github/log-guard-unread.tsv"
sed -i 's|"\$work/made.sh"|scripts/made.sh|' "$root/.github/workflows/app.yaml"
run_check "$root"
check "a listed name the check now reads fails" "$(is "$status" 1)"
check "naming the row" \
  "$(contains "$out" '^::error file=.github/log-guard-unread.tsv,line=2::row 2 names .scripts/made.sh. in .github/workflows/app.yaml, and no script name there now goes unread')"

# Two ways a script went unread: env handed an expansion of many words
# before the shell that runs it (`env "${unset_inputs[@]}" … bash x.sh`, as the airlock check's
# test runs it), and a literal path a script names from a directory above its own after
# `cd "$(dirname "$0")/.."` (`. scripts/compose-refusal.sh`, as the deploy script for Dispatch
# names it). Each script is read, and its client named.
echo "case: a script behind env and an expansion, and one named from above the script's own directory"
root=$(fixture env-and-parent "$(printf '%s\n' 'inputs=(-u A)' 'env "${inputs[@]}" PATH=/bin "$@" bash scripts/deep/run.sh')")
mkdir -p "$root/scripts/deep" "$root/scripts/lib"
printf 'cd "$(dirname "$0")/.."\n. lib/helper.sh\n' >"$root/scripts/deep/run.sh"
printf 'curl -sS https://example.com/helper\n' >"$root/scripts/lib/helper.sh"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the client of the script the parent path names" \
  "$(contains "$out" '::the script scripts/lib/helper.sh .* runs .curl -sS https://example.com/helper.')"
check "and counts that one problem" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"

echo "case: a client behind flock, ionice, setsid or unshare fails by name"
root=$(fixture more-runners "$(cat <<'SH'
flock x git fetch origin main
ionice -c 3 git fetch origin a
setsid git fetch origin b
unshare --user -w /tmp git fetch origin c
flock -w 5 x -c 'curl -sS https://example.com/e'
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
for found in 'flock x git fetch origin main' 'ionice -c 3 git fetch origin a' 'setsid git fetch origin b' \
  'unshare --user -w /tmp git fetch origin c'; do
  check "names \`$found\`" "$(contains "$out" "step \"Fetch\" runs \`$found\`")"
done
check "reads flock's -c string" "$(contains "$out" 'step "Fetch" runs .flock -w 5 x -c curl -sS https://example.com/e.')"
check "and counts five problems" "$(contains "$out" '^::error::check-log-guard: 5 problem(s)$')"

echo "case: a stderr guard after an ANSI-C string holding an escaped quote fails by name"
root=$(fixture ansi-c "$(printf '%s\n' "v=\$'it\\'s'; ci_log_guard_stderr gh api repos/o/x")")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the call" "$(contains "$out" 'ci_log_guard_stderr gh api repos/o/x.: ci_log_guard_stderr blocks only stderr')"

echo "case: a row naming a script allows its command, and a row naming a client the script runs not fails"
root=$(fixture script-rows '.github/scripts/fetch.sh' \
  "$(printf '.github/scripts/fetch.sh\t-\t-\tgit\tit fetches a repository the job made on disk\n.github/scripts/fetch.sh\t-\t-\tcurl\tits curl is gone')")
printf 'git fetch origin main\n' >"$root/.github/scripts/fetch.sh"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the row of the client the script does not run" \
  "$(contains "$out" 'row 3 names the script .github/scripts/fetch.sh running curl unguarded, and no script a step runs does: remove the row')"
check "and nothing else" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"

# The reader's forms, each proved against bash: the body runs under bash with a stand-in for each
# client on PATH that logs its name, and the check names exactly the clients bash ran. An ANSI-C
# string, a word after a `$(…)`, a case pattern, a quoted here-document's body, the name of a
# function `()` defines and arithmetic's `<<` run nothing; the command inside the case item does,
# and so does `command curl`, which skips the function. A here-document a shell reads as its
# script runs its lines, whether the shell stands before the `<<` or after a pipe, behind a runner
# or given /dev/stdin, and an unquoted one's substitutions run, as do arithmetic's. An array's
# values end at the first unquoted `)`, and a process substitution among them runs. A
# ci_log_guard_stderr call in a string that a line before opened is text, and one after the string
# closes is a call.
echo "case: the forms that run no command read as none, and those that run one as one, as bash runs them"
cat >"$work/forms.sh" <<'SH'
trap 'v1=(true)' USR1
v1+=(curl -sS https://example.com/V)
"${v1[@]}"
bash -c 'v2=(true)'
v2+=(curl -sS https://example.com/W)
"${v2[@]}"
( bash -c 'v3=(true)' )
v3+=(curl -sS https://example.com/X)
"${v3[@]}"
fv4() { eval 'v4=(true)'; }
v4+=(curl -sS https://example.com/Y)
"${v4[@]}"
if false; then eval 'v5=(true)'; fi
v5+=(curl -sS https://example.com/Z)
"${v5[@]}"
shopt -s expand_aliases
alias zz0='curl -sS https://example.com/0'
trap 'alias zz0=true' USR1
zz0
alias zz1='curl -sS https://example.com/1'
bash -c 'alias zz1=true'
zz1
alias zz2='curl -sS https://example.com/2'
if false; then eval 'alias zz2=true'; fi
zz2
case x in "$(echo $(echo y)#)") : ;; esac
curl -sS https://example.com/3
case x in "$(cat <(echo a)#)") : ;; esac
curl -sS https://example.com/4
bash -c 'FOO=1 curl -sS https://example.com/E'
eval 'if curl -sS https://example.com/F; then :; fi'
( trap 'X=1 command curl -sS https://example.com/G' EXIT )
bash -c '! curl -sS https://example.com/H'
bash -c '{ curl -sS https://example.com/I; }'
eval 'while ! curl -sS https://example.com/J; do :; done'
sh -c 'GOFLAGS=-mod=mod go test ./...'
bash -c 'ci_log_guard curl -sS https://example.com/routed-in-string'
b2=(curl -sS https://example.com/K)
eval "eval '\"\${b2[@]}\"'"
eval 'a1=(curl -sS https://example.com/L)'
"${a1[@]}"
eval "a2=(curl -sS https://example.com/M)"
"${a2[@]}"
eval 'declare -a a3=(curl -sS https://example.com/N)'
"${a3[@]}"
eval 'a4=(curl -sS https://example.com/O)'
f4() { "${a4[@]}"; }
f4
bash -c 'eval "a5=(curl -sS https://example.com/P)"; "${a5[@]}"'
case x in "$(: # )
curl -sS https://example.com/Q)") : ;; esac
case "" in "$(: # "
)") curl -sS https://example.com/R ;; esac
(( $(: # )
curl -sS https://example.com/S; echo 1)))
env "${@:2}" curl -sS https://example.com/T
a6=()
env "${a6[@]:0}" curl -sS https://example.com/U
x=$(cat <<'EOF'
hello
EOF )
curl -sS https://example.com/y
y=$(cat <<'EOF'
hello
EOF	)
curl -sS https://example.com/z
z=`cat <<'EOF'
hello
EOF`
curl -sS https://example.com/A
b=(curl -sS https://example.com/B)
eval '"${b[@]}"'
((echo "))"; curl -sS https://example.com/C) || true)
case x in "$(echo ")"; curl -sS https://example.com/D)") : ;; esac
a=(curl -sS https://example.com/k)
"${a[@]}"
coproc curl -sS https://example.com/l
wait
coproc C { curl -sS https://example.com/m; }
wait
trap 'command curl -sS https://example.com/n' EXIT
function f { curl -sS https://example.com/o; }
f
bash <<< 'curl -sS https://example.com/p'
echo 'curl -sS https://example.com/q' | bash
cat <<'EOT' | xargs -I{} bash -c '{}'
curl -sS https://example.com/r
EOT
shopt -s expand_aliases
alias c='curl -sS'
c https://example.com/s
$'\x63url' -sS https://example.com/t
((curl -sS https://example.com/u) || true)
case x in "$(curl -sS https://example.com/v)") : ;; esac
args=()
env "${args[@]}" bash <<'EOT'
curl -sS https://example.com/w
EOT
env -S 'curl -sS https://example.com/x'
files=(<(curl -sS https://example.com/e))
wait $!
x=("(")
curl -sS https://example.com/f
# )
v=$'curl -sS https://example.com/a \' still quoted'
v=curl
echo "$(printf x)" gh api repos/o/r
case "$v" in
  curl | jq) gh api repos/o/s ;;
  *) ;;
esac
cat <<'EOF' >/dev/null
curl -sS https://example.com/b
EOF
curl() { echo "the function named curl"; }
n=$(( 1 << 2 ))
msg="a string a line opens
ci_log_guard_stderr gh api repos/o/t" ; ci_log_guard_stderr gh api repos/o/u
command curl -sS https://example.com/c
bash <<'EOT'
curl -sS https://example.com/d
EOT
cat <<EOF >/dev/null
$(gh api repos/o/v)
EOF
cat <<'EOF' >/dev/null
$(gh api repos/o/w)
EOF
n=$(( $(jq -n 1) + 1 ))
cat <<'EOT' | bash
curl -sS https://example.com/g
EOT
bash /dev/stdin <<'EOT'
curl -sS https://example.com/h
EOT
setsid bash <<'EOT'
curl -sS https://example.com/i
EOT
timeout --signal KILL 5m bash <<'EOT'
curl -sS https://example.com/j
EOT
SH
mkdir -p "$work/bin"
for client in curl gh jq go; do
  printf '#!/bin/sh\necho %s >>"%s/ran"\n' "$client" "$work" >"$work/bin/$client"
  chmod +x "$work/bin/$client"
done
: >"$work/ran"
(cd "$work" && PATH="$work/bin:$PATH" bash -c ". '$script_dir/ci-log-guard.sh'; . ./forms.sh" >/dev/null 2>&1)
check "bash runs curl fifty-five times, go once, gh three times and jq once" \
  "$(is "$(sort "$work/ran" | uniq -c | tr -s ' \n' ' ')" " 55 curl 3 gh 1 go 1 jq ")"
root=$(fixture forms "$(cat "$work/forms.sh")")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the case item's gh" "$(contains "$out" 'step "Fetch" runs .gh api repos/o/s.')"
check "names the command curl" "$(contains "$out" 'step "Fetch" runs .command curl -sS https://example.com/c.')"
check "names the curl of the body bash reads" "$(contains "$out" 'step "Fetch" runs .curl -sS https://example.com/d.')"
check "names the gh of the unquoted body's substitution" "$(contains "$out" 'step "Fetch" runs .gh api repos/o/v.')"
check "and not the quoted body's" "$(is "$(contains "$out" 'repos/o/w')" false)"
# e to 4: each a command word a shell builds rather than one written, or text a reader can
# miscount before one: an array, a coprocess, a trap, a one-line function, a here-string, a piped
# echo, xargs -I, an alias, an ANSI-C escape, two subshells, a case pattern, env with an expansion
# of many words, env -S; a body ended by `EOF )`, `EOF<tab>)` or a backtick close, an array set
# outside an eval string and run inside it, and a quoted paren in `((` and in a case pattern's
# substitution; a client behind an assignment or a keyword in a `-c`, eval or trap string, an array
# used in an eval inside an eval, an array an eval or a `bash -c` string assigns and the text after
# it runs, a `#` comment inside a `$(…)` in a case pattern or in arithmetic, and env handed a
# slice; an array a decoy assignment bash never runs might shadow, then appended to; an alias a
# decoy definition bash never runs might shadow; and a `#` after the `)` of a nested substitution,
# which continues the word.
for form in e f g h i j k l m n o p q r s t u v w x y z A B C D E F G H I J K L M N O P Q R S T U V W X Y Z 0 1 2 3 4; do
  check "names the curl of form $form" "$(contains "$out" "step \"Fetch\" runs .[^\`]*https://example.com/$form.")"
done
check "names the stderr guard after the string, and not the one inside it" \
  "$(contains "$out" 'runs .ci_log_guard_stderr gh api repos/o/t" ; ci_log_guard_stderr gh api repos/o/u.: ci_log_guard_stderr blocks only stderr')"
check "names the go behind an assignment in a sh -c string" \
  "$(contains "$out" 'step "Fetch" runs .go test \./\.\.\.., a go command')"
check "and not the curl a string runs under ci_log_guard" "$(is "$(contains "$out" 'routed-in-string')" false)"
check "and nothing else" "$(contains "$out" '^::error::check-log-guard: 59 problem(s)$')"

# The generated forms: shell_reader_forms.py crosses contexts with payloads, runs each form under
# bash with a recording stand-in, and holds the three readers to what bash ran: a form bash runs
# and a reader misses fails unless .github/shell-reader-misses.tsv lists it. The control is a copy
# of the reader with its `+=` rule for an appended array taken back out: the generator, run over the
# forms of that payload alone (--only), names them.
echo "case: the generated forms, run under bash, are read by the three readers or listed as known limits"
gen_status=0
gen_out=$(cd "$repo" && python3 .github/scripts/shell_reader_forms.py 2>&1) || gen_status=$?
check "the generator passes" "$(is "$gen_status" 0)"
[ "$gen_status" = 0 ] || printf '%s\n' "$gen_out"
check "and says how many forms it ran and found" \
  "$(contains "$gen_out" '^shell_reader_forms: [0-9]* forms, [0-9]* texts for 3 readers; bash runs the client in [1-9][0-9]* (release), [1-9][0-9]* (guard) and [1-9][0-9]* (stderr, .*); 0 regression(s); [0-9]* missed by this tree, 0 of them unlisted; ')"
# The stderr reader reads by the line and knows no control flow, so it names a loose call in some
# forms where bash keeps the client's stdout in: an uncalled function, `if false`, a trap that
# never fires, a multi-line substitution, a function `timeout` or another runner cannot run, and
# a non-arithmetic `$((` derailer. Each family may name no more than it did when its bound was set
# (base 261, nonarithmetic 48 and path 602 of 3944 forms): a change that makes it refuse more
# correct steps fails here, and a change to a family's forms resets that family's bound to what it
# then names, so a rise in one cannot hide behind a fall in another.
for bound in base:261 nonarithmetic:48 path:602; do
  name=${bound%%:*}
  most=${bound#*:}
  over=$(printf '%s\n' "$gen_out" | sed -n "s/.* by family: .*\\b$name \\([0-9]*\\).*/\\1/p")
  check "and the stderr reader over-reads in no more than $most forms of the $name family" \
    "$([ -n "$over" ] && [ "$over" -le "$most" ] && echo true || echo "false: $over")"
done
mkdir -p "$work/gen-control/scripts"
cp "$script_dir/shell_reader_forms.py" "$script_dir/check-log-guard.sh" "$script_dir/shell_pairs.py" \
  "$script_dir/check-release-credentials.sh" "$script_dir/ci-log-guard.sh" "$script_dir/workflow_paths.py" \
  "$work/gen-control/scripts/"
cp "$repo/.github/shell-reader-misses.tsv" "$work/gen-control/"
python3 - "$script_dir/shell_commands.py" "$work/gen-control/scripts/shell_commands.py" <<'PY'
import sys
text = open(sys.argv[1]).read()
rule = "            if self.words not in lists:\n                lists.append(list(self.words))\n"
assert text.count(rule) == 1, "the += rule is not there once"
open(sys.argv[2], "w").write(text.replace(rule, "            if not append and self.words not in lists:\n                lists.append(list(self.words))\n"))
PY
gen_status=0
gen_out=$(python3 "$work/gen-control/scripts/shell_reader_forms.py" --only '*/array-appended-after-decoy' 2>&1) || gen_status=$?
check "control: with the += rule taken out, the generator fails" "$(is "$gen_status" 1)"
check "naming a form an appended array after a decoy runs, which the log guard then misses" \
  "$(contains "$gen_out" '^UNLISTED if-false/array-appended-after-decoy .guard.')"
# A control nobody has seen fail is not a control. Run the narrowed copy as the tree and the full
# reader as --base: the full base finds the appended-array form the narrowed copy misses, so the
# run must name a REGRESSION and exit 1. This proves --base compares the two readers, not one with
# itself, as a cached import of the tree's own reader would make it do, printing 0 regressions.
gen_base_status=0
gen_base_out=$(python3 "$work/gen-control/scripts/shell_reader_forms.py" --base "$script_dir" --only '*/array-appended-after-decoy' 2>&1) || gen_base_status=$?
check "control: the narrowed copy against the full reader as --base names a regression" \
  "$(contains "$gen_base_out" '^REGRESSION if-false/array-appended-after-decoy .guard.: bash runs the client and the base')"
check "control: and that --base run fails" "$(is "$gen_base_status" 1)"

echo "case: each routed form passes"
root=$(fixture routed "$(cat <<'SH'
. .github/scripts/ci-log-guard.sh
ci_log_guard go test ./...
GOOS=darwin ci_log_guard go vet ./...
v=$(ci_log_guard_stderr gh api repos/o/r)
set -o pipefail
{ go list ./... | xargs go test; } 2>&1 | ci_log_guard cat
bun install --frozen-lockfile
git status
echo "go test is what runs"
# curl https://example.com
SH
)")
run_check "$root"
check "passes" "$(is "$status" 0)"
check "and reads no command as unguarded" "$(contains "$out" ' 0 unguarded network commands')"

echo "case: each unguarded form fails by name"
root=$(fixture unrouted "$(cat <<'SH'
GOOS=linux go build ./cmd/x
v=$(gh api repos/o/r)
sudo apt-get install -y zsh
bunx playwright install chromium
npx playwright test
git fetch origin main
sh -c 'curl -sS https://example.com'
docker pull ghcr.io/o/i
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
for found in 'go build ./cmd/x' 'gh api repos/o/r' 'sudo apt-get install -y zsh' 'bunx playwright install chromium' \
  'npx playwright test' 'git fetch origin main' 'curl -sS https://example.com' 'docker pull ghcr.io/o/i'; do
  check "names \`$found\`" "$(contains "$out" "step \"Fetch\" runs \`$found\`")"
done
check "and counts eight problems" "$(contains "$out" '^::error::check-log-guard: 8 problem(s)$')"

# The forms the check once passed: a client behind a command that runs it with options
# of its own (their values must not be read as the client), behind find's -execdir, between two
# brace groups on one line, and a ci_log_guard_stderr whose stdout goes to the log.
echo "case: each client behind a runner, a find, between two groups, or a loose stderr guard fails by name"
root=$(fixture runners "$(cat <<'SH'
nice -n 10 go test ./...
timeout -s KILL 5m go test ./a
xargs -n 1 go test
sudo -u runner apt-get install -y zsh
env -i PATH=/usr/bin go build ./x
command go build ./y
find . -name go.mod -execdir go build ./... \;
{ true; }; curl -sS https://example.com/x; { true; } 2>&1 | ci_log_guard cat
ci_log_guard_stderr gh api repos/o/r
command -v go
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
for found in 'nice -n 10 go test ./...' 'timeout -s KILL 5m go test ./a' 'xargs -n 1 go test' \
  'sudo -u runner apt-get install -y zsh' 'env -i PATH=/usr/bin go build ./x' 'command go build ./y' \
  'find . -name go.mod -execdir go build ./... ;' 'curl -sS https://example.com/x'; do
  check "names \`$found\`" "$(contains "$out" "step \"Fetch\" runs \`$found\`")"
done
check "names the stderr guard whose stdout reaches the log" \
  "$(contains "$out" 'step "Fetch" runs .ci_log_guard_stderr gh api repos/o/r.: ci_log_guard_stderr blocks only stderr')"
check "reads \`command -v go\` as no client, and counts nine problems" \
  "$(contains "$out" '^::error::check-log-guard: 9 problem(s)$')"

# A ci_log_guard_stderr is judged by its own command: a redirection of
# another command on its line, or a `$(` closed before it, does not capture its stdout. A shell's
# -c script behind a runner, gh-read.sh's gh_wait_reset and `time -p` are read through.
echo "case: a stderr guard judged by its own command, and a client behind a runner's shell, fail by name"
root=$(fixture own-command "$(cat <<'SH'
ci_log_guard_stderr gh api repos/o/a || { echo "::error::x" >&2; exit 1; }
ci_log_guard_stderr gh api repos/o/b; echo ok >&2
ci_log_guard_stderr gh api repos/o/c && echo done > out.txt
v=$(date); ci_log_guard_stderr gh api repos/o/d
x=$(ci_log_guard_stderr gh api repos/o/e); ci_log_guard_stderr gh api repos/o/f
timeout 600 bash -c 'go test ./a'
sudo sh -c 'apt-get install -y x'
xargs -I{} sh -c 'go test {}'
find . -exec sh -c 'go vet ./...' \;
time -p go test ./b
gh_wait_reset --stderr err.txt gh api repos/o/g
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
for found in 'gh api repos/o/a' 'gh api repos/o/b' 'gh api repos/o/c' 'gh api repos/o/d' 'gh api repos/o/f'; do
  check "names the uncaptured stderr guard of \`$found\`" \
    "$(contains "$out" "runs .[^\`]*ci_log_guard_stderr ${found}[^\`]*.: ci_log_guard_stderr blocks only stderr")"
done
check "reads the captured call of its line as captured" \
  "$(is "$(grep -c 'ci_log_guard_stderr blocks only stderr' <<<"$out")" 5)"
for found in "timeout 600 bash -c go test ./a" "sudo sh -c apt-get install -y x" "xargs -I{} sh -c go test {}" \
  "find . -exec sh -c go vet ./... ;" "time -p go test ./b" "gh_wait_reset --stderr err.txt gh api repos/o/g"; do
  check "names \`$found\`" "$(contains "$out" "step \"Fetch\" runs \`$found\`")"
done

echo "case: a stderr guard whose own command captures or redirects its stdout passes"
root=$(fixture own-command-safe "$(cat <<'SH'
ci_log_guard_stderr gh api repos/o/a >&2 || { echo "::error::x" >&2; exit 1; }
v=$(ci_log_guard_stderr gh api repos/o/b) || exit 1
ci_log_guard_stderr gh api repos/o/c > out.json 2>/dev/null
ci_log_guard_stderr gh api repos/o/d &> both.txt
ci_log_guard_stderr gh api repos/o/e 2>&1 >&2
{ ci_log_guard_stderr gh api repos/o/p; } > out.json
( ci_log_guard_stderr gh api repos/o/q ) > out.json
ci_log_guard_stderr gh api repos/o/r | jq . > out.json
ci_log_guard_stderr gh api repos/o/t | sort >> sorted.txt 2>/dev/null
v="$(ci_log_guard_stderr gh api repos/o/s)"
SH
)")
run_check "$root"
check "passes" "$(is "$status" 0)"

# gh-read.sh's gh_read and gh_wait_reset print every run's stderr inside a block of their own, so a
# call of either is routed, and is held to its stdout as a ci_log_guard_stderr call is. With
# --stderr <file>, the words of the run the helper ends on go to the file bare, so such a call is
# read through the helper as running its client.
echo "case: a gh-read.sh call whose stdout is captured or kept out of the log passes"
root=$(fixture gh-read-captured "$(cat <<'SH'
v=$(gh_read gh api repos/o/a)
gh_wait_reset gh api repos/o/b >&2
gh_wait_reset gh cache delete c > /dev/null
if ! gh_read gh api repos/o/d > out.json; then exit 1; fi
SH
)")
run_check "$root"
check "passes" "$(is "$status" 0)"
check "and reads no command as unguarded" "$(contains "$out" ' 0 unguarded network commands')"

echo "case: a gh_wait_reset --stderr call is read as running its client, and fails naming it"
root=$(fixture gh-read-stderr-file 'v=$(gh_wait_reset --stderr err.txt gh api repos/o/e)')
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the call as a gh command" \
  "$(contains "$out" 'step "Fetch" runs .gh_wait_reset --stderr err.txt gh api repos/o/e., a gh command')"
check "and counts that one problem" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"

echo "case: a gh-read.sh call whose stdout reaches the log fails by name"
root=$(fixture gh-read-loose "$(cat <<'SH'
gh_read gh api repos/o/f
gh_wait_reset gh api repos/o/g | sort >&2
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the gh_read call" "$(contains "$out" 'step "Fetch" runs .gh_read gh api repos/o/f.: gh_read blocks only stderr')"
check "naming the gh_wait_reset call piped to the log" \
  "$(contains "$out" 'step "Fetch" runs .gh_wait_reset gh api repos/o/g | sort >&2.: gh_wait_reset blocks only stderr')"
check "and counts those two problems" "$(contains "$out" '^::error::check-log-guard: 2 problem(s)$')"

# release-build-legion.sh runs its go commands through its function for_target, which runs the
# command after the target with that target's environment, so the command is read in its place.
echo "case: a client behind release-build-legion.sh's for_target is read, and a guard there routes it"
root=$(fixture for-target "$(cat <<'SH'
for_target linux/amd64 go -C packages/daemon list ./cmd/legion
for_target "$target" ci_log_guard go -C packages/daemon build ./cmd/legion
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the go list behind it" \
  "$(contains "$out" 'step "Fetch" runs .go -C packages/daemon list ./cmd/legion., a go command')"
check "and counts that one problem, the guarded build none" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"

# ci-results.yaml's reporting line runs its pipeline in the guarded group and records a failure
# after it (`|| status=1`): a plain assignment there runs no command. Any other command after the
# `||` makes the line one the group form does not cover, read as any other line.
echo "case: the guarded group with one assignment after its || is routed, and with a command there is not"
root=$(fixture group-status "$(cat <<'SH'
set -o pipefail
{ go test -json ./x | tee report.jsonl | jq -rj .Output; } 2>&1 | ci_log_guard cat || status=1
SH
)")
run_check "$root"
check "passes" "$(is "$status" 0)"
check "and reads no command as unguarded" "$(contains "$out" ' 0 unguarded network commands')"
root=$(fixture group-command '{ go vet ./y; } 2>&1 | ci_log_guard cat || curl -sS https://example.com/after')
run_check "$root"
check "a command after the || fails" "$(is "$status" 1)"
check "naming the group's go vet and the curl" \
  "$(is "$(contains "$out" 'step "Fetch" runs .go vet ./y., a go command')|$(contains "$out" 'step "Fetch" runs .curl -sS https://example.com/after., a curl command')" 'true|true')"

# A capture opened inside double quotes closes at its own `)`, so a call
# after it on the line is no part of it; a quoted capture holding another, and one split across a
# backslash continuation, close the same way. A comment's `>` redirects nothing, and stdout sent
# into `>(…)` reaches the log through the command there.
echo "case: a call after a quoted capture, after a comment's >, or into >(…), fails by name"
root=$(fixture quoted-capture "$(cat <<'SH'
v="$(date)"; ci_log_guard_stderr gh api repos/o/h
[ -n "$(git rev-parse HEAD)" ] && ci_log_guard_stderr gh api repos/o/i
cd "$(pwd)" && ci_log_guard_stderr gh api repos/o/j
v="$(echo "$(date)")"; ci_log_guard_stderr gh api repos/o/k
v="$(printf '%s' \
  x)"; ci_log_guard_stderr gh api repos/o/l
ci_log_guard_stderr gh api repos/o/m  # stdout -> the log
ci_log_guard_stderr gh api repos/o/n > >(tee out.txt)
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
for found in h i j k l m n; do
  check "names the stderr guard of \`gh api repos/o/$found\`" \
    "$(contains "$out" "runs .[^\`]*ci_log_guard_stderr gh api repos/o/${found}[^\`]*.: ci_log_guard_stderr blocks only stderr")"
done
check "and counts seven problems" "$(contains "$out" '^::error::check-log-guard: 7 problem(s)$')"

# After a pipe the last stage writes after the guard's block
# has closed, so only a file keeps that output out of the log; a stage naming /dev/stderr, a dup to
# a file descriptor and a pipe into ci_log_guard (whose block interleaves with this one under the
# runner's one stop state) all reach it. The shell applies redirections left to right, so the last
# one of stdout decides: a file followed by a dup or /dev/stderr reaches the log too.
echo "case: a call piped into a stage that writes to the log, or into ci_log_guard, fails by name"
root=$(fixture piped "$(cat <<'SH'
ci_log_guard_stderr gh api repos/o/u | sort >&2
ci_log_guard_stderr gh api repos/o/v | tail -n 20 >&2
ci_log_guard_stderr gh api repos/o/w | jq . 1>&2
ci_log_guard_stderr gh api repos/o/x | tee /dev/stderr > out.json
ci_log_guard_stderr gh api repos/o/y | ci_log_guard cat
ci_log_guard_stderr gh api repos/o/z | jq . > /dev/stdout
ci_log_guard_stderr gh api repos/o/A | sort > out.json >&2
ci_log_guard_stderr gh api repos/o/B | sort > out.json 1>&2
ci_log_guard_stderr gh api repos/o/C | sort > out.json > /dev/stderr
ci_log_guard_stderr gh api repos/o/D > out.json >&1
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
for found in u v w x y z A B C D; do
  check "names the stderr guard of \`gh api repos/o/$found\`" \
    "$(contains "$out" "runs .[^\`]*ci_log_guard_stderr gh api repos/o/${found}[^\`]*.: ci_log_guard_stderr blocks only stderr")"
done
check "and counts ten problems" "$(contains "$out" '^::error::check-log-guard: 10 problem(s)$')"

echo "case: the last redirection of stdout decides, so a file after a dup keeps the stdout"
root=$(fixture last-redirect "$(cat <<'SH'
ci_log_guard_stderr gh api repos/o/E | sort >&2 > out.json
ci_log_guard_stderr gh api repos/o/F >&2 > out.json
ci_log_guard_stderr gh api repos/o/G > /dev/stderr 2>/dev/null
SH
)")
run_check "$root"
check "passes" "$(is "$status" 0)"

# A dup of stdout back onto stdout leaves it the log, whether an operator ends it, a blank
# precedes its word or the word is quoted; a `>` inside `${…}` is a word's text, no redirection.
echo "case: a dup back onto stdout, ended by ; spaced or quoted, and a > inside \${…}, keep the call loose"
root=$(fixture dup-to-stdout "$(cat <<'SH'
ci_log_guard_stderr gh api repos/o/H >&1; echo ok >&2
ci_log_guard_stderr gh api repos/o/I >& 1
ci_log_guard_stderr gh api repos/o/J >&"1"
ci_log_guard_stderr gh api repos/o/L ${v:-a>b}
ci_log_guard_stderr gh api repos/o/K >&2; echo ok >&2
ci_log_guard_stderr gh api repos/o/M > "${out:-a.json}"
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
for found in H I J L; do
  check "names the stderr guard of \`gh api repos/o/$found\`" \
    "$(contains "$out" "runs .[^\`]*ci_log_guard_stderr gh api repos/o/${found}[^\`]*.: ci_log_guard_stderr blocks only stderr")"
done
check "and counts four problems, the dup to stderr and the file none" \
  "$(contains "$out" '^::error::check-log-guard: 4 problem(s)$')"

# ci_log_guard and ci_log_guard_stderr are shell functions, so a runner that runs a program cannot
# run one: the two legs below are envoy-go-race's and envoy-go-race-docs' as a merge first wrote
# them, and every leg of both failed with `xargs: ci_log_guard: No such file or directory` and
# `env: 'ci_log_guard': No such file or directory`.
echo "case: a guard behind a runner that runs a program is a step that cannot run, and is refused"
root=$(fixture guard-behind-runner "$(cat <<'SH'
. .github/scripts/ci-log-guard.sh
python3 go_legs.py x 1 5 -race | xargs -r ci_log_guard go test -count=1 -race
python3 go_legs.py x 1 3 -race | xargs -r env GODEBUG=checkfinalizers=1 ci_log_guard race_memory.py go test -json
env FOO=1 ci_log_guard go test ./x
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the leg that hands ci_log_guard to xargs" \
  "$(contains "$out" 'step "Fetch" runs .xargs -r ci_log_guard go test -count=1 -race.: xargs runs a program')"
check "naming the leg that hands it to env behind xargs, by the first runner" \
  "$(contains "$out" 'step "Fetch" runs .xargs -r env GODEBUG=checkfinalizers=1 ci_log_guard race_memory.py go test -json.: xargs runs a program')"
check "naming the guard behind env" "$(contains "$out" 'step "Fetch" runs .env FOO=1 ci_log_guard go test ./x.: env runs a program')"
check "and counts those three problems" "$(contains "$out" '^::error::check-log-guard: 3 problem(s)$')"

echo "case: the same legs guarded in the shell, a guard after time and a lookup of the guard are not refused"
root=$(fixture guard-in-shell "$(cat <<'SH'
. .github/scripts/ci-log-guard.sh
set -o pipefail
{ python3 go_legs.py x 1 5 -race | xargs -r go test -count=1 -race; } 2>&1 | ci_log_guard cat
time ci_log_guard go test ./x
command -v ci_log_guard
SH
)")
run_check "$root"
check "passes" "$(is "$status" 0)"
check "and reads no command as unguarded" "$(contains "$out" ' 0 unguarded network commands')"

# `git remote` reaches a server only where it fetches or asks the remote: `update`, `show`,
# `prune`, `set-head -a`, and `add` with -f or --fetch. `add` alone writes the repository's config.
echo "case: git remote update reaches a server and is refused"
root=$(fixture remote-update 'git remote update')
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming it" "$(contains "$out" 'step "Fetch" runs .git remote update., a git command')"

echo "case: git remote add writes only the repository's config and is not refused"
root=$(fixture remote-add 'git remote add origin https://example.com/o/r.git')
run_check "$root"
check "passes" "$(is "$status" 0)"

echo "case: git remote add -f fetches the new remote at once and is refused"
root=$(fixture remote-add-fetch 'git remote add -f origin https://example.com/o/r.git')
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming it" "$(contains "$out" 'step "Fetch" runs .git remote add -f origin https://example.com/o/r.git., a git command')"

# A runner or a shell is one only by its name or by a path under a
# system directory. After xargs -I, a repository script named bash is its own command, so the
# here-document xargs feeds it is text; /bin/bash there reads each line as its script.
echo "case: a repository script named bash after xargs -I is no shell, and /bin/bash there is one"
root=$(fixture repo-shell-after-xargs "$(cat <<'SH'
cat <<'EOT' | xargs -I{} scripts/bash -c '{}'
curl -sS https://example.com/xargs-repo
EOT
cat <<'EOT' | xargs -I{} /bin/bash -c '{}'
curl -sS https://example.com/xargs-system
EOT
SH
)")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the curl the system shell runs" "$(contains "$out" 'step "Fetch" runs .curl -sS https://example.com/xargs-system., a curl command')"
check "and not the line the repository script is handed" "$(is "$(contains "$out" 'xargs-repo')" false)"
check "and counts that one problem" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"

# The pass that collects a text's arrays and aliases runs on every text,
# not only on one that holds `=(`, `]=` or `alias`. Here an eval assigns the array through an
# ANSI-C escape (`\x3d` is `=`), after the function that runs it, so the text holds none of the
# three, and bash runs curl when the function is called.
echo "case: an array an eval assigns with no =( in the text, run by a function written before it, is read"
printf '%s\n' 'f() { "${a[@]}"; }' "eval \$'a\\x3d(curl -sS https://example.com/no-trigger)'" 'f' >"$work/no-trigger.sh"
: >"$work/ran"
(cd "$work" && PATH="$work/bin:$PATH" bash no-trigger.sh >/dev/null 2>&1)
check "bash runs curl once" "$(is "$(sort "$work/ran" | uniq -c | tr -s ' \n' ' ')" " 1 curl ")"
check "and the text holds none of the three words" \
  "$(is "$(grep -c -e '=(' -e ']=' -e 'alias' "$work/no-trigger.sh" || true)" 0)"
root=$(fixture no-trigger "$(cat "$work/no-trigger.sh")")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the curl the array runs" "$(contains "$out" 'step "Fetch" runs .curl -sS https://example.com/no-trigger., a curl command')"

echo "case: a row with its reason allows its command, and only that one"
root=$(fixture allowed 'docker pull ghcr.io/o/i' \
  "$(printf '.github/workflows/app.yaml\tapp\tFetch\tdocker\tthe image is pulled by digest and its text was probed')")
run_check "$root"
check "passes" "$(is "$status" 0)"

echo "case: a row with no reason fails"
root=$(fixture no-reason 'docker pull ghcr.io/o/i' "$(printf '.github/workflows/app.yaml\tapp\tFetch\tdocker\t')")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the row" "$(contains "$out" 'row 2 is not file, job, step, client and a reason')"

echo "case: a row naming no unguarded command fails"
root=$(fixture stale 'ci_log_guard docker pull ghcr.io/o/i' \
  "$(printf '.github/workflows/app.yaml\tapp\tFetch\tdocker\tpulled by digest')")
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the row and the step" "$(contains "$out" 'row 2 names job app step "Fetch" of .github/workflows/app.yaml running docker unguarded, and no such step does')"

echo "case: a row that names what an earlier row of either list names fails, naming both rows"
root=$(fixture repeated-rows "$(printf '%s\n' 'docker pull ghcr.io/o/i' 'work=$(mktemp -d)' '"$work/made.sh"')" \
  "$(printf '.github/workflows/app.yaml\tapp\tFetch\tdocker\tpulled by digest\n.github/workflows/app.yaml\tapp\tFetch\tdocker\tpulled by digest, again')")
printf '# rows\n.github/workflows/app.yaml\t$work/made.sh\twritten at run time\n.github/workflows/app.yaml\t$work/made.sh\twritten at run time, again\n' \
  >"$root/.github/log-guard-unread.tsv"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the allow list's second row and its first" \
  "$(contains "$out" '^::error file=.github/log-guard-allow.tsv,line=3::row 3 names what row 2 names (.github/workflows/app.yaml, app, Fetch, docker)')"
check "naming the unread list's second row and its first" \
  "$(contains "$out" '^::error file=.github/log-guard-unread.tsv,line=3::row 3 names what row 2 names (.github/workflows/app.yaml, $work/made.sh)')"
check "and counts those two problems" "$(contains "$out" '^::error::check-log-guard: 2 problem(s)$')"

# yaml.safe_load keeps the last copy of a repeated key, so the first job's fetch would go unread.
echo "case: a workflow that repeats a key fails by name rather than reading its last copy"
root=$(fixture repeated-key 'true')
printf 'on: push\njobs:\n  app:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: git fetch origin main\n  app:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: "true"\n' \
  >"$root/.github/workflows/app.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "naming the file and the repeated key" \
  "$(contains "$out" "^::error file=.github/workflows/app.yaml::.github/workflows/app.yaml is not YAML this check can read: .*the mapping key 'app' of line 7 is the key of line 3 again")"
check "and counts that one problem" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"

echo "case: a tree with no workflow fails rather than passes"
root=$(fixture empty 'true')
rm "$root/.github/workflows/app.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "saying it checked nothing" "$(contains "$out" 'read no workflow file and no composite action')"

# Each body is checked through the CLI, not by extracting the embedded Python. The consumer's
# output decides whether a completed capture is safe; a here-string is input, not an assignment.
echo "case: completed captures and input consumers that write to the log are refused"
capture_case=0
while IFS= read -r body; do
  capture_case=$((capture_case + 1))
  root=$(fixture "capture-consumer-$capture_case" "$body")
  run_check "$root"
  check "$body refuses output after the inner guard" "$(is "$status" 1)"
  check "$body names that guard" "$(contains "$out" 'ci_log_guard_stderr blocks only stderr')"
  check "$body counts just that guard" "$(contains "$out" '^::error::check-log-guard: 1 problem(s)$')"
done <<'SH'
printf -- '%s\n' "$(ci_log_guard_stderr curl -sS https://example.invalid/printf)"
printf '%s\n' "$(ci_log_guard_stderr curl -sS https://example.invalid/printf-plain)"
echo `ci_log_guard_stderr curl -sS https://example.invalid/backtick`
printf -- '%s\n' `ci_log_guard_stderr curl -sS https://example.invalid/backtick-printf`
cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/cat)"
tee kept.txt <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/tee)"
jq -Rr . <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/jq)"
cat < <(ci_log_guard_stderr curl -sS https://example.invalid/process-input)
tee kept.txt <(ci_log_guard_stderr curl -sS https://example.invalid/process-tee)
jq -Rr . <(ci_log_guard_stderr curl -sS https://example.invalid/process-jq)
tools/read < <(ci_log_guard_stderr curl -sS https://example.invalid/not-a-builtin)
read -r -p <(ci_log_guard_stderr curl -sS https://example.invalid/not-input) value
cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/dup)" >&2
cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/last-dup)" > kept.txt >&2
cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/pipe)" | tee kept.txt
echo "$(cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/nested)")"
SH

echo "case: retaining builtins keep captured input rather than copy it to the log"
root=$(fixture retaining-capture-input "$(cat <<'SH'
read -r value < <(ci_log_guard_stderr curl -sS https://example.invalid/read-process)
mapfile -t values < <(ci_log_guard_stderr curl -sS https://example.invalid/mapfile-process)
readarray -t values < <(ci_log_guard_stderr curl -sS https://example.invalid/readarray-process)
read -r value <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/read-here)"
mapfile -t values <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/mapfile-here)"
readarray -t values <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/readarray-here)"
< <(ci_log_guard_stderr curl -sS https://example.invalid/read-prefix) read -r value
<<< "$(ci_log_guard_stderr curl -sS https://example.invalid/mapfile-prefix)" mapfile -t values
SH
)")
run_check "$root"
check "all retaining inputs pass" "$(is "$status" 0)"
check "and have no unguarded client" "$(contains "$out" ' 0 unguarded network commands')"

echo "case: backticks and dollar captures sent to files have the same safe consumers"
root=$(fixture retained-capture-consumers "$(cat <<'SH'
echo `ci_log_guard_stderr curl -sS https://example.invalid/backtick-file` > kept.txt
echo "$(ci_log_guard_stderr curl -sS https://example.invalid/dollar-file)" > kept.txt
echo `ci_log_guard_stderr curl -sS https://example.invalid/backtick-output` >> "$GITHUB_OUTPUT"
echo "$(ci_log_guard_stderr curl -sS https://example.invalid/dollar-output)" >> "$GITHUB_OUTPUT"
> kept.txt echo `ci_log_guard_stderr curl -sS https://example.invalid/backtick-prefix`
printf -- '%s\n' `ci_log_guard_stderr curl -sS https://example.invalid/backtick-printf-file` > kept.txt
printf -- '%s\n' "$(ci_log_guard_stderr curl -sS https://example.invalid/dollar-printf-file)" > kept.txt
cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/here-file)" > kept.txt
cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/here-last-file)" >&2 > kept.txt
cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/here-pipe-file)" | sort > kept.txt
value="$(cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/nested-variable)")"
value=`ci_log_guard_stderr curl -sS https://example.invalid/backtick-variable`
echo "$(printf -- '%s\n' "$(ci_log_guard_stderr curl -sS https://example.invalid/nested-file)")" > kept.txt
ci_log_guard cat <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/sequential-here)"
ci_log_guard printf -- '%s\n' "$(ci_log_guard_stderr curl -sS https://example.invalid/sequential-argument)"
SH
)")
run_check "$root"
check "all retained and sequential captures pass" "$(is "$status" 0)"
check "and have no unguarded client" "$(contains "$out" ' 0 unguarded network commands')"

echo "case: concurrent process substitution under a guard is still refused"
for body in \
  'ci_log_guard cat <(ci_log_guard_stderr curl -sS https://example.invalid/concurrent-argument)' \
  'ci_log_guard cat < <(ci_log_guard_stderr curl -sS https://example.invalid/concurrent-input)'; do
  capture_case=$((capture_case + 1))
  root=$(fixture "concurrent-capture-$capture_case" "$body")
  run_check "$root"
  check "$body refuses interleaved guards" "$(is "$status" 1)"
done

echo "case: array input callbacks can print the captured bytes and are not retaining consumers"
root=$(fixture capture-input-callbacks "$(cat <<'SH'
mapfile -t -c 1 -C echo values < <(ci_log_guard_stderr curl -sS https://example.invalid/mapfile-callback)
readarray -tC echo -c 1 values <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/readarray-callback)"
SH
)")
run_check "$root"
check "callbacks that can print input fail" "$(is "$status" 1)"
check "and name both guards" \
  "$(is "$(grep -c 'ci_log_guard_stderr blocks only stderr' <<<"$out")" 2)"
check "and count only those guards" "$(contains "$out" '^::error::check-log-guard: 2 problem(s)$')"

root=$(fixture capture-input-not-callbacks "$(cat <<'SH'
mapfile -t -d "-C" values <<< "$(ci_log_guard_stderr curl -sS https://example.invalid/callback-delimiter)"
readarray -td-C values <<< "-C$(ci_log_guard_stderr curl -sS https://example.invalid/callback-shaped-input)"
SH
)")
run_check "$root"
check "callback-shaped delimiters and input remain retained" "$(is "$status" 0)"

echo "case: a stderr-only guard in output copied back to the log is not a safe capture"
for body in \
  'echo "$(ci_log_guard_stderr curl -sS https://example.invalid)"' \
  'cat <(ci_log_guard_stderr curl -sS https://example.invalid)'; do
  name=echo-capture
  [[ "$body" == cat* ]] && name=process-capture
  root=$(fixture "$name" $'. .github/scripts/ci-log-guard.sh\n'"$body")
  run_check "$root"
  check "$name refuses server stdout copied to the log" "$(is "$status" 1)"
  check "$name names the stderr-only guard whose stdout reaches the log" \
    "$(contains "$out" 'ci_log_guard_stderr blocks only stderr')"
done

echo "case: builtin printers do not retain a stderr-only guard's stdout"
for body in \
  'builtin echo "$(ci_log_guard_stderr curl -sS https://example.invalid)"' \
  'builtin printf "%s\n" "$(ci_log_guard_stderr curl -sS https://example.invalid)"'; do
  name=builtin-echo
  [[ "$body" == "builtin printf"* ]] && name=builtin-printf
  root=$(fixture "$name" $'. .github/scripts/ci-log-guard.sh\n'"$body")
  run_check "$root"
  check "$name refuses captured stdout copied to the log" "$(is "$status" 1)"
  check "$name names the stderr-only guard whose stdout reaches the log" \
    "$(contains "$out" 'ci_log_guard_stderr blocks only stderr')"
done

echo "case: an expanding here-document is held to its consumer's stdout"
root=$(fixture heredoc-log "$(cat <<'SH'
cat <<EOF
$(ci_log_guard_stderr curl -sS https://example.invalid)
EOF
SH
)")
run_check "$root"
check "a here-document copied to the log fails" "$(is "$status" 1)"
check "naming the stderr-only guard whose stdout reaches the log" \
  "$(contains "$out" 'ci_log_guard_stderr blocks only stderr')"
root=$(fixture heredoc-file "$(cat <<'SH'
cat >file <<EOF
$(ci_log_guard_stderr curl -sS https://example.invalid)
EOF
SH
)")
run_check "$root"
check "a here-document retained in a file passes" "$(is "$status" 0)"

echo "case: a bash -c string retains or prints the stderr-only guard's stdout"
root=$(fixture shell-string-log "$(cat <<'SH'
bash -c '. .github/scripts/ci-log-guard.sh; echo "$(ci_log_guard_stderr curl -sS https://example.invalid)"'
SH
)")
run_check "$root"
check "a shell string printing the captured stdout fails" "$(is "$status" 1)"
check "naming the stderr-only guard whose stdout reaches the log" \
  "$(contains "$out" 'ci_log_guard_stderr blocks only stderr')"
root=$(fixture shell-string-variable "$(cat <<'SH'
bash -c '. .github/scripts/ci-log-guard.sh; value="$(ci_log_guard_stderr curl -sS https://example.invalid)"'
SH
)")
run_check "$root"
check "a shell string retaining the captured stdout passes" "$(is "$status" 0)"

echo "case: builtin read and mapfile retain the stderr-only guard's stdout"
root=$(fixture builtin-retention "$(cat <<'SH'
builtin read -r value <<< "$(ci_log_guard_stderr curl -sS https://example.invalid)"
builtin mapfile -t values < <(ci_log_guard_stderr curl -sS https://example.invalid)
SH
)")
run_check "$root"
check "builtin retaining consumers pass" "$(is "$status" 0)"
check "and have no unguarded client" "$(contains "$out" ' 0 unguarded network commands')"

summary "check-log-guard.sh"

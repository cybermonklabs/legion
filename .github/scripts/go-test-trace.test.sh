#!/usr/bin/env bash
# Tests for `go-test-trace.sh`, the -exec program go-test.sh runs every Go test binary under on a
# runner, its bpftrace tracer go-test-trace.bt, and the two modes of `ci_filter_coverage.py` that
# read what it traced: reads-parse, which reads one binary's slice of the tracer's event stream into
# the run's record, and reads-check, the step of .github/actions/go-test-events-upload that holds a
# job's records to the changes job's package map
# (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary).
#
# THE READER'S CASES need no tracer: each feeds reads-parse a fixture event stream in the shape the
# tracer prints (the wrapper strips the cgroup field before the reader, so these lines carry none),
# over a fixture repository laid out as this one is under a temporary directory, a git repository
# whose index holds its files, and reads-check over the records, a fixture package map and a fixture
# jsonfile. These run anywhere python3, git and jq are. The cases:
#   - a read the map does not attribute to the package fails the check, naming the package, the path,
#     the program that read it and the //ci:reads line to add;
#   - a read the package's own line declares passes, and so does one its build closure holds;
#   - a read by a process the binary starts (cat) is seen, named by that program;
#   - a read of an untracked file, an ignored one and one under .git is no read, and neither is a
#     tracked file the binary wrote first (an open whose flags write);
#   - a line of a stream no path can be read from is counted and named in the record, and the check
#     prints the count;
#   - the reads that are not the test's (ci_filter_coverage.py's trace_left_out) are left out of the
#     record and counted, each beside a copy of the engine without its rule that keeps them: git's
#     reads, where a file git stat-ed and the test then read is the test's (and beside a copy that
#     keeps each path's first read alone, which loses it); a go command reading another package's
#     _test.go file, the binary's own package's test file and a nested module's go.mod, where its
#     read of the non-test .go file and of pkg/a's own module's go.mod are the test's; and an -exec
#     program of the repository the wrapper starts the binary through, whose own file is left out and
#     whose read of the file it is handed is the test's;
#   - filters that fell open, no ci-filters artifact, no package map, an unfinished record and a
#     package that ran tests with no record each fail the check by name;
#   - a jsonfile under a subdirectory of the events directory, where database-skips.test.sh copies
#     its control runs' jsonfiles, names no package that ran tests in the job, while the same
#     jsonfile at the top level fails the check naming its package.
#
# THE PREFLIGHT CASES check `--preflight` names each of sudo, cgroup v2, the pinned bpftrace and BTF
# where it is missing, and that go-test.sh and the wrapper fail closed where bpftrace is missing or
# older than the pin. These run anywhere too.
#
# THE WRAPPER'S RUN CASES need the real tracer: a runner with passwordless sudo, cgroup v2, the
# pinned bpftrace and BTF. They start one tracer, run the stand-in binary in a cgroup under it, and
# check the record, the binary's exit status and signal pass-through, and the grace kill of a process
# it leaves. They run only where the tracer is there (tracer_available); this pod has no BPF, so they
# are skipped here and named. CI runs them in ci.yaml's test job, which installs the pinned bpftrace
# (.github/actions/install-bpftrace) on a runner with sudo and BTF.
#
# Needs python3, git and jq, and fails naming any that is missing. Run from anywhere:
# .github/scripts/go-test-trace.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

missing=()
for tool in python3 git jq; do
  command -v "$tool" >/dev/null 2>&1 || missing+=("$tool")
done
if [ "${#missing[@]}" -gt 0 ]; then
  check "python3, git and jq are on PATH; missing: ${missing[*]}" false
  summary "go-test-trace.sh"
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo="$work/repo"
scripts="$repo/.github/scripts"
mkdir -p "$scripts" "$repo/pkg/a/sub" "$repo/pkg/b" "$repo/data" "$repo/node_modules/x" "$repo/tools"
cp "$script_dir/go-test-trace.sh" "$script_dir/go-test-trace.bt" "$script_dir/ci_filter_coverage.py" \
  "$script_dir/audited_scripts.py" "$script_dir/go_test_steps.py" "$script_dir/go_build_tags.py" \
  "$script_dir/workflow_paths.py" "$script_dir/go-test.sh" "$script_dir/go-test.jq" "$scripts/"
printf 'module example.com/fixture\n\ngo 1.22\n' >"$repo/go.mod"
for name in declared undeclared relative written closure gitonly aftergit exec-config; do echo "$name" >"$repo/data/$name.txt"; done
# A tracked symbolic link, for the readlink case of the wrapper's run: its dentry is the link file,
# which readlink reads.
ln -s declared.txt "$repo/data/symlink.txt"
echo a >"$repo/pkg/a/a.go"
echo a >"$repo/pkg/a/a_test.go"
echo b >"$repo/pkg/b/b.go"
echo b >"$repo/pkg/b/b_test.go"
# A nested module below a directory the go command walks: go reads its go.mod to skip it, a read
# of a module that is not pkg/a's own (trace_left_out).
printf 'module example.com/fixture/pkg/a/sub\n\ngo 1.22\n' >"$repo/pkg/a/sub/go.mod"
# An -exec program of the repository: it reads the file its first argument names, then runs the
# rest of its command in its place, as GOFLAGS' go-cpu-exec.py runs the test binary; its `#!` line
# has env run its interpreter, as go-cpu-exec.py's does.
# shellcheck disable=SC2016 # $1 and $@ are the program's own
printf '#!/usr/bin/env bash\n: <"$1"\nshift\nexec "$@"\n' >"$repo/tools/exec.sh"
chmod +x "$repo/tools/exec.sh"
echo node_modules/ >"$repo/.gitignore"
git_() { env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$repo" "$@"; }
git_ init -q
git_ add -A
echo untracked >"$repo/data/untracked.txt"
echo ignored >"$repo/node_modules/x/index.js"
root=$(cd "$repo" && pwd -P)
wrapper="$scripts/go-test-trace.sh"
engine="$scripts/ci_filter_coverage.py"

# The stand-in test binary, for the wrapper's run cases: what a test and the processes it starts
# read, then the end the case asks of it (BINARY_END, a shell command). Its interpreter is named
# whole, so the kernel runs it under the one exec of a.test, as a test binary is run.
{
  echo "#!$(type -P bash)"
  cat <<'BINARY'
: <../../data/declared.txt
cat ../../data/undeclared.txt >/dev/null
: <../../data/untracked.txt
: <../../node_modules/x/index.js
: <../../.git/HEAD
echo rewritten >../../data/written.txt
: <../../data/written.txt
eval "${BINARY_END:-exit 0}"
BINARY
} >"$work/a.test"
chmod +x "$work/a.test"

# stream <name>: reads a fixture event stream on stdin, its fields single-space-separated and ROOT
# standing for the fixture root (which holds no space), and writes it as $work/stream-<name> in the
# tab-separated shape the reader takes. A line with no [A-Z] kind and tab is one no path is read
# from.
stream() { sed "s|ROOT|$root|g" | tr ' ' '\t' >"$work/stream-$1"; }

# pstream <case> <end> [COMMAND...]: reads-parse over the case's stream, run from pkg/a as the
# wrapper is, into the case's first record of pkg/a. COMMAND is the wrapper's command and defaults
# to `a.test`; the program is its first word's base name, as the wrapper passes it.
pstream() {
  local name=$1 end=$2
  shift 2
  [ $# -gt 0 ] || set -- a.test
  mkdir -p "$work/events/$name/reads/pkg/a"
  status=0
  (cd "$repo/pkg/a" && PYTHONDONTWRITEBYTECODE=1 python3 "$engine" reads-parse --root "$root" \
    --package pkg/a --attempt 1 --program "${1##*/}" --end "$end" -- "$@") \
    <"$work/stream-$name" >"$work/events/$name/reads/pkg/a/1.json" || status=$?
}

# pstream_with <engine> <record case> <stream case> <end> [COMMAND...]: pstream with another copy of
# the engine, over the stream of <stream case>, into the record of <record case>.
pstream_with() {
  local eng=$1 name=$2 src=$3 end=$4
  shift 4
  [ $# -gt 0 ] || set -- a.test
  mkdir -p "$work/events/$name/reads/pkg/a"
  status=0
  (cd "$repo/pkg/a" && PYTHONDONTWRITEBYTECODE=1 python3 "$eng" reads-parse --root "$root" \
    --package pkg/a --attempt 1 --program "${1##*/}" --end "$end" -- "$@") \
    <"$work/stream-$src" >"$work/events/$name/reads/pkg/a/1.json" || status=$?
}

# record <case> <query>: jq's answer about the case's first record of pkg/a.
record() { jq -r "$2" "$work/events/$1/reads/pkg/a/1.json" 2>/dev/null || echo "no record"; }

# engine_without <name> <sed program> <what the copy lacks>: a copy of the engine with the sed
# program applied, under $repo/.github/without-<name>/ci_filter_coverage.py (in $without_engine), so
# its root is the fixture's still. It checks the copy differs from the engine, so a control whose
# program no longer matches the engine fails here rather than passing on an unchanged copy.
engine_without() {
  local dir="$repo/.github/without-$1"
  mkdir -p "$dir"
  cp "$scripts/audited_scripts.py" "$scripts/go_test_steps.py" "$scripts/go_build_tags.py" \
    "$scripts/workflow_paths.py" "$dir/"
  sed -E "$2" "$engine" >"$dir/ci_filter_coverage.py"
  check "the copy of the engine $3 differs from it" "$(cmp -s "$dir/ci_filter_coverage.py" "$engine" && echo false || echo true)"
  without_engine="$dir/ci_filter_coverage.py"
}

# map <case> <own globs JSON>: the case's ci-filters directory, its computed filters and a package
# map that gives pkg/a the shared read set of data/closure.txt and pkg/a's files, and the own reads
# given.
map() {
  mkdir -p "$work/filters/$1"
  echo "# the computed filters" >"$work/filters/$1/ci-filters.computed.yaml"
  printf '{"filters": {"f0": ["data/closure.txt", "pkg/a/*"]}, "packages": {"pkg/a": {"filters": ["f0"], "own": %s}}}\n' \
    "$2" >"$work/filters/$1/ci-filters.computed.yaml.packages.json"
}

# events <case> <package import path>...: a jsonfile in which each package ran TestA.
events() {
  local name=$1 package
  shift
  for package in "$@"; do
    printf '{"Action":"run","Package":"%s","Test":"TestA"}\n' "$package"
  done >"$work/events/$name/job-1.jsonl"
}

# check_reads <events case> <filters case>: reads-check's output in $out and its status in $status.
check_reads() {
  status=0
  out=$(PYTHONDONTWRITEBYTECODE=1 python3 "$engine" reads-check "$work/events/$1" "$work/filters/$2" 2>&1) || status=$?
}

echo "case: the binary's reads, its subprocess's, the written set and a line no path is read from"
# The binary (pid 100, comm a.test) opens declared.txt; a child it forks (cat,
# pid 101) opens undeclared.txt and relative.txt; the binary opens an untracked file, an ignored
# one and one under .git, none a read; and it writes written.txt (an open whose flags write) before
# it reads it, so that read is of its own output. Two lines name no path.
stream reads <<'STREAM'
O 100 a.test 0 ROOT/data/declared.txt
F 100 101
X 101 /usr/bin/cat
O 101 cat 0 ROOT/data/undeclared.txt
O 101 cat 0 ROOT/data/relative.txt
O 100 a.test 0 ROOT/data/untracked.txt
O 100 a.test 0 ROOT/node_modules/x/index.js
O 100 a.test 0 ROOT/.git/HEAD
O 100 a.test 1 ROOT/data/written.txt
O 100 a.test 0 ROOT/data/written.txt
S 102 relative-pathname-not-absolute
thislineisnoeventthetracerprints
STREAM
pstream reads "exited 3"
check "reads-parse exits 0" "$(is "$status" 0)"
check "the record is finished and names the binary's end" "$(is "$(record reads '"\(.complete) \(.end)"')" "true exited 3")"
check "names the binary's own read by the binary" "$(is "$(record reads '.reads["data/declared.txt"]')" a.test)"
check "sees the read cat made, a process the binary started, and names cat" \
  "$(is "$(record reads '.reads["data/undeclared.txt"]')" cat)"
check "sees the second read cat made and names cat" "$(is "$(record reads '.reads["data/relative.txt"]')" cat)"
check "counts no read of an untracked file" "$(is "$(record reads '.reads | has("data/untracked.txt")')" false)"
check "counts no read of an ignored one" "$(is "$(record reads '.reads | has("node_modules/x/index.js")')" false)"
check "counts no read under .git" "$(is "$(record reads '[.reads | keys[] | select(startswith(".git"))] | length')" 0)"
check "counts no read of a tracked file the binary wrote first" "$(is "$(record reads '.reads | has("data/written.txt")')" false)"
check "names that file as written" "$(is "$(record reads '.written | index("data/written.txt") != null')" true)"
check "counts the two lines no path is read from" "$(is "$(record reads '.unresolved')" 2)"
check "and names them" "$(is "$(record reads '.unresolved_lines | join("|")')" \
  "$(printf 'S\t102\trelative-pathname-not-absolute|thislineisnoeventthetracerprints')")"
check "keys the record by the package's directory and the attempt" "$(is "$(record reads '"\(.package) \(.attempt)"')" "pkg/a 1")"

echo "case: a read the package map does not attribute to the package fails the check"
events reads example.com/fixture/pkg/a
map closure-only '[["data/declared.txt", []]]'
check_reads reads closure-only
check "exits 1" "$(is "$status" 1)"
# shellcheck disable=SC2016 # the backticks are the refusal's own text
check "names the package, the path and the program, and the line to add" \
  "$(contains "$out" 'pkg/a: its tests read data/undeclared.txt (through cat), which the filters attribute to no test of the package.*add `//ci:reads data/undeclared.txt TestA`')"
check "names the second read cat made too" "$(contains "$out" 'its tests read data/relative.txt (through cat)')"
check "names no read the package's own line declares" "$(is "$(contains "$out" 'read data/declared.txt')" false)"
check "prints how many packages, reads and lines it read" \
  "$(contains "$out" '^reads-check: 1 trace(s) of 1 package(s), 3 read(s) of tracked files, 2 attributed to no test')"
check "and prints the lines it could not resolve, counted" \
  "$(contains "$out" 'pkg/a: 2 line(s) of its trace named no path this check could read')"

echo "case: reads the map attributes pass the check"
map declared '[["data/declared.txt", []], ["data/*.txt", ["data/declared.txt"]]]'
check_reads reads declared
check "exits 0" "$(is "$status" 0)"
check "prints its counts, no read missed" "$(contains "$out" '3 read(s) of tracked files, 0 attributed to no test')"
map own-but '[["data/*.txt", ["data/undeclared.txt"]]]'
check_reads reads own-but
check "a line's ! glob leaves its path out of what it declares" \
  "$(contains "$out" 'its tests read data/undeclared.txt (through cat)')"

# walk <tid> <kind> <s> <abspath>: the lines the tracer prints for one dentry walk, with the cgroup
# stripped as the wrapper hands them to the reader: a `C` component line per path element below the
# checkout root (the tracer breaks at the root and prints only what is under it), leaf first, then
# the terminator <kind> for the call (A access, L readlink, U unlink, R rename, H link/symlink),
# with the tid, the pid (the tid here), comm a.test, and the outcome s (1 the walk met the checkout
# root, 2 it met the filesystem root first, 0 it passed the depth bound).
walk() {
  local tid=$1 kind=$2 s=$3 p=$4
  p=${p#"$root"/}
  while [ -n "$p" ]; do
    printf 'C\t%s\t%s\n' "$tid" "${p##*/}"
    case "$p" in */*) p=${p%/*} ;; *) p="" ;; esac
  done
  printf '%s\t%s\t%s\t%s\t%s\n' "$kind" "$tid" "$tid" a.test "$s"
}

echo "case: a read by access and one by readlink are seen, named by the program, and checked"
{ walk 100 A 1 "$root/data/declared.txt"; walk 100 L 1 "$root/data/relative.txt"; } >"$work/stream-walkreads"
pstream walkreads "exited 0"
check "reads-parse exits 0" "$(is "$status" 0)"
check "the record is complete" "$(is "$(record walkreads .complete)" true)"
check "the access read is the binary's" "$(is "$(record walkreads '.reads["data/declared.txt"]')" a.test)"
check "the readlink read is the binary's" "$(is "$(record walkreads '.reads["data/relative.txt"]')" a.test)"
events walkreads example.com/fixture/pkg/a
map walk-none '[]'
check_reads walkreads walk-none
check "a read by access the map does not attribute fails the check (its //ci:reads line taken out)" \
  "$(contains "$out" 'read data/declared.txt (through a.test)')"
check "and a read by readlink too" "$(contains "$out" 'read data/relative.txt (through a.test)')"
map walk-both '[["data/declared.txt", []], ["data/relative.txt", []]]'
check_reads walkreads walk-both
check "both pass once the map attributes them (the //ci:reads lines in place)" "$(is "$status" 0)"

echo "case: a rename onto a tracked file and an unlink and a link mark the files written, not read"
# The binary renames data/aftergit.txt onto data/declared.txt, unlinks data/gitonly.txt, links a new
# name at data/undeclared.txt, then opens data/declared.txt: the open is of its own output, so no read.
{ walk 100 R 1 "$root/data/aftergit.txt"; walk 100 R 1 "$root/data/declared.txt"; \
  walk 100 U 1 "$root/data/gitonly.txt"; walk 100 H 1 "$root/data/undeclared.txt"; \
  printf 'O\t100\ta.test\t0\t%s\n' "$root/data/declared.txt"; } >"$work/stream-walkwrites"
pstream walkwrites "exited 0"
check "reads-parse exits 0" "$(is "$status" 0)"
check "the renamed-onto file is written" "$(is "$(record walkwrites '.written | index("data/declared.txt") != null')" true)"
check "the rename's old side is written too" "$(is "$(record walkwrites '.written | index("data/aftergit.txt") != null')" true)"
check "the unlinked file is written" "$(is "$(record walkwrites '.written | index("data/gitonly.txt") != null')" true)"
check "the link's new path is written" "$(is "$(record walkwrites '.written | index("data/undeclared.txt") != null')" true)"
check "the later open of the renamed-onto file is no read of the tree" \
  "$(is "$(record walkwrites '.reads | has("data/declared.txt")')" false)"
events walkwrites example.com/fixture/pkg/a
map walk-writes '[]'
check_reads walkwrites walk-writes
check "so the check passes with no //ci:reads line for it" "$(is "$status" 0)"
# Control: without the rename, the same open is a read the map does not attribute, so the check fails.
printf 'O\t100\ta.test\t0\t%s\n' "$root/data/declared.txt" >"$work/stream-walkwrites-ctl"
pstream walkwrites-ctl "exited 0"
check "control: without the rename, the open of it is the binary's read" \
  "$(is "$(record walkwrites-ctl '.reads["data/declared.txt"]')" a.test)"
events walkwrites-ctl example.com/fixture/pkg/a
check_reads walkwrites-ctl walk-writes
check "  which the map does not attribute, so the check fails" "$(is "$status" 1)"

echo "case: a walk past the bound or outside the checkout emits nothing, counted, and the record stays complete"
# One access walk passes the depth bound (s 0), another meets the filesystem root first (s 2); each
# emits no read and is counted, and the record stays complete.
{ walk 100 A 0 "$root/data/declared.txt"; walk 100 A 2 "$root/data/relative.txt"; } >"$work/stream-walkdeep"
pstream walkdeep "exited 0"
check "reads-parse exits 0" "$(is "$status" 0)"
check "the record is complete" "$(is "$(record walkdeep .complete)" true)"
check "the walk past the bound emitted nothing and is counted" "$(is "$(record walkdeep .walk_deep)" 1)"
check "the walk outside the checkout emitted nothing and is counted" "$(is "$(record walkdeep .walk_outside)" 1)"
check "neither path is a read" "$(is "$(record walkdeep '.reads | length')" 0)"
events walkdeep example.com/fixture/pkg/a
map walk-deep '[]'
check_reads walkdeep walk-deep
check "reads-check passes: a tree deeper than the bound fails no record" "$(is "$status" 0)"
check "  and the summary counts the walks that emitted nothing" \
  "$(contains "$out" '1 dentry walk(s) ended outside the checkout and 1 passed the depth bound')"
# Control: the same access as a walk that met the root is the binary's read, which the map leaves out.
{ walk 100 A 1 "$root/data/declared.txt"; } >"$work/stream-walkdeep-ctl"
pstream walkdeep-ctl "exited 0"
check "control: a walk that met the root records the read" "$(is "$(record walkdeep-ctl '.reads["data/declared.txt"]')" a.test)"
events walkdeep-ctl example.com/fixture/pkg/a
check_reads walkdeep-ctl walk-deep
check "  which the map does not attribute, so the check fails" "$(is "$status" 1)"

echo "case: --preflight names each of sudo, cgroup v2, the pinned bpftrace and BTF where it is missing"
# No bpftrace on PATH: preflight names it (and names sudo and BTF where this pod lacks them too). The
# PATH holds the commands the wrapper's shebang and preflight need, but no bpftrace.
mkdir -p "$work/nobpf" "$work/oldbpf"
for cmd in bash env dirname; do ln -sf "$(type -P "$cmd")" "$work/nobpf/$cmd"; done
# The preflight reads bpftrace's version through sudo (the static build exits 127 unprivileged), so a
# fake sudo on PATH, which drops a leading -n and runs the rest, lets these cases read the fixtures
# where the pod has no sudo.
printf '#!/usr/bin/env bash\n[ "$1" = -n ] && shift\nexec "$@"\n' >"$work/nobpf/sudo"
chmod +x "$work/nobpf/sudo"
status=0
out=$(PATH="$work/nobpf" "$wrapper" --preflight 2>&1) || status=$?
check "--preflight with nothing present exits non-zero" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "naming bpftrace" "$(contains "$out" 'bpftrace is not on PATH')"
# A bpftrace older than the pin: preflight names its version.
printf '#!/usr/bin/env bash\necho "bpftrace v0.20.2"\n' >"$work/oldbpf/bpftrace"
chmod +x "$work/oldbpf/bpftrace"
status=0
out=$(PATH="$work/oldbpf:$work/nobpf" "$wrapper" --preflight 2>&1) || status=$?
check "an older bpftrace fails --preflight" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "naming its version and the pin" "$(contains "$out" 'is `bpftrace v0.20.2`, not the pinned 0.27.1 or later')"
# A bpftrace whose version the preflight cannot read (as the static build does unprivileged): named.
printf '#!/usr/bin/env bash\necho "cannot write uid_map: Operation not permitted" >&2\nexit 127\n' >"$work/oldbpf/bpftrace"
chmod +x "$work/oldbpf/bpftrace"
status=0
out=$(PATH="$work/oldbpf:$work/nobpf" "$wrapper" --preflight 2>&1) || status=$?
check "a bpftrace whose version cannot be read fails --preflight" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "naming that its version could not be read" "$(contains "$out" 'printed no version this preflight could read')"

echo "case: go-test.sh with the trace on fails before it runs anything where bpftrace is missing"
status=0
out=$(cd "$repo/pkg/a" && PATH="$work/nobpf" GO_TEST_TRACE=on "$scripts/go-test.sh" go test ./... 2>&1) || status=$?
check "go-test.sh exits non-zero" "$([ "$status" -ne 0 ] && echo true || echo false)"
check "naming bpftrace" "$(contains "$out" 'bpftrace is not on PATH')"

echo "case: the wrapper fails closed where the tracer was never set up"
status=0
out=$(cd "$repo/pkg/a" && env -u GO_TEST_TRACE_PARENT -u GO_TEST_TRACE_STREAM -u GO_TEST_TRACE_MARKER \
  -u GO_TEST_TRACE_ENDMARKER GO_TEST_READS_DIR="$work/events/notracer/reads" "$wrapper" "$work/a.test" 2>&1) || status=$?
check "the wrapper exits 1" "$(is "$status" 1)"
check "naming the unset tracer variable" "$(contains "$out" 'GO_TEST_TRACE_PARENT is unset')"

echo "case: a read by git is not the test's, and the test's own read of a file git read is"
# git (pid 102, a child the binary forks) stats gitonly.txt and closure.txt, which it alone reads,
# and aftergit.txt, which the binary (status.test, pid 100) then reads itself; git's reads are the
# first left-out rule, and a file git read and the test read is the test's, named by the test.
stream git <<'STREAM'
F 100 102
X 102 /usr/bin/git
S 102 git ROOT/data/gitonly.txt
S 102 git ROOT/data/closure.txt
S 102 git ROOT/data/aftergit.txt
O 100 status.test 0 ROOT/data/aftergit.txt
STREAM
pstream git "exited 0" status.test
check "reads-parse exits 0" "$(is "$status" 0)"
check "the record keeps no file git alone read" "$(is "$(record git '.reads | has("data/gitonly.txt")')" false)"
check "nor any read named git" "$(is "$(record git '[.reads[] | select(. == "git")] | length')" 0)"
check "and counts the files git alone read" "$(record git '.left_out.git > 1')"
check "keeps the test's own read of data/aftergit.txt, which git stat-ed first, named by the test" \
  "$(is "$(record git '.reads["data/aftergit.txt"]')" status.test)"
engine_without git 's/^    if program == "git":$/    if False:/' "that counts git's reads"
pstream_with "$without_engine" git-counted git "exited 0" status.test
check "a copy that counts git's reads keeps data/gitonly.txt, named git" \
  "$(is "$(record git-counted '.reads["data/gitonly.txt"]')" git)"
engine_without first-read 's/^(            readers\.setdefault\()/            readers or \1/' "that keeps each path's first read alone"
pstream_with "$without_engine" git-first-read git "exited 0" status.test
check "a copy that keeps each path's first read alone leaves the test's read of data/aftergit.txt out" \
  "$(is "$(record git-first-read '.reads | has("data/aftergit.txt")')" false)"

echo "case: a _test.go file or another module's go.mod read by go is not the test's, and go's other reads are"
# go/build (pid 200, a go the binary starts) opens another package's test file, its non-test file,
# the binary's own package's test file, a nested module's go.mod and pkg/a's own module's go.mod; a
# build reads no test file a tag leaves out and no file of another module (trace_left_out).
stream go <<'STREAM'
F 100 200
X 200 /usr/local/go/bin/go
O 200 go 0 ROOT/pkg/b/b_test.go
O 200 go 0 ROOT/pkg/b/b.go
O 200 go 0 ROOT/pkg/a/a_test.go
O 200 go 0 ROOT/pkg/a/sub/go.mod
O 200 go 0 ROOT/go.mod
STREAM
pstream go "exited 0"
check "reads-parse exits 0" "$(is "$status" 0)"
check "the record keeps no _test.go file of another package that go alone read" \
  "$(is "$(record go '.reads | has("pkg/b/b_test.go")')" false)"
check "nor the binary's own package's test file, which go read for its build constraints" \
  "$(is "$(record go '.reads | has("pkg/a/a_test.go")')" false)"
check "nor the go.mod of a nested module go walked past" \
  "$(is "$(record go '.reads | has("pkg/a/sub/go.mod")')" false)"
check "and counts the three" "$(is "$(record go .left_out.go_build_files)" 3)"
check "keeps go's read of that package's non-test .go file, named go" "$(is "$(record go '.reads["pkg/b/b.go"]')" go)"
check "and go's read of pkg/a's own module's go.mod, named go" "$(is "$(record go '.reads["go.mod"]')" go)"
events go example.com/fixture/pkg/a
map go-reads '[["pkg/b/b.go", []], ["go.mod", []]]'
check_reads go go-reads
check "the check passes the record's reads" "$(is "$status" 0)"
check "and prints what the records left out, by kind" \
  "$(contains "$out" "left out of the records as no test's: 0 path(s) read by git alone, 3 _test.go file(s) and other modules' go.mod read by the go command alone and 0 -exec program file(s)")"
engine_without go 's/^    if program == "go":$/    if False:/' "that counts go's reads of test files and other modules' go.mod"
pstream_with "$without_engine" go-counted go "exited 0"
check "a copy that counts them keeps pkg/b/b_test.go, named go" "$(is "$(record go-counted '.reads["pkg/b/b_test.go"]')" go)"
check "the binary's own package's test file, named go" "$(is "$(record go-counted '.reads["pkg/a/a_test.go"]')" go)"
check "and the nested module's go.mod, named go" "$(is "$(record go-counted '.reads["pkg/a/sub/go.mod"]')" go)"

echo "case: a child's read that reaches the stream before its own exec event is named by its comm"
# pid 300 is a go the binary (pid 100) starts; its read of pkg/b's test file reaches the stream
# before its own exec event (events of different CPUs arrive out of order). comm on the read names
# it go, so the go_build_files rule leaves it out, where naming it by the parent (a.test) would keep
# it as the test's.
stream order <<'STREAM'
F 100 300
O 300 go 0 ROOT/pkg/b/b_test.go
X 300 /usr/local/go/bin/go
STREAM
pstream order "exited 0"
check "reads-parse exits 0" "$(is "$status" 0)"
check "the out-of-order read is named go and left out, not kept as the binary's" \
  "$(is "$(record order '.reads | has("pkg/b/b_test.go")')" false)"
check "and counted as the go command's build read" "$(is "$(record order .left_out.go_build_files)" 1)"

echo "case: an -exec program's own file is not the test's, and a file it reads besides is"
# The wrapper starts the binary through an -exec program of the repository (tools/exec.sh), as
# go-test.sh has it start each binary through GOFLAGS' go-cpu-exec.py: the program's file, which its
# exec reads and then the interpreter its `#!` line has env run, is not the test's (trace_left_out),
# and the file it is handed and reads is. pid 200 execs exec.sh, then bash reads the handed file,
# then it execs a.test, which reads its own file.
stream exec-program <<'STREAM'
X 200 ROOT/tools/exec.sh
X 200 /usr/bin/bash
O 200 bash 0 ROOT/data/exec-config.txt
X 200 WORK/a.test
O 200 a.test 0 ROOT/data/declared.txt
STREAM
sed -i "s|WORK|$work|g" "$work/stream-exec-program"
pstream exec-program "exited 0" "$repo/tools/exec.sh" ../../data/exec-config.txt a.test -test.v=test2json
check "reads-parse exits 0" "$(is "$status" 0)"
check "the record names the program the wrapper ran" "$(is "$(record exec-program '.command[0]')" exec.sh)"
check "and as the -exec programs' files the one word before the test binary that names a file a process executed" \
  "$(is "$(record exec-program '.through | join(" ")')" "tools/exec.sh")"
check "keeps no read of the program's own file" "$(is "$(record exec-program '.reads | has("tools/exec.sh")')" false)"
check "and counts it" "$(is "$(record exec-program .left_out.exec_programs)" 1)"
check "keeps the file the program is handed and reads, named by its interpreter" \
  "$(is "$(record exec-program '.reads["data/exec-config.txt"]')" bash)"
check "and the binary's own reads, named by the binary" "$(is "$(record exec-program '.reads["data/declared.txt"]')" a.test)"
engine_without exec 's/^    if path in through:$/    if False:/' "that counts an -exec program's own file"
pstream_with "$without_engine" exec-counted exec-program "exited 0" "$repo/tools/exec.sh" ../../data/exec-config.txt a.test -test.v=test2json
check "a copy that counts it keeps tools/exec.sh, named by the program" \
  "$(is "$(record exec-counted '.reads["tools/exec.sh"]')" exec.sh)"

echo "case: what the check fails by name, never passing in silence"
check_reads reads missing
check "no ci-filters artifact: exits 1" "$(is "$status" 1)"
check "naming the artifact" "$(contains "$out" "no ci-filters.computed.yaml is under .*the run's ci-filters artifact was not fetched")"
map fell-open '[]'
printf '# FAIL-OPEN: go is not on PATH\n' >"$work/filters/fell-open/ci-filters.computed.yaml"
check_reads reads fell-open
check "filters that fell open: exits 1" "$(is "$status" 1)"
check "naming the fall" "$(contains "$out" "the changes job's filters fell open (FAIL-OPEN: go is not on PATH)")"
map no-map '[]'
rm "$work/filters/no-map/ci-filters.computed.yaml.packages.json"
check_reads reads no-map
check "no package map: exits 1, naming it" "$(contains "$out" 'holds no ci-filters.computed.yaml.packages.json')"
mkdir -p "$work/events/unfinished/reads/pkg/a"
: >"$work/events/unfinished/reads/pkg/a/1.json"
check_reads unfinished declared
check "an unfinished record: exits 1" "$(is "$status" 1)"
check "naming it" "$(contains "$out" 'reads/pkg/a/1.json: the trace of that run never ended')"
events reads example.com/fixture/pkg/a example.com/fixture/pkg/b
check_reads reads declared
check "a package that ran tests with no record: exits 1" "$(is "$status" 1)"
check "naming it" "$(contains "$out" 'example.com/fixture/pkg/b ran tests in this job and no record of its test binary')"

echo "case: a jsonfile under a subdirectory of the events directory is no run of the job's"
# database-skips.test.sh copies the jsonfiles of its control runs, each made under a RUNNER_TEMP of
# its own, under controls/ of the job's events directory; their trace records are not the job's.
mkdir -p "$work/events/copies/reads/pkg/a" "$work/events/copies/controls/x"
cp "$work/events/reads/reads/pkg/a/1.json" "$work/events/copies/reads/pkg/a/"
events copies example.com/fixture/pkg/a
printf '{"Action":"run","Package":"%s","Test":"TestA"}\n' example.com/fixture/pkg/b >"$work/events/copies/controls/x/job-1.jsonl"
check_reads copies declared
check "a package that ran tests only in a jsonfile under a subdirectory, with no record: exits 0" "$(is "$status" 0)"
check "and the check does not name it" "$(is "$(contains "$out" 'example.com/fixture/pkg/b')" false)"
# Control: the same jsonfile at the top level of the events directory is a run of the job's.
cp "$work/events/copies/controls/x/job-1.jsonl" "$work/events/copies/job-2.jsonl"
check_reads copies declared
check "control: the same jsonfile at the top level fails the check" "$(is "$status" 1)"
check "  naming the package" "$(contains "$out" 'example.com/fixture/pkg/b ran tests in this job and no record of its test binary')"

# tracer_available: a runner with passwordless sudo, cgroup v2, the pinned bpftrace and BTF, where
# the wrapper's run cases run; false in a pod with no BPF, where they are skipped and named.
tracer_available() {
  sudo -n true 2>/dev/null &&
    [ -e /sys/fs/cgroup/cgroup.controllers ] &&
    [ -r /sys/kernel/btf/vmlinux ] &&
    command -v bpftrace >/dev/null 2>&1 &&
    { local v; v=$(sudo -n "$(type -P bpftrace)" --version 2>&1) && [[ "$v" =~ 0\.(2[7-9]|[3-9][0-9])\. || "$v" =~ [1-9]\.[0-9]+\. ]]; }
}

if tracer_available; then

# The wrapper's run cases. They set up one tracer as go-test.sh does, run the stand-in binary in a
# cgroup under it, and check the record, the binary's exit status and its signal pass-through.
tracer=""
trace_parent=""
tracer_scratch=""
stop_fixture_tracer() {
  [ -z "$tracer" ] || { sudo kill -INT "$tracer" 2>/dev/null || true; wait "$tracer" 2>/dev/null || true; tracer=""; }
  if [ -n "$trace_parent" ] && [ -d "$trace_parent" ]; then
    for leaf in "$trace_parent"/*/; do
      [ -d "$leaf" ] || continue
      echo 1 | sudo tee "$leaf/cgroup.kill" >/dev/null 2>&1 || true
      sudo rmdir "$leaf" 2>/dev/null || true
    done
    sudo rmdir "$trace_parent" 2>/dev/null || true
  fi
  [ -z "$tracer_scratch" ] || rm -rf "$tracer_scratch"
}
trap 'stop_fixture_tracer; rm -rf "$work"' EXIT

tracer_scratch=$(mktemp -d)
marker="$tracer_scratch/marker"; : >"$marker"
endmarker="$tracer_scratch/endmarker"; : >"$endmarker"
tstream="$tracer_scratch/stream"; : >"$tstream"
trace_parent="/sys/fs/cgroup/gotest-test-$$"
sudo mkdir "$trace_parent"
rootino=$(stat -c %i "$root")
read -r rootmajor rootminor < <(stat -c '%Hd %Ld' "$root")
rootdev=$(( (rootmajor << 20) | rootminor ))
sudo "$(type -P bpftrace)" -B line "$scripts/go-test-trace.bt" "$marker" "$endmarker" "$root/" "$rootino" "$rootdev" >"$tstream" 2>"$tracer_scratch/stderr" &
tracer=$!
i=0
until grep -q 'go-test-trace.bt: ready' "$tstream" 2>/dev/null; do
  # The fixture tracer's liveness, read from /proc rather than with kill -0, as go-test.sh's
  # start_tracer does. $tracer is the backgrounded sudo that runs bpftrace as root; once it has
  # switched its real uid a kill -0 from this user returns EPERM on it while it is alive, which
  # reads as an exit and, under the load of several tracers starting at once, failed a tracer that
  # was only slow to print its ready line. A process still running or sleeping is alive; one gone
  # from /proc, or a zombie (exited, this shell its parent, not yet reaped), is the real exit.
  state=$(cat "/proc/$tracer/stat" 2>/dev/null || true)
  state=${state#*) }
  if [ -z "$state" ] || [ "${state%% *}" = Z ]; then
    echo "  the fixture tracer (bpftrace) exited before it was ready: $(tr '\n' ' ' <"$tracer_scratch/stderr")"
    check "the fixture tracer became ready" false; break
  fi
  if [ "$i" -ge 300 ]; then
    check "the fixture tracer became ready" false; break
  fi
  sleep 0.1; i=$((i + 1))
done
export GO_TEST_TRACE_PARENT="$trace_parent" GO_TEST_TRACE_STREAM="$tstream" \
  GO_TEST_TRACE_MARKER="$marker" GO_TEST_TRACE_ENDMARKER="$endmarker"

# wrap <case> <BINARY_END> [PROGRAM...]: the wrapper over the stand-in (or PROGRAM) from pkg/a under
# the fixture tracer, its records under $work/events/<case>/reads, its output in $out and its status.
wrap() {
  local name=$1 end=$2
  shift 2
  [ $# -gt 0 ] || set -- "$work/a.test" -test.v=test2json
  mkdir -p "$work/events/$name"
  status=0
  out=$(cd "$repo/pkg/a" && env BINARY_END="$end" GO_TEST_READS_DIR="$work/events/$name/reads" "$wrapper" "$@" 2>&1) || status=$?
}

# diag <case> <FAIL before the case>: where a check of the case failed, print the case's record and
# the tail of the tracer's stream, so a CI run shows what the tracer emitted when the record is
# wrong. It reads nothing a passing run needs; it only reports.
diag() {
  local name=$1 before=$2
  [ "$FAIL" -gt "$before" ] || return 0
  echo "  diag: the wrapper's output was:"
  sed 's/^/    /' <<<"$out"
  echo "  diag: the record $work/events/$name/reads/pkg/a/1.json:"
  { sed 's/^/    /' "$work/events/$name/reads/pkg/a/1.json" 2>/dev/null || echo "    (no record)"; }
  echo "  diag: the tracer's stream, last 200 line(s):"
  tail -n 200 "$tstream" 2>/dev/null | sed 's/^/    /'
}

echo "case: the real tracer records the binary's reads and its subprocess's, and keeps its status"
wrap run 'exit 3'
check "the wrapper exits with the binary's status 3" "$(is "$status" 3)"
check "the record is finished and names the binary's end" "$(is "$(record run '"\(.complete) \(.end)"')" "true exited 3")"
check "names the binary's own read by the binary" "$(is "$(record run '.reads["data/declared.txt"]')" a.test)"
check "sees the read cat made and names cat" "$(is "$(record run '.reads["data/undeclared.txt"]')" cat)"
check "counts no read of a tracked file the binary wrote first" "$(is "$(record run '.reads | has("data/written.txt")')" false)"
git_ checkout -q -- data/written.txt

echo "case: the binary's signal kills the wrapper with it, and a forwarded SIGQUIT reaches the binary"
signalled=$(cd "$repo/pkg/a" && GO_TEST_READS_DIR="$work/events/signal/reads" BINARY_END='kill -TERM $$' python3 -c '
import subprocess, sys
print(subprocess.run(sys.argv[1:], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode)' "$wrapper" "$work/a.test")
check "a binary killed by SIGTERM kills the wrapper by SIGTERM" "$(is "$signalled" -15)"
check "its record names the signal" "$(is "$(record signal .end)" "killed SIGTERM")"
git_ checkout -q -- data/written.txt
quit=$(cd "$repo/pkg/a" && GO_TEST_READS_DIR="$work/events/quit/reads" \
  BINARY_END="trap 'exit 42' QUIT; touch '$work/started'; while :; do sleep 0.1; done" python3 -c '
import os, signal, subprocess, sys, time
wrapper = subprocess.Popen(sys.argv[1:], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
deadline = time.monotonic() + 60
while not os.path.exists(sys.argv[3]) and time.monotonic() < deadline:
    time.sleep(0.05)
wrapper.send_signal(signal.SIGQUIT)
print(wrapper.wait(timeout=60))' "$wrapper" "$work/a.test" "$work/started")
check "a SIGQUIT sent to the wrapper reaches the binary, whose trap exits 42" "$(is "$quit" 42)"
git_ checkout -q -- data/written.txt

echo "case: a process the binary leaves running is killed a second after it ends, its status kept"
started=$SECONDS
wrap leak '(sleep 60 &); exit 5'
check "a binary that leaves a process running ends the wrapper with its own status" "$(is "$status" 5)"
check "within seconds, not the minute the process would run" "$([ $((SECONDS - started)) -lt 30 ] && echo true || echo false)"
check "and says it killed what was left" "$(contains "$out" 'processes it started still ran 1 s later; they were killed with the cgroup')"
git_ checkout -q -- data/written.txt

echo "case: the real tracer records access and readlink as reads and rename, unlink and link as writes"
# A binary that checks a tracked file with access (bash's test -r), reads a tracked symlink's target,
# renames one tracked file onto another and unlinks a third; its interpreter is named whole so the
# kernel runs it under one exec, as a test binary is.
{
  echo "#!$(type -P bash)"
  cat <<'WALKBIN'
test -r ../../data/declared.txt
readlink ../../data/symlink.txt >/dev/null
mv ../../data/aftergit.txt ../../data/closure.txt
rm ../../data/gitonly.txt
eval "${BINARY_END:-exit 0}"
WALKBIN
} >"$work/walk.test"
chmod +x "$work/walk.test"
before=$FAIL
wrap walkcalls 'exit 0' "$work/walk.test" -test.v=test2json
check "the wrapper exits with the binary's status 0" "$(is "$status" 0)"
check "the record is finished" "$(is "$(record walkcalls .complete)" true)"
check "the access check is a read, named by the binary" "$(is "$(record walkcalls '.reads["data/declared.txt"]')" walk.test)"
check "the readlink is a read, named by readlink" "$(is "$(record walkcalls '.reads["data/symlink.txt"]')" readlink)"
check "the rename's new side is written" "$(is "$(record walkcalls '.written | index("data/closure.txt") != null')" true)"
check "the rename's old side is written" "$(is "$(record walkcalls '.written | index("data/aftergit.txt") != null')" true)"
check "the unlinked file is written" "$(is "$(record walkcalls '.written | index("data/gitonly.txt") != null')" true)"
diag walkcalls "$before"
git_ checkout -q -- data/aftergit.txt data/closure.txt data/gitonly.txt

echo "case: a tracked file at the measured depth is recorded, and a tree deeper than the bound under a temporary directory emits nothing"
# A tracked file 11 names below the root, the measured depth, is read and recorded; a temporary tree
# deeper than the bound is read and emits nothing, so the record stays complete.
deepdir="pkg/a/w1/w2/w3/w4/w5/w6/w7/w8"
mkdir -p "$repo/$deepdir"
echo measured >"$repo/$deepdir/deep.txt"   # pkg/a/w1..w8/deep.txt: 11 names below the root
git_ add "$deepdir/deep.txt"
tmptree="$work/tmptree"; t="$tmptree"; for n in $(seq 1 45); do t="$t/x$n"; done; mkdir -p "$t"; echo x >"$t/leaf"
{
  echo "#!$(type -P bash)"
  printf 'test -r ../../%s/deep.txt\n' "$deepdir"
  printf "test -r '%s/leaf'\\n" "$t"
  printf 'eval "${BINARY_END:-exit 0}"\n'
} >"$work/depth.test"
chmod +x "$work/depth.test"
before=$FAIL
wrap depth 'exit 0' "$work/depth.test" -test.v=test2json
check "the wrapper exits 0" "$(is "$status" 0)"
check "the record is complete" "$(is "$(record depth .complete)" true)"
check "the tracked file at the measured depth is recorded, named by the binary" \
  "$(is "$(record depth ".reads[\"$deepdir/deep.txt\"]")" depth.test)"
check "control: the temp tree deeper than the bound is no read" \
  "$(is "$(record depth '[.reads | keys[] | select(contains("tmptree"))] | length')" 0)"
check "and a walk past the bound emitted nothing, counted" "$(is "$(record depth '.walk_deep >= 1')" true)"
diag depth "$before"
git_ rm -q -f "$deepdir/deep.txt"; rm -rf "$repo/pkg/a/w1" "$tmptree"
else
  echo "skip: the wrapper's run cases need the real tracer (sudo, cgroup v2, the pinned bpftrace and BTF); this machine has none, so CI runs them"
fi

summary "go-test-trace.sh"

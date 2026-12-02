#!/usr/bin/env bash
# Tests for `go-test-trace.sh`, the -exec program go-test.sh runs every Go test binary under on a
# runner, and for the two modes of `ci_filter_coverage.py` that read what it traced: reads-parse,
# which reads strace's log into the run's record, and reads-check, the step of
# .github/actions/go-test-events-upload that holds a job's records to the changes job's package map
# (.github/ci-notes/ci.md#the-trace-of-each-go-test-binary).
#
# Each case runs the real scripts, copied into a fixture repository laid out as this one is under
# a temporary directory, a git repository whose index holds its files: the wrapper over a stand-in
# test binary (a bash script that reads the fixture's files itself, through cat and after a cd),
# reads-parse over a fixture trace in the shape strace writes, and reads-check over the records,
# a fixture package map and a fixture jsonfile. The cases:
#   - a read the map does not attribute to the package fails the check, naming the package, the
#     path, the program that read it and the //ci:reads line to add;
#   - a read the package's own line declares passes, and so does one its build closure holds;
#   - a read by a process the binary starts (cat) is seen, named by that program;
#   - a relative open after a cd resolves, traced, and a fixture trace's relative stat after a
#     chdir resolves against the directory the chdir named, in a child cloned after it too;
#   - a read of an untracked file, an ignored one and one under .git is no read, and neither is a
#     tracked file the binary wrote first;
#   - the binary's exit status passes through, a signal that kills it kills the wrapper with the
#     same signal, a SIGQUIT sent to the wrapper reaches the binary, and a process the binary
#     leaves running is killed a second after it ends with the binary's status kept;
#   - a runner with no strace, or one older than 6.6, fails naming it, the wrapper and go-test.sh
#     alike, and runs nothing;
#   - a line of a trace no path can be read from is counted and named in the record, and the
#     check prints the count;
#   - the reads that are not the test's (ci_filter_coverage.py's trace_left_out) are left out of
#     the record and counted, each beside a copy of the engine without its rule that keeps them:
#     git's reads, where a file git stat-ed and the test then read is the test's (and beside a
#     copy that keeps each path's first read alone, which loses it); a fixture trace's go command
#     reading another package's _test.go file, the binary's own package's test file and a nested
#     module's go.mod, where its read of the non-test .go file and of pkg/a's own module's go.mod
#     are the test's; and an -exec program of the repository the wrapper starts the binary
#     through, whose own file is left out and whose read of the file it is handed is the test's;
#   - filters that fell open, no ci-filters artifact, no package map, an unfinished record and a
#     package that ran tests with no record each fail the check by name.
#
# Needs python3, git, jq, strace (6.6 or later) and setpriv, and fails naming any that is missing.
# Run from anywhere: .github/scripts/go-test-trace.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

missing=()
for tool in python3 git jq strace setpriv; do
  command -v "$tool" >/dev/null 2>&1 || missing+=("$tool")
done
if [ "${#missing[@]}" -gt 0 ]; then
  check "python3, git, jq, strace and setpriv are on PATH; missing: ${missing[*]}" false
  summary "go-test-trace.sh"
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo="$work/repo"
scripts="$repo/.github/scripts"
mkdir -p "$scripts" "$repo/pkg/a/sub" "$repo/pkg/b" "$repo/data" "$repo/node_modules/x" "$repo/tools"
cp "$script_dir/go-test-trace.sh" "$script_dir/ci_filter_coverage.py" "$script_dir/audited_scripts.py" \
  "$script_dir/go_test_steps.py" "$script_dir/go_build_tags.py" "$script_dir/workflow_paths.py" "$script_dir/go-test.sh" \
  "$script_dir/go-test.jq" "$scripts/"
printf 'module example.com/fixture\n\ngo 1.22\n' >"$repo/go.mod"
for name in declared undeclared relative written closure gitonly aftergit exec-config; do echo "$name" >"$repo/data/$name.txt"; done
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

# The stand-in test binary: what a test and the processes it starts read, then the end the case
# asks of it (BINARY_END, a shell command). Its interpreter is named whole, so the kernel runs it
# under the one execve of a.test, as a test binary is run, rather than through env.
{
  echo "#!$(type -P bash)"
  cat <<'BINARY'
: <../../data/declared.txt
cat ../../data/undeclared.txt >/dev/null
bash -c 'cd sub && cat ../../../data/relative.txt >/dev/null'
: <../../data/untracked.txt
: <../../node_modules/x/index.js
: <../../.git/HEAD
echo rewritten >../../data/written.txt
: <../../data/written.txt
eval "${BINARY_END:-exit 0}"
BINARY
} >"$work/a.test"
chmod +x "$work/a.test"

# A second stand-in: a test that runs git over the repository, which stats every tracked file,
# and then reads one of those files itself.
{
  echo "#!$(type -P bash)"
  cat <<'BINARY'
env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C ../.. status --porcelain >/dev/null
: <../../data/aftergit.txt
BINARY
} >"$work/status.test"
chmod +x "$work/status.test"

# trace <case> <BINARY_END> [PROGRAM...]: the wrapper over the stand-in (or PROGRAM) from pkg/a,
# its records under $work/events/<case>/reads, its output in $out and its status in $status.
trace() { trace_with "$wrapper" "$@"; }

# trace_with <wrapper> <case> <BINARY_END> [PROGRAM...]: trace with another copy of the wrapper.
trace_with() {
  local tracer=$1 name=$2 end=$3
  shift 3
  [ $# -gt 0 ] || set -- "$work/a.test" -test.v=test2json
  mkdir -p "$work/events/$name"
  status=0
  out=$(cd "$repo/pkg/a" && env BINARY_END="$end" GO_TEST_READS_DIR="$work/events/$name/reads" "$tracer" "$@" 2>&1) || status=$?
}

# engine_without <name> <sed program> <what the copy lacks>: the wrapper, the engine's modules and
# a copy of the engine with the sed program applied, under $repo/.github/without-<name>, so the
# wrapper's root is the fixture's still; the copy of the wrapper's path in $without, the engine's
# in $without_engine. It checks the copy differs from the engine, so a control whose program no
# longer matches the engine fails here rather than passing on an unchanged copy.
engine_without() {
  local dir="$repo/.github/without-$1"
  mkdir -p "$dir"
  cp "$wrapper" "$scripts/audited_scripts.py" "$scripts/go_test_steps.py" "$scripts/go_build_tags.py" \
    "$scripts/workflow_paths.py" "$dir/"
  sed -E "$2" "$engine" >"$dir/ci_filter_coverage.py"
  check "the copy of the engine $3 differs from it" "$(cmp -s "$dir/ci_filter_coverage.py" "$engine" && echo false || echo true)"
  without="$dir/go-test-trace.sh"
  without_engine="$dir/ci_filter_coverage.py"
}

# parse_fixture <engine> <case> <trace>: reads-parse of the engine over a fixture trace of pkg/a's
# binary, a.test, whose pid file names pid 100, into the case's first record.
parse_fixture() {
  mkdir -p "$work/events/$2/reads/pkg/a"
  status=0
  PYTHONDONTWRITEBYTECODE=1 python3 "$1" reads-parse --root "$root" --package pkg/a --attempt 1 --program a.test \
    --pid-file "$work/pid" --end "$work/end-$2" -- a.test <"$3" >"$work/events/$2/reads/pkg/a/1.json" || status=$?
}

# record <case> <query>: jq's answer about the case's first record of pkg/a.
record() { jq -r "$2" "$work/events/$1/reads/pkg/a/1.json" 2>/dev/null || echo "no record"; }

# map <case> <own globs JSON>: the case's ci-filters directory, its computed filters and a
# package map that gives pkg/a the shared read set of data/closure.txt and pkg/a's files, and the
# own reads given.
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

echo "case: the stand-in's reads, its subprocess's and its relative one after a cd are recorded"
trace reads 'exit 3'
check "the wrapper exits with the binary's status 3" "$(is "$status" 3)"
check "the record is finished and names the binary's end" "$(is "$(record reads '"\(.complete) \(.end)"')" "true exited 3")"
check "names the binary's own read by the binary" "$(is "$(record reads '.reads["data/declared.txt"]')" a.test)"
check "sees the read cat made, a process the binary started, and names cat" \
  "$(is "$(record reads '.reads["data/undeclared.txt"]')" cat)"
check "resolves the relative open cat made after the cd" "$(is "$(record reads '.reads["data/relative.txt"]')" cat)"
check "counts no read of an untracked file" "$(is "$(record reads '.reads | has("data/untracked.txt")')" false)"
check "counts no read of an ignored one" "$(is "$(record reads '.reads | has("node_modules/x/index.js")')" false)"
check "counts no read under .git" "$(is "$(record reads '[.reads | keys[] | select(startswith(".git"))] | length')" 0)"
check "counts no read of a tracked file the binary wrote first" "$(is "$(record reads '.reads | has("data/written.txt")')" false)"
check "names that file as written" "$(is "$(record reads '.written | index("data/written.txt") != null')" true)"
check "resolves every line of the trace" "$(is "$(record reads '.unresolved')" 0)"
check "keys the record by the package's directory and the attempt" "$(is "$(record reads '"\(.package) \(.attempt)"')" "pkg/a 1")"
git_ checkout -q -- data/written.txt

echo "case: a rerun of the package keeps the first attempt's record beside its own"
trace reads 'exit 0'
check "writes 2.json beside 1.json" "$([ -s "$work/events/reads/reads/pkg/a/2.json" ] && echo true || echo false)"
check "the first attempt's record still names its exit 3" "$(is "$(record reads .end)" "exited 3")"
rm "$work/events/reads/reads/pkg/a/2.json"
git_ checkout -q -- data/written.txt

echo "case: a read the package map does not attribute to the package fails the check"
events reads example.com/fixture/pkg/a
map closure-only '[["data/declared.txt", []]]'
check_reads reads closure-only
check "exits 1" "$(is "$status" 1)"
# shellcheck disable=SC2016 # the backticks are the refusal's own text
check "names the package, the path and the program, and the line to add" \
  "$(contains "$out" 'pkg/a: its tests read data/undeclared.txt (through cat), which the filters attribute to no test of the package.*add `//ci:reads data/undeclared.txt TestA`')"
check "names the relative read too" "$(contains "$out" 'its tests read data/relative.txt (through cat)')"
check "names no read the package's own line declares" "$(is "$(contains "$out" 'read data/declared.txt')" false)"
check "prints how many packages, reads and lines it read" \
  "$(contains "$out" '^reads-check: 1 trace(s) of 1 package(s), 3 read(s) of tracked files, 2 attributed to no test')"

echo "case: reads the map attributes pass the check"
map declared '[["data/declared.txt", []], ["data/*.txt", ["data/declared.txt"]]]'
check_reads reads declared
check "exits 0" "$(is "$status" 0)"
check "prints its counts, no read missed" "$(contains "$out" '3 read(s) of tracked files, 0 attributed to no test')"
map own-but '[["data/*.txt", ["data/undeclared.txt"]]]'
check_reads reads own-but
check "a line's ! glob leaves its path out of what it declares" \
  "$(contains "$out" 'its tests read data/undeclared.txt (through cat)')"

echo "case: the binary's signal, a forwarded SIGQUIT and a process it leaves running"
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
started=$SECONDS
trace leak '(sleep 60 &); exit 5'
check "a binary that leaves a process running ends the wrapper with its own status" "$(is "$status" 5)"
check "within seconds, not the minute the process would run" "$([ $((SECONDS - started)) -lt 30 ] && echo true || echo false)"
check "and says it killed what was left" "$(contains "$out" 'processes it started still ran 1 s later; they were killed with the tracer')"
git_ checkout -q -- data/written.txt

echo "case: a runner with no strace, or an old one, fails naming it and runs nothing"
mkdir -p "$work/nostrace" "$work/oldstrace"
ln -s "$(type -P bash)" "$work/nostrace/bash"
ln -s "$(type -P dirname)" "$work/nostrace/dirname"
status=0
out=$(cd "$repo/pkg/a" && PATH="$work/nostrace" GO_TEST_READS_DIR="$work/events/nostrace/reads" "$wrapper" "$work/a.test" 2>&1) || status=$?
check "the wrapper exits 1" "$(is "$status" 1)"
check "naming strace" "$(contains "$out" 'strace is not on PATH')"
check "and claims no record" "$([ ! -e "$work/events/nostrace" ] && echo true || echo false)"
status=0
out=$(cd "$repo/pkg/a" && PATH="$work/nostrace" GO_TEST_TRACE=on "$scripts/go-test.sh" go test ./... 2>&1) || status=$?
check "go-test.sh with the trace on exits 1 before it runs anything" "$(is "$status" 1)"
check "naming strace" "$(contains "$out" 'strace is not on PATH')"
printf '#!/usr/bin/env bash\necho "strace -- version 6.5"\n' >"$work/oldstrace/strace"
chmod +x "$work/oldstrace/strace"
status=0
out=$(cd "$repo/pkg/a" && PATH="$work/oldstrace:$PATH" GO_TEST_READS_DIR="$work/events/oldstrace/reads" "$wrapper" "$work/a.test" 2>&1) || status=$?
check "an strace older than 6.6 fails the wrapper" "$(is "$status" 1)"
check "naming its version" "$(contains "$out" 'strace 6.5 at .* is older than 6.6')"

echo "case: a fixture trace's relative calls after a chdir resolve, and a line no path is read from is counted"
# Lines in the shape strace writes them: x86_64's stat, which takes no directory descriptor, after
# a chdir; a child cloned after it, whose undecorated AT_FDCWD is the directory it started in; a
# call split around another process's; a stat of a process whose directory no line has named; and
# a line that is no call at all.
mkdir -p "$work/events/fixture/reads/pkg/a"
echo 100 >"$work/pid"
sed "s|ROOT|$root|g" >"$work/fixture.trace" <<'TRACE'
100 openat(AT_FDCWD<ROOT/pkg/a>, "../../data/declared.txt", O_RDONLY|O_CLOEXEC) = 3<ROOT/data/declared.txt>
100 chdir("ROOT/data")                = 0
100 stat("relative.txt", {st_mode=S_IFREG|0644, st_size=9, ...}) = 0
100 clone(child_stack=NULL, flags=CLONE_CHILD_CLEARTID|CLONE_CHILD_SETTID|SIGCHLD, child_tidptr=0x7f0a) = 101
101 execve("/usr/bin/cat", ["cat", "undeclared.txt"], 0x55d0 /* 12 vars */) = 0
101 openat(AT_FDCWD, "undeclared.txt", O_RDONLY) = 3
101 +++ exited with 0 +++
100 access("../.git/HEAD", R_OK)      = 0
100 newfstatat(AT_FDCWD<ROOT/data>, "untracked.txt", {st_mode=S_IFREG|0644, st_size=10, ...}, 0) = 0
100 readlink("closure.txt" <unfinished ...>
102 stat("elsewhere.txt", {st_mode=S_IFREG|0644, st_size=1, ...}) = 0
100 <... readlink resumed>, 0x7ffd, 4095) = -1 EINVAL (Invalid argument)
100 this line is no call strace writes
100 --- SIGTERM {si_signo=SIGTERM, si_code=SI_USER, si_pid=100, si_uid=1000} ---
100 +++ killed by SIGTERM +++
TRACE
status=0
PYTHONDONTWRITEBYTECODE=1 python3 "$engine" reads-parse --root "$root" --package pkg/a --attempt 1 --program a.test \
  --pid-file "$work/pid" --end "$work/end" -- a.test <"$work/fixture.trace" >"$work/events/fixture/reads/pkg/a/1.json" || status=$?
check "reads-parse exits 0" "$(is "$status" 0)"
check "resolves the stat after the chdir against the directory it named" \
  "$(is "$(record fixture '.reads["data/relative.txt"]')" a.test)"
check "resolves the child's undecorated open against the directory it was cloned in, and names cat" \
  "$(is "$(record fixture '.reads["data/undeclared.txt"]')" cat)"
check "counts the two lines no path is read from" "$(is "$(record fixture .unresolved)" 2)"
check "and names them" "$(is "$(record fixture '.unresolved_lines | join("|")')" \
  '102 stat("elsewhere.txt", {st_mode=S_IFREG|0644, st_size=1, ...}) = 0|100 this line is no call strace writes')"
check "counts no read under .git, nor of an untracked file" \
  "$(is "$(record fixture '.reads | keys | join(" ")')" "data/declared.txt data/relative.txt data/undeclared.txt")"
check "writes the end of the process the pid file names" "$(is "$(cat "$work/end")" "killed SIGTERM")"
events fixture example.com/fixture/pkg/a
check_reads fixture declared
check "the check passes the record's reads" "$(is "$status" 0)"
check "and prints the lines it could not resolve, counted" \
  "$(contains "$out" 'pkg/a: 2 line(s) of its trace named no path this check could read')"
check "and its count of them" "$(contains "$out" '15 line(s), 13 resolved and 2 unresolved')"

echo "case: a read by git is not the test's, and the test's own read of a file git read is"
# git stats every work-tree file to compare it with the index, and what the test uses is git's
# output (trace_left_out). The stand-in runs git status over the fixture, which stats
# data/gitonly.txt and data/aftergit.txt among the rest, then reads data/aftergit.txt itself.
trace git 'exit 0' "$work/status.test" -test.v=test2json
check "the wrapper exits 0" "$(is "$status" 0)"
check "the record keeps no file git alone read" "$(is "$(record git '.reads | has("data/gitonly.txt")')" false)"
check "nor any read named git" "$(is "$(record git '[.reads[] | select(. == "git")] | length')" 0)"
check "and counts the files git alone read" "$(record git '.left_out.git > 1')"
check "keeps the stand-in's own read of data/aftergit.txt, which git stat-ed first, named by the stand-in" \
  "$(is "$(record git '.reads["data/aftergit.txt"]')" status.test)"
engine_without git 's/^    if program == "git":$/    if False:/' "that counts git's reads"
trace_with "$without" git-counted 'exit 0' "$work/status.test" -test.v=test2json
check "a copy that counts git's reads keeps data/gitonly.txt, named git" \
  "$(is "$(record git-counted '.reads["data/gitonly.txt"]')" git)"
engine_without first-read 's/^(            readers\.setdefault\()/            readers or \1/' "that keeps each path's first read alone"
trace_with "$without" git-first-read 'exit 0' "$work/status.test" -test.v=test2json
check "a copy that keeps each path's first read alone leaves the stand-in's read of data/aftergit.txt out" \
  "$(is "$(record git-first-read '.reads | has("data/aftergit.txt")')" false)"

echo "case: a _test.go file or another module's go.mod read by go is not the test's, and go's other reads are"
# go/build opens every .go file of each directory it loads, for its build constraints and imports,
# and reads the go.mod of each nested module it walks past to skip it; a build compiles none of
# the test files a tag leaves out and reads no file of another module (trace_left_out). A fixture
# trace of a go command the binary starts, which opens another package's test file, its non-test
# file, the binary's own package's test file, a nested module's go.mod and pkg/a's own module's.
sed "s|ROOT|$root|g" >"$work/go.trace" <<'TRACE'
100 clone(child_stack=NULL, flags=CLONE_CHILD_CLEARTID|CLONE_CHILD_SETTID|SIGCHLD, child_tidptr=0x7f0a) = 200
200 execve("/usr/local/go/bin/go", ["go", "list", "./..."], 0x55d0 /* 12 vars */) = 0
200 openat(AT_FDCWD<ROOT/pkg/a>, "../b/b_test.go", O_RDONLY|O_CLOEXEC) = 3<ROOT/pkg/b/b_test.go>
200 openat(AT_FDCWD<ROOT/pkg/a>, "../b/b.go", O_RDONLY|O_CLOEXEC) = 3<ROOT/pkg/b/b.go>
200 openat(AT_FDCWD<ROOT/pkg/a>, "a_test.go", O_RDONLY|O_CLOEXEC) = 3<ROOT/pkg/a/a_test.go>
200 openat(AT_FDCWD<ROOT/pkg/a>, "sub/go.mod", O_RDONLY|O_CLOEXEC) = 3<ROOT/pkg/a/sub/go.mod>
200 openat(AT_FDCWD<ROOT/pkg/a>, "../../go.mod", O_RDONLY|O_CLOEXEC) = 3<ROOT/go.mod>
200 +++ exited with 0 +++
100 +++ exited with 0 +++
TRACE
parse_fixture "$engine" go "$work/go.trace"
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
parse_fixture "$without_engine" go-counted "$work/go.trace"
check "a copy that counts them keeps pkg/b/b_test.go, named go" "$(is "$(record go-counted '.reads["pkg/b/b_test.go"]')" go)"
check "the binary's own package's test file, named go" "$(is "$(record go-counted '.reads["pkg/a/a_test.go"]')" go)"
check "and the nested module's go.mod, named go" "$(is "$(record go-counted '.reads["pkg/a/sub/go.mod"]')" go)"

echo "case: an -exec program's own file is not the test's, and a file it reads besides is"
# The wrapper starts the binary through an -exec program of the repository, as go-test.sh has it
# start each test binary through GOFLAGS' go-cpu-exec.py in envoy-go's jobs: the program's file,
# which its execve reads and then the interpreter its `#!` line has env run, is not the test's
# (trace_left_out), and the file it is handed and reads is.
trace exec-program 'exit 0' "$repo/tools/exec.sh" ../../data/exec-config.txt "$work/a.test" -test.v=test2json
check "the wrapper exits 0" "$(is "$status" 0)"
check "the record names the program the wrapper ran" "$(is "$(record exec-program '.command[0]')" exec.sh)"
check "and as the -exec programs' files the one word before the test binary that names a file a process executed" \
  "$(is "$(record exec-program '.through | join(" ")')" "tools/exec.sh")"
check "keeps no read of the program's own file" "$(is "$(record exec-program '.reads | has("tools/exec.sh")')" false)"
check "and counts it" "$(is "$(record exec-program .left_out.exec_programs)" 1)"
check "keeps the file the program is handed and reads, named by its interpreter" \
  "$(is "$(record exec-program '.reads["data/exec-config.txt"]')" bash)"
check "and the binary's own reads, named by the binary" "$(is "$(record exec-program '.reads["data/declared.txt"]')" a.test)"
git_ checkout -q -- data/written.txt
engine_without exec 's/^    if path in through:$/    if False:/' "that counts an -exec program's own file"
trace_with "$without" exec-counted 'exit 0' "$repo/tools/exec.sh" ../../data/exec-config.txt "$work/a.test" -test.v=test2json
check "a copy that counts it keeps tools/exec.sh, named by the program" \
  "$(is "$(record exec-counted '.reads["tools/exec.sh"]')" exec.sh)"
git_ checkout -q -- data/written.txt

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

summary "go-test-trace.sh"

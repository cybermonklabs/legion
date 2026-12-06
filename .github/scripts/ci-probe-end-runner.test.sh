#!/usr/bin/env bash
# Tests for ci-probe-end-runner.sh, the probe that ends a merge group's runner
# (.github/ci-notes/ci.md#the-workflows-parts): on a merge group whose diff adds the line
# `# ci-probe: end-runner` to .github/ci-probe it sends SIGTERM to the one process whose comm is
# Runner.Listener, and to no other; every other group, and every read GitHub refuses, sends
# nothing.
#
# Each case runs the real script, with gh-read.sh's real ladder, and with a stand-in `gh` first on
# PATH that logs every call, one a line, so a case shows which reads the script made and that it
# never asked for the compare. The stand-in serves the contents of a file at a commit as a case sets
# them, and GitHub's own 404 where the case sets none: F-m of tests/ci/ci-ok-replace/README.md,
# tests/ci/ci-ok-replace/contents-ci-probe-f3f6e061.answer, the answer for .github/ci-probe at
# f3f6e061, a commit before the file existed. The contents of a file that exists are F-m's other
# answer, contents-ci-tools-yaml-f3f6e061.txt, the raw .github/ci-tools.yaml at that commit; the
# cases serve its bytes as .github/ci-probe (a stated mutation: the path), and add the probe line to
# them where a case says so (a stated mutation: the line appended). PROBE_BASE and PROBE_HEAD are
# fixed: the base is f3f6e061, and the head a commit no other read names.
#
# PROBE_PROC is a scratch tree whose entries are the pids of the harness's stand-in processes, each
# with the comm a case gives it, so the real Runner.Listener of the runner that runs this harness is
# never in the script's sight. A stand-in traps SIGTERM and SIGWINCH and records the first of the
# two it takes; once the script has ended, the harness sends every stand-in SIGWINCH and waits for it.
# bash runs the traps of the signals pending in a shell in the order of their numbers, TERM (15)
# before WINCH (28), so a stand-in the script signalled records TERM, and one it did not records
# WINCH, with no clock and no race. GH_RETRY_SECONDS is 0, so the ladder makes its three attempts
# with no wait between them.
#
# Once it has signalled, the script must not return: a step that ends lets the worker start the next
# one before the listener's shutdown reaches it, as F-q's capture of a probe that exited 0 at once
# showed. Its own process becomes `sleep infinity`, which only a signal ends. So each run starts the
# script in the background, its fd 3 the write end of a fifo the harness reads, and a stand-in
# `sleep` first on PATH writes its pid and its arguments there and then becomes the real sleep with
# those arguments, in the same process. A line with the script's pid says the script now waits; the
# end of the fifo says every process that held it has ended, the script among them, so it returned.
# Each comes with no clock and no race, and each read is bounded by `read -t`. The harness sends
# SIGTERM to the script's owned process group, so a child left by a broken script also ends.
# Exit status 143 shows that the script still waited until that signal.
#
# Run from anywhere: .github/scripts/ci-probe-end-runner.test.sh
# CI runs it in the test job of .github/workflows/ci-job-test.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixtures=$script_dir/../../tests/ci/ci-ok-replace

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
stand_ins=()
probe=''
# end_stand_ins: ends every stand-in process with SIGWINCH and waits for it, so the record of each
# holds the first of SIGTERM and SIGWINCH it took.
end_stand_ins() {
  local pid
  for pid in "${stand_ins[@]}"; do
    kill -s WINCH "$pid" 2> /dev/null || true
    wait "$pid" 2> /dev/null || true
  done
  stand_ins=()
}
# signal_probe: ends the owned process group, including a child left by a broken probe.
# Before setsid starts, only the child pid can exist.
signal_probe() {
  kill -s TERM -- "-$probe" 2> /dev/null || kill -s TERM "$probe" 2> /dev/null || true
}
# end_probe: ends the owned group and waits for the script process.
end_probe() {
  [ -n "$probe" ] || return 0
  signal_probe
  wait "$probe" 2> /dev/null || true
  probe=''
}
trap 'end_probe; end_stand_ins; rm -rf "$work"' EXIT

mkdir "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
# The stand-in GitHub, its files in $STAND_IN. It logs each call's arguments to $STAND_IN/calls and
# answers three routes as gh does. The contents of a file at a commit, asked for with the raw media
# type alone: the bytes of $STAND_IN/contents/<sha>/<path>; gh's words in <that file>.refused, on
# stderr, with gh's exit status 1, where the case refuses it; and, where the case sets neither,
# GitHub's 404 as $NOT_FOUND recorded it, whose last line holds the answer's body and then gh's own
# words (gh prints the body of an error answer on stdout and its words on stderr). The compare:
# $STAND_IN/compare.json, which no case expects to be asked for. GitHub's rate_limit, which
# gh-read.sh reads after a refusal whose answer it cannot read: every budget far from spent, through
# the call's --jq as gh does. Any other call fails, naming itself.
set -euo pipefail
printf '%s\n' "$*" >> "$STAND_IN/calls"
route='' raw='' filter='' previous=''
for argument in "${@:2}"; do
  case $previous in
    -H) [ "$argument" != 'Accept: application/vnd.github.raw' ] || raw=yes ;;
    --jq) filter=$argument ;;
    *) [[ $argument == -* || -n $route ]] || route=$argument ;;
  esac
  previous=$argument
done
case $1:$route in
  api:rate_limit)
    jq -r "$filter" <<< '{"resources": {"core": {"limit": 15000, "remaining": 13927, "reset": 1796498511}, "graphql": {"limit": 5000, "remaining": 4990, "reset": 1796498511}}}'
    ;;
  api:repos/o/r/contents/*\?ref=*)
    if [ -z "$raw" ]; then
      echo "stand-in gh: a contents read without the raw media type: gh $*" >&2
      exit 2
    fi
    path=${route#repos/o/r/contents/}
    file=$STAND_IN/contents/${path#*\?ref=}/${path%%\?*}
    if [ -e "$file.refused" ]; then
      cat "$file.refused" >&2
      exit 1
    fi
    if [ -e "$file" ]; then
      cat "$file"
      exit 0
    fi
    answer=$(tail -n 1 "$NOT_FOUND")
    printf '%s' "${answer%%gh: *}"
    printf 'gh: %s\n' "${answer#*gh: }" >&2
    exit 1
    ;;
  api:repos/o/r/compare/*)
    cat "$STAND_IN/compare.json"
    ;;
  *)
    echo "stand-in gh: an unexpected call: gh $*" >&2
    exit 2
    ;;
esac
GH
# A stand-in process: stand-in <records> <ready fifo>. It traps SIGTERM and SIGWINCH, says on the fifo
# that it is ready, and waits; the first of the two signals it takes writes that signal's name to
# <records>/<its pid> and ends it.
cat > "$work/bin/stand-in" <<'STAND_IN'
#!/usr/bin/env bash
sleep 600 &
child=$!
trap 'echo TERM > "$1/$$"; kill "$child"; exit 0' TERM
trap 'echo WINCH > "$1/$$"; kill "$child"; exit 0' WINCH
echo ready > "$2"
wait "$child"
STAND_IN
# The stand-in sleep: sleep <arguments>. It writes its pid and its arguments, one line, to its fd 3,
# the fifo run_probe reads, and then becomes the real sleep with the same arguments, in the same
# process. A line with a pid other than the script's is a pause of gh-read.sh's ladder, in a child.
real_sleep=$(type -P sleep)
{
  printf '#!/usr/bin/env bash\nreal_sleep=%q\n' "$real_sleep"
  cat <<'SLEEP'
printf '%s %s\n' "$$" "$*" >&3
exec "$real_sleep" "$@"
SLEEP
} > "$work/bin/sleep"
chmod +x "$work/bin/gh" "$work/bin/stand-in" "$work/bin/sleep"
mkfifo "$work/ready" "$work/sleeps"

base=f3f6e061f920ef824361ed5f8a89dcd0a8d0f435
head=6b1d4e8f0a2c4e6a8c0e2f4a6c8e0a2c4e6f8a0b
probe_line='# ci-probe: end-runner'
# The file bytes the cases serve: F-m's raw .github/ci-tools.yaml at f3f6e061, a file that exists and
# holds no probe line, and the same bytes with the probe line appended.
exists=$fixtures/contents-ci-tools-yaml-f3f6e061.txt
{ cat "$exists"; printf '%s\n' "$probe_line"; } > "$work/with-line"
with_line=$work/with-line

# fresh: a case's stand-in GitHub with no contents and no call behind it, and a scratch process tree
# that holds only an entry no pid names, as /proc holds `sys`.
fresh() {
  end_stand_ins
  rm -rf "$work/contents" "$work/proc" "$work/signals" "$work/compare.json"
  mkdir -p "$work/contents" "$work/proc/sys" "$work/signals"
  : > "$work/calls"
}
# serve <sha> <path> <file>: <path> at that commit holds the bytes of <file>.
serve() {
  mkdir -p "$(dirname "$work/contents/$1/$2")"
  cp "$3" "$work/contents/$1/$2"
}
# refuse <sha> <gh's words>: the read of .github/ci-probe at that commit is refused at every attempt.
refuse() {
  mkdir -p "$work/contents/$1/.github"
  printf '%s\n' "$2" > "$work/contents/$1/.github/ci-probe.refused"
}
# stand_in <comm>: starts a stand-in process, enters its pid in the scratch tree with that comm, and
# sets `pid` to it once the stand-in has said it is ready.
stand_in() {
  "$work/bin/stand-in" "$work/signals" "$work/ready" < /dev/null > /dev/null 2>&1 &
  pid=$!
  stand_ins+=("$pid")
  if ! read -r -t 30 _ <> "$work/ready"; then
    echo "stand-in $pid did not say it was ready within 30 s" >&2
    exit 1
  fi
  mkdir "$work/proc/$pid"
  printf '%s\n' "$1" > "$work/proc/$pid/comm"
}
# took <pid>: the signal that ended that stand-in, once end_stand_ins has run: TERM where the script
# sent it one, WINCH where it did not.
took() { cat "$work/signals/$1" 2> /dev/null || echo none; }
# run_probe [<NAME=value>...]: the script, with those settings over the case's defaults, started in
# its own process group as the harness's child, pid `probe`, with stdout and stderr together in
# `out` (the job log holds both). PROBE_PROC is always the scratch tree. It reads the fifo on the
# script's fd 3 until a line of the stand-in sleep with the script's own pid, where `waited` gets that
# sleep's arguments and the harness ends the owned group with SIGTERM, or until the fifo's end,
# where the script returned and `waited` stays empty. `status` is the script's exit status: 143 where
# the harness's SIGTERM ended it. Every stand-in is ended once it has run.
run_probe() {
  local sleeps line read_status=0
  setsid env PATH="$work/bin:$PATH" STAND_IN="$work" NOT_FOUND="$fixtures/contents-ci-probe-f3f6e061.answer" \
    GH_TOKEN=t GITHUB_REPOSITORY=o/r PROBE_BASE="$base" PROBE_HEAD="$head" GH_RETRY_SECONDS=0 "$@" \
    PROBE_PROC="$work/proc" "$script_dir/ci-probe-end-runner.sh" > "$work/out" 2>&1 3> "$work/sleeps" &
  probe=$!
  waited=''
  exec {sleeps}< "$work/sleeps"
  while :; do
    IFS= read -r -t 60 line <&"$sleeps" || { read_status=$?; break; }
    [ "${line%% *}" != "$probe" ] || { waited=${line#* }; break; }
  done
  exec {sleeps}<&-
  if [ -n "$waited" ]; then
    signal_probe
  elif [ "$read_status" -gt 128 ]; then
    echo "  the script neither returned nor waited in a sleep: the harness read nothing for 60 s, and ends it"
    signal_probe
  fi
  status=0
  wait "$probe" || status=$?
  probe=''
  out=$(cat "$work/out")
  end_stand_ins
}
# calls <text>: how many gh calls the script made whose arguments hold that text.
calls() { grep -c -F -- "$1" "$work/calls" || true; }
# reads <sha>: how many reads of .github/ci-probe at that commit the script made.
reads() { calls "contents/.github/ci-probe?ref=$1"; }

echo "case: probe: a merge group that adds the line ends the listener"
fresh
serve "$base" .github/ci-probe "$exists"
serve "$head" .github/ci-probe "$with_line"
stand_in Runner.Listener
listener=$pid
stand_in Runner.Worker
worker=$pid
run_probe
check "the listener got SIGTERM" "$(is "$(took "$listener")" TERM)"
check "the second process got nothing and lived until the harness ended it" "$(is "$(took "$worker")" WINCH)"
# The race F-q's capture caught: a probe that exited 0 right after its signal let the worker start the
# next step 7 ms later, before the listener's shutdown reached it. A step that has not ended starts none.
check "the script does not return once it has signalled: its own process becomes sleep infinity" "$(is "$waited" infinity)"
check "so no later step can start: it still waited when the harness's SIGTERM to its pid ended it" "$(is "$status" 143)"
check "the log names the listener's pid" "$(contains "$out" "SIGTERM to Runner.Listener, pid $listener\.")"
check "the log says what each commit holds" \
  "$(contains "$out" "^The group adds the line '# ci-probe: end-runner' to .github/ci-probe: its head $head holds 1 and its base $base holds 0\.$")"
check "it read the file at the head once and at the base once" "$(is "$(reads "$head") $(reads "$base")" "1 1")"
check "with the raw media type" "$(is "$(calls 'Accept: application/vnd.github.raw')" 2)"
check "and asked for no compare" "$(is "$(calls compare)" 0)"

echo "case: probe: two listeners in sight fail and name both"
fresh
serve "$base" .github/ci-probe "$exists"
serve "$head" .github/ci-probe "$with_line"
stand_in Runner.Listener
first=$pid
stand_in Runner.Listener
second=$pid
stand_in Runner.Worker
worker=$pid
run_probe
check "the script fails" "$(is "$status" 1)"
check "it names both" \
  "$(contains "$out" "^::error::ci-probe-end-runner.sh found 2 processes whose comm is Runner.Listener under $work/proc, pids [0-9 ]*, so it cannot tell which one runs this job, and it sends nothing$")"
check "the first one's pid among them" "$(contains "$out" "pids \([0-9]* \)*${first}[ ,]")"
check "the second one's pid among them" "$(contains "$out" "pids \([0-9]* \)*${second}[ ,]")"
check "no process got SIGTERM" "$(is "$(took "$first") $(took "$second") $(took "$worker")" "WINCH WINCH WINCH")"

echo "case: probe: no listener in sight fails and names the tree"
fresh
serve "$base" .github/ci-probe "$exists"
serve "$head" .github/ci-probe "$with_line"
stand_in Runner.Worker
worker=$pid
run_probe
check "the script fails" "$(is "$status" 1)"
check "it names the tree it searched" \
  "$(contains "$out" "^::error::ci-probe-end-runner.sh found no process whose comm is Runner.Listener under $work/proc, so it cannot end this runner, and it sends nothing$")"
check "no process got SIGTERM" "$(is "$(took "$worker")" WINCH)"

echo "case: probe: an empty token, base or head sends nothing and names it"
for input in GH_TOKEN PROBE_BASE PROBE_HEAD; do
  fresh
  serve "$base" .github/ci-probe "$exists"
  serve "$head" .github/ci-probe "$with_line"
  stand_in Runner.Listener
  listener=$pid
  run_probe "$input="
  check "with $input empty the script fails" "$(is "$status" 1)"
  check "it names $input" \
    "$(contains "$out" "^::error::ci-probe-end-runner.sh found $input empty in its environment, so it reads nothing and ends no runner$")"
  check "it calls no gh" "$(is "$(wc -l < "$work/calls" | tr -d ' ')" 0)"
  check "the listener got nothing" "$(is "$(took "$listener")" WINCH)"
done

echo "case: probe: a merge group that does not add the line sends nothing"
no_line="^The group's head $head holds no line '# ci-probe: end-runner' in .github/ci-probe, so the group does not add it: this runner goes on\.$"
fresh
serve "$base" .github/ci-probe "$exists"
serve "$head" .github/ci-probe "$exists"
stand_in Runner.Listener
listener=$pid
run_probe
check "the script exits 0" "$(is "$status" 0)"
check "the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "the log says the head holds no line" "$(contains "$out" "$no_line")"
check "it read the file at the head once, and not at the base: a head with no line cannot hold more than its base" \
  "$(is "$(reads "$head") $(reads "$base")" "1 0")"
check "and asked for no compare" "$(is "$(calls compare)" 0)"

echo "case: probe: a line already at the base, a removed line and the line in another file send nothing"
# One run each: the line at the base and at the head; the line at the base and not at the head; and
# the line added to .github/ci-tools.yaml at the head while .github/ci-probe is the same at both,
# where a compare, were it read, would show that file adding the line.
for shape in "already at the base" "removed" "in another file"; do
  fresh
  said=$no_line
  case $shape in
    "already at the base")
      serve "$base" .github/ci-probe "$with_line"
      serve "$head" .github/ci-probe "$with_line"
      said="^The group's head $head holds 1 line(s) '# ci-probe: end-runner' in .github/ci-probe and its base $base holds 1, so the group does not add it: this runner goes on\.$"
      ;;
    removed)
      serve "$base" .github/ci-probe "$with_line"
      serve "$head" .github/ci-probe "$exists"
      ;;
    "in another file")
      serve "$base" .github/ci-probe "$exists"
      serve "$head" .github/ci-probe "$exists"
      serve "$base" .github/ci-tools.yaml "$exists"
      serve "$head" .github/ci-tools.yaml "$with_line"
      jq -n --arg line "$probe_line" \
        '{status: "ahead", ahead_by: 1, files: [{filename: ".github/ci-tools.yaml", status: "modified", patch: "@@ -652,0 +653 @@\n+\($line)"}]}' \
        > "$work/compare.json"
      ;;
  esac
  stand_in Runner.Listener
  listener=$pid
  run_probe
  check "a line $shape: the script exits 0" "$(is "$status" 0)"
  check "a line $shape: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
  check "a line $shape: the log says what the head and the base hold" "$(contains "$out" "$said")"
  check "a line $shape: it read no file but .github/ci-probe" "$(is "$(calls ci-tools.yaml)" 0)"
  check "a line $shape: and asked for no compare" "$(is "$(calls compare)" 0)"
done

echo "case: probe: a line that is not exactly the probe line sends nothing"
# The probe line indented, with words after it, and with a carriage return before its newline.
fresh
serve "$base" .github/ci-probe "$exists"
{ cat "$exists"; printf '  %s\n%s now\n%s\r\n' "$probe_line" "$probe_line" "$probe_line"; } > "$work/near-lines"
serve "$head" .github/ci-probe "$work/near-lines"
stand_in Runner.Listener
listener=$pid
run_probe
check "the script exits 0" "$(is "$status" 0)"
check "the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "the log says the head holds no line" "$(contains "$out" "^The group's head $head holds no line ")"

echo "case: probe: a 404 at the base counts as no line"
# Nothing is served at the base, so its read is answered with F-m's 404, GitHub's answer for
# .github/ci-probe at f3f6e061.
fresh
serve "$head" .github/ci-probe "$with_line"
stand_in Runner.Listener
listener=$pid
stand_in Runner.Worker
worker=$pid
run_probe
check "the listener got SIGTERM" "$(is "$(took "$listener")" TERM)"
check "the script does not return: it waited in sleep infinity until the harness's SIGTERM ended it" "$(is "$waited $status" "infinity 143")"
check "the second process got nothing" "$(is "$(took "$worker")" WINCH)"
check "the base's read was answered with gh's 404" "$(contains "$out" '^gh: Not Found (HTTP 404)$')"
check "the log counts no line at the base" "$(contains "$out" "its head $head holds 1 and its base $base holds 0\.$")"
check "and gives no warning" "$(is "$(contains "$out" '::warning::')" false)"

echo "case: probe: a 404 at the base that is no Not Found of the file sends nothing and warns"
# GitHub answers 404 for a ref it cannot find as well as for a file that is not there: the contents
# read of .github/ci-probe at a commit GitHub does not hold answered `gh: No commit found for the ref
# <sha> (HTTP 404)` (gh api repos/cybermonklabs/legion/contents/.github/ci-probe?ref=0123456789abcdef0123456789abcdef01234567,
# read 2026-12-06). Once the probe line is on main, every later group's head holds it, so the base's
# read alone decides; a 404 that does not say the file is missing cannot show that the base lacks the
# line, so the step ends no runner, as for any read it cannot make.
fresh
serve "$head" .github/ci-probe "$with_line"
refuse "$base" "gh: No commit found for the ref $base (HTTP 404)"
stand_in Runner.Listener
listener=$pid
run_probe
check "a missing commit at the base: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
check "a missing commit at the base: the script exits 0" "$(is "$status" 0)"
check "a missing commit at the base: it warns that it cannot read the base" \
  "$(contains "$out" "^::warning::GitHub refused the read of .github/ci-probe at the group's base $base ")"

echo "case: probe: a read refused at every attempt sends nothing and warns"
# gh's words for an HTTP 500 at every attempt: at the head, which is read first; then at the base,
# read once the head holds the line.
for which in head base; do
  fresh
  serve "$base" .github/ci-probe "$exists"
  serve "$head" .github/ci-probe "$with_line"
  sha=$head
  [ "$which" = head ] || sha=$base
  refuse "$sha" "gh: Server Error (HTTP 500)"
  stand_in Runner.Listener
  listener=$pid
  run_probe
  check "refused at the $which: the script exits 0" "$(is "$status" 0)"
  check "refused at the $which: the listener got nothing" "$(is "$(took "$listener")" WINCH)"
  check "refused at the $which: the ladder made its three attempts" "$(is "$(reads "$sha")" 3)"
  check "refused at the $which: it warns, naming the read and gh's words" \
    "$(contains "$out" "^::warning::GitHub refused the read of .github/ci-probe at the group's $which $sha at every attempt gh-read.sh made (gh: Server Error (HTTP 500)), so this step cannot tell whether the group adds the probe line, and it ends no runner$")"
  if [ "$which" = head ]; then
    check "refused at the head: the base is not read" "$(is "$(reads "$base")" 0)"
  else
    check "refused at the base: the head was read once" "$(is "$(reads "$head")" 1)"
  fi
done

echo "case: probe: the line is found in a group of more than 300 files"
# The compare of such a group lists 300 files, the most it lists: here the group changes 300 files
# and then .github/ci-probe, which the list leaves out (an answer built here, of GitHub's documented
# shape). The stand-in would serve it, and the script does not ask for it.
fresh
serve "$base" .github/ci-probe "$exists"
serve "$head" .github/ci-probe "$with_line"
jq -n '{status: "ahead", ahead_by: 1,
  files: ([range(300) | {filename: "src/file-\(.).ts", status: "modified"}] + [{filename: ".github/ci-probe", status: "modified"}])[:300]}' \
  > "$work/compare.json"
stand_in Runner.Listener
listener=$pid
stand_in Runner.Worker
worker=$pid
run_probe
check "the listener got SIGTERM" "$(is "$(took "$listener")" TERM)"
check "the script does not return: it waited in sleep infinity until the harness's SIGTERM ended it" "$(is "$waited $status" "infinity 143")"
check "the second process got nothing" "$(is "$(took "$worker")" WINCH)"
check "its calls are the two contents reads and nothing else" \
  "$(is "$(sed 's/?ref=.*//' "$work/calls" | sort | uniq -c | tr -s ' ')" " 2 api -H Accept: application/vnd.github.raw repos/o/r/contents/.github/ci-probe")"

summary "the probe ends the listener only on a group that adds the probe line"

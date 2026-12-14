#!/usr/bin/env bash
# Tests for `ci-retry.sh`: what the helper does, measured by running it, never read off its
# source. The attempt count is counted from a file each fake command appends to, the sleeps and
# the per-attempt bound are read from the times in that file, and the floor every retry keeps — five
# attempts, the fifth starting at least 120 s after the first — is the measured span between the
# first and the fifth line of it. Every number the cases assert is printed beside the assertion,
# so a reader of the log sees the measurement rather than the expectation.
#
# The helper is sourced into this harness, which runs with `set -euo pipefail` on: that is how a
# workflow step uses it, and it is also the proof that a failing attempt does not end the caller.
# The case that fails twice and then succeeds calls `retry_fetch` bare, with no `set +e` around
# it, so a leaked failure would kill this script at its first failed attempt and no summary would
# be printed at all.
#
# Two cases each use the helper's real waits: five attempts against a command that hangs
# measure the floor, and five against a command that writes an error body and fails prove that
# none of its bytes reach a caller capturing the value, that the last attempt's body reaches
# standard error, and that a body larger than the report prints is cut. Those readings share
# one case's waits. The measured run and wait arithmetic are in
# .github/ci-notes/ci-job-test.md#the-download-retry-helpers-test.
#
# Its later cases are the answer no retry changes, with `sleep`
# stubbed: every top-level captured answer of .github/scripts/testdata/permanent-answers/ through the
# default pattern, curl against a stand-in that counts its requests, install-frozen-bun.sh,
# the run text of .github/actions/install-omp, pull-test-images and install-tmux, each copy of
# the Dockerfiles' inline retry() read off its file and run under dash and BusyBox's sh, the first
# copy under both against a command that ignores TERM, which the copy must KILL five seconds after
# its 1 s bound and then retry, the worker image's notices reads and mise download through their
# RUNs' retry(), and the pi-legion skill-scenarios rig's fetch of the Oh My Pi archive.
#
# Everything is written under $TMPDIR (mktemp -d honours it), never /tmp by name.
#
# Run from anywhere: .github/scripts/ci-retry.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
helper="$script_dir/ci-retry.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The one call that matters: sourced into a shell that has errexit and pipefail on, exactly as a
# workflow step sources it.
# shellcheck source=.github/scripts/ci-retry.sh
. "$helper"

# run_retry <arguments...>: calls retry_fetch, leaving its merged output in $out, its exit status
# in $status and its wall time in whole seconds in $elapsed.
run_retry() {
  local start
  start=$(date +%s)
  set +e
  out=$(retry_fetch "$@" 2>&1)
  status=$?
  set -e
  elapsed=$(($(date +%s) - start))
}

# near <actual> <expected> <tolerance>: true/false for check.
near() {
  if [ "$1" -ge "$(($2 - $3))" ] && [ "$1" -le "$(($2 + $3))" ]; then echo true; else echo false; fi
}

# in_grace_window <seconds>: true/false for check; true when the seconds are a one-second bound
# plus the five-second kill grace, 6 to 9 s.
in_grace_window() {
  if [ "$1" -ge 6 ] && [ "$1" -le 9 ]; then echo true; else echo false; fi
}

# gone <pid file>: true/false for check; true when the process of the file's first pid is no
# longer alive.
gone() {
  if kill -0 "$(head -n 1 "$1")" 2> /dev/null; then echo false; else echo true; fi
}

# The status the local `timeout` returns when it kills: 124 from GNU coreutils, 143 from BusyBox.
# The helper may only call 124 the bound's own kill, so which one this machine gives decides which
# wording the hanging case expects.
set +e
timeout 1 sleep 5
kill_status=$?
set -e
echo "measured: this machine's \`timeout\` exits $kill_status when it kills"

echo "case: sourcing the helper sets no shell option and adds retry_fetch and ci-log-guard.sh's names alone"
check "errexit is still on in this harness" "$(contains "$(set +o)" '^set -o errexit$')"
check "pipefail is still on in this harness" "$(contains "$(set +o)" '^set -o pipefail$')"
cat > "$work/probe" <<'PROBE'
#!/usr/bin/env bash
# Sources the helper in a shell that has set no option at all, and reports what sourcing it
# changed: the shell's options, and the function names it added.
before_options=$(set +o)
before_functions=$(declare -F | awk '{print $NF}' | sort)
# shellcheck source=/dev/null
. "$1"
after_options=$(set +o)
after_functions=$(declare -F | awk '{print $NF}' | sort)
if [ "$before_options" = "$after_options" ]; then echo "options: unchanged"; else echo "options: changed"; fi
printf 'added: %s\n' "$(comm -13 <(echo "$before_functions") <(echo "$after_functions") | paste -sd,)"
PROBE
chmod +x "$work/probe"
probe_out=$(bash "$work/probe" "$helper")
indent "$probe_out"
check "an option-less shell has the same options after sourcing" "$(contains "$probe_out" '^options: unchanged$')"
# ci-retry.sh sources ci-log-guard.sh, the file beside it, so it adds that file's functions and its
# own one. The library's names are read off the library by the same probe, so this pins none of
# them; ci_log_block_open, which retry_fetch calls, must be among them.
library_added=$(bash "$work/probe" "$script_dir/ci-log-guard.sh" | sed -n 's/^added: //p')
check "the library adds ci_log_block_open among its functions" "$(contains "$library_added" '\(^\|,\)ci_log_block_open\(,\|$\)')"
check "and the helper adds exactly the library's functions and one of its own, retry_fetch" \
  "$(contains "$probe_out" "^added: $( { tr ',' '\n' <<<"$library_added"; echo retry_fetch; } | sort | paste -sd,)\$")"

echo "case: a command that succeeds on the first attempt returns 0 and sleeps nothing"
run_retry "a tool already on disk" 5 -- true
echo "  measured: exit $status after ${elapsed}s"
check "exits 0" "$(is "$status" 0)"
check "costs no sleep" "$([ "$elapsed" -lt 3 ] && echo true || echo false)"
check "prints no failure line" "$(is "$(contains "$out" 'attempt')" false)"
check "and no error annotation" "$(is "$(contains "$out" '::error::')" false)"

echo "case: a command that fails twice and then succeeds makes three attempts, 10 s and 20 s apart"
cat > "$work/flaky" <<FLAKY
#!/usr/bin/env bash
# Records the time this attempt started, then fails until the third one.
date +%s >> "$work/flaky.starts"
[ "\$(wc -l < "$work/flaky.starts")" -ge 3 ]
FLAKY
chmod +x "$work/flaky"
: > "$work/flaky.starts"
flaky_start=$(date +%s)
# Called bare, under this harness's errexit and pipefail: if a failed attempt leaked out of the
# helper, this script would end here and print no summary. CI_RETRY_ATTEMPT_LOG names the file
# the download-retry job's reports read which attempt passed from.
CI_RETRY_ATTEMPT_LOG="$work/flaky.attempts" retry_fetch "the twice-failing tool" 5 -- "$work/flaky" > "$work/flaky.log" 2>&1
flaky_elapsed=$(($(date +%s) - flaky_start))
flaky_out=$(cat "$work/flaky.log")
mapfile -t flaky_starts < "$work/flaky.starts"
indent "$flaky_out"
check "the caller's shell survived two failed attempts under set -e" true
check "exactly three attempts ran" "$(is "${#flaky_starts[@]}" 3)"
if [ "${#flaky_starts[@]}" -eq 3 ]; then
  echo "  measured: 3 attempts over ${flaky_elapsed}s, the second $((flaky_starts[1] - flaky_starts[0]))s after the first and the third $((flaky_starts[2] - flaky_starts[1]))s after the second"
  check "the first sleep was 10 s" "$(near "$((flaky_starts[1] - flaky_starts[0]))" 10 2)"
  check "the second was 20 s" "$(near "$((flaky_starts[2] - flaky_starts[1]))" 20 2)"
fi
check "the whole call took about 30 s" "$(near "$flaky_elapsed" 30 3)"
check "it named the first failure, its status and what was left" \
  "$(contains "$flaky_out" '^the twice-failing tool: attempt 1 of 5 failed (exit 1); 4 attempts left$')"
check "and the second" \
  "$(contains "$flaky_out" '^the twice-failing tool: attempt 2 of 5 failed (exit 1); 3 attempts left$')"
check "with CI_RETRY_ATTEMPT_LOG naming a file, each attempt appended its number and exit status, the third's 0" \
  "$(is "$(cat "$work/flaky.attempts" 2> /dev/null)" "$(printf 'attempt 1 exit 1\nattempt 2 exit 1\nattempt 3 exit 0')")"

echo "case: an attempt log that cannot be written changes nothing else"
# Called bare too, with no `||` that would suspend errexit inside the helper: a line that cannot
# be appended must not end a caller that has errexit on, and the call must still return the
# command's own status, 0, which this harness's errexit reads. A leak of either would end this
# script here, with no summary printed.
CI_RETRY_ATTEMPT_LOG="$work/no-such-directory/attempts" retry_fetch "a tool whose attempt log cannot be written" 5 -- true \
  2> "$work/unwritable.err"
indent "$(cat "$work/unwritable.err")"
check "the caller's shell survived the refused line under set -e, so the call returned 0" true
check "and bash's own refusal of the line is on standard error" \
  "$(contains "$(cat "$work/unwritable.err")" 'no-such-directory/attempts: No such file or directory')"

echo "case: the helper's own lines go to standard error, so a caller may capture the command's output"
# A caller that reads a download into a variable — `names=$(retry_fetch … -- gh api …)` — gets the
# command's own output and nothing of the helper's, or every such call site would have to strip
# the retry log out of the value it just fetched.
cat > "$work/noisy" <<NOISY
#!/usr/bin/env bash
date +%s >> "$work/noisy.starts"
if [ "\$(wc -l < "$work/noisy.starts")" -lt 2 ]; then exit 7; fi
echo "the payload"
NOISY
chmod +x "$work/noisy"
: > "$work/noisy.starts"
captured=$(retry_fetch "the noisy tool" 5 -- "$work/noisy" 2> "$work/noisy.err")
noisy_err=$(cat "$work/noisy.err")
indent "$noisy_err"
check "standard output carried the command's output alone" "$(is "$captured" 'the payload')"
check "and the failed attempt was reported on standard error" \
  "$(contains "$noisy_err" '^the noisy tool: attempt 1 of 5 failed (exit 7); 4 attempts left$')"
check "and printed no error annotation, since it succeeded" "$(is "$(contains "$flaky_out" '::error::')" false)"

# The payload a failed attempt writes in the three cases below, and its size in bytes, measured
# here rather than written out: gh copies an error answer's body to standard output as it copies
# a good one's, and this is the shape a refused `gh api` call prints there (gh 2.98.0, a 422).
# LEAKED-MARKER is what a leak looks like in a value the caller captured.
leak_payload='{"message":"LEAKED-MARKER","status":"422"}'
leak_bytes=$(printf '%s\n' "$leak_payload" | wc -c | tr -d ' ')
echo "measured: a failed attempt writes $leak_bytes bytes in the cases below"

echo "case: a failed attempt that wrote to standard output has those bytes withheld"
cat > "$work/leaky" <<LEAKY
#!/usr/bin/env bash
# Writes an error body and fails, as a refused \`gh api\` call does, until the second attempt.
date +%s >> "$work/leaky.starts"
if [ "\$(wc -l < "$work/leaky.starts")" -lt 2 ]; then
  echo '$leak_payload'
  exit 1
fi
echo "the good answer"
LEAKY
chmod +x "$work/leaky"
: > "$work/leaky.starts"
leaked=$(retry_fetch "the leaky tool" 5 -- "$work/leaky" 2> "$work/leaky.err")
leaky_err=$(cat "$work/leaky.err")
indent "$leaky_err"
check "the captured value is the successful attempt's output alone" "$(is "$leaked" 'the good answer')"
check "the failed attempt's bytes are not in front of it" \
  "$(is "$(contains "$leaked" 'LEAKED-MARKER')" false)"
check "and they reached standard error no more than standard output" \
  "$(is "$(contains "$leaky_err" 'LEAKED-MARKER')" false)"
check "standard error says how many bytes were withheld" \
  "$(contains "$leaky_err" "^the leaky tool: attempt 1 of 5 wrote $leak_bytes bytes to standard output; none of it is printed\$")"

echo "case: every attempt writes and fails, so nothing of any attempt reaches standard output, and the last attempt's body is printed and cut"
# 500 bytes more than the helper prints, so the whole is over the cut and the report must name
# both figures.
refusing_filler=$((4096 + 500 - ${#leak_payload}))
refusing_bytes=$((${#leak_payload} + refusing_filler + 1))
# Its body is larger than the helper prints, so this one case proves the cut as well as the
# withholding and pays the helper's 150 s of sleeps once rather than twice. The marker is at the
# front, where a cut cannot drop it.
cat > "$work/refusing" <<REFUSING
#!/usr/bin/env bash
date +%s >> "$work/refusing.starts"
printf '%s' '$leak_payload'
head -c $refusing_filler /dev/zero | tr '\\0' 'x'
echo
exit 1
REFUSING
chmod +x "$work/refusing"
: > "$work/refusing.starts"
set +e
refusing_out=$(retry_fetch "the refusing tool" 5 -- "$work/refusing" 2> "$work/refusing.err")
refusing_status=$?
set -e
mapfile -t refusing_starts < "$work/refusing.starts"
refusing_err=$(cat "$work/refusing.err")
indent "$refusing_err"
check "exactly five attempts ran" "$(is "${#refusing_starts[@]}" 5)"
check "standard output is empty" "$(is "$refusing_out" '')"
check "the four attempts a retry follows said what they withheld and printed none of it" \
  "$(is "$(grep -c "wrote $refusing_bytes bytes to standard output; none of it is printed" <<<"$refusing_err" || true)" 4)"
# The last attempt is the diagnosis: nothing retries after it, so its body is printed - on
# standard error, where it cannot reach a caller capturing this call's value.
check "the last attempt's bytes are printed, on standard error" \
  "$(is "$(contains "$refusing_err" 'LEAKED-MARKER')" true)"
check "and it says it is printing them, naming the whole size and the part it prints" \
  "$(contains "$refusing_err" "^the refusing tool: the last attempt wrote $refusing_bytes bytes to standard output; the first 4096 of them follow on standard error\$")"
check "and it prints that many bytes of them and no more" \
  "$(is "$(grep -c "^{\"message\":\"LEAKED-MARKER\",\"status\":\"422\"}x\{$((4096 - ${#leak_payload}))\}\$" <<<"$refusing_err" || true)" 1)"
check "standard output still carries nothing of them" \
  "$(is "$(contains "$refusing_out" 'LEAKED-MARKER')" false)"
# Those bytes are a host's, and the runner reads its workflow commands on standard error as it
# reads them on standard output, so the copy goes inside the last attempt's stop-commands block,
# before its close: a body writing `::add-mask::` or `::error::` of its own is text there. Each of
# the five attempts runs inside a block of its own, so five blocks open, each with its own token.
refusing_tokens=$(sed -n 's/^::stop-commands::\(.*\)$/\1/p' <<<"$refusing_err")
check "each of the five attempts opens a stop-commands block" "$(is "$(grep -c . <<<"$refusing_tokens")" 5)"
# Not a pattern a hard-coded token would match: each token is 32 hex characters ci_log_token read
# from /dev/urandom, so what makes it unguessable is that it differs per attempt and per call, and
# the case below drives a second call to read a second one.
check "each token is 32 lower-case hex characters" \
  "$(is "$(grep -c '^[0-9a-f]\{32\}$' <<<"$refusing_tokens" || true)" 5)"
check "and no two of the five are the same" "$(is "$(sort -u <<<"$refusing_tokens" | grep -c .)" 5)"
refusing_stop=$(tail -n 1 <<<"$refusing_tokens")
check "the last block is closed again with that same token" \
  "$(contains "$refusing_err" "^::$refusing_stop::\$")"
check "the body sits inside that block" \
  "$(is "$(awk -v s="::stop-commands::$refusing_stop" -v e="::$refusing_stop::" '$0==s{i=1;next} $0==e{i=0} i&&/LEAKED-MARKER/{n++} END{print n+0}' "$work/refusing.err")" 1)"
check "it returns the last attempt's status" "$(is "$refusing_status" 1)"
check "and its last line is still the exhaustion annotation" \
  "$(is "$(tail -n 1 <<<"$refusing_err")" '::error::the refusing tool failed to download after 5 attempts (last exit 1)')"

echo "case: a command that fails at once on every attempt fails about 150 s after its first, naming the download"
# The refusing tool above fails at once on each of its five attempts, so the span from its first
# start to its fifth is the helper's four sleeps and nothing else: 10 + 20 + 40 + 80 = 150 s.
# Read off the start times that case wrote, so this one adds no seconds to the suite. A start
# that case did not write reads as 0 here, so a missing attempt fails the span rather than
# skipping it.
refusing_span=$((${refusing_starts[4]:-0} - ${refusing_starts[0]:-0}))
echo "  measured: ${#refusing_starts[@]} attempts, the fifth starting ${refusing_span}s after the first, exit $refusing_status"
check "the fifth attempt started 150 s after the first" "$(near "$refusing_span" 150 2)"
check "it returns 1, the last attempt's status" "$(is "$refusing_status" 1)"
check "and its last line is the error annotation, naming the download and the attempts" \
  "$(is "$(tail -n 1 <<<"$refusing_err")" '::error::the refusing tool failed to download after 5 attempts (last exit 1)')"

echo "case: a hostile body stays inside the stop block, under each caller's own shell options"
# A branch of the helper can pass when driven bare and KILL THE CALLER when driven under the
# flags a caller really sets, so this case drives
# the helper under both: `bash --noprofile --norc -eo pipefail`, GitHub's `shell: bash` for every
# composite action, and `dash -eu`, which scripts/go-third-party-notices.sh uses. dash sets no
# BASH_SOURCE, so its caller sources ci-log-guard.sh before the helper, as that script does.
# `sleep` is stubbed on PATH, so this case adds no real retry waits.
mkdir -p "$work/stub"
cat > "$work/stub/sleep" <<'STUB'
#!/usr/bin/env bash
if [ -n "${CI_RETRY_SLEEP_LOG:-}" ]; then
  printf '%s\n' "$*" >> "$CI_RETRY_SLEEP_LOG"
fi
exit 0
STUB
chmod +x "$work/stub/sleep"
# A body of exactly the lines the runner would act on, and no final newline.
cat > "$work/hostile" <<'HOSTILE'
#!/usr/bin/env bash
printf '::add-mask::x\n::error::x\n::stop-commands::deadbeef\n::::\n::deadbeef::\nHOSTILE-END'
exit 1
HOSTILE
chmod +x "$work/hostile"
for caller_shell in "bash --noprofile --norc -eo pipefail" "dash -eu"; do
  caller_name=${caller_shell%% *}
  if ! command -v "$caller_name" > /dev/null; then
    echo "  $caller_name is not on PATH, so that half is not driven"
    continue
  fi
  # dash sets no BASH_SOURCE, by which the helper finds ci-log-guard.sh, so a dash caller sources
  # the library first.
  if [ "$caller_name" = dash ]; then library='. "$1/ci-log-guard.sh"'; else library=:; fi
  # `set +e` as the cases above do: this call is meant to fail, and a bare failing command would
  # end this harness before it could read what the call printed.
  set +e
  PATH="$work/stub:$PATH" $caller_shell -c "$library"'
    . "$1/ci-retry.sh"
    retry_fetch "the hostile tool" 5 -- "$2"
  ' _ "$script_dir" "$work/hostile" > "$work/hostile.out" 2> "$work/hostile.err"
  hostile_status=$?
  set -e
  hostile_err=$(cat "$work/hostile.err")
  # The helper's blocks, one per attempt, each opened with a token of 32 lower-case hex
  # characters; the body's own `::stop-commands::deadbeef` is not one. The last, the fifth
  # attempt's, holds the copy of its standard output.
  hostile_tokens=$(sed -n 's/^::stop-commands::\([0-9a-f]\{32\}\)$/\1/p' <<<"$hostile_err")
  hostile_stop=$(tail -n 1 <<<"$hostile_tokens")
  check "$caller_name: it returns the command's own status rather than a helper's" \
    "$(is "$hostile_status" 1)"
  check "$caller_name: the exhaustion annotation is still printed" \
    "$(is "$(tail -n 1 <<<"$hostile_err")" '::error::the hostile tool failed to download after 5 attempts (last exit 1)')"
  check "$caller_name: five blocks open, each with a 32-character hex token of its own" \
    "$(is "$(sort -u <<<"$hostile_tokens" | grep -c .)" 5)"
  check "$caller_name: and it is not the token the case above read" \
    "$(is "$([ "$hostile_stop" = "$refusing_stop" ] && echo same || echo different)" different)"
  # Every line the runner would act on sits between the two markers, the body's own
  # `::deadbeef::` included, and the close is on a line of its own although the body ended
  # without a newline.
  check "$caller_name: each workflow command of the body is inside the block" \
    "$(is "$(awk -v s="::stop-commands::$hostile_stop" -v e="::$hostile_stop::" 'index($0, s) == 1 && length($0) == length(s) {i = 1; next} index($0, e) == 1 && length($0) == length(e) {i = 0; next} i && /^::/ {n++} END {print n + 0}' "$work/hostile.err")" 5)"
  check "$caller_name: the close stands on its own line after a body with no final newline" \
    "$(contains "$hostile_err" "^::$hostile_stop::\$")"
  check "$caller_name: the helper's own annotation is outside the block" \
    "$(is "$(awk -v e="::$hostile_stop::" 'index($0, e) == 1 && length($0) == length(e) {after = 1; next} after && /^::error::/ {n++} END {print n + 0}' "$work/hostile.err")" 1)"
  check "$caller_name: and nothing of it reached standard output" \
    "$(is "$(cat "$work/hostile.out")" '')"
done

# A stand-in client that writes, on standard output and on standard error, the three forms of a
# server's text the runner acts on: a
# command after a lone carriage return, one after a tab, which the runner removes with leading
# spaces, and the older `##[<command>]` form in the middle of a line. No final newline on either
# stream, so a close that did not start a line of its own would be seen. Its one argument is its
# exit status. `sleep` is the stub above, so its five failed attempts cost no seconds.
printf -v planted 'x\r::warning::planted-cr\n\t::warning::planted-tab\nsaid ##[warning]planted-legacy'
cat > "$work/planter" <<'PLANTER'
#!/usr/bin/env bash
form='x\r::warning::planted-cr\n\t::warning::planted-tab\nsaid ##[warning]planted-legacy'
printf "$form"
printf "$form" >&2
exit "$1"
PLANTER
chmod +x "$work/planter"
# commands_outside_blocks <log>: each line of <log> the runner would act on that no block covers,
# by the runner's rule (actions/runner v2.338.2, ci-log-guard.sh's header): the log split at CR
# and LF, as StreamReader.ReadLine splits it, a line is a command when, its leading spaces and
# tabs removed, it starts with `::`, or when it holds `##[`, a word and `]` anywhere. Such a line
# passes when it is a block's open (`::stop-commands::` and 32 hex characters), the close of the
# block open (`::<its token>::`), any line inside an open block, or the helper's own exhaustion
# `::error::` outside one. A block still open at the end is named too: every line after it would
# be text the runner skips, the step's own commands included.
commands_outside_blocks() {
  tr '\r' '\n' < "$1" | awk '
    { line = $0; sub(/^[ \t]+/, "", line) }
    open != "" { if (line == "::" open "::") open = ""; next }
    line ~ /^::stop-commands::[0-9a-f]+$/ && length(line) == 49 { open = substr(line, 18); next }
    line ~ /^::error::.* failed to download after 5 attempts \(last exit [0-9]+\)$/ { next }
    line ~ /^::/ || line ~ /##\[[A-Za-z][^]]*\]/ { print }
    END { if (open != "") print "a block left open: " open }
  '
}
# planted_lines <log>: how many lines of <log>, split at CR and LF, are one of the three forms. The
# legacy form is matched anywhere in its line, as the runner reads it: where a successful copy goes
# to standard error, the command's standard output follows its standard error's last line, which
# has no newline, on the same line.
planted_lines() {
  tr '\r' '\n' < "$1" |
    { grep -c -e '^::warning::planted-cr$' -e $'^\t::warning::planted-tab$' -e '##\[warning\]planted-legacy' || true; }
}

echo "case: a server's text on either stream of an attempt that fails every time reaches the log as no command"
# The log is standard error: what the caller captures here never reaches it. It holds each
# attempt's standard error and the last attempt's standard output, 5 x 3 + 3 lines of the forms.
set +e
PATH="$work/stub:$PATH" retry_fetch "the planting tool" 5 -- "$work/planter" 1 > "$work/planted-fail.out" 2> "$work/planted-fail.err"
planted_status=$?
set -e
check "failing: it returns the command's status" "$(is "$planted_status" 1)"
check "failing: the log holds the three forms of five attempts' standard error and the last one's standard output" \
  "$(is "$(planted_lines "$work/planted-fail.err")" 18)"
check "failing: split as the runner splits it, no line of the log is a command outside a block" \
  "$(is "$(commands_outside_blocks "$work/planted-fail.err")" '')"
check "failing: and nothing reached standard output" "$(is "$(cat "$work/planted-fail.out")" '')"

echo "case: a server's text on either stream of a first attempt that succeeds, its value captured, reaches the log as no command"
planted_value=$(PATH="$work/stub:$PATH" retry_fetch "the planting tool" 5 -- "$work/planter" 0 2> "$work/planted-captured.err")
check "captured: the value is the command's standard output byte for byte" "$(is "$planted_value" "$planted")"
check "captured: and holds no marker" \
  "$(is "$(grep -c -e 'stop-commands' -e '^::[0-9a-f]\{32\}::$' <<<"$planted_value" || true)" 0)"
check "captured: the log holds the three forms of the attempt's standard error" \
  "$(is "$(planted_lines "$work/planted-captured.err")" 3)"
check "captured: split as the runner splits it, no line of the log is a command outside a block" \
  "$(is "$(commands_outside_blocks "$work/planted-captured.err")" '')"

echo "case: a server's text on either stream of a first attempt that succeeds, sent with >&2, reaches the log as no command"
# `>&2` after `2>` points standard output at the same file, as a caller's `retry_fetch … >&2`
# points it at the step's standard error, so the log is both streams.
PATH="$work/stub:$PATH" retry_fetch "the planting tool" 5 -- "$work/planter" 0 2> "$work/planted-log.err" >&2
check "sent to standard error: the log holds the three forms of both streams" \
  "$(is "$(planted_lines "$work/planted-log.err")" 6)"
check "sent to standard error: split as the runner splits it, no line of the log is a command outside a block" \
  "$(is "$(commands_outside_blocks "$work/planted-log.err")" '')"

echo "case: an attempt whose standard error matches CI_RETRY_PERMANENT_ERROR is the last, whatever attempts are left"
# A frozen lockfile that is out of date answers the same on every attempt, so the helper stops at
# the first such answer. `sleep` is the stub above: a helper that read no such variable would make
# all five attempts, which this case counts, at no cost in seconds.
stale_answer='error: lockfile had changes, but lockfile is frozen'
cat > "$work/stale" <<STALE
#!/usr/bin/env bash
date +%s >> "$work/stale.starts"
printf 'the partial body\n'
printf '%s\n' '$stale_answer' >&2
exit 1
STALE
chmod +x "$work/stale"
: > "$work/stale.starts"
set +e
CI_RETRY_PERMANENT_ERROR="$stale_answer" PATH="$work/stub:$PATH" \
  retry_fetch "the stale tool" 5 -- "$work/stale" > "$work/stale.out" 2> "$work/stale.err"
stale_status=$?
set -e
mapfile -t stale_starts < "$work/stale.starts"
stale_err=$(cat "$work/stale.err")
indent "$stale_err"
echo "  measured: ${#stale_starts[@]} attempt(s), exit $stale_status"
check "exactly one attempt ran" "$(is "${#stale_starts[@]}" 1)"
check "it returns that attempt's status" "$(is "$stale_status" 1)"
check "the command's standard error still reached standard error" \
  "$(contains "$stale_err" "^$stale_answer\$")"
stale_stop=$(sed -n 's/^::stop-commands::\([0-9a-f]\{32\}\)$/\1/p' <<<"$stale_err")
check "inside the attempt's block" \
  "$(is "$(awk -v s="::stop-commands::$stale_stop" -v e="::$stale_stop::" -v a="$stale_answer" '$0==s{i=1;next} $0==e{i=0} i&&$0==a{n++} END{print n+0}' "$work/stale.err")" 1)"
check "the attempt's standard output is printed on standard error, as a last attempt's is" \
  "$(contains "$stale_err" '^the partial body$')"
check "and standard output is empty" "$(is "$(cat "$work/stale.out")" '')"
check "it says no attempt follows" \
  "$(contains "$stale_err" '^the stale tool: attempt 1 of 5 failed (exit 1) with an answer no retry changes; no attempt follows$')"
check "and its last line is the annotation naming the answer, the line the pattern matched" \
  "$(is "$(tail -n 1 <<<"$stale_err")" "::error::the stale tool failed on attempt 1 of 5 with an answer no retry changes (exit 1): $stale_answer")"

echo "case: under CI_RETRY_PERMANENT_ERROR, a failure that does not match is retried, and a success is never read against it"
# Two transient failures, then a success whose standard error matches the pattern: the call makes
# three attempts and returns 0 with the third one's value.
cat > "$work/transient" <<TRANSIENT
#!/usr/bin/env bash
date +%s >> "$work/transient.starts"
if [ "\$(wc -l < "$work/transient.starts")" -lt 3 ]; then
  printf 'error: ConnectionReset\n' >&2
  exit 1
fi
printf '%s\n' '$stale_answer' >&2
printf 'installed\n'
TRANSIENT
chmod +x "$work/transient"
: > "$work/transient.starts"
transient_value=$(CI_RETRY_PERMANENT_ERROR="$stale_answer" PATH="$work/stub:$PATH" \
  retry_fetch "the transient tool" 5 -- "$work/transient" 2> "$work/transient.err")
mapfile -t transient_starts < "$work/transient.starts"
transient_err=$(cat "$work/transient.err")
indent "$transient_err"
check "three attempts ran" "$(is "${#transient_starts[@]}" 3)"
check "the value is the successful attempt's output" "$(is "$transient_value" 'installed')"
check "both failed attempts' standard error reached standard error" \
  "$(is "$(grep -c '^error: ConnectionReset$' <<<"$transient_err" || true)" 2)"
check "and no annotation was printed" "$(is "$(contains "$transient_err" '::error::')" false)"

echo "case: under CI_RETRY_PERMANENT_ERROR, a server's text on either stream of an attempt that fails every time reaches the log as no command"
# Each attempt's standard error is copied out of its file inside that attempt's block.
set +e
CI_RETRY_PERMANENT_ERROR='no answer the planter gives' PATH="$work/stub:$PATH" \
  retry_fetch "the planting tool" 5 -- "$work/planter" 1 > "$work/planted-held.out" 2> "$work/planted-held.err"
held_status=$?
set -e
check "held: it returns the command's status" "$(is "$held_status" 1)"
check "held: the log holds the three forms of five attempts' standard error and the last one's standard output" \
  "$(is "$(planted_lines "$work/planted-held.err")" 18)"
check "held: split as the runner splits it, no line of the log is a command outside a block" \
  "$(is "$(commands_outside_blocks "$work/planted-held.err")" '')"
check "held: and nothing reached standard output" "$(is "$(cat "$work/planted-held.out")" '')"

echo "case: under dash, with ci-log-guard.sh sourced first, a failed and a successful attempt are guarded as under bash"
# scripts/go-third-party-notices.sh (#!/bin/sh) and dispatch-browser.yaml's shard and alone jobs
# (`sh -e {0}`) source the helper under dash, which sets no BASH_SOURCE, so each sources
# ci-log-guard.sh first. `-eu` as the notices script runs; `||` keeps the failed call from ending
# the shell before the successful one.
if command -v dash > /dev/null; then
  set +e
  PATH="$work/stub:$PATH" dash -eu -c '
    . "$1/ci-log-guard.sh"
    . "$1/ci-retry.sh"
    retry_fetch "the planting tool" 5 -- "$2" 1 || echo "failed: $?" > "$3/dash.status"
    value=$(retry_fetch "the planting tool" 5 -- "$2" 0)
    echo "succeeded: $?" >> "$3/dash.status"
    printf "%s" "$value" > "$3/dash.value"
  ' _ "$script_dir" "$work/planter" "$work" > "$work/dash.out" 2> "$work/dash.err"
  dash_status=$?
  set -e
  check "dash: the shell ran to its end" "$(is "$dash_status" 0)"
  check "dash: the failed call returned the command's status, the successful one 0" \
    "$(is "$(cat "$work/dash.status" 2> /dev/null)" "$(printf 'failed: 1\nsucceeded: 0')")"
  check "dash: the captured value is the command's standard output byte for byte" \
    "$(cmp -s "$work/dash.value" <(printf '%s' "$planted") && echo true || echo false)"
  check "dash: six blocks open, five failed attempts' and the success's, each token its own" \
    "$(is "$(sed -n 's/^::stop-commands::\([0-9a-f]\{32\}\)$/\1/p' "$work/dash.err" | sort -u | grep -c .)" 6)"
  check "dash: the log holds the three forms of six attempts' standard error and the last failed one's standard output" \
    "$(is "$(planted_lines "$work/dash.err")" 21)"
  check "dash: split as the runner splits it, no line of the log is a command outside a block" \
    "$(is "$(commands_outside_blocks "$work/dash.err")" '')"
  check "dash: and nothing reached standard output" "$(is "$(cat "$work/dash.out")" '')"
else
  echo "  dash is not on PATH, so this case is not driven"
fi

echo "case: under dash, a helper sourced with no ci-log-guard.sh before it refuses by name and stops a sh -e caller"
# dash sets no BASH_SOURCE, so the helper cannot find the library beside it. It says so in one
# `::error::` and the source returns 2, where dash's own refusal would be a bare "can't open".
if command -v dash > /dev/null; then
  set +e
  dash -e -c '. "$1/ci-retry.sh"; echo "the line after the source ran"' _ "$script_dir" > "$work/refused.out" 2> "$work/refused.err"
  refused_status=$?
  set -e
  check "dash: the source returns 2 and the sh -e caller ends there" \
    "$(is "$refused_status|$(cat "$work/refused.out")" "2|")"
  check "dash: its one line is an ::error:: that names the rule" \
    "$(is "$(cat "$work/refused.err")" "::error::ci-retry.sh: ci_log_block_open is not defined and no ci-log-guard.sh can be read beside this file; a caller whose shell has no BASH_SOURCE (dash, sh) must source .github/scripts/ci-log-guard.sh before ci-retry.sh")"
else
  echo "  dash is not on PATH, so this case is not driven"
fi

echo "case: a first attempt that succeeds has its output copied byte for byte"
# The buffer must add nothing and drop nothing, a trailing newline the command did not write
# least of all: a caller writing the value into a file compares it with a checksum.
cat > "$work/exact" <<'EXACT'
#!/usr/bin/env bash
printf 'no trailing newline'
EXACT
chmod +x "$work/exact"
printf 'no trailing newline' > "$work/exact.want"
retry_fetch "the exact tool" 5 -- "$work/exact" > "$work/exact.got" 2> "$work/exact.err"
echo "  measured: $(wc -c < "$work/exact.want" | tr -d ' ') bytes written, $(wc -c < "$work/exact.got" | tr -d ' ') bytes captured"
check "the capture is byte for byte what the command wrote, with no newline added" \
  "$(cmp -s "$work/exact.want" "$work/exact.got" && echo true || echo false)"
# Nothing but the attempt's block, which a success opens and closes as a failure does: its open,
# the newline before its close, and its close. The copy went to a file, not to standard error, so
# it is after the close and outside the block.
check "and the helper printed nothing beside its block" \
  "$(is "$(sed 's/[0-9a-f]\{32\}/<token>/g' "$work/exact.err")" "$(printf '::stop-commands::<token>\n\n::<token>::')")"

echo "case: a copy the caller's standard output refuses is the call's status, not a silent 0"
# The successful attempt's buffer is copied with `cat`, and that copy can fail where the fetch
# did not: a full device, an I/O error, a reader that closed the pipe. The caller then holds a
# cut answer, so the call has to say so. /dev/full answers every write with ENOSPC, which is the
# cheapest of the three to drive; the command itself writes into the buffer and succeeds.
set +e
retry_fetch "the tool whose output a full device refuses" 5 -- printf payload > /dev/full 2> "$work/full.err"
full_status=$?
set -e
full_err=$(cat "$work/full.err")
indent "$full_err"
echo "  measured: exit $full_status"
check "the call fails rather than returning 0" "$([ "$full_status" -ne 0 ] && echo true || echo false)"
check "and returns the status cat gave" "$(is "$full_status" 1)"
check "cat's own message is on standard error" "$(contains "$full_err" 'No space left on device')"
check "no attempt is reported as failed, since the fetch itself worked" \
  "$(is "$(contains "$full_err" 'attempt 1 of 5')" false)"
check "and no exhaustion annotation is printed" "$(is "$(contains "$full_err" '::error::')" false)"

echo "case: a command that hangs for ever makes five bounded attempts, the fifth past the 120 s floor"
cat > "$work/hangs" <<HANGS
#!/usr/bin/env bash
# Records the time this attempt started, then hangs until \`timeout\` kills it. exec, so the kill
# reaches the sleep rather than a parent that would leave it running.
date +%s >> "$work/hangs.starts"
exec sleep 600
HANGS
chmod +x "$work/hangs"
: > "$work/hangs.starts"
run_retry "the stalled tool" 2 -- "$work/hangs"
mapfile -t hangs_starts < "$work/hangs.starts"
indent "$out"
check "exactly five attempts ran" "$(is "${#hangs_starts[@]}" 5)"
if [ "${#hangs_starts[@]}" -eq 5 ]; then
  span=$((hangs_starts[4] - hangs_starts[0]))
  gaps=""
  for i in 1 2 3 4; do gaps="$gaps $((hangs_starts[i] - hangs_starts[i - 1]))s"; done
  echo "  measured: attempt starts$gaps apart, ${span}s from the first attempt to the fifth, ${elapsed}s in all, exit $status"
  # Each gap is this attempt's 2 s bound plus the sleep after it. Against a command that would run
  # for 600 s, a gap of 12 s is the attempt ending at its bound and nowhere else.
  check "the first attempt ended at its 2 s bound and was followed by a 10 s sleep" "$(near "$((hangs_starts[1] - hangs_starts[0]))" 12 2)"
  check "the second, by a 20 s sleep" "$(near "$((hangs_starts[2] - hangs_starts[1]))" 22 2)"
  check "the third, by a 40 s sleep" "$(near "$((hangs_starts[3] - hangs_starts[2]))" 42 2)"
  check "the fourth, by an 80 s sleep" "$(near "$((hangs_starts[4] - hangs_starts[3]))" 82 2)"
  check "the fifth attempt started at least 120 s after the first" \
    "$([ "$span" -ge 120 ] && echo true || echo false)"
fi
check "it returns the last attempt's non-zero status" "$(is "$status" "$kill_status")"
if [ "$kill_status" -eq 124 ]; then
  check "each attempt is reported as having reached its bound" \
    "$(is "$(grep -c 'reached its 2s bound (exit 124)' <<<"$out")" 5)"
else
  check "no attempt is reported as having reached its bound, since this timeout exits $kill_status" \
    "$(is "$(grep -c "failed (exit $kill_status)" <<<"$out")" 5)"
fi
check "its last line is the error annotation, naming the download and the attempts" \
  "$(is "$(tail -n 1 <<<"$out")" '::error::the stalled tool failed to download after 5 attempts (last exit '"$kill_status"')')"

# BEGIN KILL-GRACE REGRESSIONS
# These cases use the consumer interface, under the caller's real shell options. The retry
# sleeps are stubbed, but neither timeout's clock nor the stand-in's wait is. A short first
# bound keeps this section narrow; the recovered attempt checks stdin, arguments and stdout.
# The stand-in's first attempt ignores TERM and ends itself with status 3 after 20 s, so a
# forced stop that regresses fails the checks below in finite time instead of hanging the test.
echo "case: a TERM-ignoring attempt is forcibly killed with status 124, then the retry recovers"
cat > "$work/ignores-term.py" <<'PY'
import os
import signal
import sys
import time
from pathlib import Path

count = Path(sys.argv[1])
attempt = len(count.read_text().splitlines()) + 1 if count.exists() else 1
with count.open("a") as stream:
    stream.write(f"{os.getpid()}\n")
if attempt == 1:
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    print("partial failed output", flush=True)
    print("TERM ignored", file=sys.stderr, flush=True)
    time.sleep(20)
    sys.exit(3)
else:
    assert sys.argv[2:] == ["an argument with spaces", ""], sys.argv
    assert sys.stdin.read() == "the input\n"
    sys.stdout.write("the recovered value")
PY
for caller_name in bash dash bash-unbuffered; do
  case $caller_name in
    dash) caller_shell="dash -eu" ;;
    *) caller_shell="bash --noprofile --norc -eo pipefail" ;;
  esac
  rm -f "$work/ignores-term.count" "$work/ignores-term.attempts"
  grace_start=$(date +%s)
  grace_status=0
  # shellcheck disable=SC2086 # the two caller command lines above intentionally split
  printf 'the input\n' | PATH="$work/stub:$PATH" CI_RETRY_ATTEMPT_LOG="$work/ignores-term.attempts" \
    $caller_shell -c '
      . "$1/ci-log-guard.sh"
      . "$1/ci-retry.sh"
      if [ "$3" = bash-unbuffered ]; then export CI_RETRY_PERMANENT_ERROR=; fi
      retry_fetch "the TERM-ignoring tool" 1 -- python3 "$2/ignores-term.py" \
        "$2/ignores-term.count" "an argument with spaces" ""
    ' _ "$script_dir" "$work" "$caller_name" > "$work/ignores-term.out" 2> "$work/ignores-term.err" || grace_status=$?
  grace_elapsed=$(($(date +%s) - grace_start))
  echo "  measured ($caller_name): ${grace_elapsed}s, exit $grace_status, $(wc -l < "$work/ignores-term.count") attempts"
  check "$caller_name: the retry recovers after a forced kill" "$(is "$grace_status" 0)"
  check "$caller_name: only the successful output reaches the caller" \
    "$(is "$(cat "$work/ignores-term.out")" 'the recovered value')"
  check "$caller_name: exactly two attempts, forced kill 124 then success 0" \
    "$(is "$(cat "$work/ignores-term.attempts")" $'attempt 1 exit 124\nattempt 2 exit 0')"
  check "$caller_name: the first attempt reports its bound, not an unrelated 137" \
    "$(contains "$(cat "$work/ignores-term.err")" '^the TERM-ignoring tool: attempt 1 of 5 reached its 1s bound (exit 124); 4 attempts left$')"
  check "$caller_name: the bound plus five-second kill grace ends the attempt" \
    "$(in_grace_window "$grace_elapsed")"
  check "$caller_name: the TERM-ignoring process is no longer alive" \
    "$(gone "$work/ignores-term.count")"
done

echo "case: an ordinary 137 failure is preserved, even if its stderr claims a timeout"
cat > "$work/exits-137" <<'SH'
#!/bin/sh
echo attempt >> "$1"
printf "timeout: sending signal KILL to command 'bash'\n" >&2
exit 137
SH
chmod +x "$work/exits-137"
for pattern in '^unused$' ''; do
  : > "$work/exits-137.count"
  status137=0
  CI_RETRY_PERMANENT_ERROR="$pattern" CI_RETRY_ATTEMPT_LOG="$work/exits-137.attempts" \
    PATH="$work/stub:$PATH" retry_fetch "the 137 tool" 30 -- "$work/exits-137" \
    "$work/exits-137.count" > "$work/exits-137.out" 2> "$work/exits-137.err" || status137=$?
  check "137 (pattern '$pattern'): five attempts keep the command's status" \
    "$(is "$status137|$(wc -l < "$work/exits-137.count")" '137|5')"
  check "137 (pattern '$pattern'): no fabricated timeout" \
    "$(is "$(contains "$(cat "$work/exits-137.err")" 'reached its .*bound')" false)"
  check "137 (pattern '$pattern'): the exhaustion error retains 137" \
    "$(is "$(tail -n 1 "$work/exits-137.err")" '::error::the 137 tool failed to download after 5 attempts (last exit 137)')"
done

echo "case: the private timer channel preserves the command's locale and the caller's fd 3"
for locale in unset C.UTF-8; do
  locale_value=$(
    if [ "$locale" = unset ]; then unset LC_ALL; else export LC_ALL=$locale; fi
    exec 3> "$work/caller-fd"
    retry_fetch "the locale reader" 5 -- sh -c 'printf "%s" "${LC_ALL-unset}"' 2> "$work/locale.err"
    printf 'caller fd 3 survived\n' >&3
  )
  check "$locale: the command sees the original locale" "$(is "$locale_value" "$locale")"
  check "$locale: the caller keeps its fd 3" "$(is "$(cat "$work/caller-fd")" 'caller fd 3 survived')"
done

echo "case: an LC_ALL the caller set and never exported stays out of the command's environment"
for caller_shell in "bash --noprofile --norc -eo pipefail" "dash -eu"; do
  # shellcheck disable=SC2086 # the two caller command lines above intentionally split
  unexported_value=$(env -u LC_ALL $caller_shell -c '
      . "$1/ci-log-guard.sh"
      . "$1/ci-retry.sh"
      LC_ALL=C
      sh -c "$2" direct
      retry_fetch "the locale reader" 5 -- sh -c "$2" helper
    ' _ "$script_dir" 'printf "%s=%s;" "$0" "${LC_ALL-unset}"' 2> "$work/locale.err")
  check "${caller_shell%% *}: an unexported LC_ALL reaches neither a direct child nor the command" \
    "$(is "$unexported_value" 'direct=unset;helper=unset;')"
done

echo "case: exported functions match direct Bash execution under bash and dash callers"
for caller_shell in "bash --noprofile --norc -eo pipefail" "dash -eu"; do
  function_value=$(
    f() { printf 'exported-function-ok'; }
    export -f f
    # dash discards BASH_FUNC_* on startup, before sourcing the helper. Compare against its
    # direct child too: retry_fetch must not change either caller's existing behavior.
    # shellcheck disable=SC2086 # the two caller command lines above intentionally split
    PATH="$work/stub:$PATH" $caller_shell -c '
      . "$1/ci-log-guard.sh"
      . "$1/ci-retry.sh"
      direct_status=0
      direct=$(bash -c f 2> /dev/null) || direct_status=$?
      helper_status=0
      actual=$(retry_fetch "the exported function" 5 -- bash -c f 2> "$2/function.err") || helper_status=$?
      printf "%s:%s|%s:%s" "$direct_status" "$direct" "$helper_status" "$actual"
    ' _ "$script_dir" "$work"
  )
  case $caller_shell in
    bash*) function_expected='0:exported-function-ok|0:exported-function-ok' ;;
    dash*) function_expected='127:|127:' ;;
  esac
  check "${caller_shell%% *}: the exported function has the same status and value as a direct child" \
    "$(is "$function_value" "$function_expected")"
done

echo "case: shell options stay exact and BASH_ENV runs only for the target Bash"
cat > "$work/read-shell-options.py" <<'PY'
import os

for name in ("SHELLOPTS", "BASHOPTS"):
    print(f"{name}={os.environ.get(name, '<unset>')}")
PY
printf 'printf "startup\\n" >> "$RETRY_STARTUPS"\n' > "$work/retry-bash-env"
for caller_shell in "bash --noprofile --norc -eo pipefail" "dash -eu"; do
  inheritance_value=$(
    set -o pipefail
    set +B
    shopt -s nullglob
    export SHELLOPTS BASHOPTS
    # shellcheck disable=SC2086 # the two caller command lines above intentionally split
    PATH="$work/stub:$PATH" $caller_shell -c '
      . "$1/ci-log-guard.sh"
      . "$1/ci-retry.sh"
      expected=$(python3 "$2/read-shell-options.py")
      actual=$(retry_fetch "the shell option reader" 5 -- python3 "$2/read-shell-options.py" 2> "$2/options.err")
      if [ "$expected" = "$actual" ]; then printf "options=exact;"; else printf "options=changed;"; fi
      export BASH_ENV="$2/retry-bash-env" RETRY_STARTUPS="$2/startups"
      : > "$RETRY_STARTUPS"
      retry_fetch "the non-Bash target" 5 -- python3 -c "pass" 2> "$2/startup.err"
      printf "nonbash=%s;" "$(wc -l < "$RETRY_STARTUPS")"
      : > "$RETRY_STARTUPS"
      retry_fetch "the Bash target" 5 -- bash -c ":" 2> "$2/startup.err"
      printf "bash=%s;" "$(wc -l < "$RETRY_STARTUPS")"
    ' _ "$script_dir" "$work"
  )
  check "${caller_shell%% *}: exported SHELLOPTS and BASHOPTS retain their original strings" \
    "$(contains "$inheritance_value" '^options=exact;')"
  check "${caller_shell%% *}: no bridge startup, no non-Bash startup, and one target Bash startup" \
    "$(contains "$inheritance_value" ';nonbash=0;bash=1;$')"
done

echo "case: a permanent answer still ends after one attempt through the private timer channel"
permanent_status=0
CI_RETRY_ATTEMPT_LOG="$work/grace-permanent.attempts" PATH="$work/stub:$PATH" \
  retry_fetch "the missing tool" 5 -- sh -c \
  'printf "error: GET https://example.invalid/tool - 404\n" >&2; exit 1' \
  > "$work/grace-permanent.out" 2> "$work/grace-permanent.err" || permanent_status=$?
check "a permanent answer keeps its command status and stops the ladder" \
  "$(is "$permanent_status|$(cat "$work/grace-permanent.attempts")" '1|attempt 1 exit 1')"
check "the refusal names the permanent answer, not a timeout" \
  "$(contains "$(cat "$work/grace-permanent.err")" 'with an answer no retry changes (exit 1): error: GET https://example.invalid/tool - 404$')"

echo "case: BusyBox keeps its forced-kill status and still bounds a TERM-ignoring attempt"
mkdir -p "$work/grace-busybox"
ln -s "$(command -v busybox)" "$work/grace-busybox/timeout"
rm -f "$work/ignores-term.count" "$work/ignores-term.attempts"
grace_start=$(date +%s)
printf 'the input\n' | PATH="$work/grace-busybox:$work/stub:$PATH" \
  CI_RETRY_ATTEMPT_LOG="$work/ignores-term.attempts" \
  retry_fetch "the BusyBox TERM-ignoring tool" 1 -- python3 "$work/ignores-term.py" \
  "$work/ignores-term.count" "an argument with spaces" "" \
  > "$work/ignores-term.out" 2> "$work/ignores-term.err"
grace_elapsed=$(($(date +%s) - grace_start))
echo "  measured (BusyBox timeout): ${grace_elapsed}s, $(wc -l < "$work/ignores-term.count") attempts"
check "BusyBox: forced kill stays 137, then the retry recovers" \
  "$(is "$(cat "$work/ignores-term.attempts")" $'attempt 1 exit 137\nattempt 2 exit 0')"
check "BusyBox: the bound plus five-second grace ends the attempt" \
  "$(in_grace_window "$grace_elapsed")"
check "BusyBox: the caller receives only the successful value" \
  "$(is "$(cat "$work/ignores-term.out")" 'the recovered value')"
# END KILL-GRACE REGRESSIONS

# ------------------------------------------------------------------------------------------------
# AN ANSWER NO RETRY CHANGES. A 404, a
# 401, a 403 that is no rate limit, a file of another sha256 or a registry's manifest unknown ends
# a ladder at the attempt that got it: one request, or one download where a digest is checked,
# and a failure that names the answer. A transient fault is still retried at the five-attempt
# floor, and one
# that lasts still fails after the fifth attempt. Every case counts what it ran: the requests a
# local stand-in logged, or the runs of a stand-in command, and `sleep` is the stub above, so the
# ladders' waits cost nothing.
#
# The answers are the tools' own standard error, captured and kept in
# .github/scripts/testdata/permanent-answers/ (its README names each one's tool, version and
# command): a `.permanent.stderr` file must end the ladder, a `.transient.stderr` one must not.
answers="$script_dir/testdata/permanent-answers"
repository=$(cd "$script_dir/../.." && pwd)

# The command a case runs in place of a tool: it appends a line to the count file it is given,
# prints the sample it is given on standard error, as the tool printed it, and exits 1.
cat > "$work/answering" <<'SH'
#!/bin/sh
echo attempt >> "$2"
cat "$1" >&2
exit 1
SH
chmod +x "$work/answering"

# starts_a_line <file> <text>: true where a line of the file starts with the text, the line
# retry_fetch's `::error::` quotes, each control character a space and cut at 300 characters.
starts_a_line() {
  ANSWER_TEXT=$2 awk '{ gsub(/[[:cntrl:]]/, " ") } index($0, ENVIRON["ANSWER_TEXT"]) == 1 { found = 1 } END { print found ? "true" : "false" }' "$1"
}

echo "case: retry_fetch's default pattern ends the ladder at each tool's answer no retry changes, and at no fault a retry can outlast"
for sample in "$answers"/*.stderr; do
  name=${sample##*/}
  : > "$work/answering.count"
  set +e
  PATH="$work/stub:$PATH" retry_fetch "the $name stand-in" 5 -- \
    "$work/answering" "$sample" "$work/answering.count" > /dev/null 2> "$work/answering.err"
  answered=$?
  set -e
  made=$(grep -c . "$work/answering.count" || true)
  case $name in
    *.permanent.stderr)
      quoted=$(sed -n "s/^::error::the $name stand-in failed on attempt 1 of 5 with an answer no retry changes (exit 1): //p" "$work/answering.err")
      check "$name: one attempt, its status, and an ::error:: quoting the tool's own line" \
        "$(is "$made|$answered|$([ -n "$quoted" ] && starts_a_line "$sample" "$quoted")" "1|1|true")"
      ;;
    *)
      check "$name: five attempts, and the ladder's own ::error:: of exhaustion" \
        "$(is "$made|$answered|$(tail -n 1 "$work/answering.err")" \
          "5|1|::error::the $name stand-in failed to download after 5 attempts (last exit 1)")"
      ;;
  esac
done

echo "case: a caller that sets CI_RETRY_PERMANENT_ERROR empty reads no answer, and retries curl's 404"
: > "$work/answering.count"
set +e
CI_RETRY_PERMANENT_ERROR='' PATH="$work/stub:$PATH" retry_fetch "the unread stand-in" 5 -- \
  "$work/answering" "$answers/curl-404.permanent.stderr" "$work/answering.count" > /dev/null 2> "$work/answering.err"
set -e
check "five attempts" "$(is "$(grep -c . "$work/answering.count" || true)" 5)"

# The stand-in origin of the request-counting cases: python3 origin.py <plan> <port file> <log>.
# Each line of the plan is `<path> <status>... [@<file>]`: the path's n-th request since the plan
# was written (the log, which `plan` empties, counts them) is answered with its n-th status, the
# last one again after them, a 2xx with that file's bytes (or `the bytes`), anything else with a
# short body; a HEAD gets the same status and no body. A path the plan does not name is answered
# 404. Every request's path goes to the log, a line each.
cat > "$work/origin.py" <<'PY'
import http.server
import sys

plan_file, port_file, log_file = sys.argv[1:4]


class Handler(http.server.BaseHTTPRequestHandler):
    def answer(self, with_body):
        with open(log_file, "a") as log:
            log.write(self.path + "\n")
        with open(log_file) as log:
            index = sum(1 for line in log if line.rstrip("\n") == self.path) - 1
        plans = {}
        with open(plan_file) as handle:
            for line in handle:
                words = line.split()
                if words:
                    plans[words[0]] = words[1:]
        steps = plans.get(self.path, ["404"])
        body_file = steps[-1][1:] if steps[-1].startswith("@") else None
        codes = [step for step in steps if not step.startswith("@")]
        code = int(codes[min(index, len(codes) - 1)])
        if 200 <= code < 300:
            body = open(body_file, "rb").read() if body_file else b"the bytes\n"
        else:
            body = f"status {code}\n".encode()
        self.send_response(code)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if with_body:
            self.wfile.write(body)

    def do_GET(self):
        self.answer(True)

    def do_HEAD(self):
        self.answer(False)

    def log_message(self, *args):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(port_file + ".tmp", "w") as handle:
    handle.write(str(server.server_address[1]))
import os
os.rename(port_file + ".tmp", port_file)
server.serve_forever()
PY
: > "$work/origin.plan"
: > "$work/origin.log"
python3 "$work/origin.py" "$work/origin.plan" "$work/origin.port" "$work/origin.log" &
origin_pid=$!
trap 'kill "$origin_pid" 2> /dev/null || true; rm -rf "$work"' EXIT
for _ in $(seq 100); do
  [ -s "$work/origin.port" ] && break
  sleep 0.05
done
origin="http://127.0.0.1:$(cat "$work/origin.port")"
# plan <line>...: this case's plan, its log emptied. requests <path>: how many the origin logged.
plan() {
  printf '%s\n' "$@" > "$work/origin.plan"
  : > "$work/origin.log"
}
requests() { grep -cxF "$1" "$work/origin.log" || true; }

echo "case: retry_fetch around curl -f: a 404 is one request, and the failure names it"
plan '/missing 404'
set +e
PATH="$work/stub:$PATH" retry_fetch "the missing file" 5 -- curl -fsS -o "$work/got" "$origin/missing" 2> "$work/curl.err"
curl_status=$?
set -e
check "one request" "$(is "$(requests /missing)" 1)"
check "curl's status, 22" "$(is "$curl_status" 22)"
check "and an ::error:: quoting curl's 404" \
  "$(is "$(tail -n 1 "$work/curl.err")" '::error::the missing file failed on attempt 1 of 5 with an answer no retry changes (exit 22): curl: (22) The requested URL returned error: 404')"

echo "case: retry_fetch around curl -f: a 503 twice and then the file is three requests, and the bytes"
plan '/flapping 503 503 200'
rm -f "$work/got"
set +e
PATH="$work/stub:$PATH" retry_fetch "the flapping file" 5 -- curl -fsS -o "$work/got" "$origin/flapping" 2> /dev/null
curl_status=$?
set -e
check "three requests" "$(is "$(requests /flapping)" 3)"
check "exit 0 and the bytes" "$(is "$curl_status|$(cat "$work/got" 2> /dev/null)" '0|the bytes')"

echo "case: retry_fetch around curl -f: a 503 on every request is five requests, and still fails"
plan '/down 503'
set +e
PATH="$work/stub:$PATH" retry_fetch "the file of a host that stays down" 5 -- curl -fsS -o "$work/got" "$origin/down" 2> "$work/curl.err"
curl_status=$?
set -e
check "five requests" "$(is "$(requests /down)" 5)"
check "curl's status, 22, and the ladder's ::error:: of exhaustion" \
  "$(is "$curl_status|$(tail -n 1 "$work/curl.err")" '22|::error::the file of a host that stays down failed to download after 5 attempts (last exit 22)')"

echo "case: CI_RETRY_PERMANENT_ANSWER: a command that writes its word there ends the ladder, quoted; an earlier word is emptied"
cat > "$work/worded" <<'SH'
#!/bin/sh
echo attempt >> "$2"
[ -z "$1" ] || printf '%s\n' "$1" > "$CI_RETRY_PERMANENT_ANSWER"
exit 1
SH
chmod +x "$work/worded"
: > "$work/worded.count"
set +e
CI_RETRY_PERMANENT_ANSWER="$work/worded.answer" PATH="$work/stub:$PATH" \
  retry_fetch "the worded stand-in" 5 -- "$work/worded" "GitHub answered HTTP 404 to /x" "$work/worded.count" 2> "$work/worded.err"
set -e
check "a word written by the attempt: one attempt" "$(is "$(grep -c . "$work/worded.count")" 1)"
check "and the ::error:: quotes the word" \
  "$(is "$(tail -n 1 "$work/worded.err")" '::error::the worded stand-in failed on attempt 1 of 5 with an answer no retry changes (exit 1): GitHub answered HTTP 404 to /x')"
printf 'a word an earlier call left\n' > "$work/worded.answer"
: > "$work/worded.count"
set +e
CI_RETRY_PERMANENT_ANSWER="$work/worded.answer" PATH="$work/stub:$PATH" \
  retry_fetch "the unworded stand-in" 5 -- "$work/worded" "" "$work/worded.count" 2> /dev/null
set -e
check "a word left before the call is emptied before the first attempt: five attempts" \
  "$(is "$(grep -c . "$work/worded.count")" 5)"

echo "case: install-frozen-bun.sh: Bun's 404, integrity failure and stale lockfile are one attempt; its 503 is five"
mkdir -p "$work/bun-bin"
cat > "$work/bun-bin/bun" <<'SH'
#!/bin/sh
echo attempt >> "$BUN_COUNT"
[ -z "$BUN_SAMPLE" ] || { cat "$BUN_SAMPLE" >&2; exit 1; }
SH
chmod +x "$work/bun-bin/bun"
for sample in bun-404.permanent bun-integrity.permanent bun-frozen.permanent bun-503.transient; do
  : > "$work/bun.count"
  set +e
  BUN_COUNT="$work/bun.count" BUN_SAMPLE="$answers/$sample.stderr" PATH="$work/bun-bin:$work/stub:$PATH" \
    "$script_dir/install-frozen-bun.sh" 60 > /dev/null 2> "$work/bun.err"
  bun_status=$?
  set -e
  case $sample in
    *.permanent)
      check "$sample: one attempt, exit 1, the reason named" \
        "$(is "$(grep -c . "$work/bun.count")|$bun_status|$(tail -n 1 "$work/bun.err")" \
          "1|1|::error::bun install --frozen-lockfile failed on attempt 1 of 5 (exit 1): an answer no retry changes, which retry_fetch's ::error:: above names.")"
      ;;
    *)
      check "$sample: five attempts, exit 1, every attempt failed" \
        "$(is "$(grep -c . "$work/bun.count")|$bun_status|$(tail -n 1 "$work/bun.err")" \
          "5|1|::error::bun install --frozen-lockfile failed on attempt 5 of 5 (exit 1): every attempt failed.")"
      ;;
  esac
done
: > "$work/bun.count"
BUN_COUNT="$work/bun.count" BUN_SAMPLE='' PATH="$work/bun-bin:$work/stub:$PATH" \
  "$script_dir/install-frozen-bun.sh" 60 > /dev/null 2>&1
check "a Bun that installs: one attempt, exit 0" "$(is "$(grep -c . "$work/bun.count")" 1)"

# action_run <action.yml>: the `run:` text of the action's first step, which the cases below run
# as the composite action's bash does, `bash --noprofile --norc -eo pipefail`.
action_run() {
  PYTHONDONTWRITEBYTECODE=1 python3 -c '
import sys, yaml
with open(sys.argv[1]) as handle:
    print(yaml.safe_load(handle)["runs"]["steps"][0]["run"])
' "$1"
}

# .github/actions/install-omp fetches the release archive through retry_fetch and holds it to
# its pinned sha256 once, after the fetch. Its run text is driven against the origin above with
# one word of it put there, GitHub's release host, in a checkout of two files: `.omp-pin` and the
# worker Dockerfile's ARG OMP_SHA256, the sha256 of an archive this case builds.
omp_run="$work/install-omp.sh"
action_run "$repository/.github/actions/install-omp/action.yml" | sed 's|https://github\.com/|$OMP_RELEASES/|' > "$omp_run"
check "install-omp's run text names GitHub's release host once, the word this case puts on its origin" \
  "$(is "$(grep -c 'OMP_RELEASES' "$omp_run")" 1)"
omp_checkout="$work/omp-checkout"
mkdir -p "$omp_checkout/packages/daemon/docker" "$work/omp-archive/omp-v1.2.3/bin"
printf 'github:o/r@1.2.3\n' > "$omp_checkout/.omp-pin"
printf '#!/bin/sh\necho omp 1.2.3\n' > "$work/omp-archive/omp-v1.2.3/bin/omp"
chmod +x "$work/omp-archive/omp-v1.2.3/bin/omp"
tar -czf "$work/omp.tar.gz" -C "$work/omp-archive" omp-v1.2.3
printf 'other bytes\n' > "$work/omp-other.tar.gz"
printf 'ARG OMP_SHA256=%s\n' "$(sha256sum "$work/omp.tar.gz" | cut -d ' ' -f 1)" > "$omp_checkout/packages/daemon/docker/worker.Dockerfile"
omp_path=/o/r/releases/download/v1.2.3/omp-v1.2.3-linux-x64.tar.gz
run_omp() {
  mkdir -p "$work/omp-temp"
  : > "$work/omp-env"
  set +e
  out=$(cd "$omp_checkout" && env OMP_RELEASES="$origin" RUNNER_TEMP="$work/omp-temp" GITHUB_ENV="$work/omp-env" \
    GITHUB_ACTION_PATH="$repository/.github/actions/install-omp" PATH="$work/stub:$PATH" \
    bash --noprofile --norc -eo pipefail "$omp_run" 2>&1)
  status=$?
  set -e
}

echo "case: install-omp: a 404 of the archive is one request, and installs nothing"
plan "$omp_path 404"
run_omp
check "fails" "$(is "$status" 1)"
check "after one request" "$(is "$(requests "$omp_path")" 1)"
check "naming curl's 404" "$(contains "$out" 'with an answer no retry changes (exit 22): curl: (22) The requested URL returned error: 404$')"
check "and installs nothing" "$(is "$(cat "$work/omp-env")" '')"

echo "case: install-omp: an archive of another sha256 is one download, refused"
plan "$omp_path 200 @$work/omp-other.tar.gz"
run_omp
check "fails" "$(is "$status" 1)"
check "after one download" "$(is "$(requests "$omp_path")" 1)"
check "naming the sha256 it read and the pinned one" "$(contains "$out" '^::error file=packages/daemon/docker/worker.Dockerfile::install-omp: the archive of github:o/r@1.2.3 has sha256 ')"
check "and installs nothing" "$(is "$(cat "$work/omp-env")" '')"

echo "case: install-omp: a 503 and then the archive is two requests, and installs it"
plan "$omp_path 503 200 @$work/omp.tar.gz"
run_omp
check "exits 0" "$(is "$status" 0)"
check "after two requests" "$(is "$(requests "$omp_path")" 2)"
check "and exports the installed omp" "$(contains "$(cat "$work/omp-env")" '^LEGION_TEST_OMP=.*/omp/bin/omp$')"

echo "case: install-omp: a 503 on every request is five requests, and still fails"
plan "$omp_path 503"
run_omp
check "fails" "$(is "$status" 1)"
check "after five requests" "$(is "$(requests "$omp_path")" 5)"
check "with the ladder's ::error:: of exhaustion" "$(contains "$out" '^::error::the release archive of github:o/r@1.2.3 failed to download after 5 attempts (last exit 22)$')"

# .github/actions/pull-test-images pulls each image through retry_fetch with its own pattern. Its
# run text is driven with a docker on PATH that counts its pulls and prints what Docker printed.
pull_run="$work/pull-test-images.sh"
action_run "$repository/.github/actions/pull-test-images/action.yml" > "$pull_run"
mkdir -p "$work/docker-bin"
cat > "$work/docker-bin/docker" <<'SH'
#!/bin/sh
echo pull >> "$DOCKER_COUNT"
[ -z "$DOCKER_SAMPLE" ] || { cat "$DOCKER_SAMPLE" >&2; exit 1; }
SH
chmod +x "$work/docker-bin/docker"
echo "case: pull-test-images: Docker's manifest unknown, denial and digest mismatches are one pull; its EOF and timeout five"
for sample in "$answers"/docker-pull-*.stderr; do
  name=${sample##*/}
  : > "$work/docker.count"
  set +e
  env DOCKER_COUNT="$work/docker.count" DOCKER_SAMPLE="$sample" CONSTS='' IMAGES='ghcr.io/example/image@sha256:0' \
    GITHUB_ACTION_PATH="$repository/.github/actions/pull-test-images" PATH="$work/docker-bin:$work/stub:$PATH" \
    bash --noprofile --norc -eo pipefail "$pull_run" > /dev/null 2>&1
  pull_status=$?
  set -e
  case $name in
    *.permanent.stderr) want=1 ;;
    *) want=5 ;;
  esac
  check "$name: $want pull(s), and the step fails" "$(is "$(grep -c . "$work/docker.count")|$pull_status" "$want|1")"
done
: > "$work/docker.count"
env DOCKER_COUNT="$work/docker.count" DOCKER_SAMPLE='' CONSTS='' IMAGES='ghcr.io/example/image@sha256:0' \
  GITHUB_ACTION_PATH="$repository/.github/actions/pull-test-images" PATH="$work/docker-bin:$work/stub:$PATH" \
  bash --noprofile --norc -eo pipefail "$pull_run" > /dev/null 2>&1
check "a pull that succeeds: one pull, exit 0" "$(is "$(grep -c . "$work/docker.count")" 1)"

# .github/actions/install-tmux runs its two apt phases through retry_fetch under the default
# pattern. Its run text is driven with a tmux that cannot report its version, a sudo that runs
# its words, and an apt-get whose index read counts itself and prints what apt printed.
tmux_run="$work/install-tmux.sh"
action_run "$repository/.github/actions/install-tmux/action.yml" > "$tmux_run"
mkdir -p "$work/tmux-bin"
printf '#!/bin/sh\nexit 1\n' > "$work/tmux-bin/tmux"
printf '#!/bin/sh\nexec "$@"\n' > "$work/tmux-bin/sudo"
cat > "$work/tmux-bin/apt-get" <<'SH'
#!/bin/sh
case " $* " in
  *" update "*)
    echo update >> "$APT_COUNT"
    cat "$APT_SAMPLE" >&2
    exit 100
    ;;
esac
exit 0
SH
chmod +x "$work/tmux-bin/tmux" "$work/tmux-bin/sudo" "$work/tmux-bin/apt-get"
echo "case: install-tmux: apt's 404 is one index read, from a trusted or a signed source, and so are a refused InRelease, an index's 404 at both its URLs and a Release 404 on every mirror; a 503, an InRelease 503, a Release 503 after an InRelease 404 or on the next mirror, an index file's failure after a by-hash 404 (a 503, a Hash Sum mismatch, a short file or a method that died), a rejected InRelease beside a by-hash 404 and a Hash Sum mismatch alone are five"
for sample in apt-404.permanent apt-signed-404.permanent apt-signed-inrelease-403.permanent apt-by-hash-404-404.permanent apt-noble-mirror-release-404.permanent apt-503.transient apt-signed-503.transient apt-signed-release-503.transient apt-noble-mirror-release-404-503.transient apt-by-hash-404-503.transient apt-noble-by-hash-404-503.transient apt-by-hash-404-mismatch.transient apt-noble-by-hash-404-mismatch.transient apt-by-hash-404-size.transient apt-by-hash-404-method-died.transient apt-by-hash-404-nosplit.transient apt-hash-sum-mismatch.transient; do
  : > "$work/apt.count"
  set +e
  env APT_COUNT="$work/apt.count" APT_SAMPLE="$answers/$sample.stderr" \
    GITHUB_ACTION_PATH="$repository/.github/actions/install-tmux" PATH="$work/tmux-bin:$work/stub:$PATH" \
    bash --noprofile --norc -eo pipefail "$tmux_run" > /dev/null 2>&1
  apt_status=$?
  set -e
  case $sample in
    *.permanent) want=1 ;;
    *) want=5 ;;
  esac
  check "$sample: $want index read(s), and apt's status" "$(is "$(grep -c . "$work/apt.count")|$apt_status" "$want|100")"
done

# ------------------------------------------------------------------------------------------------
# THE DOCKERFILES' INLINE retry(). Each network RUN of packages/daemon/docker/worker.Dockerfile,
# packages/envoy/docker/Dockerfile, packages/envoy/infra/host/heldportwrapper/Dockerfile,
# .github/docker/browser.Dockerfile and .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
# opens with a copy of one function and a `permanent` pattern of
# its own (worker.Dockerfile's paragraph THE INLINE retry()). Every copy is read off its file as
# Docker reads the RUN — continued lines joined, comment lines inside it dropped — and each copy's
# function text must be the first copy's, so a copy that drifts fails here. Then each copy is run,
# its RUN's own pattern before it, under dash and under BusyBox's sh with BusyBox's grep, cat,
# rm, mktemp and timeout, the shells and tools of the images' bases, against the stand-in command
# above: for each tool the RUN's retried commands run (curl, apt-get, git, bun, go and its notices
# script, npm, apk, uv, Playwright's installer, corepack's shims and the Google Cloud SDK's
# install.sh), each of that tool's permanent answers is one attempt and each transient one five. A
# RUN whose retried commands run no tool with captured answers fails a check that names it:
# nothing here could drive its pattern.
#
# One more case runs the first copy, which every copy equals by the check above, under dash with
# GNU timeout and under BusyBox's sh with BusyBox's timeout, as `retry 1` with the stubbed sleeps,
# against the kill-grace cases' ignores-term.py: its first attempt ignores TERM and ends itself
# only after 20 s, and its second succeeds. The copy must KILL the first attempt five seconds
# after its 1 s bound, print that it failed and return 0 from the second, so the whole call takes
# 6 to 9 s. A copy whose timeout sends TERM alone runs that attempt its whole 20 s and fails here,
# in finite time.
#
# The copy's sleeps are stubbed by a shell function, `sleep() { :; }`, written ahead of the RUN's
# text, and not by a `sleep` on PATH as the cases above stub them: the BusyBox of GitHub's
# ubuntu-24.04 runner is built to run its own applets before it searches PATH, so its sh never
# runs a stub there, while dash and BusyBox's sh both find a function before any command of that
# name. The copy's text itself stays as its Dockerfile has it. Every tool above has a transient
# answer, which the real sleeps would hold for 10 + 20 + 40 + 80 = 150 s, so each run of a copy
# must end within 10 s across its answers: a shell that sleeps for real fails a check that names
# the copy and the shell at the first copy it runs.
PYTHONDONTWRITEBYTECODE=1 python3 - "$repository" "$work/copies" <<'PY'
import os
import re
import sys

repository, out = sys.argv[1:3]
os.makedirs(out)
files = ["packages/daemon/docker/worker.Dockerfile", "packages/envoy/docker/Dockerfile",
         "packages/envoy/infra/host/heldportwrapper/Dockerfile", ".github/docker/browser.Dockerfile",
         ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile"]
# Each RUN must hold exactly its tools' pieces of the helper's default, in the same order.
with open(os.path.join(repository, ".github/scripts/ci-retry.sh")) as handle:
    pieces = [(tool.split()[0].lower(), pattern.removeprefix("|")) for tool, pattern in re.findall(
        r"^  # ([^\n]+)\n  permanent_default=(?:\$permanent_default)?'([^'\n]*)'", handle.read(), re.M)]
# The tool of each retried command: its command word, the first that is no `env` and no
# assignment, by its base name (corepack's shims, the loop's "$shim" among them, are corepack's),
# or Playwright where any word of the command ends playwright-core/cli.js, the installer node runs.
tools = {"curl": "curl", "apt-get": "apt", "git": "git", "bun": "bun", "go": "go", "go-third-party-notices.sh": "go",
         "npm": "npm", "apk": "apk", "uv": "uv", '"$shim"': "corepack", "pnpm": "corepack",
         "pnpx": "corepack", "yarn": "corepack", "yarnpkg": "corepack", "install.sh": "gcloud"}
copy = 0
for name in files:
    with open(os.path.join(repository, name)) as handle:
        lines = handle.read().split("\n")
    logical, start, number = [], None, 0
    for number, line in enumerate(lines, 1):
        if start is not None and line.lstrip().startswith("#"):
            continue
        if start is None:
            start, logical = number, []
        if line.endswith("\\"):
            logical.append(line[:-1])
            continue
        logical.append(line)
        text = "".join(logical)
        begin = text.find("retry() {")
        if text.startswith("RUN ") and begin >= 0:
            end = text.index("done; }", begin) + len("done; }")
            pattern = re.search(r"permanent='([^']*)'", text[:begin])
            ran = set()
            for command in re.findall(r"retry [0-9]+ \"[^\"]*\" ([^;&|)]*)", text):
                words = command.split()
                if any(word.endswith("playwright-core/cli.js") for word in words):
                    ran.add("playwright")
                    continue
                for word in words:
                    if word == "env" or re.match(r"^[A-Z_]+=", word):
                        continue
                    ran.add(tools.get(os.path.basename(word), "none"))
                    break
            copy += 1
            base = os.path.join(out, str(copy))
            with open(base + ".where", "w") as f:
                f.write(f"{name}:{start}\n")
            with open(base + ".function", "w") as f:
                f.write(text[begin:end] + "\n")
            with open(base + ".pattern", "w") as f:
                f.write("MISSING\n" if pattern is None else pattern.group(1) + "\n")
            with open(base + ".expected", "w") as f:
                f.write("|".join(piece for tool, piece in pieces if tool in ran) + "\n")
            with open(base + ".tools", "w") as f:
                f.write(" ".join(sorted(ran - {"none"})) + "\n")
        start = None
print(copy)
PY
copies=$(find "$work/copies" -name '*.where' | wc -l | tr -d ' ')
echo "  measured: $copies copies of retry() in the five Dockerfiles"
for file in packages/daemon/docker/worker.Dockerfile packages/envoy/docker/Dockerfile \
  packages/envoy/infra/host/heldportwrapper/Dockerfile .github/docker/browser.Dockerfile \
  .github/pgvector-textsearch/pgvector-textsearch.Dockerfile; do
  check "$file holds a copy of retry()" \
    "$([ "$(grep -lx "$file:[0-9]*" "$work/copies"/*.where | wc -l)" -ge 1 ] && echo true || echo false)"
done
# Each copy greps the attempt with `!` for the marks of a transient fault, for a per-URI failure
# line whose reason is no refusal, and for an apt `E:` line that no refusal prints, any of which
# keeps an answer no retry changes from ending the RUN; they are retry_fetch's `transient`,
# `refused` and `refused_errors`, so both keep one list.
copy_veto=$(grep -o "! grep -Eiq -e '[^']*'" "$work/copies/1.function" | sed "s/^! grep -Eiq -e '//; s/'\$//")
helper_veto=$(grep "^  local transient='" "$repository/.github/scripts/ci-retry.sh" | sed "s/^  local transient='//; s/'\$//")
check "the copies' retry() greps with retry_fetch's transient marks, character for character" \
  "$([ -n "$helper_veto" ] && [ "$copy_veto" = "$helper_veto" ] && echo true || echo false)"
copy_refused=$(grep -o "! grep -F 'URI%20Failure' \"\$e\" | grep -Eiv -e '[^']*'" "$work/copies/1.function" | sed "s/^.* grep -Eiv -e '//; s/'\$//")
helper_refused=$(grep "^  local refused='" "$repository/.github/scripts/ci-retry.sh" | sed "s/^  local refused='//; s/'\$//")
check "the copies' retry() reads each per-URI failure line with retry_fetch's refusals, character for character" \
  "$([ -n "$helper_refused" ] && [ "$copy_refused" = "$helper_refused" ] && echo true || echo false)"
copy_errors=$(grep -o "! grep -E '^E: ' \"\$e\" | grep -Ev -e '[^']*'" "$work/copies/1.function" | sed "s/^.* grep -Ev -e '//; s/'\$//")
helper_errors=$(grep "^  local refused_errors='" "$repository/.github/scripts/ci-retry.sh" | sed "s/^  local refused_errors='//; s/'\$//")
check "the copies' retry() reads each apt error line with retry_fetch's refused forms, character for character" \
  "$([ -n "$helper_errors" ] && [ "$copy_errors" = "$helper_errors" ] && echo true || echo false)"
mkdir -p "$work/busybox-bin"
for applet in grep cat rm mktemp timeout; do ln -s "$(command -v busybox)" "$work/busybox-bin/$applet"; done
# copy_shell <dash|busybox> <script>: sets run to the command line that runs the script under that
# shell, and path to the PATH it runs on, BusyBox's applets first under BusyBox's sh.
copy_shell() {
  if [ "$1" = dash ]; then
    run=(dash "$2") path=$PATH
  else
    run=(busybox sh "$2") path="$work/busybox-bin:$PATH"
  fi
}
for (( n = 1; n <= copies; n++ )); do
  where=$(cat "$work/copies/$n.where")
  check "$where: its retry() is the first copy's, word for word" \
    "$(cmp -s "$work/copies/1.function" "$work/copies/$n.function" && echo true || echo false)"
  pattern=$(cat "$work/copies/$n.pattern")
  check "$where: its RUN sets its pattern in one shell variable before retry()" \
    "$(is "$([ "$pattern" = MISSING ] && echo missing || echo set)" set)"
  check "$where: its pattern equals its tools' pieces of permanent_default, character for character" \
    "$(cmp -s "$work/copies/$n.pattern" "$work/copies/$n.expected" && echo true || echo false)"
  read -r -a ran < "$work/copies/$n.tools" || ran=()
  samples=()
  for tool in ${ran[@]+"${ran[@]}"}; do
    for sample in "$answers/$tool"-*.stderr; do samples+=("$sample"); done
  done
  check "$where: its retried commands run a tool with captured answers (${ran[*]:-none})" \
    "$([ "${#samples[@]}" -gt 0 ] && echo true || echo false)"
  [ "${#samples[@]}" -gt 0 ] || continue
  # The stub sleep, then the RUN's own start, its pattern and the function, then one call of it,
  # as the RUN calls it.
  {
    printf 'sleep() { :; }\n'
    printf "permanent='%s'; " "$pattern"
    cat "$work/copies/$n.function"
    printf 'retry 5 "the stand-in" "$1" "$2" "$3"\n'
  } > "$work/copy.sh"
  for shell in dash busybox; do
    copy_shell "$shell" "$work/copy.sh"
    wrong='' began=$(date +%s)
    for sample in "${samples[@]}"; do
      : > "$work/answering.count"
      set +e
      PATH="$path" "${run[@]}" "$work/answering" "$sample" "$work/answering.count" > /dev/null 2> "$work/copy.err"
      copy_status=$?
      set -e
      made=$(grep -c . "$work/answering.count" || true)
      case ${sample##*/} in
        *.transient.stderr)
          [ "$made|$copy_status" = "5|1" ] && grep -qx 'the stand-in failed after 5 attempts (last exit 1)' "$work/copy.err" ||
            wrong="$wrong ${sample##*/}"
          ;;
        *)
          [ "$made|$copy_status" = "1|1" ] &&
            grep -qx 'retry: the stand-in: attempt 1 of 5 failed with an answer no retry changes (exit 1)' "$work/copy.err" ||
            wrong="$wrong ${sample##*/}"
          ;;
      esac
    done
    took=$(($(date +%s) - began))
    check "$where under $shell: ${ran[*]}'s permanent answers one attempt each, its transient faults five (${#samples[@]} answers)" \
      "$(is "${wrong:-none}" none)"
    check "$where under $shell: its sleeps are stubbed, so its ${#samples[@]} answers took ${took}s, under 10 s" \
      "$([ "$took" -lt 10 ] && echo true || echo false)"
  done
done

echo "case: the inline retry() kills a TERM-ignoring attempt five seconds after its bound, then retries"
where=$(cat "$work/copies/1.where")
{
  printf 'sleep() { :; }\n'
  cat "$work/copies/1.function"
  printf 'retry 1 "the TERM-ignoring tool" python3 "$1" "$2" "an argument with spaces" ""\n'
} > "$work/kill-copy.sh"
for shell in dash busybox; do
  copy_shell "$shell" "$work/kill-copy.sh"
  rm -f "$work/ignores-term.count"
  inline_status=0
  began=$(date +%s)
  printf 'the input\n' | PATH="$path" "${run[@]}" "$work/ignores-term.py" "$work/ignores-term.count" \
    > "$work/kill-copy.out" 2> "$work/kill-copy.err" || inline_status=$?
  took=$(($(date +%s) - began))
  attempts=$(grep -c . "$work/ignores-term.count" || true)
  echo "  measured (inline retry() under $shell): ${took}s, exit $inline_status, $attempts attempts"
  check "$where under $shell: the bound plus five-second kill grace ends attempt 1, the call taking 6 to 9 s" \
    "$(in_grace_window "$took")"
  check "$where under $shell: it prints that attempt 1 failed" \
    "$(contains "$(cat "$work/kill-copy.err")" '^retry: the TERM-ignoring tool: attempt 1 of 5 failed$')"
  check "$where under $shell: attempt 2 runs, and no third" "$(is "$attempts" 2)"
  check "$where under $shell: retry returns attempt 2's 0" "$(is "$inline_status" 0)"
  check "$where under $shell: the TERM-ignoring process is no longer alive" \
    "$(gone "$work/ignores-term.count")"
done

# The worker image's notices reads and mise download, each a curl through its RUN's own retry():
# the notices stage's fetch and head_check, and the tools stage's `retry 130 "mise download from
# $u" curl ...` line, each read off its RUN with that RUN's `permanent` and retry() before it, and
# run under dash with `set -eu`, as the RUNs set it, against the origin above and the sleep stub,
# which records each wait and sleeps none. gh_raw_url names the origin, fetch writes under
# $NOTICES_IN, and each call's bound, `retry 70` or `retry 130`, is cut to `retry 2`, so an
# attempt that hangs ends in 2 s. Each must end a 404 at its one request, an answer no retry
# changes, with no file left; fail a 501 that lasts after five requests and exactly 10, 20, 40
# and 80 s of sleep; end each attempt at its bound against a host that takes the request and
# answers nothing, five attempts in all; and fetch a 503 and then the file in two requests.
cut=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$repository/packages/daemon/docker/worker.Dockerfile" "$work" <<'PY'
import re
import sys

path, out = sys.argv[1:3]
text = open(path).read().replace("\\\n", "")
ladder = r"permanent='[^']*'; *retry\(\) \{.*?done; \};"
notices_run = re.search(r"^RUN .*    head_check\(\) \{.*$", text, re.M).group(0)
notices = re.search(ladder, notices_run).group(0) + "\n" + re.search(
    r"    fetch\(\) \{.*?    head_check\(\) \{.*?; \};", notices_run).group(0)
notices = notices.replace('"/in/$4"', '"$NOTICES_IN/$4"').replace('retry 70 "', 'retry 2 "')
mise_run = re.search(r'^RUN .*retry [0-9]+ "mise download from \$u" curl .*$', text, re.M).group(0)
mise = re.search(ladder, mise_run).group(0) + "\n" + re.search(
    r'retry [0-9]+ "mise download from \$u" curl [^;]*;', mise_run).group(0)
mise = mise.replace('retry 130 "', 'retry 2 "')
open(out + "/notices.sh", "w").write(notices + "\n")
open(out + "/mise.sh", "w").write(mise + "\n")
print(notices.count('retry 2 "'), mise.count('retry 2 "'))
PY
)
check "the notices RUN's fetch and head_check and the mise RUN's download are read off the file, each bound cut to 2 s" \
  "$(is "$cut" '2 1')"
# A host that takes each request and answers nothing: each connection is a line of its log, held
# open until the client closes it.
cat > "$work/silent.py" <<'PY'
import os
import socketserver
import sys

port_file, log_file = sys.argv[1:3]


class Handler(socketserver.BaseRequestHandler):
    def handle(self):
        with open(log_file, "a") as log:
            log.write("connection\n")
        while self.request.recv(65536):
            pass


socketserver.ThreadingTCPServer.daemon_threads = True
server = socketserver.ThreadingTCPServer(("127.0.0.1", 0), Handler)
with open(port_file + ".tmp", "w") as handle:
    handle.write(str(server.server_address[1]))
os.rename(port_file + ".tmp", port_file)
server.serve_forever()
PY
: > "$work/silent.log"
python3 "$work/silent.py" "$work/silent.port" "$work/silent.log" &
silent_pid=$!
trap 'kill "$origin_pid" "$silent_pid" 2> /dev/null || true; rm -rf "$work"' EXIT
for _ in $(seq 100); do
  [ -s "$work/silent.port" ] && break
  sleep 0.05
done
silent="http://127.0.0.1:$(cat "$work/silent.port")"
# run_download <host> <fetch|head_check|mise> <path>: that call of <host>/<path> under dash, its
# output in $out, its status in $status, its waits in $sleep_log and its wall time in $elapsed.
# The 30 s around it is this harness's own: five attempts of 2 s end long before it, and a call
# whose attempts no bound ends is cut there rather than holding the suite for minutes.
run_download() {
  local start
  sleep_log="$work/download.sleep"
  : > "$sleep_log"
  rm -rf "$work/in" "$work/mise"
  mkdir -p "$work/in" "$work/mise"
  start=$(date +%s)
  set +e
  if [ "$2" = mise ]; then
    CI_RETRY_SLEEP_LOG="$sleep_log" PATH="$work/stub:$PATH" t="$work/mise" u="$1/$3" \
      timeout 30 dash -c 'set -eu; . "$1/mise.sh"' mise "$work" > "$work/download.out" 2>&1
  else
    CI_RETRY_SLEEP_LOG="$sleep_log" PATH="$work/stub:$PATH" NOTICES_IN="$work/in" timeout 30 dash -c '
      set -eu
      gh_raw_url() { printf "%s/%s" "$1" "$3"; }
      . "$2/notices.sh"
      "$3" "$1" tag "$4" got' notices "$1" "$work" "$2" "$3" > "$work/download.out" 2>&1
  fi
  status=$?
  set -e
  elapsed=$(($(date +%s) - start))
  out=$(cat "$work/download.out")
}
for operation in fetch head_check mise; do
  case $operation in
    fetch) path=LICENSE file="$work/in/got" ;;
    head_check) path=go.mod file='' ;;
    mise) path=mise.tar.gz file="$work/mise/mise.tar.gz" ;;
  esac
  echo "case: $operation: a 404 is one request, an answer no retry changes, and leaves no file"
  plan "/$path 404"
  run_download "$origin" "$operation" "$path"
  indent "$out"
  check "$operation HTTP 404: exit 22 after one request, which retry() names an answer no retry changes" \
    "$(is "$status|$(requests "/$path")|$(contains "$out" ': attempt 1 of 5 failed with an answer no retry changes (exit 22)$')" '22|1|true')"
  if [ -n "$file" ]; then
    check "$operation HTTP 404: no file left" "$(is "$([ -e "$file" ] && echo left || echo none)" none)"
  fi

  echo "case: $operation: a 501 that lasts is five requests, after waits of 10, 20, 40 and 80 s, and fails"
  plan "/$path 501"
  run_download "$origin" "$operation" "$path"
  check "$operation HTTP 501: exit 22 after five requests, and retry()'s line of the five" \
    "$(is "$status|$(requests "/$path")|$(contains "$out" ' failed after 5 attempts (last exit 22)$')" '22|5|true')"
  check "$operation HTTP 501: sleeps exactly 10, 20, 40 and 80 s" \
    "$(is "$(cat "$sleep_log")" "$(printf '10\n20\n40\n80')")"
  if [ -n "$file" ]; then
    check "$operation HTTP 501: no file left" "$(is "$([ -e "$file" ] && echo left || echo none)" none)"
  fi

  echo "case: $operation: against a host that answers nothing, each attempt ends at its bound, five in all"
  : > "$work/silent.log"
  run_download "$silent" "$operation" "$path"
  silent_requests=$(grep -c . "$work/silent.log" || true)
  indent "$out"
  echo "  measured: $silent_requests requests, ${elapsed}s in all, exit $status"
  check "$operation hang: retry() printed attempt 1 of 5 failed" "$(contains "$out" ': attempt 1 of 5 failed$')"
  check "$operation hang: five attempts, each ended by its bound's kill, exit $kill_status" \
    "$(is "$silent_requests|$status|$(contains "$out" " failed after 5 attempts (last exit $kill_status)\$")" "5|$kill_status|true")"

  echo "case: $operation: a 503 and then the file is two requests"
  plan "/$path 503 200"
  run_download "$origin" "$operation" "$path"
  check "$operation HTTP 503 then 200: exit 0 after two requests" "$(is "$status|$(requests "/$path")" '0|2')"
  if [ -n "$file" ]; then
    check "$operation HTTP 503 then 200: the bytes on disk" "$(is "$(cat "$file" 2> /dev/null)" 'the bytes')"
  fi
done

# The rig's fetch below carries curl's own ladder, which this stand-in curl cuts to a second:
# `--retry-max-time 1` after the caller's words, which curl reads as the last word on it.
mkdir -p "$work/cut-curl"
printf '#!/bin/sh\nexec %q "$@" --retry-max-time 1\n' "$(command -v curl)" > "$work/cut-curl/curl"
chmod +x "$work/cut-curl/curl"

# packages/pi-legion/scripts/skill-scenarios/rig.sh's pinned_omp_sha256 fetches the pinned Oh My
# Pi archive with curl's own ladder and holds it to its digest once, after the fetch. The
# function is read off the file, given a `fail` that prints and exits, and run against the
# origin as SKILL_SCENARIOS_OMP_RELEASES, under the cut ladder, with install-omp's archive.
awk '/^pinned_omp_sha256\(\) \{$/ { on = 1 } on { print } on && /^}$/ { exit }' \
  "$repository/packages/pi-legion/scripts/skill-scenarios/rig.sh" > "$work/pinned-omp.sh"
omp_digest=$(sha256sum "$work/omp.tar.gz" | cut -d ' ' -f 1)
omp_binary=$(sha256sum "$work/omp-archive/omp-v1.2.3/bin/omp" | cut -d ' ' -f 1)
run_pinned() {
  sleep_log="$work/pinned-omp.sleep"
  : > "$sleep_log"
  rm -rf "$work/rig-work"
  mkdir -p "$work/rig-work"
  set +e
  out=$(CI_RETRY_SLEEP_LOG="$sleep_log" PATH="$work/cut-curl:$work/stub:$PATH" SKILL_SCENARIOS_OMP_RELEASES="$origin" env work="$work/rig-work" bash -c '
    fail() { echo "fail: $*" >&2; exit 1; }
    . "$1"
    pinned_omp_sha256 github:o/r@1.2.3 "$2"' rig "$work/pinned-omp.sh" "$1" 2>&1)
  status=$?
  set -e
}
echo "case: the skill-scenarios rig's archive fetch: a 404 is one request, refused naming it"
check "the function was read off rig.sh" "$(contains "$(cat "$work/pinned-omp.sh")" '^[[:space:]]*code=$(curl -sSL --retry 7 ')"
plan "$omp_path 404"
run_pinned "$omp_digest"
check "fails after one request, naming the 404" \
  "$(is "$status|$(requests "$omp_path")|$(contains "$out" 'did not download from .*: it answered HTTP 404$')" '1|1|true')"
echo "case: the skill-scenarios rig's archive fetch: an archive of another sha256 is one download, refused"
plan "$omp_path 200 @$work/omp-other.tar.gz"
run_pinned "$omp_digest"
check "fails after one download, naming the sha256 it read" \
  "$(is "$status|$(requests "$omp_path")|$(contains "$out" '^fail: the archive of github:o/r@1.2.3 from .* has sha256 ')" '1|1|true')"
echo "case: the skill-scenarios rig's archive fetch: a 503 and then the archive is two requests; a 503 that lasts fails"
plan "$omp_path 503 200 @$work/omp.tar.gz"
run_pinned "$omp_digest"
check "a 503 and then the archive: the binary's sha256 after two requests" \
  "$(is "$status|$(requests "$omp_path")|$out" "0|2|$omp_binary")"
plan "$omp_path 503"
run_pinned "$omp_digest"
check "a 503 that lasts: fails after more than one request, naming it" \
  "$(is "$status|$([ "$(requests "$omp_path")" -ge 2 ] && echo retried)|$(contains "$out" 'it answered HTTP 503$')" '1|retried|true')"

for code in 501 505; do
  echo "case: the skill-scenarios rig's archive fetch: a $code that lasts is five requests, then failure"
  plan "$omp_path $code"
  run_pinned "$omp_digest"
  check "rig HTTP $code: fails after five requests, naming the status" \
    "$(is "$status|$(requests "$omp_path")|$(contains "$out" "it answered HTTP $code\$")" '1|5|true')"
  check "pinned_omp_sha256 HTTP $code: sleeps exactly 10, 20, 40 and 80 s" \
    "$(is "$(cat "$sleep_log")" "$(printf '10\n20\n40\n80')")"
  check "rig HTTP $code: no archive left" \
    "$(is "$(find "$work/rig-work/pinned-omp" -name '*.tar.gz' -print)" '')"
done
echo "case: the skill-scenarios rig's archive fetch: a 501 then the archive is two requests"
plan "$omp_path 501 200 @$work/omp.tar.gz"
run_pinned "$omp_digest"
check "rig HTTP 501 then 200: the binary's sha256 after two requests" \
  "$(is "$status|$(requests "$omp_path")|$out" "0|2|$omp_binary")"

echo "case: a malformed call is refused, naming the mistake"
# Two words after the bound: a helper that read the first word as its `--` would run the second
# and exit 0, where with one word it would reach the refusal of nothing to run after `--`, which
# exits 2 as this one does.
run_retry "a tool" 5 true true
check "a call with no -- separator is refused" "$(is "$status" 2)"
check "and names the missing --" "$(contains "$out" '^::error::.*--')"
check "it slept nothing" "$([ "$elapsed" -lt 3 ] && echo true || echo false)"

run_retry "a tool"
check "a call with fewer than three arguments is refused" "$(is "$status" 2)"
check "and names the 1 argument it got" "$(contains "$out" '^::error::.*\b1\b')"

run_retry "a tool" 30s -- true
check "a bound that is not a whole number is refused" "$(is "$status" 2)"
check "and names the bound" "$(contains "$out" '^::error::.*30s')"

run_retry "a tool" 0 -- true
check "a bound of zero is refused" "$(is "$status" 2)"
check "and names it" "$(contains "$out" '^::error::.*\b0\b')"

run_retry "a tool" 5 --
check "a call with nothing after -- is refused" "$(is "$status" 2)"
check "and names the --" "$(contains "$out" '^::error::.*--')"

# The RUNs whose retried commands run apk, uv, Playwright or corepack. Each of those tools names an
# answer no retry changes in its own words (testdata/permanent-answers/: apk's `HTTP 404`, uv's
# `404 Not Found`, Playwright's `server returned code 404`, corepack's `HTTP 404`), so their copy
# of retry() must end the ladder at that answer, as the curl, apt, Bun and Go copies above end
# theirs, and go on through the
# tool's 504. Each such RUN is found by the tool its retried commands run, and the case counts them,
# so a RUN that stops running the tool, or one more that runs it, changes the count it reads.
echo "case: each RUN that retries apk, uv, Playwright or corepack ends its ladder at that tool's 404, and goes on through its 504"
mkdir -p "$work/tool-copies"
PYTHONDONTWRITEBYTECODE=1 python3 - "$repository" "$work/tool-copies" <<'PY'
import os
import re
import sys

repository, out = sys.argv[1:3]
files = ["packages/daemon/docker/worker.Dockerfile", "packages/envoy/docker/Dockerfile",
         "packages/envoy/infra/host/heldportwrapper/Dockerfile", ".github/docker/browser.Dockerfile",
         ".github/pgvector-textsearch/pgvector-textsearch.Dockerfile"]
# The words of a retried command that name each tool, read after `retry <bound> "<what>"`.
marks = [("apk", re.compile(r"^apk$")), ("uv", re.compile(r"(^|/)uv$")),
         ("playwright", re.compile(r"playwright-core/cli\.js$")),
         ("corepack", re.compile(r"^\"?\$?\{?(shim|pnpm|pnpx|yarn|yarnpkg)\}?\"?$"))]
found = 0
for name in files:
    with open(os.path.join(repository, name)) as handle:
        lines = handle.read().split("\n")
    logical, start = [], None
    for number, line in enumerate(lines, 1):
        if start is not None and line.lstrip().startswith("#"):
            continue
        if start is None:
            start, logical = number, []
        if line.endswith("\\"):
            logical.append(line[:-1])
            continue
        logical.append(line)
        text = "".join(logical)
        begin = text.find("retry() {")
        if text.startswith("RUN ") and begin >= 0:
            ran = set()
            for words in re.findall(r"retry [0-9]+ \"[^\"]*\" ([^;&|)]*)", text):
                for word in words.split():
                    if word == "env" or re.match(r"^[A-Z_]+=", word):
                        continue
                    for tool, mark in marks:
                        if mark.search(word) or (tool == "playwright" and any(mark.search(w) for w in words.split())):
                            ran.add(tool)
                    break
            for tool in sorted(ran):
                found += 1
                end = text.index("done; }", begin) + len("done; }")
                pattern = re.search(r"permanent='([^']*)'", text[:begin])
                base = os.path.join(out, str(found))
                with open(base + ".where", "w") as f:
                    f.write(f"{name}:{start} ({tool})\n")
                with open(base + ".tool", "w") as f:
                    f.write(tool + "\n")
                with open(base + ".function", "w") as f:
                    f.write(text[begin:end] + "\n")
                with open(base + ".pattern", "w") as f:
                    f.write("" if pattern is None else pattern.group(1))
        start = None
print(found)
PY
tool_copies=$(find "$work/tool-copies" -name '*.where' | wc -l | tr -d ' ')
# apk in go-base and in the tar stage of the worker image, in the Envoy image's build stage and in
# the held-port image's wrapper stage; uv in the worker image's azure-cli RUN; Playwright in its
# webkit-check stage; corepack's shims in its runtime stage.
check "the RUNs that retry apk, uv, Playwright or corepack are the seven this case names" "$(is "$tool_copies" 7)"
for (( n = 1; n <= tool_copies; n++ )); do
  where=$(cat "$work/tool-copies/$n.where")
  tool=$(cat "$work/tool-copies/$n.tool")
  {
    printf 'sleep() { :; }\n'
    printf "permanent='%s'; " "$(cat "$work/tool-copies/$n.pattern")"
    cat "$work/tool-copies/$n.function"
    printf 'retry 5 "the stand-in" "$1" "$2" "$3"\n'
  } > "$work/tool-copy.sh"
  for shell in dash busybox; do
    copy_shell "$shell" "$work/tool-copy.sh"
    for sample in "$answers/$tool"-*.stderr; do
      : > "$work/answering.count"
      set +e
      PATH="$path" "${run[@]}" "$work/answering" "$sample" "$work/answering.count" > /dev/null 2> "$work/tool-copy.err"
      copy_status=$?
      set -e
      made=$(grep -c . "$work/answering.count" || true)
      case ${sample##*/} in
        *.permanent.stderr)
          check "$where under $shell: ${sample##*/} is one attempt, with the line of an answer no retry changes" \
            "$(is "$made|$copy_status|$(grep -cx 'retry: the stand-in: attempt 1 of 5 failed with an answer no retry changes (exit 1)' "$work/tool-copy.err" || true)" "1|1|1")"
          ;;
        *)
          check "$where under $shell: ${sample##*/} is five attempts" "$(is "$made|$copy_status" "5|1")"
          ;;
      esac
    done
  done
done

summary "ci-retry.sh"

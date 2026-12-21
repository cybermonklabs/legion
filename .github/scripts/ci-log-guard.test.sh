#!/usr/bin/env bash
# Tests for ci-log-guard.sh: a server's text that a guarded command copies to the log reaches the
# runner as no workflow command, in any of the three forms, from either stream, on a failed
# attempt and on a successful one; the step's own commands around the block still work; the
# command's exit status and a captured standard output come back unchanged.
#
# The log is read by .github/scripts/ci-log-parse.py, which applies the runner's rules and reads
# each log in the four stream orders its header names; a case passes only when all four agree.
#
# The stand-in client run with no guard shows every planted command in every order.
#
# A step that holds credentials or checks nothing out defines the guard inline, as does a step whose
# checkout may lack the library. Every definition in the workflow and action files the inventory
# lists is read: each definition is driven with the stand-in client as the library is, and each npm
# publish step is run whole against a stand-in npm.
#
# Run from anywhere: .github/scripts/ci-log-guard.test.sh
# CI runs it as //.github/scripts:ci_log_guard_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# parse <stdout file> <stderr file>: the commands the runner would act on, one per line.
parse() { python3 "$script_dir/ci-log-parse.py" "$1" "$2"; }

# count <text> <regex>: how many lines of the parse match.
count() { grep -c -- "$2" <<<"$1" || true; }

# The stand-in client: what go, gh or crane print when a server answers 504 with a body that
# plants each form, on both streams, and then exits with $1. The last write of each stream has no
# newline, as a body cut short would.
cat > "$work/client" <<'SH'
#!/usr/bin/env bash
for s in out err; do
  fd=1
  [ "$s" = err ] && fd=2
  {
    printf 'GET https://registry.example/pkg: 504 upstream timed out\r::warning::planted-%s-cr\n' "$s"
    printf '\t::warning::planted-%s-tab\n' "$s"
    printf '   ::warning::planted-%s-space\n' "$s"
    printf 'upstream said ##[warning]planted-%s-legacy\n' "$s"
    printf 'body cut short'
  } >&"$fd"
done
exit "$1"
SH
chmod +x "$work/client"

lib="$script_dir/ci-log-guard.sh"

# step <name> <shell body>: runs the body under bash -e with the library sourced, and keeps its
# standard output, its standard error and its exit status in files of their own. A run-step
# template sends a step's standard output to standard error; step keeps the two apart, so the parse
# reads each stream, and the two in each of the runner's read orders.
step() {
  local name=$1 body=$2 status=0
  bash -e -c ". '$lib'; $body" >"$work/$name.out" 2>"$work/$name.err" || status=$?
  echo "$status" >"$work/$name.status"
}

echo "Controls: the parser sees what the runner would act on"

step bare "'$work/client' 0"
got=$(parse "$work/bare.out" "$work/bare.err")
for order in per-stream stderr-first stdout-first stdout-in-block; do
  for s in out err; do
    for form in cr tab space legacy; do
      check "no guard, $order: the parser sees planted-$s-$form" \
        "$(is "$(count "$got" "^$order	std$s	warning	planted-$s-$form\$")" 1)"
    done
  done
done

echo
echo "ci_log_guard: the server's text is stopped on both streams"

for attempt in 0 7; do
  step "guard-$attempt" "
    echo '::warning::own-before' >&2
    ci_log_guard '$work/client' $attempt && rc=0 || rc=\$?
    echo '::warning::own-after' >&2
    exit \$rc"
  got=$(parse "$work/guard-$attempt.out" "$work/guard-$attempt.err")
  check "guard, exit $attempt: the parser sees no planted command in any order" \
    "$(is "$(count "$got" planted)" 0)"
  check "guard, exit $attempt: no block is left stopped" \
    "$(is "$(count "$got" STOPPED-AT-END)" 0)"
  for order in per-stream stderr-first stdout-first stdout-in-block; do
    check "guard, exit $attempt, $order: the step's own warning before the block works" \
      "$(is "$(count "$got" "^$order	stderr	warning	own-before\$")" 1)"
    check "guard, exit $attempt, $order: the step's own warning after the block works" \
      "$(is "$(count "$got" "^$order	stderr	warning	own-after\$")" 1)"
  done
  check "guard, exit $attempt: the command's exit status comes back" \
    "$(is "$(cat "$work/guard-$attempt.status")" "$attempt")"
  check "guard, exit $attempt: nothing reaches stdout, so no block can be on it" \
    "$(is "$(wc -c <"$work/guard-$attempt.out")" 0)"
  check "guard, exit $attempt: the client's stdout text is in the log (on stderr)" \
    "$(contains "$(cat "$work/guard-$attempt.err")" 'planted-out-legacy')"
done

# Under bash -e a failing command would end the shell before the close if the guard ran it as a
# plain command; the step's last line runs only if the shell is still there.
step guard-errexit "
  ci_log_guard '$work/client' 9 || true
  ci_log_guard '$work/client' 9
  echo '::warning::never-reached' >&2"
got=$(parse "$work/guard-errexit.out" "$work/guard-errexit.err")
check "guard under bash -e: a failed command still closes its block" \
  "$(is "$(count "$got" STOPPED-AT-END)" 0)"
check "guard under bash -e: the step fails with the command's status" \
  "$(is "$(cat "$work/guard-errexit.status")" 9)"
check "guard under bash -e: the step stops at the failed command" \
  "$(is "$(count "$got" never-reached)" 0)"

echo "case: an open marker after an unterminated stderr prefix starts its own line"
for helper in ci_log_guard ci_log_guard_stderr; do
  step "open-prefix-$helper" "printf trusted-prefix >&2; $helper '$work/client' 0 >&2"
  got=$(parse "$work/open-prefix-$helper.out" "$work/open-prefix-$helper.err")
  for order in per-stream stderr-first stdout-first stdout-in-block; do
    check "$helper unterminated prefix, $order: no planted command reaches the runner" \
      "$(is "$(count "$got" "^$order.*planted")" 0)"
  done
  check "$helper unterminated prefix: the command ran" "$(is "$(cat "$work/open-prefix-$helper.status")" 0)"
done

# A step's own warning on stderr survives every read order, even beside stdout.
step own-on-stdout "
  ci_log_guard '$work/client' 0
  echo '::warning::own-on-stdout'
  echo '::warning::own-on-stderr' >&2"
got=$(parse "$work/own-on-stdout.out" "$work/own-on-stdout.err")
for order in per-stream stderr-first stdout-first stdout-in-block; do
  check "the same own warning on stderr beside a block works, $order" \
    "$(is "$(count "$got" "^$order	stderr	warning	own-on-stderr\$")" 1)"
done

echo
echo "ci_log_guard_stderr: a captured stdout is a value with no marker in it"

for attempt in 0 7; do
  step "value-$attempt" "
    v=\$(ci_log_guard_stderr '$work/client' $attempt) && rc=0 || rc=\$?
    printf '%s' \"\$v\" >'$work/value-$attempt.value'
    echo '::warning::own-after' >&2
    exit \$rc"
  got=$(parse "$work/value-$attempt.out" "$work/value-$attempt.err")
  check "stderr guard, exit $attempt: the parser sees no planted command in any order" \
    "$(is "$(count "$got" planted)" 0)"
  check "stderr guard, exit $attempt: the step's own warning after the block works" \
    "$(is "$(count "$got" "^per-stream	stderr	warning	own-after\$")" 1)"
  check "stderr guard, exit $attempt: the command's exit status comes back" \
    "$(is "$(cat "$work/value-$attempt.status")" "$attempt")"
  "$work/client" "$attempt" 2>/dev/null >"$work/value-$attempt.expected" || true
  check "stderr guard, exit $attempt: the captured value is the command's stdout, byte for byte" \
    "$(is "$(cmp -s "$work/value-$attempt.value" "$work/value-$attempt.expected" && echo same)" same)"
done

# The stderr guard leaves stdout where the caller sends it: here a file, as retry_fetch sends it.
step value-file "ci_log_guard_stderr '$work/client' 0 >'$work/value-file.value'"
check "stderr guard to a file: the file holds no marker" \
  "$(is "$(grep -c -e 'stop-commands' -e '^::[0-9a-f]\{32\}::$' "$work/value-file.value" || true)" 0)"

echo
echo "The inline guard of the steps that hold credentials or check nothing out"

# Every inline definition in each listed workflow and action file, not only the first, found by the
# function's name however its line is spaced. Each ci_log_guard_stderr definition gets its own
# executable library, with the ci_log_guard defined after it in the same step, if any. A step's
# whole publish body is driven only once.
#
# The converted workflow and action files the inventory reads, as paths from the repository root:
# an inline copy in any other file goes undriven.
converted=()
repo=$(cd "$script_dir/../.." && pwd)
python3 - "$repo" "$work" "${converted[@]}" <<'PY'
import pathlib
import re
import sys
import yaml

repo, work = map(pathlib.Path, sys.argv[1:3])


def opener(name):
    return re.compile(rf"^[ \t]*(?:function[ \t]+)?{name}[ \t]*\([ \t]*\)[ \t]*\{{", re.M)


def definitions(lines, name):
    """Each definition of the function `name` among a step's lines, as (first, last): one line
    where its body follows the brace, else up to the first line that is `}` alone."""
    pattern, found = opener(name), []
    for start, line in enumerate(lines):
        match = pattern.match(line)
        if not match:
            continue
        if line[match.end():].strip():
            found.append((start, start))
        else:
            found.append((start, next(i for i in range(start + 1, len(lines)) if lines[i].strip() == "}")))
    return found


publishes = re.compile(r"^[^#\n]*(?<![\w./-])npm[ \t]+publish(?![\w-])", re.M)
rows, defined_files, found_files = [], set(), set()
for rel in sys.argv[3:]:
    path = repo / rel
    text = path.read_text()
    if opener("ci_log_guard_stderr").search(text):
        defined_files.add(rel)
    document = yaml.safe_load(text) or {}
    holders = list((document.get("jobs") or {}).values()) + [document.get("runs") or {}]
    for holder in holders:
        if not isinstance(holder, dict):
            continue
        for step in holder.get("steps") or []:
            run = step.get("run") or ""
            lines = run.split("\n")
            spans = definitions(lines, "ci_log_guard_stderr")
            if not spans:
                continue
            found_files.add(rel)
            guards = definitions(lines, "ci_log_guard")
            for index, (start, end) in enumerate(spans):
                until = spans[index + 1][0] if index + 1 < len(spans) else len(lines)
                guard = next((g for g in guards if end < g[0] < until), None)
                body = lines[start:end + 1] + ([] if guard is None else lines[guard[0]:guard[1] + 1])
                n = len(rows) + 1
                (work / f"inline.{n}.run").write_text(run)
                (work / f"inline.{n}.def").write_text("\n".join(body) + "\n")
                publish = index == 0 and publishes.search(run) is not None
                rows.append(f"{n}\t{rel}\t{step.get('name') or step.get('id')}\t"
                            f"{'publish' if publish else 'other'}\t{'stderr' if guard is None else 'both'}\t{index}")
if defined_files != found_files:
    sys.exit(f"inline definitions not reached as steps: {sorted(defined_files - found_files)}")
(work / "inline.rows").write_text("".join(f"{row}\n" for row in rows))
PY
mapfile -t inline <"$work/inline.rows"
# The inventory itself, with file and step identities, is printed with the behavioral assertions.

# A stand-in npm for a whole publish step: `npm view <name> name` finds the package (with
# $NPM_VIEW_EXIT set, it answers with the planted forms and exits with it), `npm view` of a version
# finds none published, and `npm publish` answers as a registry's 4xx would have it print, planting
# each form on both streams, and exits with $NPM_EXIT.
mkdir -p "$work/npm-bin" "$work/package"
cat > "$work/npm-bin/npm" <<SH
#!/usr/bin/env bash
case "\$1 \${3:-}" in
  "view name") [ -z "\${NPM_VIEW_EXIT:-}" ] || exec '$work/client' "\$NPM_VIEW_EXIT"; echo "\$2"; exit 0 ;;
  view*) exit 1 ;;
  publish*) exec '$work/client' "\${NPM_EXIT:-0}" ;;
esac
echo "unexpected npm \$*" >&2
exit 2
SH
chmod +x "$work/npm-bin/npm"
echo '{"name": "@example/plugin"}' >"$work/package/package.json"

# publish_step <name> <script>: runs a publish step's text under bash -e, in the package's
# directory, with the step's env, npm the stand-in, and CI_LOG_STEP_WRITER the writer beside this
# file, which with no token file prints the step's own workflow command plainly on standard error.
publish_step() {
  local name=$1 script=$2 status=0
  (cd "$work/package" && PATH="$work/npm-bin:$PATH" VERSION=1.2.3 NAME=@example/plugin STEM=example \
    RUNNER_TEMP="$work" CI_LOG_STEP_WRITER="$script_dir/ci-log-command" bash -e "$script") \
    >"$work/$name.out" 2>"$work/$name.err" || status=$?
  echo "$status" >"$work/$name.status"
}

real_lib=$lib
for row in "${inline[@]}"; do
  IFS=$'\t' read -r n file name kind guards definition_index <<<"$row"
  lib="$work/inline.$n.def"
  step "inline-prefix-$n" "printf trusted-prefix >&2; ci_log_guard_stderr '$work/client' 0 >&2"
  got=$(parse "$work/inline-prefix-$n.out" "$work/inline-prefix-$n.err")
  for order in per-stream stderr-first stdout-first stdout-in-block; do
    check "$file \"$name\" definition $definition_index, unterminated prefix, $order: no planted command" \
      "$(is "$(count "$got" "^$order.*planted")" 0)"
  done
  for attempt in 0 7; do
    step "inline-$n-$attempt" "
      ci_log_guard_stderr '$work/client' $attempt >&2 && rc=0 || rc=\$?
      echo '::warning::own-after' >&2
      exit \$rc"
    got=$(parse "$work/inline-$n-$attempt.out" "$work/inline-$n-$attempt.err")
    check "$file \"$name\", its inline guard, exit $attempt: no planted command in any order" \
      "$(is "$(count "$got" planted)" 0)"
    check "$file \"$name\", its inline guard, exit $attempt: the step's own warning after it works" \
      "$(is "$(count "$got" "^stdout-in-block	stderr	warning	own-after\$")" 1)"
    check "$file \"$name\", its inline guard, exit $attempt: the command's exit status comes back" \
      "$(is "$(cat "$work/inline-$n-$attempt.status")" "$attempt")"
    [ "$guards" = both ] || continue
    # The inline ci_log_guard, its stdout left to it: the client's stdout goes inside the block.
    step "inline-guard-$n-$attempt" "
      ci_log_guard '$work/client' $attempt && rc=0 || rc=\$?
      echo '::warning::own-after' >&2
      exit \$rc"
    got=$(parse "$work/inline-guard-$n-$attempt.out" "$work/inline-guard-$n-$attempt.err")
    check "$file \"$name\", its inline ci_log_guard, exit $attempt: no planted command in any order" \
      "$(is "$(count "$got" planted)" 0)"
    check "$file \"$name\", its inline ci_log_guard, exit $attempt: nothing reaches stdout" \
      "$(is "$(wc -c <"$work/inline-guard-$n-$attempt.out" | tr -d ' ')" 0)"
    check "$file \"$name\", its inline ci_log_guard, exit $attempt: the step's own warning after it works" \
      "$(is "$(count "$got" "^stdout-in-block	stderr	warning	own-after\$")" 1)"
    check "$file \"$name\", its inline ci_log_guard, exit $attempt: the command's exit status comes back" \
      "$(is "$(cat "$work/inline-guard-$n-$attempt.status")" "$attempt")"
  done
  if [ "$kind" = publish ]; then
    for attempt in 0 1; do
      NPM_EXIT=$attempt publish_step "publish-$n-$attempt" "$work/inline.$n.run"
      got=$(parse "$work/publish-$n-$attempt.out" "$work/publish-$n-$attempt.err")
      check "$file \"$name\" run whole, npm publish exits $attempt: no planted command in any order" \
        "$(is "$(count "$got" planted)" 0)"
      check "$file \"$name\" run whole, npm publish exits $attempt: the step exits with npm's status" \
        "$(is "$(cat "$work/publish-$n-$attempt.status")" "$attempt")"
    done
  fi
  # A step that reads the package first and prints npm's reply when the read fails: the read
  # answers with the planted forms and exits 1, which is no E404, so the step prints its own error
  # and npm's reply and exits 1.
  if [ "$definition_index" = 0 ] &&
    grep -q -E '^([^#]*[^#[:alnum:]_./-])?npm[[:space:]]+view[[:space:]]+[^[:space:]]+[[:space:]]+name([^[:alnum:]_-]|$)' "$work/inline.$n.run"; then
    NPM_VIEW_EXIT=1 publish_step "read-$n" "$work/inline.$n.run"
    got=$(parse "$work/read-$n.out" "$work/read-$n.err")
    check "$file \"$name\" run whole, npm view fails: no planted command in any order" \
      "$(is "$(count "$got" planted)" 0)"
    check "$file \"$name\" run whole, npm view fails: the step's own error stays a command in every order" \
      "$(is "$(count "$got" "	error	reading @example/plugin from npm failed")" 4)"
    check "$file \"$name\" run whole, npm view fails: the step exits 1" \
      "$(is "$(cat "$work/read-$n.status")" 1)"
  fi
done
lib=$real_lib

echo
echo "The pieces"

step two-blocks "ci_log_guard true; ci_log_guard true"
mapfile -t opens < <(grep -o '^::stop-commands::[0-9a-f]*' "$work/two-blocks.err" || true)
check "each guarded command opens a block with a token of its own" \
  "$(is "$([ "${#opens[@]}" -eq 2 ] && [ "${opens[0]}" != "${opens[1]}" ] && echo two)" two)"

step bad-open "ci_log_block_open warning"
check "ci_log_block_open refuses a token that is a command name" \
  "$(is "$(cat "$work/bad-open.status")" 2)"
check "ci_log_block_open writes no marker for a refused token" \
  "$(is "$(grep -c '^::' "$work/bad-open.err" || true)" 0)"
step bad-close "ci_log_block_close ''"
check "ci_log_block_close refuses an empty token" "$(is "$(cat "$work/bad-close.status")" 2)"
step no-command "ci_log_guard"
check "ci_log_guard refuses to run no command" "$(is "$(cat "$work/no-command.status")" 2)"
step no-command-stderr "ci_log_guard_stderr"
check "ci_log_guard_stderr refuses to run no command" "$(is "$(cat "$work/no-command-stderr.status")" 2)"

# ci_log_first_line: a file's first line, and standard input's, each carriage return a space, so
# a quote of a server's words inside a step's own ::error:: line ends nowhere but at its newline.
printf 'HTTP 409\r::warning::planted-first\rlast\nsecond line\n' >"$work/words"
got=$(bash -c ". '$lib'; ci_log_first_line '$work/words'")
check "ci_log_first_line prints a file's first line, each carriage return a space" \
  "$(is "$got" 'HTTP 409 ::warning::planted-first last')"
got=$(bash -c ". '$lib'; ci_log_first_line" <"$work/words")
check "and standard input's, with no file named" "$(is "$got" 'HTTP 409 ::warning::planted-first last')"

# Sourcing and calling leave the caller's shell as it was: no option set, no variable left.
cat >"$work/state.sh" <<'SH'
before= after=
snap() { set -o; shopt; compgen -v | grep -v -x -e _ -e BASH_COMMAND -e BASH_LINENO \
  -e BASH_SOURCE -e FUNCNAME -e LINENO -e PIPESTATUS -e SECONDS -e RANDOM -e SRANDOM \
  -e EPOCHSECONDS -e EPOCHREALTIME -e BASH_ARGC -e BASH_ARGV -e BASHPID -e COLUMNS -e LINES; }
before=$(snap)
. "$1"
ci_log_guard true 2>/dev/null
ci_log_guard_stderr true 2>/dev/null
ci_log_block_open "$(ci_log_token)" 2>/dev/null
ci_log_first_line /dev/null
after=$(snap)
if [ "$before" = "$after" ]; then echo same; else echo changed; fi
SH
check "sourcing and calling set no option and leave no variable" \
  "$(is "$(bash "$work/state.sh" "$lib")" same)"

echo
echo "Under dash, as a /bin/sh caller sources the library"

# The library is POSIX sh with `local`: a /bin/sh caller (dash on the CI image) sources it and gets
# the same blocks, statuses and value.
cat >"$work/state-sh.sh" <<'SH'
before= after=
snap() { set -o; set | sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' | grep -v -x -e _ -e LINENO -e OPTIND; }
before=$(snap)
. "$1"
ci_log_guard true 2>/dev/null
ci_log_guard_stderr true 2>/dev/null
ci_log_block_open "$(ci_log_token)" 2>/dev/null
ci_log_first_line /dev/null
after=$(snap)
if [ "$before" = "$after" ]; then echo same; else echo changed; fi
SH
for attempt in 0 7; do
  status=0
  dash -e -c ". '$lib'; ci_log_guard '$work/client' $attempt && rc=0 || rc=\$?
    echo '::warning::own-after' >&2; exit \$rc" >"$work/dash-$attempt.out" 2>"$work/dash-$attempt.err" || status=$?
  got=$(parse "$work/dash-$attempt.out" "$work/dash-$attempt.err")
  check "dash, exit $attempt: the parser sees no planted command in any order" "$(is "$(count "$got" planted)" 0)"
  check "dash, exit $attempt: the step's own warning after the block works" \
    "$(is "$(count "$got" "^stdout-in-block	stderr	warning	own-after\$")" 1)"
  check "dash, exit $attempt: the command's exit status comes back" "$(is "$status" "$attempt")"
done
dash -c ". '$lib'; v=\$(ci_log_guard_stderr '$work/client' 0); printf '%s' \"\$v\"" \
  >"$work/dash-value" 2>/dev/null || true
"$work/client" 0 2>/dev/null >"$work/dash-expected" || true
check "dash: the captured value is the command's stdout, byte for byte" \
  "$(is "$(cmp -s "$work/dash-value" "$work/dash-expected" && echo same)" same)"
check "dash: sourcing and calling set no option and leave no variable" \
  "$(is "$(dash "$work/state-sh.sh" "$lib" 2>&1)" same)"

summary "ci-log-guard.sh"

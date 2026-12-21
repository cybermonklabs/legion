#!/usr/bin/env bash
# Tests for undeclared-tool-stubs.sh: each program it writes refuses with exit 127, naming the tool
# that undeclared-tools.txt gives its name, or, for a name the table gives `-`, saying no declared
# tool provides it; each is a compiled program, not a script a search for the real gh passes over;
# it writes one for each name of the table; a program earlier on PATH (a declared tool, as
# with-tools.sh puts it first) still answers its name; every tool the table names is an entry of
# bazel/tools/defs.bzl's TOOLS (the file DEFS names), and jq, the platform's, has none; and a DIR it
# cannot make is a usage error. Each tool's own control (//bazel/tools:tool_<tool>_test) holds it to
# answering each name the table gives it. The harness builds the refusals with the runner's cc, as
# the job's step does; that cc is the platform's, which LEGION_PLATFORM keys.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
. "$here/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

echo "case: each written program refuses, naming the tool, with exit 127"
out=$(bash "$here/undeclared-tool-stubs.sh" "$work/stubs")
check "says how many it wrote" "$(contains "$out" '^undeclared-tool-stubs: [0-9]* refusing programs in ')"
set +e
msg=$(PATH="$work/stubs:/usr/bin:/bin" node --version 2>&1)
status=$?
set -e
check "node exits 127" "$(is "$status" 127)"
check "and names the node tool" "$(contains "$msg" "^node: this test runs node without declaring it. Name the node tool")"
set +e
msg=$(PATH="$work/stubs:/usr/bin:/bin" npm --version 2>&1)
status=$?
set -e
check "npm is node's" "$(is "$status:$(contains "$msg" 'Name the node tool')" 127:true)"
set +e
msg=$(PATH="$work/stubs:/usr/bin:/bin" psql --version 2>&1)
status=$?
set -e
check "psql names the postgresql tool" "$(is "$status:$(contains "$msg" 'Name the postgresql tool')" 127:true)"
set +e
msg=$(PATH="$work/stubs:/usr/bin:/bin" pg_isready 2>&1)
status=$?
set -e
check "pg_isready names the postgresql_server tool" "$(is "$status:$(contains "$msg" 'Name the postgresql_server tool')" 127:true)"
set +e
msg=$(PATH="$work/stubs:/usr/bin:/bin" tmux -V 2>&1)
status=$?
set -e
check "tmux names the tmux tool" "$(is "$status:$(contains "$msg" 'Name the tmux tool')" 127:true)"
table=$(grep -v -E '^(#|$)' "$here/undeclared-tools.txt")
written=$(find "$work/stubs" -maxdepth 1 -type f | wc -l | tr -d ' ')
check "one refusal for each of the table's $(wc -l <<< "$table" | tr -d ' ') names" "$(is "$written" "$(wc -l <<< "$table" | tr -d ' ')")"
scripts=
for program in "$work"/stubs/*; do
  [ "$(head -c 2 "$program")" = '#!' ] && scripts="$scripts ${program##*/}"
done
check "each is a compiled program, no script (scripts:${scripts:- none})" "$(is "$scripts" "")"
check "jq, the platform's, has no refusal" "$(is "$([ -e "$work/stubs/jq" ] && echo written || echo absent)" absent)"

echo "case: a name the table gives - says no declared tool provides it"
# No row of the table gives - now, so a copy of the script beside a table of one such row.
mkdir -p "$work/fixture"
cp "$here/undeclared-tool-stubs.sh" "$work/fixture/"
printf 'nodeclared -\n' > "$work/fixture/undeclared-tools.txt"
bash "$work/fixture/undeclared-tool-stubs.sh" "$work/fixture-stubs" > /dev/null
set +e
msg=$(PATH="$work/fixture-stubs:/usr/bin:/bin" nodeclared 2>&1)
status=$?
set -e
check "it exits 127 and says a cacheable test may not run it" "$(is "$status:$(contains "$msg" '^nodeclared: this test runs nodeclared, which no declared tool of bazel/tools/defs.bzl provides')" 127:true)"

echo "case: a declared tool earlier on PATH answers its name"
mkdir -p "$work/declared"
printf '#!/bin/sh\necho declared gh\n' > "$work/declared/gh"
chmod +x "$work/declared/gh"
check "the declared gh runs" "$(is "$(PATH="$work/declared:$work/stubs:/usr/bin:/bin" gh)" "declared gh")"

echo "case: an unwritable DIR is a usage error"
mkdir -p "$work/ro"
printf x > "$work/ro/file"
set +e
bash "$here/undeclared-tool-stubs.sh" "$work/ro/file/sub" > /dev/null 2>&1
status=$?
set -e
check "exits 2" "$(is "$status" 2)"

echo "case: every tool the table names is a TOOLS entry of bazel/tools/defs.bzl"
named=$(awk '$2 != "-" {print $2}' <<< "$table" | sort -u)
check "the refusals name some tools" "$(is "$([ -n "$named" ] && echo yes)" yes)"
missing=
for tool in $named; do
  grep -q "^    \"$tool\": struct(" "${DEFS:?DEFS names bazel/tools/defs.bzl}" || missing="$missing $tool"
done
check "and each is a TOOLS entry (missing:${missing:- none})" "$(is "$missing" "")"

summary "undeclared-tool-stubs.sh"

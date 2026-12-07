#!/usr/bin/env bash
# Tests for `check-biome-tree.sh`. A clean tree passes and keeps Biome's own output. A TypeScript
# file above biome.json's files.maxSize fails and is named in a GitHub annotation with Biome's own
# sentence, its name escaped in `file=` when it holds ',' or '::'. A file Biome fails on (bad
# formatting) fails with Biome's own output and no
# annotation, and a tree with both is named and fails. Each of 25 skipped files is named, though
# Biome prints only 20 diagnostics by default. A file above Biome's default of 1 MiB under a nested
# configuration that extends nothing is named, though the root limit is larger, and so is a 1.7 MB
# file under a configuration shaped as packages/claude-envoy's, while the same file at the root
# is not. Through a stand-in
# Biome: the script exits with Biome's own status; and it exits 2, never reporting the tree clean,
# when Biome prints no summary, checks no file, or prints a size diagnostic it cannot match to a
# file. A tree with no Biome under node_modules exits 2 too.
#
# The sleep policy, which the script runs after Biome (check-biome-tree-sleeps.ts):
#   * the matcher, .github/biome/no-test-sleep.grit, reports each of its 49 reporting shapes on its
#     own line and none of its 18 silent ones, among them a call of Bun.sleep, Bun.sleepSync or the
#     setTimeout of node:timers/promises through each name a file binds to it (an import, a
#     destructuring of Bun or globalThis.Bun, a const, let or var alias, an alias of the Bun
#     object, and a require or an `await import` of timers/promises, with node: or without), and
#     no call through a name the file never binds to one of those functions or objects;
#   * the matcher reports a call of Bun.sleep or Bun.sleepSync, or of the setTimeout of
#     node:timers/promises, that a test reaches through a binding: a name destructured from Bun or
#     given Bun.sleep, a require of node:timers/promises and a destructured dynamic import of it;
#   * the matcher reports a new Promise whose executor only gives its resolver to setTimeout in
#     shapes the formatter keeps: a block body returning `void setTimeout(...)`, the resolver in an
#     angle-bracket assertion, in `satisfies`, in two `as` or in `as` under `!`, and a callback
#     that voids the resolver's call;
#   * the matcher reports a call of the setTimeout of node:timers/promises made as a member of a
#     require or an `await import` of it, Bun.sleepSync called as `Bun?.sleepSync` and
#     `Bun["sleepSync"]`, as Bun.sleep is, and Bun.sleep given to a let after its declaration;
#   * the matcher reports each direct or one-binding form on its own line, and none through
#     unfollowed values: a call of Bun.sleep, Bun.sleepSync or the setTimeout of node:timers/promises
#     (an optional call, a key or a module in single quotes, `globalThis?.Bun`, `globalThis["Bun"]`
#     and the promises of a require of node:timers), and reached through one binding of the
#     function, of Bun or of its module (a destructuring by an identifier, a string or a computed
#     string key, of Bun, of globalThis and of a require or an `await import` of bun, node:timers
#     or node:timers/promises, and one in a later assignment; an alias of the promises of
#     node:timers; a later assignment to a let with no type; an import of bun whole and of the
#     promises of node:timers, and combined default-and-named or default-and-namespace imports;
#     a member called with a bracket key or optionally), each call through a binding once, its
#     second call too; and no call through a second alias, a computed key that is no string
#     literal, a function argument, a return value or an object property;
#   * the matcher reports each call of the realTime of @legion/test-fixtures/fake-clock, or of
#     ./fake-clock, on its own line, through each form it follows for a sleep of Bun's: a named
#     import with or without a name of its own, beside other names, in either quote, called twice
#     or optionally; an import of the module whole, its member called with a dot, a string key or
#     optionally; and a require or an `await import` of the module, its member called, or
#     destructured by an identifier, a string or a computed string key, aliased, assigned later or
#     destructured in a later assignment; and no call of turn, turnsUntil or realTimeDeadline, or of
#     the span and quiet of @legion/test-fixtures/wait, which take the reason of their wait, and
#     none through a second alias, a computed key that is no string literal, a template literal
#     among them, a function argument, a return value, an object property, a realTime of another
#     module or a name of the file's own;
#   * a call of realTime that packages/contracts/src/actor-label.test.ts imports from
#     @legion/test-fixtures/fake-clock in single quotes is reported with its file and line under
#     the root's configuration, and so is one that a test file of packages/test-fixtures imports
#     from ./fake-clock under that package's configuration;
#   * a sleep is reported with its file and line under each of the three configuration shapes (the
#     root's, packages/claude-envoy's and packages/test-fixtures'), in a new file of
#     packages/dispatch outside its two excluded paths, and in a *.test.tsx and a *.e2e.ts file,
#     and no file under packages/dispatch/e2e or packages/dispatch/web/src is read;
#   * a tracked test file fails, named, when Biome's file discovery leaves it out (a files.includes
#     force-ignore of the root or of a nested configuration, or a .gitignore), when its configuration
#     has no plugin override, when no plugin override includes it (a new top-level
#     directory), and when the linter is off for it; under a root configuration whose overrides
#     turn the linter off for packages/proof-editor/src and back on for eight test copies, those
#     copies report a sleep and no other rule;
#   * a listed file still fails Biome's other checks;
#   * the matcher, the list and every configuration reference all gone exits 2;
#   * a list entry with no reason, a reason under eight words, a category of neither kind, a path
#     of no tracked test file, unsorted keys, a "!" entry the list lacks and a list entry with no
#     "!" entry, an unexpected directory or glob exclusion, a root override without one of its four
#     scope exclusions, and a listed file the rule reports nothing in each fail;
#   * each of the nine comments that suppress the rule fails, naming its line, as does a sleep in
#     a biome-ignore-start range or under a biome-ignore-all, while a string that holds one and a
#     suppression of another rule pass;
#   * a comment that names another rule first and the rule's lint, lint/plugin or
#     lint/plugin/no-test-sleep after it, in each of the three forms, fails naming its line;
#   * a comment that names the rule's category after two other rules', or after one with a value in
#     parentheses, quotes the comment up to it, and a comment whose categories are all of other
#     rules, lint/plugin/other and lint/pluginX among them, names none;
#   * the plugin reports a canary under each of the three configuration shapes, and no canary stays
#     in the tree; a configuration with no path a canary can go to fails, named; and with every
#     configuration unchanged, a matcher Biome cannot compile and a matcher that matches nothing
#     each name every configuration's canary as one the plugin did not report;
#   * every run holds the list to the initial seed, the 26 paths of the harness's own SEED: as a
#     first list, against a base that holds no list, the whole seed, the seed less one converted
#     file, one seed path and no path pass, and the summary claims no shrink-only result; a path
#     outside the seed, added to a first list, swapped into one for a converted seed path, or added
#     with no base, fails with the seed's refusal of it as its one problem, and no other line of the
#     output names it;
#   * where the base holds a list, the list only gets shorter against it: a removal passes, and an
#     addition, a swap and a re-addition, each of a seed path whose sleep, entry and "!" entry are
#     valid at the head, fail with "not on the list at" as their one problem; an unreadable base
#     or a base list that is not JSON exits 2. The base is BIOME_SLEEP_BASE, the merge base of a
#     pull request's head with origin/main (a one-commit-deep and a whole checkout of its merge
#     ref), and a merge group's base commit;
#   * through a stand-in Biome, a JSON report that is not JSON, a crash that prints no report, a
#     plugin diagnostic with no file, a verbose run with no "Files processed:" list and a canary
#     report that is not JSON each exit 2, and a canary the plugin meets only with an info, as
#     Biome 2.5.15 reports a plugin that fails to run, is named.
#
# Each case builds a miniature git repository under a temporary directory and copies the real
# script into it, so the script under test is the file CI runs: it resolves its root from its own
# path, which the copy puts at the fixture root. It is a copy, not a symbolic link: Biome 2.5.15
# panics on a file symlink that points outside the project
# (.github/ci-notes/ci.md#why-biome-is-pinned). The policy script, its comment walker and the matcher
# are copied the same way. Every case but the stand-in ones also links in
# this repository's node_modules, so it runs the Biome that bun.lock pins. No case runs the check
# over this repository's own tree: ci.yaml's lint job does (.github/workflows/ci-job-lint.yaml,
# "Check the whole tree with Biome"), on every change.
#
# Run from anywhere, after `bun install`: .github/scripts/check-biome-tree.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-biome-tree.sh"
sleeps_script="$script_dir/check-biome-tree-sleeps.ts"
comments_script="$script_dir/ts_comments.ts"
matcher=$(cd "$script_dir/../biome" && pwd)/no-test-sleep.grit
node_modules=$(cd "$script_dir/../.." && pwd)/node_modules
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }
command -v bun > /dev/null || { echo "  FAIL: bun is required" >&2; exit 1; }
[ -x "$node_modules/.bin/biome" ] || { echo "  FAIL: $node_modules/.bin/biome is missing; run bun install first" >&2; exit 1; }
[ -f "$matcher" ] || { echo "  FAIL: $matcher is missing" >&2; exit 1; }

# root_config <root> [max size] [files.includes entries] [overrides] [plugin override entries]:
# writes the fixture's biome.json in the shape of the repository's: files.maxSize (2000 bytes unless
# given), .github left out of what Biome reads (the copied scripts and matcher are larger than that
# limit, and the repository's own run reads them), JSON left unformatted, so a case writes its
# configurations as it likes, and the override that runs the matcher on the same paths as the
# repository's, with its four scope exclusions. The three last arguments are JSON text: entries
# added to files.includes and to the plugin override's includes, each starting with a comma, and
# overrides put before the plugin override, each ending with one.
root_config() {
  cat > "$1/biome.json" <<JSON
{
  "vcs": { "enabled": true, "clientKind": "git", "useIgnoreFile": true },
  "files": { "maxSize": ${2:-2000}, "includes": ["**", "!!.github"${3:-}] },
  "formatter": { "indentStyle": "space" },
  "json": { "formatter": { "enabled": false } },
  "overrides": [${4:-}
    {
      "includes": [
        "packages/**/*.test.ts", "packages/**/*.test.tsx", "packages/**/*.e2e.ts",
        "scripts/**/*.test.ts", "scripts/**/*.test.tsx", "scripts/**/*.e2e.ts",
        "tools/**/*.test.ts", "tools/**/*.test.tsx", "tools/**/*.e2e.ts",
        "docs/**/*.test.ts", "docs/**/*.test.tsx", "docs/**/*.e2e.ts",
        "*.test.ts", "*.test.tsx", "*.e2e.ts",
        "!packages/dispatch/e2e/**", "!packages/dispatch/web/src/**",
        "!packages/claude-envoy/**", "!packages/test-fixtures/**"${5:-}
      ],
      "plugins": ["./.github/biome/no-test-sleep.grit"]
    }
  ]
}
JSON
}

# envoy_config <root> [plugin override entries] [files.includes entries]: packages/claude-envoy's
# shape, a nested configuration that extends nothing, with its own files.includes and its own
# plugin override. The arguments are JSON text, each starting with a comma.
envoy_config() {
  mkdir -p "$1/packages/claude-envoy"
  cat > "$1/packages/claude-envoy/biome.json" <<JSON
{
  "root": false,
  "files": { "includes": ["**", "!!dist"${3:-}] },
  "formatter": { "indentStyle": "space" },
  "json": { "formatter": { "enabled": false } },
  "overrides": [
    {
      "includes": ["**/*.test.ts", "**/*.test.tsx", "**/*.e2e.ts"${2:-}],
      "plugins": ["../../.github/biome/no-test-sleep.grit"]
    }
  ]
}
JSON
}

# fixtures_config <root> [plugin override entries]: packages/test-fixtures' shape, a nested
# configuration that extends the root's, with its own plugin override.
fixtures_config() {
  mkdir -p "$1/packages/test-fixtures"
  cat > "$1/packages/test-fixtures/biome.json" <<JSON
{
  "root": false,
  "extends": "//",
  "overrides": [
    {
      "includes": ["**/*.test.ts", "**/*.test.tsx", "**/*.e2e.ts"${2:-}],
      "plugins": ["../../.github/biome/no-test-sleep.grit"]
    }
  ]
}
JSON
}

# fixture <name> [max size] [overrides]: a git repository shaped as this one for Biome and its sleep
# rule: the scripts, their comment walker, the matcher, an empty Bun list, the root configuration
# of root_config (with the overrides given), one small TypeScript file and this repository's
# node_modules, all staged and none committed. Echoes its root.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/biome" "$root/src"
  cp "$check_script" "$sleeps_script" "$comments_script" "$root/.github/scripts/"
  cp "$matcher" "$root/.github/biome/no-test-sleep.grit"
  list "$root"
  ln -s "$node_modules" "$root/node_modules"
  printf 'node_modules\n' > "$root/.gitignore"
  root_config "$root" "${2:-2000}" '' "${3:-}"
  ts "$root/src/small.ts" 100
  git -C "$root" init -q
  git -C "$root" add .
  echo "$root"
}

# marker_fixture <name>: a fixture with a 2 MiB limit, and the formatter and the assist off for
# packages/<name>, so each marked shape keeps its own line. Echoes its root.
marker_fixture() {
  local root
  root=$(fixture "$1" 2097152 "
    { \"includes\": [\"packages/$1/**\"], \"formatter\": { \"enabled\": false }, \"assist\": { \"enabled\": false } },")
  mkdir -p "$root/packages/$1"
  echo "$root"
}

# stand_in <root> <script body>: replaces the fixture's node_modules with one whose only Biome is
# a script of the case's own, beside the typescript package the policy reads comments with.
stand_in() {
  rm "$1/node_modules"
  mkdir -p "$1/node_modules/.bin"
  ln -s "$node_modules/typescript" "$1/node_modules/typescript"
  printf '#!/usr/bin/env bash\n%s\n' "$2" > "$1/node_modules/.bin/biome"
  chmod +x "$1/node_modules/.bin/biome"
}

ts() {
  mkdir -p "$(dirname "$1")"
  awk -v n="$2" 'BEGIN {
    s = 0
    for (i = 0; ; i++) {
      line = sprintf("export const v%d = %d;\n", i, i)
      if (s + length(line) + 40 > n) break
      printf "%s", line
      s += length(line)
    }
    rest = n - s - 3
    pad = ""
    for (j = 0; j < rest; j++) pad = pad "x"
    printf "//%s\n", pad
  }' > "$1"
}

# sleepy <file>: a formatted test file that sleeps on the real clock at line 4, column 9.
sleepy() {
  mkdir -p "$(dirname "$1")"
  printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  await Bun.sleep(1);\n});\n' > "$1"
}

# calm <file>: the same test file, waiting for nothing but a settled promise.
calm() {
  mkdir -p "$(dirname "$1")"
  printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  await Promise.resolve();\n});\n' > "$1"
}

REASON="Waits on a loopback server in another process, whose clock no fake timer moves."

# entry <path> [category] [reason]: one entry of the Bun list, as JSON text.
entry() {
  printf '"%s": { "category": "%s", "reason": "%s" }' "$1" "${2:-outside-process-or-server}" "${3-$REASON}"
}

# list <root> [entry...]: writes the fixture's Bun list, holding the entries given in that order.
list() {
  local root=$1
  shift
  local IFS=,
  printf '{ "entries": { %s } }\n' "$*" > "$root/.github/biome/bun-sleep-allowlist.json"
}

# leaving_out <path>...: the "!" entries of a plugin override for those paths, as JSON text that
# starts with a comma.
leaving_out() {
  local path
  for path in "$@"; do
    printf ', "!%s"' "$path"
  done
}

# commit <root> <message>: commits all the fixture holds, and echoes the commit.
commit() {
  git -C "$1" add -A
  git -C "$1" -c user.name=check-biome-tree.test -c user.email=harness@example.invalid commit -q -m "$2"
  git -C "$1" rev-parse HEAD
}

# run_check <root> [NAME=value...]: sets `out` to the combined output and `status` to the exit code.
# The check runs with no GITHUB_EVENT_NAME, GITHUB_EVENT_PATH or BIOME_SLEEP_BASE but the ones a
# case gives, so the event of the CI job that runs this harness never reaches a case.
run_check() {
  local root=$1
  shift
  set +e
  out=$(cd "$root" && env -u GITHUB_EVENT_NAME -u GITHUB_EVENT_PATH -u BIOME_SLEEP_BASE "$@" \
    .github/scripts/check-biome-tree.sh 2>&1)
  status=$?
  set -e
}

# reported <path>: the line numbers of each diagnostic the rule printed for that file, one a line.
reported() {
  grep -oE "^$1:[0-9]+:[0-9]+ plugin" <<< "$out" | cut -d: -f2 | sort -un || true
}

# check_marked <path>...: checks each // reports and // silent mark against the run's diagnostics.
# Sets forms, silent and lines_reported to the counts over all paths given.
check_marked() {
  local path lines number text
  forms=0
  silent=0
  lines_reported=0
  for path in "$@"; do
    lines=$(reported "$path")
    lines_reported=$((lines_reported + $(grep -c . <<< "$lines" || true)))
    while IFS=: read -r number text; do
      forms=$((forms + 1))
      check "reports $path:$number, ${text% // reports}" "$(contains "$lines" "^$number\$")"
    done < <(grep -n ' // reports$' "$root/$path")
    while IFS=: read -r number text; do
      silent=$((silent + 1))
      check "reports nothing at $path:$number, ${text% // silent}" "$(is "$(contains "$lines" "^$number\$")" false)"
    done < <(grep -n ' // silent$' "$root/$path")
  done
}

echo "case: a clean tree passes, with Biome's own output"
root=$(fixture clean)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "keeps Biome's summary" "$(contains "$out" '^Checked [0-9]* files in ')"
check "says Biome skipped nothing" "$(contains "$out" '^check-biome-tree: Biome skipped no file for its size$')"
check "says the sleep policy is clean" "$(contains "$out" '^check-biome-tree: sleep policy clean: 0 test file(s) in scope, 0 listed; ')"
check "says it held the list to the seed alone, with no base, and proves no shrink-only result" \
  "$(contains "$out" '; seed-bound validation only: compared with the initial seed of 26 paths, and with no base (no BIOME_SLEEP_BASE, and the event is no pull_request or merge_group), so this run proves no shrink-only result$')"
check "says the plugin reported the root configuration's canary" \
  "$(contains "$out" '^check-biome-tree: the plugin reported the canary of biome.json$')"

echo "case: a TypeScript file above the limit fails, naming the file (the control)"
root=$(fixture over)
ts "$root/src/big.ts" 3000
git -C "$root" add src/big.ts
run_check "$root"
check "fails" "$(is "$status" 1)"
check "annotates the file for GitHub, with Biome's own sentence" \
  "$(contains "$out" '^::error file=src/big.ts::src/big.ts: Biome reads none of this file and still exits 0. The size of the file is 2.9 KiB, which exceeds the configured maximum of 2.0 KiB')"
check "counts the findings" "$(contains "$out" '^check-biome-tree: Biome skipped 1 file(s) for their size$')"
check "names no other file" "$(is "$(grep -c '^::error' <<< "$out")" 1)"

# The runner ends a workflow command's properties at `::` and splits them on `,`, so a file name
# holding either must reach `file=` escaped, as ci_filter_coverage.py's escape_property writes it,
# or the annotation names another file.
echo "case: a skipped file whose name holds ',' and '::' is annotated with that name escaped"
root=$(fixture escaped)
ts "$root/src/a,b::c.ts" 3000
git -C "$root" add src
run_check "$root"
check "fails" "$(is "$status" 1)"
check "escapes the name in file=, and keeps it whole" \
  "$(contains "$out" '^::error file=src/a%2Cb%3A%3Ac\.ts::src/a,b::c\.ts: Biome reads none of this file')"

echo "case: a file Biome fails on fails with Biome's own output, and names no file"
root=$(fixture biome-fails)
printf 'export const a   =1\n' > "$root/src/bad.ts"
git -C "$root" add src/bad.ts
run_check "$root"
check "fails" "$(is "$status" 1)"
check "keeps Biome's diagnostic" "$(contains "$out" 'Formatter would have printed the following content')"
check "names no file" "$(is "$(grep -c '^::error' <<< "$out")" 0)"

echo "case: a file Biome fails on beside a file it skips: both are reported"
root=$(fixture both)
printf 'export const a   =1\n' > "$root/src/bad.ts"
ts "$root/src/big.ts" 3000
git -C "$root" add src
run_check "$root"
check "fails" "$(is "$status" 1)"
check "keeps Biome's diagnostic" "$(contains "$out" 'Formatter would have printed the following content')"
check "names the skipped file" "$(contains "$out" '^::error file=src/big.ts::')"

echo "case: each of 25 skipped files is named, though Biome prints 20 diagnostics by default"
root=$(fixture many)
for i in $(seq -w 1 25); do
  ts "$root/src/big$i.ts" 3000
done
git -C "$root" add src
run_check "$root"
check "fails for the sizes alone" "$(contains "$out" '^check-biome-tree: Biome skipped 25 file(s) for their size$')"
check "names all 25" "$(is "$(grep -c '^::error file=src/big[0-9]*\.ts::' <<< "$out")" 25)"

echo "case: a nested configuration that extends nothing keeps Biome's default of 1 MiB"
root=$(fixture nested-default 4194304)
mkdir -p "$root/nested"
printf '{ "root": false }\n' > "$root/nested/biome.json"
ts "$root/nested/big.ts" 1100000
ts "$root/src/big.ts" 1100000
git -C "$root" add .
run_check "$root"
check "fails for the size alone" "$(contains "$out" '^check-biome-tree: Biome skipped 1 file(s) for their size$')"
check "names the file under the nested configuration" "$(contains "$out" '^::error file=nested/big.ts::')"
check "names no file under the root limit" "$(is "$(grep -c '^::error' <<< "$out")" 1)"

# The repository's own shape: the root biome.json's files.maxSize (2 MiB) and
# packages/claude-envoy/biome.json, which sets `root: false`, its own includes and no files.maxSize.
# A 1.7 MB file is under the root limit and over Biome's default, so only the file under the
# nested configuration is skipped. --files-max-size does not move that nested limit, so a check
# that compares sizes with the root's limit, or reruns Biome with a larger one, passes this tree.
echo "case: a 1.7 MB file under packages/claude-envoy's configuration is named, the same file elsewhere is not"
root=$(fixture claude-envoy-shape 2097152)
mkdir -p "$root/packages/claude-envoy/src"
printf '{ "root": false, "files": { "includes": ["**", "!!dist"] } }\n' > "$root/packages/claude-envoy/biome.json"
ts "$root/packages/claude-envoy/src/big.ts" 1700000
ts "$root/src/big.ts" 1700000
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the file under the nested configuration" \
  "$(contains "$out" '^::error file=packages/claude-envoy/src/big.ts::.*exceeds the configured maximum of 1.0 MiB')"
check "names no file under the root limit" "$(is "$(grep -c '^::error' <<< "$out")" 1)"

echo "case: the script exits with Biome's own status (a stand-in Biome)"
root=$(fixture status)
stand_in "$root" 'echo "Checked 1 file in 1ms. No fixes applied."; exit 3'
run_check "$root"
check "exits 3" "$(is "$status" 3)"
check "keeps the stand-in's output" "$(contains "$out" '^Checked 1 file in 1ms')"

echo "case: a size diagnostic with no file header exits 2 (a stand-in Biome)"
root=$(fixture no-header)
stand_in "$root" 'printf "  i The size of the file is 2.9 KiB, which exceeds the configured maximum of 2.0 KiB for this project.\nChecked 1 file in 1ms. No fixes applied.\n"'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says it cannot name the file" "$(contains "$out" 'no file header before it, so this check cannot name the file Biome skipped')"

echo "case: a Biome run that prints no summary exits 2, not clean (a stand-in Biome)"
root=$(fixture no-summary)
stand_in "$root" 'exit 0'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says it cannot tell what Biome read" "$(contains "$out" 'Biome printed no summary line, so this check cannot tell what it read')"
check "does not call the tree clean" "$(is "$(contains "$out" 'skipped no file')" false)"

echo "case: a Biome run that checks no file exits 2, not clean (a stand-in Biome)"
root=$(fixture checked-none)
stand_in "$root" 'echo "Checked 0 files in 1ms. No fixes applied."'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says Biome checked no file" "$(contains "$out" 'Biome checked no file, so this check has nothing to call clean')"

echo "case: a tree with no Biome under node_modules exits 2"
root=$(fixture no-biome)
rm "$root/node_modules"
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says to install" "$(contains "$out" 'node_modules/.bin/biome is missing.*run bun install first')"

echo "case: a policy whose typescript package cannot load exits 2"
root=$(fixture no-typescript)
stand_in "$root" 'echo "Checked 1 file in 1ms. No fixes applied."'
rm "$root/node_modules/typescript"
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "names the failed typescript load" \
  "$(contains "$out" '^check-biome-tree: the sleep policy cannot be read: could not load typescript, which this check parses configurations and comments with (Cannot find package .typescript.')"
check "does not call the policy clean" "$(is "$(contains "$out" 'sleep policy clean')" false)"

# ---- The sleep rule. Each case below runs the real matcher through the real script.

# The matcher's boundary: one shape a line, each line marked with what the rule must do there. The
# shapes' own lines are not formatted (one of them is an arrow parameter without parentheses), so
# the fixture turns the formatter and the assist off for them, and leaves the linter on. The file
# of shapes is larger than the fixtures' 2000 bytes, so this one takes the root's limit of 2 MiB.
# The matcher follows a name that a file binds to a sleep of Bun's or to the setTimeout of
# node:timers/promises through the whole file, as it follows an import, so each file of bindings
# binds each name once, and the names that no such binding holds have a file of their own.
echo "case: the matcher reports each of its 49 reporting shapes and none of its 18 silent ones"
root=$(marker_fixture shapes)
cat > "$root/packages/shapes/sleeps.test.ts" <<'TS'
const page = { waitForTimeout: (ms: number) => Promise.resolve(ms) };
const other = () => {};
const tick = () => {};
await Bun.sleep(1); // reports
await Bun["sleep"](1); // reports
await Bun?.sleep(1); // reports
Bun.sleepSync(1); // reports
await page.waitForTimeout(10); // reports
await page?.waitForTimeout(10); // reports
await globalThis.Bun.sleep(1); // reports
globalThis.Bun.sleepSync(1); // reports
await new Promise((r) => setTimeout(r, 10)); // reports
await new Promise<void>((r) => { setTimeout(r, 10); }); // reports
await new Promise((resolve) => setTimeout(() => resolve({ ok: 1 }), 10)); // reports
await new Promise(function (resolve) { return globalThis.setTimeout(resolve, 10); }); // reports
await new Promise((r) => void setTimeout(r)); // reports
await new Promise(r => setTimeout(r, 10)); // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(resolve, 0); await promise; } // reports
await new Promise((r) => (setTimeout(r, 10))); // reports
await new Promise((r) => { void setTimeout(r, 10); }); // reports
await new Promise((resolve) => setTimeout(resolve as () => void, 10)); // reports
await new Promise((r) => setTimeout(r!, 10)); // reports
{ const { promise, resolve: wake } = Promise.withResolvers<void>(); setTimeout(wake, 10); await promise; } // reports
{ const x = Promise.withResolvers<void>(); setTimeout(x.resolve, 10); await x.promise; } // reports
{ const y = Promise.withResolvers<void>(); setTimeout(() => y.resolve(), 10); await y.promise; } // reports
{ const z = Promise.withResolvers<void>(); setTimeout(() => { z.resolve(); }, 10); await z.promise; } // reports
await new Promise<void>((r) => setTimeout(r, 10, undefined)); // reports
{ const w = Promise.withResolvers<void>(); setTimeout(w.resolve, 10, undefined); await w.promise; } // reports
await new Promise<void>((done) => { const g = Promise.withResolvers<void>(); setTimeout(g.resolve, 10); g.promise.then(done); }); // reports
const text = "await Bun.sleep(1); new Promise((r) => setTimeout(r, 10))"; // silent
await new Promise((_resolve, reject) => setTimeout(() => reject(new Error("timed out")), 10)).catch(() => text); // silent
await new Promise((r) => setTimeout(() => { tick(); r(text); }, 10)); // silent
await new Promise((r) => { const t = setTimeout(r, 10); clearTimeout(t); r(text); }); // silent
{ const a = Promise.withResolvers<void>(); setTimeout(() => { tick(); a.resolve(); }, 10); await a.promise; } // silent
setTimeout(other, 10); // silent
{ const v = Promise.withResolvers<void>(); setTimeout(v.reject, 10); await v.promise.catch(other); } // silent
{ const { promise, reject } = Promise.withResolvers<void>(); setTimeout(reject, 10); await promise.catch(other); } // silent
{ const { promise, reject: fail } = Promise.withResolvers<void>(); setTimeout(fail, 10); await promise.catch(other); } // silent
{ const guard = Promise.withResolvers<string>(); setTimeout(() => guard.resolve("never connected"), 100); await guard.promise; } // silent
TS
cat > "$root/packages/shapes/timers-named.test.ts" <<'TS'
import { setTimeout } from "node:timers/promises";
await setTimeout(10); // reports
TS
cat > "$root/packages/shapes/timers-namespace.test.ts" <<'TS'
import * as timers from "node:timers/promises";
import { setTimeout as delay } from "timers/promises";
await timers.setTimeout(10); // reports
await new Promise<void>((done) => delay(10).then(done)); // reports
TS
cat > "$root/packages/shapes/bun-named.test.ts" <<'TS'
import { sleep } from "bun";
import { sleepSync as s } from "bun";
import { sleepSync as a, sleep as b } from "bun";
await sleep(1); // reports
s(1); // reports
a(1); // reports
await b(1); // reports
TS
cat > "$root/packages/shapes/bun-bound.test.ts" <<'TS'
{ const { sleep } = Bun; await sleep(1); } // reports
{ let nap = Bun.sleepSync; nap(1); } // reports
{ var doze = globalThis.Bun.sleep; await doze(1); } // reports
{ const rest = Bun["sleep"]; await rest(1); } // reports
{ const clock = Bun; await clock.sleep(1); } // reports
{ const global = globalThis.Bun; global.sleepSync(1); } // reports
const { sleep: first, sleepSync: second } = Bun;
await first(1); // reports
second(1); // reports
TS
cat > "$root/packages/shapes/bun-global.test.ts" <<'TS'
{ const { sleep } = globalThis.Bun; await sleep(1); } // reports
{ const { sleepSync: idle } = globalThis.Bun; idle(1); } // reports
TS
cat > "$root/packages/shapes/timers-loaded.test.ts" <<'TS'
{ const { setTimeout: wait } = require('node:timers/promises'); await wait(10); } // reports
{ const { setTimeout: pause } = require("timers/promises"); await pause(10); } // reports
{ const { setTimeout } = await import('timers/promises'); await setTimeout(10); } // reports
{ const later = require("timers/promises"); await later.setTimeout(10); } // reports
{ const timers = await import("node:timers/promises"); await timers.setTimeout(10); } // reports
{ const loaded = await import('timers/promises'); await loaded.setTimeout(10); } // reports
TS
cat > "$root/packages/shapes/unbound.test.ts" <<'TS'
const other = { sleep: (ms: number) => ms, sleepSync: (ms: number) => ms, setTimeout: (ms: number) => ms };
{ const sleep = (ms: number) => ms; sleep(1); } // silent
{ const { sleep } = other; sleep(1); } // silent
{ const { sleepSync: nap } = other; nap(1); } // silent
{ const doze = other.sleep; doze(1); } // silent
{ const clock = other; clock.sleep(1); } // silent
{ const kept = Bun.sleep; other.sleep(kept.length); } // silent
{ const { setTimeout: wait } = require("node:timers"); wait(() => {}, 10); } // silent
{ const later = await import("./timers"); later.setTimeout(10); } // silent
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check_marked packages/shapes/sleeps.test.ts packages/shapes/timers-named.test.ts packages/shapes/timers-namespace.test.ts \
  packages/shapes/bun-named.test.ts packages/shapes/bun-bound.test.ts packages/shapes/bun-global.test.ts \
  packages/shapes/timers-loaded.test.ts packages/shapes/unbound.test.ts
check "the controls hold 49 reporting shapes and 18 silent ones" "$(is "$forms $silent" "49 18")"
check "reports 49 lines, no more" "$(is "$lines_reported" 49)"
check "says what each reported call is" "$(contains "$out" 'no-test-sleep: a resolver of Promise.withResolvers given to setTimeout in a test file')"
check "says each of the 9 calls of node:timers/promises' setTimeout is one" \
  "$(is "$(grep -c 'no-test-sleep: a call of the setTimeout of node:timers/promises in a test file' <<< "$out" || true)" 9)"
check "says each of the 22 calls of Bun's sleep or of waitForTimeout sleeps on the real clock" \
  "$(is "$(grep -c 'no-test-sleep: a call that sleeps on the real clock in a test file' <<< "$out" || true)" 22)"

# The matcher reports calls reached through a binding of Bun.sleep, Bun.sleepSync or the
# setTimeout of node:timers/promises, as it reports calls reached through their named imports.
echo "case: the matcher reports a call of Bun.sleep or of node:timers/promises' setTimeout reached through a binding"
root=$(marker_fixture bindings)
cat > "$root/packages/bindings/bindings.test.ts" <<'TS'
{ const { sleep: nap } = Bun; await nap(1); } // reports
{ const { sleepSync } = Bun; sleepSync(1); } // reports
{ const doze = Bun.sleep; await doze(1); } // reports
{ const later = require("node:timers/promises"); await later.setTimeout(10); } // reports
{ const { setTimeout: pause } = await import("node:timers/promises"); await pause(10); } // reports
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check_marked packages/bindings/bindings.test.ts

# A new Promise whose executor only gives its resolver to setTimeout, written in shapes the
# formatter keeps: a block body that returns `void setTimeout(...)`, the resolver in a type
# assertion of the angle-bracket form, in `satisfies`, in two `as` or in `as` under `!`, and a
# callback that voids the resolver's call.
echo "case: the matcher reports a promise that only waits for setTimeout through a returned void, any type wrapper of the resolver, and a callback that voids its call"
root=$(marker_fixture executors)
cat > "$root/packages/executors/executors.test.ts" <<'TS'
await new Promise((r) => { return void setTimeout(r, 10); }); // reports
await new Promise(function (r) { return void setTimeout(r, 10); }); // reports
await new Promise((resolve) => setTimeout(<() => void>resolve, 10)); // reports
await new Promise((resolve) => setTimeout(resolve satisfies unknown, 10)); // reports
await new Promise((resolve) => setTimeout(resolve as unknown as () => void, 10)); // reports
await new Promise((resolve) => setTimeout((resolve as () => void)!, 10)); // reports
await new Promise<void>((resolve) => setTimeout(() => void resolve(), 10)); // reports
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check_marked packages/executors/executors.test.ts

# Parentheses, void and TypeScript wrappers leave the executor's one timeout call and its resolver
# unchanged. The same resolver wrappers count for Promise.withResolvers(), but another statement,
# a resolver stored in another variable, a rejection or a callback resolving with a value does not.
echo "case: the matcher reports wrapped timeout calls and resolvers, and keeps other work outside"
root=$(marker_fixture wrapped-resolvers)
cat > "$root/packages/wrapped-resolvers/wrapped-resolvers.test.ts" <<'TS'
const other = () => {};
const tick = () => {};
await new Promise((r) => setTimeout(r, 10) as unknown); // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(resolve as () => void, 10); await promise; } // reports
await new Promise((r) => { void (setTimeout(r, 10) as unknown); }); // reports
await new Promise((r) => { return (((setTimeout(r, 10)))); }); // reports
await new Promise((r) => (<unknown>(void ((setTimeout(r, 10) as unknown) satisfies unknown)))!); // reports
await new Promise(function (r) { return void (void ((setTimeout(r, 10) satisfies unknown) as unknown)); }); // reports
await new Promise((r) => setTimeout(((<() => void>(r as () => void))! satisfies unknown), 10)); // reports
await new Promise((r) => setTimeout(r as unknown as unknown as unknown as () => void, 10)); // reports
await new Promise<void>((r) => setTimeout(() => void (r as () => void)(), 10)); // reports
await new Promise<void>((r) => setTimeout(() => { void ((r satisfies unknown)!)(); }, 10)); // reports
await new Promise<void>((r) => setTimeout(function () { void (<() => void>(r as () => void))(); }, 10)); // reports
await new Promise((r) => setTimeout(() => (r as (value: unknown) => void)({ ok: 1 }), 10)); // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(resolve satisfies unknown, 10); await promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(<() => void>resolve, 10); await promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(resolve!, 10); await promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout((((resolve))), 10); await promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(((<() => void>(resolve as () => void))! satisfies unknown), 10); await promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(() => void (resolve as () => void)(), 10); await promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(() => { void ((<() => void>(resolve satisfies unknown))!)(); }, 10); await promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(function () { void ((resolve as () => void)!)(); }, 10); await promise; } // reports
{ const pending = Promise.withResolvers<void>(); setTimeout(((pending.resolve as () => void) satisfies unknown)!, 10); await pending.promise; } // reports
{ const pending = Promise.withResolvers<void>(); setTimeout(() => void ((<() => void>(pending.resolve satisfies unknown))!)(), 10); await pending.promise; } // reports
await new Promise<void>((r) => setTimeout(() => (((r()))), 10)); // reports
await new Promise<void>((r) => setTimeout(() => void (((r()))), 10)); // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(() => (((resolve()))), 10); await promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(() => void (((resolve()))), 10); await promise; } // reports
await new Promise((r) => { void (setTimeout(r, 10) as unknown); tick(); }); // silent
await new Promise(function (r) { tick(); return (setTimeout(r, 10) as unknown); }); // silent
await new Promise((r) => { const wake = r as () => void; return setTimeout(wake, 10); }); // silent
{ const { promise, resolve } = Promise.withResolvers<void>(); const wake = resolve as () => void; setTimeout(wake, 10); await promise; } // silent
{ const { promise, reject } = Promise.withResolvers<void>(); setTimeout((reject as () => void)!, 10); await promise.catch(other); } // silent
{ const pending = Promise.withResolvers<void>(); setTimeout((<() => void>(pending.reject satisfies unknown))!, 10); await pending.promise.catch(other); } // silent
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(((other as () => void) satisfies unknown)!, 10); resolve(); await promise; } // silent
{ const { promise, resolve } = Promise.withResolvers<string>(); setTimeout(() => void (resolve as (value: string) => void)("answer"), 10); await promise; } // silent
await new Promise<void>((r) => setTimeout(() => { tick(); void (r as () => void)(); }, 10)); // silent
{ const pending = Promise.withResolvers<void>(); setTimeout(() => { tick(); void (pending.resolve as () => void)(); }, 10); await pending.promise; } // silent
await new Promise((r) => other(setTimeout(r, 10) as unknown)); // silent
await new Promise((r) => setTimeout(other(r as () => void), 10)); // silent
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check_marked packages/wrapped-resolvers/wrapped-resolvers.test.ts
check "the controls hold 26 reporting shapes and 12 silent ones" "$(is "$forms $silent" "26 12")"
check "reports 26 lines, no more" "$(is "$lines_reported" 26)"

# A callback follows the executor's body rule: its expression body, its one expression statement
# or its one `return` statement is the resolver's call, under any parentheses, `void` and
# TypeScript wrappers. Another statement, a resolver passed through a variable first, a call that
# only takes the resolver's call as an argument, or a Promise.withResolvers() resolver called with
# a value does not.
echo "case: the matcher reports a callback whose one return statement or wrapped expression body calls the resolver, and keeps other work outside"
root=$(marker_fixture callback-bodies)
cat > "$root/packages/callback-bodies/callback-bodies.test.ts" <<'TS'
const other = () => {};
const tick = () => {};
await new Promise<void>((r) => setTimeout(function () { return r(); }, 10)); // reports
await new Promise<void>((r) => setTimeout(() => { return r(); }, 10)); // reports
await new Promise<void>((r) => setTimeout(() => { return void r(); }, 10)); // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(function () { return resolve(); }, 10); await promise; } // reports
await new Promise<void>((r) => setTimeout(() => (r() as unknown), 10)); // reports
await new Promise<void>((r) => setTimeout(() => { return (r() satisfies unknown)!; }, 10)); // reports
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(() => { return <unknown>(void resolve()); }, 10); await promise; } // reports
{ const pending = Promise.withResolvers<void>(); setTimeout(function () { return (pending.resolve as () => void)(); }, 10); await pending.promise; } // reports
{ const { promise, resolve } = Promise.withResolvers<string>(); setTimeout(() => { return resolve("x"); }, 10); await promise; } // silent
await new Promise<void>((r) => setTimeout(() => { tick(); return r(); }, 10)); // silent
await new Promise<void>((r) => setTimeout(function () { const done = r; return done(); }, 10)); // silent
await new Promise<void>((r) => setTimeout(() => { return other(r()); }, 10)); // silent
{ const { promise, resolve } = Promise.withResolvers<void>(); setTimeout(() => { tick(); return resolve(); }, 10); await promise; } // silent
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check_marked packages/callback-bodies/callback-bodies.test.ts
check "the controls hold 8 reporting shapes and 5 silent ones" "$(is "$forms $silent" "8 5")"
check "reports 8 lines, no more" "$(is "$lines_reported" 8)"

# Calls through a require or an `await import` of node:timers/promises as a member, optional and
# bracket members of Bun.sleepSync, and a let given Bun.sleep after its declaration.
echo "case: the matcher reports node:timers/promises' setTimeout as a member of its load, Bun.sleepSync in each member form, and a let given Bun.sleep"
root=$(marker_fixture members)
cat > "$root/packages/members/members.test.ts" <<'TS'
await require("node:timers/promises").setTimeout(10); // reports
await (await import("timers/promises")).setTimeout(10); // reports
Bun?.sleepSync(1); // reports
Bun["sleepSync"](1); // reports
{ let late: (ms: number) => Promise<void>; late = Bun.sleep; await late(1); } // reports
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check_marked packages/members/members.test.ts

# The matcher reports a call of Bun.sleep, Bun.sleepSync or node:timers/promises' setTimeout that
# the file names directly, with or without optional chaining,
# a literal bracket key or globalThis, or reaches through one binding the file makes of the
# function, of Bun or of its module (bun, node:timers/promises, timers/promises, or the promises of
# node:timers): a destructuring by an identifier, a string or a computed string key, in a const, let
# or var or in a later assignment, a const, let or var alias, a later assignment to a let or var, an
# import, a require or an `await import`, bound or used as a member, and an optional call of the
# bound name. It follows no value through a function argument, a return value, an object property,
# a second alias or a computed key that is no string literal. Each line here is one form, a key or
# a module named in single quotes on some; each file binds each name once, as the shapes' files do.
# repeated.test.ts calls names from single- and multi-name destructurings, an alias of Bun and
# imports twice: each call is reported, and once.
echo "case: the matcher reports each direct or one-binding sleep form, and none through unfollowed values"
root=$(marker_fixture boundary)
cat > "$root/packages/boundary/named.test.ts" <<'TS'
await require('node:timers/promises').setTimeout(10); // reports
Bun['sleepSync'](1); // reports
await globalThis?.Bun.sleep(1); // reports
globalThis["Bun"].sleepSync(1); // reports
await Bun.sleep?.(1); // reports
await require("node:timers").promises.setTimeout(10); // reports
TS
cat > "$root/packages/boundary/destructured.test.ts" <<'TS'
{ const { sleep: nap } = Bun; await nap?.(1); } // reports
{ const { "sleep": q } = Bun; await q(1); } // reports
{ const { ["sleep"]: c } = Bun; await c(1); } // reports
{ const { sleep } = require("bun"); await sleep(1); } // reports
{ const { promises } = require("node:timers"); await promises.setTimeout(10); } // reports
{ const { Bun: b } = globalThis; await b.sleep(1); } // reports
{ const { "setTimeout": w } = require("node:timers/promises"); await w(10); } // reports
TS
cat > "$root/packages/boundary/assigned.test.ts" <<'TS'
{ let late; late = Bun.sleep; await late(1); } // reports
{ let c; c = Bun; c.sleep(1); } // reports
{ let t; t = require("timers/promises"); await t.setTimeout(1); } // reports
{ let doze; ({ sleep: doze } = Bun); await doze(1); } // reports
TS
cat > "$root/packages/boundary/loaded.test.ts" <<'TS'
{ const { sleep } = await import("bun"); await sleep(1); } // reports
{ const p = require("node:timers").promises; await p.setTimeout(1); } // reports
{ const clock = Bun; await clock.sleep?.(1); } // reports
{ const t = require("timers/promises"); await t["setTimeout"](1); } // reports
TS
cat > "$root/packages/boundary/imported.test.ts" <<'TS'
import { promises } from "node:timers";
import * as bun from "bun";
await promises.setTimeout(10); // reports
await bun.sleep(1); // reports
TS
cat > "$root/packages/boundary/imported-default.test.ts" <<'TS'
import bun from "bun";
await bun.sleep(1); // reports
TS
cat > "$root/packages/boundary/imported-combined.test.ts" <<'TS'
import bun, { sleepSync } from "bun";
import timers, { setTimeout as delay } from "node:timers/promises";
await bun.sleep(1); // reports
sleepSync(2); // reports
await timers.setTimeout(3); // reports
await delay(4); // reports
TS
cat > "$root/packages/boundary/imported-combined-namespace.test.ts" <<'TS'
import bun, * as clock from "bun";
await bun.sleep(1); // reports
await clock.sleep(2); // reports
TS
cat > "$root/packages/boundary/repeated.test.ts" <<'TS'
import { setTimeout as delay } from "node:timers/promises";
const { sleep: a, sleepSync: b } = Bun;
const clock = Bun;
import { sleep } from "bun";
const { sleep: nap } = Bun;
await a(1); // reports
await a(2); // reports
b(3); // reports
b(4); // reports
await clock.sleep(5); // reports
clock.sleepSync(6); // reports
await delay(7); // reports
await delay(8); // reports
await sleep(9); // reports
await sleep(10); // reports
await nap(11); // reports
await nap(12); // reports
TS
cat > "$root/packages/boundary/unfollowed.test.ts" <<'TS'
const k = "sleep";
{ const a = Bun; const b = a; await b.sleep(1); } // silent
{ const d = Bun.sleep; const e = d; await e(1); } // silent
{ const { [k]: q } = Bun; await q(1); } // silent
await Bun[k](1); // silent
{ function f(s: (ms: number) => Promise<void>) { return s(1); } await f(Bun.sleep); } // silent
{ function g() { return Bun.sleep; } const r = g(); await r(1); } // silent
{ const o = { s: Bun.sleep }; await o.s(1); } // silent
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check_marked packages/boundary/named.test.ts packages/boundary/destructured.test.ts packages/boundary/assigned.test.ts \
  packages/boundary/loaded.test.ts packages/boundary/imported.test.ts packages/boundary/imported-default.test.ts \
  packages/boundary/imported-combined.test.ts packages/boundary/imported-combined-namespace.test.ts \
  packages/boundary/repeated.test.ts packages/boundary/unfollowed.test.ts
check "the controls hold 42 reporting forms and 7 silent ones" "$(is "$forms $silent" "42 7")"
check "reports 42 lines, no more" "$(is "$lines_reported" 42)"
check "says each of the 12 calls of node:timers/promises' setTimeout is one, once" \
  "$(is "$(grep -c 'no-test-sleep: a call of the setTimeout of node:timers/promises in a test file' <<< "$out" || true)" 12)"
check "says each of the 30 calls of Bun's sleep sleeps on the real clock, once" \
  "$(is "$(grep -c 'no-test-sleep: a call that sleeps on the real clock in a test file' <<< "$out" || true)" 30)"

# The matcher reports a call of the realTime of @legion/test-fixtures/fake-clock as it reports
# Bun.sleep: realTime waits on the real clock and takes no reason for its wait. It reports a call
# that a file names through its named import, from the package or, as the tests of
# packages/test-fixtures name it, from ./fake-clock, and one that it reaches through one binding of
# realTime or of its module: an import of the module whole, a require or an `await import`, bound
# or used as a member, a destructuring by an identifier, a string or a computed string key, an
# alias, a later assignment and a destructuring in one. It follows no value through a second
# alias, a computed key that is no string literal, a function argument, a return value or an
# object property. It reports no other helper of the module, no realTime of another module, no
# name of the file's own, and neither span nor quiet of @legion/test-fixtures/wait, which take
# the reason of their wait. Each file binds each name once, as the boundary's files do.
echo "case: the matcher reports each direct or one-binding call of the fake-clock module's realTime, and none of its other helpers or through unfollowed values"
root=$(marker_fixture real-time)
cat > "$root/packages/real-time/named.test.ts" <<'TS'
import { realTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { realTimeDeadline } from "@legion/test-fixtures/deadline";
import { quiet, span } from "@legion/test-fixtures/wait";
await realTime(1); // reports
await realTime(2); // reports
await realTime?.(3); // reports
await turn(); // silent
await turnsUntil(() => true, "a fact"); // silent
await realTimeDeadline("a row").reached; // silent
await span(10, "a span of real time that is the subject of the row"); // silent
await quiet("an event", (async function* () {})(), 10, "a span in which no event comes"); // silent
TS
cat > "$root/packages/real-time/relative.test.ts" <<'TS'
import { realTime, turn } from "./fake-clock";
import { realTime as pause } from './fake-clock';
await realTime(1); // reports
await pause(2); // reports
await turn(); // silent
TS
cat > "$root/packages/real-time/whole.test.ts" <<'TS'
import * as clock from "@legion/test-fixtures/fake-clock";
await clock.realTime(1); // reports
await clock["realTime"](2); // reports
await clock?.realTime(3); // reports
await clock.realTime?.(4); // reports
await clock.turn(); // silent
TS
cat > "$root/packages/real-time/loaded.test.ts" <<'TS'
await require("@legion/test-fixtures/fake-clock").realTime(1); // reports
await (await import('./fake-clock')).realTime(2); // reports
await require("./fake-clock")["realTime"](3); // reports
{ const { realTime: wait } = require("@legion/test-fixtures/fake-clock"); await wait(4); } // reports
{ const { realTime } = await import("./fake-clock"); await realTime(5); } // reports
{ const { "realTime": quoted } = require('./fake-clock'); await quoted(6); } // reports
{ const { ["realTime"]: keyed } = await import("@legion/test-fixtures/fake-clock"); await keyed(7); } // reports
{ const later = require("./fake-clock"); await later.realTime(8); } // reports
{ const loaded = await import("@legion/test-fixtures/fake-clock"); await loaded["realTime"](9); } // reports
{ const pause = require("@legion/test-fixtures/fake-clock").realTime; await pause(10); } // reports
{ let late; late = require("./fake-clock").realTime; await late(11); } // reports
{ let t; t = await import("./fake-clock"); await t.realTime?.(12); } // reports
{ let doze; ({ realTime: doze } = require("@legion/test-fixtures/fake-clock")); await doze(13); } // reports
TS
cat > "$root/packages/real-time/unfollowed.test.ts" <<'TS'
const k = "realTime";
{ const a = require("./fake-clock"); const b = a; await b.realTime(1); } // silent
{ const d = require("@legion/test-fixtures/fake-clock").realTime; const e = d; await e(2); } // silent
{ const { [k]: q } = require("./fake-clock"); await q(3); } // silent
{ const m = require("./fake-clock"); await m[k](4); } // silent
{ const n = await import("@legion/test-fixtures/fake-clock"); await n[`realTime`](5); } // silent
{ function f(s: (ms: number) => Promise<void>) { return s(6); } await f(require("./fake-clock").realTime); } // silent
{ function g() { return require("./fake-clock").realTime; } const r = g(); await r(7); } // silent
{ const o = { s: require("@legion/test-fixtures/fake-clock").realTime }; await o.s(8); } // silent
{ const { realTime: other } = require("./other-clock"); await other(9); } // silent
{ const realTime = (ms: number) => Promise.resolve(ms); await realTime(10); } // silent
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check_marked packages/real-time/named.test.ts packages/real-time/relative.test.ts packages/real-time/whole.test.ts \
  packages/real-time/loaded.test.ts packages/real-time/unfollowed.test.ts
check "the controls hold 22 reporting forms and 17 silent ones" "$(is "$forms $silent" "22 17")"
check "reports 22 lines, no more" "$(is "$lines_reported" 22)"
check "says each of the 22 calls of realTime is one, once" \
  "$(is "$(grep -c 'no-test-sleep: a call of the realTime of @legion/test-fixtures/fake-clock in a test file' <<< "$out" || true)" 22)"

# realTime imported by the package's name in single quotes, in a test file of packages/contracts
# under the root's configuration, and from ./fake-clock, in a test file of packages/test-fixtures
# under that package's configuration.
echo "case: a call of realTime imported from the fake-clock module is reported with its file and line, by the package's name under the root's configuration and from ./fake-clock under packages/test-fixtures'"
root=$(fixture real-time-imported)
fixtures_config "$root"
mkdir -p "$root/packages/contracts/src" "$root/packages/test-fixtures/src"
cat > "$root/packages/contracts/src/actor-label.test.ts" <<'TS'
import { test } from "bun:test";
import { realTime } from '@legion/test-fixtures/fake-clock';

test("waits", async () => {
  await realTime(1);
});
TS
cat > "$root/packages/test-fixtures/src/clock-scratch.test.ts" <<'TS'
import { test } from "bun:test";
import { realTime, turn } from "./fake-clock";

test("waits", async () => {
  await realTime(50);
  await turn();
});
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
for path in packages/contracts/src/actor-label.test.ts packages/test-fixtures/src/clock-scratch.test.ts; do
  check "reports $path:5" "$(contains "$out" "^$path:5:9 plugin")"
done
check "says each is a call of realTime, once" \
  "$(is "$(grep -c 'no-test-sleep: a call of the realTime of @legion/test-fixtures/fake-clock in a test file' <<< "$out" || true)" 2)"

echo "case: an unlisted sleep is reported with its file and line under each configuration shape and each suffix"
root=$(fixture domains)
envoy_config "$root"
fixtures_config "$root"
read_paths=(packages/contracts/src/scratch.test.ts packages/claude-envoy/tests/scratch.test.ts
  packages/test-fixtures/src/scratch.test.ts packages/dispatch/scripts/scratch.test.ts
  packages/contracts/src/scratch.test.tsx scripts/e2e/scratch.e2e.ts)
unread_paths=(packages/dispatch/e2e/scratch.e2e.ts packages/dispatch/web/src/scratch.test.tsx)
for path in "${read_paths[@]}" "${unread_paths[@]}"; do
  sleepy "$root/$path"
done
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the rule and what it found" "$(contains "$out" 'no-test-sleep: a call that sleeps on the real clock in a test file')"
for path in "${read_paths[@]}"; do
  check "reports $path:4" "$(contains "$out" "^$path:4:9 plugin")"
done
for path in "${unread_paths[@]}"; do
  check "reads nothing of $path" "$(is "$(contains "$out" "$path")" false)"
done
check "counts the six test files in scope" "$(contains "$out" '^check-biome-tree: sleep policy clean: 6 test file(s) in scope, 0 listed; ')"

echo "case: a tracked test file Biome's file discovery leaves out fails, naming the file"
root=$(fixture discovery)
root_config "$root" 2000 ', "!!packages/contracts/fixtures/classification"'
envoy_config "$root" '' ', "!!tests/skipped"'
printf 'node_modules\nscripts/ignored/\n' > "$root/.gitignore"
calm "$root/packages/contracts/src/read.test.ts"
left_out=(packages/contracts/fixtures/classification/scratch.test.ts packages/claude-envoy/tests/skipped/scratch.test.ts
  scripts/ignored/scratch.test.ts)
for path in "${left_out[@]}"; do
  calm "$root/$path"
done
git -C "$root" add .
git -C "$root" add -f scripts/ignored/scratch.test.ts
run_check "$root"
check "fails" "$(is "$status" 1)"
for path in "${left_out[@]}"; do
  check "names $path" "$(contains "$out" "^check-biome-tree: $path: Biome does not read this test file")"
done
check "names no file Biome reads" "$(is "$(contains "$out" 'read.test.ts: Biome does not read')" false)"

echo "case: a test file under a nested configuration with no plugin override fails, naming the configuration"
root=$(fixture no-envoy-override)
mkdir -p "$root/packages/claude-envoy"
printf '{ "root": false, "files": { "includes": ["**", "!!dist"] }, "formatter": { "indentStyle": "space" }, "json": { "formatter": { "enabled": false } } }\n' \
  > "$root/packages/claude-envoy/biome.json"
sleepy "$root/packages/claude-envoy/tests/scratch.test.ts"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "Biome alone reports no sleep there" "$(is "$(contains "$out" '^packages/claude-envoy/tests/scratch.test.ts:4:9 plugin')" false)"
check "names the file and the configuration" \
  "$(contains "$out" '^check-biome-tree: packages/claude-envoy/tests/scratch.test.ts: packages/claude-envoy/biome.json holds no override whose plugins name .github/biome/no-test-sleep.grit')"

echo "case: a test file under a new top-level directory, which no plugin override includes, fails"
root=$(fixture new-top)
sleepy "$root/newtop/scratch.test.ts"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "Biome alone reports no sleep there" "$(is "$(contains "$out" '^newtop/scratch.test.ts:4:9 plugin')" false)"
check "names the file and the configuration" \
  "$(contains "$out" '^check-biome-tree: newtop/scratch.test.ts: no plugin override of biome.json includes this file')"

# A root configuration whose first override turns the linter off for packages/proof-editor/src,
# and a later one turns it back on, with no rule of its own, for eight of the test files there.
PROOF_OFF='
    {
      "includes": ["packages/proof-editor/src/**"],
      "assist": { "enabled": false },
      "formatter": { "enabled": false },
      "linter": { "enabled": false }
    },'
COVERED_COPIES=(block-ids block-schema dispatch-action-bar-position dispatch-links headless-no-dom
  raw-html-import soft-break-import typed-block-commands)
covered_override() {
  local name sep=""
  printf '\n    {\n      "includes": ['
  for name in "${COVERED_COPIES[@]}"; do
    printf '%s"packages/proof-editor/src/tests/%s.test.ts"' "$sep" "$name"
    sep=", "
  done
  printf '],\n      "linter": {\n        "enabled": true,\n'
  printf '        "rules": { "preset": "none", "suspicious": { "noImportCycles": "off" }, "nursery": { "noFloatingPromises": "off" } }\n'
  printf '      }\n    },'
}

echo "case: a test file the linter is off for fails, naming the file and the configuration"
root=$(fixture linter-off)
root_config "$root" 2000 '' "$PROOF_OFF"
sleepy "$root/packages/proof-editor/src/tests/uncovered.test.ts"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "Biome alone reports no sleep there" "$(is "$(contains "$out" '^packages/proof-editor/src/tests/uncovered.test.ts:4:9 plugin')" false)"
check "names the file, the configuration and the linter" \
  "$(contains "$out" '^check-biome-tree: packages/proof-editor/src/tests/uncovered.test.ts: the linter is off for this file under biome.json')"

echo "case: the eight packages/proof-editor/src/tests copies the linter is turned back on for report a sleep and no other rule"
root=$(fixture proof-copies)
root_config "$root" 2000 '' "$PROOF_OFF$(covered_override)"
for name in "${COVERED_COPIES[@]}" control; do
  path=packages/proof-editor/src/tests/$name.test.ts
  [ "$name" = control ] && path=packages/contracts/src/debugger.test.ts
  mkdir -p "$root/$(dirname "$path")"
  printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  await Bun.sleep(1);\n  debugger;\n});\n' > "$root/$path"
done
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
for name in "${COVERED_COPIES[@]}"; do
  check "reports packages/proof-editor/src/tests/$name.test.ts:4" \
    "$(contains "$out" "^packages/proof-editor/src/tests/$name.test.ts:4:9 plugin")"
done
check "reports no other rule in them" \
  "$(is "$(contains "$out" '^packages/proof-editor/src/tests/[a-z-]*\.test\.ts:[0-9]*:[0-9]* lint/')" false)"
check "the same file elsewhere reports its debugger statement (the control)" \
  "$(contains "$out" '^packages/contracts/src/debugger.test.ts:5:3 lint/suspicious/noDebugger')"
check "counts them in scope and finds them covered" "$(contains "$out" '^check-biome-tree: sleep policy clean: 9 test file(s) in scope, 0 listed; ')"

# listing <root> <path>...: makes each path a staged test file that sleeps, lists it with a valid
# entry, in the list's sorted order, and leaves it out of the plugin override of its configuration:
# packages/claude-envoy's or packages/test-fixtures' for a path under that package, which it then
# writes, and the root's for any other.
listing() {
  local root=$1 path entries=() top=() envoy=() fixtures=()
  shift
  while IFS= read -r path; do
    case $path in
      packages/claude-envoy/*) envoy+=("${path#packages/claude-envoy/}") ;;
      packages/test-fixtures/*) fixtures+=("${path#packages/test-fixtures/}") ;;
      *) top+=("$path") ;;
    esac
    sleepy "$root/$path"
    entries+=("$(entry "$path")")
  done < <(printf '%s\n' "$@" | LC_ALL=C sort)
  root_config "$root" 2000 '' '' "$(leaving_out "${top[@]}")"
  [ "${#envoy[@]}" -eq 0 ] || envoy_config "$root" "$(leaving_out "${envoy[@]}")"
  [ "${#fixtures[@]}" -eq 0 ] || fixtures_config "$root" "$(leaving_out "${fixtures[@]}")"
  list "$root" "${entries[@]}"
  git -C "$root" add -A
}

# The initial seed: the 26 paths in the list's order. It is copied here, not read from the script,
# so a seed the script holds wrongly fails a case. Every run refuses a list key outside it.
SEED=(
  packages/claude-envoy/tests/answers-hook.test.ts
  packages/claude-envoy/tests/channel-fatal-exit.test.ts
  packages/claude-envoy/tests/codex-real.test.ts
  packages/claude-envoy/tests/codex-reopen.test.ts
  packages/claude-envoy/tests/codex-session.test.ts
  packages/claude-envoy/tests/codex-shared-real.test.ts
  packages/claude-envoy/tests/envoy-channel-reopen.test.ts
  packages/claude-envoy/tests/envoy-channel-start-reopen.test.ts
  packages/claude-envoy/tests/open-asks-hook.test.ts
  packages/claude-envoy/tests/process-exit.test.ts
  packages/envoy-client/src/__tests__/ci-results.live.test.ts
  packages/envoy-client/src/__tests__/dispatch-proxy-process.test.ts
  packages/envoy-client/src/__tests__/dispatch-proxy.test.ts
  packages/envoy-client/src/__tests__/dispatch-token-files.test.ts
  packages/envoy-client/src/__tests__/envoy-config.test.ts
  packages/envoy-client/src/__tests__/nats-credential.test.ts
  packages/envoy-client/src/__tests__/nats-redial.test.ts
  packages/envoy-client/src/__tests__/session-reply-grant.test.ts
  packages/pi-envoy/extensions/envoy.test.ts
  packages/pi-legion/extensions/legion-phase-stall-omp.test.ts
  packages/pi-legion/scripts/skill-scenarios/rig.test.ts
  packages/test-fixtures/src/fake-clock.test.ts
  packages/test-fixtures/src/process-end.test.ts
  scripts/e2e/lib/dispatch-thread-pages.test.ts
  scripts/e2e/lib/install-model-gateway.test.ts
  scripts/sessions/__tests__/message-wait.test.ts
)

# Three seed paths under the root's configuration, in the list's order: each case that lists a
# file it means to be valid lists these. X is a test file outside the seed.
A=packages/envoy-client/src/__tests__/envoy-config.test.ts
B=packages/envoy-client/src/__tests__/nats-credential.test.ts
C=packages/envoy-client/src/__tests__/session-reply-grant.test.ts
X=packages/contracts/src/extra.test.ts

# problem_lines: each problem line of the sleep policy in `out`, "check-biome-tree: <where>:
# <what>" with a path for <where>, sorted.
problem_lines() {
  grep -E '^check-biome-tree: [^ ]+: ' <<< "$out" | LC_ALL=C sort || true
}

# only_problems <line>...: true where the problem lines in `out` are those given and no others.
only_problems() {
  is "$(problem_lines)" "$(printf '%s\n' "$@" | LC_ALL=C sort)"
}

# naming <path>: the count of lines in `out` that name the path.
naming() {
  grep -cF -- "$1" <<< "$out" || true
}

# outside_seed <path>: the problem line that refuses a list key outside the initial seed.
outside_seed() {
  printf 'check-biome-tree: .github/biome/bun-sleep-allowlist.json: %s: outside the initial seed of 26 paths, so the list cannot hold it; convert its sleeps' "$1"
}

echo "case: a listed file with a valid entry and its one \"!\" entry passes (the control)"
root=$(fixture listed)
listing "$root" "$A"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "Biome reports no sleep there" "$(is "$(contains "$out" "^$A:4:9 plugin")" false)"
check "counts it as listed" "$(contains "$out" '^check-biome-tree: sleep policy clean: 1 test file(s) in scope, 1 listed; ')"

echo "case: a listed file still fails Biome's other checks (formatting)"
root=$(fixture listed-format)
listing "$root" "$A"
printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  await   Bun.sleep(1);\n});\n' > "$root/$A"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "keeps Biome's formatting diagnostic" "$(contains "$out" 'Formatter would have printed the following content')"
check "reports no sleep there" "$(is "$(contains "$out" "^$A:[0-9]*:[0-9]* plugin")" false)"
check "finds the policy clean" "$(contains "$out" '^check-biome-tree: sleep policy clean: 1 test file(s) in scope, 1 listed; ')"

echo "case: the matcher, the list and every configuration reference all gone exits 2, never clean"
root=$(fixture all-gone)
rm "$root/.github/biome/no-test-sleep.grit" "$root/.github/biome/bun-sleep-allowlist.json"
cat > "$root/biome.json" <<'JSON'
{
  "vcs": { "enabled": true, "clientKind": "git", "useIgnoreFile": true },
  "files": { "maxSize": 2000, "includes": ["**", "!!.github"] },
  "formatter": { "indentStyle": "space" },
  "json": { "formatter": { "enabled": false } }
}
JSON
sleepy "$root/packages/contracts/src/scratch.test.ts"
git -C "$root" add -A
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "Biome alone finds the tree clean" "$(contains "$out" '^check-biome-tree: Biome skipped no file for its size$')"
check "says it cannot read the policy, naming the matcher" \
  "$(contains "$out" '^check-biome-tree: the sleep policy cannot be read: .github/biome/no-test-sleep.grit is missing')"
check "does not call the policy clean" "$(is "$(contains "$out" 'sleep policy clean')" false)"

LIST=.github/biome/bun-sleep-allowlist.json

echo "case: a list entry with no reason fails"
root=$(fixture no-reason)
listing "$root" "$A"
list "$root" "\"$A\": { \"category\": \"outside-process-or-server\" }"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the entry" "$(contains "$out" "^check-biome-tree: $LIST: $A: no reason")"

echo "case: a list entry with a reason under eight words fails"
root=$(fixture short-reason)
listing "$root" "$A"
list "$root" "$(entry "$A" outside-process-or-server "Waits on a real server.")"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the entry and its count" "$(contains "$out" "^check-biome-tree: $LIST: $A: a reason of 5 words, under the 8 a reason takes")"

echo "case: a list entry with a category of neither kind fails"
root=$(fixture bad-category)
listing "$root" "$A"
list "$root" "$(entry "$A" flaky)"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the entry and the two categories" \
  "$(contains "$out" "^check-biome-tree: $LIST: $A: category \"flaky\" is neither outside-process-or-server nor timing-as-subject")"

echo "case: a list entry whose path is no tracked test file in scope fails"
root=$(fixture bad-paths)
ghost=packages/contracts/src/ghost.test.ts
helper=packages/contracts/src/helper.ts
excluded=packages/dispatch/e2e/listed.e2e.ts
root_config "$root" 2000 '' '' "$(leaving_out "$ghost" "$helper" "$excluded")"
ts "$root/$helper" 100
sleepy "$root/$excluded"
list "$root" "$(entry "$ghost")" "$(entry "$helper")" "$(entry "$excluded")"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the untracked path" "$(contains "$out" "^check-biome-tree: $LIST: $ghost: no tracked file")"
check "names the path of another suffix" "$(contains "$out" "^check-biome-tree: $LIST: $helper: no test file of a suffix the rule reads")"
check "names the path the rule leaves out" \
  "$(contains "$out" "^check-biome-tree: $LIST: $excluded: under packages/dispatch/e2e or packages/dispatch/web/src")"

echo "case: list keys out of order fail"
root=$(fixture unsorted)
listing "$root" "$A" "$B"
list "$root" "$(entry "$B")" "$(entry "$A")"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the key out of order" "$(contains "$out" "^check-biome-tree: $LIST: $A: listed after $B, so the keys are not sorted")"

echo "case: a \"!\" entry of a plugin override that the list does not hold fails"
root=$(fixture unlisted-exclusion)
listing "$root" "$A"
list "$root"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "Biome alone reports no sleep there" "$(is "$(contains "$out" "^$A:4:9 plugin")" false)"
check "names the configuration and the path" \
  "$(contains "$out" "^check-biome-tree: biome.json: the plugin override leaves out $A, which $LIST does not list")"

echo "case: a list entry that no plugin override leaves out fails"
root=$(fixture list-only)
sleepy "$root/$A"
list "$root" "$(entry "$A")"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the entry's missing exclusion once" \
  "$(only_problems "check-biome-tree: $A: listed, so the plugin override of biome.json must leave it out with exactly one \"!$A\" entry, and it has 0")"

echo "case: a listed file left out twice reports its duplicate exclusion once"
root=$(fixture duplicate-exclusion)
listing "$root" "$A"
root_config "$root" 2000 '' '' "$(leaving_out "$A" "$A")"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the entry's duplicate exclusion once" \
  "$(only_problems "check-biome-tree: $A: listed, so the plugin override of biome.json must leave it out with exactly one \"!$A\" entry, and it has 2")"

echo "case: a listed file that another configuration's override leaves out fails, naming its own configuration"
root=$(fixture other-config)
envoy_path=packages/claude-envoy/tests/process-exit.test.ts
envoy_config "$root"
root_config "$root" 2000 '' '' "$(leaving_out "$envoy_path")"
sleepy "$root/$envoy_path"
list "$root" "$(entry "$envoy_path")"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names its configuration and the entry it lacks" \
  "$(contains "$out" "^check-biome-tree: $envoy_path: listed, so the plugin override of packages/claude-envoy/biome.json must leave it out with exactly one \"!tests/process-exit.test.ts\" entry, and it has 0")"
check "names the misplaced exclusion and the missing own exclusion, each once" \
  "$(only_problems \
    "check-biome-tree: biome.json: the plugin override leaves out $envoy_path, which packages/claude-envoy/biome.json holds; a listed file's \"!\" entry goes in the plugin override of the configuration that holds it" \
    "check-biome-tree: $envoy_path: listed, so the plugin override of packages/claude-envoy/biome.json must leave it out with exactly one \"!tests/process-exit.test.ts\" entry, and it has 0")"

echo "case: a plugin override that leaves out a directory or a glob fails, at the root and in a nested configuration"
root=$(fixture unexpected-exclusions)
root_config "$root" 2000 '' '' ', "!packages/contracts/**", "!packages/legacy"'
envoy_config "$root" ', "!tests/**"'
for path in packages/legacy/a.test.ts packages/claude-envoy/tests/a.test.ts packages/contracts/src/a.test.ts; do
  calm "$root/$path"
done
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the root glob" "$(contains "$out" '^check-biome-tree: biome.json: the plugin override leaves out "!packages/contracts/[*][*]", a glob')"
check "names the root directory" "$(contains "$out" '^check-biome-tree: biome.json: the plugin override leaves out "!packages/legacy", a directory')"
check "names the nested glob" \
  "$(contains "$out" '^check-biome-tree: packages/claude-envoy/biome.json: the plugin override leaves out "!tests/[*][*]", a glob')"

echo "case: a root plugin override without one of its four scope exclusions fails"
root=$(fixture scope-exclusions)
cat > "$root/biome.json" <<'JSON'
{
  "vcs": { "enabled": true, "clientKind": "git", "useIgnoreFile": true },
  "files": { "maxSize": 2000, "includes": ["**", "!!.github"] },
  "formatter": { "indentStyle": "space" },
  "json": { "formatter": { "enabled": false } },
  "overrides": [
    {
      "includes": [
        "packages/**/*.test.ts", "!packages/dispatch/e2e/**", "!packages/dispatch/web/src/**",
        "!packages/claude-envoy/**"
      ],
      "plugins": ["./.github/biome/no-test-sleep.grit"]
    }
  ]
}
JSON
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the scope exclusion it lacks" \
  "$(contains "$out" '^check-biome-tree: biome.json: the plugin override does not leave out "!packages/test-fixtures/[*][*]", one of the root.s scope paths (packages/dispatch/e2e/[*][*], packages/dispatch/web/src/[*][*], packages/claude-envoy/[*][*], packages/test-fixtures/[*][*])$')"

echo "case: a listed file the rule reports no sleep in any more fails (a stale entry)"
root=$(fixture stale)
listing "$root" "$A"
calm "$root/$A"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the stale entry" "$(contains "$out" "^check-biome-tree: $A: listed, but the rule reports no sleep in it")"

echo "case: each of the nine comments that suppress the rule fails, naming its file and line"
root=$(fixture suppressions)
suppressed_paths=()
suppressed_lines=()
suppressed_forms=()
for kind in "" -all -start; do
  for category in lint lint/plugin lint/plugin/no-test-sleep; do
    path=packages/contracts/src/suppressed-$((${#suppressed_paths[@]} + 1)).test.ts
    mkdir -p "$root/$(dirname "$path")"
    case $kind in
      "")
        printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  // biome-ignore %s: scratch\n  await Bun.sleep(1);\n});\n' "$category" > "$root/$path"
        line=4 ;;
      -all)
        printf '// biome-ignore-all %s: scratch\nimport { test } from "bun:test";\n\ntest("waits", async () => {\n  await Bun.sleep(1);\n});\n' "$category" > "$root/$path"
        line=1 ;;
      -start)
        printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  // biome-ignore-start %s: scratch\n  await Bun.sleep(1);\n  // biome-ignore-end %s: scratch\n});\n' "$category" "$category" > "$root/$path"
        line=4 ;;
    esac
    suppressed_paths+=("$path")
    suppressed_lines+=("$line")
    suppressed_forms+=("biome-ignore$kind $category")
  done
done
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
for i in "${!suppressed_paths[@]}"; do
  check "names ${suppressed_paths[$i]}:${suppressed_lines[$i]}, ${suppressed_forms[$i]}" \
    "$(contains "$out" "^check-biome-tree: ${suppressed_paths[$i]}:${suppressed_lines[$i]}: a comment that suppresses the rule no-test-sleep")"
done
check "names no end of a range" "$(is "$(contains "$out" ':6: a comment that suppresses the rule')" false)"

echo "case: a string that holds a suppression, and a suppression of another rule, pass"
root=$(fixture suppression-controls)
mkdir -p "$root/packages/contracts/src"
cat > "$root/packages/contracts/src/controls.test.ts" <<'TS'
import { expect, test } from "bun:test";

const note = "// biome-ignore lint/plugin: no comment";

test("reads", () => {
  const template = `${note} /* biome-ignore-all lint: no comment */`;
  // biome-ignore lint/suspicious/noExplicitAny: a rule of its own, not the sleep rule
  const value: any = template;
  expect(value).toContain("biome-ignore");
});
TS
git -C "$root" add .
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "finds the policy clean" "$(contains "$out" '^check-biome-tree: sleep policy clean: 1 test file(s) in scope, 0 listed; ')"

# A sleep in a test file under a range and a file suppression of the rule.
SUPPRESSED=packages/contracts/src/actor-label.test.ts

echo "case: a sleep in a biome-ignore-start lint/plugin/no-test-sleep range fails, naming its file and line"
root=$(fixture suppressed-range)
mkdir -p "$root/$(dirname "$SUPPRESSED")"
printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  // biome-ignore-start lint/plugin/no-test-sleep: scratch\n  await Bun.sleep(1);\n  // biome-ignore-end lint/plugin/no-test-sleep: scratch\n});\n' > "$root/$SUPPRESSED"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "Biome alone reports no sleep there" "$(is "$(contains "$out" "^$SUPPRESSED:5:9 plugin")" false)"
check "names the file, the line and the rule" \
  "$(contains "$out" "^check-biome-tree: $SUPPRESSED:4: a comment that suppresses the rule no-test-sleep (\"biome-ignore-start lint/plugin/no-test-sleep\")")"

echo "case: a sleep under biome-ignore-all lint/plugin at the top of its file fails, naming the file"
root=$(fixture suppressed-file)
mkdir -p "$root/$(dirname "$SUPPRESSED")"
printf '// biome-ignore-all lint/plugin: scratch\nimport { test } from "bun:test";\n\ntest("waits", async () => {\n  await Bun.sleep(1);\n});\n' > "$root/$SUPPRESSED"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "Biome alone reports no sleep there" "$(is "$(contains "$out" "^$SUPPRESSED:5:9 plugin")" false)"
check "names the file, its first line and the rule" \
  "$(contains "$out" "^check-biome-tree: $SUPPRESSED:1: a comment that suppresses the rule no-test-sleep (\"biome-ignore-all lint/plugin\")")"

# Biome 2.5.15 takes more than one category in a suppression comment, and honours each: a comment
# that names another rule first and lint, lint/plugin or lint/plugin/no-test-sleep second silences
# the sleep rule as the one-category comment does. The policy fails a run on each comment with
# one of those three categories that suppresses the rule.
echo "case: a comment that suppresses the rule with it as a later category fails, naming its file and line"
root=$(fixture suppressions-later-category)
mkdir -p "$root/packages/contracts/src"
printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  // biome-ignore lint/suspicious/noExplicitAny lint/plugin: scratch\n  await Bun.sleep(1);\n});\n' > "$root/packages/contracts/src/later-line.test.ts"
printf '// biome-ignore-all lint/style/useConst lint: scratch\nimport { test } from "bun:test";\n\ntest("waits", async () => {\n  await Bun.sleep(1);\n});\n' > "$root/packages/contracts/src/later-all.test.ts"
printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  // biome-ignore-start lint/suspicious/noDebugger lint/plugin/no-test-sleep: scratch\n  await Bun.sleep(1);\n  // biome-ignore-end lint/suspicious/noDebugger lint/plugin/no-test-sleep: scratch\n});\n' > "$root/packages/contracts/src/later-start.test.ts"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
for later in later-line:4:5 later-all:1:5 later-start:4:5; do
  IFS=: read -r name line slept <<< "$later"
  check "Biome alone reports no sleep in $name.test.ts" \
    "$(is "$(contains "$out" "^packages/contracts/src/$name.test.ts:$slept:9 plugin")" false)"
  check "names packages/contracts/src/$name.test.ts:$line as a comment that suppresses the rule" \
    "$(contains "$out" "^check-biome-tree: packages/contracts/src/$name.test.ts:$line: a comment that suppresses the rule no-test-sleep")"
done

# The problem line quotes a comment that names the rule after other rules' categories up to the
# rule's category, a category's value in parentheses, colon and all, included: Biome 2.5.15 reads
# `lint/suspicious/noExplicitAny(x: y)` as one category and honours the lint/plugin after it. A
# comment whose categories are all of other rules names no suppression, and neither does
# lint/plugin/other, another plugin's category, or lint/pluginX, which only starts as the rule's
# does (Biome 2.5.15 refuses that category, which fails Biome's own run).
echo "case: a suppression quotes its categories up to the rule's, and one of other rules' categories alone names none"
root=$(fixture suppressions-categories)
mkdir -p "$root/packages/contracts/src"
printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  // biome-ignore lint/suspicious/noExplicitAny lint/suspicious/noDebugger lint/plugin/no-test-sleep: scratch\n  await Bun.sleep(1);\n});\n' > "$root/packages/contracts/src/later-third.test.ts"
printf 'import { test } from "bun:test";\n\ntest("waits", async () => {\n  // biome-ignore lint/suspicious/noExplicitAny(x: y) lint/plugin: scratch\n  await Bun.sleep(1);\n});\n' > "$root/packages/contracts/src/later-value.test.ts"
cat > "$root/packages/contracts/src/others.test.ts" <<'TS'
import { expect, test } from "bun:test";

test("reads", () => {
  // biome-ignore lint/suspicious/noExplicitAny lint/style/useConst: two rules of their own, not the sleep rule
  let value: any = "kept";
  // biome-ignore lint/suspicious/noExplicitAny lint/plugin/other: another plugin's category, not the sleep rule
  const other: any = value;
  // biome-ignore lint/suspicious/noExplicitAny lint/pluginX: a category that only starts as the rule's
  const third: any = other;
  expect(third).toBe("kept");
});
TS
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
for name in later-third later-value; do
  check "Biome alone reports no sleep in $name.test.ts" \
    "$(is "$(contains "$out" "^packages/contracts/src/$name.test.ts:5:9 plugin")" false)"
done
check "Biome refuses the category lint/pluginX" "$(contains "$out" 'Failed to parse category "lint/pluginX"')"
check "names later-third.test.ts:4 and later-value.test.ts:4, quoting each comment up to the rule's category, and no comment of others.test.ts" \
  "$(only_problems \
    "check-biome-tree: packages/contracts/src/later-third.test.ts:4: a comment that suppresses the rule no-test-sleep (\"biome-ignore lint/suspicious/noExplicitAny lint/suspicious/noDebugger lint/plugin/no-test-sleep\"); convert the wait, or list the file with its reason" \
    "check-biome-tree: packages/contracts/src/later-value.test.ts:4: a comment that suppresses the rule no-test-sleep (\"biome-ignore lint/suspicious/noExplicitAny(x: y) lint/plugin\"); convert the wait, or list the file with its reason")"

# ---- The canary: in each run, each configuration whose overrides name the plugin gets a test file
# of the run's own that holds one Bun.sleep call, and the plugin must report it.

# canary_missing <configuration> <canary directory>: the problem line, as a regex, that names the
# configuration's canary, in that directory ("" or ending in "/"), as one the plugin did not report.
canary_missing() {
  printf '^check-biome-tree: %s: the plugin did not report its canary, %scheck-biome-tree-canary-[0-9a-f-]*[.]test[.]ts, ' "$1" "$2"
}

# Each configuration that runs the plugin in the three shapes, and the directory its canary goes to.
CANARIES=("biome.json:" "packages/claude-envoy/biome.json:packages/claude-envoy/"
  "packages/test-fixtures/biome.json:packages/test-fixtures/")

echo "case: the plugin reports the canary of each configuration that runs it, and no canary stays in the tree"
root=$(fixture canaries)
envoy_config "$root"
fixtures_config "$root"
for path in packages/contracts/src/calm.test.ts packages/claude-envoy/tests/calm.test.ts packages/test-fixtures/src/calm.test.ts; do
  calm "$root/$path"
done
git -C "$root" add .
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says the plugin reported the canary of each configuration" \
  "$(contains "$out" '^check-biome-tree: the plugin reported the canary of biome.json, packages/claude-envoy/biome.json, packages/test-fixtures/biome.json$')"
check "names no canary the plugin did not report" "$(is "$(contains "$out" 'did not report its canary')" false)"
check "leaves no file git does not track" \
  "$(is "$(git -C "$root" status --porcelain --untracked-files=all | grep -c '^??' || true)" 0)"
check "says the sleep policy is clean" "$(contains "$out" '^check-biome-tree: sleep policy clean: 3 test file(s) in scope, 0 listed; ')"

echo "case: a configuration whose plugin override takes no path a canary can go to fails, naming the configuration"
root=$(fixture no-canary-path)
mkdir -p "$root/packages/claude-envoy"
cat > "$root/packages/claude-envoy/biome.json" <<'JSON'
{
  "root": false,
  "files": { "includes": ["**", "!!dist"] },
  "formatter": { "indentStyle": "space" },
  "json": { "formatter": { "enabled": false } },
  "overrides": [
    { "includes": ["tests/kept.test.ts"], "plugins": ["../../.github/biome/no-test-sleep.grit"] }
  ]
}
JSON
calm "$root/packages/claude-envoy/tests/kept.test.ts"
git -C "$root" add .
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the configuration, and finds nothing else" \
  "$(is "$(problem_lines)" "check-biome-tree: packages/claude-envoy/biome.json: no path for the canary of the plugin: none of the directories tried holds a test file path that this configuration holds, its plugin override includes and leaves in, the linter is on for and Biome reads, so this check cannot show that the rule runs on its test files")"
check "still says the plugin reported the root configuration's canary" \
  "$(contains "$out" '^check-biome-tree: the plugin reported the canary of biome.json$')"

# These cases change the matcher alone, never a configuration, so Biome loads the plugin as
# before. The uncompilable matcher has a listed file, so the policy's verbose run over the test
# files in scope meets the same matcher, and stops the policy after the canaries.
echo "case: a matcher Biome cannot compile names the canary of each configuration as not reported"
root=$(fixture uncompilable-matcher)
envoy_config "$root"
fixtures_config "$root"
listing "$root" "$A"
printf 'engine biome(1.0)\nlanguage js(typescript, jsx)\n\nthis is not ( a pattern {\n' > "$root/.github/biome/no-test-sleep.grit"
git -C "$root" add -A
run_check "$root"
check "fails with Biome's own status" "$(is "$status" 1)"
check "keeps Biome's word that it cannot compile the plugin" "$(contains "$out" 'Failed to compile the Grit plugin')"
for canary in "${CANARIES[@]}"; do
  check "names the canary of ${canary%%:*} as not reported" "$(contains "$out" "$(canary_missing "${canary%%:*}" "${canary#*:}")")"
done
check "says Biome printed no report of the canaries" \
  "$(is "$(grep -c 'did not report its canary.*; Biome exited 1 and printed no report' <<< "$out" || true)" 3)"
check "then says the verbose run cannot be read" \
  "$(contains "$out" "^check-biome-tree: the sleep policy cannot be read: Biome's verbose run printed no \"Files processed:\" list (it exited 1)")"

echo "case: a matcher that matches nothing names the canary of each configuration as not reported, and nothing else fails"
root=$(fixture nonmatching-matcher)
envoy_config "$root"
fixtures_config "$root"
sleepy "$root/$SUPPRESSED"
printf 'engine biome(1.0)\nlanguage js(typescript, jsx)\n\n`never_called_anywhere($wait)` where {\n  register_diagnostic(span=$wait, message="no-test-sleep: never")\n}\n' > "$root/.github/biome/no-test-sleep.grit"
git -C "$root" add -A
run_check "$root"
check "fails" "$(is "$status" 1)"
check "Biome alone finds the tree clean" "$(contains "$out" '^check-biome-tree: Biome skipped no file for its size$')"
check "Biome reports no sleep in $SUPPRESSED" "$(is "$(contains "$out" "^$SUPPRESSED:4:9 plugin")" false)"
for canary in "${CANARIES[@]}"; do
  check "names the canary of ${canary%%:*} as not reported" "$(contains "$out" "$(canary_missing "${canary%%:*}" "${canary#*:}")")"
done
check "finds nothing but the three canaries" "$(is "$(problem_lines | wc -l | tr -d ' ')" 3)"

# ---- The initial seed: every run holds the list to it. With no base, or a base that holds no list
# (the first list), the seed is the only limit, and the summary claims no shrink-only result.

# first_list <name>: a fixture whose one commit, the base of a first list, holds no list. Sets
# `root` and `base`.
first_list() {
  root=$(fixture "$1")
  rm "$root/.github/biome/bun-sleep-allowlist.json"
  base=$(commit "$root" "no list yet")
}

# first_summary <in scope> <listed>: the clean summary of a first list against `base`, as a regex.
first_summary() {
  printf '^check-biome-tree: sleep policy clean: %s test file(s) in scope, %s listed; compared with the initial seed of 26 paths alone: commit %s (BIOME_SLEEP_BASE=%s) holds no list, so the seed is the limit$' \
    "$1" "$2" "$base" "$base"
}

# The seed less one file, whose sleeps a case converts.
converted=packages/envoy-client/src/__tests__/nats-redial.test.ts
kept=()
for path in "${SEED[@]}"; do
  [ "$path" = "$converted" ] || kept+=("$path")
done

echo "case: the first list: the whole initial seed passes against a base that holds no list"
first_list first-seed
listing "$root" "${SEED[@]}"
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "exits 0" "$(is "$status" 0)"
check "Biome reports no sleep in a listed file" "$(is "$(contains "$out" '^[^ ]*:[0-9]*:[0-9]* plugin')" false)"
check "says the seed is the limit, and claims no shrink-only result" "$(contains "$out" "$(first_summary 26 26)")"

echo "case: the first list: the seed less one file passes once that file's sleeps are converted"
first_list first-reduced
listing "$root" "${kept[@]}"
calm "$root/$converted"
git -C "$root" add -A
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "exits 0" "$(is "$status" 0)"
check "says the seed is the limit, and claims no shrink-only result" "$(contains "$out" "$(first_summary 26 25)")"

echo "case: the first list: one seed path passes"
first_list first-subset
listing "$root" "$A"
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "exits 0" "$(is "$status" 0)"
check "says the seed is the limit, and claims no shrink-only result" "$(contains "$out" "$(first_summary 1 1)")"

echo "case: the first list: an empty list passes"
first_list first-empty
list "$root"
git -C "$root" add -A
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "exits 0" "$(is "$status" 0)"
check "says the seed is the limit, and claims no shrink-only result" "$(contains "$out" "$(first_summary 0 0)")"

echo "case: the first list: a path outside the seed, added with a valid entry, fails with that refusal alone"
first_list first-addition
listing "$root" "$A" "$X"
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "fails" "$(is "$status" 1)"
check "refuses $X as outside the initial seed, and finds nothing else" "$(only_problems "$(outside_seed "$X")")"
check "names $X on that line alone: no unlisted sleep, parity or stale finding" "$(is "$(naming "$X")" 1)"

echo "case: the first list: a path outside the seed, swapped in for a converted seed path, fails with that refusal alone"
first_list first-swap
listing "$root" "${kept[@]}" "$X"
calm "$root/$converted"
git -C "$root" add -A
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "fails" "$(is "$status" 1)"
check "lists as many paths as the seed holds" \
  "$(is "$(grep -o '"category"' "$root/.github/biome/bun-sleep-allowlist.json" | wc -l | tr -d ' ')" "${#SEED[@]}")"
check "refuses $X as outside the initial seed, and finds nothing else" "$(only_problems "$(outside_seed "$X")")"
check "names $X on that line alone: no unlisted sleep, parity or stale finding" "$(is "$(naming "$X")" 1)"

echo "case: no base: a path outside the seed, added with a valid entry, fails with that refusal alone"
root=$(fixture no-base-addition)
listing "$root" "$A" "$X"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "refuses $X as outside the initial seed, and finds nothing else" "$(only_problems "$(outside_seed "$X")")"
check "names $X on that line alone: no unlisted sleep, parity or stale finding" "$(is "$(naming "$X")" 1)"
check "says it held the list to the seed alone, and proves no shrink-only result" \
  "$(contains "$out" '^check-biome-tree: the sleep policy found 1 problem(s); seed-bound validation only: compared with the initial seed of 26 paths, and with no base (no BIOME_SLEEP_BASE, and the event is no pull_request or merge_group), so this run proves no shrink-only result$')"

# ---- Shrink-only: where the base holds a list, the list at HEAD against it too. Each addition,
# swap and re-addition is of a seed path whose sleep, entry and "!" entry are valid at HEAD, so the
# refusal of the base's list is its one problem.

echo "case: shrink-only: a removal against BIOME_SLEEP_BASE passes"
root=$(fixture shrink-removal)
listing "$root" "$A" "$B"
base=$(commit "$root" "lists a and b")
listing "$root" "$A"
calm "$root/$B"
git -C "$root" add -A
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "exits 0" "$(is "$status" 0)"
check "says what it compared with" \
  "$(contains "$out" "^check-biome-tree: sleep policy clean: 2 test file(s) in scope, 1 listed; compared with the initial seed of 26 paths and with the list at commit $base (BIOME_SLEEP_BASE=$base)$")"

echo "case: shrink-only: an addition fails, though its reason is valid and its configuration matches"
root=$(fixture shrink-addition)
listing "$root" "$A" "$B"
base=$(commit "$root" "lists a and b")
listing "$root" "$A" "$B" "$C"
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "fails" "$(is "$status" 1)"
check "names the new entry, and finds nothing else" \
  "$(only_problems "check-biome-tree: $LIST: $C: not on the list at commit $base (BIOME_SLEEP_BASE=$base); the list only gets shorter")"
check "names $C on that line alone" "$(is "$(naming "$C")" 1)"

echo "case: shrink-only: an equal-count swap fails"
root=$(fixture shrink-swap)
listing "$root" "$A" "$B"
base=$(commit "$root" "lists a and b")
listing "$root" "$A" "$C"
calm "$root/$B"
git -C "$root" add -A
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "fails" "$(is "$status" 1)"
check "names the entry swapped in, and finds nothing else" \
  "$(only_problems "check-biome-tree: $LIST: $C: not on the list at commit $base (BIOME_SLEEP_BASE=$base); the list only gets shorter")"
check "names $C on that line alone" "$(is "$(naming "$C")" 1)"

echo "case: shrink-only: a removed seed path added back fails, though it is in the seed"
root=$(fixture shrink-readd)
listing "$root" "$A" "$B"
commit "$root" "lists a and b" > /dev/null
listing "$root" "$A"
calm "$root/$B"
base=$(commit "$root" "converts b")
listing "$root" "$A" "$B"
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "fails" "$(is "$status" 1)"
check "names the entry added back, and finds nothing else" \
  "$(only_problems "check-biome-tree: $LIST: $B: not on the list at commit $base (BIOME_SLEEP_BASE=$base); the list only gets shorter")"
check "names $B on that line alone" "$(is "$(naming "$B")" 1)"

echo "case: shrink-only: a base that cannot be read exits 2"
root=$(fixture shrink-unreadable)
run_check "$root" BIOME_SLEEP_BASE=no-such-commit
check "exits 2" "$(is "$status" 2)"
check "says it cannot read the base" \
  "$(contains "$out" '^check-biome-tree: the sleep policy cannot be read: could not read the base, BIOME_SLEEP_BASE=no-such-commit: ')"

echo "case: shrink-only: a list at the base that is not JSON exits 2"
root=$(fixture shrink-malformed)
printf '{ "entries": \n' > "$root/.github/biome/bun-sleep-allowlist.json"
base=$(commit "$root" "a broken list")
list "$root"
git -C "$root" add -A
run_check "$root" "BIOME_SLEEP_BASE=$base"
check "exits 2" "$(is "$status" 2)"
check "says the base's list is not JSON" \
  "$(contains "$out" "^check-biome-tree: the sleep policy cannot be read: $LIST at commit $base (BIOME_SLEEP_BASE=$base) is not JSON")"

# The base of an event: an origin whose main moved on after two pull requests branched from it,
# GitHub's merge ref of each (main's tip its first parent), and a merge queue branch. Each checkout
# is made as actions/checkout makes one: the run's one commit, fetched from origin over file://.
origin=$(fixture origin)
git -C "$origin" symbolic-ref HEAD refs/heads/main
listing "$origin" "$A" "$B"
m0=$(commit "$origin" "main lists a and b")
git -C "$origin" checkout -q -b adds-c
listing "$origin" "$A" "$B" "$C"
p1=$(commit "$origin" "pull request 1 lists c")
git -C "$origin" checkout -q -b converts-b "$m0"
listing "$origin" "$A"
calm "$origin/$B"
p2=$(commit "$origin" "pull request 2 converts b")
git -C "$origin" checkout -q main
ts "$origin/src/moved.ts" 100
m1=$(commit "$origin" "main moves on")
for pr in 1 2; do
  head=$p1
  [ "$pr" = 2 ] && head=$p2
  git -C "$origin" checkout -q --detach main
  git -C "$origin" -c user.name=check-biome-tree.test -c user.email=harness@example.invalid \
    merge -q --no-ff -m "Merge $head into main" "$head"
  git -C "$origin" update-ref "refs/pull/$pr/merge" HEAD
done
git -C "$origin" checkout -q main
git -C "$origin" update-ref refs/heads/gh-readonly-queue/main/pr-1 refs/pull/1/merge
git -C "$origin" config uploadpack.allowFilter true
git -C "$origin" config uploadpack.allowAnySHA1InWant true

# checkout_of <name> <ref> [depth]: a checkout of origin's <ref>, one commit deep unless the depth
# given is 0 (the ref's whole history), with this repository's node_modules linked in. Echoes it.
checkout_of() {
  local root="$work/$1" depth=()
  [ "${3:-1}" = 0 ] || depth=("--depth=${3:-1}")
  git init -q "$root"
  git -C "$root" remote add origin "file://$origin"
  git -C "$root" fetch -q --no-tags "${depth[@]}" origin "$2"
  git -C "$root" checkout -q --detach FETCH_HEAD
  ln -s "$node_modules" "$root/node_modules"
  echo "$root"
}

echo "case: shrink-only: a pull request's base is the merge base of its head with origin/main, in a one-commit-deep checkout"
root=$(checkout_of pr-shallow refs/pull/1/merge)
printf '{ "pull_request": { "head": { "sha": "%s" } } }\n' "$p1" > "$work/pr-1.json"
check "the checkout is one commit deep" "$(is "$(git -C "$root" rev-parse --is-shallow-repository)" true)"
run_check "$root" GITHUB_EVENT_NAME=pull_request "GITHUB_EVENT_PATH=$work/pr-1.json"
check "fails" "$(is "$status" 1)"
check "names the entry the pull request adds, against the merge base" \
  "$(contains "$out" "^check-biome-tree: $LIST: $C: not on the list at commit $m0 (the merge base of the pull request's head $p1 with origin/main); ")"
check "leaves the checkout no partial clone" "$(is "$(git -C "$root" config --get remote.origin.promisor || echo none)" none)"

echo "case: shrink-only: the same base in a whole checkout, where a pull request that converts a listed file passes"
root=$(checkout_of pr-whole refs/pull/2/merge 0)
printf '{ "pull_request": { "head": { "sha": "%s" } } }\n' "$p2" > "$work/pr-2.json"
run_check "$root" GITHUB_EVENT_NAME=pull_request "GITHUB_EVENT_PATH=$work/pr-2.json"
check "exits 0" "$(is "$status" 0)"
check "says what it compared with" \
  "$(contains "$out" "; compared with the initial seed of 26 paths and with the list at commit $m0 (the merge base of the pull request's head $p2 with origin/main)$")"

echo "case: shrink-only: a merge group's base is the group's base commit, fetched into a one-commit-deep checkout"
root=$(checkout_of group refs/heads/gh-readonly-queue/main/pr-1)
printf '{ "merge_group": { "base_sha": "%s", "head_sha": "%s" } }\n' "$m1" "$(git -C "$origin" rev-parse refs/pull/1/merge)" > "$work/group.json"
run_check "$root" GITHUB_EVENT_NAME=merge_group "GITHUB_EVENT_PATH=$work/group.json"
check "fails" "$(is "$status" 1)"
check "names the entry the group adds, against its base" \
  "$(contains "$out" "^check-biome-tree: $LIST: $C: not on the list at commit $m1 (the merge group's base); ")"

# ---- Biome's other outputs, in shapes a real run cannot be made to print (a stand-in Biome).

VERBOSE_OK="printf '  i Files processed:\\n  \\n  - $A\\n  \\n'"

# canary_report <severity> <message>: the body of a stand-in Biome's canary run, which prints a JSON
# report with one plugin diagnostic of that severity and message on each file the run names.
canary_report() {
  printf 'printf "{\\"diagnostics\\": ["; sep=; for arg in "$@"; do case $arg in lint | -*) ;; *) printf "%%s{\\"category\\": \\"plugin\\", \\"severity\\": \\"%s\\", \\"message\\": \\"%s\\", \\"location\\": {\\"path\\": \\"%%s\\"}}" "$sep" "$arg"; sep=, ;; esac; done; echo "]}"' "$1" "$2"
}

CANARIES_REPORTED=$(canary_report error "no-test-sleep: a call that sleeps on the real clock in a test file")

# policy_stand_in <root> <lint --verbose body> <plugin-only lint body> [canary lint body]: a stand-in
# Biome whose check prints a summary of files checked, and whose three lint runs do what the case
# gives: the verbose run, the plugin-only run (--config-path) and the canary run, which reports the
# rule's sleep on each canary where the case gives no body for it.
policy_stand_in() {
  stand_in "$1" "case \"\$1\" in
  check) echo 'Checked 3 files in 1ms. No fixes applied.' ;;
  lint)
    case \" \$* \" in
      *' --verbose '*) $2 ;;
      *' --config-path='*) $3 ;;
      *) ${4:-$CANARIES_REPORTED} ;;
    esac ;;
esac"
}

echo "case: a plugin-only report that is not JSON exits 2 (a stand-in Biome)"
root=$(fixture json-malformed)
listing "$root" "$A"
policy_stand_in "$root" "$VERBOSE_OK" 'echo "{\"diagnostics\": ["; exit 1'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says the report is not JSON" "$(contains "$out" "^check-biome-tree: the sleep policy cannot be read: Biome's plugin-only run printed a report that is not JSON")"

echo "case: a plugin-only run that crashes and prints no report exits 2 (a stand-in Biome)"
root=$(fixture json-crash)
listing "$root" "$A"
policy_stand_in "$root" "$VERBOSE_OK" 'echo "thread main panicked" >&2; exit 101'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says Biome printed no report" \
  "$(contains "$out" "^check-biome-tree: the sleep policy cannot be read: Biome's plugin-only run exited 101 and printed no report")"

echo "case: a plugin diagnostic that names no file exits 2 (a stand-in Biome)"
root=$(fixture json-no-file)
listing "$root" "$A"
policy_stand_in "$root" "$VERBOSE_OK" \
  'echo "{\"diagnostics\": [{\"category\": \"plugin\", \"severity\": \"error\", \"message\": \"no-test-sleep\", \"location\": {\"start\": {\"line\": 4, \"column\": 9}}}]}"; exit 1'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says a diagnostic names no file" \
  "$(contains "$out" "^check-biome-tree: the sleep policy cannot be read: Biome's plugin-only run printed a plugin diagnostic that names no file")"

echo "case: a verbose run with no \"Files processed:\" list exits 2 (a stand-in Biome)"
root=$(fixture no-files-processed)
listing "$root" "$A"
policy_stand_in "$root" 'echo "Checked 1 file in 1ms. No fixes applied."' 'exit 0'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says Biome printed no list" \
  "$(contains "$out" "^check-biome-tree: the sleep policy cannot be read: Biome's verbose run printed no \"Files processed:\" list")"

# The fixture of each case below holds no test file, so the canary run is the policy's one run.
echo "case: a canary report that is not JSON exits 2 (a stand-in Biome)"
root=$(fixture canary-malformed)
policy_stand_in "$root" 'exit 0' 'exit 0' 'echo "{\"diagnostics\": ["; exit 1'
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says the report is not JSON" \
  "$(contains "$out" "^check-biome-tree: the sleep policy cannot be read: Biome's canary run printed a report that is not JSON")"

echo "case: a canary the plugin meets only with an info, as Biome 2.5.15 reports a plugin that fails to run, is named (a stand-in Biome)"
root=$(fixture canary-info)
policy_stand_in "$root" 'exit 0' 'exit 0' "$(canary_report information "Plugin no-test-sleep.grit failed to run")"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names the root configuration's canary as not reported" "$(contains "$out" "$(canary_missing biome.json '')")"
check "does not say the plugin reported it" "$(is "$(contains "$out" 'the plugin reported the canary of')" false)"

summary "check-biome-tree.sh"

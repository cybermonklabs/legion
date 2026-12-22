# shellcheck shell=bash
# The one Codex CLI release that the Codex leg (outside-agent-codex.sh, beside this file) and
# scripts/e2e/envoy-session-delivery.sh run, the npm integrity of that release and of its Linux x64
# binary package, and the install both make of it, held to those two integrities. The leg sources
# this file from beside it, as it sources outside-agent-lib.sh; the harness sources it by its
# repository path. It is written for bash 3.2 and later, as the leg is, and holds under the
# harness's `set -euo pipefail` too. It sets three read-only variables and defines functions alone.

# The release, and the integrity the registry names for it and for its Linux x64 binary package:
# npm checks each tarball it installs against the integrity it records, and codex_install_pinned
# checks that what it recorded is this, so the Codex that runs is these bytes and no other.
readonly codex_release=0.171.0
readonly codex_integrity=sha512-1IOFzL2Xg86tLdw6kDo3GoKbkQENgQi7TI6rlEvN132R7ngSw7SNOIQoTcnKzSZZ8kf9N9GynCweSoaFbqk2Eg==
readonly codex_linux_x64_integrity=sha512-l66NZkQgdk2C3pbcfULDz42yEUB581MVA6I+Y43Wp4OIqEy73HCdmZ0GTjeAHY2ycuH4N00d9VsLrwT1jxshTw==

# codex_install_pinned PREFIX LOGS FAIL SEARCH_PATH HOME: installs @openai/codex@<codex_release>
# into PREFIX with `npm install --prefix PREFIX --no-save --no-audit --no-fund --ignore-scripts
# --loglevel=error`, so no lifecycle script of it runs; requires the integrity npm's hidden
# lockfile, PREFIX/node_modules/.package-lock.json, records for node_modules/@openai/codex and for
# node_modules/@openai/codex-linux-x64 to be the two pinned above before any of the install runs;
# takes the native binary, PREFIX/node_modules/@openai/codex-linux-x64/vendor/*/bin/codex, never
# npm's node wrapper; and requires its --version to print `codex-cli <codex_release>`.
# npm, the lockfile's read (`bun -e`) and the binary each start under `env -i` with PATH set to
# SEARCH_PATH and HOME to HOME, and npm with TMPDIR set to HOME/tmp as well, which this makes, so
# nothing else of the caller's environment reaches them.
# LOGS, a directory that exists, gets codex-npm-install.log (npm's output), codex-integrity.txt
# (the two integrities read), codex-version.txt (what --version printed) and codex-version.log
# (its standard error).
# A failure calls FAIL, a function of the caller's, with the failure's sentence and, where a log
# says why, that log's path: the harness prints the sentence, and the Codex leg, whose logs go with
# its scratch directory, quotes the log's text after it. FAIL is to end the run; should it return,
# this returns 1. On success this sets codex_bin, the binary's path, and codex_reported, its
# version line.
codex_install_pinned() {
  local prefix=$1 logs=$2 fail_with=$3 search_path=$4 home=$5 recorded got_codex got_linux candidate
  local lockfile=$prefix/node_modules/.package-lock.json npm_log=$logs/codex-npm-install.log
  codex_bin=''
  codex_reported=''
  if ! mkdir -p "$home/tmp" 2>/dev/null; then
    "$fail_with" "npm install @openai/codex@$codex_release did not run: $home/tmp, its HOME and TMPDIR, could not be made"
    return 1
  fi
  if ! env -i "PATH=$search_path" "HOME=$home" "TMPDIR=$home/tmp" npm install --prefix "$prefix" \
    --no-save --no-audit --no-fund --ignore-scripts --loglevel=error "@openai/codex@$codex_release" \
    >"$npm_log" 2>&1 </dev/null; then
    "$fail_with" "npm install @openai/codex@$codex_release failed; see $npm_log" "$npm_log"
    return 1
  fi
  # What npm recorded of the two packages it checked the tarballs against, `none` for each it did
  # not record.
  recorded=$(env -i "PATH=$search_path" "HOME=$home" bun -e '
    let lock = {};
    try {
      lock = JSON.parse(require("node:fs").readFileSync(process.argv[1], "utf8")).packages ?? {};
    } catch {}
    console.log((lock["node_modules/@openai/codex"]?.integrity ?? "none") + " " +
      (lock["node_modules/@openai/codex-linux-x64"]?.integrity ?? "none"));
  ' "$lockfile" 2>/dev/null </dev/null) || recorded=''
  case $recorded in
    *' '*) got_codex=${recorded%% *} got_linux=${recorded#* } ;;
    *) got_codex=none got_linux=none ;;
  esac
  printf 'node_modules/@openai/codex %s\nnode_modules/@openai/codex-linux-x64 %s\n' "$got_codex" "$got_linux" \
    >"$logs/codex-integrity.txt"
  if [ "$got_codex" != "$codex_integrity" ]; then
    "$fail_with" "npm's lockfile $lockfile records the integrity $got_codex for node_modules/@openai/codex, not the pinned $codex_integrity" "$npm_log"
    return 1
  fi
  if [ "$got_linux" != "$codex_linux_x64_integrity" ]; then
    "$fail_with" "npm's lockfile $lockfile records the integrity $got_linux for node_modules/@openai/codex-linux-x64, not the pinned $codex_linux_x64_integrity of the Linux x64 build" "$npm_log"
    return 1
  fi
  for candidate in "$prefix"/node_modules/@openai/codex-linux-x64/vendor/*/bin/codex; do
    if [ -x "$candidate" ]; then
      codex_bin=$candidate
      break
    fi
  done
  if [ -z "$codex_bin" ]; then
    "$fail_with" "npm install @openai/codex@$codex_release left no native codex binary under $prefix/node_modules/@openai/codex-linux-x64; see $npm_log" "$npm_log"
    return 1
  fi
  codex_reported=$(env -i "PATH=$search_path" "HOME=$home" "$codex_bin" --version 2>"$logs/codex-version.log" </dev/null) ||
    codex_reported=''
  printf '%s\n' "$codex_reported" >"$logs/codex-version.txt"
  if [ "$codex_reported" != "codex-cli $codex_release" ]; then
    "$fail_with" "$codex_bin prints '$codex_reported' for --version, not codex-cli $codex_release; see $logs/codex-version.log" "$logs/codex-version.log"
    return 1
  fi
}
